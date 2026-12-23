/// A run the driver has driven to its last stop, and what the run list needs
/// to open at the one after it.
nonisolated struct FinishedRun: Sendable, Hashable {
    let vehicle: Vehicle
    let route: RouteInfo
    let runID: String
    /// The service day it ran on: a run has the same id every day.
    let serviceDate: String

    init(_ active: ActiveTrip) {
        let trip = active.trip
        vehicle = active.vehicle
        route = RouteInfo(id: trip.routeID, shortName: trip.route.shortName, longName: trip.route.longName,
                          color: trip.route.color, textColor: trip.route.textColor)
        runID = trip.id
        serviceDate = trip.serviceDate
    }
}
