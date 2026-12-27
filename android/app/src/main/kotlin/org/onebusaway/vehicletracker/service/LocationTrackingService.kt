package org.onebusaway.vehicletracker.service

import android.app.AppOpsManager
import android.app.Notification
import android.app.Service
import android.content.Intent
import android.content.pm.ServiceInfo
import android.content.res.Configuration
import android.net.ConnectivityManager
import android.net.Network
import android.os.Build
import android.os.IBinder
import android.os.LocaleList
import android.os.Process
import androidx.core.app.ServiceCompat
import com.google.android.gms.location.FusedLocationProviderClient
import com.google.android.gms.location.LocationAvailability
import com.google.android.gms.location.LocationCallback
import com.google.android.gms.location.LocationRequest
import com.google.android.gms.location.LocationResult
import com.google.android.gms.location.LocationServices
import com.google.android.gms.location.Priority
import dagger.hilt.android.AndroidEntryPoint
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.onEach
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import org.onebusaway.vehicletracker.data.ActiveTrip
import org.onebusaway.vehicletracker.data.AppLog
import org.onebusaway.vehicletracker.data.ReportsWaiting
import org.onebusaway.vehicletracker.data.TrackingRepository
import org.onebusaway.vehicletracker.data.TrackingState
import org.onebusaway.vehicletracker.data.TripGeometryStore
import org.onebusaway.vehicletracker.data.TripMark
import org.onebusaway.vehicletracker.data.TripStateStore
import org.onebusaway.vehicletracker.data.WaitingReports
import org.onebusaway.vehicletracker.data.loadFor
import org.onebusaway.vehicletracker.engine.AdherenceTracker
import org.onebusaway.vehicletracker.ui.routes.routeColorArgb
import java.io.IOException
import javax.inject.Inject

private const val TAG = "LocationTrackingService"
private const val LIVE_FIX_INTERVAL_MS = 1_000L

/** Set on the intent that starts the service for a trip the driver has just started, and on no other. */
internal const val EXTRA_TRIP_JUST_STARTED = "org.onebusaway.vehicletracker.TRIP_JUST_STARTED"

/**
 * Claims foreground status with [startForeground], or asks the driver to open the app when Android refuses it, and
 * says whether it was claimed.
 *
 * Taking location "all the time" away during a trip kills the app, and Android starts the START_STICKY service again
 * in the background with location only while in use. From Android 14, startForeground throws when Android does not
 * let that restart use location, as after [RestartTracking] started the service. Android is asked rather than the
 * permissions checked first: it lets the same restart keep location for a trip started in the app, and the
 * permissions are the same in both cases. Android 11 to 13 never refuse, so [restartWithoutLocation] asks there.
 */
internal fun startForegroundOrAskDriver(startForeground: () -> Unit, resumeNotifier: ResumeNotifier): Boolean {
    // Only the two ways Android documents refusing the start, as in RestartTracking: anything else is a bug.
    try {
        startForeground()
    } catch (e: IllegalStateException) {
        // ForegroundServiceStartNotAllowedException, from Android 12, is one.
        AppLog.w(TAG, "Android refused the tracking service foreground status", e)
        resumeNotifier.askToResume()
        return false
    } catch (e: SecurityException) {
        AppLog.w(TAG, "Android refused the tracking service a permission it needs", e)
        resumeNotifier.askToResume()
        return false
    }
    return true
}

/**
 * Whether the tracking service, started again by Android, has to ask the driver instead of reporting. Android 11 to 13
 * let that restart claim foreground status without location when location is allowed only while the app is in use and
 * the service was last started in the background, so its notification would say "Reporting" while nothing is sent.
 * From Android 14, startForeground throws instead ([startForegroundOrAskDriver]). As there, Android is asked
 * ([locationAllowed]) rather than the permissions checked: a restart of a trip started in the app keeps location.
 */
internal fun restartWithoutLocation(sdk: Int, startedAgainByAndroid: Boolean, locationAllowed: Boolean): Boolean =
    sdk in Build.VERSION_CODES.R until Build.VERSION_CODES.UPSIDE_DOWN_CAKE && startedAgainByAndroid && !locationAllowed

/**
 * Reads the stored active trip once, or asks the driver to open the app on an I/O failure so an
 * unreadable trip store never silently stops tracking as if no trip were running.
 */
internal suspend fun activeTripOrAskDriver(
    tripStateStore: TripStateStore,
    resumeNotifier: ResumeNotifier,
): ActiveTrip? = try {
    tripStateStore.readActiveTrip()
} catch (e: IOException) {
    AppLog.w(TAG, "Could not read the stored trip", e)
    resumeNotifier.askToResume()
    null
}

/**
 * The marks kept with trip [tripDbId], or none when they can't be read: the trip still reports without them, but one
 * that had reached its last stop has to be driven again, and a Keep going is forgotten.
 */
internal suspend fun marksOrNone(tripStateStore: TripStateStore, tripDbId: Long): Set<TripMark> = try {
    tripStateStore.marks(tripDbId)
} catch (e: IOException) {
    AppLog.w(TAG, "Could not read the marks of trip $tripDbId; carrying on without them", e)
    emptySet()
}

/**
 * Keeps each mark that trip [tripDbId] gains with the stored trip, beyond those [kept] there already, once each as it
 * comes. One that can't be written holds only until the service stops: its next start reads the stored marks again.
 */
internal suspend fun keepMarks(states: Flow<TrackingState>, tripDbId: Long, kept: Set<TripMark>, tripStateStore: TripStateStore) {
    val seen = kept.toMutableSet()
    states.collect { state ->
        for (mark in state.marks - seen) {
            seen += mark
            try {
                tripStateStore.addMark(tripDbId, mark)
            } catch (e: IOException) {
                AppLog.w(TAG, "Could not keep $mark with trip $tripDbId", e)
            }
        }
    }
}

/**
 * Foreground service that owns the fused-location request and hands each fix to [TripReporter]
 * and [AdherenceTracker]. Framework-glue shell only: the send loop / status machine lives in
 * [TripReporter] (Task 6), the per-fix judgement in [AdherenceTracker], the answer to a refused
 * foreground start in [startForegroundOrAskDriver], to a restart without location in
 * [restartWithoutLocation], and to an unreadable trip store in [activeTripOrAskDriver], and the
 * writing down of the trip's marks in [keepMarks], all covered by JVM tests; nothing else here is
 * separately unit tested.
 *
 * It asks for a fix every second while the tracking screen is open, so the map and the panel
 * move with the vehicle, and every [REPORT_INTERVAL_MS] otherwise.
 */
@AndroidEntryPoint
class LocationTrackingService : Service() {

    @Inject lateinit var tripReporter: TripReporter
    @Inject lateinit var tripStateStore: TripStateStore
    @Inject lateinit var tripGeometryStore: TripGeometryStore
    @Inject lateinit var trackingRepository: TrackingRepository
    @Inject lateinit var waitingReports: WaitingReports

    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO)
    private lateinit var fusedClient: FusedLocationProviderClient
    private lateinit var notification: TrackingNotification
    private lateinit var connectivityManager: ConnectivityManager

    /** The app's languages when the notification was last worded. */
    private var locales: LocaleList? = null

    private var activeTrip: ActiveTrip? = null
    private var adherenceTracker: AdherenceTracker? = null
    private var initialized = false
    private var locationUpdatesActive = false

    /** The reports waiting on the phone, as the notification last said them. */
    @Volatile private var waiting: ReportsWaiting? = null

    private val locationCallback = object : LocationCallback() {
        override fun onLocationResult(result: LocationResult) {
            val loc = result.lastLocation ?: return
            val trip = activeTrip ?: return
            val fix = LocationFix(
                latitude = loc.latitude,
                longitude = loc.longitude,
                bearing = if (loc.hasBearing()) loc.bearing.toDouble() else null,
                speed = if (loc.hasSpeed()) loc.speed.toDouble() else null,
                accuracy = if (loc.hasAccuracy()) loc.accuracy.toDouble() else null,
                timeEpochSec = loc.time / 1000,
            )
            // A fix too coarse to be a position is neither judged nor reported: the card keeps
            // what the last good one said, under No GPS.
            if (!tripReporter.fixArrived(fix)) return
            // Judged here, beside the report rather than inside it: the reporter is about reaching
            // the server, and adherence holds with no network at all.
            adherenceTracker?.let { tracker ->
                val adherence = tracker.onFix(fix, loc.elapsedRealtimeNanos) ?: return@let
                trackingRepository.update { it.copy(adherence = adherence, marks = it.marks + tracker.marks) }
            }
            scope.launch { tripReporter.report(trip, fix) }
        }

        override fun onLocationAvailability(availability: LocationAvailability) {
            tripReporter.gpsAvailable(availability.isLocationAvailable)
        }
    }

    private val networkCallback = object : ConnectivityManager.NetworkCallback() {
        override fun onLost(network: Network) {
            // The faster "we definitely have no network" signal. TripReporter keeps it beside the send's result
            // and shows the two as one status, so the next good fix does not write over it.
            tripReporter.networkLost()
        }
    }

    override fun onCreate() {
        super.onCreate()
        fusedClient = LocationServices.getFusedLocationProviderClient(this)
        notification = TrackingNotification(this)
        locales = resources.configuration.locales
        connectivityManager = getSystemService(ConnectivityManager::class.java)
        connectivityManager.registerDefaultNetworkCallback(networkCallback)
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        // Always claim foreground status first, per the location-type FGS contract, before doing
        // anything else — this also restores the "active" notification on a resume-from-degraded.
        val foreground = startForegroundOrAskDriver(
            startForeground = {
                ServiceCompat.startForeground(
                    this,
                    NOTIFICATION_ID,
                    activeNotification(),
                    ServiceInfo.FOREGROUND_SERVICE_TYPE_LOCATION,
                )
            },
            resumeNotifier = ::askToResume,
        )
        if (!foreground) {
            // Nothing can report without foreground status, so the service stops for good. The
            // trip stays stored, so the app opens on Resume.
            stopSelf()
            return START_NOT_STICKY
        }
        notification.cancelResume()

        if (!initialized) {
            val trip = runBlocking { activeTripOrAskDriver(tripStateStore, ::askToResume) }
            if (trip == null) {
                stopSelf()
                return START_NOT_STICKY
            }
            // A START_STICKY restart comes with no intent.
            val startedAgainByAndroid = intent == null
            if (restartWithoutLocation(Build.VERSION.SDK_INT, startedAgainByAndroid, locationAllowed())) {
                // As when startForeground is refused: the trip stays stored, so the app opens on Resume.
                AppLog.w(TAG, "Not reporting from a restart without location")
                askToResume()
                stopSelf()
                return START_NOT_STICKY
            }
            activeTrip = trip
            // Read off the phone rather than refetched, so adherence works offline and picks up
            // again after a relaunch, as on iOS.
            val geometry = runBlocking { tripGeometryStore.loadFor(trip) }
            // Only the start of a new trip carries the extra: Resume, a reboot and Android's own restart do not.
            val justStarted = intent?.getBooleanExtra(EXTRA_TRIP_JUST_STARTED, false) == true
            val marks = runBlocking { marksOrNone(tripStateStore, trip.tripDbId) }
            adherenceTracker = AdherenceTracker(geometry, justStarted, marks)
            // Before the trip shows as active, so a trip resumed after the app was killed never shows "0 sent".
            runBlocking { tripReporter.carryOnCount(trip) }
            initialized = true
            trackingRepository.update {
                it.copy(active = true, tripStartedAtEpochSec = trip.startedAtEpochSec, geometry = geometry, marks = marks)
            }
            scope.launch { keepMarks(trackingRepository.state, trip.tripDbId, marks, tripStateStore) }
            observeTrackingState()
        }

        if (activeTrip != null && !locationUpdatesActive) {
            startLocationUpdates()
        }

        return START_STICKY
    }

    private fun startLocationUpdates() {
        val intervalMs = if (trackingRepository.liveView.value) LIVE_FIX_INTERVAL_MS else REPORT_INTERVAL_MS
        // Asking again with the same callback replaces the request in place.
        val request = LocationRequest.Builder(Priority.PRIORITY_HIGH_ACCURACY, intervalMs).build()
        try {
            fusedClient.requestLocationUpdates(request, locationCallback, mainLooper)
            locationUpdatesActive = true
            postNotification()
        } catch (e: SecurityException) {
            // Background restart without ACCESS_BACKGROUND_LOCATION granted — the spec's degraded
            // path. Drop out of foreground state but keep the service alive; MainActivity calls
            // ServiceController.startTracking() again while it is in the foreground.
            AppLog.w(TAG, "Missing location permission for background restart; entering degraded mode", e)
            locationUpdatesActive = false
            askToResume()
        }
    }

    /**
     * Whether Android lets this process use location right now, as it judges it for the foreground service: with
     * location allowed only while in use, a service it started in the background gets none.
     */
    private fun locationAllowed(): Boolean {
        if (Build.VERSION.SDK_INT < Build.VERSION_CODES.Q) return true
        val appOps = getSystemService(AppOpsManager::class.java)
        return listOf(AppOpsManager.OPSTR_FINE_LOCATION, AppOpsManager.OPSTR_COARSE_LOCATION).any { op ->
            appOps.unsafeCheckOpNoThrow(op, Process.myUid(), packageName) == AppOpsManager.MODE_ALLOWED
        }
    }

    // The ongoing notification goes with the foreground status, and "Reports paused", under an id of
    // its own, takes its place. After a refused restart Android still holds the killed service's
    // notification on it, so this also takes that down rather than leave "Reporting" showing.
    private fun askToResume() {
        ServiceCompat.stopForeground(this, ServiceCompat.STOP_FOREGROUND_REMOVE)
        notification.postResumeIfPermitted()
    }

    private fun observeTrackingState() {
        // Posted when what it shows changes, at most once a fix or a change in the queue: not for each report sent.
        // Fixes too old to send post it again with the same words as they leave the queue, since the waiting reports
        // count them too. On the main thread, like every other post: one built off it just before a change of language
        // could otherwise be posted after onConfigurationChanged's, and stay in the old language until the text next
        // changes.
        scope.launch(Dispatchers.Main) {
            combine(trackingRepository.state, waitingReports.waiting.onEach { waiting = it }) { state, waitingNow ->
                notificationText(state, activeTrip, waitingNow)
            }
                .distinctUntilChanged()
                .collect { postNotification() }
        }
        // On the main thread, like every other call to startLocationUpdates.
        scope.launch(Dispatchers.Main) {
            trackingRepository.liveView.collect { if (locationUpdatesActive) startLocationUpdates() }
        }
    }

    // A new language for the app, from the phone's settings or the app's own: the ongoing notification says it again
    // in that language now, rather than at its next change of status or stop.
    override fun onConfigurationChanged(newConfig: Configuration) {
        super.onConfigurationChanged(newConfig)
        if (newConfig.locales == locales) return
        locales = newConfig.locales
        postNotification()
    }

    private fun postNotification() {
        if (!locationUpdatesActive) return
        notification.postActiveIfPermitted(activeNotification())
    }

    private fun activeNotification(): Notification {
        val state = trackingRepository.state.value
        val routeColor = state.geometry?.routeColor?.let(::routeColorArgb)?.toInt()
        val routeTextColor = state.geometry?.routeTextColor?.let(::routeColorArgb)?.toInt()
        return notification.buildActiveNotification(notificationText(state, activeTrip, waiting), routeColor, routeTextColor)
    }

    private fun stopTrackingWork() {
        if (locationUpdatesActive) {
            fusedClient.removeLocationUpdates(locationCallback)
            locationUpdatesActive = false
        }
        tripReporter.stopShowingCount()
        trackingRepository.update { TrackingState() }
    }

    override fun onDestroy() {
        stopTrackingWork()
        runCatching { connectivityManager.unregisterNetworkCallback(networkCallback) }
        scope.cancel()
        super.onDestroy()
    }

    override fun onBind(intent: Intent?): IBinder? = null
}
