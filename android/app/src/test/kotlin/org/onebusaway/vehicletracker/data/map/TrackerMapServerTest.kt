package org.onebusaway.vehicletracker.data.map

import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.cancel
import kotlinx.coroutines.test.runTest
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Before
import org.junit.Test
import org.onebusaway.vehicletracker.data.FakeSessionStore
import org.onebusaway.vehicletracker.data.Session
import org.onebusaway.vehicletracker.data.api.ApiFactory
import org.onebusaway.vehicletracker.data.api.BoundApi
import org.onebusaway.vehicletracker.data.normalizedServerUrl
import org.onebusaway.vehicletracker.di.ApiHolder

/** [TrackerMapServer] reading `GET /api/v1/map` through the app's real API client. */
class TrackerMapServerTest {
    private lateinit var server: MockWebServer
    private lateinit var serverUrl: String
    private lateinit var mapServer: TrackerMapServer

    @Before fun setUp() {
        server = MockWebServer().apply { start() }
        serverUrl = server.url("/").toString()
        mapServer = TrackerMapServer { BoundApi(serverUrl, ApiFactory { "jwt" }.create(serverUrl)) }
    }

    /** Asks about the server the client is set up for, as MapRepository names it. */
    private suspend fun TrackerMapServer.askIt() = ask(normalizedServerUrl(serverUrl))

    @After fun tearDown() = server.close()

    @Test fun `a URL is the agency's map file`() = runTest {
        server.enqueue(MockResponse.Builder().body("""{"pmtiles_url":"https://maps.example.org/agency.pmtiles"}""").build())

        assertEquals(MapServerAnswer.File("https://maps.example.org/agency.pmtiles"), mapServer.askIt())

        val request = server.takeRequest()
        assertEquals("GET", request.method)
        assertEquals("/api/v1/map", request.target)
        assertEquals("Bearer jwt", request.headers["Authorization"])
    }

    @Test fun `null means the agency has no map`() = runTest {
        server.enqueue(MockResponse.Builder().body("""{"pmtiles_url":null}""").build())

        assertEquals(MapServerAnswer.NoMap, mapServer.askIt())
    }

    @Test fun `a blank URL means no map too`() = runTest {
        server.enqueue(MockResponse.Builder().body("""{"pmtiles_url":"  "}""").build())

        assertEquals(MapServerAnswer.NoMap, mapServer.askIt())
    }

    // A server from before GET /api/v1/map existed.
    @Test fun `404 means no map`() = runTest {
        server.enqueue(MockResponse.Builder().code(404).body("404 page not found").build())

        assertEquals(MapServerAnswer.NoMap, mapServer.askIt())
    }

    @Test fun `401 means the driver must sign in again`() = runTest {
        server.enqueue(MockResponse.Builder().code(401).body("""{"error":"invalid token"}""").build())

        assertEquals(MapServerAnswer.SignedOut, mapServer.askIt())
    }

    @Test fun `a server error is no answer`() = runTest {
        server.enqueue(MockResponse.Builder().code(500).body("""{"error":"internal server error"}""").build())

        assertEquals(MapServerAnswer.Unreachable, mapServer.askIt())
    }

    @Test fun `a reply that is not the expected JSON is no answer`() = runTest {
        server.enqueue(MockResponse.Builder().body("<html>captive portal</html>").build())

        assertEquals(MapServerAnswer.Unreachable, mapServer.askIt())
    }

    @Test fun `no network is no answer`() = runTest {
        server.close()

        assertEquals(MapServerAnswer.Unreachable, mapServer.askIt())
    }

    // ApiHolder follows the session through a collector, a moment behind it. A request to A after B's sign-in got A's
    // map saved as B's, and if A refused A's token, it went to A again with B's (#473).
    @Test fun `a client still set up for the last server asks nobody`() = runTest {
        server.enqueue(MockResponse.Builder().body("""{"pmtiles_url":"https://maps.example.org/a.pmtiles"}""").build())
        val sessions = FakeSessionStore().apply { state.value = Session(serverUrl, "jwt-a", 0L) }
        val holder = ApiHolder(sessions, CoroutineScope(Job().apply { cancel() }), clock = { 0L })
        holder.api()
        sessions.state.value = Session("https://b.example.org/", "jwt-b", 0L)

        assertEquals(MapServerAnswer.OtherServer, TrackerMapServer(holder::boundApi).ask("https://b.example.org"))
        assertEquals(0, server.requestCount)
        assertEquals(
            "A asked about A",
            MapServerAnswer.File("https://maps.example.org/a.pmtiles"),
            TrackerMapServer(holder::boundApi).askIt(),
        )
    }

    @Test fun `a sign-in to another server between boundApi setup and send does not leak the new token`() = runTest {
        server.enqueue(MockResponse.Builder().code(401).body("""{"error":"invalid token"}""").build())
        val otherServer = MockWebServer().apply { start() }
        val scope = CoroutineScope(Dispatchers.Unconfined)
        try {
            val sessions = FakeSessionStore().apply { state.value = Session(serverUrl, "jwt-a", 0L) }
            val holder = ApiHolder(sessions, scope, clock = { 0L })
            val bound = holder.boundApi()!!
            sessions.state.value = Session(otherServer.url("/").toString(), "jwt-b", 0L)

            val answer = TrackerMapServer { bound }.askIt()

            assertEquals(MapServerAnswer.SignedOut, answer)
            assertNull(server.takeRequest().headers["Authorization"])
            assertEquals(0, otherServer.requestCount)
        } finally {
            scope.cancel()
            otherServer.close()
        }
    }

    @Test fun `with no server set up, nobody is asked`() = runTest {
        val holder = ApiHolder(FakeSessionStore(), CoroutineScope(Job().apply { cancel() }), clock = { 0L })

        assertEquals(MapServerAnswer.OtherServer, TrackerMapServer(holder::boundApi).askIt())
        assertEquals(0, server.requestCount)
    }

    @Test fun `a server URL the client can't take is no answer, not a crash`() = runTest {
        val unusable = TrackerMapServer { error("not a URL") }

        assertEquals(MapServerAnswer.Unreachable, unusable.askIt())
    }
}
