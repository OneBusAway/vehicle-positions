package org.onebusaway.vehicletracker.data

import android.content.Context
import androidx.datastore.core.DataStore
import androidx.datastore.preferences.core.MutablePreferences
import androidx.datastore.preferences.core.Preferences
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.intPreferencesKey
import androidx.datastore.preferences.core.longPreferencesKey
import androidx.datastore.preferences.core.stringPreferencesKey
import androidx.datastore.preferences.core.stringSetPreferencesKey
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.map
import kotlinx.serialization.Serializable
import kotlinx.serialization.builtins.ListSerializer
import kotlinx.serialization.builtins.serializer
import kotlinx.serialization.json.Json
import java.io.IOException
import java.time.ZoneId
import kotlin.time.Duration
import kotlin.time.Duration.Companion.milliseconds

private const val TAG = "TripStateStore"

data class ActiveTrip(
    val tripDbId: Long,
    /** GTFS trip_id the driver entered, or "" when they only know the route. Never a route id. */
    val gtfsTripId: String,
    val vehicleId: String,
    val routeId: String,
    /** Service date, YYYYMMDD, fixed when the trip started. */
    val startDate: String,
    val startedAtEpochSec: Long,
    /** The driver who started the trip ([Session.driverId]); null for a trip saved before drivers were recorded. */
    val driverId: String? = null,
    /** The server the trip was started on; null for a trip saved before servers were recorded. Read through [server]. */
    val serverUrl: String? = null,
    /** How full the driver last said the vehicle is on this trip; null until they say, and when they clear it. */
    val occupancy: OccupancyStatus? = null,
) {
    /**
     * The server this trip is open on. A trip saved before servers were recorded is taken to be on [sessionServer], the
     * one the phone last signed in to, as the builds before did; null when the phone knows neither.
     */
    fun server(sessionServer: String?): String? = serverUrl ?: sessionServer
}

/**
 * What a trip has come to by its last stop, kept with the stored trip so that it holds when Android closes the app
 * mid-trip. A trip only ever gains them.
 */
enum class TripMark {
    /** The vehicle has been on a part of the route that is nowhere near its end. */
    DRIVEN,

    /** The trip has come to its last stop, wherever the vehicle goes from there. */
    REACHED_LAST_STOP,

    /** The driver chose to keep going there, so Tracking doesn't ask about ending this trip again. */
    KEEP_GOING,
}

/**
 * A trip ended on this phone only, whose end the server has not confirmed. [driverId] is the
 * driver the trip belongs to ([Session.driverId]): the one who started it, or for a trip saved
 * before that was recorded, the one signed in when it was ended. Null for an end stored before
 * drivers were recorded at all. [endedAtEpochSec] is when the driver ended it, by the phone's
 * clock, sent with the end so the trip doesn't end when the server first hears (#706). Null for
 * an end stored before it was kept. [serverUrl] is the server the trip is open on ([ActiveTrip.serverUrl]),
 * null for an end stored before it was kept, or for a trip saved before its server was.
 */
@Serializable
data class UnconfirmedEnd(
    val tripDbId: Long,
    val driverId: String?,
    val endedAtEpochSec: Long? = null,
    val serverUrl: String? = null,
) {
    /** Trip and driver ids belong to a server. The timestamp describes the end and is not part of its identity. */
    internal fun sameTrip(other: UnconfirmedEnd): Boolean =
        tripDbId == other.tripDbId && driverId == other.driverId &&
            (serverUrl == other.serverUrl || sameServer(serverUrl, other.serverUrl))

    /**
     * Only the trip's own driver, on the trip's own server, can send its end: anywhere else the
     * server answers 404, as trip and driver ids are numbered per server, and a 404 would clear it
     * for good while it is still open. An end stored without a driver or a server goes out under
     * whoever is signed in, as it did before either was recorded.
     */
    fun belongsTo(signedInDriverId: String?, signedInServerUrl: String?): Boolean =
        (driverId == null || driverId == signedInDriverId) &&
            (serverUrl == null || sameServer(serverUrl, signedInServerUrl))
}

interface TripStateStore {
    val activeTrip: Flow<ActiveTrip?>

    /**
     * Reads the active trip directly once without falling back on I/O failures, so startup-critical
     * callers ([org.onebusaway.vehicletracker.service.RestartTracking],
     * [org.onebusaway.vehicletracker.service.LocationTrackingService]) can tell "no trip stored"
     * apart from an unreadable store.
     */
    suspend fun readActiveTrip(): ActiveTrip?

    /** Oldest first. Each waits for its own driver's next start on its own server ([UnconfirmedEnd.belongsTo]). */
    val unconfirmedEnds: Flow<List<UnconfirmedEnd>>
    val recentRoutes: Flow<List<String>>
    suspend fun saveActiveTrip(trip: ActiveTrip)
    suspend fun clearActiveTrip()

    /**
     * Sets how full the vehicle is on trip [tripDbId], or clears it when [occupancy] is null. Nothing is written once
     * that trip is no longer the active one: a tap that lands as the trip ends must not bring it back.
     */
    suspend fun setOccupancy(tripDbId: Long, occupancy: OccupancyStatus?)

    /**
     * The marks kept for trip [tripDbId]: none when that trip is no longer the stored one. As [readActiveTrip] does, it
     * throws when the file can't be read, so a failed read isn't taken for a trip with no marks.
     */
    suspend fun marks(tripDbId: Long): Set<TripMark>

    /** Keeps [mark] with trip [tripDbId] until the trip goes. Nothing is written once that trip is no longer the stored one. */
    suspend fun addMark(tripDbId: Long, mark: TripMark)

    /**
     * How many of trip [tripDbId]'s reports the server took, as last kept: 0 when none were, and when that trip is no
     * longer the stored one.
     */
    suspend fun sentCount(tripDbId: Long): Int

    /**
     * Keeps [count] as how many of trip [tripDbId]'s reports the server took, so the trip carries on from it after the
     * app is killed. It goes with the trip, and nothing is written once that trip is no longer the stored one: a report
     * that lands as the trip ends must not give its count to the next one.
     */
    suspend fun saveSentCount(tripDbId: Long, count: Int)

    /**
     * Adds [reports] to the count kept for trip [tripDbId], for when nothing holds the count in memory: the app was
     * killed, and the trip's queued reports are uploaded before the driver resumes it. As [saveSentCount] does, it
     * writes nothing once that trip is no longer the stored one.
     */
    suspend fun addToSentCount(tripDbId: Long, reports: Int)

    /**
     * Clears the active trip but keeps its server id in [unconfirmedEnds], under the driver who
     * started it, in one write so a crash between the two cannot lose it: the server keeps the
     * trip open until it hears the end, and refuses that driver's every start until then.
     * [signedInDriverId] is only the fallback for a trip saved before drivers were recorded.
     */
    suspend fun endActiveTripLocally(signedInDriverId: String?)

    /** Drops [end] once its server has confirmed it. */
    suspend fun clearUnconfirmedEnd(end: UnconfirmedEnd)
    suspend fun addRecentRoute(routeId: String)
}

/** How many times [readActiveTripPatiently] reads again, and how long it waits before the first of those. */
internal const val TRIP_READ_RETRIES = 3
internal val TRIP_READ_FIRST_WAIT = 250.milliseconds

/**
 * [TripStateStore.readActiveTrip], read again when the file can't be read: up to [retries] times, waiting twice as
 * long before each, under two seconds in all. For a caller that decides once and is not told when a later read
 * works, as the first screen is chosen and as a sign-in tidies the stored trip: [TripStateStore.activeTrip] would
 * tell it "no trip" for a failed read. A failure that outlasts the retries is thrown, for the caller to say what it
 * does without the trip.
 */
internal suspend fun TripStateStore.readActiveTripPatiently(
    retries: Int = TRIP_READ_RETRIES,
    firstWait: Duration = TRIP_READ_FIRST_WAIT,
): ActiveTrip? {
    var wait = firstWait
    repeat(retries) {
        try {
            return readActiveTrip()
        } catch (e: IOException) {
            AppLog.w(TAG, "Could not read the stored trip; reading it again in $wait", e)
            delay(wait)
            wait *= 2
        }
    }
    return readActiveTrip()
}

/** Internal, not private, only because [org.onebusaway.vehicletracker.di.AppModule] provides the store. */
internal val Context.tripStateDataStore: DataStore<Preferences> by appPreferences("trip_state")

/**
 * Recovers the GTFS trip id from a trip saved by the build before gtfsTripId was split out. That
 * build stored `gtfsTripId.ifBlank { routeId }` under `trip_location_id`, so a value equal to the
 * stored route id means the driver entered no trip id; anything else is the id they typed.
 */
internal fun legacyGtfsTripId(legacy: String?, routeId: String): String =
    legacy?.takeIf { it != routeId }?.trim().orEmpty()

/**
 * Takes a `DataStore<Preferences>` rather than a `Context` so the upgrade path from the previous
 * build can be unit-tested without an emulator, the same trade [DataStoreVehiclePrefsStore] makes.
 */
class DataStoreTripStateStore(
    private val dataStore: DataStore<Preferences>,
    private val zone: ZoneId,
    /** Seconds since the epoch, for when a trip ended on this phone was ended. */
    private val now: () -> Long = { System.currentTimeMillis() / 1000 },
) : TripStateStore {
    private object Keys {
        val TRIP_DB_ID = longPreferencesKey("trip_db_id")
        val TRIP_GTFS_TRIP_ID = stringPreferencesKey("trip_gtfs_trip_id")
        val TRIP_VEHICLE_ID = stringPreferencesKey("trip_vehicle_id")
        val TRIP_ROUTE_ID = stringPreferencesKey("trip_route_id")
        val TRIP_START_DATE = stringPreferencesKey("trip_start_date")
        val TRIP_STARTED_AT = longPreferencesKey("trip_started_at")
        val TRIP_DRIVER_ID = stringPreferencesKey("trip_driver_id")
        val TRIP_SERVER_URL = stringPreferencesKey("trip_server_url")

        /** An [OccupancyStatus] name. */
        val TRIP_OCCUPANCY = stringPreferencesKey("trip_occupancy")

        /** [TripMark] names. */
        val TRIP_MARKS = stringSetPreferencesKey("trip_marks")
        val TRIP_SENT_COUNT = intPreferencesKey("trip_sent_count")

        /** A JSON list of [UnconfirmedEnd], oldest first. */
        val UNCONFIRMED_ENDS = stringPreferencesKey("unconfirmed_ends")
        /** A JSON list of recent route IDs, newest first. */
        val RECENT_ROUTES = stringPreferencesKey("recent_routes_json")
        val LEGACY_RECENT_ROUTES = stringPreferencesKey("recent_routes")

        /** Written only by the build before the split; read once to restore an in-progress trip. */
        val LEGACY_LOCATION_TRIP_ID = stringPreferencesKey("trip_location_id")

        /**
         * The single end of the builds before ends were kept per driver: read as one more end, and
         * moved into [UNCONFIRMED_ENDS] by the next write to the ends.
         */
        val LEGACY_UNCONFIRMED_END_TRIP_DB_ID = longPreferencesKey("unconfirmed_end_trip_db_id")
        val LEGACY_UNCONFIRMED_END_DRIVER_ID = stringPreferencesKey("unconfirmed_end_driver_id")
    }

    private val json = Json { ignoreUnknownKeys = true }
    private val endsSerializer = ListSerializer(UnconfirmedEnd.serializer())
    private val recentRoutesSerializer = ListSerializer(String.serializer())
    private val safeData: Flow<Preferences> = dataStore.data.retryWithEmptyOnIoFailure(TAG, "the trip state")

    override val activeTrip: Flow<ActiveTrip?> = safeData.map { it.toActiveTrip() }

    override suspend fun readActiveTrip(): ActiveTrip? = dataStore.data.first().toActiveTrip()

    private fun Preferences.toActiveTrip(): ActiveTrip? {
        val tripDbId = this[Keys.TRIP_DB_ID]
        val vehicleId = this[Keys.TRIP_VEHICLE_ID]
        val routeId = this[Keys.TRIP_ROUTE_ID]
        val startedAt = this[Keys.TRIP_STARTED_AT]
        return if (tripDbId != null && vehicleId != null && routeId != null && startedAt != null) {
            ActiveTrip(
                tripDbId = tripDbId,
                // A trip saved by the build before the split has no gtfs key; recover the id the
                // driver entered from the legacy key instead of silently dropping it.
                gtfsTripId = this[Keys.TRIP_GTFS_TRIP_ID]
                    ?: legacyGtfsTripId(this[Keys.LEGACY_LOCATION_TRIP_ID], routeId),
                vehicleId = vehicleId,
                // New saves are already trimmed (TripRepository.start); the old build's were not.
                routeId = routeId.trim(),
                startDate = this[Keys.TRIP_START_DATE] ?: serviceDate(startedAt, zone),
                startedAtEpochSec = startedAt,
                driverId = this[Keys.TRIP_DRIVER_ID],
                serverUrl = this[Keys.TRIP_SERVER_URL],
                occupancy = this[Keys.TRIP_OCCUPANCY]?.let { name -> OccupancyStatus.entries.firstOrNull { it.name == name } },
            )
        } else {
            null
        }
    }

    override val unconfirmedEnds: Flow<List<UnconfirmedEnd>> = safeData.map { it.unconfirmedEnds() }

    override val recentRoutes: Flow<List<String>> = safeData.map { it.readRecentRoutes() }

    override suspend fun saveActiveTrip(trip: ActiveTrip) {
        dataStore.edit { prefs ->
            prefs[Keys.TRIP_DB_ID] = trip.tripDbId
            prefs[Keys.TRIP_GTFS_TRIP_ID] = trip.gtfsTripId
            prefs[Keys.TRIP_VEHICLE_ID] = trip.vehicleId
            prefs[Keys.TRIP_ROUTE_ID] = trip.routeId
            prefs[Keys.TRIP_START_DATE] = trip.startDate
            prefs[Keys.TRIP_STARTED_AT] = trip.startedAtEpochSec
            if (trip.driverId != null) {
                prefs[Keys.TRIP_DRIVER_ID] = trip.driverId
            } else {
                prefs.remove(Keys.TRIP_DRIVER_ID)
            }
            if (trip.serverUrl != null) {
                prefs[Keys.TRIP_SERVER_URL] = trip.serverUrl
            } else {
                prefs.remove(Keys.TRIP_SERVER_URL)
            }
            prefs.writeOccupancy(trip.occupancy)
            prefs.remove(Keys.TRIP_MARKS)
            prefs.remove(Keys.TRIP_SENT_COUNT)
        }
    }

    override suspend fun clearActiveTrip() {
        dataStore.edit { it.removeActiveTrip() }
    }

    override suspend fun setOccupancy(tripDbId: Long, occupancy: OccupancyStatus?) {
        dataStore.edit { prefs ->
            if (prefs[Keys.TRIP_DB_ID] == tripDbId) prefs.writeOccupancy(occupancy)
        }
    }

    private fun MutablePreferences.writeOccupancy(occupancy: OccupancyStatus?) {
        if (occupancy != null) {
            this[Keys.TRIP_OCCUPANCY] = occupancy.name
        } else {
            remove(Keys.TRIP_OCCUPANCY)
        }
    }

    override suspend fun marks(tripDbId: Long): Set<TripMark> {
        val prefs = dataStore.data.first()
        val names = prefs[Keys.TRIP_MARKS]?.takeIf { prefs[Keys.TRIP_DB_ID] == tripDbId }.orEmpty()
        return TripMark.entries.filterTo(mutableSetOf()) { it.name in names }
    }

    override suspend fun addMark(tripDbId: Long, mark: TripMark) {
        dataStore.edit { prefs ->
            if (prefs[Keys.TRIP_DB_ID] == tripDbId) prefs[Keys.TRIP_MARKS] = prefs[Keys.TRIP_MARKS].orEmpty() + mark.name
        }
    }

    override suspend fun sentCount(tripDbId: Long): Int {
        val prefs = safeData.first()
        return prefs[Keys.TRIP_SENT_COUNT]?.takeIf { prefs[Keys.TRIP_DB_ID] == tripDbId } ?: 0
    }

    override suspend fun saveSentCount(tripDbId: Long, count: Int) {
        dataStore.edit { prefs ->
            if (prefs[Keys.TRIP_DB_ID] == tripDbId) prefs[Keys.TRIP_SENT_COUNT] = count
        }
    }

    override suspend fun addToSentCount(tripDbId: Long, reports: Int) {
        dataStore.edit { prefs ->
            if (prefs[Keys.TRIP_DB_ID] == tripDbId) prefs[Keys.TRIP_SENT_COUNT] = (prefs[Keys.TRIP_SENT_COUNT] ?: 0) + reports
        }
    }

    override suspend fun endActiveTripLocally(signedInDriverId: String?) {
        dataStore.edit { prefs ->
            prefs[Keys.TRIP_DB_ID]?.let { tripDbId ->
                val owner = prefs[Keys.TRIP_DRIVER_ID] ?: signedInDriverId
                val ends = prefs.unconfirmedEnds()
                val end = UnconfirmedEnd(tripDbId, owner, now(), prefs[Keys.TRIP_SERVER_URL])
                prefs.writeUnconfirmedEnds(if (ends.any { it.sameTrip(end) }) ends else ends + end)
            }
            prefs.removeActiveTrip()
        }
    }

    override suspend fun clearUnconfirmedEnd(end: UnconfirmedEnd) {
        dataStore.edit { prefs ->
            prefs.writeUnconfirmedEnds(prefs.unconfirmedEnds().filterNot { it.sameTrip(end) })
        }
    }

    /** The stored ends, after the one an older build left in its single slot, if there is one. */
    private fun Preferences.unconfirmedEnds(): List<UnconfirmedEnd> {
        val ends = this[Keys.UNCONFIRMED_ENDS]?.let(::decodeEnds).orEmpty()
        val legacy = this[Keys.LEGACY_UNCONFIRMED_END_TRIP_DB_ID]
            ?.let { UnconfirmedEnd(it, this[Keys.LEGACY_UNCONFIRMED_END_DRIVER_ID]) }
        return listOfNotNull(legacy) + ends
    }

    private fun decodeEnds(value: String): List<UnconfirmedEnd> = try {
        json.decodeFromString(endsSerializer, value)
    } catch (e: IllegalArgumentException) {
        // Not JSON, or not a list of ends. Only a bug could write such a value, and reading it as
        // no ends beats failing every read of the trip state from app start on.
        AppLog.w(TAG, "Could not read the trips ended on this phone only", e)
        emptyList()
    }

    /** Stores [ends] as every end there is, emptying the old single slot. */
    private fun MutablePreferences.writeUnconfirmedEnds(ends: List<UnconfirmedEnd>) {
        if (ends.isEmpty()) {
            remove(Keys.UNCONFIRMED_ENDS)
        } else {
            this[Keys.UNCONFIRMED_ENDS] = json.encodeToString(endsSerializer, ends)
        }
        remove(Keys.LEGACY_UNCONFIRMED_END_TRIP_DB_ID)
        remove(Keys.LEGACY_UNCONFIRMED_END_DRIVER_ID)
    }

    private fun MutablePreferences.removeActiveTrip() {
        remove(Keys.TRIP_DB_ID)
        remove(Keys.TRIP_GTFS_TRIP_ID)
        remove(Keys.TRIP_VEHICLE_ID)
        remove(Keys.TRIP_ROUTE_ID)
        remove(Keys.TRIP_START_DATE)
        remove(Keys.TRIP_STARTED_AT)
        remove(Keys.TRIP_DRIVER_ID)
        remove(Keys.TRIP_SERVER_URL)
        remove(Keys.TRIP_OCCUPANCY)
        remove(Keys.TRIP_MARKS)
        remove(Keys.TRIP_SENT_COUNT)
        remove(Keys.LEGACY_LOCATION_TRIP_ID)
    }

    override suspend fun addRecentRoute(routeId: String) {
        if (routeId.isEmpty()) return
        dataStore.edit { prefs ->
            val current = prefs.readRecentRoutes()
            val updated = (listOf(routeId) + current.filter { it != routeId }).take(5)
            prefs[Keys.RECENT_ROUTES] = json.encodeToString(recentRoutesSerializer, updated)
            prefs.remove(Keys.LEGACY_RECENT_ROUTES)
        }
    }

    private fun Preferences.readRecentRoutes(): List<String> {
        val stored = this[Keys.RECENT_ROUTES]
            ?: return this[Keys.LEGACY_RECENT_ROUTES]?.split('|')?.filter { it.isNotEmpty() }.orEmpty()
        return try {
            json.decodeFromString(recentRoutesSerializer, stored)
        } catch (e: IllegalArgumentException) {
            AppLog.w(TAG, "Could not read recent routes", e)
            emptyList()
        }
    }
}
