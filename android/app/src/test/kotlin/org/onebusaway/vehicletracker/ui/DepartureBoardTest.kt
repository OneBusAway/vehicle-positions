package org.onebusaway.vehicletracker.ui

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import org.onebusaway.vehicletracker.ui.runs.RunHighlight
import org.onebusaway.vehicletracker.ui.runs.RunLabel
import org.onebusaway.vehicletracker.ui.runs.RunPage
import org.onebusaway.vehicletracker.ui.runs.TripRun
import org.onebusaway.vehicletracker.ui.runs.departureBoardsOf
import java.time.Instant
import java.time.ZoneId
import java.time.ZonedDateTime
import java.time.format.DateTimeFormatter
import java.util.Locale

class DepartureBoardTest {
    private val zone = ZoneId.of("America/Los_Angeles")
    private val time = DateTimeFormatter.ofPattern("H:mm")

    private fun at(hour: Int, minute: Int): Instant = ZonedDateTime.of(2026, 10, 8, hour, minute, 0, 0, zone).toInstant()

    /** A ten-minute run, so no two of these overlap. */
    private fun run(id: String, hour: Int, minute: Int, direction: Int? = null, headsign: String = "Downtown") =
        TripRun(id, headsign, direction, "A", "B", at(hour, minute), at(hour, minute).plusSeconds(600), RunLabel("", ""))

    /** A run frequencies.txt runs, whose times are only its pattern's. */
    private fun frequent(id: String, hour: Int, minute: Int) = run(id, hour, minute).copy(fromFrequencies = true)

    private fun boards(now: Instant, vararg runs: TripRun) = departureBoardsOf(RunPage("20261008", zone, runs.toList()), now, time)

    private val day = arrayOf(run("a", 6, 28), run("b", 6, 43), run("c", 6, 58), run("d", 7, 13))

    private fun boardsAfter(finished: String, now: Instant, vararg runs: TripRun) =
        departureBoardsOf(RunPage("20261008", zone, runs.toList()), now, time, runs.single { it.id == finished })

    private fun TripRun.onBlock(block: String) = copy(label = RunLabel("", block))

    @Test fun `the board puts the line at now and opens on the run just gone`() {
        val board = boards(at(7, 0), *day).boards.single()
        assertNull("a route without directions has one board and no switch", board.direction)
        // Times on the agency's clock, formatted once, when the board is built.
        assertEquals(listOf("6:28", "6:43", "6:58", "7:13"), board.runs.map { it.time })
        assertEquals(listOf(true, true, false, false), board.runs.map { it.past })
        assertEquals(listOf(null, null, RunHighlight.NOW, null), board.runs.map { it.highlight })
        assertEquals(2, board.nowAt)
        assertEquals(1, board.openAt)
    }

    @Test fun `the departure board distinguishes the two occurrences of a repeated clock time`() {
        val first = Instant.parse("2026-11-01T08:30:00Z")
        val second = Instant.parse("2026-11-01T09:30:00Z")
        val after = Instant.parse("2026-11-01T10:30:00Z")
        val runs = listOf("early" to first, "late" to second, "after" to after).map { (id, starts) ->
            run(id, 1, 30).copy(startsAt = starts, endsAt = starts.plusSeconds(600))
        }
        val page = RunPage("20261101", zone, runs)

        val board = departureBoardsOf(page, first.plusSeconds(900), time.withLocale(Locale.US)).boards.single()

        assertEquals(listOf("early", "late", "after"), board.runs.map { it.id })
        assertEquals(listOf("1:30 GMT-07:00", "1:30 GMT-08:00", "2:30"), board.runs.map { it.time })
    }

    @Test fun `before the first run there is no line, and the board opens at the top`() {
        val board = boards(at(6, 0), *day).boards.single()
        assertEquals(RunHighlight.NEXT, board.runs.first().highlight)
        assertEquals(listOf(false, false, false, false), board.runs.map { it.past })
        assertNull(board.nowAt)
        assertEquals(0, board.openAt)
    }

    @Test fun `once every run has gone, the line comes after the last`() {
        val board = boards(at(9, 0), *day).boards.single()
        assertEquals(listOf(true, true, true, true), board.runs.map { it.past })
        assertEquals(listOf(null, null, null, null), board.runs.map { it.highlight })
        assertEquals(4, board.nowAt)
        assertEquals(3, board.openAt)
    }

    @Test fun `runs frequencies txt runs come first, and the timetabled runs keep their line and their Now`() {
        // In first-departure order the patterns sit among the runs, and at 7:00 the first would read as gone.
        val board = boards(
            at(7, 0),
            run("a", 6, 28), frequent("f1", 6, 30), run("b", 6, 43), run("c", 6, 58), frequent("f2", 7, 5), run("d", 7, 13),
        ).boards.single()

        assertEquals(listOf("f1", "f2", "a", "b", "c", "d"), board.runs.map { it.id })
        assertEquals("no start of their own", listOf(null, null, "6:28", "6:43", "6:58", "7:13"), board.runs.map { it.time })
        assertEquals(listOf(false, false, true, true, false, false), board.runs.map { it.past })
        assertEquals(listOf(null, null, null, null, RunHighlight.NOW, null), board.runs.map { it.highlight })
        assertEquals("the line before c", 4, board.nowAt)
        assertEquals("open on b, the run just gone", 3, board.openAt)
    }

    @Test fun `on a route frequencies txt runs, no run is gone, Now or Next, and the board opens at the top`() {
        // Four hours after both patterns ended.
        val board = boards(at(10, 0), frequent("f1", 6, 0), frequent("f2", 6, 20)).boards.single()

        assertEquals(listOf(false, false), board.runs.map { it.past })
        assertEquals(listOf(null, null), board.runs.map { it.highlight })
        assertNull(board.nowAt)
        assertEquals(0, board.openAt)
    }

    @Test fun `after a finished run its next is tagged, and the line stays at now`() {
        // Ended at 6:38. The driver's next is the 7:13, with two others still to go before it.
        val runs = arrayOf(run("a", 6, 28).onBlock("7"), run("b", 6, 43), run("c", 6, 58), run("d", 7, 13).onBlock("7"))
        val board = boardsAfter("a", at(6, 38), *runs).boards.single()
        assertEquals(listOf(null, null, null, RunHighlight.NEXT), board.runs.map { it.highlight })
        assertEquals("only the finished run has gone", listOf(true, false, false, false), board.runs.map { it.past })
        assertEquals(1, board.nowAt)
        assertEquals("the board opens with the next run in sight", 2, board.openAt)
    }

    @Test fun `a next run that is late to leave is not shown as gone`() {
        val runs = arrayOf(run("a", 6, 28).onBlock("7"), run("b", 6, 43).onBlock("7"), run("c", 6, 53))
        val board = boardsAfter("a", at(6, 52), *runs).boards.single()
        assertEquals(listOf(null, RunHighlight.NOW, null), board.runs.map { it.highlight })
        assertEquals(listOf(true, false, false), board.runs.map { it.past })
        assertEquals(1, board.nowAt)
    }

    @Test fun `after a finished run the screen opens on the direction of its next`() {
        val boards = boardsAfter(
            "in1",
            at(6, 40),
            run("in1", 6, 28, direction = 0),
            run("in2", 6, 41, direction = 0),
            run("out1", 6, 50, direction = 1).copy(firstStop = "B", lastStop = "A"),
        )
        assertEquals(1, boards.start)
        assertEquals(RunHighlight.NEXT, boards.boards[1].runs.single().highlight)
    }

    @Test fun `a block that goes on with a run frequencies txt runs is not followed past it on any board`() {
        val boards = boardsAfter(
            "in1",
            at(6, 40),
            run("in1", 6, 28, direction = 0).onBlock("7"),
            run("in2", 6, 43, direction = 0),
            run("in3", 9, 0, direction = 0).onBlock("7"),
            run("out1", 6, 41, direction = 1).onBlock("7").copy(firstStop = "B", lastStop = "A", fromFrequencies = true),
            run("out2", 6, 50, direction = 1).copy(firstStop = "B", lastStop = "A"),
        )
        assertEquals(1, boards.start)
        assertEquals(listOf(null, RunHighlight.NEXT, null), boards.boards[0].runs.map { it.highlight })
        assertEquals(listOf(null, RunHighlight.NEXT), boards.boards[1].runs.map { it.highlight })
    }

    @Test fun `with no run left to tag, the board still opens at now, on the direction of the run nearest now`() {
        // The 6:58, due in at 7:08, ended early at 6:50. Every run that leaves once it was due in has been and gone.
        val runs = arrayOf(
            run("in1", 5, 0, direction = 0),
            run("in2", 6, 0, direction = 0),
            run("out1", 5, 30, direction = 1),
            run("out2", 6, 46, direction = 1),
            run("out3", 6, 52, direction = 1),
            run("out4", 6, 58, direction = 1),
            run("out5", 7, 4, direction = 1),
        )
        val boards = boardsAfter("out4", at(6, 51), *runs)
        assertEquals(1, boards.start)
        val out = boards.boards[1]
        assertEquals("nothing is tagged", List(5) { null }, out.runs.map { it.highlight })
        assertEquals(listOf(true, true, false, false, false), out.runs.map { it.past })
        assertEquals("the line is before the 6:52", 2, out.nowAt)
        assertEquals("the board opens at the 6:46, with the line under it", 1, out.openAt)
    }

    @Test fun `each direction has its own board with its own Now or Next`() {
        val boards = boards(
            at(7, 0),
            run("in1", 6, 28, direction = 0),
            run("out1", 6, 35, direction = 1, headsign = "Mount Baker"),
            run("in2", 6, 58, direction = 0),
            run("out2", 7, 20, direction = 1, headsign = "Mount Baker"),
        )
        assertEquals(listOf("Downtown", "Mount Baker"), boards.boards.map { it.direction?.headsign })
        assertEquals(listOf(listOf("in1", "in2"), listOf("out1", "out2")), boards.boards.map { board -> board.runs.map { it.id } })
        assertEquals(listOf(null, RunHighlight.NOW), boards.boards[0].runs.map { it.highlight })
        assertEquals(listOf(null, RunHighlight.NEXT), boards.boards[1].runs.map { it.highlight })
        // The route's run under way is inbound, so the screen opens on that board.
        assertEquals(0, boards.start)
    }
}
