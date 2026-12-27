import Foundation
@testable import VehicleTracker

/// A server that answers from canned values and records every call. Each
/// endpoint's failure can be scripted by setting its error.
@MainActor final class FakeTrackerAPI: TrackerAPI {
    nonisolated(unsafe) var tokens = AuthTokens(accessToken: "jwt", refreshToken: "refresh-1", expiresIn: 900)
    nonisolated(unsafe) var vehicles: [Vehicle] = [Vehicle(id: "bus-1", label: "Bus 1")]
    nonisolated(unsafe) var routeList: [RouteInfo] = []
    nonisolated(unsafe) var page = RouteTripsPage(routeID: "R1", serviceDate: "20260902", timezone: "America/Los_Angeles", trips: [])
    nonisolated(unsafe) var geometry = TripFixtures.t1
    nonisolated(unsafe) var startedID: Int64 = 42
    nonisolated(unsafe) var loginError: (any Error)?
    nonisolated(unsafe) var vehiclesError: (any Error)?
    nonisolated(unsafe) var startError: (any Error)?
    nonisolated(unsafe) var endError: (any Error)?
    nonisolated(unsafe) var postError: (any Error)?
    /// Awaited, before recording the call, so tests can exercise a request
    /// that is still in flight.
    nonisolated(unsafe) var endDelay: Duration?
    /// Awaited inside `startTrip(vehicleID:routeID:gtfsTripID:)` before
    /// returning the started trip id, so a test can act while a start is out.
    nonisolated(unsafe) var whileStarting: (() async throws -> Void)?
    /// Awaited inside `endTrip(id:endedAt:)`, before recording the call, so a test
    /// can act while an end is out, or hold it until it is cancelled: what it
    /// throws then is the end's error, as a cancelled request's is.
    nonisolated(unsafe) var whileEnding: (() async throws -> Void)?
    nonisolated(unsafe) var logoutError: (any Error)?
    /// Awaited inside `logout()`, so a test can look at the session, or act
    /// on it, while the request is out. What it throws is the logout's error.
    nonisolated(unsafe) var whileLoggingOut: (() async throws -> Void)?
    nonisolated(unsafe) var postDelay: Duration?
    /// Awaited inside `postLocation(_:)`, before recording the call, so a test
    /// can act while a report is out or hold it until it is cancelled.
    nonisolated(unsafe) var whilePosting: (() async throws -> Void)?
    nonisolated(unsafe) var historyError: (any Error)?
    /// Awaited inside `postLocationHistory(_:)`, before recording the call, so
    /// a test can act while an upload is out. What it throws is the upload's
    /// error.
    nonisolated(unsafe) var whileUploadingHistory: (() async throws -> Void)?
    nonisolated(unsafe) var historyResult = HistoryUploaded()
    nonisolated(unsafe) var agencyInfo = AgencyInfo(privacyPolicyURL: nil)
    nonisolated(unsafe) var agencyError: (any Error)?
    nonisolated(unsafe) var passwordError: (any Error)?
    /// Awaited inside the pickers' loads and `myTrips(limit:offset:)`, so a
    /// test can act while one is out.
    nonisolated(unsafe) var whileLoading: (() async throws -> Void)?
    /// What each `myTrips` call answers, in order; once only one is left it
    /// answers every call after.
    nonisolated(unsafe) var myTripsAnswers: [Result<MyTripsPage, any Error>] = [.success(MyTripsPage(hasMore: false, trips: []))]
    /// The limit and offset of each `myTrips` call.
    private(set) nonisolated(unsafe) var myTripsRequests: [(limit: Int, offset: Int)] = []
    /// The current and new password of each change asked for.
    private(set) nonisolated(unsafe) var passwordChanges: [(String, String)] = []

    private(set) nonisolated(unsafe) var logins: [(String, String)] = []
    private(set) nonisolated(unsafe) var tripRequests: [String] = []
    private(set) nonisolated(unsafe) var starts: [(String, String, String)] = []
    private(set) nonisolated(unsafe) var ends: [Int64] = []
    /// When each end in `ends` said the trip ended: nil for now.
    private(set) nonisolated(unsafe) var endTimes: [Date?] = []
    private(set) nonisolated(unsafe) var posted: [LocationReport] = []
    private(set) nonisolated(unsafe) var historyUploads: [LocationHistoryRequest] = []
    /// The trip, start, end and logout calls in the order they were made, for
    /// tests where the order is the point.
    private(set) nonisolated(unsafe) var calls: [String] = []
    private(set) nonisolated(unsafe) var logouts = 0

    nonisolated init() {}

    func login(email: String, password: String) async throws -> AuthTokens {
        logins.append((email, password))
        if let loginError { throw loginError }
        return tokens
    }
    func myVehicles() async throws -> [Vehicle] {
        try await whileLoading?()
        if let vehiclesError { throw vehiclesError }
        return vehicles
    }
    func myTrips(limit: Int, offset: Int) async throws -> MyTripsPage {
        myTripsRequests.append((limit, offset))
        calls.append("trips \(offset)")
        try await whileLoading?()
        let answer = myTripsAnswers.count > 1 ? myTripsAnswers.removeFirst() : myTripsAnswers[0]
        return try answer.get()
    }
    func routes() async throws -> [RouteInfo] {
        try await whileLoading?()
        return routeList
    }
    func trips(routeID: String) async throws -> RouteTripsPage {
        try await whileLoading?()
        return page
    }
    func trip(id: String) async throws -> TripGeometry {
        tripRequests.append(id)
        calls.append("trip \(id)")
        return geometry
    }
    func startTrip(vehicleID: String, routeID: String, gtfsTripID: String) async throws -> Int64 {
        starts.append((vehicleID, routeID, gtfsTripID))
        calls.append("start \(gtfsTripID)")
        if let startError { throw startError }
        try await whileStarting?()
        return startedID
    }
    func endTrip(id: Int64, endedAt: Date?) async throws {
        if let endDelay { try? await Task.sleep(for: endDelay) }
        try await whileEnding?()
        ends.append(id)
        endTimes.append(endedAt)
        calls.append("end \(id)")
        if let endError { throw endError }
    }
    func postLocation(_ report: LocationReport) async throws {
        if let postDelay { try? await Task.sleep(for: postDelay) }
        try await whilePosting?()
        posted.append(report)
        if let postError { throw postError }
    }
    func agency() async throws -> AgencyInfo {
        if let agencyError { throw agencyError }
        return agencyInfo
    }
    func changePassword(current: String, new: String) async throws {
        passwordChanges.append((current, new))
        if let passwordError { throw passwordError }
    }

    @discardableResult
    func postLocationHistory(_ request: LocationHistoryRequest) async throws -> HistoryUploaded {
        try await whileUploadingHistory?()
        historyUploads.append(request)
        if let historyError { throw historyError }
        return historyResult
    }
    func logout() async throws {
        try await whileLoggingOut?()
        logouts += 1
        calls.append("logout")
        if let logoutError { throw logoutError }
    }
}
