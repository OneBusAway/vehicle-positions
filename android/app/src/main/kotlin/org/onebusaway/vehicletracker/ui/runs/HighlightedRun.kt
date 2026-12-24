package org.onebusaway.vehicletracker.ui.runs

import org.onebusaway.vehicletracker.data.api.RouteTripsDto
import org.onebusaway.vehicletracker.data.api.TripSummaryDto
import java.time.Duration
import java.time.Instant
import java.time.LocalTime
import java.time.OffsetDateTime
import java.time.ZoneId

/**
 * One run of a route on a service date, with its wire times resolved to instants. [directionId] is GTFS's
 * `direction_id`, null when the feed gives the run none. On a run frequencies.txt runs ([fromFrequencies]), [startsAt]
 * and [endsAt] are the pattern's, not when this run starts and ends.
 */
data class TripRun(
    val id: String,
    val headsign: String,
    val directionId: Int?,
    val firstStop: String,
    val lastStop: String,
    val startsAt: Instant,
    val endsAt: Instant,
    val label: RunLabel,
    val fromFrequencies: Boolean = false,
)

/**
 * What the agency's paperwork calls a run: its run or train [number] (GTFS's `trip_short_name`, "1503") and its
 * [block] (`block_id`, "599-20"), each "" when the feed gives none. On a frequent route they tell apart runs whose
 * times and headsigns look alike.
 */
data class RunLabel(val number: String, val block: String)

/**
 * The line under a run in the list, "Run 1503 · Block 599-20": [number] and [block] put each id in its words, and
 * [both] joins the two. An id the feed leaves empty is left out, and a run with neither gets no line at all.
 */
inline fun runLabelText(
    label: RunLabel,
    number: (String) -> String,
    block: (String) -> String,
    both: (String, String) -> String,
): String? {
    val numberText = label.number.ifEmpty { null }?.let(number)
    val blockText = label.block.ifEmpty { null }?.let(block)
    return if (numberText != null && blockText != null) both(numberText, blockText) else numberText ?: blockText
}

/** One route's runs on one service date, with the zone their clock times are read in. */
data class RunPage(
    val serviceDate: String,
    val timezone: ZoneId,
    val runs: List<TripRun>,
)

/** Whether the highlighted run is the one under way or the next one to start. */
enum class RunHighlight { NOW, NEXT }

/**
 * The run the driver is most likely about to drive: of the runs not over yet, the one starting
 * nearest [now]. Not the earliest still running: on a frequent route that run can be an hour in,
 * and the driver is about to drive the one starting nearest now. A tie goes to the later start,
 * since the earlier run is already under way. Never a run frequencies.txt runs, whose start is only its pattern's. A
 * port of `TripRun.highlighted` in `ios/VehicleTracker/UI/Formatters.swift`.
 *
 * After a run the driver has just [finished], it is that run's next instead, and never the finished run itself: the next
 * on its block, as `nextOnBlock` in the server's `internal/alerting/alerts.go` has it, or else one that leaves once the
 * finished run was due in, from the stop it ended at if any does. Its block is followed as far as a run frequencies.txt
 * runs, which leaves at no set time, and not on to another route: [route] is all of this one's runs, where [runs] can be
 * those of one direction. A finished run frequencies.txt runs has no times of its own to go by, so only the stop counts.
 */
fun highlightedRun(runs: List<TripRun>, now: Instant, finished: TripRun? = null, route: List<TripRun> = runs): TripRun? {
    val ahead = runs.filter { !it.fromFrequencies && it.endsAt >= now && it.id != finished?.id }
    if (finished == null) return startingNearest(now, ahead)
    if (!finished.fromFrequencies && finished.label.block.isNotEmpty()) {
        val restOfBlock = route.filter {
            it.label.block == finished.label.block && it.startsAt > finished.startsAt && (it.fromFrequencies || it.endsAt >= now)
        }
        restOfBlock.sortedBy { it.startsAt }.takeWhile { !it.fromFrequencies }.firstOrNull { it in runs }?.let { return it }
    }
    val since = if (finished.fromFrequencies) ahead else ahead.filter { it.startsAt >= finished.endsAt }
    return startingNearest(now, since.filter { finished.lastStop.isNotEmpty() && it.firstStop == finished.lastStop })
        ?: startingNearest(now, since)
}

private fun startingNearest(now: Instant, runs: List<TripRun>): TripRun? = runs.minWithOrNull(
    compareBy<TripRun> { Duration.between(it.startsAt, now).abs() }.thenByDescending { it.startsAt },
)

/** Which badge [run] carries: it is either already under way or still to come. */
fun highlightOf(run: TripRun, now: Instant): RunHighlight =
    if (run.startsAt <= now) RunHighlight.NOW else RunHighlight.NEXT

/**
 * Reads a route's runs off the wire. Go writes `time.Time` as RFC 3339 with the agency's zone
 * offset — `+03:00` unless that zone is UTC — and `Instant.parse` rejects an offset, so the
 * times are read as an [OffsetDateTime]. Throws when the server names a zone or a time this
 * platform cannot read; the caller turns that into a failed load.
 */
fun RouteTripsDto.toRunPage(): RunPage = RunPage(
    serviceDate = serviceDate,
    timezone = ZoneId.of(timezone),
    runs = trips.map { it.toRun() },
)

private fun TripSummaryDto.toRun(): TripRun = TripRun(
    id = id,
    headsign = headsign,
    directionId = directionId,
    firstStop = firstStop,
    lastStop = lastStop,
    startsAt = OffsetDateTime.parse(startsAt).toInstant(),
    endsAt = OffsetDateTime.parse(endsAt).toInstant(),
    label = RunLabel(number = shortName, block = blockId),
    fromFrequencies = fromFrequencies,
)

/**
 * A schedule time as the agency's clock shows it. The zone is the one the response named, never
 * the device's: a driver whose phone is in the wrong zone still has to read the agency's 07:02.
 */
fun clockTime(instant: Instant, zone: ZoneId): LocalTime = instant.atZone(zone).toLocalTime()

private const val SERVICE_DATE_LENGTH = 8

/** `"20260922"` as `"2026-09-22"`, the header `TripsView` puts over the day's runs. */
fun serviceDateLabel(serviceDate: String): String =
    if (serviceDate.length == SERVICE_DATE_LENGTH) {
        "${serviceDate.take(4)}-${serviceDate.substring(4, 6)}-${serviceDate.takeLast(2)}"
    } else {
        serviceDate
    }
