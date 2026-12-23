package org.onebusaway.vehicletracker.data

import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import org.onebusaway.vehicletracker.engine.Adherence
import org.onebusaway.vehicletracker.engine.TripGeometry
import javax.inject.Inject
import javax.inject.Singleton

/**
 * What is keeping the trip's reports from riders, if anything. [REPORTS_REFUSED] is the server
 * turning reports down (403/409): the vehicle was deactivated or unassigned, or the trip is no
 * longer active on the server. The driver cannot fix that from the phone; dispatch can. [SERVER_ERROR] is the server
 * failing, or turning reports down for a reason the driver cannot fix (a 5xx, or a 4xx nothing else here covers):
 * the phone is online and the reports are not in the feed.
 */
enum class TrackingProblem { NONE, NO_NETWORK, NO_GPS, AUTH_EXPIRED, CLOCK_SKEW, REPORTS_REFUSED, SERVER_ERROR }

data class TrackingState(
    val active: Boolean = false,
    val problem: TrackingProblem = TrackingProblem.NONE,
    val fixesSent: Int = 0,
    val tripStartedAtEpochSec: Long? = null,
    /** What the trip is judged against; null while tracking when the phone has none for it. */
    val geometry: TripGeometry? = null,
    /** The judgement of the latest fix, kept through a GPS outage as iOS keeps its last one. */
    val adherence: Adherence? = null,
    /** The trip has come to its last stop. It stays true wherever the vehicle goes from there. */
    val reachedLastStop: Boolean = false,
    /** The driver chose to keep going there, so Tracking doesn't ask about ending this trip again. */
    val keepGoing: Boolean = false,
)

@Singleton
class TrackingRepository @Inject constructor() {
    private val _state = MutableStateFlow(TrackingState())
    val state: StateFlow<TrackingState> = _state.asStateFlow()
    fun update(transform: (TrackingState) -> TrackingState) = _state.update(transform)

    private val _liveView = MutableStateFlow(false)

    /** Whether the tracking screen is on screen, and so wants a fix every second to draw. */
    val liveView: StateFlow<Boolean> = _liveView.asStateFlow()
    fun setLiveView(live: Boolean) {
        _liveView.value = live
    }
}
