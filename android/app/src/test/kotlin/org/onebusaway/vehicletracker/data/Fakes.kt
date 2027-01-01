package org.onebusaway.vehicletracker.data

import androidx.datastore.core.DataStore
import androidx.datastore.preferences.core.Preferences
import androidx.datastore.preferences.core.emptyPreferences
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.emitAll
import kotlinx.coroutines.flow.flow
import kotlinx.coroutines.flow.map
import org.onebusaway.vehicletracker.data.api.LocationReportDto
import org.onebusaway.vehicletracker.data.map.MapFileSource
import org.onebusaway.vehicletracker.data.map.MapFileState
import org.onebusaway.vehicletracker.engine.TripGeometry
import org.onebusaway.vehicletracker.service.ServiceController
import java.io.IOException
import java.security.GeneralSecurityException
import java.util.Base64
import java.util.Collections

/** Stands in for storage that cannot be read or written at all, so the failure paths are reachable. */
class FailingDataStore(private val failure: Throwable) : DataStore<Preferences> {
    override val data: Flow<Preferences> = flow { throw failure }
    override suspend fun updateData(transform: suspend (Preferences) -> Preferences): Preferences = throw failure
}

/** Preferences in memory that throw [IOException] for the first [failures] reads, then serve stored writes. */
class FlakyDataStore(private var failures: Int) : DataStore<Preferences> {
    private val stored = MutableStateFlow(emptyPreferences())
    override val data: Flow<Preferences> = flow {
        if (failures > 0) {
            failures--
            throw IOException("the file can't be read right now")
        }
        emitAll(stored)
    }
    override suspend fun updateData(transform: suspend (Preferences) -> Preferences): Preferences =
        transform(stored.value).also { stored.value = it }
}

/**
 * Preferences in memory whose reader can be made to fail after it has read: [breakReads] fails the read in progress
 * and the next ones, as storage that goes away for a while does, and the read after those serves what is stored.
 */
class BreakingDataStore : DataStore<Preferences> {
    private val stored = MutableStateFlow(emptyPreferences())
    private val breaks = MutableStateFlow(0)
    private var failures = 0
    override val data: Flow<Preferences> = flow {
        if (failures > 0) {
            failures--
            throw IOException("the file can't be read right now")
        }
        val since = breaks.value
        emitAll(
            combine(stored, breaks) { prefs, now ->
                if (now != since) throw IOException("the file can't be read right now")
                prefs
            },
        )
    }

    /** Fails the read in progress, and the [times] - 1 after it. */
    fun breakReads(times: Int = 1) {
        failures = times - 1
        breaks.value++
    }

    override suspend fun updateData(transform: suspend (Preferences) -> Preferences): Preferences =
        transform(stored.value).also { stored.value = it }
}

/**
 * Stands in for [KeystoreCryptor] so session and migration logic runs on the JVM, where CI
 * actually executes it.
 *
 * It reverses the value rather than just tagging it, so a test can assert that the plaintext
 * token never appears in the bytes on disk, and [decrypt] rejects anything it did not produce,
 * so a token written in the clear cannot read back as if it had been encrypted.
 */
class FakeCryptor : Cryptor {
    var failEncrypt = false
    var failDecrypt = false

    /**
     * Thrown from [encrypt] when [failEncrypt] is set. Set it to a `ProviderException` to stand in
     * for a device whose Keystore reports failures as an unchecked exception.
     */
    var encryptFailure: Exception = GeneralSecurityException("keystore unavailable")

    /** The name of the thread each [decrypt] ran on. */
    val decryptedOn: MutableList<String> = Collections.synchronizedList(mutableListOf())

    // Thrown raw, the way the Keystore itself does. Normalising here instead would make the store
    // tests pass whether or not KeystoreCryptor converts anything, which is no test at all.
    override fun encrypt(plaintext: String): String {
        if (failEncrypt) throw encryptFailure
        return PREFIX + plaintext.reversed()
    }

    override fun decrypt(ciphertext: String): String {
        decryptedOn += Thread.currentThread().name
        if (failDecrypt) throw GeneralSecurityException("key no longer usable")
        if (!ciphertext.startsWith(PREFIX)) throw GeneralSecurityException("not ciphertext")
        return ciphertext.removePrefix(PREFIX).reversed()
    }

    private companion object {
        const val PREFIX = "enc:"
    }
}

class FakeMapFileSource : MapFileSource {
    override val state = MutableStateFlow<MapFileState>(MapFileState.None)
}

/** Device management as the platform reports it: [state] is what the agency sets now, and setting it is a change. */
class FakeManagedServerSource : ManagedServerSource {
    val state = MutableStateFlow(ManagedServer(url = null, invalid = false))
    override val server = state
}

class FakeSessionStore : SessionStore {
    val state = MutableStateFlow(Session(serverUrl = null, token = null, issuedAtEpochSec = null))
    override val session = state

    /** Thrown raw from [clearToken] and [clearTokenAndEmail], as `DataStore.edit` throws it. */
    var clearFailure: Exception? = null

    override suspend fun saveLogin(serverUrl: String, email: String, tokens: IssuedTokens) {
        state.value = Session(
            serverUrl = serverUrl,
            token = tokens.accessToken,
            issuedAtEpochSec = tokens.issuedAtEpochSec,
            refreshToken = tokens.refreshToken,
            accessExpiresAtEpochSec = tokens.accessExpiresAtEpochSec,
            email = email,
        )
    }
    /** Saves nothing once the session that spent the token is gone, as [EncryptedSessionStore] does. */
    override suspend fun saveRefreshed(tokens: IssuedTokens, spentRefreshToken: String) {
        if (state.value.token == null || state.value.refreshToken != spentRefreshToken) return
        state.value = state.value.copy(
            token = tokens.accessToken,
            issuedAtEpochSec = tokens.issuedAtEpochSec,
            refreshToken = tokens.refreshToken,
            accessExpiresAtEpochSec = tokens.accessExpiresAtEpochSec,
        )
    }
    /** Removes only [spent], as [EncryptedSessionStore] does. */
    override suspend fun dropRefreshToken(spent: String) {
        if (state.value.refreshToken == spent) state.value = state.value.copy(refreshToken = null)
    }
    override suspend fun clearToken() {
        clearFailure?.let { throw it }
        state.value = state.value.copy(token = null, issuedAtEpochSec = null, refreshToken = null, accessExpiresAtEpochSec = null)
    }
    override suspend fun clearTokenAndEmail() {
        clearToken()
        state.value = state.value.copy(email = null)
    }
}

/** A token shaped like the server's JWT, carrying [sub] and [role]; the phone never checks its signature. */
fun jwtFor(sub: String, role: String = "driver"): String {
    val encoder = Base64.getUrlEncoder().withoutPadding()
    fun part(json: String) = encoder.encodeToString(json.toByteArray())
    return part("""{"alg":"HS256","typ":"JWT"}""") + "." + part("""{"sub":"$sub","role":"$role","exp":4102444800}""") + ".signature"
}

fun signedInAs(sub: String) = FakeSessionStore().apply { state.value = Session("http://localhost/", jwtFor(sub), 0L) }

class FakeTripStateStore : TripStateStore {
    val tripState = MutableStateFlow<ActiveTrip?>(null)
    val routesState = MutableStateFlow<List<String>>(emptyList())
    val unconfirmedEndsState = MutableStateFlow<List<UnconfirmedEnd>>(emptyList())

    /** How many reads of the trip still fail, as the real store's do while its file can't be read. */
    var readFailures = 0

    /** How many reads fail after the next one that works: a second failure, for the caller that reads next. */
    var readFailuresAfterAGoodRead = 0

    /** As the real store's flow does, it answers a read that fails as no trip. */
    override val activeTrip: Flow<ActiveTrip?> = tripState.map { if (readFailures > 0) null else it }
    override suspend fun readActiveTrip(): ActiveTrip? {
        if (readFailures > 0) {
            readFailures--
            throw IOException("the file can't be read right now")
        }
        readFailures = readFailuresAfterAGoodRead
        readFailuresAfterAGoodRead = 0
        return tripState.value
    }
    override val unconfirmedEnds = unconfirmedEndsState
    override val recentRoutes = routesState
    /** A saved trip starts with no marks and no count, even one with the id of the trip before, as in [DataStoreTripStateStore]. */
    override suspend fun saveActiveTrip(trip: ActiveTrip) {
        tripState.value = trip
        marksState = null
        sentState = null
    }
    override suspend fun clearActiveTrip() { tripState.value = null }

    /** Writes only to the trip that is still active, as [DataStoreTripStateStore] does. */
    override suspend fun setOccupancy(tripDbId: Long, occupancy: OccupancyStatus?) {
        tripState.value?.takeIf { it.tripDbId == tripDbId }?.let { tripState.value = it.copy(occupancy = occupancy) }
    }

    /** The trip id and its marks. Read and written for the stored trip only, as [DataStoreTripStateStore] does. */
    var marksState: Pair<Long, Set<TripMark>>? = null
    override suspend fun marks(tripDbId: Long): Set<TripMark> =
        marksState?.takeIf { (id, _) -> id == tripDbId && tripState.value?.tripDbId == tripDbId }?.second.orEmpty()
    override suspend fun addMark(tripDbId: Long, mark: TripMark) {
        if (tripState.value?.tripDbId == tripDbId) marksState = tripDbId to marks(tripDbId) + mark
    }

    /** The trip id and its count. Read and written for the stored trip only, as [DataStoreTripStateStore] does. */
    var sentState: Pair<Long, Int>? = null
    override suspend fun sentCount(tripDbId: Long): Int =
        sentState?.takeIf { (id, _) -> id == tripDbId && tripState.value?.tripDbId == tripDbId }?.second ?: 0
    override suspend fun saveSentCount(tripDbId: Long, count: Int) {
        if (tripState.value?.tripDbId == tripDbId) sentState = tripDbId to count
    }
    override suspend fun addToSentCount(tripDbId: Long, reports: Int) = saveSentCount(tripDbId, sentCount(tripDbId) + reports)

    /** Keeps the end under the trip's own driver and server, as [DataStoreTripStateStore] does. */
    override suspend fun endActiveTripLocally(signedInDriverId: String?) {
        tripState.value?.let { trip ->
            val end = UnconfirmedEnd(trip.tripDbId, trip.driverId ?: signedInDriverId, serverUrl = trip.serverUrl)
            if (unconfirmedEndsState.value.none { it.sameTrip(end) }) {
                unconfirmedEndsState.value += end
            }
        }
        tripState.value = null
    }
    override suspend fun clearUnconfirmedEnd(end: UnconfirmedEnd) {
        unconfirmedEndsState.value = unconfirmedEndsState.value.filterNot { it.sameTrip(end) }
    }
    override suspend fun addRecentRoute(routeId: String) {
        routesState.value = (listOf(routeId) + routesState.value.filter { it != routeId }).take(5)
    }
}

class FakeVehiclePrefsStore : VehiclePrefsStore {
    val favoritesState = MutableStateFlow<Set<String>>(emptySet())
    val recentsState = MutableStateFlow<List<String>>(emptyList())
    override val favorites = favoritesState
    override val recents = recentsState
    override suspend fun toggleFavorite(vehicleId: String) {
        val current = favoritesState.value
        favoritesState.value = if (vehicleId in current) current - vehicleId else current + vehicleId
    }
    override suspend fun recordUse(vehicleId: String) {
        recentsState.value = (listOf(vehicleId) + recentsState.value.filter { it != vehicleId }).take(5)
    }
}

class FakeTripGeometryStore : TripGeometryStore {
    var stored: TripGeometry? = null
    override suspend fun save(geometry: TripGeometry, trip: ActiveTrip?) { stored = geometry }
    override suspend fun load() = stored
    override suspend fun clear() { stored = null }
}

class FakeServiceController : ServiceController {
    var startCount = 0
    var stopCount = 0

    /** Thrown by each [startTracking] after it is counted, as Android throws when it refuses the start. */
    var startFailure: RuntimeException? = null
    override fun startTracking() {
        startCount++
        startFailure?.let { throw it }
    }

    /** How many of [startCount] were for a trip just started. */
    var newTripStartCount = 0
    override fun startTrackingNewTrip() {
        newTripStartCount++
        startTracking()
    }
    override fun stopTracking() { stopCount++ }

    var askCount = 0
    override fun askToResume() { askCount++ }
}

/**
 * An [OfflineFixQueue] in memory, oldest first. [contents] follows the calls through the interface, not changes made
 * to [queued] or [owner] directly.
 */
class FakeOfflineFixQueue : OfflineFixQueue {
    val queued = ArrayDeque<org.onebusaway.vehicletracker.data.api.LocationReportDto>()
    override suspend fun add(report: org.onebusaway.vehicletracker.data.api.LocationReportDto) {
        queued.addLast(report)
        publish()
    }
    override suspend fun oldest(max: Int) = queued.take(max)
    override suspend fun oldestForUpload(max: Int, account: String, nowEpochSec: Long): List<LocationReportDto>? {
        if (owner != account) return null
        queued.removeAll { tooOldToUpload(it.timestamp, nowEpochSec) }
        publish()
        return queued.take(max)
    }
    override suspend fun remove(fixes: List<org.onebusaway.vehicletracker.data.api.LocationReportDto>) {
        fixes.forEach { if (queued.firstOrNull() == it) queued.removeFirst() }
        publish()
    }
    var owner: String? = null
    override suspend fun claimFor(account: String) {
        if (owner != account) queued.clear()
        owner = account
        publish()
    }
    override suspend fun claimIfUnowned(account: String) {
        if (owner == null) owner = account
        publish()
    }
    override suspend fun owner() = owner

    private val held = MutableStateFlow(QueueContents(emptyList(), null))
    override val contents = held.asStateFlow()
    private fun publish() {
        held.value = QueueContents(queued.map { it.timestamp }, owner)
    }
}
