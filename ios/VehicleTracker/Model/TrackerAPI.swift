import Foundation

/// Everything the app asks the server. `TrackerClient` is the shipping
/// implementation; tests substitute a fake.
nonisolated protocol TrackerAPI: Sendable {
    func login(email: String, password: String) async throws -> AuthTokens
    func logout() async throws
    func myVehicles() async throws -> [Vehicle]
    func myTrips(limit: Int, offset: Int) async throws -> MyTripsPage
    func routes() async throws -> [RouteInfo]
    func trips(routeID: String) async throws -> RouteTripsPage
    func trip(id: String) async throws -> TripGeometry
    func startTrip(vehicleID: String, routeID: String, gtfsTripID: String) async throws -> Int64
    /// Ends trip `id`, at `endedAt` for one ended on this phone alone, or now.
    func endTrip(id: Int64, endedAt: Date?) async throws
    func postLocation(_ report: LocationReport) async throws
    func postLocationHistory(_ request: LocationHistoryRequest) async throws -> HistoryUploaded
    func agency() async throws -> AgencyInfo
    func changePassword(current: String, new: String) async throws
}

extension TrackerAPI {
    /// An end the server hears as it happens, so its now is the end.
    func endTrip(id: Int64) async throws {
        try await endTrip(id: id, endedAt: nil)
    }
}
