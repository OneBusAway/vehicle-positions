package org.onebusaway.vehicletracker.data

import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonObject
import org.onebusaway.vehicletracker.engine.TripGeometry
import java.io.File
import java.io.FileOutputStream
import java.nio.file.Files
import java.nio.file.StandardCopyOption

private const val TAG = "TripGeometryStore"

/**
 * The active trip's shape, stops and thresholds, kept on the phone so that judging adherence needs
 * no network and survives a relaunch.
 */
interface TripGeometryStore {
    suspend fun save(geometry: TripGeometry, trip: ActiveTrip? = null)

    /** Null when there is nothing to read: none was saved, or it is in a form this build cannot read. */
    suspend fun load(): TripGeometry?

    /** The stored geometry for [trip], when the timetable and any recorded trip identity match. */
    suspend fun loadFor(trip: ActiveTrip): TripGeometry? = load()?.takeIf { it.matchesSchedule(trip) }

    suspend fun clear()
}

private fun TripGeometry.matchesSchedule(trip: ActiveTrip): Boolean = tripId == trip.gtfsTripId && serviceDate == trip.startDate

@Serializable
private data class StoredTripGeometry(
    val geometry: TripGeometry,
    val tripDbId: Long? = null,
    val serverUrl: String? = null,
)

/**
 * Keeps the geometry as JSON in one file, where iOS keeps `active-trip.json`: a shape is hundreds
 * of points, the wrong size for a Preferences DataStore value. Takes a [File] rather than a
 * `Context` so it can be tested on the JVM, the same trade [DataStoreTripStateStore] makes.
 */
class FileTripGeometryStore(private val file: File) : TripGeometryStore {
    private val json = Json { ignoreUnknownKeys = true }
    private val temp = File("${file.path}.tmp")

    override suspend fun save(geometry: TripGeometry, trip: ActiveTrip?) = withContext(Dispatchers.IO) {
        val storedJson = if (trip == null) {
            json.encodeToString(TripGeometry.serializer(), geometry)
        } else {
            val stored = StoredTripGeometry(geometry, trip.tripDbId, trip.serverUrl)
            json.encodeToString(StoredTripGeometry.serializer(), stored)
        }
        // Written in full beside the real file and then renamed over it, so a crash mid-write
        // leaves the old file or none — never a truncated one.
        FileOutputStream(temp).use { out ->
            out.write(storedJson.toByteArray())
            out.fd.sync()
        }
        Files.move(temp.toPath(), file.toPath(), StandardCopyOption.ATOMIC_MOVE, StandardCopyOption.REPLACE_EXISTING)
        Unit
    }

    override suspend fun load(): TripGeometry? = readStored()?.geometry

    override suspend fun loadFor(trip: ActiveTrip): TripGeometry? {
        val stored = readStored() ?: return null
        val sameDeployment = stored.serverUrl == trip.serverUrl || sameServer(stored.serverUrl, trip.serverUrl)
        if (stored.tripDbId != null && (stored.tripDbId != trip.tripDbId || !sameDeployment)) return null
        return stored.geometry.takeIf { it.matchesSchedule(trip) }
    }

    private suspend fun readStored(): StoredTripGeometry? = withContext(Dispatchers.IO) {
        if (!file.exists()) return@withContext null
        try {
            val contents = json.parseToJsonElement(file.readText()).jsonObject
            if ("geometry" in contents) {
                json.decodeFromJsonElement(StoredTripGeometry.serializer(), contents)
            } else {
                // A build without the active trip identity wrote the geometry directly.
                StoredTripGeometry(json.decodeFromJsonElement(TripGeometry.serializer(), contents))
            }
        } catch (e: Exception) {
            // However it fails, unreadable is as good as absent: the trip still reports and the
            // screen says the schedule is unavailable, where throwing would take the tracking
            // service down on every restart.
            AppLog.w(TAG, "Could not read the stored trip geometry", e)
            null
        }
    }

    override suspend fun clear() = withContext(Dispatchers.IO) {
        file.delete()
        Unit
    }
}
