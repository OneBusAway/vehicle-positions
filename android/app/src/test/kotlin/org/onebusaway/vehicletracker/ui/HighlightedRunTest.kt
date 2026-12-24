package org.onebusaway.vehicletracker.ui

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import org.onebusaway.vehicletracker.data.api.RouteTripsDto
import org.onebusaway.vehicletracker.data.api.TripSummaryDto
import org.onebusaway.vehicletracker.ui.runs.RunHighlight
import org.onebusaway.vehicletracker.ui.runs.RunLabel
import org.onebusaway.vehicletracker.ui.runs.TripRun
import org.onebusaway.vehicletracker.ui.runs.clockTime
import org.onebusaway.vehicletracker.ui.runs.highlightOf
import org.onebusaway.vehicletracker.ui.runs.highlightedRun
import org.onebusaway.vehicletracker.ui.runs.serviceDateLabel
import org.onebusaway.vehicletracker.ui.runs.toRunPage
import java.time.Instant
import java.time.LocalTime
import java.time.OffsetDateTime
import java.time.ZoneId
import java.time.ZoneOffset

/**
 * The Now/Next rule and the time parsing behind it, ported from
 * `ios/VehicleTracker/UI/Formatters.swift` and its `TripRunTests`.
 */
class HighlightedRunTest {
    private fun at(hour: Int, minute: Int): Instant =
        OffsetDateTime.parse("2026-09-22T00:00:00Z").plusHours(hour.toLong()).plusMinutes(minute.toLong()).toInstant()

    private fun run(id: String, start: Instant, end: Instant) =
        TripRun(id = id, headsign = "North", directionId = 0, firstStop = "A", lastStop = "B", startsAt = start, endsAt = end, label = RunLabel("", ""))

    /**
     * A frequent route, like the 1 Line in #185: a run every 10 minutes from 13:00 to 15:00, each an hour long, so six
     * are under way at once. Each run's id is its start time, "13:00" to "15:00". The same table as iOS's
     * `TripFixtures.frequentService`.
     */
    private val frequentService = (0..120 step 10).map { minutes ->
        val start = at(13 + minutes / 60, minutes % 60)
        run("${13 + minutes / 60}:${(minutes % 60).toString().padStart(2, '0')}", start, start.plusSeconds(3600))
    }

    private fun trip(id: String, startsAt: String, endsAt: String) = TripSummaryDto(
        id = id,
        headsign = "North",
        directionId = null,
        startsAt = startsAt,
        endsAt = endsAt,
        firstStop = "A",
        lastStop = "B",
    )

    @Test fun `picks the run containing now`() {
        val runs = listOf(
            run("a", at(7, 0), at(7, 30)),
            run("b", at(8, 0), at(8, 30)),
            run("c", at(9, 0), at(9, 30)),
        )

        assertEquals("b", highlightedRun(runs, at(8, 10))?.id)
    }

    @Test fun `otherwise picks the next to start`() {
        val runs = listOf(run("a", at(7, 0), at(7, 30)), run("c", at(9, 0), at(9, 30)))

        assertEquals("c", highlightedRun(runs, at(8, 10))?.id)
    }

    @Test fun `no run once every one of them is over`() {
        assertNull(highlightedRun(listOf(run("a", at(7, 0), at(7, 30))), at(8, 10)))
        assertNull(highlightedRun(emptyList(), at(8, 10)))
    }

    @Test fun `a tie goes to the later start`() {
        val runs = listOf(run("a", at(8, 0), at(8, 30)), run("b", at(9, 0), at(9, 30)))

        assertEquals("a", highlightedRun(runs, at(8, 29))?.id)
        // a started 30 minutes ago and b starts in 30. a is already under way, so the driver is about to drive b.
        assertEquals("b", highlightedRun(runs, at(8, 30))?.id)
    }

    @Test fun `a run ending exactly now still counts`() {
        val runs = listOf(run("a", at(8, 0), at(8, 30)))

        assertEquals("a", highlightedRun(runs, at(8, 30))?.id)
        // One second past the end and the run is over.
        assertNull(highlightedRun(runs, at(8, 30).plusSeconds(1)))
    }

    @Test fun `on a frequent route, picks the run starting nearest now`() {
        // Six runs are under way at 14:03; the earliest of them, 13:10, is nearly over. The driver is about to drive the 14:00.
        val now = highlightedRun(frequentService, at(14, 3))
        assertEquals("14:00", now?.id)
        assertEquals(RunHighlight.NOW, now?.let { highlightOf(it, at(14, 3)) })

        val next = highlightedRun(frequentService, at(14, 7))
        assertEquals("14:10", next?.id)
        assertEquals(RunHighlight.NEXT, next?.let { highlightOf(it, at(14, 7)) })
    }

    @Test fun `skips a run that has ended, even with the nearest start`() {
        val runs = listOf(run("a", at(8, 0), at(8, 5)), run("b", at(8, 20), at(8, 40)))

        assertEquals("b", highlightedRun(runs, at(8, 7))?.id)
    }

    @Test fun `on a sparse route, keeps the run under way`() {
        val runs = listOf(run("a", at(6, 0), at(10, 0)), run("b", at(14, 0), at(15, 0)))

        assertEquals("a", highlightedRun(runs, at(9, 0))?.id)
    }

    @Test fun `never picks a run frequencies txt runs, whose start is only its pattern's`() {
        val pattern = run("F", at(10, 0), at(10, 40)).copy(fromFrequencies = true)
        val timetabled = run("T", at(11, 0), at(11, 40))

        assertEquals("T", highlightedRun(listOf(pattern, timetabled), at(10, 5))?.id)
        assertNull(highlightedRun(listOf(pattern), at(10, 5)))
    }

    /** The run the driver has just ended at 8:30, on block "7", from A to B. */
    private val finished = run("done", at(8, 0), at(8, 30)).copy(label = RunLabel("", "7"))

    /** One of the route's runs back, from where [finished] ended. */
    private fun back(id: String, start: Instant, block: String = "") =
        run(id, start, start.plusSeconds(1800)).copy(firstStop = "B", lastStop = "A", directionId = 1, label = RunLabel("", block))

    private fun afterFinished(vararg runs: TripRun, now: Instant = at(8, 30), after: TripRun = finished) =
        highlightedRun(listOf(after) + runs, now, after)?.id

    @Test fun `after a finished run, picks the next on its block`() {
        assertEquals(
            "not the one leaving first, nor the block's last",
            "mine",
            afterFinished(back("first", at(8, 31)), back("mine", at(8, 45), block = "7"), back("later", at(9, 45), block = "7")),
        )
        assertEquals(
            "from another stop than the one it ended at",
            "elsewhere",
            afterFinished(back("near", at(8, 31)), run("elsewhere", at(8, 50), at(9, 20)).copy(label = RunLabel("", "7"))),
        )
        assertEquals(
            "not one that is over by now",
            "mine",
            afterFinished(back("missed", at(8, 35), block = "7"), back("mine", at(9, 40), block = "7"), back("near", at(9, 10)), now = at(9, 6)),
        )
    }

    @Test fun `without a next on its block, picks the nearest run from where it ended`() {
        val same = run("same way", at(8, 32), at(9, 2))
        assertEquals("no blocks in the feed", "back", afterFinished(same, back("back", at(8, 40)), after = finished.copy(label = RunLabel("", ""))))
        assertEquals("the block's last run", "back", afterFinished(same, back("back", at(8, 40), block = "9")))
        val before = back("before", at(7, 50), block = "7").copy(endsAt = at(9, 0))
        assertEquals("a run of the block from before it is not its next", "back", afterFinished(before, same, back("back", at(8, 40))))
    }

    @Test fun `follows its block no further than a run frequencies txt runs`() {
        val frequent = back("frequent", at(8, 40), block = "7").copy(fromFrequencies = true)
        val noon = back("noon", at(12, 0), block = "7")
        assertEquals("near", afterFinished(back("near", at(8, 35)), frequent, noon))
        assertEquals("its pattern being over says nothing", "near", afterFinished(back("near", at(9, 15)), frequent, noon, now = at(9, 11)))
        assertEquals("one before it is still the next", "mine", afterFinished(back("near", at(8, 35)), back("mine", at(8, 39), block = "7"), frequent, noon))
    }

    @Test fun `without a next on its block, never picks a run that left before the finished one was due in`() {
        val left = back("left", at(8, 20))
        assertEquals("nearer now, but the driver was still on the way", "back", afterFinished(left, back("back", at(8, 45))))
        assertEquals("the minute it was due in is soon enough", "back", afterFinished(left, back("back", at(8, 30))))
        assertEquals("ended early", "back", afterFinished(left, back("back", at(8, 45)), now = at(8, 21)))
        assertEquals("nor one from another stop", "same way", afterFinished(run("near", at(8, 25), at(8, 55)), run("same way", at(8, 50), at(9, 20))))
        assertNull("none is better than one already gone", afterFinished(left, run("near", at(8, 25), at(8, 55))))
    }

    @Test fun `after a run frequencies txt runs, goes by the stop it ended at alone`() {
        // Its pattern is from 6:00 to 6:30, whenever it ran.
        val pattern = finished.copy(startsAt = at(6, 0), endsAt = at(6, 30), fromFrequencies = true)
        val onItsBlock = run("block", at(8, 31), at(9, 1)).copy(label = RunLabel("", "7"))
        assertEquals("not its block's, which has no order to go by", "back", afterFinished(onItsBlock, back("back", at(8, 45)), after = pattern))
        // A pattern later than now says no more about when this run was due in.
        val later = pattern.copy(startsAt = at(9, 0), endsAt = at(9, 30))
        assertEquals("back", afterFinished(back("back", at(8, 45)), after = later))
        assertEquals("with none from there, the nearest", "same way", afterFinished(run("same way", at(8, 50), at(9, 20)), after = later))
    }

    @Test fun `with no run from where it ended, picks the nearest of the rest, but not the finished run`() {
        val next = run("same way", at(8, 50), at(9, 20))
        assertEquals("ended early, it is still the nearest by the clock", "done", highlightedRun(listOf(finished, next), at(8, 20))?.id)
        assertEquals("same way", afterFinished(next, now = at(8, 20)))
        val unnamed = finished.copy(label = RunLabel("", ""), lastStop = "")
        assertEquals("two stops with no name are not the same stop", "same way", afterFinished(back("far", at(9, 30)).copy(firstStop = ""), next, after = unnamed))
    }

    @Test fun `after the day's last run there is none to pick`() {
        assertNull(afterFinished(run("over", at(7, 0), at(7, 30)), now = at(8, 25)))
        assertNull("nor the finished run itself, due in the minute it left", afterFinished(after = finished.copy(endsAt = finished.startsAt), now = at(8, 0)))
    }

    @Test fun `the badge says Now once a run has started and Next before that`() {
        val run = run("a", at(8, 0), at(8, 30))

        assertEquals(RunHighlight.NEXT, highlightOf(run, at(7, 59)))
        assertEquals(RunHighlight.NOW, highlightOf(run, at(8, 0)))
        assertEquals(RunHighlight.NOW, highlightOf(run, at(8, 30)))
    }

    @Test fun `run times parse an offset, a Z, and fractional seconds`() {
        val page = RouteTripsDto(
            routeId = "R1",
            serviceDate = "20260922",
            timezone = "Africa/Nairobi",
            trips = listOf(
                trip("offset", "2026-09-22T07:02:00+03:00", "2026-09-22T07:40:00+03:00"),
                trip("zulu", "2026-09-22T04:02:00Z", "2026-09-22T04:40:00Z"),
                trip("fractional", "2026-09-22T04:02:00.5Z", "2026-09-22T04:40:00.25+00:00"),
            ),
        ).toRunPage()

        assertEquals(ZoneId.of("Africa/Nairobi"), page.timezone)
        // Go emits an offset unless the agency's zone is UTC, and Instant.parse rejects one —
        // this is the case that would throw if these were read as instants.
        assertEquals(Instant.parse("2026-09-22T04:02:00Z"), page.runs[0].startsAt)
        assertEquals(page.runs[0].startsAt, page.runs[1].startsAt)
        assertEquals(Instant.parse("2026-09-22T04:02:00.5Z"), page.runs[2].startsAt)
        assertEquals(Instant.parse("2026-09-22T04:40:00.25Z"), page.runs[2].endsAt)
    }

    @Test fun `clock times are read in the response's timezone, not the device's`() {
        val startsAt = OffsetDateTime.parse("2026-09-22T07:02:00+03:00").toInstant()

        assertEquals(LocalTime.of(7, 2), clockTime(startsAt, ZoneId.of("Africa/Nairobi")))
        // The same instant on a phone left in UTC: the list still has to read the agency's 07:02.
        assertEquals(LocalTime.of(4, 2), clockTime(startsAt, ZoneOffset.UTC))
    }

    @Test fun `the service date reads as a date`() {
        assertEquals("2026-09-22", serviceDateLabel("20260922"))
        // Anything the server sends that is not a service date is shown as it came.
        assertEquals("", serviceDateLabel(""))
    }
}
