package org.onebusaway.vehicletracker.ui

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.onebusaway.vehicletracker.data.TrackingState
import org.onebusaway.vehicletracker.data.TripMark
import org.onebusaway.vehicletracker.engine.AdherenceEvaluator
import org.onebusaway.vehicletracker.engine.AdherenceStatus
import org.onebusaway.vehicletracker.engine.TripFixtures
import org.onebusaway.vehicletracker.engine.TripFixtures.at
import org.onebusaway.vehicletracker.engine.TripFixtures.fix
import org.onebusaway.vehicletracker.ui.theme.StatusTone
import org.onebusaway.vehicletracker.ui.tracking.StatusCardModel
import org.onebusaway.vehicletracker.ui.tracking.deviationMinutes
import org.onebusaway.vehicletracker.ui.tracking.statusCardModel

class StatusCardModelTest {
    private val t1 = TripFixtures.t1
    private val evaluator = requireNotNull(AdherenceEvaluator.of(t1))

    /** ST1 is scheduled at exactly 08:00, so the status follows from [secondsLate] alone. */
    private fun atStop1(secondsLate: Long) =
        TrackingState(
            active = true,
            geometry = t1,
            adherence = evaluator.evaluate(fix(47.6000, -122.3300, at(8, 0).plusSeconds(secondsLate)), previous = null),
        )

    @Test fun `on time, late and early are judged against the next stop`() {
        for ((secondsLate, status, tone) in listOf(
            Triple(0L, AdherenceStatus.ON_TIME, StatusTone.ON_TIME),
            Triple(400L, AdherenceStatus.LATE, StatusTone.LATE),
            Triple(-120L, AdherenceStatus.EARLY, StatusTone.EARLY),
        )) {
            val tracking = atStop1(secondsLate)
            val model = statusCardModel(tracking, vehicleId = "4317")

            assertTrue("$status", model is StatusCardModel.Adherence)
            model as StatusCardModel.Adherence
            assertEquals(status, model.status)
            assertEquals(tone, model.tone)
            assertEquals(tracking.adherence?.scheduleDeviationSec, model.deviationSec)
            assertEquals(t1.stops[1], model.nextStop)
            assertEquals(t1.timezone, model.zone)
        }
    }

    @Test fun `the driver is on time during a scheduled hold at a stop`() {
        val stops = t1.stops.toMutableList().apply {
            this[1] = this[1].copy(departureAt = at(8, 13))
            this[2] = this[2].copy(arrivalAt = at(8, 18), departureAt = at(8, 18))
        }
        val heldTrip = t1.copy(stops = stops)
        val heldEvaluator = requireNotNull(AdherenceEvaluator.of(heldTrip))
        val stop = stops[1]

        for ((minute, displayed) in listOf(9 to 0, 5 to 0, 13 to 0, 3 to -2, 19 to 6)) {
            val position = fix(stop.lat, stop.lon, at(8, minute), speed = 0.0)
            val adherence = heldEvaluator.evaluate(position, previous = null)
            val model = statusCardModel(TrackingState(active = true, geometry = heldTrip, adherence = adherence), vehicleId = "4317")
                as StatusCardModel.Adherence
            assertEquals("08:$minute at the stop", displayed, model.answerMinutes)
            assertEquals("ST3", model.nextStop.id)
        }
    }

    @Test fun `inside the on-time window the card says On time, and the minutes are left to the stop list`() {
        val model = statusCardModel(atStop1(180), vehicleId = "4317") as StatusCardModel.Adherence

        assertEquals(AdherenceStatus.ON_TIME, model.status)
        assertEquals("the card", 0, model.answerMinutes)
        assertEquals("the stop list's vehicle row", 3, deviationMinutes(model.deviationSec))
    }

    @Test fun `the window's edges are the evaluator's, and the first second outside it counts the minutes`() {
        for ((secondsLate, status, minutes) in listOf(
            Triple(-60L, AdherenceStatus.ON_TIME, 0),
            Triple(-61L, AdherenceStatus.EARLY, -1),
            Triple(300L, AdherenceStatus.ON_TIME, 0),
            Triple(301L, AdherenceStatus.LATE, 5),
            Triple(400L, AdherenceStatus.LATE, 7),
        )) {
            val model = statusCardModel(atStop1(secondsLate), vehicleId = "4317") as StatusCardModel.Adherence

            assertEquals("$secondsLate s", status, model.status)
            assertEquals("$secondsLate s", minutes, model.answerMinutes)
        }
    }

    @Test fun `a run frequencies txt runs says no schedule, with the next stop and how far, whatever the clock`() {
        val frequent = t1.copy(fromFrequencies = true)
        val adherence = requireNotNull(AdherenceEvaluator.of(frequent)).evaluate(fix(47.6000, -122.3300, at(12, 0)), previous = null)

        val model = statusCardModel(TrackingState(active = true, geometry = frequent, adherence = adherence), vehicleId = "4317")

        assertEquals(StatusCardModel.Unscheduled(t1.stops[1], adherence.distanceToNextStopM), model)
        assertEquals(StatusTone.NEUTRAL, model.tone)
    }

    @Test fun `once the last stop is reached it is the stop on the card, also after driving back`() {
        val reached = setOf(TripMark.REACHED_LAST_STOP)
        for ((lat, next) in listOf(47.6090 to "ST3", 47.6000 to "ST2")) {
            for ((status, trip, fix) in listOf(
                Triple("on time or late", t1, fix(lat, -122.3300, at(8, 10))),
                Triple("off schedule", t1, fix(lat, -122.3300, at(9, 50))),
                Triple("off route", t1, fix(lat, -122.3200, at(8, 10))),
                Triple("unscheduled", t1.copy(fromFrequencies = true), fix(lat, -122.3300, at(8, 10))),
            )) {
                val adherence = requireNotNull(AdherenceEvaluator.of(trip)).evaluate(fix, previous = null)
                val onTheWay = TrackingState(active = true, geometry = trip, adherence = adherence)

                assertEquals("$status at $lat", next to false, stopOn(statusCardModel(onTheWay, vehicleId = "4317")))
                assertEquals("$status at $lat", "ST3" to true, stopOn(statusCardModel(onTheWay.copy(marks = reached), vehicleId = "4317")))
            }
        }
    }

    /** The stop the card names, and whether the trip has come to it. */
    private fun stopOn(model: StatusCardModel) = when (model) {
        is StatusCardModel.Adherence -> model.nextStop
        is StatusCardModel.OffSchedule -> model.nextStop
        is StatusCardModel.OffRoute -> model.nextStop
        is StatusCardModel.Unscheduled -> model.nextStop
        else -> error("$model has no stop")
    }.id to model.arrived

    @Test fun `off schedule takes its tone from the direction it is off in`() {
        val farAhead = statusCardModel(atStop1(-1000), vehicleId = "4317")
        val farBehind = statusCardModel(atStop1(6000), vehicleId = "4317")

        assertTrue(farAhead is StatusCardModel.OffSchedule)
        assertTrue(farBehind is StatusCardModel.OffSchedule)
        assertEquals(StatusTone.EARLY, farAhead.tone)
        assertEquals(StatusTone.LATE, farBehind.tone)
        assertEquals(6000.0, (farBehind as StatusCardModel.OffSchedule).deviationSec, 0.5)
        assertEquals(t1.stops[1], farBehind.nextStop)
    }

    @Test fun `off route carries the distance from the route and the next stop`() {
        // 0.010° of longitude east of the line is about 750 m.
        val adherence = evaluator.evaluate(fix(47.6045, -122.3200, at(8, 5)), previous = null)
        val model = statusCardModel(TrackingState(active = true, geometry = t1, adherence = adherence), vehicleId = "4317")

        assertTrue(model is StatusCardModel.OffRoute)
        model as StatusCardModel.OffRoute
        assertEquals(StatusTone.NEUTRAL, model.tone)
        assertEquals(adherence.projection.distanceToShape, model.distanceFromRouteM, 0.0)
        assertEquals(adherence.nextStop, model.nextStop)
        assertEquals(adherence.distanceToNextStopM, model.distanceToNextStopM, 0.0)
        assertFalse(model.fromFrequencies)
    }

    /** So the card can leave out the next stop's time, which is the pattern's. */
    @Test fun `off route on a run frequencies txt runs says so`() {
        val frequent = t1.copy(fromFrequencies = true)
        val adherence = requireNotNull(AdherenceEvaluator.of(frequent)).evaluate(fix(47.6045, -122.3200, at(12, 5)), previous = null)

        val model = statusCardModel(TrackingState(active = true, geometry = frequent, adherence = adherence), vehicleId = "4317")

        assertTrue(model is StatusCardModel.OffRoute)
        assertTrue((model as StatusCardModel.OffRoute).fromFrequencies)
    }

    @Test fun `with the trip but no fix yet it waits, from the first stop`() {
        val model = statusCardModel(TrackingState(active = true, geometry = t1), vehicleId = "4317")

        assertEquals(StatusCardModel.WaitingForGps(firstStop = t1.stops.first(), zone = t1.timezone, vehicleId = "4317", runStartsAt = t1.stops.first().departureAt), model)
        assertEquals(StatusTone.NEUTRAL, model.tone)
    }

    /** So the card can leave out the first stop's time, which is the pattern's, not this run's start. */
    @Test fun `before the first fix on a run frequencies txt runs it has no start`() {
        val model = statusCardModel(TrackingState(active = true, geometry = t1.copy(fromFrequencies = true)), vehicleId = "4317")

        assertEquals(StatusCardModel.WaitingForGps(firstStop = t1.stops.first(), zone = t1.timezone, vehicleId = "4317", runStartsAt = null), model)
    }

    @Test fun `reporting with no trip to judge against has no schedule`() {
        assertEquals(StatusCardModel.NoSchedule, statusCardModel(TrackingState(active = true, geometry = null), vehicleId = "4317"))
    }

    @Test fun `before the service has started there is nothing to name yet`() {
        val model = statusCardModel(TrackingState(active = false, geometry = null), vehicleId = null)

        assertEquals(StatusCardModel.WaitingForGps(firstStop = null, zone = null, vehicleId = null, runStartsAt = null), model)
    }
}
