package org.onebusaway.vehicletracker.engine

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.onebusaway.vehicletracker.engine.TripFixtures.at
import org.onebusaway.vehicletracker.engine.TripFixtures.fix

/** The loop's shared start/end point is told apart by the hint alone, so it shows what the tracker hands on. */
class AdherenceTrackerTest {
    private val loopLength = requireNotNull(ShapeGeometry.of(TripFixtures.loop.shapePoints)).length
    private val shared = fix(47.6000, -122.3300, at(9, 20))

    @Test fun `an on-route fix supplies the hint for the next`() {
        val tracker = AdherenceTracker(TripFixtures.loop)
        val lateInLoop = requireNotNull(tracker.onFix(fix(47.6001, -122.3292, at(9, 15))))
        assertTrue(lateInLoop.isOnRoute)

        val atShared = requireNotNull(tracker.onFix(shared))

        assertTrue("the previous fix's hint picks the last pass", atShared.projection.alongShape > loopLength - 60)
    }

    @Test fun `a delayed older fix does not replace the current route position`() {
        val tracker = AdherenceTracker(TripFixtures.loop)
        val newer = requireNotNull(tracker.onFix(fix(47.6001, -122.3292, at(9, 15)), elapsedRealtimeNanos = 20_000L))
        assertTrue(newer.isOnRoute)

        val older = tracker.onFix(fix(47.6040, -122.3300, at(9, 3)), elapsedRealtimeNanos = 10_000L)

        assertNull("the display must keep the later of the two fixes", older)
        val afterClockCorrection = shared.copy(timeEpochSec = at(9, 10).epochSecond)
        val atShared = requireNotNull(tracker.onFix(afterClockCorrection, elapsedRealtimeNanos = 30_000L))
        assertTrue("elapsed time keeps the newer fix and the last pass", atShared.projection.alongShape > loopLength - 60)
    }

    @Test fun `an off-route fix keeps the last on-route hint`() {
        val tracker = AdherenceTracker(TripFixtures.loop)
        val lateInLoop = requireNotNull(tracker.onFix(fix(47.6001, -122.3292, at(9, 15))))
        assertTrue(lateInLoop.isOnRoute)
        // A detour 112 m west of the first leg: off route, and its own projection is back on the
        // first pass — the position the next fix must not be judged against.
        val detour = requireNotNull(tracker.onFix(fix(47.6040, -122.3315, at(9, 17))))
        assertEquals(AdherenceStatus.OFF_ROUTE, detour.status)
        assertTrue(detour.projection.alongShape < 600)

        val rejoined = requireNotNull(tracker.onFix(shared))

        assertTrue("the hint from before the detour still picks the last pass", rejoined.projection.alongShape > loopLength - 60)
        // On the first pass the bus would read 20 minutes late for the rest of the trip.
        assertEquals(AdherenceStatus.ON_TIME, rejoined.status)
    }

    /** At the terminal, 3 m from the loop's last leg and 7 m from its first. */
    private val nearerLastLeg = fix(47.60003, -122.3299, at(9, 0))

    @Test fun `a trip just started is placed from the start of a loop`() {
        val first = requireNotNull(AdherenceTracker(TripFixtures.loop, justStarted = true).onFix(nearerLastLeg))

        assertTrue("the first leg, not the nearer last one", first.projection.alongShape < 60)
        assertEquals(AdherenceStatus.ON_TIME, first.status)
    }

    @Test fun `a trip just started off its route is still placed from the start`() {
        val tracker = AdherenceTracker(TripFixtures.loop, justStarted = true)
        val detour = requireNotNull(tracker.onFix(fix(47.6040, -122.3315, at(8, 58))))
        assertEquals(AdherenceStatus.OFF_ROUTE, detour.status)

        val joined = requireNotNull(tracker.onFix(nearerLastLeg))

        assertTrue(joined.projection.alongShape < 60)
    }

    @Test fun `a resumed trip's first fix goes to the nearest leg`() {
        val first = requireNotNull(AdherenceTracker(TripFixtures.loop).onFix(nearerLastLeg))

        assertTrue(first.projection.alongShape > loopLength - 60)
    }

    @Test fun `a trip with nothing to judge against is judged not at all`() {
        assertNull(AdherenceTracker(null).onFix(shared))
        assertNull(AdherenceTracker(TripFixtures.loop.copy(stops = emptyList())).onFix(shared))
    }
}
