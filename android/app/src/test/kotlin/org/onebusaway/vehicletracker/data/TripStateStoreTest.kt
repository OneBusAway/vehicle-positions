package org.onebusaway.vehicletracker.data

import androidx.datastore.core.CorruptionException
import androidx.datastore.core.DataStore
import androidx.datastore.preferences.core.PreferenceDataStoreFactory
import androidx.datastore.preferences.core.Preferences
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.intPreferencesKey
import androidx.datastore.preferences.core.longPreferencesKey
import androidx.datastore.preferences.core.stringPreferencesKey
import androidx.datastore.preferences.core.stringSetPreferencesKey
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.cancel
import kotlinx.coroutines.cancelAndJoin
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.toList
import kotlinx.coroutines.launch
import kotlinx.coroutines.test.UnconfinedTestDispatcher
import kotlinx.coroutines.test.advanceTimeBy
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.File
import java.io.IOException
import java.time.ZoneId
import kotlin.time.Duration.Companion.milliseconds
import kotlin.time.Duration.Companion.seconds

/**
 * Exercises [DataStoreTripStateStore] against a real file-backed DataStore, including trips
 * written by the build before gtfsTripId/startDate were split out of `trip_location_id`.
 */
class TripStateStoreTest {
    @get:Rule val tempFolder = TemporaryFolder()

    private val scopes = mutableListOf<CoroutineScope>()
    private val nairobi = ZoneId.of("Africa/Nairobi")

    @After fun tearDown() = scopes.forEach { it.cancel() }

    /** DataStore allows one live instance per file, so every test gets its own file and scope. */
    private fun newDataStore(): DataStore<Preferences> = PreferenceDataStoreFactory.create(
        scope = CoroutineScope(Job() + Dispatchers.IO).also { scopes += it },
        produceFile = { File(tempFolder.newFolder(), "trip_state.preferences_pb") },
    )

    /** Writes the keys exactly as the previous app build did. */
    private suspend fun seedLegacyTrip(dataStore: DataStore<Preferences>, locationTripId: String, routeId: String) {
        dataStore.edit { prefs ->
            prefs[longPreferencesKey("trip_db_id")] = 7L
            prefs[stringPreferencesKey("trip_location_id")] = locationTripId
            prefs[stringPreferencesKey("trip_vehicle_id")] = "bus-1"
            prefs[stringPreferencesKey("trip_route_id")] = routeId
            // 2026-08-04T23:30:00Z, already 2026-08-05 in Nairobi.
            prefs[longPreferencesKey("trip_started_at")] = 1_785_886_200L
        }
    }

    @Test fun `a saved trip reads back unchanged`() = runTest {
        val store = DataStoreTripStateStore(newDataStore(), nairobi)
        val trip = ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260804", 100L, driverId = "1", serverUrl = "https://tracker.example.org/")

        store.saveActiveTrip(trip)

        assertEquals(trip, store.activeTrip.first())
    }

    @Test fun `a trip's server goes with it`() = runTest {
        val dataStore = newDataStore()
        val store = DataStoreTripStateStore(dataStore, nairobi)
        store.saveActiveTrip(ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260804", 100L, serverUrl = "https://a.example.org/"))

        store.saveActiveTrip(ActiveTrip(8L, "trip-0900", "bus-1", "5", "20260804", 200L, serverUrl = null))
        assertNull("not the earlier trip's server", store.activeTrip.first()!!.serverUrl)

        store.saveActiveTrip(ActiveTrip(9L, "trip-0930", "bus-1", "5", "20260804", 300L, serverUrl = "https://a.example.org/"))
        store.clearActiveTrip()
        assertFalse(dataStore.data.first().contains(stringPreferencesKey("trip_server_url")))
    }

    @Test fun `recent routes preserve a GTFS route id containing the legacy separator`() = runTest {
        val dataStore = newDataStore()
        dataStore.edit { it[stringPreferencesKey("recent_routes")] = "R2|R1" }
        val store = DataStoreTripStateStore(dataStore, nairobi)
        assertEquals(listOf("R2", "R1"), store.recentRoutes.first())

        store.addRecentRoute("R|2")

        assertEquals(listOf("R|2", "R2", "R1"), DataStoreTripStateStore(dataStore, nairobi).recentRoutes.first())
    }

    @Test fun `a trip saved before drivers were recorded reads back with no driver`() = runTest {
        val dataStore = newDataStore()
        // A trip in progress when the phone is updated: every key but trip_driver_id.
        dataStore.edit { prefs ->
            prefs[longPreferencesKey("trip_db_id")] = 7L
            prefs[stringPreferencesKey("trip_gtfs_trip_id")] = "trip-0830"
            prefs[stringPreferencesKey("trip_vehicle_id")] = "bus-1"
            prefs[stringPreferencesKey("trip_route_id")] = "5"
            prefs[stringPreferencesKey("trip_start_date")] = "20260804"
            prefs[longPreferencesKey("trip_started_at")] = 100L
        }

        val trip = DataStoreTripStateStore(dataStore, nairobi).activeTrip.first()

        assertEquals(ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260804", 100L, driverId = null), trip)
    }

    @Test fun `a trip saved with no driver does not keep an earlier trip's driver`() = runTest {
        val store = DataStoreTripStateStore(newDataStore(), nairobi)
        store.saveActiveTrip(ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260804", 100L, driverId = "1"))

        store.saveActiveTrip(ActiveTrip(8L, "trip-0900", "bus-1", "5", "20260804", 200L, driverId = null))

        assertNull(store.activeTrip.first()!!.driverId)
    }

    @Test fun `clearing a trip removes its driver too`() = runTest {
        val dataStore = newDataStore()
        val store = DataStoreTripStateStore(dataStore, nairobi)
        store.saveActiveTrip(ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260804", 100L, driverId = "1"))

        store.clearActiveTrip()

        assertFalse(dataStore.data.first().contains(stringPreferencesKey("trip_driver_id")))
    }

    @Test fun `a legacy trip keeps the GTFS trip id the driver entered`() = runTest {
        val dataStore = newDataStore()
        seedLegacyTrip(dataStore, locationTripId = "trip-0830", routeId = "5")

        val trip = DataStoreTripStateStore(dataStore, nairobi).activeTrip.first()

        assertEquals(ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260805", 1_785_886_200L), trip)
    }

    @Test fun `a legacy route-only trip does not report the route as a trip id`() = runTest {
        val dataStore = newDataStore()
        seedLegacyTrip(dataStore, locationTripId = "5", routeId = "5")

        val trip = DataStoreTripStateStore(dataStore, nairobi).activeTrip.first()!!

        assertEquals("", trip.gtfsTripId)
        assertEquals("5", trip.routeId)
    }

    @Test fun `legacy ids are trimmed because the old build never trimmed them`() = runTest {
        val dataStore = newDataStore()
        seedLegacyTrip(dataStore, locationTripId = " trip-0830 ", routeId = "5 ")

        val trip = DataStoreTripStateStore(dataStore, nairobi).activeTrip.first()!!

        assertEquals("trip-0830", trip.gtfsTripId)
        assertEquals("5", trip.routeId)
    }

    @Test fun `clearing a legacy trip removes the legacy key too`() = runTest {
        val dataStore = newDataStore()
        seedLegacyTrip(dataStore, locationTripId = "trip-0830", routeId = "5")
        val store = DataStoreTripStateStore(dataStore, nairobi)

        store.clearActiveTrip()

        assertNull(store.activeTrip.first())
        assertFalse(dataStore.data.first().contains(stringPreferencesKey("trip_location_id")))
    }

    /** When the trips below are ended on this phone, by the store's clock. */
    private val endedAt = 1_790_000_000L

    /** Starts trip [tripDbId] as [startedBy], then ends it on this phone only while [signedIn] is signed in. */
    private suspend fun TripStateStore.endLocally(tripDbId: Long, startedBy: String?, signedIn: String? = startedBy) {
        saveActiveTrip(ActiveTrip(tripDbId, "trip-0830", "bus-1", "5", "20260804", 100L, driverId = startedBy))
        endActiveTripLocally(signedInDriverId = signedIn)
    }

    @Test fun `a trip ended on this phone keeps its server id and driver until the end is confirmed`() = runTest {
        val dataStore = newDataStore()
        val store = DataStoreTripStateStore(dataStore, nairobi, now = { endedAt })

        store.endLocally(7L, startedBy = "2")

        assertNull(store.activeTrip.first())
        assertEquals(listOf(UnconfirmedEnd(7L, "2", endedAt)), store.unconfirmedEnds.first())

        store.clearUnconfirmedEnd(UnconfirmedEnd(7L, "2"))

        assertEquals(emptyList<UnconfirmedEnd>(), store.unconfirmedEnds.first())
        assertFalse(dataStore.data.first().contains(stringPreferencesKey("unconfirmed_ends")))
    }

    @Test fun `a trip ended on this phone keeps the server it is open on with its end`() = runTest {
        val store = DataStoreTripStateStore(newDataStore(), nairobi, now = { endedAt })
        store.saveActiveTrip(
            ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260804", 100L, driverId = "2", serverUrl = "https://a.example.org/"),
        )

        store.endActiveTripLocally(signedInDriverId = "2")

        assertEquals(listOf(UnconfirmedEnd(7L, "2", endedAt, "https://a.example.org/")), store.unconfirmedEnds.first())
    }

    @Test fun `local trip ends with the same id are kept separately for each server`() = runTest {
        val store = DataStoreTripStateStore(newDataStore(), nairobi, now = { endedAt })
        val firstServer = "https://a.example.org/"
        val secondServer = "https://b.example.org/"
        for (server in listOf(firstServer, secondServer)) {
            store.saveActiveTrip(ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260804", 100L, driverId = "2", serverUrl = server))
            store.endActiveTripLocally(signedInDriverId = "2")
        }

        val first = UnconfirmedEnd(7L, "2", endedAt, firstServer)
        val second = UnconfirmedEnd(7L, "2", endedAt, secondServer)
        assertEquals(listOf(first, second), store.unconfirmedEnds.first())

        store.clearUnconfirmedEnd(first.copy(serverUrl = firstServer.trimEnd('/')))

        assertEquals(listOf(second), store.unconfirmedEnds.first())
    }

    @Test fun `a second driver's end on this phone does not replace the first's`() = runTest {
        val store = DataStoreTripStateStore(newDataStore(), nairobi, now = { endedAt })

        store.endLocally(7L, startedBy = "1")
        store.endLocally(8L, startedBy = "2")

        assertEquals(listOf(UnconfirmedEnd(7L, "1", endedAt), UnconfirmedEnd(8L, "2", endedAt)), store.unconfirmedEnds.first())
    }

    @Test fun `a trip ended after another driver signs in is kept under the driver who started it`() = runTest {
        val store = DataStoreTripStateStore(newDataStore(), nairobi, now = { endedAt })

        store.endLocally(7L, startedBy = "1", signedIn = "2")

        assertEquals(listOf(UnconfirmedEnd(7L, "1", endedAt)), store.unconfirmedEnds.first())
    }

    @Test fun `a trip saved before drivers were recorded is kept under the driver signed in`() = runTest {
        val store = DataStoreTripStateStore(newDataStore(), nairobi, now = { endedAt })

        store.endLocally(7L, startedBy = null, signedIn = "2")

        assertEquals(listOf(UnconfirmedEnd(7L, "2", endedAt)), store.unconfirmedEnds.first())
    }

    @Test fun `a trip ended with no readable driver does not keep an earlier driver`() = runTest {
        val dataStore = newDataStore()
        val store = DataStoreTripStateStore(dataStore, nairobi, now = { endedAt })
        // Left behind by hand, as a write that never cleared it would.
        dataStore.edit { it[stringPreferencesKey("unconfirmed_end_driver_id")] = "1" }

        store.endLocally(7L, startedBy = null, signedIn = null)

        assertEquals(listOf(UnconfirmedEnd(7L, null, endedAt)), store.unconfirmedEnds.first())
    }

    @Test fun `an end stored before drivers were recorded reads back without a driver`() = runTest {
        val dataStore = newDataStore()
        dataStore.edit { it[longPreferencesKey("unconfirmed_end_trip_db_id")] = 7L }

        assertEquals(listOf(UnconfirmedEnd(7L, null)), DataStoreTripStateStore(dataStore, nairobi).unconfirmedEnds.first())
    }

    @Test fun `an end kept before its time was kept reads back without one`() = runTest {
        val dataStore = newDataStore()
        dataStore.edit { it[stringPreferencesKey("unconfirmed_ends")] = """[{"tripDbId":7,"driverId":"2"}]""" }

        assertEquals(listOf(UnconfirmedEnd(7L, "2", endedAtEpochSec = null)), DataStoreTripStateStore(dataStore, nairobi).unconfirmedEnds.first())
    }

    @Test fun `an end left in the old single slot survives the next end on this phone`() = runTest {
        val dataStore = newDataStore()
        // As the build before ends were kept per driver wrote it.
        dataStore.edit { prefs ->
            prefs[longPreferencesKey("unconfirmed_end_trip_db_id")] = 7L
            prefs[stringPreferencesKey("unconfirmed_end_driver_id")] = "1"
        }
        val store = DataStoreTripStateStore(dataStore, nairobi, now = { endedAt })

        assertEquals(listOf(UnconfirmedEnd(7L, "1")), store.unconfirmedEnds.first())

        store.endLocally(8L, startedBy = "2")

        assertEquals(listOf(UnconfirmedEnd(7L, "1"), UnconfirmedEnd(8L, "2", endedAt)), store.unconfirmedEnds.first())
        val prefs = dataStore.data.first()
        assertFalse(prefs.contains(longPreferencesKey("unconfirmed_end_trip_db_id")))
        assertFalse(prefs.contains(stringPreferencesKey("unconfirmed_end_driver_id")))
    }

    @Test fun `confirming an end left in the old single slot clears it`() = runTest {
        val dataStore = newDataStore()
        dataStore.edit { prefs ->
            prefs[longPreferencesKey("unconfirmed_end_trip_db_id")] = 7L
            prefs[stringPreferencesKey("unconfirmed_end_driver_id")] = "1"
        }
        val store = DataStoreTripStateStore(dataStore, nairobi)

        store.clearUnconfirmedEnd(UnconfirmedEnd(7L, "1"))

        assertEquals(emptyList<UnconfirmedEnd>(), store.unconfirmedEnds.first())
    }

    @Test fun `confirming one end clears only that one`() = runTest {
        val store = DataStoreTripStateStore(newDataStore(), nairobi, now = { endedAt })
        store.endLocally(7L, startedBy = "1")
        store.endLocally(8L, startedBy = "2")

        store.clearUnconfirmedEnd(UnconfirmedEnd(7L, "1"))

        assertEquals(listOf(UnconfirmedEnd(8L, "2", endedAt)), store.unconfirmedEnds.first())
    }

    @Test fun `ending the same trip twice keeps one end, at the first time`() = runTest {
        var now = endedAt
        val store = DataStoreTripStateStore(newDataStore(), nairobi, now = { now })

        store.endLocally(7L, startedBy = "1")
        now += 60
        store.endLocally(7L, startedBy = "1")

        assertEquals(listOf(UnconfirmedEnd(7L, "1", endedAt)), store.unconfirmedEnds.first())
    }

    @Test fun `an unreadable list of ends reads as none instead of failing`() = runTest {
        val dataStore = newDataStore()
        dataStore.edit { it[stringPreferencesKey("unconfirmed_ends")] = "not json" }

        assertEquals(emptyList<UnconfirmedEnd>(), DataStoreTripStateStore(dataStore, nairobi).unconfirmedEnds.first())
    }

    @Test fun `ending locally with no stored trip leaves no end to send`() = runTest {
        val store = DataStoreTripStateStore(newDataStore(), nairobi)

        store.endActiveTripLocally(signedInDriverId = "2")

        assertEquals(emptyList<UnconfirmedEnd>(), store.unconfirmedEnds.first())
    }

    @Test fun `legacyGtfsTripId treats a copy of the route id as no trip id`() {
        assertEquals("", legacyGtfsTripId(legacy = "5", routeId = "5"))
        assertEquals("", legacyGtfsTripId(legacy = null, routeId = "5"))
        assertEquals("trip-0830", legacyGtfsTripId(legacy = "trip-0830", routeId = "5"))
    }

    // --- How full the vehicle is, which belongs to the trip ---

    private val trip7 = ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260804", 100L)
    private val occupancyKey = stringPreferencesKey("trip_occupancy")

    @Test fun `occupancy is set, changed and cleared on the active trip`() = runTest {
        val store = DataStoreTripStateStore(newDataStore(), nairobi)
        store.saveActiveTrip(trip7)
        assertNull("nothing is chosen when a trip starts", store.activeTrip.first()!!.occupancy)

        store.setOccupancy(7L, OccupancyStatus.FEW_SEATS_AVAILABLE)
        assertEquals(trip7.copy(occupancy = OccupancyStatus.FEW_SEATS_AVAILABLE), store.activeTrip.first())

        store.setOccupancy(7L, OccupancyStatus.FULL)
        assertEquals(OccupancyStatus.FULL, store.activeTrip.first()!!.occupancy)

        store.setOccupancy(7L, null)
        assertEquals(trip7, store.activeTrip.first())
    }

    @Test fun `occupancy goes with the trip, however it ends`() = runTest {
        val dataStore = newDataStore()
        val store = DataStoreTripStateStore(dataStore, nairobi)

        store.saveActiveTrip(trip7)
        store.setOccupancy(7L, OccupancyStatus.FULL)
        store.clearActiveTrip()
        assertFalse("ended on the server", dataStore.data.first().contains(occupancyKey))

        store.saveActiveTrip(trip7)
        store.setOccupancy(7L, OccupancyStatus.FULL)
        store.endActiveTripLocally(signedInDriverId = "1")
        assertFalse("ended on this phone", dataStore.data.first().contains(occupancyKey))
    }

    @Test fun `the next trip starts with no occupancy`() = runTest {
        val store = DataStoreTripStateStore(newDataStore(), nairobi)
        store.saveActiveTrip(trip7)
        store.setOccupancy(7L, OccupancyStatus.FULL)

        store.saveActiveTrip(ActiveTrip(8L, "trip-0900", "bus-1", "5", "20260804", 200L))

        assertNull(store.activeTrip.first()!!.occupancy)
    }

    @Test fun `a tap that lands after its trip ended writes nothing`() = runTest {
        val dataStore = newDataStore()
        val store = DataStoreTripStateStore(dataStore, nairobi)
        store.saveActiveTrip(trip7)
        store.clearActiveTrip()

        store.setOccupancy(7L, OccupancyStatus.FULL)
        assertNull("the ended trip is not brought back", store.activeTrip.first())
        assertFalse(dataStore.data.first().contains(occupancyKey))

        store.saveActiveTrip(ActiveTrip(8L, "trip-0900", "bus-1", "5", "20260804", 200L))
        store.setOccupancy(7L, OccupancyStatus.FULL)
        assertNull("nor set on the trip after it", store.activeTrip.first()!!.occupancy)
    }

    @Test fun `occupancy is still there after the process is killed`() = runTest {
        val file = File(tempFolder.newFolder(), "trip_state.preferences_pb")
        val before = CoroutineScope(Job() + Dispatchers.IO)
        val store = DataStoreTripStateStore(PreferenceDataStoreFactory.create(scope = before, produceFile = { file }), nairobi)
        store.saveActiveTrip(trip7)
        store.setOccupancy(7L, OccupancyStatus.STANDING_ROOM_ONLY)
        // DataStore takes a file only once the instance before it has let go.
        before.coroutineContext[Job]!!.cancelAndJoin()

        val after = CoroutineScope(Job() + Dispatchers.IO).also { scopes += it }
        val restored = DataStoreTripStateStore(PreferenceDataStoreFactory.create(scope = after, produceFile = { file }), nairobi)

        assertEquals(trip7.copy(occupancy = OccupancyStatus.STANDING_ROOM_ONLY), restored.activeTrip.first())
    }

    // --- What the trip has come to by its last stop, which belongs to it too ---

    private val marksKey = stringSetPreferencesKey("trip_marks")

    @Test fun `the marks are still there after the process is killed`() = runTest {
        val file = File(tempFolder.newFolder(), "trip_state.preferences_pb")
        val before = CoroutineScope(Job() + Dispatchers.IO)
        val store = DataStoreTripStateStore(PreferenceDataStoreFactory.create(scope = before, produceFile = { file }), nairobi)
        store.saveActiveTrip(trip7)
        assertEquals("none when a trip starts, nor on one stored by a build before marks", emptySet<TripMark>(), store.marks(7L))
        store.addMark(7L, TripMark.DRIVEN)
        store.addMark(7L, TripMark.REACHED_LAST_STOP)
        before.coroutineContext[Job]!!.cancelAndJoin()

        val after = CoroutineScope(Job() + Dispatchers.IO).also { scopes += it }
        val restored = DataStoreTripStateStore(PreferenceDataStoreFactory.create(scope = after, produceFile = { file }), nairobi)

        assertEquals(setOf(TripMark.DRIVEN, TripMark.REACHED_LAST_STOP), restored.marks(7L))
        assertEquals("the trip itself reads back as it was", trip7, restored.activeTrip.first())
    }

    @Test fun `the marks go with the trip, however it ends`() = runTest {
        val dataStore = newDataStore()
        val store = DataStoreTripStateStore(dataStore, nairobi)

        store.saveActiveTrip(trip7)
        store.addMark(7L, TripMark.KEEP_GOING)
        store.clearActiveTrip()
        assertFalse("ended on the server", dataStore.data.first().contains(marksKey))

        store.saveActiveTrip(trip7)
        store.addMark(7L, TripMark.KEEP_GOING)
        store.endActiveTripLocally(signedInDriverId = "1")
        assertFalse("ended on this phone", dataStore.data.first().contains(marksKey))
    }

    @Test fun `marks kept for another trip are never used`() = runTest {
        val store = DataStoreTripStateStore(newDataStore(), nairobi)
        store.saveActiveTrip(trip7)
        store.addMark(7L, TripMark.KEEP_GOING)

        store.saveActiveTrip(ActiveTrip(8L, "trip-0900", "bus-1", "5", "20260804", 200L))
        assertEquals("the next trip starts with none", emptySet<TripMark>(), store.marks(8L))

        store.addMark(7L, TripMark.REACHED_LAST_STOP)
        assertEquals("one of the trip before that lands late", emptySet<TripMark>(), store.marks(8L))

        store.addMark(8L, TripMark.DRIVEN)
        assertEquals("nor are the next trip's read for the one before", emptySet<TripMark>(), store.marks(7L))
    }

    @Test fun `marks that can't be read are not taken for none`() = runTest {
        val unreadable = DataStoreTripStateStore(FailingDataStore(IOException("disk error")), nairobi)

        assertTrue(runCatching { unreadable.marks(7L) }.exceptionOrNull() is IOException)
    }

    // --- How many reports the server took, which belongs to the trip too ---

    private val sentKey = intPreferencesKey("trip_sent_count")

    @Test fun `the sent count is still there after the process is killed`() = runTest {
        val file = File(tempFolder.newFolder(), "trip_state.preferences_pb")
        val before = CoroutineScope(Job() + Dispatchers.IO)
        val store = DataStoreTripStateStore(PreferenceDataStoreFactory.create(scope = before, produceFile = { file }), nairobi)
        store.saveActiveTrip(trip7)
        assertEquals("nothing is kept when a trip starts", 0, store.sentCount(7L))
        store.saveSentCount(7L, 141)
        store.saveSentCount(7L, 142)
        before.coroutineContext[Job]!!.cancelAndJoin()

        val after = CoroutineScope(Job() + Dispatchers.IO).also { scopes += it }
        val restored = DataStoreTripStateStore(PreferenceDataStoreFactory.create(scope = after, produceFile = { file }), nairobi)

        assertEquals(142, restored.sentCount(7L))
        assertEquals("the trip itself reads back as it was", trip7, restored.activeTrip.first())
    }

    @Test fun `the sent count goes with the trip, however it ends`() = runTest {
        val dataStore = newDataStore()
        val store = DataStoreTripStateStore(dataStore, nairobi)

        store.saveActiveTrip(trip7)
        store.saveSentCount(7L, 141)
        store.clearActiveTrip()
        assertFalse("ended on the server", dataStore.data.first().contains(sentKey))

        store.saveActiveTrip(trip7)
        store.saveSentCount(7L, 141)
        store.endActiveTripLocally(signedInDriverId = "1")
        assertFalse("ended on this phone", dataStore.data.first().contains(sentKey))
    }

    @Test fun `a count kept for another trip is never used`() = runTest {
        val store = DataStoreTripStateStore(newDataStore(), nairobi)
        store.saveActiveTrip(trip7)
        store.saveSentCount(7L, 141)

        val trip8 = ActiveTrip(8L, "trip-0900", "bus-1", "5", "20260804", 200L)
        store.saveActiveTrip(trip8)
        assertEquals("the next trip starts from 0", 0, store.sentCount(8L))

        store.saveSentCount(7L, 142)
        assertEquals("a report of the trip before that lands late writes nothing", 0, store.sentCount(8L))

        store.saveSentCount(8L, 3)
        assertEquals("nor is the next trip's read for the one before", 0, store.sentCount(7L))
        assertEquals(3, store.sentCount(8L))

        store.saveActiveTrip(ActiveTrip(8L, "trip-1000", "bus-2", "5", "20260804", 300L, driverId = "2", serverUrl = "https://b.example.org/"))
        assertEquals("the same id from another driver on another server is another trip", 0, store.sentCount(8L))
    }

    @Test fun `uploaded reports are added to the stored trip's count, and to no other's`() = runTest {
        val store = DataStoreTripStateStore(newDataStore(), nairobi)
        store.saveActiveTrip(trip7)

        store.addToSentCount(7L, 4)
        store.addToSentCount(7L, 2)
        assertEquals(6, store.sentCount(7L))

        store.addToSentCount(6L, 80)
        assertEquals("the trip before this one", 6, store.sentCount(7L))
    }

    @Test fun `an IO failure when reading trip state falls back to empty instead of throwing`() = runTest {
        val store = DataStoreTripStateStore(FailingDataStore(IOException("disk error")), nairobi)

        assertNull(store.activeTrip.first())
        assertEquals(emptyList<UnconfirmedEnd>(), store.unconfirmedEnds.first())
        assertEquals(emptyList<String>(), store.recentRoutes.first())
        assertEquals(0, store.sentCount(7L))
    }

    @Test fun `non-IO and corruption failures are not swallowed when reading trip state`() = runTest {
        val broken = DataStoreTripStateStore(FailingDataStore(IllegalStateException("bug")), nairobi)
        assertTrue(runCatching { broken.activeTrip.first() }.exceptionOrNull() is IllegalStateException)

        val corrupt = DataStoreTripStateStore(FailingDataStore(CorruptionException("bad pb")), nairobi)
        assertTrue(runCatching { corrupt.activeTrip.first() }.exceptionOrNull() is CorruptionException)
    }

    @Test fun `after a read failure activeTrip emits null and recovers once storage can be read`() = runTest {
        val disk = FlakyDataStore(failures = 1)
        val store = DataStoreTripStateStore(disk, nairobi)
        store.saveActiveTrip(trip7)
        val seen = mutableListOf<ActiveTrip?>()
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { store.activeTrip.toList(seen) }

        assertEquals(listOf<ActiveTrip?>(null), seen)
        advanceTimeBy(PREFS_RETRY_INITIAL_DELAY)
        runCurrent()
        assertEquals(listOf(null, trip7), seen)

        val trip8 = ActiveTrip(8L, "trip-0900", "bus-2", "5", "20260804", 200L)
        store.saveActiveTrip(trip8)
        runCurrent()
        assertEquals(listOf(null, trip7, trip8), seen)
    }

    @Test fun `repeated read failures cap backoff and keep retrying without giving up`() = runTest {
        val disk = FlakyDataStore(failures = 6)
        val store = DataStoreTripStateStore(disk, nairobi)
        store.saveActiveTrip(trip7)
        val seen = mutableListOf<ActiveTrip?>()
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { store.activeTrip.toList(seen) }

        assertEquals(listOf<ActiveTrip?>(null), seen)
        // Backoffs across 6 failures: 1s + 2s + 4s + 8s + 16s + 16s = 47s (capped at PREFS_RETRY_MAX_DELAY).
        advanceTimeBy(46.seconds)
        runCurrent()
        assertEquals(listOf<ActiveTrip?>(null), seen)

        advanceTimeBy(1.seconds)
        runCurrent()
        assertEquals(listOf(null, trip7), seen)
    }

    // The backoff was counted for the life of the collector, and a screen's lives for hours: a failure long after one
    // that had recovered was not logged, and waited longer before its first retry (#1003).
    @Test fun `a failure after a read that worked is logged again and starts the backoff over`() = runTest {
        val disk = BreakingDataStore()
        val store = DataStoreTripStateStore(disk, nairobi)
        store.saveActiveTrip(trip7)
        val logged = { AppLog.recent.snapshot().count { it.tag == "TripStateStore" && it.message.startsWith("Could not read the trip state") } }
        val before = logged()
        val seen = mutableListOf<ActiveTrip?>()
        backgroundScope.launch(UnconfinedTestDispatcher(testScheduler)) { store.activeTrip.toList(seen) }
        assertEquals(listOf<ActiveTrip?>(trip7), seen)

        disk.breakReads()
        runCurrent()
        assertEquals(listOf(trip7, null), seen)
        advanceTimeBy(PREFS_RETRY_INITIAL_DELAY)
        runCurrent()
        assertEquals(listOf(trip7, null, trip7), seen)
        assertEquals(before + 1, logged())

        // Hours on, twice in a row: the first retry comes after the first wait again, and the second after twice it.
        advanceTimeBy(3600.seconds)
        disk.breakReads(times = 2)
        runCurrent()
        assertEquals(listOf(trip7, null, trip7, null), seen)
        assertEquals("the new failure is logged, once", before + 2, logged())
        advanceTimeBy(PREFS_RETRY_INITIAL_DELAY * 3 - 1.milliseconds)
        runCurrent()
        assertEquals("still waiting out the second retry", listOf(trip7, null, trip7, null), seen)
        advanceTimeBy(1.milliseconds)
        runCurrent()
        assertEquals(listOf(trip7, null, trip7, null, trip7), seen)
        assertEquals(before + 2, logged())
    }

    @Test fun `a patient read of the trip reads again past a failure, and gives up after its retries`() = runTest {
        val flaky = DataStoreTripStateStore(FlakyDataStore(failures = TRIP_READ_RETRIES), nairobi)
        flaky.saveActiveTrip(trip7)
        assertEquals(trip7, flaky.readActiveTripPatiently())
        assertEquals("250 ms, 500 ms and a second", 1_750L, testScheduler.currentTime)

        val fine = DataStoreTripStateStore(newDataStore(), nairobi)
        assertNull(fine.readActiveTripPatiently())
        assertEquals("a read that works waits for nothing", 1_750L, testScheduler.currentTime)

        val gone = DataStoreTripStateStore(FlakyDataStore(failures = TRIP_READ_RETRIES + 1), nairobi)
        assertTrue(runCatching { gone.readActiveTripPatiently() }.exceptionOrNull() is IOException)
        assertEquals(3_500L, testScheduler.currentTime)

        val broken = DataStoreTripStateStore(FailingDataStore(IllegalStateException("bug")), nairobi)
        assertTrue("only a file that can't be read is read again", runCatching { broken.readActiveTripPatiently() }.exceptionOrNull() is IllegalStateException)
        assertEquals(3_500L, testScheduler.currentTime)
    }

    @Test fun `readActiveTrip distinguishes empty from an IO failure`() = runTest {
        val store = DataStoreTripStateStore(newDataStore(), nairobi)
        assertNull(store.readActiveTrip())

        store.saveActiveTrip(trip7)
        assertEquals(trip7, store.readActiveTrip())

        val unreadable = DataStoreTripStateStore(FailingDataStore(IOException("disk error")), nairobi)
        assertTrue(runCatching { unreadable.readActiveTrip() }.exceptionOrNull() is IOException)
    }
}
