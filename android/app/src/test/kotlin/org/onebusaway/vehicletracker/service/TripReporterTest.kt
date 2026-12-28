package org.onebusaway.vehicletracker.service

import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.async
import kotlinx.coroutines.cancel
import kotlinx.coroutines.flow.flow
import kotlinx.coroutines.joinAll
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import kotlinx.coroutines.test.runCurrent
import kotlinx.coroutines.test.runTest
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import okhttp3.ResponseBody.Companion.toResponseBody
import mockwebserver3.Dispatcher
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import mockwebserver3.RecordedRequest
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.onebusaway.vehicletracker.data.ActiveTrip
import org.onebusaway.vehicletracker.data.FakeOfflineFixQueue
import org.onebusaway.vehicletracker.data.FakeSessionStore
import org.onebusaway.vehicletracker.data.FakeTripStateStore
import org.onebusaway.vehicletracker.data.OccupancyStatus
import org.onebusaway.vehicletracker.data.OfflineFixQueue
import org.onebusaway.vehicletracker.data.tooOldToUpload
import org.onebusaway.vehicletracker.data.Session
import org.onebusaway.vehicletracker.data.TrackingProblem
import org.onebusaway.vehicletracker.data.TrackingRepository
import org.onebusaway.vehicletracker.data.TrackingState
import org.onebusaway.vehicletracker.data.TripStateStore
import org.onebusaway.vehicletracker.data.api.ApiFactory
import org.onebusaway.vehicletracker.data.api.LocationReportDto
import org.onebusaway.vehicletracker.data.api.TrackerApi
import org.onebusaway.vehicletracker.data.api.TrackerApiProvider
import org.onebusaway.vehicletracker.di.ApiHolder
import retrofit2.HttpException
import retrofit2.Response
import java.io.IOException
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit

class TripReporterTest {
    private val trip = ActiveTrip(7L, "trip-0830", "bus-1", "5", "20260804", 100L)
    private fun fix(ts: Long = 1000L) = LocationFix(-1.29, 36.82, bearing = 180.0, speed = 8.5, accuracy = 12.0, timeEpochSec = ts)

    /** A clock that has moved on a whole report interval at every reading, so no report is held back. */
    private fun steppingClock(): () -> Long {
        var now = 0L
        return { now += REPORT_INTERVAL_MS; now }
    }

    /** A reporter for [signedInDriver], who owns [queue]. */
    private suspend fun reporterFor(
        api: TrackerApi,
        tracking: TrackingRepository = TrackingRepository(),
        elapsedMs: () -> Long = steppingClock(),
        queue: OfflineFixQueue = FakeOfflineFixQueue(),
        scheduler: BacklogUploadScheduler = FakeBacklogUploadScheduler(),
        trips: TripStateStore = FakeTripStateStore(),
    ): TripReporter {
        val counter = SentCounter(tracking, trips)
        val uploader = uploaderFor(api, queue, counter = counter)
        // As the service does before the first report.
        return TripReporter(TrackerApiProvider { api }, tracking, elapsedMs, queue, uploader, scheduler, trips, counter).apply { carryOnCount(trip) }
    }

    private suspend fun reporterWith(
        server: MockWebServer,
        queue: OfflineFixQueue = FakeOfflineFixQueue(),
        scheduler: BacklogUploadScheduler = FakeBacklogUploadScheduler(),
        trips: TripStateStore = FakeTripStateStore(),
        elapsedMs: () -> Long = steppingClock(),
    ): Pair<TripReporter, TrackingRepository> {
        val tracking = TrackingRepository()
        val api = ApiFactory { "jwt" }.create(server.url("/").toString())
        return reporterFor(api, tracking, elapsedMs, queue, scheduler, trips) to tracking
    }

    @Test fun `successful send increments counter and clears problem`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
        val (reporter, tracking) = reporterWith(server)

        reporter.report(trip, fix())

        assertEquals(1, tracking.state.value.fixesSent)
        assertEquals(TrackingProblem.NONE, tracking.state.value.problem)
        server.close()
    }

    @Test fun `network failure sets NO_NETWORK and success recovers`() = runTest {
        val server = MockWebServer().apply { start() }
        val (reporter, tracking) = reporterWith(server)
        server.close() // force connection failure

        reporter.report(trip, fix())
        assertEquals(TrackingProblem.NO_NETWORK, tracking.state.value.problem)

        val server2 = MockWebServer().apply { start() }
        server2.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
        val reporter2 = reporterFor(ApiFactory { "jwt" }.create(server2.url("/").toString()), tracking)
        reporter2.report(trip, fix())
        assertEquals(TrackingProblem.NONE, tracking.state.value.problem)
        server2.close()
    }

    /** A reporter whose client refreshes the token as the app's does, for [session] on [server]. */
    private suspend fun refreshingReporterWith(
        server: MockWebServer,
        session: (serverUrl: String) -> Session,
    ): Pair<TripReporter, TrackingRepository> {
        val tracking = TrackingRepository()
        val sessions = FakeSessionStore().apply { state.value = session(server.url("/").toString()) }
        val holder = ApiHolder(sessions, CoroutineScope(Job().apply { cancel() }), clock = { 1000L })
        val api = TrackerApiProvider(holder::api)
        val queue = FakeOfflineFixQueue()
        val trips = FakeTripStateStore()
        val counter = SentCounter(tracking, trips)
        val uploader = HistoryUploader(api, sessions, queue, counter)
        val reporter = TripReporter(api, tracking, steppingClock(), queue, uploader, FakeBacklogUploadScheduler(), trips, counter)
        reporter.carryOnCount(trip)
        return reporter to tracking
    }

    @Test fun `401 with no refresh token sets AUTH_EXPIRED`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(401).body("""{"error":"invalid token"}""").build())
        val (reporter, tracking) = refreshingReporterWith(server) { url -> Session(url, "jwt", 0L) }

        reporter.report(trip, fix())

        assertEquals(TrackingProblem.AUTH_EXPIRED, tracking.state.value.problem)
        assertEquals("nothing to refresh with", 1, server.requestCount)
        server.close()
    }

    @Test fun `401 is refreshed and the report goes through`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(401).body("""{"error":"invalid token"}""").build())
        server.enqueue(MockResponse.Builder().body("""{"access_token":"a2","refresh_token":"r2","expires_in":900}""").build())
        server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
        val (reporter, tracking) = refreshingReporterWith(server) { url -> Session(url, "a1", 1000L, "r1", 1900L) }

        reporter.report(trip, fix())

        assertEquals(1, tracking.state.value.fixesSent)
        assertEquals(TrackingProblem.NONE, tracking.state.value.problem)
        server.close()
    }

    // The session is still good, so the driver is told about the network, not asked to sign in.
    @Test fun `a refresh that can't get through sets NO_NETWORK, not AUTH_EXPIRED`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(401).body("""{"error":"invalid token"}""").build())
        server.enqueue(MockResponse.Builder().code(500).body("""{"error":"internal server error"}""").build())
        val (reporter, tracking) = refreshingReporterWith(server) { url -> Session(url, "a1", 1000L, "r1", 1900L) }

        reporter.report(trip, fix())

        assertEquals(TrackingProblem.NO_NETWORK, tracking.state.value.problem)
        server.close()
    }

    @Test fun `three consecutive timestamp 400s set CLOCK_SKEW`() = runTest {
        val server = MockWebServer().apply { start() }
        repeat(3) {
            server.enqueue(MockResponse.Builder().code(400)
                .body("""{"error":"timestamp must be within 5 minutes of server time"}""").build())
        }
        val (reporter, tracking) = reporterWith(server)

        repeat(2) { reporter.report(trip, fix()) }
        assertEquals(TrackingProblem.NONE, tracking.state.value.problem)
        reporter.report(trip, fix())
        assertEquals(TrackingProblem.CLOCK_SKEW, tracking.state.value.problem)
        server.close()
    }

    // A 429 says nothing about the server either way, so a server error the driver is already shown stays shown.
    @Test fun `429 is dropped and keeps the status as it was`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(500).body("""{"error":"internal"}""").build())
        server.enqueue(MockResponse.Builder().code(429).body("""{"error":"rate limit exceeded"}""").build())
        val (reporter, tracking) = reporterWith(server)

        reporter.report(trip, fix())
        assertEquals(TrackingProblem.SERVER_ERROR, tracking.state.value.problem)

        reporter.report(trip, fix())

        assertEquals("the 429 reached the server", 2, server.requestCount)
        assertEquals(TrackingProblem.SERVER_ERROR, tracking.state.value.problem)
        assertEquals(0, tracking.state.value.fixesSent)
        server.close()
    }

    @Test fun `gps unavailable takes precedence until restored`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(500).body("""{"error":"internal"}""").build())
        val (reporter, tracking) = reporterWith(server)

        reporter.report(trip, fix())
        assertEquals(TrackingProblem.SERVER_ERROR, tracking.state.value.problem)
        reporter.gpsAvailable(false)
        assertEquals(TrackingProblem.NO_GPS, tracking.state.value.problem)
        reporter.gpsAvailable(true)
        assertEquals("the send's own problem comes back", TrackingProblem.SERVER_ERROR, tracking.state.value.problem)
        server.close()
    }

    // Play services does not always say location is back after saying it had gone: seen at the start of a second
    // trip on the emulator, where the trip said No GPS while it reported every 10 seconds.
    @Test fun `a fix that arrives clears no gps`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
        val (reporter, tracking) = reporterWith(server)

        reporter.gpsAvailable(false)
        assertEquals(TrackingProblem.NO_GPS, tracking.state.value.problem)
        assertTrue(reporter.fixArrived(fix()))
        assertEquals("cleared as the fix arrives, before its report", TrackingProblem.NONE, tracking.state.value.problem)
        reporter.report(trip, fix())
        assertEquals(TrackingProblem.NONE, tracking.state.value.problem)
        assertEquals(1, tracking.state.value.fixesSent)
        server.close()
    }

    // The service launches a fix's report in a coroutine, so Play services can say location has gone after the fix
    // arrived and before its report runs (Aaron on #942). The report must not undo that.
    @Test fun `no gps said after a fix arrived stays when that fix is reported`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
        val (reporter, tracking) = reporterWith(server)

        assertTrue(reporter.fixArrived(fix()))
        reporter.gpsAvailable(false)
        reporter.report(trip, fix())
        assertEquals(1, server.requestCount)
        assertEquals(TrackingProblem.NO_GPS, tracking.state.value.problem)
        server.close()
    }

    // A phone with no satellites still gets fixes, from cell towers, and Play services still calls location
    // available. Seen on a Motorola: 34 fixes of 200 m and 600 m accuracy in a night, each one reported.
    @Test fun `a fix too coarse to use says no gps and the next good one clears it`() = runTest {
        val server = MockWebServer().apply { start() }
        val (reporter, tracking) = reporterWith(server)
        fun fixOf(accuracy: Double?) = fix().copy(accuracy = accuracy)

        assertTrue("no accuracy is nothing to judge by", reporter.fixArrived(fixOf(null)))
        assertTrue("the limit itself is fine", reporter.fixArrived(fixOf(MAX_FIX_ACCURACY_M)))
        assertEquals(TrackingProblem.NONE, tracking.state.value.problem)

        assertFalse(reporter.fixArrived(fixOf(MAX_FIX_ACCURACY_M + 0.5)))
        assertEquals(TrackingProblem.NO_GPS, tracking.state.value.problem)
        assertFalse("a cell tower's", reporter.fixArrived(fixOf(600.0)))
        assertEquals(TrackingProblem.NO_GPS, tracking.state.value.problem)

        assertTrue(reporter.fixArrived(fixOf(12.0)))
        assertEquals(TrackingProblem.NONE, tracking.state.value.problem)
        assertEquals("fixArrived sends nothing itself", 0, server.requestCount)
        server.close()
    }

    // The send's own problem is still there under No GPS, as it is when Play services says location has gone.
    @Test fun `a coarse fix keeps the send's problem for when a good one comes`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(500).body("""{"error":"internal"}""").build())
        val (reporter, tracking) = reporterWith(server)

        reporter.report(trip, fix())
        assertEquals(TrackingProblem.SERVER_ERROR, tracking.state.value.problem)
        assertFalse(reporter.fixArrived(fix().copy(accuracy = 600.0)))
        assertEquals(TrackingProblem.NO_GPS, tracking.state.value.problem)
        assertTrue(reporter.fixArrived(fix()))
        assertEquals(TrackingProblem.SERVER_ERROR, tracking.state.value.problem)
        server.close()
    }

    // A send's result that landed just as a coarse fix arrived could write its own status over No GPS (Aaron on
    // #977). Only the first coarse fix said No GPS then, so nothing brought it back while the fixes stayed coarse.
    @Test fun `every coarse fix says no gps again, whatever was shown since`() = runTest {
        val server = MockWebServer().apply { start() }
        val (reporter, tracking) = reporterWith(server)
        val coarse = fix().copy(accuracy = 600.0)

        assertFalse(reporter.fixArrived(coarse))
        assertEquals(TrackingProblem.NO_GPS, tracking.state.value.problem)
        tracking.update { it.copy(problem = TrackingProblem.NONE) }
        assertFalse(reporter.fixArrived(coarse))
        assertEquals(TrackingProblem.NO_GPS, tracking.state.value.problem)
        server.close()
    }

    // Each good fix shows the send's problem as it stands, so one a report has cleared does not come back with it.
    @Test fun `a good fix after a report went through shows no problem`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(500).body("""{"error":"internal"}""").build())
        server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
        val (reporter, tracking) = reporterWith(server)

        reporter.report(trip, fix())
        assertTrue(reporter.fixArrived(fix()))
        assertEquals(TrackingProblem.SERVER_ERROR, tracking.state.value.problem)
        reporter.report(trip, fix())
        assertEquals(2, server.requestCount)
        assertTrue(reporter.fixArrived(fix()))
        assertEquals(TrackingProblem.NONE, tracking.state.value.problem)
        server.close()
    }

    // Android's word that the network is gone was written into the status by the service, and since #988 the next
    // good fix, a second later with the tracking screen open, wrote No problem over it (#989).
    @Test fun `no network from Android stays through good fixes until a send has a result`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
        server.enqueue(MockResponse.Builder().code(429).body("""{"error":"rate limit exceeded"}""").build())
        server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
        val (reporter, tracking) = reporterWith(server)
        reporter.report(trip, fix())
        assertEquals(TrackingProblem.NONE, tracking.state.value.problem)

        reporter.networkLost()
        assertEquals(TrackingProblem.NO_NETWORK, tracking.state.value.problem)
        assertTrue(reporter.fixArrived(fix()))
        assertTrue(reporter.fixArrived(fix()))
        assertEquals(TrackingProblem.NO_NETWORK, tracking.state.value.problem)

        // A 429 keeps the status as it was, and so this too.
        reporter.report(trip, fix())
        assertEquals(2, server.requestCount)
        assertTrue(reporter.fixArrived(fix()))
        assertEquals(TrackingProblem.NO_NETWORK, tracking.state.value.problem)

        reporter.report(trip, fix())
        assertEquals(3, server.requestCount)
        assertEquals(TrackingProblem.NONE, tracking.state.value.problem)
        assertTrue(reporter.fixArrived(fix()))
        assertEquals(TrackingProblem.NONE, tracking.state.value.problem)
        server.close()
    }

    // A send's problem says more than No Network, and No GPS comes first as it does over a send's problem. Neither
    // forgets that the network is gone.
    @Test fun `no network from Android does not replace a send's problem or no gps`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(500).body("""{"error":"internal"}""").build())
        server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
        val (reporter, tracking) = reporterWith(server)

        reporter.report(trip, fix())
        reporter.networkLost()
        assertEquals(TrackingProblem.SERVER_ERROR, tracking.state.value.problem)
        assertTrue(reporter.fixArrived(fix()))
        assertEquals(TrackingProblem.SERVER_ERROR, tracking.state.value.problem)

        reporter.report(trip, fix())
        assertEquals(2, server.requestCount)
        assertEquals(TrackingProblem.NONE, tracking.state.value.problem)

        assertFalse(reporter.fixArrived(fix().copy(accuracy = 600.0)))
        reporter.networkLost()
        assertEquals(TrackingProblem.NO_GPS, tracking.state.value.problem)
        assertTrue(reporter.fixArrived(fix()))
        assertEquals(TrackingProblem.NO_NETWORK, tracking.state.value.problem)
        server.close()
    }

    @Test fun `invalid bearing dropped and negative speed clamped`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
        val (reporter, _) = reporterWith(server)

        reporter.report(trip, LocationFix(-1.29, 36.82, bearing = 361.0, speed = -1.0, accuracy = null, timeEpochSec = 1000L))

        val sent = kotlinx.serialization.json.Json.parseToJsonElement(
            server.takeRequest().body!!.utf8()).jsonObject
        org.junit.Assert.assertFalse(sent.containsKey("bearing"))
        assertEquals("0.0", sent["speed"].toString())
        server.close()
    }

    // The phone is online and the server is not taking the reports, so the banner must not stay green while the
    // vehicle is missing from the feed. It matches serverErrorsTurnTheBannerRed in the iOS LocationReporterTests.
    @Test fun `a 5xx or a 4xx nothing else covers sets SERVER_ERROR until a report is accepted`() = runTest {
        for (code in listOf(500, 501, 400, 404, 410, 422)) {
            val server = MockWebServer().apply { start() }
            server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
            server.enqueue(MockResponse.Builder().code(code).body("""{"error":"not for the driver to fix"}""").build())
            server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
            val (reporter, tracking) = reporterWith(server)

            reporter.report(trip, fix())
            assertEquals("HTTP $code", TrackingProblem.NONE, tracking.state.value.problem)

            reporter.report(trip, fix())
            assertEquals("HTTP $code", TrackingProblem.SERVER_ERROR, tracking.state.value.problem)
            assertEquals("HTTP $code: a refused report is not counted as sent", 1, tracking.state.value.fixesSent)

            reporter.report(trip, fix())
            assertEquals("HTTP $code: the next accepted report clears it", TrackingProblem.NONE, tracking.state.value.problem)
            assertEquals(2, tracking.state.value.fixesSent)
            server.close()
        }
    }

    @Test fun `the statuses with a meaning of their own do not set SERVER_ERROR`() = runTest {
        val cases = mapOf(
            401 to TrackingProblem.AUTH_EXPIRED,
            403 to TrackingProblem.REPORTS_REFUSED,
            409 to TrackingProblem.REPORTS_REFUSED,
            429 to TrackingProblem.NONE,
        )
        for ((code, expected) in cases) {
            val server = MockWebServer().apply { start() }
            server.enqueue(MockResponse.Builder().code(code).body("""{"error":"x"}""").build())
            val (reporter, tracking) = reporterWith(server)

            reporter.report(trip, fix())

            assertEquals("HTTP $code", expected, tracking.state.value.problem)
            server.close()
        }
    }

    @Test fun `a timestamp 400 is not a server error until it sets CLOCK_SKEW`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(400).body("""{"error":"timestamp must be within 5 minutes of server time"}""").build())
        val (reporter, tracking) = reporterWith(server)

        reporter.report(trip, fix())

        assertEquals(TrackingProblem.NONE, tracking.state.value.problem)
        server.close()
    }

    // A vehicle deactivated or unassigned mid-shift, or a trip no longer active on the server:
    // every report is refused, and the driver must see that rather than a healthy status.
    @Test fun `403 and 409 set REPORTS_REFUSED until a report is accepted`() = runTest {
        for (code in listOf(403, 409)) {
            val server = MockWebServer().apply { start() }
            server.enqueue(MockResponse.Builder().code(code).body("""{"error":"refused"}""").build())
            server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
            val (reporter, tracking) = reporterWith(server)

            reporter.report(trip, fix())
            assertEquals("HTTP $code", TrackingProblem.REPORTS_REFUSED, tracking.state.value.problem)
            assertEquals(0, tracking.state.value.fixesSent)

            reporter.report(trip, fix())
            assertEquals(TrackingProblem.NONE, tracking.state.value.problem)
            server.close()
        }
    }

    @Test fun `400 without timestamp in body sets SERVER_ERROR and does not increment counter`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(400).body("""{"error":"invalid vehicle_id"}""").build())
        val (reporter, tracking) = reporterWith(server)

        reporter.report(trip, fix())

        assertEquals(TrackingProblem.SERVER_ERROR, tracking.state.value.problem)
        assertEquals(0, tracking.state.value.fixesSent)
        server.close()
    }

    @Test fun `success resets the consecutive timestamp reject streak`() = runTest {
        val server = MockWebServer().apply { start() }
        repeat(2) {
            server.enqueue(MockResponse.Builder().code(400)
                .body("""{"error":"timestamp must be within 5 minutes of server time"}""").build())
        }
        server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
        repeat(2) {
            server.enqueue(MockResponse.Builder().code(400)
                .body("""{"error":"timestamp must be within 5 minutes of server time"}""").build())
        }
        val (reporter, tracking) = reporterWith(server)

        repeat(2) { reporter.report(trip, fix()) } // two rejects, no flip yet
        reporter.report(trip, fix()) // success resets streak
        repeat(2) { reporter.report(trip, fix()) } // two more rejects, streak restarted so still below threshold

        assertEquals(TrackingProblem.NONE, tracking.state.value.problem)
        server.close()
    }

    @Test fun `an unrelated server failure breaks the timestamp reject streak`() = runTest {
        MockWebServer().use { server ->
            server.start()
            for (code in listOf(400, 400, 500, 400)) {
                val body = if (code == 400) {
                    """{"error":"timestamp must be within 5 minutes of server time"}"""
                } else {
                    """{"error":"internal server error"}"""
                }
                server.enqueue(MockResponse.Builder().code(code).body(body).build())
            }
            val (reporter, tracking) = reporterWith(server)

            repeat(4) { index -> reporter.report(trip, fix(1000L + index * 10)) }

            assertEquals(4, server.requestCount)
            assertEquals(TrackingProblem.SERVER_ERROR, tracking.state.value.problem)
        }
    }

    @Test fun `report sends route_id and start_date, and trip_id only when a gtfs id exists`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
        server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
        val (reporter, _) = reporterWith(server)

        reporter.report(trip, fix())
        val withTrip = Json.parseToJsonElement(server.takeRequest().body!!.utf8()).jsonObject
        assertEquals("trip-0830", withTrip["trip_id"]!!.jsonPrimitive.content)
        assertEquals("5", withTrip["route_id"]!!.jsonPrimitive.content)
        assertEquals("20260804", withTrip["start_date"]!!.jsonPrimitive.content)

        reporter.report(trip.copy(gtfsTripId = ""), fix())
        val routeOnly = Json.parseToJsonElement(server.takeRequest().body!!.utf8()).jsonObject
        assertEquals(false, routeOnly.containsKey("trip_id"))
        assertEquals("5", routeOnly["route_id"]!!.jsonPrimitive.content)
        server.close()
    }

    @Test fun `fixes a second apart are reported about as often as fixes ten seconds apart`() = runTest {
        val server = MockWebServer().apply { start() }
        repeat(3) { server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build()) }
        var now = 0L
        val (reporter, tracking) = reporterWith(server) { now }

        repeat(21) { second ->
            now = second * 1_000L
            reporter.report(trip, fix())
        }

        // The fixes at 0 s, 9 s and 18 s: the pace at which fixes asked for ten seconds apart arrive.
        assertEquals(3, server.requestCount)
        assertEquals(3, tracking.state.value.fixesSent)
        server.close()
    }

    /**
     * With no screen open the service asks for a fix every ten seconds, and Android hands each one
     * over about nine seconds after the last. Every one of them is a report: a threshold that held
     * back the early ones would halve the rate.
     */
    @Test fun `fixes asked for ten seconds apart are all reported, as early as they arrive`() = runTest {
        val server = MockWebServer().apply { start() }
        val arrivals = listOf(0L, 9_050L, 18_000L, 27_100L, 37_100L, 46_000L)
        repeat(arrivals.size) { server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build()) }
        var now = 0L
        val (reporter, tracking) = reporterWith(server) { now }

        for (arrival in arrivals) {
            now = arrival
            reporter.report(trip, fix())
        }

        assertEquals(arrivals.size, tracking.state.value.fixesSent)
        server.close()
    }

    @Test fun `a fix one millisecond short of due is held back`() = runTest {
        val server = MockWebServer().apply { start() }
        repeat(2) { server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build()) }
        var now = 0L
        val (reporter, _) = reporterWith(server) { now }

        reporter.report(trip, fix())
        now = 8_499L
        reporter.report(trip, fix())
        assertEquals(1, server.requestCount)

        now = 8_500L
        reporter.report(trip, fix())
        assertEquals(2, server.requestCount)
        server.close()
    }

    @Test fun `a fix held back changes nothing the driver sees`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(401).body("""{"error":"invalid token"}""").build())
        var now = 0L
        val (reporter, tracking) = reporterWith(server) { now }
        reporter.report(trip, fix())
        val afterFirst = tracking.state.value

        now = 1_000L
        reporter.report(trip, fix())

        assertEquals(1, server.requestCount)
        assertEquals(afterFirst, tracking.state.value)
        assertEquals(TrackingProblem.AUTH_EXPIRED, tracking.state.value.problem)
        server.close()
    }

    /**
     * A slow network can hold a report up for longer than the gap between two of them. The second
     * must not set off after it: the two could arrive in the wrong order and leave the server with
     * the older position.
     */
    @Test fun `a fix that arrives while a report is still on its way is dropped`() = runBlocking {
        val server = MockWebServer()
        val release = CountDownLatch(1)
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                release.await(10, TimeUnit.SECONDS)
                return MockResponse.Builder().code(201).body("""{"status":"ok"}""").build()
            }
        }
        server.start()
        var now = 0L
        val (reporter, tracking) = reporterWith(server) { now }

        val first = async(Dispatchers.IO) { reporter.report(trip, fix()) }
        assertNotNull("the first report reached the server", server.takeRequest(5, TimeUnit.SECONDS))
        now = 9_000L
        reporter.report(trip, fix())

        assertEquals(1, server.requestCount)
        release.countDown()
        first.await()
        assertEquals(1, tracking.state.value.fixesSent)

        // The dropped fix did not use up a turn: the next one goes as soon as the way is clear.
        now = 9_100L
        reporter.report(trip, fix())
        assertEquals(2, server.requestCount)
        server.close()
    }

    // A fix that could not be sent is kept, and uploaded for history once reports go through again.
    @Test fun `a fix sent offline is queued and uploaded once the connection is back`() = runTest {
        val queue = FakeOfflineFixQueue()
        val offline = MockWebServer().apply { start() }
        val (offlineReporter, tracking) = reporterWith(offline, queue = queue)
        offline.close()
        offlineReporter.report(trip, fix(ts = 1000L))
        offlineReporter.report(trip, fix(ts = 1010L))
        assertEquals(listOf(1000L, 1010L), queue.queued.map { it.timestamp })
        assertEquals(TrackingProblem.NO_NETWORK, tracking.state.value.problem)

        val online = MockWebServer().apply { start() }
        online.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
        online.enqueue(MockResponse.Builder().code(201).body("""{"saved":2}""").build())
        val (reporter, _) = reporterWith(online, queue = queue)
        reporter.report(trip, fix(ts = 1020L))

        assertEquals("/api/v1/locations", online.takeRequest().target)
        val upload = online.takeRequest()
        assertEquals("/api/v1/locations/history", upload.target)
        val body = Json.parseToJsonElement(upload.body!!.utf8()).jsonObject
        assertEquals("bus-1", body["vehicle_id"]!!.jsonPrimitive.content)
        assertEquals(listOf(1000L, 1010L), body["points"]!!.jsonArray.map { it.jsonObject["timestamp"]!!.jsonPrimitive.content.toLong() })
        assertEquals(0, queue.queued.size)
        online.close()
    }

    // The proxy in front of the server (docs/deployment.md, section 7) answers these for it while it restarts, has
    // crashed or is too slow. The phone is online all along, so no report fails for want of a connection.
    @Test fun `a report the proxy answers for a server that is down is queued and uploaded once the server is back`() = runTest {
        for (code in listOf(502, 503, 504)) {
            val queue = FakeOfflineFixQueue()
            val scheduler = FakeBacklogUploadScheduler()
            val server = MockWebServer().apply { start() }
            repeat(2) { server.enqueue(MockResponse.Builder().code(code).body("<html><body>$code</body></html>").build()) }
            server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
            server.enqueue(MockResponse.Builder().code(201).body("""{"saved":2}""").build())
            val (reporter, tracking) = reporterWith(server, queue = queue, scheduler = scheduler)

            reporter.report(trip, fix(ts = 1000L))
            reporter.report(trip, fix(ts = 1010L))
            assertEquals("HTTP $code", listOf(1000L, 1010L), queue.queued.map { it.timestamp })
            assertEquals("HTTP $code", 2, scheduler.scheduled)
            assertEquals("HTTP $code", 0, tracking.state.value.fixesSent)
            assertEquals("HTTP $code: it is a server error, though the report is kept", TrackingProblem.SERVER_ERROR, tracking.state.value.problem)

            reporter.report(trip, fix(ts = 1020L))
            assertEquals("HTTP $code", 4, server.requestCount)
            repeat(3) { server.takeRequest() }
            val upload = server.takeRequest()
            assertEquals("HTTP $code", "/api/v1/locations/history", upload.target)
            val points = Json.parseToJsonElement(upload.body!!.utf8()).jsonObject["points"]!!.jsonArray
            assertEquals("HTTP $code", listOf(1000L, 1010L), points.map { it.jsonObject["timestamp"]!!.jsonPrimitive.content.toLong() })
            assertEquals("HTTP $code", 0, queue.queued.size)
            server.close()
        }
    }

    // Without it the fix waits for a live report, which may be the next trip's.
    @Test fun `a queued fix schedules the backlog upload, a sent or lost one doesn't`() = runTest {
        val scheduler = FakeBacklogUploadScheduler()
        val queue = FailingQueue()
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
        val (reporter, _) = reporterWith(server, queue = queue, scheduler = scheduler)

        reporter.report(trip, fix())
        assertEquals("sent", 0, scheduler.scheduled)

        server.close()
        reporter.report(trip, fix())
        assertEquals("queued", 1, scheduler.scheduled)

        queue.addFails = true
        reporter.report(trip, fix())
        assertEquals("lost to a full disk", 1, scheduler.scheduled)
    }

    @Test fun `a history upload refused for good is dropped, a passing failure is kept`() = runTest {
        for ((code, kept) in listOf(403 to 0, 400 to 0, 429 to 1, 500 to 1)) {
            val queue = FakeOfflineFixQueue()
            val offline = MockWebServer().apply { start() }
            val (offlineReporter, _) = reporterWith(offline, queue = queue)
            offline.close()
            offlineReporter.report(trip, fix(ts = 1000L))

            val online = MockWebServer().apply { start() }
            online.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
            online.enqueue(MockResponse.Builder().code(code).body("""{"error":"x"}""").build())
            val (reporter, _) = reporterWith(online, queue = queue)
            reporter.report(trip, fix(ts = 1020L))
            assertEquals("HTTP $code", kept, queue.queued.size)
            online.close()
        }
    }

    @Test fun `queued fixes older than a day are not uploaded`() = runTest {
        val queue = FakeOfflineFixQueue()
        val offline = MockWebServer().apply { start() }
        val (offlineReporter, _) = reporterWith(offline, queue = queue)
        offline.close()
        offlineReporter.report(trip, fix(ts = 1000L))

        val online = MockWebServer().apply { start() }
        online.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
        val (reporter, _) = reporterWith(online, queue = queue)
        reporter.report(trip, fix(ts = 1000L + 25 * 3600L))

        assertEquals(1, online.requestCount)
        assertEquals(0, queue.queued.size)
        online.close()
    }

    @Test fun `a report refused by the server is not queued`() = runTest {
        val queue = FakeOfflineFixQueue()
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(500).body("""{"error":"boom"}""").build())
        val (reporter, _) = reporterWith(server, queue = queue)
        reporter.report(trip, fix())
        assertEquals(0, queue.queued.size)
        assertEquals(1, server.requestCount)
        server.close()
    }

    /** A queue on a full disk: the calls switched on throw, as its file would. */
    private class FailingQueue(val inner: FakeOfflineFixQueue = FakeOfflineFixQueue()) : OfflineFixQueue by inner {
        var addFails = false
        var oldestFails = false
        var removeFails = false

        override suspend fun add(report: LocationReportDto) {
            if (addFails) throw IOException("No space left on device")
            inner.add(report)
        }

        override suspend fun oldest(max: Int): List<LocationReportDto> {
            if (oldestFails) throw IOException("I/O error")
            return inner.oldest(max)
        }

        override suspend fun oldestForUpload(max: Int, account: String, nowEpochSec: Long): List<LocationReportDto>? {
            if (oldestFails) throw IOException("I/O error")
            if (removeFails && inner.queued.any { tooOldToUpload(it.timestamp, nowEpochSec) }) {
                throw IOException("No space left on device")
            }
            return inner.oldestForUpload(max, account, nowEpochSec)
        }

        override suspend fun remove(fixes: List<LocationReportDto>) {
            if (removeFails) throw IOException("No space left on device")
            inner.remove(fixes)
        }
    }

    // The service launches each report with no exception handler, so a throw here would end
    // tracking mid-trip. Losing the one fix is better.
    @Test fun `a fix the queue can't store is lost, not the trip`() = runTest {
        val queue = FailingQueue().apply { addFails = true }
        val server = MockWebServer().apply { start() }
        val (reporter, tracking) = reporterWith(server, queue = queue)
        server.close()

        reporter.report(trip, fix())

        assertEquals(TrackingProblem.NO_NETWORK, tracking.state.value.problem)
        assertEquals(0, queue.inner.queued.size)
    }

    @Test fun `a queue that can't be read doesn't fail the report that went through`() = runTest {
        val queue = FailingQueue().apply { oldestFails = true }
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
        val (reporter, tracking) = reporterWith(server, queue = queue)

        reporter.report(trip, fix())

        assertEquals(1, tracking.state.value.fixesSent)
        assertEquals(TrackingProblem.NONE, tracking.state.value.problem)
        assertEquals(1, server.requestCount)
        server.close()
    }

    // Both places a batch is dropped: fixes too old to upload, and an upload refused for good.
    @Test fun `a queue that can't drop fixes doesn't fail the report that went through`() = runTest {
        for ((label, reportTs, historyCode) in listOf(
            Triple("too old", 1000L + 25 * 3600L, null),
            Triple("refused", 1020L, 403),
        )) {
            val queue = FailingQueue()
            val offline = MockWebServer().apply { start() }
            val (offlineReporter, _) = reporterWith(offline, queue = queue)
            offline.close()
            offlineReporter.report(trip, fix(ts = 1000L))
            queue.removeFails = true

            val online = MockWebServer().apply { start() }
            online.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
            historyCode?.let { online.enqueue(MockResponse.Builder().code(it).body("""{"error":"x"}""").build()) }
            val (reporter, tracking) = reporterWith(online, queue = queue)
            reporter.report(trip, fix(ts = reportTs))

            assertEquals(label, 1, tracking.state.value.fixesSent)
            assertEquals(label, 1, queue.inner.queued.size)
            online.close()
        }
    }

    private suspend fun slowReporter(
        api: SlowHistoryApi,
        queue: OfflineFixQueue,
        scheduler: BacklogUploadScheduler = FakeBacklogUploadScheduler(),
    ) = reporterFor(api, queue = queue, scheduler = scheduler)

    // Live fixes that can't go are dropped, not queued, so an upload holding them back loses them.
    @Test fun `a live fix still goes while a history upload is on its way`() = runTest {
        val api = SlowHistoryApi()
        val queue = FakeOfflineFixQueue().apply { add(queuedFix("bus-1")) }
        val reporter = slowReporter(api, queue)

        val first = launch { reporter.report(trip, fix(ts = 1020L)) }
        runCurrent()
        assertEquals("the upload is on its way", listOf("bus-1"), api.uploads)

        val second = launch { reporter.report(trip, fix(ts = 1030L)) }
        runCurrent()
        assertEquals(2, api.liveReports)

        api.finishUploads.complete(Unit)
        joinAll(first, second)
    }

    @Test fun `reports during an upload start no other, and the next report after it does`() = runTest {
        val api = SlowHistoryApi()
        val queue = FakeOfflineFixQueue().apply {
            add(queuedFix("bus-1"))
            add(queuedFix("bus-2"))
        }
        val scheduler = FakeBacklogUploadScheduler()
        val reporter = slowReporter(api, queue, scheduler)

        val reports = (0..2).map { i ->
            launch { reporter.report(trip, fix(ts = 1020L + 10 * i)) }.also { runCurrent() }
        }
        assertEquals(3, api.liveReports)
        assertEquals(listOf("bus-1"), api.uploads)
        assertEquals("no batch has gone yet", 0, scheduler.scheduledAfresh)

        api.finishUploads.complete(Unit)
        reports.joinAll()
        reporter.report(trip, fix(ts = 1050L))
        assertEquals(listOf("bus-1", "bus-2"), api.uploads)
        assertEquals(0, queue.queued.size)
    }

    @Test fun `the backlog uploads only after a live report goes through`() = runTest {
        for (failure in listOf(HttpException(Response.error<Unit>(500, "{}".toResponseBody())), IOException("unreachable"))) {
            val api = SlowHistoryApi().apply {
                finishUploads.complete(Unit)
                liveFailure = failure
            }
            val queue = FakeOfflineFixQueue().apply { add(queuedFix("bus-1")) }
            val reporter = slowReporter(api, queue)

            reporter.report(trip, fix(ts = 1020L))
            assertEquals("$failure", emptyList<String>(), api.uploads)

            api.liveFailure = null
            reporter.report(trip, fix(ts = 1030L))
            assertEquals("$failure", listOf("bus-1"), api.uploads)
        }
    }

    // JobScheduler puts a job that keeps failing off for longer each time, for hours in the end. A batch that goes
    // shows the server is taking uploads again, so the job starts over without that wait.
    @Test fun `a batch that goes with more queued behind it schedules the backlog job afresh`() = runTest {
        val api = SlowHistoryApi().apply { finishUploads.complete(Unit) }
        val queue = FakeOfflineFixQueue().apply {
            add(queuedFix("bus-1"))
            add(queuedFix("bus-2"))
        }
        val scheduler = FakeBacklogUploadScheduler()
        val reporter = reporterFor(api, queue = queue, scheduler = scheduler)

        reporter.report(trip, fix(ts = 1020L))
        assertEquals(listOf("bus-1"), api.uploads)
        assertEquals("bus-2 is still queued", 1, scheduler.scheduledAfresh)

        reporter.report(trip, fix(ts = 1030L))
        assertEquals(listOf("bus-1", "bus-2"), api.uploads)
        assertEquals("nothing is left for the job", 1, scheduler.scheduledAfresh)
        assertEquals("only a fix just queued leaves a waiting job as it is", 0, scheduler.scheduled)
    }

    // The upload has just been refused, so the job's wait may still be earned. The next report tries a batch anyway.
    @Test fun `a batch that stays queued leaves the backlog job as it is`() = runTest {
        for (failure in listOf(HttpException(Response.error<Unit>(429, "{}".toResponseBody())), HttpException(Response.error<Unit>(500, "{}".toResponseBody())), IOException("unreachable"))) {
            val api = SlowHistoryApi().apply {
                finishUploads.complete(Unit)
                historyFailure = { failure }
            }
            val queue = FakeOfflineFixQueue().apply {
                add(queuedFix("bus-1"))
                add(queuedFix("bus-2"))
            }
            val scheduler = FakeBacklogUploadScheduler()
            val reporter = reporterFor(api, queue = queue, scheduler = scheduler)

            reporter.report(trip, fix(ts = 1020L))

            assertEquals("$failure", listOf("bus-1"), api.uploads)
            assertEquals("$failure", 2, queue.queued.size)
            assertEquals("$failure", 0, scheduler.scheduledAfresh)
        }
    }

    // The job would give up at once: nobody is signed in to the account these fixes were queued under.
    @Test fun `fixes queued under another account do not schedule the backlog job afresh`() = runTest {
        val api = SlowHistoryApi().apply { finishUploads.complete(Unit) }
        val queue = FakeOfflineFixQueue().apply {
            claimFor("http://localhost other@example.com")
            add(queuedFix("bus-1"))
        }
        val scheduler = FakeBacklogUploadScheduler()
        val reporter = reporterFor(api, queue = queue, scheduler = scheduler)

        reporter.report(trip, fix(ts = 1020L))

        assertEquals(1, api.liveReports)
        assertEquals(emptyList<String>(), api.uploads)
        assertEquals(0, scheduler.scheduledAfresh)
    }

    @Test fun `a queue that can't be read once the batch has gone doesn't fail the report`() = runTest {
        val api = SlowHistoryApi().apply { finishUploads.complete(Unit) }
        val inner = FakeOfflineFixQueue().apply {
            add(queuedFix("bus-1"))
            add(queuedFix("bus-2"))
        }
        val queue = object : OfflineFixQueue by inner {
            override suspend fun oldest(max: Int): List<LocationReportDto> = throw IOException("I/O error")
        }
        val tracking = TrackingRepository()
        val scheduler = FakeBacklogUploadScheduler()
        val reporter = reporterFor(api, tracking, queue = queue, scheduler = scheduler)

        reporter.report(trip, fix(ts = 1020L))

        assertEquals(1, tracking.state.value.fixesSent)
        assertEquals("the batch went before the read failed", listOf("bus-2"), inner.queued.map { it.vehicleId })
        assertEquals(0, scheduler.scheduledAfresh)
    }

    // --- How full the vehicle is, which the driver can change at any time during the trip ---

    private fun MockWebServer.reportBodies() = List(requestCount) { Json.parseToJsonElement(takeRequest().body!!.utf8()).jsonObject }

    // The feed keeps what the latest report says, so a report that leaves it out clears it there.
    @Test fun `every report carries the trip's occupancy as it stands then`() = runTest {
        val server = MockWebServer().apply { start() }
        repeat(3) { server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build()) }
        // The service read the trip before the driver chose; the store has what they chose since.
        val trips = FakeTripStateStore().apply { tripState.value = trip }
        val (reporter, _) = reporterWith(server, trips = trips)

        trips.setOccupancy(7L, OccupancyStatus.STANDING_ROOM_ONLY)
        reporter.report(trip, fix(ts = 1000L))
        trips.setOccupancy(7L, OccupancyStatus.FULL)
        reporter.report(trip, fix(ts = 1010L))
        trips.setOccupancy(7L, null)
        reporter.report(trip, fix(ts = 1020L))

        val sent = server.reportBodies()
        assertEquals(3, sent.size)
        assertEquals("STANDING_ROOM_ONLY", sent[0]["occupancy_status"]?.jsonPrimitive?.content)
        assertEquals("FULL", sent[1]["occupancy_status"]?.jsonPrimitive?.content)
        assertFalse("cleared, so left out", sent[2].containsKey("occupancy_status"))
        server.close()
    }

    @Test fun `a report carries no occupancy but its own trip's`() = runTest {
        val server = MockWebServer().apply { start() }
        repeat(2) { server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build()) }
        val trips = FakeTripStateStore().apply { tripState.value = trip.copy(tripDbId = 8L, occupancy = OccupancyStatus.FULL) }
        val (reporter, _) = reporterWith(server, trips = trips)

        reporter.report(trip, fix(ts = 1000L))
        trips.tripState.value = null
        reporter.report(trip, fix(ts = 1010L))

        val sent = server.reportBodies()
        assertEquals(2, sent.size)
        sent.forEach { assertFalse(it.containsKey("occupancy_status")) }
        server.close()
    }

    @Test fun `a fix queued offline keeps the occupancy it was recorded with`() = runTest {
        val server = MockWebServer().apply { start() }
        val trips = FakeTripStateStore().apply { tripState.value = trip.copy(occupancy = OccupancyStatus.FEW_SEATS_AVAILABLE) }
        val queue = FakeOfflineFixQueue()
        val (reporter, _) = reporterWith(server, queue = queue, trips = trips)
        server.close()

        reporter.report(trip, fix())
        trips.setOccupancy(7L, OccupancyStatus.FULL)

        assertEquals(listOf(OccupancyStatus.FEW_SEATS_AVAILABLE), queue.queued.map { it.occupancyStatus })
    }

    @Test fun `a trip store that cannot be read sends the report without occupancy`() = runTest {
        val server = MockWebServer().apply { start() }
        server.enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
        val unreadable = object : TripStateStore by FakeTripStateStore() {
            override val activeTrip = flow<ActiveTrip?> { throw IOException("unreadable") }
        }
        val (reporter, _) = reporterWith(server, trips = unreadable)

        reporter.report(trip, fix())

        val sent = server.reportBodies()
        assertEquals(1, sent.size)
        assertFalse(sent[0].containsKey("occupancy_status"))
        server.close()
    }

    // --- The sent count, kept with the trip so the app can be killed without losing it ---

    private fun MockWebServer.accepting(reports: Int) = repeat(reports) {
        enqueue(MockResponse.Builder().code(201).body("""{"status":"ok"}""").build())
    }

    /** A store holding [trip], with [sent] kept as its count. */
    private fun storing(trip: ActiveTrip, sent: Int? = null) = FakeTripStateStore().apply {
        tripState.value = trip
        sentState = sent?.let { trip.tripDbId to it }
    }

    @Test fun `every report the server takes is kept with its trip`() = runTest {
        val server = MockWebServer().apply { start() }
        server.accepting(2)
        server.enqueue(MockResponse.Builder().code(500).body("{}").build())
        val trips = storing(trip)
        val (reporter, _) = reporterWith(server, trips = trips)

        reporter.report(trip, fix(1000))
        assertEquals(trip.tripDbId to 1, trips.sentState)
        reporter.report(trip, fix(1010))
        assertEquals(trip.tripDbId to 2, trips.sentState)
        reporter.report(trip, fix(1020))
        assertEquals("one the server did not take is not counted", trip.tripDbId to 2, trips.sentState)
        assertEquals(3, server.requestCount)
        server.close()
    }

    @Test fun `a trip restarted after the app was killed carries on from the count it kept`() = runTest {
        val server = MockWebServer().apply { start() }
        server.accepting(1)
        val trips = storing(trip, sent = 141)
        // A new process: a tracking state and a reporter of its own, and the store as it was.
        val (reporter, tracking) = reporterWith(server, trips = trips)

        reporter.carryOnCount(trip)
        assertEquals("shown before the first report goes", 141, tracking.state.value.fixesSent)

        reporter.report(trip, fix())
        assertEquals(142, tracking.state.value.fixesSent)
        assertEquals(trip.tripDbId to 142, trips.sentState)
        server.close()
    }

    @Test fun `a report that lands as the service empties the tracking state counts on from the trip's count`() = runTest {
        val server = MockWebServer().apply { start() }
        server.accepting(1)
        val trips = storing(trip, sent = 141)
        val (reporter, tracking) = reporterWith(server, trips = trips)
        reporter.carryOnCount(trip)

        reporter.stopShowingCount()
        tracking.update { TrackingState() }
        reporter.report(trip, fix())

        assertEquals("not 1 over the trip's 141", trip.tripDbId to 142, trips.sentState)
        assertEquals("nothing shows it once the service has stopped", 0, tracking.state.value.fixesSent)
        server.close()
    }

    // Reports kept through an outage reach the server too, just later, so the driver's number has them (#1255).
    @Test fun `reports kept through an outage are counted once they are uploaded`() = runTest {
        val api = SlowHistoryApi().apply { finishUploads.complete(Unit) }
        val tracking = TrackingRepository()
        val trips = storing(trip)
        val reporter = reporterFor(api, tracking, trips = trips)

        reporter.report(trip, fix(1000))
        api.liveFailure = IOException("unreachable")
        (1010L..1030L step 10).forEach { reporter.report(trip, fix(it)) }
        assertEquals("none of the three has gone yet", 1, tracking.state.value.fixesSent)

        api.liveFailure = null
        reporter.report(trip, fix(1040))
        assertEquals(5, tracking.state.value.fixesSent)
        assertEquals(trip.tripDbId to 5, trips.sentState)
    }

    // The driver ran the same GTFS trip twice on one vehicle, so only the server's trip id tells the two apart.
    @Test fun `reports kept on an earlier trip are uploaded apart and not counted for this one`() = runTest {
        val api = SlowHistoryApi().apply { finishUploads.complete(Unit) }
        val queue = FakeOfflineFixQueue().apply {
            add(queuedFix(trip.vehicleId, timestamp = 900L).copy(tripDbId = 6L))
            add(queuedFix(trip.vehicleId, timestamp = 910L).copy(tripDbId = 6L))
            add(queuedFix(trip.vehicleId, timestamp = 1000L).copy(tripDbId = trip.tripDbId))
        }
        val tracking = TrackingRepository()
        val trips = storing(trip)
        val reporter = reporterFor(api, tracking, queue = queue, trips = trips)

        reporter.report(trip, fix(1010))
        assertEquals("the earlier trip's two went, and stay out of the count", 1, tracking.state.value.fixesSent)
        assertEquals("this trip's waits for a batch of its own", listOf(1000L), queue.queued.map { it.timestamp })

        reporter.report(trip, fix(1020))
        assertEquals("two live and one uploaded", 3, tracking.state.value.fixesSent)
        assertEquals(trip.tripDbId to 3, trips.sentState)
    }

    @Test fun `a fix queued by a build that did not keep its trip is uploaded and not counted`() = runTest {
        val api = SlowHistoryApi().apply { finishUploads.complete(Unit) }
        val queue = FakeOfflineFixQueue().apply { add(queuedFix(trip.vehicleId, timestamp = 1000L)) }
        val tracking = TrackingRepository()
        val reporter = reporterFor(api, tracking, queue = queue, trips = storing(trip))

        reporter.report(trip, fix(1010))

        assertEquals(0, queue.queued.size)
        assertEquals(1, tracking.state.value.fixesSent)
    }

    @Test fun `a batch refused for good adds nothing to the count`() = runTest {
        val api = SlowHistoryApi().apply {
            finishUploads.complete(Unit)
            historyFailure = { HttpException(Response.error<Unit>(403, "{}".toResponseBody())) }
        }
        val queue = FakeOfflineFixQueue().apply { add(queuedFix(trip.vehicleId, timestamp = 1000L).copy(tripDbId = trip.tripDbId)) }
        val tracking = TrackingRepository()
        val reporter = reporterFor(api, tracking, queue = queue, trips = storing(trip))

        reporter.report(trip, fix(1010))

        assertEquals("dropped", 0, queue.queued.size)
        assertEquals(1, tracking.state.value.fixesSent)
    }

    @Test fun `a count that cannot be kept leaves the trip reporting`() = runTest {
        val server = MockWebServer().apply { start() }
        server.accepting(2)
        val queue = FakeOfflineFixQueue()
        val full = object : TripStateStore by storing(trip) {
            override suspend fun saveSentCount(tripDbId: Long, count: Int) = throw IOException("No space left on device")
        }
        val (reporter, tracking) = reporterWith(server, queue = queue, trips = full)

        reporter.report(trip, fix(1000))
        reporter.report(trip, fix(1010))

        assertEquals("both reports went", 2, server.requestCount)
        assertEquals(2, tracking.state.value.fixesSent)
        assertEquals("the server took them, so they are not a network failure", TrackingProblem.NONE, tracking.state.value.problem)
        assertEquals(emptyList<LocationReportDto>(), queue.queued)
        server.close()
    }

    @Test fun `a count that cannot be read starts the trip from 0`() = runTest {
        val server = MockWebServer().apply { start() }
        server.accepting(1)
        val unreadable = object : TripStateStore by storing(trip) {
            override suspend fun sentCount(tripDbId: Long): Int = throw IOException("I/O error")
        }
        val (reporter, tracking) = reporterWith(server, trips = unreadable)

        reporter.carryOnCount(trip)
        reporter.report(trip, fix())

        assertEquals(1, tracking.state.value.fixesSent)
        server.close()
    }

    @Test fun `a store failure that is not an IOException is not swallowed`() = runTest {
        val server = MockWebServer().apply { start() }
        server.accepting(1)
        val broken = object : TripStateStore by storing(trip) {
            override suspend fun saveSentCount(tripDbId: Long, count: Int) = throw IllegalStateException("a bug")
        }
        val (reporter, _) = reporterWith(server, trips = broken)

        val thrown = runCatching { reporter.report(trip, fix()) }.exceptionOrNull()

        assertTrue(thrown is IllegalStateException)
        server.close()
    }
}
