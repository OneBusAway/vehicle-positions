package org.onebusaway.vehicletracker.service

import kotlinx.coroutines.flow.first
import org.onebusaway.vehicletracker.data.ActiveTrip
import org.onebusaway.vehicletracker.data.AppLog
import org.onebusaway.vehicletracker.data.OccupancyStatus
import org.onebusaway.vehicletracker.data.OfflineFixQueue
import org.onebusaway.vehicletracker.data.TrackingProblem
import org.onebusaway.vehicletracker.data.TrackingRepository
import org.onebusaway.vehicletracker.data.TripStateStore
import org.onebusaway.vehicletracker.data.api.LocationReportDto
import org.onebusaway.vehicletracker.data.api.TrackerApiProvider
import org.onebusaway.vehicletracker.di.ElapsedMillisClock
import retrofit2.HttpException
import java.io.IOException
import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import javax.inject.Inject

private const val TAG = "TripReporter"

data class LocationFix(
    val latitude: Double,
    val longitude: Double,
    val bearing: Double?,
    val speed: Double?,
    val accuracy: Double?,
    val timeEpochSec: Long,
) {
    /**
     * Whether the phone is unsure of this fix by more than [MAX_FIX_ACCURACY_M]. One with no accuracy is not: there
     * is nothing to judge it by, and the server takes it too.
     */
    val isTooCoarse: Boolean get() = accuracy != null && accuracy > MAX_FIX_ACCURACY_M
}

/**
 * The coarsest fix, in metres, that is a position at all: the server's `model.MaxAccuracy`, past which it ignores a
 * report. A phone that has lost its satellites still gets fixes, from cell towers, hundreds of metres out. On-route
 * and on-time are judged with a fix's own accuracy allowed for, so one of those would pass for a place on the route.
 */
const val MAX_FIX_ACCURACY_M = 100.0

private const val CLOCK_SKEW_THRESHOLD = 3

/**
 * What the proxy in front of the server (docs/deployment.md, section 7) answers when the server is down or too slow:
 * the server never sends these on this endpoint itself. The report is kept, as one that fails for want of a
 * connection is: the server didn't take it, or took it without the phone hearing so, and the history upload is
 * stored once. The driver is told it is a server error all the same.
 */
private val SERVER_UNREACHABLE = setOf(502, 503, 504)

/**
 * How far apart [LocationTrackingService] asks for fixes when no screen needs them faster. Each
 * of those fixes is a report, so this is also how often the server hears from the vehicle.
 */
const val REPORT_INTERVAL_MS = 10_000L

/**
 * The least time between two reports. It is well under [REPORT_INTERVAL_MS] on purpose: Android
 * hands over a fix up to a tenth of the interval early, so fixes asked for ten seconds apart
 * arrive about nine seconds apart. A threshold at ten, or even at nine, would hold back every
 * other one of those and halve the report rate.
 */
private const val MIN_REPORT_GAP_MS = 8_500L

private const val NEVER_REPORTED = Long.MIN_VALUE

class TripReporter @Inject constructor(
    private val apiProvider: TrackerApiProvider,
    private val tracking: TrackingRepository,
    @param:ElapsedMillisClock private val elapsedMs: () -> Long,
    private val offlineQueue: OfflineFixQueue,
    private val historyUploader: HistoryUploader,
    private val backlogScheduler: BacklogUploadScheduler,
    private val tripStateStore: TripStateStore,
) {
    private val lastReportAt = AtomicLong(NEVER_REPORTED)
    private val reportInFlight = AtomicBoolean(false)
    @Volatile private var gpsAvailable = true
    private var consecutiveTimestampRejects = 0
    @Volatile private var currentSendProblem = TrackingProblem.NONE

    /** Whether Android has said the network is gone and no send has had a result since. */
    @Volatile private var networkLost = false

    /**
     * How many of the trip's reports the server took. Kept here rather than read off the tracking state, which the
     * service empties as it stops: a report that lands after that must not count on from 0 and save it over the trip's.
     */
    private val fixesSent = AtomicInteger(0)

    fun gpsAvailable(available: Boolean) {
        gpsAvailable = available
        showProblem()
    }

    /**
     * Android says the phone has no network. It is the sooner sign of what the next report would find by failing, so
     * No Network shows from now until a send has a result, which says how things stand. A send's problem already
     * shown says more and stays, as No GPS does.
     *
     * It is kept here, not written into the status by the service: every fix shows the status again, and a good one
     * would write over it, up to a report interval before a report fails.
     */
    fun networkLost() {
        networkLost = true
        showProblem()
    }

    /**
     * Whether [fix] is a position to use. A fix is a location, whatever Play services last said. It does not always
     * say location is back after it said it had gone, and then the trip said No GPS while it reported every 10
     * seconds. iOS clears it the same way.
     *
     * A fix that [is too coarse][LocationFix.isTooCoarse] is no position, and Play services goes on calling location
     * available while it has only those. So it says No GPS, as the phone having no fix does, and the service neither
     * judges the trip by it nor reports it. The next good fix clears that.
     *
     * The service calls this as the fix arrives, on the callback's thread, and only then launches its [report]. Were
     * the report to clear it, No GPS said between the two would be undone by a fix older than it.
     *
     * Every fix says which it is, not only the first after a change, so each coarse one says No GPS again whatever
     * has been shown since.
     */
    fun fixArrived(fix: LocationFix): Boolean {
        gpsAvailable(!fix.isTooCoarse)
        return !fix.isTooCoarse
    }

    /**
     * Takes up [trip]'s sent count where the phone kept it, and shows it: a trip resumed after the app was killed, or
     * restarted after a reboot, carries on from its count rather than from 0, as on iOS. Called as the service starts
     * for the trip, before its first report.
     */
    suspend fun carryOnCount(trip: ActiveTrip) {
        val kept = try {
            tripStateStore.sentCount(trip.tripDbId)
        } catch (e: IOException) {
            // DataStoreTripStateStore already falls back to 0 on I/O errors; kept as a defensive boundary for any TripStateStore.
            AppLog.w(TAG, "Could not read the sent count of trip ${trip.tripDbId}", e)
            0
        }
        fixesSent.set(kept)
        tracking.update { it.copy(fixesSent = kept) }
    }

    /**
     * Sends [fix], unless a report went out less than [MIN_REPORT_GAP_MS] ago. While the tracking
     * screen is open the service takes a fix every second for the display; the server still hears
     * from the vehicle as often as it does with the screen off, and no oftener. A fix held back
     * changes nothing the driver sees.
     *
     * Only one report is ever on its way, as on iOS. On a slow network a second one could
     * otherwise overtake the first, and the server, which keeps whatever arrived last, would be
     * left with the older position. A fix that arrives meanwhile is dropped rather than queued:
     * by the time it could go it would be stale, and the next one is seconds behind it.
     *
     * A report that goes through is followed by one batch of the fixes queued while the server
     * was out of reach, unless [BacklogUploadJob] is uploading one. That upload is not part of the
     * report: a slow one would otherwise hold back the live fixes behind it, and those are
     * dropped, not queued. When the batch goes and more is queued, the job is scheduled afresh to
     * take the rest, unless it is running.
     */
    suspend fun report(trip: ActiveTrip, fix: LocationFix) {
        if (!reportInFlight.compareAndSet(false, true)) return
        val sent = try {
            send(trip, fix)
        } finally {
            reportInFlight.set(false)
        }
        // The server is in reach again, and this report has gone: send one batch of what queued up
        // while it was not. At most one per report, and one at a time, keeps within the server's
        // limit on history uploads; a report that goes through while a batch is on its way starts none.
        if (!sent) return
        try {
            val upload = historyUploader.uploadIfIdle(nowEpochSec = fix.timeEpochSec)
            // The server has just answered an upload, so a job put off after earlier failures, by hours
            // in the end, has nothing left to wait for. A running one would be stopped, so it is left alone:
            // asked after the queue is read, as one can start while it is.
            if (upload == HistoryUpload.BATCH_SENT && offlineQueue.oldest(1).isNotEmpty() && !historyUploader.jobRunning) {
                backlogScheduler.scheduleAfresh()
            }
        } catch (e: IOException) {
            // The upload's own network failures are handled inside; this is the queue's file failing.
            AppLog.w(TAG, "Could not read or update the offline queue", e)
        }
    }

    /** Returns whether the server took [fix]. */
    private suspend fun send(trip: ActiveTrip, fix: LocationFix): Boolean {
        if (!reportIsDue()) return false
        val dto = LocationReportDto(
            vehicleId = trip.vehicleId,
            tripId = trip.gtfsTripId.ifBlank { null },
            routeId = trip.routeId,
            startDate = trip.startDate,
            latitude = fix.latitude,
            longitude = fix.longitude,
            bearing = fix.bearing?.takeIf { it in 0.0..360.0 },
            speed = fix.speed?.coerceAtLeast(0.0),
            accuracy = fix.accuracy,
            timestamp = fix.timeEpochSec,
            occupancyStatus = occupancy(trip),
        )
        val sent: Int
        try {
            apiProvider.get().postLocation(dto)
            consecutiveTimestampRejects = 0
            sent = fixesSent.incrementAndGet()
            tracking.update { it.copy(fixesSent = sent) }
            refreshProblem(sendProblem = TrackingProblem.NONE)
        } catch (e: HttpException) {
            val is400WithTimestamp = e.code() == 400 &&
                runCatching { e.response()?.errorBody()?.string() }
                    .getOrNull()
                    ?.contains("timestamp") == true
            when {
                e.code() == 401 -> refreshProblem(sendProblem = TrackingProblem.AUTH_EXPIRED)
                e.code() == 429 -> Unit // rate-limited: drop silently, keep current status
                // Not assigned, vehicle deactivated (403), or no active trip / a trip mismatch (409):
                // every report until dispatch fixes it is refused, so say so rather than look healthy.
                e.code() == 403 || e.code() == 409 -> {
                    AppLog.w(TAG, "Location report refused with HTTP ${e.code()}", e)
                    refreshProblem(sendProblem = TrackingProblem.REPORTS_REFUSED)
                }
                is400WithTimestamp -> {
                    consecutiveTimestampRejects++
                    if (consecutiveTimestampRejects >= CLOCK_SKEW_THRESHOLD) {
                        refreshProblem(sendProblem = TrackingProblem.CLOCK_SKEW)
                    }
                }
                // Not NO_NETWORK: the phone is online. It is a server error, as for any other 5xx.
                e.code() in SERVER_UNREACHABLE -> {
                    AppLog.w(TAG, "Queueing location report for history after HTTP ${e.code()} from the proxy", e)
                    keepForHistory(dto)
                    refreshProblem(sendProblem = TrackingProblem.SERVER_ERROR)
                }
                // Any other 5xx, or a 4xx nothing above covers: the report is dropped, and until one is taken the
                // vehicle is missing from the feed, so say so rather than look healthy.
                else -> {
                    AppLog.w(TAG, "Dropping location report after HTTP ${e.code()}", e)
                    refreshProblem(sendProblem = TrackingProblem.SERVER_ERROR)
                }
            }
            return false
        } catch (e: IOException) {
            // Too late for the realtime feed by the time it could go, but it is still where the bus
            // was: kept for location history.
            AppLog.w(TAG, "Queueing location report for history after network failure", e)
            keepForHistory(dto)
            refreshProblem(sendProblem = TrackingProblem.NO_NETWORK)
            return false
        }
        keepSentCount(trip, sent)
        return true
    }

    /**
     * Queues [dto] for [BacklogUploadJob], and for the batch after the next report that goes through. Called before
     * the next report can start, so the queue keeps the order the fixes were taken in.
     */
    private suspend fun keepForHistory(dto: LocationReportDto) {
        try {
            offlineQueue.add(dto)
            backlogScheduler.schedule()
        } catch (queueError: IOException) {
            // A full disk, say. Nothing above this catches it, so it would end tracking mid-trip:
            // losing one queued fix is the lesser loss.
            AppLog.w(TAG, "Could not queue location report for history", queueError)
        }
    }

    /**
     * Writes the count down at every report the server takes, as iOS does, so the app can be killed at any moment
     * without losing any of it. Reports go out at most every [MIN_REPORT_GAP_MS], and each write is one small file
     * beside a request that has just gone over the network. It is made before the next report can start, so two
     * writes never land out of order.
     */
    private suspend fun keepSentCount(trip: ActiveTrip, sent: Int) {
        try {
            tripStateStore.saveSentCount(trip.tripDbId, sent)
        } catch (e: IOException) {
            // A full disk, say. Nothing above this catches it, so it would crash the app mid-trip: the count is the
            // lesser loss.
            AppLog.w(TAG, "Could not keep the sent count of trip ${trip.tripDbId}", e)
        }
    }

    /**
     * How full the driver says the vehicle is on [trip], as the trip is stored now: the driver can change it at any time
     * after the service read the trip. Null once the trip is no longer the stored one.
     */
    private suspend fun occupancy(trip: ActiveTrip): OccupancyStatus? = try {
        tripStateStore.activeTrip.first()?.takeIf { it.tripDbId == trip.tripDbId }?.occupancy
    } catch (e: IOException) {
        // DataStoreTripStateStore already falls back to null on I/O errors; kept as a defensive boundary for any TripStateStore.
        AppLog.w(TAG, "Could not read the trip's occupancy", e)
        null
    }

    /** Claims the next report slot. */
    private fun reportIsDue(): Boolean {
        val now = elapsedMs()
        val last = lastReportAt.get()
        if (last != NEVER_REPORTED && now - last < MIN_REPORT_GAP_MS) return false
        lastReportAt.set(now)
        return true
    }

    private fun refreshProblem(sendProblem: TrackingProblem) {
        currentSendProblem = sendProblem
        networkLost = false
        showProblem()
    }

    /**
     * Shows No GPS, or with a position the last send's problem, or with neither No Network once Android has said the
     * network is gone. All are read inside the update, which runs again when another thread's update lands first.
     * Read before it, a send's result could be written over the No GPS a coarse fix set a moment earlier on the
     * callback's thread, and No GPS could bring back a send's problem that a report had just cleared.
     */
    private fun showProblem() {
        tracking.update {
            val problem = when {
                !gpsAvailable -> TrackingProblem.NO_GPS
                currentSendProblem != TrackingProblem.NONE -> currentSendProblem
                networkLost -> TrackingProblem.NO_NETWORK
                else -> TrackingProblem.NONE
            }
            it.copy(problem = problem)
        }
    }
}
