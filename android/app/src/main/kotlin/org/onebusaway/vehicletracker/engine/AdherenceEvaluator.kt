package org.onebusaway.vehicletracker.engine

import org.onebusaway.vehicletracker.service.LocationFix
import java.time.Duration
import java.time.Instant
import kotlin.math.abs
import kotlin.math.max

/** How the driver is keeping to the route and the schedule, judged from one position fix. */
enum class AdherenceStatus {
    ON_TIME,
    EARLY,
    LATE,
    OFF_SCHEDULE,
    OFF_ROUTE,

    /**
     * On the route, on a trip frequencies.txt runs ([TripGeometry.fromFrequencies]): its stops' times are the pattern
     * each run follows, so there are no times to judge this run by. The feed calls a run by headway (exact_times 0 or
     * blank) UNSCHEDULED. It times an exact_times=1 run from its frequencies.txt row's departures, which the app isn't
     * sent, so the app judges neither kind.
     */
    UNSCHEDULED,
}

data class Adherence(
    val fix: LocationFix,
    val projection: Projection,
    val isOnRoute: Boolean,
    /** The schedule time at this position, or the closest time within the stop’s dwell window. */
    val scheduledTime: Instant,
    /** Seconds behind schedule; negative is early. */
    val scheduleDeviationSec: Double,
    val nextStop: TripStop,
    /** Metres along the shape to the next stop. */
    val distanceToNextStopM: Double,
    /** Seconds to the next stop at the current speed. */
    val timeToNextStopSec: Double,
    val status: AdherenceStatus,
)

/**
 * Judges each fix against the trip's shape and schedule with the rules the server's rider engine
 * applies (spec §5.5): the on-route tolerance is the server's shape distance plus the fix's own
 * accuracy, and the schedule window is the server's. A vehicle at a scheduled dwell is judged against the
 * stop’s arrival and departure as in the driver report path. The display cut-offs for early and late are
 * this app's own. A port of `AdherenceEvaluator.swift`.
 */
class AdherenceEvaluator private constructor(
    val trip: TripGeometry,
    val shape: ShapeGeometry,
) {
    /** Judges [fix]. [startHint] is the hint, in metres along the shape, while there is no on-route [previous]. */
    fun evaluate(fix: LocationFix, previous: Adherence?, startHint: Double? = null): Adherence {
        // The previous match keeps loops and out-and-backs from snapping to the wrong pass. An
        // off-route fix says nothing about where on the shape the vehicle is, so it is never the
        // hint; AdherenceTracker keeps the latest on-route judgement to hand in instead.
        val hint = previous?.takeIf { it.isOnRoute }?.projection?.alongShape ?: startHint
        val projection = shape.project(GeoPoint(fix.latitude, fix.longitude), hint)

        // A shape drawn through the stops says nothing about how far from it the route runs, so it gets no distance
        // test, as in the server's `rider.Verify`. Progress along it and the schedule are still judged.
        val isOnRoute = trip.shapeFromStops || projection.distanceToShape <= toleranceM(fix)

        val fixTime = Instant.ofEpochSecond(fix.timeEpochSec)
        val nearbyStop = trip.stops.minByOrNull { abs(it.alongShapeM - projection.alongShape) }
        val dwellStop = nearbyStop?.takeIf {
            isOnRoute && abs(it.alongShapeM - projection.alongShape) <= STOPPED_AT_DISTANCE_M && it.departureAt > it.arrivalAt
        }
        val scheduledTime = dwellStop?.let { fixTime.coerceIn(it.arrivalAt, it.departureAt) }
            ?: ScheduleInterpolator.scheduledTime(projection.alongShape, trip.stops) ?: fixTime
        val deviation = Duration.between(scheduledTime, fixTime).toNanos() / NANOS_PER_SECOND

        val nextStop = trip.stops.firstOrNull { it.alongShapeM > projection.alongShape } ?: trip.stops.last()
        val distance = max(0.0, nextStop.alongShapeM - projection.alongShape)
        val time = distance / max(fix.speed ?: 0.0, MINIMUM_SPEED_MPS)

        val status = when {
            !isOnRoute -> AdherenceStatus.OFF_ROUTE
            trip.fromFrequencies -> AdherenceStatus.UNSCHEDULED
            deviation < -trip.thresholds.scheduleEarlyS.toDouble() ||
                deviation > trip.thresholds.scheduleLateS.toDouble() -> AdherenceStatus.OFF_SCHEDULE
            deviation < EARLY_THRESHOLD_SEC -> AdherenceStatus.EARLY
            deviation > LATE_THRESHOLD_SEC -> AdherenceStatus.LATE
            else -> AdherenceStatus.ON_TIME
        }

        return Adherence(
            fix = fix,
            projection = projection,
            isOnRoute = isOnRoute,
            scheduledTime = scheduledTime,
            scheduleDeviationSec = deviation,
            nextStop = nextStop,
            distanceToNextStopM = distance,
            timeToNextStopSec = time,
            status = status,
        )
    }

    /** How far from the shape [fix] can be and still be on it: the server's distance, plus the fix's own accuracy. */
    internal fun toleranceM(fix: LocationFix): Double = trip.thresholds.maxShapeDistanceM + max(fix.accuracy ?: 0.0, 0.0)

    companion object {
        /** More than a minute ahead of schedule shows as early. */
        const val EARLY_THRESHOLD_SEC = -60.0

        /** More than five minutes behind shows as late. */
        const val LATE_THRESHOLD_SEC = 300.0

        /**
         * Speed floor for the time-to-next-stop estimate, so a stopped or speed-less fix still
         * yields a finite time.
         */
        const val MINIMUM_SPEED_MPS = 3.0

        /** Along-shape distance to a stop, matching the server’s tracking.StoppedAtDistance. */
        private const val STOPPED_AT_DISTANCE_M = 30.0

        private const val NANOS_PER_SECOND = 1e9

        /** Null for a trip with no usable shape or no stops: nothing to judge against. */
        fun of(trip: TripGeometry): AdherenceEvaluator? {
            val shape = ShapeGeometry.of(trip.shapePoints) ?: return null
            if (trip.stops.isEmpty()) return null
            return AdherenceEvaluator(trip, shape)
        }
    }
}
