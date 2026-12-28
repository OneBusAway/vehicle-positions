package org.onebusaway.vehicletracker.data

import kotlinx.coroutines.test.runTest
import mockwebserver3.MockResponse
import mockwebserver3.MockWebServer
import mockwebserver3.SocketEffect
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import org.onebusaway.vehicletracker.data.api.ApiFactory
import org.onebusaway.vehicletracker.data.api.TrackerApiProvider
import org.onebusaway.vehicletracker.engine.Adherence
import org.onebusaway.vehicletracker.engine.AdherenceEvaluator
import org.onebusaway.vehicletracker.engine.AdherenceStatus
import org.onebusaway.vehicletracker.engine.AdherenceThresholds
import org.onebusaway.vehicletracker.engine.GeoPoint
import org.onebusaway.vehicletracker.engine.TripFixtures
import org.onebusaway.vehicletracker.engine.TripFixtures.at
import org.onebusaway.vehicletracker.engine.TripFixtures.fix
import org.onebusaway.vehicletracker.engine.TripFixtures.tripJson
import java.io.File

/**
 * `GET /api/v1/gtfs/trips/{trip_id}` through [CatalogRepository.trip], as the app reads it: the
 * cases of iOS's `TripGeometryTests`, and how each refusal maps.
 */
class TripGeometryTest {
    @get:Rule val tempFolder = TemporaryFolder()

    private lateinit var server: MockWebServer
    private lateinit var catalog: CatalogRepository

    @Before fun setUp() {
        server = MockWebServer().apply { start() }
        catalog = CatalogRepository(TrackerApiProvider { ApiFactory { "jwt" }.create(server.url("/").toString()) })
    }

    @After fun tearDown() = server.close()

    @Test fun `decodes the catalog payload`() = runTest {
        server.enqueue(MockResponse.Builder().body(tripJson()).build())

        val trip = catalog.trip("T1").getOrThrow()

        assertEquals("T1", trip.tripId)
        assertEquals("20260902", trip.serviceDate)
        assertEquals(TripFixtures.pacific, trip.timezone)
        assertEquals(listOf(GeoPoint(47.6, -122.33), GeoPoint(47.6045, -122.33), GeoPoint(47.609, -122.33)), trip.shapePoints)
        assertEquals(listOf("ST1", "ST3"), trip.stops.map { it.id })
        assertEquals("Stop ST3", trip.stops[1].name)
        assertEquals(47.609, trip.stops[1].lat, 0.0)
        assertEquals(1001.2, trip.stops[1].alongShapeM, 0.0)
        assertEquals(at(8, 0), trip.stops[0].departureAt)
        assertEquals("an after-midnight time lands on the next calendar day", at(1, 10, day = 3), trip.stops[1].arrivalAt)
        assertEquals(AdherenceThresholds(maxShapeDistanceM = 60.0, scheduleEarlyS = 900, scheduleLateS = 5400), trip.thresholds)
        assertEquals("0077C0", trip.routeColor)
        assertEquals("1", trip.routeShortName)
        assertEquals("Straight", trip.routeLongName)
        assertEquals("FFFFFF", trip.routeTextColor)
        assertEquals("North", trip.headsign)
        assertFalse(trip.shapeFromStops)
        assertFalse(trip.fromFrequencies)
        assertEquals("/api/v1/gtfs/trips/T1", server.takeRequest().target)
    }

    @Test fun `a shape drawn through the stops is read as one`() = runTest {
        server.enqueue(MockResponse.Builder().body(tripJson(fromStops = true)).build())

        assertTrue(catalog.trip("T1").getOrThrow().shapeFromStops)
    }

    @Test fun `a server that predates shapes drawn through the stops still decodes`() = runTest {
        val payload = tripJson()
        require(""","from_stops":false""" in payload) { "the fixture no longer writes the mark where this test strips it" }
        server.enqueue(MockResponse.Builder().body(payload.replace(""","from_stops":false""", "")).build())

        assertFalse(catalog.trip("T1").getOrThrow().shapeFromStops)
    }

    @Test fun `a trip frequencies txt runs is read as one`() = runTest {
        server.enqueue(MockResponse.Builder().body(tripJson(fromFrequencies = true)).build())

        assertTrue(catalog.trip("T1").getOrThrow().fromFrequencies)
    }

    @Test fun `a server that predates trips marked as run from frequencies still decodes`() = runTest {
        val payload = tripJson()
        require(""""from_frequencies":false,""" in payload) { "the fixture no longer writes the mark where this test strips it" }
        server.enqueue(MockResponse.Builder().body(payload.replace(""""from_frequencies":false,""", "")).build())

        assertFalse(catalog.trip("T1").getOrThrow().fromFrequencies)
    }

    @Test fun `a null direction id still decodes`() = runTest {
        server.enqueue(MockResponse.Builder().body(tripJson(directionId = "null")).build())

        assertEquals("T1", catalog.trip("T1").getOrThrow().tripId)
    }

    /**
     * The feed is not guaranteed to hand back well-formed pairs, and a three-element "point" must
     * not shift every later coordinate.
     */
    @Test fun `malformed shape pairs are dropped`() = runTest {
        server.enqueue(MockResponse.Builder().body(tripJson(points = "[[1,2],[3],[4,5,6],[7,8]]")).build())

        val trip = catalog.trip("T1").getOrThrow()

        assertEquals(listOf(GeoPoint(1.0, 2.0), GeoPoint(7.0, 8.0)), trip.shapePoints)
    }

    /**
     * `shapes.txt` is optional, and the server draws a trip that has none as straight lines through its stops, marked
     * `shape.from_stops`. The road runs where it runs between two stops, so distance from those lines is not off route.
     */
    @Test fun `a fix far from a shape drawn through the stops is not off route`() = runTest {
        // The two stops ten minutes apart, so halfway along is due at 08:05.
        val stops = TripFixtures.T1_STOPS_JSON.replace("2026-09-03T01:10:00-07:00", "2026-09-02T08:10:00-07:00")
        // 150 m east of the line, halfway along it.
        val offTheLine = fix(47.6045, -122.3280, at(8, 5))
        suspend fun judgedOn(payload: String): Adherence {
            server.enqueue(MockResponse.Builder().body(payload).build())
            return requireNotNull(AdherenceEvaluator.of(catalog.trip("T1").getOrThrow())).evaluate(offTheLine, previous = null)
        }

        val fromTheFeed = judgedOn(tripJson(stops = stops))
        val throughTheStops = judgedOn(tripJson(stops = stops, fromStops = true))

        assertEquals(150.0, throughTheStops.projection.distanceToShape, 3.0)
        assertEquals(AdherenceStatus.OFF_ROUTE, fromTheFeed.status)
        assertTrue(throughTheStops.isOnRoute)
        assertEquals("judged on the schedule instead", AdherenceStatus.ON_TIME, throughTheStops.status)
    }

    @Test fun `offset and Z timestamps both parse to the same instant`() = runTest {
        // Go writes the agency's offset unless the zone is UTC, when it writes Z instead.
        val stops = TripFixtures.T1_STOPS_JSON.replaceFirst("2026-09-02T08:00:00-07:00", "2026-09-02T15:00:00Z")
        server.enqueue(MockResponse.Builder().body(tripJson(stops = stops)).build())

        val trip = catalog.trip("T1").getOrThrow()

        assertEquals(at(8, 0), trip.stops[0].arrivalAt)
        assertEquals(trip.stops[0].arrivalAt, trip.stops[0].departureAt)
    }

    @Test fun `a fetched run round-trips through the file store unchanged`() = runTest {
        server.enqueue(MockResponse.Builder().body(tripJson()).build())
        val fetched = catalog.trip("T1").getOrThrow()
        val store = FileTripGeometryStore(File(tempFolder.newFolder(), "active_trip_geometry.json"))

        store.save(fetched)

        assertEquals(fetched, store.load())
    }

    @Test fun `a saved schedule must match the started trip and its server`() = runTest {
        val file = File(tempFolder.newFolder(), "active_trip_geometry.json")
        val store = FileTripGeometryStore(file)
        val geometry = TripFixtures.t1
        val trip = ActiveTrip(7L, geometry.tripId, "bus-1", "R1", geometry.serviceDate, 100L, serverUrl = "https://first.example.org/")
        store.save(geometry, trip)

        assertEquals(geometry, store.loadFor(trip))
        assertEquals(geometry, store.loadFor(trip.copy(serverUrl = "https://first.example.org")))
        assertNull("the same trip ID is a different trip when it comes from another server", store.loadFor(trip.copy(serverUrl = "https://second.example.org/")))
        assertNull("a later start has a different trip record", store.loadFor(trip.copy(tripDbId = 8L)))
    }

    @Test fun `a zone this platform cannot read is a failed fetch, not a crash`() = runTest {
        server.enqueue(MockResponse.Builder().body(tripJson().replace("America/Los_Angeles", "Not/AZone")).build())

        assertTrue(catalog.trip("T1").exceptionOrNull() is ApiError.Other)
    }

    @Test fun `trip ids are percent-encoded into one path segment`() = runTest {
        server.enqueue(MockResponse.Builder().body(tripJson()).build())

        catalog.trip("T1/A 2")

        assertEquals("/api/v1/gtfs/trips/T1%2FA%202", server.takeRequest().target)
    }

    @Test fun `404 is an unknown trip, not a missing schedule`() = runTest {
        server.enqueue(MockResponse.Builder().code(404).body("""{"error":"unknown trip"}""").build())

        assertEquals(ApiError.Other("unknown trip"), catalog.trip("T9").exceptionOrNull())
    }

    @Test fun `422 means the run is not in service on the day the server resolves`() = runTest {
        server.enqueue(MockResponse.Builder().code(422).body("""{"error":"trip not active on date"}""").build())

        assertEquals(ApiError.TripNotActiveToday, catalog.trip("T1").exceptionOrNull())
    }

    @Test fun `503 means the schedule is not loaded`() = runTest {
        server.enqueue(MockResponse.Builder().code(503).body("""{"error":"schedule data unavailable"}""").build())

        assertEquals(ApiError.CatalogUnavailable, catalog.trip("T1").exceptionOrNull())
    }

    @Test fun `a transport failure is a network error`() = runTest {
        server.enqueue(MockResponse.Builder().onRequestStart(SocketEffect.CloseSocket()).build())

        assertEquals(ApiError.Other("network"), catalog.trip("T1").exceptionOrNull())
    }
}
