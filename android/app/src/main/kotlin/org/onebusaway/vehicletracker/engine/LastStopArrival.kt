package org.onebusaway.vehicletracker.engine

/**
 * Whether the trip has come to its last stop, judged fix by fix: on the route, and at most [ARRIVAL_M] short of the
 * stop along it or anywhere past it. Once [reached] it stays so for the trip: a vehicle that drives on to the depot
 * with its trip still open is just the one whose driver forgot to end it.
 *
 * Being placed there is not always enough. A trip [justStarted] has its route still to drive, even when the driver
 * starts it from a depot beside the last stop. And where the route takes the same street twice, as a loop does at its
 * terminal, the first fix of a resumed trip can be placed on the last pass while the vehicle is on an earlier one. Both
 * wait until the vehicle has been on a part of the route that is nowhere near its end.
 */
internal class LastStopArrival private constructor(
    private val evaluator: AdherenceEvaluator,
    private val lastStopM: Double,
    private val earlierPart: ShapeGeometry,
    private val lastPart: ShapeGeometry,
    private val justStarted: Boolean,
) {
    var reached = false
        private set

    private var hasDriven = false

    fun onFix(adherence: Adherence) {
        if (reached) return
        val point = GeoPoint(adherence.fix.latitude, adherence.fix.longitude)
        val toleranceM = evaluator.toleranceM(adherence.fix)
        val nearEarlierPart = earlierPart.project(point, hint = null).distanceToShape <= toleranceM
        val nearLastPart = lastPart.project(point, hint = null).distanceToShape <= toleranceM
        // A shape can run on past the last stop, and back over the earlier part: a vehicle placed there has not driven it.
        val alongShapeM = adherence.projection.alongShape
        if (nearEarlierPart && !nearLastPart && alongShapeM < lastStopM - LAST_PART_M) hasDriven = true

        // Its own test for being on the route: on a shape drawn through the stops the evaluator's passes every fix, but
        // those lines do meet the road at the stops.
        val isOnRoute = adherence.projection.distanceToShape <= toleranceM
        val isAtLastStop = isOnRoute && alongShapeM >= lastStopM - ARRIVAL_M
        reached = isAtLastStop && (hasDriven || !justStarted && !nearEarlierPart)
    }

    companion object {
        /** How far short of the last stop still counts as at it: room for a queue at the terminal and for GPS error. */
        const val ARRIVAL_M = 50.0

        /** How much of the route up to the last stop is its last part. Longer than a parked vehicle's fixes wander. */
        private const val LAST_PART_M = 200.0

        /** Null on a trip with a single stop, or one too short to tell its last part from the rest of it. */
        fun of(evaluator: AdherenceEvaluator, justStarted: Boolean): LastStopArrival? {
            val lastStopM = evaluator.trip.stops.last().alongShapeM
            val lastPartFromM = lastStopM - LAST_PART_M
            if (lastPartFromM <= evaluator.trip.stops.first().alongShapeM) return null
            return LastStopArrival(
                evaluator = evaluator,
                lastStopM = lastStopM,
                earlierPart = evaluator.shape.part(0.0, lastPartFromM) ?: return null,
                lastPart = evaluator.shape.part(lastPartFromM, lastStopM) ?: return null,
                justStarted = justStarted,
            )
        }

        private fun ShapeGeometry.part(fromM: Double, toM: Double): ShapeGeometry? =
            ShapeGeometry.of(listOf(pointAt(fromM)) + points.filterIndexed { i, _ -> cumulative[i] > fromM && cumulative[i] < toM } + pointAt(toM))
    }
}
