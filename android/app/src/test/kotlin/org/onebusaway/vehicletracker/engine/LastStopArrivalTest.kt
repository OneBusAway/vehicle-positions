package org.onebusaway.vehicletracker.engine

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.onebusaway.vehicletracker.data.TripMark
import org.onebusaway.vehicletracker.engine.TripFixtures.at
import org.onebusaway.vehicletracker.engine.TripFixtures.fix
import kotlin.math.cos

/** The same table as iOS's `LastStopArrivalTests`. */
class LastStopArrivalTest {
    private val t1 = TripFixtures.t1
    private val loop = TripFixtures.loop

    /** [northM] and [eastM] metres from where both fixtures start. T1 runs north, so there [northM] is along its shape. */
    private fun AdherenceTracker.at(northM: Double, eastM: Double = 0.0): Boolean {
        val lat = 47.6000 + northM / Geo.distance(GeoPoint(47.0, 0.0), GeoPoint(48.0, 0.0))
        onFix(fix(lat, -122.3300 + eastM / (Geo.METRES_PER_DEGREE * cos(Geo.rad(47.6))), at(8, 10)))
        return TripMark.REACHED_LAST_STOP in marks
    }

    private fun resumed(trip: TripGeometry?) = AdherenceTracker(trip, marksBefore = setOf(TripMark.DRIVEN))
    private fun justStarted(trip: TripGeometry) = AdherenceTracker(trip, justStarted = true)

    @Test fun `from 50 metres before the last stop`() {
        assertTrue(resumed(t1).at(northM = 952.0))
        assertFalse(resumed(t1).at(northM = 950.0))
    }

    @Test fun `past the last stop, on a shape that runs on`() {
        val runsOn = t1.copy(shapePoints = t1.shapePoints + GeoPoint(47.6130, -122.3300))
        assertTrue(resumed(runsOn).at(northM = 1300.0))
    }

    @Test fun `not off the route, however near the last stop`() {
        assertFalse(resumed(t1).at(northM = 1000.0, eastM = 100.0))
        assertTrue(resumed(t1).at(northM = 1000.0, eastM = 40.0))
    }

    @Test fun `for good, wherever the vehicle goes from there`() {
        val tracker = resumed(t1)
        assertTrue(tracker.at(northM = 1000.0))
        assertTrue("off the route, on the way to the depot", tracker.at(northM = 1500.0, eastM = 800.0))
        assertTrue("back along it", tracker.at(northM = 300.0))
    }

    @Test fun `a trip driven from its start gets there once`() {
        val tracker = justStarted(t1)
        assertEquals(listOf(false, false, false, true), listOf(0.0, 400.0, 900.0, 990.0).map { tracker.at(it) })
    }

    @Test fun `a trip started beside its last stop has still to be driven`() {
        val tracker = justStarted(t1)
        assertFalse("at the depot", tracker.at(northM = 1000.0))
        assertFalse("on the way to the first stop", tracker.at(northM = 500.0))
        assertFalse(tracker.at(northM = 0.0))
        assertTrue(tracker.at(northM = 1000.0))
    }

    /** The loop's corners, driven in order from 100 metres out, and back to the terminal. */
    private fun AdherenceTracker.driveRound(): List<Boolean> =
        listOf(at(100.0), at(500.0), at(500.0, 490.0), at(0.0, 490.0), at(0.0, 240.0), at(0.0, 100.0), at(0.0, 10.0))

    @Test fun `on a loop just started, not at the terminal but once round it`() {
        val tracker = justStarted(loop)
        // Parked, its fixes wander from the first leg to the last.
        for ((north, east) in listOf(0.0 to 0.0, 35.0 to 0.0, 0.0 to 35.0, 40.0 to 2.0, 2.0 to 45.0)) assertFalse(tracker.at(north, east))
        assertEquals(List(6) { false } + true, tracker.driveRound())
    }

    @Test fun `on a loop resumed at the terminal, not until it has been driven`() {
        val tracker = resumed(loop)
        assertFalse("the last leg is the nearer one", tracker.at(northM = 3.0, eastM = 7.0))
        assertFalse(tracker.at(northM = 0.0, eastM = 40.0))
        assertEquals(List(6) { false } + true, tracker.driveRound())
    }

    /** North for a kilometre and halfway back, to a last stop the vehicle passes on its way out. */
    private val outAndBack = t1.copy(
        shapePoints = listOf(GeoPoint(47.6000, -122.3300), GeoPoint(47.6090, -122.3300), GeoPoint(47.6045, -122.3300)),
        stops = t1.stops.take(1) + t1.stops.last().copy(alongShapeM = 1500.0),
    )

    @Test fun `on an out-and-back, not as the vehicle passes the last stop's street on its way out`() {
        val tracker = justStarted(outAndBack)
        assertEquals(List(5) { false } + true, listOf(0.0, 250.0, 500.0, 750.0, 1000.0, 520.0).map { tracker.at(it) })
        assertFalse("resumed there, it could be on its way out", resumed(outAndBack).at(northM = 500.0))
    }

    /** Out for a kilometre and back beside itself, on a trip that ends halfway out. */
    private val runsBack = t1.copy(
        shapePoints = listOf(GeoPoint(47.6000, -122.3300), GeoPoint(47.6090, -122.3300), GeoPoint(47.6000, -122.32987)),
        stops = t1.stops.take(1) + t1.stops.last().copy(alongShapeM = 500.0),
    )

    @Test fun `on a shape that runs on past the last stop and back over the route`() {
        val started = justStarted(runsBack)
        assertEquals(listOf(false, false, false, true), listOf(0.0, 100.0, 400.0, 460.0).map { started.at(it) })
        val resumed = resumed(runsBack)
        assertFalse("on its way out, but nearer the way back", resumed.at(northM = 100.0, eastM = 9.0))
        assertTrue(resumed.at(northM = 480.0))
    }

    @Test fun `on a shape drawn through the stops, only near those lines`() {
        val drawn = t1.copy(shapeFromStops = true)
        assertTrue(resumed(drawn).at(northM = 1000.0))
        assertFalse("the road goes far past the end of the line and back", resumed(drawn).at(northM = 1400.0))
    }

    @Test fun `on a run frequencies txt runs`() {
        assertTrue(resumed(t1.copy(fromFrequencies = true)).at(northM = 1000.0))
    }

    @Test fun `never with nothing to come to the end of`() {
        assertFalse("no geometry", resumed(null).at(northM = 1000.0))
        assertFalse("no stops", resumed(t1.copy(stops = emptyList())).at(northM = 1000.0))
        assertFalse("one stop", resumed(t1.copy(stops = t1.stops.takeLast(1))).at(northM = 1000.0))
        val short = t1.copy(stops = listOf(t1.stops.first(), t1.stops.last().copy(alongShapeM = 150.0)))
        assertFalse("shorter than what counts as the end", resumed(short).at(northM = 150.0))
        val unplaced = t1.copy(stops = t1.stops.map { it.copy(alongShapeM = 0.0) })
        assertFalse("stops with no place along the route", resumed(unplaced).at(northM = 1000.0))
    }

    @Test fun `each trip starts at no`() {
        assertTrue(resumed(t1).at(northM = 1000.0))
        assertEquals(emptySet<TripMark>(), AdherenceTracker(t1).marks)
    }

    @Test fun `a trip resumed before it was driven has still to be driven`() {
        val tracker = AdherenceTracker(t1)
        assertFalse("beside its last stop, where it was started", tracker.at(northM = 1000.0))
        assertEquals(emptySet<TripMark>(), tracker.marks)
        assertFalse(tracker.at(northM = 500.0))
        assertEquals(setOf(TripMark.DRIVEN), tracker.marks)
        assertTrue(tracker.at(northM = 1000.0))
    }

    @Test fun `a trip resumed after its last stop stays there, wherever the vehicle is`() {
        val before = setOf(TripMark.DRIVEN, TripMark.REACHED_LAST_STOP, TripMark.KEEP_GOING)
        val tracker = AdherenceTracker(t1, marksBefore = before)
        assertTrue("off the route", tracker.at(northM = 1500.0, eastM = 800.0))
        assertTrue(tracker.at(northM = 300.0))
        assertEquals(before, tracker.marks)
    }
}
