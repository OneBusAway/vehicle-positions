package org.onebusaway.vehicletracker.ui.tracking

import org.onebusaway.vehicletracker.data.ActiveTrip
import org.onebusaway.vehicletracker.data.TrackingState
import org.onebusaway.vehicletracker.ui.routes.RouteBadgeModel

/** A run the driver has driven to its last stop, and what the run list needs to open at the one after it. */
data class FinishedRun(
    val vehicleId: String,
    val routeId: String,
    val runId: String,
    val serviceDate: String,
    val route: RouteBadgeModel,
)

/** [trip] as a [FinishedRun], or null when it has not come to its last stop: the driver may be off to another vehicle. */
internal fun finishedRunOf(trip: ActiveTrip, tracking: TrackingState): FinishedRun? {
    val geometry = tracking.geometry?.takeIf { tracking.reachedLastStop } ?: return null
    return FinishedRun(
        vehicleId = trip.vehicleId,
        routeId = trip.routeId,
        runId = geometry.tripId,
        serviceDate = geometry.serviceDate,
        route = RouteBadgeModel.of(geometry.routeShortName, geometry.routeColor, geometry.routeTextColor, geometry.routeLongName),
    )
}
