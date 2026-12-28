package org.onebusaway.vehicletracker.engine

import org.onebusaway.vehicletracker.data.TripMark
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
 * along its shape, so its first fix gets no hint. [marksBefore] are the marks kept with a resumed trip.
 */
class AdherenceTracker(geometry: TripGeometry?, justStarted: Boolean = false, marksBefore: Set<TripMark> = emptySet()) {
    private val evaluator = geometry?.let(AdherenceEvaluator::of)
    private val startHint = if (justStarted) 0.0 else null
    private val lastStopArrival = evaluator?.let { LastStopArrival.of(it, marksBefore) }
    private var latestOnRoute: Adherence? = null
    private var newestElapsedRealtimeNanos: Long? = null

    /** The trip's marks, as [LastStopArrival] judges them. None on a trip it can't judge. */
    val marks: Set<TripMark> get() = lastStopArrival?.marks.orEmpty()

    /** [elapsedRealtimeNanos] orders fixes within the current boot without using the phone's adjustable clock. */
    fun onFix(fix: LocationFix, elapsedRealtimeNanos: Long? = null): Adherence? {
        if (elapsedRealtimeNanos != null) {
            val newest = newestElapsedRealtimeNanos
            if (newest != null && elapsedRealtimeNanos < newest) return null
            newestElapsedRealtimeNanos = elapsedRealtimeNanos
        }
        return evaluator?.evaluate(fix, latestOnRoute, startHint)?.also {
            if (it.isOnRoute) latestOnRoute = it
            lastStopArrival?.onFix(it)
        }
    }
}
