package org.onebusaway.vehicletracker.ui.runs

import androidx.compose.runtime.Immutable
import java.time.Instant
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.time.format.DateTimeFormatterBuilder
import java.time.format.TextStyle

/**
 * One run as the departure board draws it, its start already on the agency's clock in [time]. [time] is null on a run
 * frequencies.txt runs, whose start is only its pattern's.
 */
@Immutable
data class BoardRun(
    val id: String,
    val time: String?,
    val headsign: String,
    val label: RunLabel,
    val past: Boolean,
    val highlight: RunHighlight?,
)

/**
 * One direction's departures, or all of a route's when the runs do not split into two directions; [direction] is
 * null for that single list, which has no switch over it. [nowAt] is where the Now line goes, before the run at that
 * index (after the last once every run has gone); null when no run has gone yet. [openAt] is the item the board
 * opens on: the one before the run tagged Now or Next, which is most often the run just gone, with the Now line and
 * the tagged run under it. With no run tagged it is the one before the Now line. Runs frequencies.txt runs come before
 * all of these, never gone and never Now or Next.
 */
@Immutable
data class Board(val direction: RunDirection?, val runs: List<BoardRun>, val nowAt: Int?, val openAt: Int)

/**
 * The run the run board's tip points at: the one marked Now; failing that the one marked Next, which on a day none has
 * started is the first; failing both, as once every run has gone, the first. Null on a board with no runs.
 */
fun tipRunOf(board: Board): String? = (board.runs.firstOrNull { it.highlight != null } ?: board.runs.firstOrNull())?.id

/** A route's boards, and the index of the one the screen opens on. */
data class DepartureBoards(val boards: List<Board>, val start: Int)

/**
 * The departure boards for [page] at [now]. Each board has its own Now or Next run, so switching direction shows
 * where that direction's day is. The screen opens on the direction of the route's Now or Next run. After a run the
 * driver has just [finished], the tag goes to the run after it. With none left to tag, the screen opens on the direction
 * of the run starting nearest [now].
 */
fun departureBoardsOf(page: RunPage, now: Instant, timeFormat: DateTimeFormatter, finished: TripRun? = null): DepartureBoards {
    val opening = highlightedRun(page.runs, now, finished) ?: nearestRun(page.runs, now, finished)
    val directions = directionsOf(page.runs, opening?.id)
        ?: return DepartureBoards(listOf(boardOf(null, page.runs, page, now, timeFormat, finished)), start = 0)
    val boards = directions.directions.map { direction ->
        boardOf(direction, page.runs.filter { it.directionId == direction.id }, page, now, timeFormat, finished)
    }
    return DepartureBoards(boards, directions.start)
}

/** The run starting nearest [now], by the clock alone, but not the one just [finished]. */
private fun nearestRun(runs: List<TripRun>, now: Instant, finished: TripRun?): TripRun? =
    highlightedRun(runs.filter { it.id != finished?.id }, now)

private fun boardOf(
    direction: RunDirection?,
    runs: List<TripRun>,
    page: RunPage,
    now: Instant,
    timeFormat: DateTimeFormatter,
    finished: TripRun?,
): Board {
    // A run frequencies.txt runs has only its pattern's start, so like an all-day entry in a calendar it belongs to no
    // hour: it is listed first, and the line at now and the Now or Next tag are the timetabled runs' alone.
    val (frequent, timetabled) = runs.partition { it.fromFrequencies }
    val highlighted = highlightedRun(timetabled, now, finished, route = page.runs)
    val nearest = nearestRun(timetabled, now, finished)
    fun placeOf(run: TripRun?) = if (run == null) timetabled.size else timetabled.indexOf(run)
    // The runs come in first-departure order, so every run before the one starting nearest now has gone. After a
    // finished run the driver's next can be a later one, with others still to go before it, or one already leaving.
    val gone = minOf(placeOf(highlighted), placeOf(nearest))
    val opening = placeOf(highlighted ?: nearest)
    fun boardRun(run: TripRun, past: Boolean) = BoardRun(
        id = run.id,
        time = if (run.fromFrequencies) null else formatDepartureTime(run.startsAt, page.timezone, timeFormat),
        headsign = run.headsign,
        label = run.label,
        past = past,
        highlight = if (run == highlighted) highlightOf(run, now) else null,
    )
    return Board(
        direction = direction,
        runs = frequent.map { boardRun(it, past = false) } + timetabled.mapIndexed { index, run -> boardRun(run, past = index < gone) },
        nowAt = gone.takeIf { it > 0 }?.let { frequent.size + it },
        openAt = if (opening > 0) frequent.size + opening - 1 else 0,
    )
}

/** Distinguishes the two occurrences of a local time when the agency's clock moves backward. */
private fun formatDepartureTime(startsAt: Instant, zone: ZoneId, timeFormat: DateTimeFormatter): String {
    val departure = startsAt.atZone(zone)
    val time = timeFormat.format(departure.toLocalTime())
    if (zone.rules.getValidOffsets(departure.toLocalDateTime()).size < 2) return time
    val offset = DateTimeFormatterBuilder().appendLocalizedOffset(TextStyle.FULL).toFormatter(timeFormat.locale)
    return "$time ${offset.format(departure)}"
}
