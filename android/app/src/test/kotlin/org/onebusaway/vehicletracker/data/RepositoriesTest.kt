package org.onebusaway.vehicletracker.data

import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import mockwebserver3.SocketEffect
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.onebusaway.vehicletracker.data.api.ApiFactory
import org.onebusaway.vehicletracker.data.api.LocationReportDto
import org.onebusaway.vehicletracker.data.api.TrackerApiProvider
import org.onebusaway.vehicletracker.di.ApiHolder
import org.onebusaway.vehicletracker.service.FakeBacklogUploadScheduler
import org.onebusaway.vehicletracker.service.queuedFix
import java.io.IOException
import java.time.ZoneId
import java.time.ZoneOffset

class RepositoriesTest {
    private fun apiFor(server: MockWebServer) =
        ApiFactory { "jwt" }.create(server.url("/").toString())

    /** For the sign-in tests, which log nobody out. */
    private val noLogout = TrackerApiProvider { error("no server to log out of") }

    @Test fun `login success stores url, email, both tokens, issue time and expiry`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().body(
            """{"token":"jwt-1","access_token":"jwt-1","refresh_token":"r1","expires_in":900}""").build())
        val sessions = FakeSessionStore()
        val repo = AuthRepository(sessions, FakeTripStateStore(), ApiFactory { null }, noLogout, FakeOfflineFixQueue(), FakeBacklogUploadScheduler(), clock = { 1000L })

        val result = repo.login(server.url("/").toString(), "d@example.com", "pw")

        assertTrue(result.isSuccess)
        assertEquals(
            Session(
                serverUrl = server.url("/").toString(),
                token = "jwt-1",
                issuedAtEpochSec = 1000L,
                refreshToken = "r1",
                accessExpiresAtEpochSec = 1900L,
                email = "d@example.com",
            ),
            sessions.session.first(),
        )
        server.close()
    }

    @Test fun `login saves access_token, not the deprecated token`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().body(
            """{"token":"deprecated-copy","access_token":"jwt-1","refresh_token":"r1","expires_in":900}""").build())
        val sessions = FakeSessionStore()
        val repo = AuthRepository(sessions, FakeTripStateStore(), ApiFactory { null }, noLogout, FakeOfflineFixQueue(), FakeBacklogUploadScheduler(), clock = { 1000L })

        repo.login(server.url("/").toString(), "d@example.com", "pw")

        assertEquals("jwt-1", sessions.session.first().token)
        server.close()
    }

    @Test fun `login hands the offline queue to the driver who signed in`() = runTest {
        val server = MockWebServer().apply { start() }
        repeat(3) { server.enqueue(MockResponse.Builder().body("""{"access_token":"jwt","refresh_token":"r","expires_in":900}""").build()) }
        val queue = FakeOfflineFixQueue()
        val repo = AuthRepository(FakeSessionStore(), FakeTripStateStore(), ApiFactory { null }, noLogout, queue, FakeBacklogUploadScheduler(), clock = { 0L })
        val url = server.url("/").toString()
        val fix = LocationReportDto(vehicleId = "bus-1", routeId = "R1", startDate = "20260804", latitude = 1.0, longitude = 2.0, timestamp = 1L)

        repo.login(url, "a@example.com", "pw")
        queue.add(fix)
        repo.login(url, " A@example.com", "pw")
        assertEquals("the same driver signing in again keeps their backlog", 1, queue.queued.size)
        repo.login(url, "b@example.com", "pw")
        assertEquals("another driver's backlog would upload as theirs", 0, queue.queued.size)
        server.close()
    }

    // A backlog job that ran while nobody was signed in to the queue's account gave up, and nothing else would bring it
    // back until another fix was queued. One the server kept refusing once the session was over waits longer each time,
    // in the end for hours, and is put back to no wait.
    @Test fun `signing in uploads that driver's queued fixes at once, whatever a waiting job's wait`() = runTest {
        val server = MockWebServer().apply { start() }
        repeat(3) { server.enqueue(MockResponse.Builder().body("""{"access_token":"jwt","refresh_token":"r","expires_in":900}""").build()) }
        server.enqueue(MockResponse.Builder().code(401).body("""{"error":"invalid email or password"}""").build())
        val queue = FakeOfflineFixQueue()
        val scheduler = FakeBacklogUploadScheduler()
        val repo = AuthRepository(FakeSessionStore(), FakeTripStateStore(), ApiFactory { null }, noLogout, queue, scheduler, clock = { 0L })
        val url = server.url("/").toString()

        repo.login(url, "a@example.com", "pw")
        assertEquals("nothing queued", 0, scheduler.scheduledAfresh)

        queue.add(queuedFix("bus-1"))
        repo.login(url, " A@example.com", "pw")
        assertEquals("the same driver, with fixes queued", 1, scheduler.scheduledAfresh)

        repo.login(url, "b@example.com", "pw")
        assertEquals("another driver: the fixes were dropped", 1, scheduler.scheduledAfresh)

        queue.add(queuedFix("bus-1"))
        assertTrue(repo.login(url, "b@example.com", "bad").isFailure)
        assertEquals("a sign-in that failed", 1, scheduler.scheduledAfresh)
        assertEquals("never leaving a wait in place", 0, scheduler.scheduled)
        server.close()
    }

    @Test fun `a queue that can't be read after sign-in doesn't fail the sign-in`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().body("""{"access_token":"jwt","refresh_token":"r","expires_in":900}""").build())
        val queue = object : OfflineFixQueue by FakeOfflineFixQueue() {
            override suspend fun oldest(max: Int): List<LocationReportDto> = throw IOException("I/O error")
        }
        val sessions = FakeSessionStore()
        val scheduler = FakeBacklogUploadScheduler()
        val repo = AuthRepository(sessions, FakeTripStateStore(), ApiFactory { null }, noLogout, queue, scheduler, clock = { 0L })

        val result = repo.login(server.url("/").toString(), "a@example.com", "pw")

        assertTrue(result.isSuccess)
        assertEquals("jwt", sessions.session.first().token)
        assertEquals(0, scheduler.scheduled + scheduler.scheduledAfresh)
        server.close()
    }

    @Test fun `a queue that can't be claimed at sign-in fails the sign-in and keeps the old owner intact`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().body("""{"access_token":"jwt-b","refresh_token":"r-b","expires_in":900}""").build())
        val url = server.url("/").toString()
        val inner = FakeOfflineFixQueue().apply {
            claimFor(offlineQueueAccount(url, "a@example.com"))
            add(queuedFix("bus-1", timestamp = 100L))
        }
        val queue = object : OfflineFixQueue by inner {
            override suspend fun claimFor(account: String) = throw IOException("No space left on device")
        }
        val sessions = FakeSessionStore()
        val scheduler = FakeBacklogUploadScheduler()
        val repo = AuthRepository(sessions, FakeTripStateStore(), ApiFactory { null }, noLogout, queue, scheduler, clock = { 0L })

        val result = repo.login(url, "b@example.com", "pw")

        assertTrue(result.isFailure)
        assertNull("failed sign-in must not leave B signed in over A's un-claimed queue", sessions.session.first().token)
        assertEquals(offlineQueueAccount(url, "a@example.com"), inner.owner())
        assertEquals(0, scheduler.scheduled + scheduler.scheduledAfresh)
        server.close()
    }

    @Test fun `a sign-in that can't be saved hands the queue back to the driver still signed in`() = runTest {
        val server = MockWebServer().apply { start() }
        repeat(2) { server.enqueue(MockResponse.Builder().body("""{"access_token":"jwt-b","refresh_token":"r-b","expires_in":900}""").build()) }
        val url = server.url("/").toString()
        val accountA = offlineQueueAccount(url, "a@example.com")
        val queue = FakeOfflineFixQueue().apply { claimFor(accountA) }
        val saved = FakeSessionStore().apply { state.value = Session(url, "jwt-a", 0L, email = "a@example.com") }
        var full = true
        val sessions = object : SessionStore by saved {
            override suspend fun saveLogin(serverUrl: String, email: String, tokens: IssuedTokens) {
                if (full) throw IOException("No space left on device")
                saved.saveLogin(serverUrl, email, tokens)
            }
        }
        val repo = AuthRepository(sessions, FakeTripStateStore(), ApiFactory { null }, noLogout, queue, FakeBacklogUploadScheduler(), clock = { 0L })

        assertTrue(repo.login(url, "b@example.com", "pw").isFailure)
        assertEquals("jwt-a", saved.session.first().token)
        assertEquals(accountA, queue.owner())

        // A's trip is still running, offline.
        queue.add(queuedFix("bus-1"))
        full = false
        assertTrue(repo.login(url, "b@example.com", "pw").isSuccess)
        assertEquals("A's fix would upload as B's", 0, queue.queued.size)
        server.close()
    }

    @Test fun `signing in to another server drops the trip stored for the old one`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(401).body("""{"error":"invalid email or password"}""").build())
        server.enqueue(MockResponse.Builder().body("""{"access_token":"jwt","refresh_token":"r","expires_in":900}""").build())
        val sessions = FakeSessionStore().apply { state.value = Session("https://old.example.org/", null, null) }
        val trips = FakeTripStateStore().apply {
            tripState.value = ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260804", 100L, serverUrl = "https://old.example.org/")
        }
        val repo = AuthRepository(sessions, trips, ApiFactory { null }, noLogout, FakeOfflineFixQueue(), FakeBacklogUploadScheduler(), clock = { 0L })

        assertTrue(repo.login(server.url("/").toString(), "d@example.com", "bad").isFailure)
        assertEquals("a refused sign-in changes nothing", 7L, trips.activeTrip.first()?.tripDbId)

        assertTrue(repo.login(server.url("/").toString(), "d@example.com", "pw").isSuccess)
        assertNull(trips.activeTrip.first())
        server.close()
    }

    // Both tidy-ups read the trip off the store's flow, which answers a read that fails as no trip, so one failed
    // read skipped them (#1003). Each makes its own read, the other server's trip first, so each test below fails
    // the read of the one it is about.
    @Test fun `a trip from another server whose first read fails at sign-in is still dropped`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().body("""{"access_token":"${jwtFor("driver-b")}","refresh_token":"r","expires_in":900}""").build())
        val stored = ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260804", 100L, "driver-a", "https://old.example.org/")
        val trips = FakeTripStateStore().apply { tripState.value = stored; readFailures = 1 }
        val repo = AuthRepository(FakeSessionStore(), trips, ApiFactory { null }, noLogout, FakeOfflineFixQueue(), FakeBacklogUploadScheduler(), clock = { 0L })

        assertTrue(repo.login(server.url("/").toString(), "b@example.com", "pw").isSuccess)

        assertNull(trips.tripState.value)
        server.close()
    }

    // The trip is on this server, so the first tidy-up reads it and leaves it. Its read fails once, and so does the
    // read the occupancy's tidy-up then makes: that one is the read this test is about.
    @Test fun `an occupancy whose read fails at sign-in is still dropped for another driver`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().body("""{"access_token":"${jwtFor("driver-b")}","refresh_token":"r","expires_in":900}""").build())
        val url = server.url("/").toString()
        val theirs = ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260804", 100L, "driver-a", url, OccupancyStatus.FULL)
        val trips = FakeTripStateStore().apply { tripState.value = theirs; readFailures = 1; readFailuresAfterAGoodRead = 1 }
        val repo = AuthRepository(FakeSessionStore(), trips, ApiFactory { null }, noLogout, FakeOfflineFixQueue(), FakeBacklogUploadScheduler(), clock = { 0L })

        assertTrue(repo.login(url, "b@example.com", "pw").isSuccess)

        assertEquals(theirs.copy(occupancy = null), trips.tripState.value)
        assertEquals("each tidy-up read past a failure of its own", 0, trips.readFailures)
        server.close()
    }

    // A sign-in the server took is not undone for a file on the phone.
    @Test fun `a trip that cannot be read at sign-in is left, and the sign-in goes through`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().body("""{"access_token":"jwt","refresh_token":"r","expires_in":900}""").build())
        val sessions = FakeSessionStore()
        val stored = ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260804", 100L, serverUrl = "https://old.example.org/")
        val trips = FakeTripStateStore().apply { tripState.value = stored; readFailures = Int.MAX_VALUE }
        val repo = AuthRepository(sessions, trips, ApiFactory { null }, noLogout, FakeOfflineFixQueue(), FakeBacklogUploadScheduler(), clock = { 0L })

        assertTrue(repo.login(server.url("/").toString(), "d@example.com", "pw").isSuccess)

        assertEquals("jwt", sessions.session.first().token)
        assertEquals(stored, trips.tripState.value)
        server.close()
    }

    @Test fun `signing in to the trip's own server keeps it`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().body("""{"access_token":"jwt","refresh_token":"r","expires_in":900}""").build())
        val url = server.url("/").toString()
        val trips = FakeTripStateStore().apply {
            // Without the slash, as a build before #188 saved a typed address.
            tripState.value = ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260804", 100L, serverUrl = url.trimEnd('/'))
        }
        val repo = AuthRepository(FakeSessionStore(), trips, ApiFactory { null }, noLogout, FakeOfflineFixQueue(), FakeBacklogUploadScheduler(), clock = { 0L })

        assertTrue(repo.login(url, "d@example.com", "pw").isSuccess)

        assertEquals(7L, trips.activeTrip.first()?.tripDbId)
        server.close()
    }

    // Sign in again takes any email, and goes back to the trip that is still open.
    @Test fun `another driver signing in over the open trip keeps it but not how full the vehicle was said to be`() = runTest {
        val server = MockWebServer().apply { start() }
        listOf("driver-a", "driver-b").forEach { driver ->
            server.enqueue(MockResponse.Builder().body("""{"access_token":"${jwtFor(driver)}","refresh_token":"r","expires_in":900}""").build())
        }
        val url = server.url("/").toString()
        val trip = ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260804", 100L, "driver-a", url, OccupancyStatus.FULL)
        val trips = FakeTripStateStore().apply { tripState.value = trip }
        val repo = AuthRepository(FakeSessionStore(), trips, ApiFactory { null }, noLogout, FakeOfflineFixQueue(), FakeBacklogUploadScheduler(), clock = { 0L })

        assertTrue(repo.login(url, "a@example.com", "pw").isSuccess)
        assertEquals("the driver who started it, signing in again", trip, trips.activeTrip.first())

        assertTrue(repo.login(url, "b@example.com", "pw").isSuccess)
        assertEquals(trip.copy(occupancy = null), trips.activeTrip.first())
        server.close()
    }

    // A token with no driver in it, or a trip saved before drivers were recorded, can't say who it is.
    @Test fun `an occupancy is dropped at sign-in when either driver is unknown`() = runTest {
        val server = MockWebServer().apply { start() }
        val url = server.url("/").toString()
        val trips = FakeTripStateStore()
        val repo = AuthRepository(FakeSessionStore(), trips, ApiFactory { null }, noLogout, FakeOfflineFixQueue(), FakeBacklogUploadScheduler(), clock = { 0L })

        for ((token, startedBy) in listOf("jwt" to "driver-a", jwtFor("driver-a") to null, "jwt" to null)) {
            server.enqueue(MockResponse.Builder().body("""{"access_token":"$token","refresh_token":"r","expires_in":900}""").build())
            trips.tripState.value = ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260804", 100L, startedBy, url, OccupancyStatus.FULL)
            assertTrue(repo.login(url, "a@example.com", "pw").isSuccess)
            assertNull("$token over a trip started by $startedBy", trips.activeTrip.first()?.occupancy)
        }
        server.close()
    }

    @Test fun `an older build's trip, stored with no server, goes by the session's`() = runTest {
        val server = MockWebServer().apply { start() }
        repeat(2) { server.enqueue(MockResponse.Builder().body("""{"access_token":"jwt","refresh_token":"r","expires_in":900}""").build()) }
        val url = server.url("/").toString()
        val olderTrip = ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260804", 100L)
        val trips = FakeTripStateStore().apply { tripState.value = olderTrip }
        val sessions = FakeSessionStore().apply { state.value = Session(url, null, null) }
        val repo = AuthRepository(sessions, trips, ApiFactory { null }, noLogout, FakeOfflineFixQueue(), FakeBacklogUploadScheduler(), clock = { 0L })

        assertTrue(repo.login(url, "d@example.com", "pw").isSuccess)
        assertEquals("on the session's server, as the builds before took it", olderTrip, trips.activeTrip.first())

        sessions.state.value = Session("https://old.example.org/", null, null)
        assertTrue(repo.login(url, "d@example.com", "pw").isSuccess)
        assertNull(trips.activeTrip.first())
        server.close()
    }

    @Test fun `login 401 maps to Unauthorized`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(401).body("""{"error":"invalid email or password"}""").build())
        val repo = AuthRepository(FakeSessionStore(), FakeTripStateStore(), ApiFactory { null }, noLogout, FakeOfflineFixQueue(), FakeBacklogUploadScheduler(), clock = { 0L })

        val result = repo.login(server.url("/").toString(), "d@example.com", "bad")

        assertTrue(result.exceptionOrNull() is ApiError.Unauthorized)
        server.close()
    }

    // The server signs a viewer in, for its admin site, and refuses it every driver call after.
    @Test fun `a viewer's sign-in is refused, and nothing on the phone changes`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().body("""{"access_token":"${jwtFor("9", role = "viewer")}","refresh_token":"r9","expires_in":900}""").build())
        val url = server.url("/").toString()
        // The last driver's session, ended, with their trip still open on another server and their fixes queued.
        val before = Session("https://old.example.org/", null, null, email = "d@example.com")
        val sessions = FakeSessionStore().apply { state.value = before }
        val trip = ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260804", 100L, "driver-a", "https://old.example.org/", OccupancyStatus.FULL)
        val trips = FakeTripStateStore().apply { tripState.value = trip }
        val queue = FakeOfflineFixQueue().apply {
            claimFor(offlineQueueAccount("https://old.example.org/", "d@example.com"))
            add(queuedFix("bus-1"))
        }
        val scheduler = FakeBacklogUploadScheduler()
        val repo = AuthRepository(sessions, trips, ApiFactory { null }, noLogout, queue, scheduler, clock = { 0L })

        val result = repo.login(url, "viewer@example.com", "pw")

        assertTrue("expected ViewerAccount, got ${result.exceptionOrNull()}", result.exceptionOrNull() is ApiError.ViewerAccount)
        assertEquals(before, sessions.session.first())
        assertEquals(trip, trips.activeTrip.first())
        assertEquals(1, queue.queued.size)
        assertEquals(0, scheduler.scheduled)
        server.close()
    }

    @Test fun `a driver's and an admin's sign-in are kept`() = runTest {
        val server = MockWebServer().apply { start() }
        val url = server.url("/").toString()
        val sessions = FakeSessionStore()
        val repo = AuthRepository(sessions, FakeTripStateStore(), ApiFactory { null }, noLogout, FakeOfflineFixQueue(), FakeBacklogUploadScheduler(), clock = { 0L })

        for (role in listOf("driver", "admin")) {
            val token = jwtFor("1", role)
            server.enqueue(MockResponse.Builder().body("""{"access_token":"$token","refresh_token":"r","expires_in":900}""").build())
            assertTrue(role, repo.login(url, "$role@example.com", "pw").isSuccess)
            assertEquals(role, token, sessions.session.first().token)
        }
        server.close()
    }

    @Test fun `trip start saves the catalog's service date, not the device's calendar date`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(201).body(
            """{"id":7,"user_id":1,"vehicle_id":"bus-1","route_id":"5","gtfs_trip_id":"trip-0830","start_time":"2026-08-04T08:30:00Z","status":"active"}""").build())
        val store = FakeTripStateStore()
        // The clock is 2026-08-04T23:30:00Z, which is already the 5th in Nairobi and still the
        // 4th in Los Angeles — the device's date is the wrong answer either way for a run the
        // catalog dated the 3rd, as an after-midnight departure is.
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), FakeSessionStore(), clock = { 1_785_886_200L })

        val result = repo.start("bus-1", "5", "trip-0830", "20260803")

        assertTrue(result.isSuccess)
        val trip = store.activeTrip.first()!!
        assertEquals(7L, trip.tripDbId)
        assertEquals("trip-0830", trip.gtfsTripId)
        assertEquals("5", trip.routeId)
        assertEquals("20260803", trip.startDate)
        assertEquals(1_785_886_200L, trip.startedAtEpochSec)
        assertEquals(listOf("5"), store.recentRoutes.first())
        server.close()
    }

    @Test fun `trip start keeps gtfs trip id blank instead of copying the route id`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(201).body(
            """{"id":8,"user_id":1,"vehicle_id":"bus-1","route_id":"5","gtfs_trip_id":"","start_time":"2026-08-04T08:30:00Z","status":"active"}""").build())
        val store = FakeTripStateStore()
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), FakeSessionStore(), clock = { 500L })

        repo.start("bus-1", " 5 ", "  ", "20260804")

        val trip = store.activeTrip.first()!!
        assertEquals("", trip.gtfsTripId)
        assertEquals("5", trip.routeId)
        assertEquals("20260804", trip.startDate)
        val sentBody = Json.parseToJsonElement(server.takeRequest().body!!.utf8()).jsonObject
        assertEquals("5", sentBody["route_id"]!!.jsonPrimitive.content)
        assertEquals(listOf("5"), store.recentRoutes.first())
        server.close()
    }

    @Test fun `serviceDate formats the local calendar date as YYYYMMDD`() {
        assertEquals("19700101", serviceDate(0L, ZoneOffset.UTC))
        assertEquals("19691231", serviceDate(0L, ZoneId.of("America/Los_Angeles")))
        assertEquals("20260805", serviceDate(1_785_886_200L, ZoneId.of("Africa/Nairobi")))
    }

    @Test fun `trip start 403 maps to NotAssigned and 409 to TripAlreadyActive`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(403).body("""{"error":"driver is not assigned to this vehicle"}""").build())
        server.enqueue(MockResponse.Builder().code(409).body("""{"error":"driver already has an active trip"}""").build())
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, FakeTripStateStore(), FakeVehiclePrefsStore(), FakeSessionStore(), clock = { 0L })

        assertTrue(repo.start("bus-1", "5", "", "20260804").exceptionOrNull() is ApiError.NotAssigned)
        assertTrue(repo.start("bus-1", "5", "", "20260804").exceptionOrNull() is ApiError.TripAlreadyActive)
        server.close()
    }

    @Test fun `trip start 409 is told apart by the server's error text`() = runTest {
        val cases = listOf(
            """{"error":"driver already has an active trip"}""" to ApiError.TripAlreadyActive,
            """{"error":"vehicle already has an active trip"}""" to ApiError.VehicleBusy,
            """{"error":"vehicle is inactive"}""" to ApiError.VehicleInactive,
            "not json" to ApiError.TripAlreadyActive,
            "" to ApiError.TripAlreadyActive,
        )
        val server = MockWebServer().apply { start() }
        cases.forEach { (body, _) -> server.enqueue(MockResponse.Builder().code(409).body(body).build()) }
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, FakeTripStateStore(), FakeVehiclePrefsStore(), FakeSessionStore(), clock = { 0L })

        for ((body, expected) in cases) {
            assertEquals("409 $body", expected, repo.start("bus-1", "5", "", "20260804").exceptionOrNull())
        }
        server.close()
    }

    @Test fun `trip end clears active trip`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().body("""{"status":"trip ended"}""").build())
        val store = FakeTripStateStore()
        store.saveActiveTrip(ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260804", 100L))
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), FakeSessionStore(), clock = { 0L })

        assertTrue(repo.end(7L).isSuccess)
        assertNull(store.activeTrip.first())
        server.close()
    }

    @Test fun `trip end treats a 404 as already ended`() = runTest {
        val server = MockWebServer().apply { start() }
        // Retry after an end whose reply was lost: the server has already closed the trip.
        server.enqueue(MockResponse.Builder().code(404).body("""{"error":"active trip not found"}""").build())
        val store = FakeTripStateStore()
        store.saveActiveTrip(ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260804", 100L))
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), FakeSessionStore(), clock = { 0L })

        assertTrue(repo.end(7L).isSuccess)
        assertNull(store.activeTrip.first())
        server.close()
    }

    @Test fun `trip end that fails keeps the active trip`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(500).body("""{"error":"failed to end trip"}""").build())
        val store = FakeTripStateStore()
        store.saveActiveTrip(ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260804", 100L))
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), FakeSessionStore(), clock = { 0L })

        assertTrue(repo.end(7L).isFailure)
        assertEquals(7L, store.activeTrip.first()?.tripDbId)
        server.close()
    }

    /** What [server]'s next request sent as `end_time`, or null when it sent none. */
    private fun sentEndTime(server: MockWebServer): String? =
        Json.parseToJsonElement(server.takeRequest().body!!.utf8()).jsonObject["end_time"]?.jsonPrimitive?.content

    @Test fun `trip end with a connection sends no end time, as the server's now is right`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().body("""{"status":"trip ended"}""").build())
        val store = FakeTripStateStore()
        store.saveActiveTrip(ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260804", 100L))
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), FakeSessionStore(), clock = { 0L })

        assertTrue(repo.end(7L).isSuccess)

        assertEquals(1, server.requestCount)
        assertNull(sentEndTime(server))
        server.close()
    }

    @Test fun `a trip ended on this phone is sent with when the driver ended it`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().body("""{"status":"trip ended"}""").build())
        val store = FakeTripStateStore().apply { unconfirmedEndsState.value = listOf(UnconfirmedEnd(7L, "2", 1_790_000_000L)) }
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), signedInAs("2"), clock = { 0L })

        assertTrue(repo.sendUnconfirmedEnds().isSuccess)

        assertEquals(1, server.requestCount)
        assertEquals("2026-09-21T14:13:20Z", sentEndTime(server))
        assertEquals(emptyList<UnconfirmedEnd>(), store.unconfirmedEnds.first())
        server.close()
    }

    @Test fun `an end kept before its time was kept goes without one`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().body("""{"status":"trip ended"}""").build())
        val store = FakeTripStateStore().apply { unconfirmedEndsState.value = listOf(UnconfirmedEnd(7L, "2")) }
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), signedInAs("2"), clock = { 0L })

        assertTrue(repo.sendUnconfirmedEnds().isSuccess)

        assertEquals(1, server.requestCount)
        assertNull(sentEndTime(server))
        server.close()
    }

    // A server from before end_time (#719) refuses the field it doesn't know.
    @Test fun `a server that can't take the end time gets the end again without it`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(400).body("""{"error":"invalid JSON: json: unknown field \"end_time\""}""").build())
        server.enqueue(MockResponse.Builder().body("""{"status":"trip ended"}""").build())
        val store = FakeTripStateStore().apply { unconfirmedEndsState.value = listOf(UnconfirmedEnd(7L, "2", 1_790_000_000L)) }
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), signedInAs("2"), clock = { 0L })

        assertTrue(repo.sendUnconfirmedEnds().isSuccess)

        assertEquals(2, server.requestCount)
        assertEquals("2026-09-21T14:13:20Z", sentEndTime(server))
        assertNull("sent again without it", sentEndTime(server))
        assertEquals(emptyList<UnconfirmedEnd>(), store.unconfirmedEnds.first())
        server.close()
    }

    // Trip ids and driver ids are numbered per server: on another server, trip 120 is not this one, and its 404 would
    // clear the end for good while the trip stays open where it was started.
    @Test fun `an end kept for another server waits for it, and is not sent to the one signed in`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(404).body("""{"error":"no active trip found"}""").build())
        val store = FakeTripStateStore()
        store.saveActiveTrip(ActiveTrip(120L, "", "bus-1", "5", "20260804", 100L, driverId = "2", serverUrl = "https://a.example.org/"))
        store.endActiveTripLocally("2")
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), signedInAs("2"), clock = { 0L })

        assertTrue(repo.sendUnconfirmedEnds().isSuccess)

        assertEquals(0, server.requestCount)
        assertEquals(listOf(120L), store.unconfirmedEnds.first().map { it.tripDbId })
        server.close()
    }

    @Test fun `an end kept for the server signed in is sent there, however its address was written`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().body("""{"status":"trip ended"}""").build())
        val store = FakeTripStateStore()
        store.saveActiveTrip(ActiveTrip(120L, "", "bus-1", "5", "20260804", 100L, driverId = "2", serverUrl = "http://localhost"))
        store.endActiveTripLocally("2")
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), signedInAs("2"), clock = { 0L })

        assertTrue(repo.sendUnconfirmedEnds().isSuccess)

        assertEquals(1, server.requestCount)
        assertEquals(emptyList<UnconfirmedEnd>(), store.unconfirmedEnds.first())
        server.close()
    }

    @Test fun `a 400 about something else is not sent again, and the end is kept`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(400).body("""{"error":"trip_id is required and must be positive"}""").build())
        val store = FakeTripStateStore().apply { unconfirmedEndsState.value = listOf(UnconfirmedEnd(7L, "2", 1_790_000_000L)) }
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), signedInAs("2"), clock = { 0L })

        assertEquals(ApiError.PreviousTripNotEnded, repo.sendUnconfirmedEnds().exceptionOrNull())

        assertEquals(1, server.requestCount)
        assertEquals(listOf(UnconfirmedEnd(7L, "2", 1_790_000_000L)), store.unconfirmedEnds.first())
        server.close()
    }

    private val startedTrip9 =
        """{"id":9,"user_id":1,"vehicle_id":"bus-1","route_id":"5","gtfs_trip_id":"","start_time":"2026-08-04T08:30:00Z","status":"active"}"""

    @Test fun `trip start records the signed-in driver and server on the trip`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(201).body(startedTrip9).build())
        val store = FakeTripStateStore()
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), signedInAs("2"), clock = { 500L })

        assertTrue(repo.start("bus-1", "5", "", "20260804").isSuccess)

        assertEquals("2", store.activeTrip.first()?.driverId)
        assertEquals("http://localhost/", store.activeTrip.first()?.serverUrl)
        server.close()
    }

    @Test fun `trip start first ends the trip that was ended on this phone only`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().body("""{"status":"trip ended"}""").build())
        server.enqueue(MockResponse.Builder().code(201).body(startedTrip9).build())
        val store = FakeTripStateStore().apply { unconfirmedEndsState.value = listOf(UnconfirmedEnd(7L, "2")) }
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), signedInAs("2"), clock = { 500L })

        assertTrue(repo.start("bus-1", "5", "", "20260804").isSuccess)

        val end = server.takeRequest()
        assertEquals("/api/v1/trips/end", end.target)
        assertEquals("7", Json.parseToJsonElement(end.body!!.utf8()).jsonObject["trip_id"]!!.jsonPrimitive.content)
        assertEquals("/api/v1/trips/start", server.takeRequest().target)
        assertEquals(emptyList<UnconfirmedEnd>(), store.unconfirmedEnds.first())
        assertEquals(9L, store.activeTrip.first()?.tripDbId)
        server.close()
    }

    @Test fun `trip start goes ahead when the server has no open trip to end`() = runTest {
        val server = MockWebServer().apply { start() }
        // The earlier end got through and only its response was lost.
        server.enqueue(MockResponse.Builder().code(404).body("""{"error":"active trip not found"}""").build())
        server.enqueue(MockResponse.Builder().code(201).body(startedTrip9).build())
        val store = FakeTripStateStore().apply { unconfirmedEndsState.value = listOf(UnconfirmedEnd(7L, "2")) }
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), signedInAs("2"), clock = { 500L })

        assertTrue(repo.start("bus-1", "5", "", "20260804").isSuccess)

        assertEquals(emptyList<UnconfirmedEnd>(), store.unconfirmedEnds.first())
        assertEquals(9L, store.activeTrip.first()?.tripDbId)
        server.close()
    }

    @Test fun `trip start whose leftover end fails starts nothing and keeps the trip id`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(500).body("""{"error":"failed to end trip"}""").build())
        server.enqueue(MockResponse.Builder().code(201).body(startedTrip9).build())
        val store = FakeTripStateStore().apply { unconfirmedEndsState.value = listOf(UnconfirmedEnd(7L, "2")) }
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), signedInAs("2"), clock = { 500L })

        val result = repo.start("bus-1", "5", "", "20260804")

        assertTrue(result.exceptionOrNull() is ApiError.PreviousTripNotEnded)
        assertEquals(1, server.requestCount)
        assertEquals(listOf(UnconfirmedEnd(7L, "2")), store.unconfirmedEnds.first())
        assertNull(store.activeTrip.first())
        server.close()
    }

    @Test fun `trip start leaves another driver's leftover end alone`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(201).body(startedTrip9).build())
        // Driver 1 ended a trip on this phone only; driver 2 has since signed in. The server would
        // answer driver 2's end with a 404, and clearing on that would leave driver 1 stuck.
        val store = FakeTripStateStore().apply { unconfirmedEndsState.value = listOf(UnconfirmedEnd(7L, "1")) }
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), signedInAs("2"), clock = { 500L })

        assertTrue(repo.start("bus-1", "5", "", "20260804").isSuccess)

        assertEquals(1, server.requestCount)
        assertEquals("/api/v1/trips/start", server.takeRequest().target)
        assertEquals(listOf(UnconfirmedEnd(7L, "1")), store.unconfirmedEnds.first())
        server.close()
    }

    @Test fun `a leftover end stored without a driver goes out under whoever is signed in`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().body("""{"status":"trip ended"}""").build())
        server.enqueue(MockResponse.Builder().code(201).body(startedTrip9).build())
        // Stored by the build before drivers were recorded.
        val store = FakeTripStateStore().apply { unconfirmedEndsState.value = listOf(UnconfirmedEnd(7L, null)) }
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), signedInAs("2"), clock = { 500L })

        assertTrue(repo.start("bus-1", "5", "", "20260804").isSuccess)

        assertEquals("/api/v1/trips/end", server.takeRequest().target)
        assertEquals(emptyList<UnconfirmedEnd>(), store.unconfirmedEnds.first())
        server.close()
    }

    /** Takes the next request, which must be an end, and returns the trip id it ended. */
    private fun MockWebServer.takeEndedTripId(): String {
        val request = takeRequest()
        assertEquals("/api/v1/trips/end", request.target)
        return Json.parseToJsonElement(request.body!!.utf8()).jsonObject["trip_id"]!!.jsonPrimitive.content
    }

    @Test fun `each driver's leftover end waits for that driver's next start`() = runTest {
        val server = MockWebServer().apply { start() }
        val ended = { MockResponse.Builder().body("""{"status":"trip ended"}""").build() }
        val started = { MockResponse.Builder().code(201).body(startedTrip9).build() }
        // Driver 1 and then driver 2 each ended a trip on this phone only.
        val store = FakeTripStateStore().apply {
            unconfirmedEndsState.value = listOf(UnconfirmedEnd(7L, "1"), UnconfirmedEnd(8L, "2"))
        }
        val sessions = signedInAs("2")
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), sessions, clock = { 500L })

        server.enqueue(ended())
        server.enqueue(started())
        assertTrue(repo.start("bus-1", "5", "", "20260804").isSuccess)

        assertEquals("8", server.takeEndedTripId())
        assertEquals("/api/v1/trips/start", server.takeRequest().target)
        assertEquals(listOf(UnconfirmedEnd(7L, "1")), store.unconfirmedEnds.first())

        sessions.state.value = Session("http://localhost/", jwtFor("1"), 0L)
        server.enqueue(ended())
        server.enqueue(started())
        assertTrue(repo.start("bus-1", "5", "", "20260804").isSuccess)

        assertEquals("7", server.takeEndedTripId())
        assertEquals("/api/v1/trips/start", server.takeRequest().target)
        assertEquals(emptyList<UnconfirmedEnd>(), store.unconfirmedEnds.first())
        server.close()
    }

    @Test fun `trip start sends the driver's own end and one stored without a driver`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().body("""{"status":"trip ended"}""").build())
        server.enqueue(MockResponse.Builder().body("""{"status":"trip ended"}""").build())
        server.enqueue(MockResponse.Builder().code(201).body(startedTrip9).build())
        val store = FakeTripStateStore().apply {
            unconfirmedEndsState.value = listOf(UnconfirmedEnd(6L, null), UnconfirmedEnd(7L, "2"))
        }
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), signedInAs("2"), clock = { 500L })

        assertTrue(repo.start("bus-1", "5", "", "20260804").isSuccess)

        assertEquals("6", server.takeEndedTripId())
        assertEquals("7", server.takeEndedTripId())
        assertEquals("/api/v1/trips/start", server.takeRequest().target)
        assertEquals(emptyList<UnconfirmedEnd>(), store.unconfirmedEnds.first())
        server.close()
    }

    @Test fun `trip start whose second leftover end fails keeps only that end`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().body("""{"status":"trip ended"}""").build())
        server.enqueue(MockResponse.Builder().code(500).body("""{"error":"failed to end trip"}""").build())
        server.enqueue(MockResponse.Builder().code(201).body(startedTrip9).build())
        val store = FakeTripStateStore().apply {
            unconfirmedEndsState.value = listOf(UnconfirmedEnd(7L, "2"), UnconfirmedEnd(6L, null))
        }
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), signedInAs("2"), clock = { 500L })

        val result = repo.start("bus-1", "5", "", "20260804")

        assertTrue(result.exceptionOrNull() is ApiError.PreviousTripNotEnded)
        assertEquals(2, server.requestCount)
        // The first end got through and is not sent again; the second waits for the next start.
        assertEquals(listOf(UnconfirmedEnd(6L, null)), store.unconfirmedEnds.first())
        assertNull(store.activeTrip.first())
        server.close()
    }

    @Test fun `sendUnconfirmedEnds sends only this driver's ends`() = runTest {
        val server = MockWebServer().apply { start() }
        val store = FakeTripStateStore().apply {
            unconfirmedEndsState.value = listOf(UnconfirmedEnd(7L, "1"), UnconfirmedEnd(8L, "2"))
        }
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), signedInAs("2"), clock = { 500L })

        server.enqueue(MockResponse.Builder().body("""{"status":"trip ended"}""").build())
        assertTrue(repo.sendUnconfirmedEnds().isSuccess)

        assertEquals(1, server.requestCount)
        assertEquals("8", server.takeEndedTripId())
        assertEquals("driver 1's end waits for driver 1", listOf(UnconfirmedEnd(7L, "1")), store.unconfirmedEnds.first())
        server.close()
    }

    @Test fun `sendUnconfirmedEnds that fails keeps this driver's end`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(500).body("""{"error":"failed to end trip"}""").build())
        val store = FakeTripStateStore().apply {
            unconfirmedEndsState.value = listOf(UnconfirmedEnd(7L, "1"), UnconfirmedEnd(8L, "2"))
        }
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, store, FakeVehiclePrefsStore(), signedInAs("2"), clock = { 500L })

        assertTrue(repo.sendUnconfirmedEnds().isFailure)

        assertEquals(listOf(UnconfirmedEnd(7L, "1"), UnconfirmedEnd(8L, "2")), store.unconfirmedEnds.first())
        server.close()
    }

    @Test fun `trip start records the vehicle as recently used`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(201).body(
            """{"id":9,"user_id":1,"vehicle_id":"bus-1","route_id":"5","gtfs_trip_id":"","start_time":"2026-08-04T08:30:00Z","status":"active"}""").build())
        val prefs = FakeVehiclePrefsStore()
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, FakeTripStateStore(), prefs, FakeSessionStore(), clock = { 500L })

        assertTrue(repo.start("bus-1", "5", "", "20260804").isSuccess)

        assertEquals(listOf("bus-1"), prefs.recents.first())
        server.close()
    }

    @Test fun `a trip start that fails records nothing as recently used`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(403).body("""{"error":"driver is not assigned to this vehicle"}""").build())
        val prefs = FakeVehiclePrefsStore()
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, FakeTripStateStore(), prefs, FakeSessionStore(), clock = { 0L })

        assertTrue(repo.start("bus-1", "5", "", "20260804").isFailure)

        assertEquals(emptyList<String>(), prefs.recents.first())
        server.close()
    }

    @Test fun `trip start still succeeds when the local prefs write fails`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(201).body(
            """{"id":10,"user_id":1,"vehicle_id":"bus-1","route_id":"5","gtfs_trip_id":"","start_time":"2026-08-04T08:30:00Z","status":"active"}""").build())
        val tripState = FakeTripStateStore()
        // The trip is already running on the server once recordUse is reached, so a disk error
        // there must not be reported to the driver as a failed start — their retry would 409.
        val failingPrefs = object : VehiclePrefsStore {
            override val favorites = MutableStateFlow(emptySet<String>())
            override val recents = MutableStateFlow(emptyList<String>())
            override suspend fun toggleFavorite(vehicleId: String) = Unit
            override suspend fun recordUse(vehicleId: String): Unit = throw IOException("disk full")
        }
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, tripState, failingPrefs, FakeSessionStore(), clock = { 500L })

        val result = repo.start("bus-1", "5", "", "20260804")

        assertTrue(result.isSuccess)
        assertNotNull(tripState.activeTrip.first())
        server.close()
    }

    @Test fun `a trip the phone can't save is ended on the server, so the driver's retry isn't refused`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(201).body(
            """{"id":9,"user_id":1,"vehicle_id":"bus-1","route_id":"5","gtfs_trip_id":"","start_time":"2026-08-04T08:30:00Z","status":"active"}""").build())
        server.enqueue(MockResponse.Builder().body("""{"status":"trip ended"}""").build())
        val unsaved = object : TripStateStore by FakeTripStateStore() {
            override suspend fun saveActiveTrip(trip: ActiveTrip): Unit = throw IOException("disk full")
        }
        val repo = TripRepository(TrackerApiProvider { apiFor(server) }, unsaved, FakeVehiclePrefsStore(), FakeSessionStore(), clock = { 500L })

        assertTrue(repo.start("bus-1", "5", "", "20260804").isFailure)

        assertEquals(2, server.requestCount)
        assertEquals("/api/v1/trips/start", server.takeRequest().target)
        val end = server.takeRequest()
        assertEquals("/api/v1/trips/end", end.target)
        assertEquals("9", Json.parseToJsonElement(end.body!!.utf8()).jsonObject["trip_id"]!!.jsonPrimitive.content)
        server.close()
    }

    @Test fun `recent routes dedupe and cap at five`() = runTest {
        val store = FakeTripStateStore()
        for (r in listOf("1", "2", "3", "1", "4", "5", "6")) store.addRecentRoute(r)
        assertEquals(listOf("6", "5", "4", "1", "3"), store.recentRoutes.first())
    }

    // --- Schedule catalog: GET /api/v1/gtfs/routes and .../routes/{id}/trips ---

    private val twoRoutesJson =
        """{"routes":[{"id":"R1","short_name":"1","long_name":"Straight","color":"0077C0","text_color":"FFFFFF","type":3},""" +
            """{"id":"R2","short_name":"2","long_name":"Loop","color":"","text_color":"","type":3}]}"""

    private val oneTripJson =
        """{"route_id":"R1","service_date":"20260922","timezone":"Africa/Nairobi","trips":[""" +
            """{"id":"T1","headsign":"North","direction_id":null,"starts_at":"2026-09-22T07:02:00+03:00",""" +
            """"ends_at":"2026-09-22T07:40:00+03:00","first_stop":"Stop ST1","last_stop":"Stop ST3"}]}"""

    private fun catalogFor(server: MockWebServer) = CatalogRepository(TrackerApiProvider { apiFor(server) })

    @Test fun `catalog routes parse, including a route the feed gave no colour`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().body(twoRoutesJson).build())

        val routes = catalogFor(server).routes().getOrThrow()

        assertEquals(listOf("R1", "R2"), routes.map { it.id })
        assertEquals("Straight", routes[0].longName)
        assertEquals("0077C0", routes[0].color)
        // route_color is optional in GTFS; "" has to survive as "" so the badge can fall back.
        assertEquals("", routes[1].color)
        assertEquals("", routes[1].textColor)
        server.close()
    }

    @Test fun `catalog routes 404 with a text plain body means no schedule is loaded`() = runTest {
        val server = MockWebServer().apply { start() }
        // What net/http's default mux answers when GTFS_STATIC_URL is unset and the catalog
        // routes were never registered: not JSON, so the body must never be parsed.
        server.enqueue(
            MockResponse.Builder().code(404)
                .setHeader("Content-Type", "text/plain; charset=utf-8")
                .body("404 page not found\n").build(),
        )

        val result = catalogFor(server).routes()

        assertTrue(result.exceptionOrNull() is ApiError.CatalogUnavailable)
        server.close()
    }

    @Test fun `catalog routes 503 means no schedule is loaded yet`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(503).body("""{"error":"schedule data unavailable"}""").build())

        val result = catalogFor(server).routes()

        assertTrue(result.exceptionOrNull() is ApiError.CatalogUnavailable)
        server.close()
    }

    @Test fun `catalog routes 401 still maps to Unauthorized`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(401).body("""{"error":"invalid token"}""").build())

        val result = catalogFor(server).routes()

        assertTrue(result.exceptionOrNull() is ApiError.Unauthorized)
        server.close()
    }

    @Test fun `catalog routes map a transport failure to a network error`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().onRequestStart(SocketEffect.CloseSocket()).build())

        val result = catalogFor(server).routes()

        assertEquals(ApiError.Other("network"), result.exceptionOrNull())
        server.close()
    }

    @Test fun `catalog trips keep the wire timestamps and a null direction id`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().body(oneTripJson).build())

        val page = catalogFor(server).trips("R1").getOrThrow()

        assertEquals("Africa/Nairobi", page.timezone)
        assertEquals("20260922", page.serviceDate)
        val trip = page.trips.single()
        assertEquals("T1", trip.id)
        assertNull(trip.directionId)
        // Parsed later, in the response's zone; the repository must not flatten the offset away.
        assertEquals("2026-09-22T07:02:00+03:00", trip.startsAt)
        assertEquals("Stop ST3", trip.lastStop)
        // No date parameter: the server picks today's service date in the agency's timezone.
        assertEquals("/api/v1/gtfs/routes/R1/trips", server.takeRequest().target)
        server.close()
    }

    @Test fun `catalog trips read each run's number and block`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(
            MockResponse.Builder().body(
                """{"route_id":"R1","service_date":"20260922","timezone":"Africa/Nairobi","trips":[""" +
                    """{"id":"T1","headsign":"North","short_name":"1503","block_id":"599-20","direction_id":null,""" +
                    """"starts_at":"2026-09-22T07:02:00+03:00","ends_at":"2026-09-22T07:40:00+03:00",""" +
                    """"first_stop":"Stop ST1","last_stop":"Stop ST3"}]}""",
            ).build(),
        )

        val trip = catalogFor(server).trips("R1").getOrThrow().trips.single()

        assertEquals("1503", trip.shortName)
        assertEquals("599-20", trip.blockId)
        server.close()
    }

    @Test fun `catalog trips from a server without run numbers or blocks still load, with both empty`() = runTest {
        val server = MockWebServer().apply { start() }
        // What a server from before #232 sends: neither field.
        server.enqueue(MockResponse.Builder().body(oneTripJson).build())

        val trip = catalogFor(server).trips("R1").getOrThrow().trips.single()

        assertEquals("", trip.shortName)
        assertEquals("", trip.blockId)
        server.close()
    }

    @Test fun `catalog trips percent-encode a route id containing a slash and a space`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().body(oneTripJson).build())

        catalogFor(server).trips("1/A Main")

        // A GTFS route_id is arbitrary text. Both characters have to stay inside one path
        // segment or the request lands on a different route, or on no route at all.
        assertEquals("/api/v1/gtfs/routes/1%2FA%20Main/trips", server.takeRequest().target)
        server.close()
    }

    @Test fun `catalog trips 404 is an unknown route, not a missing schedule`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(404).body("""{"error":"unknown route"}""").build())

        val result = catalogFor(server).trips("R9")

        // Falling back to manual entry here would be wrong: the routes call already succeeded,
        // so a schedule exists — this route just is not in it.
        assertTrue(result.exceptionOrNull() !is ApiError.CatalogUnavailable)
        assertTrue(result.exceptionOrNull() is ApiError.Other)
        server.close()
    }

    // --- Cold-start / no-server-URL crash regression coverage (Task 8 review finding) ---

    @Test fun `ApiHolder seeds synchronously without waiting for the async session collector`() {
        // A scope whose Job is already cancelled: launchIn's collector never runs, simulating
        // the cold-start race where VehicleScreen's ViewModel is constructed before the
        // background sessionStore.session collector has delivered its first emission.
        val sessions = FakeSessionStore()
        sessions.state.value = Session("http://example.com", "jwt", 1L)
        val neverRunsScope = CoroutineScope(Job().apply { cancel() })
        val holder = ApiHolder(sessions, neverRunsScope, clock = { 0L })

        // Must not throw despite the async collector never having run.
        holder.api()
    }

    @Test fun `vehicle repository returns failure instead of throwing when session has no server url`() = runTest {
        val holder = ApiHolder(FakeSessionStore(), CoroutineScope(Job().apply { cancel() }), clock = { 0L })
        val repo = VehicleRepository(TrackerApiProvider(holder::api), FakeSessionStore())

        val result = repo.myVehicles()

        assertTrue(result.isFailure)
        assertTrue(result.exceptionOrNull() is ApiError.Other)
    }

    // A viewer's session stored before Sign in refused them, or a driver's account made a viewer since: the driver API
    // refuses it with the 403 a rider token gets.
    @Test fun `the vehicle list's 403 is a viewer's only when the token says so`() = runTest {
        val server = MockWebServer().apply { start() }
        val url = server.url("/").toString()
        suspend fun vehiclesAs(token: String): Throwable? {
            val sessions = FakeSessionStore().apply { state.value = Session(url, token, 0L) }
            return VehicleRepository(TrackerApiProvider { ApiFactory { token }.create(url) }, sessions).myVehicles().exceptionOrNull()
        }

        server.enqueue(MockResponse.Builder().code(403).body("""{"error":"forbidden"}""").build())
        assertEquals(ApiError.ViewerAccount, vehiclesAs(jwtFor("9", role = "viewer")))
        server.enqueue(MockResponse.Builder().code(403).body("""{"error":"forbidden"}""").build())
        assertEquals("a driver's 403 reads as it did", ApiError.NotAssigned, vehiclesAs(jwtFor("2")))
        server.enqueue(MockResponse.Builder().code(500).build())
        assertTrue("a viewer's other failure is not about the account", vehiclesAs(jwtFor("9", role = "viewer")) is ApiError.Other)
        assertEquals(3, server.requestCount)
        server.close()
    }

    @Test fun `trip repository returns failure instead of throwing when session has no server url`() = runTest {
        val holder = ApiHolder(FakeSessionStore(), CoroutineScope(Job().apply { cancel() }), clock = { 0L })
        val repo = TripRepository(TrackerApiProvider(holder::api), FakeTripStateStore(), FakeVehiclePrefsStore(), FakeSessionStore(), clock = { 0L })

        val result = repo.start("bus-1", "5", "trip-1", "20260804")

        assertTrue(result.isFailure)
        assertTrue(result.exceptionOrNull() is ApiError.Other)
    }

    @Test fun `ApiHolder uses the new server after login even when signed-out cache had previous server`() = runTest {
        val serverA = MockWebServer().apply { start() }
        val serverB = MockWebServer().apply { start() }
        try {
            serverB.enqueue(MockResponse.Builder().body("[]").build())
            val sessions = FakeSessionStore().apply { state.value = Session(serverA.url("/").toString(), null, null) }
            val holder = ApiHolder(sessions, CoroutineScope(Job().apply { cancel() }), clock = { 0L })
            holder.api() // seeds cached copy with signed-out previous server
            sessions.saveLogin(serverB.url("/").toString(), "b@example.com", IssuedTokens("jwt-b", "rb", 1000L, 100L))

            assertTrue(holder.api().myVehicles().isEmpty())

            assertEquals(0, serverA.requestCount)
            assertEquals(1, serverB.requestCount)
            assertEquals("Bearer jwt-b", serverB.takeRequest().headers["Authorization"])
        } finally {
            serverA.close()
            serverB.close()
        }
    }

    @Test fun `ApiHolder picks up first login synchronously even after logged-out cache was seeded`() = runTest {
        val serverB = MockWebServer().apply { start() }
        try {
            serverB.enqueue(MockResponse.Builder().body("[]").build())
            val sessions = FakeSessionStore()
            val holder = ApiHolder(sessions, CoroutineScope(Job().apply { cancel() }), clock = { 0L })
            runCatching { holder.api() } // seeds cached copy with Session(null, null, null)
            sessions.saveLogin(serverB.url("/").toString(), "b@example.com", IssuedTokens("jwt-b", "rb", 1000L, 100L))

            assertTrue(holder.api().myVehicles().isEmpty())

            assertEquals(1, serverB.requestCount)
            assertEquals("Bearer jwt-b", serverB.takeRequest().headers["Authorization"])
        } finally {
            serverB.close()
        }
    }
}
