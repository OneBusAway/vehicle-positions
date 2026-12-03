package org.onebusaway.vehicletracker.service

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNull
import org.junit.Test
import org.onebusaway.vehicletracker.data.ActiveTrip
import org.onebusaway.vehicletracker.data.TrackingProblem
import org.onebusaway.vehicletracker.data.TrackingState
import org.onebusaway.vehicletracker.engine.AdherenceEvaluator
import org.onebusaway.vehicletracker.engine.TripFixtures
import org.onebusaway.vehicletracker.engine.TripFixtures.at
import org.onebusaway.vehicletracker.engine.TripFixtures.fix

class NotificationTextTest {
    private val t1 = TripFixtures.t1.copy(routeShortName = "7")
    private val trip = ActiveTrip(7L, "T1", "4317", "100263", "20260902", 100L)
    private val evaluator = requireNotNull(AdherenceEvaluator.of(t1))

    /** At ST1, scheduled at exactly 08:00, so the status follows from [secondsLate] alone. */
    private fun atStop1(secondsLate: Long, problem: TrackingProblem = TrackingProblem.NONE) = TrackingState(
        active = true,
        problem = problem,
        geometry = t1,
        adherence = evaluator.evaluate(fix(47.6000, -122.3300, at(8, 0).plusSeconds(secondsLate)), previous = null),
    )

    @Test fun `on time, late and early are the card's whole minutes, with the route and the next stop`() {
        // Up to 5 min behind is the on-time window, where the card says On time in green.
        for ((secondsLate, minutes) in listOf(0L to 0, 240L to 0, 300L to 0, 301L to 5, 400L to 7, -120L to -2, 6000L to 100)) {
            assertEquals(
                "$secondsLate s late",
                NotificationText("7", NotificationStatus.Minutes(minutes), t1.stops[1], t1.timezone, TrackingProblem.NONE, waiting = null),
                notificationText(atStop1(secondsLate), trip, waiting = null),
            )
        }
    }

    @Test fun `off route leaves out the distance, which changes with every fix`() {
        val near = evaluator.evaluate(fix(47.6045, -122.3200, at(8, 5)), previous = null)
        val far = evaluator.evaluate(fix(47.6045, -122.3100, at(8, 5)), previous = null)

        val text = notificationText(TrackingState(active = true, geometry = t1, adherence = near), trip, waiting = null)

        assertEquals(NotificationStatus.OffRoute, text.status)
        assertEquals(near.nextStop, text.nextStop)
        assertEquals(text, notificationText(TrackingState(active = true, geometry = t1, adherence = far), trip, waiting = null))
    }

    @Test fun `before the first fix, and with no schedule, there is no next stop to name`() {
        val waiting = notificationText(TrackingState(active = true, geometry = t1), trip, waiting = null)
        assertEquals(NotificationStatus.WaitingForGps, waiting.status)
        assertNull(waiting.nextStop)

        val noSchedule = notificationText(TrackingState(active = true, geometry = null), trip, waiting = null)
        assertEquals(NotificationStatus.NoSchedule, noSchedule.status)
        assertNull(noSchedule.nextStop)
    }

    /** Its time would be the pattern's, not this run's. */
    @Test fun `a run frequencies txt runs says no schedule, and names no next stop`() {
        val frequent = t1.copy(fromFrequencies = true)
        val adherence = requireNotNull(AdherenceEvaluator.of(frequent)).evaluate(fix(47.6000, -122.3300, at(12, 0)), previous = null)

        val text = notificationText(TrackingState(active = true, geometry = frequent, adherence = adherence), trip, waiting = null)

        assertEquals(NotificationText("7", NotificationStatus.NoSchedule, null, null, TrackingProblem.NONE, waiting = null), text)
    }

    @Test fun `off route on a run frequencies txt runs names no next stop either`() {
        val frequent = t1.copy(fromFrequencies = true)
        val adherence = requireNotNull(AdherenceEvaluator.of(frequent)).evaluate(fix(47.6045, -122.3200, at(12, 5)), previous = null)

        val text = notificationText(TrackingState(active = true, geometry = frequent, adherence = adherence), trip, waiting = null)

        assertEquals(NotificationText("7", NotificationStatus.OffRoute, null, null, TrackingProblem.NONE, waiting = null), text)
    }

    @Test fun `a problem takes the reporting line's place`() {
        for (problem in TrackingProblem.entries) {
            assertEquals(problem, notificationText(atStop1(0, problem), trip, waiting = null).problem)
        }
    }

    @Test fun `the route is its short name, or its id without one, and none before the trip is read`() {
        assertEquals("7", notificationText(atStop1(0), trip, waiting = null).route)
        assertEquals("100263", notificationText(TrackingState(active = true, geometry = TripFixtures.t1), trip, waiting = null).route)
        assertEquals("100263", notificationText(TrackingState(active = true, geometry = null), trip, waiting = null).route)
        assertNull(notificationText(TrackingState(), null, waiting = null).route)
    }

    @Test fun `a report sent, or the trip clock, does not change what it says`() {
        val before = atStop1(0)
        val said = notificationText(before, trip, waiting = null)
        assertEquals(said, notificationText(before.copy(fixesSent = 41), trip, waiting = null))
        assertNotEquals(said, notificationText(before.copy(problem = TrackingProblem.NO_GPS), trip, waiting = null))
    }
}
