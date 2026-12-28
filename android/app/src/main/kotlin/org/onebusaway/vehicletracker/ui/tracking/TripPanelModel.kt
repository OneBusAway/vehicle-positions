package org.onebusaway.vehicletracker.ui.tracking

import org.onebusaway.vehicletracker.data.TrackingProblem
import org.onebusaway.vehicletracker.data.map.MapFailure
import org.onebusaway.vehicletracker.data.map.MapFileState
import org.onebusaway.vehicletracker.data.map.downloadPercent
import org.onebusaway.vehicletracker.engine.TripGeometry
import org.onebusaway.vehicletracker.engine.TripStop
import java.time.Instant

/** One row of the panel's stop list. */
internal sealed interface StopRow {
    data class Stop(val stop: TripStop, val kind: StopKind) : StopRow

    /** Stands in for the [count] passed stops above the one last passed. */
    data class Folded(val count: Int) : StopRow

    /** The vehicle itself, between the stop it last passed and the next one. */
    data object Vehicle : StopRow
}

internal enum class StopKind { PASSED, NEXT, UPCOMING, LAST }

/**
 * The time a stop's row shows: when [stop] is scheduled, or none on a run frequencies.txt runs, whose stops' times are
 * the pattern each run follows and not this run's.
 */
internal fun stopRowTime(stop: TripStop, trip: TripGeometry): Instant? = if (trip.fromFrequencies) null else stop.arrivalAt

/**
 * When the run starts, by which the driver knows it: its first stop's departure. None on a run frequencies.txt runs,
 * whose first stop's time is the pattern's and not when this run starts, nor for a trip with no stops.
 */
internal fun runStartsAt(trip: TripGeometry): Instant? = if (trip.fromFrequencies) null else trip.stops.firstOrNull()?.departureAt

/**
 * The panel's stop list: the stops passed before the last one, folded into one row (with, [unfolded], the stops
 * it stands for under it, so that it can fold them again), the stop the vehicle last passed, the vehicle, the
 * next stop, and the rest to the end of the line. Before the first fix, [nextStopIndex] is null and there is no
 * vehicle to place: the list is the whole run, from its first stop. Once [reachedLastStop] is recorded, all stops
 * are behind the vehicle and there is no next stop.
 */
internal fun stopRows(
    stops: List<TripStop>,
    nextStopIndex: Int?,
    unfolded: Boolean,
    reachedLastStop: Boolean = false,
): List<StopRow> {
    if (stops.isEmpty()) return emptyList()
    val next = if (reachedLastStop) {
        stops.size
    } else {
        nextStopIndex?.takeIf { it in stops.indices } ?: return stops.mapIndexed { index, stop ->
            StopRow.Stop(stop, if (index == 0) StopKind.NEXT else upcoming(index, stops))
        }
    }
    val rows = mutableListOf<StopRow>()
    val hidden = next - 1
    if (hidden > 0) {
        rows += StopRow.Folded(hidden)
        if (unfolded) for (index in 0 until hidden) rows += StopRow.Stop(stops[index], StopKind.PASSED)
    }
    if (next > 0) rows += StopRow.Stop(stops[next - 1], StopKind.PASSED)
    rows += StopRow.Vehicle
    if (next < stops.size) {
        rows += StopRow.Stop(stops[next], StopKind.NEXT)
        for (index in next + 1..stops.lastIndex) rows += StopRow.Stop(stops[index], upcoming(index, stops))
    }
    return rows
}

private fun upcoming(index: Int, stops: List<TripStop>) = if (index == stops.lastIndex) StopKind.LAST else StopKind.UPCOMING

/** Whether the server is hearing from the phone, as the trip bar and the panel's Reports row say it. */
internal enum class Reporting {
    REPORTING,
    NOT_REPORTING,
    NO_GPS,
    STOPPED,
    ;

    val isProblem: Boolean get() = this != REPORTING
}

internal fun reporting(problem: TrackingProblem): Reporting = when (problem) {
    TrackingProblem.NONE -> Reporting.REPORTING
    // The server refuses the reports of a phone whose clock is wrong, so they reach no rider either.
    // A server error keeps them out of the feed too.
    TrackingProblem.NO_NETWORK, TrackingProblem.CLOCK_SKEW, TrackingProblem.REPORTS_REFUSED, TrackingProblem.SERVER_ERROR -> Reporting.NOT_REPORTING
    TrackingProblem.NO_GPS -> Reporting.NO_GPS
    TrackingProblem.AUTH_EXPIRED -> Reporting.STOPPED
}

/** The panel's Street map row. The note over the map says more; this is the short form. */
internal sealed interface StreetMap {
    data object Ready : StreetMap
    data class Downloading(val percent: Int) : StreetMap
    data object NotDownloaded : StreetMap
    data object NoSpace : StreetMap
    data object Unusable : StreetMap
}

/**
 * Null hides the row: with no street map, the agency has none, the server has not been asked yet, or the driver deleted
 * it in Settings.
 */
internal fun streetMap(state: MapFileState): StreetMap? = when (state) {
    MapFileState.None, MapFileState.Deleted -> null
    is MapFileState.Downloading -> StreetMap.Downloading(downloadPercent(state.bytes, state.total))
    is MapFileState.Ready -> StreetMap.Ready
    is MapFileState.Failed -> when (state.reason) {
        MapFailure.NETWORK, MapFailure.UNEXPECTED -> StreetMap.NotDownloaded
        MapFailure.NO_SPACE -> StreetMap.NoSpace
        MapFailure.INVALID_FILE, MapFailure.CLEARTEXT_BLOCKED -> StreetMap.Unusable
    }
}

/**
 * How much of the panel under the trip bar shows, from 0 to 1. While the panel is down only the bar
 * shows: the rows under it would otherwise peek out behind the navigation bar. They come in over the
 * first [fadePx] of the pull, as the panel's top rises from [collapsedTop] to [sheetTop], which is
 * null before the panel has been placed.
 */
internal fun panelRowsAlpha(collapsedTop: Float, sheetTop: Float?, fadePx: Float): Float =
    if (sheetTop == null) 0f else ((collapsedTop - sheetTop) / fadePx.coerceAtLeast(1f)).coerceIn(0f, 1f)
