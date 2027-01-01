package org.onebusaway.vehicletracker.service

import android.os.Build.VERSION_CODES.BAKLAVA
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNull
import org.junit.Test
import org.onebusaway.vehicletracker.data.ActiveTrip
import org.onebusaway.vehicletracker.data.ReportsWaiting
import org.onebusaway.vehicletracker.data.TrackingProblem
import org.onebusaway.vehicletracker.data.TrackingState
import org.onebusaway.vehicletracker.data.TripMark
import org.onebusaway.vehicletracker.data.WaitingOutlook
import org.onebusaway.vehicletracker.engine.AdherenceEvaluator
import org.onebusaway.vehicletracker.engine.GeoPoint
import org.onebusaway.vehicletracker.engine.TripFixtures
import org.onebusaway.vehicletracker.engine.TripFixtures.at
import org.onebusaway.vehicletracker.engine.TripFixtures.fix
import org.onebusaway.vehicletracker.engine.TripGeometry

class NotificationTextTest {
    private val t1 = TripFixtures.t1.copy(routeShortName = "7")
    private val trip = ActiveTrip(7L, "T1", "4317", "100263", "20260902", 100L)
    private val evaluator = requireNotNull(AdherenceEvaluator.of(t1))

    /** At ST1, with ST2 halfway to the last stop. */
    private val atStart = RouteProgress(vehicle = 0, nextStop = 50)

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
                NotificationText("7", NotificationStatus.Minutes(minutes), t1.stops[1], t1.timezone, TrackingProblem.NONE, waiting = null, atStart),
                notificationText(atStop1(secondsLate), trip, waiting = null, BAKLAVA),
            )
        }
    }

    @Test fun `off route leaves out the distance, which changes with every fix`() {
        val near = evaluator.evaluate(fix(47.6045, -122.3200, at(8, 5)), previous = null)
        val far = evaluator.evaluate(fix(47.6045, -122.3100, at(8, 5)), previous = null)

        val text = notificationText(TrackingState(active = true, geometry = t1, adherence = near), trip, waiting = null, BAKLAVA)

        assertEquals(NotificationStatus.OffRoute, text.status)
        assertEquals(near.nextStop, text.nextStop)
        assertEquals(text, notificationText(TrackingState(active = true, geometry = t1, adherence = far), trip, waiting = null, BAKLAVA))
    }

    @Test fun `before the first fix, and with no schedule, there is no next stop to name`() {
        val waiting = notificationText(TrackingState(active = true, geometry = t1), trip, waiting = null)
        assertEquals(NotificationStatus.WaitingForGps, waiting.status)
        assertNull(waiting.nextStop)

        val noSchedule = notificationText(TrackingState(active = true, geometry = null), trip, waiting = null)
        assertEquals(NotificationStatus.NoSchedule, noSchedule.status)
        assertNull(noSchedule.nextStop)
    }

    @Test fun `once the last stop is reached there is no next stop, in the words or on the bar`() {
        for ((lat, next, progress) in listOf(
            Triple(47.6088, t1.stops[2], RouteProgress(97, 100)),
            Triple(47.6000, t1.stops[1], RouteProgress(0, 50)),
        )) {
            val onTheWay = TrackingState(active = true, geometry = t1, adherence = evaluator.evaluate(fix(lat, -122.3300, at(8, 10)), previous = null))
            val before = notificationText(onTheWay, trip, waiting = null, BAKLAVA)
            assertEquals(next, before.nextStop)
            assertEquals(progress, before.progress)

            val reached = notificationText(onTheWay.copy(marks = setOf(TripMark.REACHED_LAST_STOP)), trip, waiting = null, BAKLAVA)
            assertEquals(before.copy(nextStop = null, zone = null, progress = progress.copy(nextStop = null)), reached)
        }
    }

    /** Its time would be the pattern's, not this run's. */
    @Test fun `a run frequencies txt runs says no schedule, and names no next stop`() {
        val frequent = t1.copy(fromFrequencies = true)
        val adherence = requireNotNull(AdherenceEvaluator.of(frequent)).evaluate(fix(47.6000, -122.3300, at(12, 0)), previous = null)

        val text = notificationText(TrackingState(active = true, geometry = frequent, adherence = adherence), trip, waiting = null, BAKLAVA)

        assertEquals(NotificationText("7", NotificationStatus.NoSchedule, null, null, TrackingProblem.NONE, waiting = null, atStart), text)
    }

    @Test fun `off route on a run frequencies txt runs names no next stop either`() {
        val frequent = t1.copy(fromFrequencies = true)
        val adherence = requireNotNull(AdherenceEvaluator.of(frequent)).evaluate(fix(47.6045, -122.3200, at(12, 5)), previous = null)

        val text = notificationText(TrackingState(active = true, geometry = frequent, adherence = adherence), trip, waiting = null, BAKLAVA)

        assertEquals(NotificationText("7", NotificationStatus.OffRoute, null, null, TrackingProblem.NONE, waiting = null, RouteProgress(49, 100)), text)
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
        val blank = TrackingState(active = true, geometry = t1.copy(routeShortName = "  "))
        assertEquals("a name with nothing to read", "100263", notificationText(blank, trip, waiting = null).route)
    }

    @Test fun `a report sent, or the trip clock, does not change what it says`() {
        val before = atStop1(0)
        val said = notificationText(before, trip, waiting = null)
        assertEquals(said, notificationText(before.copy(fixesSent = 41), trip, waiting = null))
        assertNotEquals(said, notificationText(before.copy(problem = TrackingProblem.NO_GPS), trip, waiting = null))
    }

    /** What the notification shows with the vehicle at [lat], [lon] on [geometry], timed so that it is on time on t1. */
    private fun at(
        lat: Double,
        lon: Double = -122.3300,
        geometry: TripGeometry = t1,
        startHint: Double? = null,
        sdk: Int = BAKLAVA,
    ): NotificationText {
        val adherence = requireNotNull(AdherenceEvaluator.of(geometry)).evaluate(fix(lat, lon, at(8, 5)), previous = null, startHint)
        return notificationText(TrackingState(active = true, geometry = geometry, adherence = adherence), trip, waiting = null, sdk)
    }

    @Test fun `the bar goes from the start of the route to its last stop, with the next stop ahead of the vehicle`() {
        assertEquals(RouteProgress(0, 50), at(47.6000).progress)
        assertEquals("just before ST2", RouteProgress(49, 50), at(47.60449).progress)
        assertEquals("just past ST2", RouteProgress(50, 100), at(47.60452).progress)
        assertEquals(RouteProgress(74, 100), at(47.60675).progress)
    }

    @Test fun `at the last stop the bar is full and has no stop ahead`() {
        val shorter = t1.copy(stops = t1.stops.map { if (it.id == "ST3") it.copy(alongShapeM = 900.0) else it })
        assertEquals("at it", RouteProgress(100, null), at(47.60810, geometry = shorter).progress)
        assertEquals("past it, on a route drawn on to a depot", RouteProgress(100, null), at(47.6090, geometry = shorter).progress)
    }

    @Test fun `a fix that moves the vehicle less than a step changes nothing`() {
        assertEquals(at(47.60010), at(47.60015))
        assertNotEquals(at(47.60010), at(47.60020))
    }

    @Test fun `below Android 16, which has no bar, the vehicle moving along the route changes nothing`() {
        assertNotEquals(at(47.60010), at(47.60200))
        assertEquals(at(47.60010, sdk = BAKLAVA - 1), at(47.60200, sdk = BAKLAVA - 1))
    }

    @Test fun `off the route the bar stays where the vehicle was matched`() {
        val text = at(47.60675, lon = -122.3200)
        assertEquals(NotificationStatus.OffRoute, text.status)
        assertEquals(RouteProgress(74, 100), text.progress)
    }

    @Test fun `a loop's bar starts empty at the stop it also ends at`() {
        val start = TripFixtures.loop.shapePoints.first()
        assertEquals(RouteProgress(0, 100), at(start.lat, start.lon, TripFixtures.loop, startHint = 0.0).progress)
        assertEquals(RouteProgress(99, 100), at(start.lat, start.lon, TripFixtures.loop, startHint = 1980.0).progress)
    }

    @Test fun `a shape drawn through the stops has a bar too`() {
        assertEquals(RouteProgress(74, 100), at(47.60675, geometry = t1.copy(shapeFromStops = true)).progress)
    }

    @Test fun `there is no bar with nothing to place the vehicle on`() {
        assertNull("before the first fix", notificationText(TrackingState(active = true, geometry = t1), trip, null, BAKLAVA).progress)
        assertNull("no schedule", notificationText(TrackingState(active = true, geometry = null), trip, null, BAKLAVA).progress)
        assertNull("one stop, at the start", at(47.6000, geometry = t1.copy(stops = t1.stops.take(1))).progress)
        val still = t1.copy(shapePoints = List(2) { GeoPoint(47.6000, -122.3300) }, stops = t1.stops.map { it.copy(alongShapeM = 0.0) })
        assertNull("a route of no length", at(47.6000, geometry = still).progress)
        val noStops = TrackingState(active = true, geometry = t1.copy(stops = emptyList()), adherence = atStop1(0).adherence)
        assertNull("no stops", notificationText(noStops, trip, null, BAKLAVA).progress)
    }

    @Test fun `the chip has the title's minutes, and none when on time`() {
        for ((secondsLate, chip) in listOf(
            0L to NotificationChip.OnTime,
            300L to NotificationChip.OnTime,
            400L to NotificationChip.Minutes(7),
            -120L to NotificationChip.Minutes(-2),
            6000L to NotificationChip.Minutes(100),
        )) {
            assertEquals("$secondsLate s late", chip, notificationText(atStop1(secondsLate), trip, waiting = null).chip)
        }
    }

    @Test fun `off route or any problem the chip asks for attention, whatever the minutes`() {
        assertEquals(NotificationChip.Attention, at(47.60675, lon = -122.3200).chip)
        for (problem in TrackingProblem.entries - TrackingProblem.NONE) {
            assertEquals("$problem", NotificationChip.Attention, notificationText(atStop1(400, problem), trip, waiting = null).chip)
        }
    }

    @Test fun `with nothing to judge the time by, or reports only waiting, the chip is not a warning`() {
        assertEquals(NotificationChip.NoAnswer, notificationText(TrackingState(active = true, geometry = t1), trip, waiting = null).chip)
        assertEquals(NotificationChip.NoAnswer, notificationText(TrackingState(active = true, geometry = null), trip, waiting = null).chip)
        assertEquals("from frequencies.txt", NotificationChip.NoAnswer, at(47.6000, geometry = t1.copy(fromFrequencies = true)).chip)
        val waiting = ReportsWaiting(3, WaitingOutlook.WILL_SEND)
        assertEquals(NotificationChip.Minutes(7), notificationText(atStop1(400), trip, waiting).chip)
    }

    @Test fun `the trip's headsign is there when the feed gives one`() {
        fun headsign(feed: String) = notificationText(atStop1(0).copy(geometry = t1.copy(headsign = feed)), trip, waiting = null).headsign

        assertEquals("Downtown", headsign("Downtown"))
        assertNull(headsign(""))
        assertNull(headsign("  "))
        assertNull("no schedule", notificationText(TrackingState(active = true, geometry = null), trip, waiting = null).headsign)
    }

    @Test fun `only a short route name goes in the badge, and a shorter one in the status bar`() {
        fun named(route: String?) = notificationText(atStop1(0), trip, waiting = null).copy(route = route)

        for ((route, badge, chip) in listOf(
            Triple("7", "7", "7"),
            Triple("44X", "44X", "44X"),
            Triple("1023", "1023", null),
            Triple("RAPID", "RAPID", null),
            Triple("E Line", null, null),
            Triple(null, null, null),
        )) {
            assertEquals("badge of $route", badge, named(route).badgeName)
            assertEquals("status bar of $route", chip, named(route).chipName)
        }
    }
}
