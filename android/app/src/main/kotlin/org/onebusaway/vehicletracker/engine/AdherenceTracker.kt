package org.onebusaway.vehicletracker.engine

import org.onebusaway.vehicletracker.service.LocationFix

/**
 * One trip's running judgement. Each fix is projected with the latest on-route judgement as its
 * hint, which keeps a loop or an out-and-back on the right pass. An off-route fix is judged and
 * shown like any other, but it never becomes that baseline: as the server's
 * `Session.LatestMatched` puts it, an off-route point is exactly the position the next point must
 * not be judged against. A trip with no geometry to judge against is judged not at all, and every
 * fix answers null.
 *
 * A trip the driver has [justStarted] is placed from the start of its shape until a fix is on route, as the server
 * places it: at a loop's terminal the last leg can be nearer than the first. A trip resumed partway could be anywhere
 * along its shape, so its first fix gets no hint.
 */
class AdherenceTracker(geometry: TripGeometry?, justStarted: Boolean = false) {
    private val evaluator = geometry?.let(AdherenceEvaluator::of)
    private val startHint = if (justStarted) 0.0 else null
    private val lastStopArrival = evaluator?.let { LastStopArrival.of(it, justStarted) }
    private var latestOnRoute: Adherence? = null

    /** Whether the trip has come to its last stop, as [LastStopArrival] judges it. */
    val reachedLastStop: Boolean get() = lastStopArrival?.reached == true

    fun onFix(fix: LocationFix): Adherence? =
        evaluator?.evaluate(fix, latestOnRoute, startHint)?.also {
            if (it.isOnRoute) latestOnRoute = it
            lastStopArrival?.onFix(it)
        }
}
