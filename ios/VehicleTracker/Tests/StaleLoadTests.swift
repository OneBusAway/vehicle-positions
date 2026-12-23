import Foundation
import Testing
@testable import VehicleTracker

/// A load one driver started and the next driver's sign-in overtook: from the
/// car, or from Try again on the phone, nothing stops it when the first driver
/// signs out.
@Suite struct StaleLoadTests {
    enum Load: CaseIterable {
        case vehicles, routes, trips, myTrips

        @MainActor func run(_ session: TripSession) async throws {
            switch self {
            case .vehicles: try await session.loadVehicles()
            case .routes: _ = try await session.routes()
            case .trips: _ = try await session.trips(routeID: "R1")
            case .myTrips: _ = try await session.myTrips(limit: 20, offset: 0)
            }
        }
    }

    let first = FakeTrackerAPI()
    let second = FakeTrackerAPI()
    let tokens = InMemoryTokenStore()
    let hold = ManualSleep()
    let defaults = UserDefaults(suiteName: "StaleLoadTests-\(UUID().uuidString)")!
    let server = URL(string: "https://positions.example.org")!

    /// Runs `load` for the first driver, hands the phone to the second while
    /// it is out, then lets it answer: with `error`, or with its list. With no
    /// `nextSignsIn`, it answers a phone nobody is signed in on.
    private func answer(_ load: Load, with error: (any Error)? = nil, nextSignsIn: Bool = true) async throws
        -> (session: TripSession, result: Result<Void, any Error>) {
        first.whileLoading = {
            try await hold.sleep(for: .zero)
            if let error { throw error }
        }
        var apis = [first, second]
        let session = TripSession(settings: AppSettings(defaults: defaults), tokens: tokens, store: InMemoryActiveTripStore(),
                                  locations: FakeLocationSource(), access: FakeLocationAccess(),
                                  makeAPI: { _, _ in apis.removeFirst() }, now: { TripFixtures.at(8, 0) })
        try await session.signIn(serverURL: server, email: "first@test.com", password: "pw")
        let loading = Task { try await load.run(session) }
        #expect(await eventually { hold.asked.count == 1 })
        await session.signOut()
        if nextSignsIn { try await session.signIn(serverURL: server, email: "second@test.com", password: "pw") }
        hold.fire()
        return (session, await loading.result)
    }

    /// The sign-out ended the first driver's token, so the server answers
    /// their load with a 401, and the screens end the session on one.
    @Test(arguments: Load.allCases) func aLate401LeavesTheNextDriverSignedIn(load: Load) async throws {
        let (session, result) = try await answer(load, with: APIError.status(401, message: "token revoked"))

        let error = try #require(throws: (any Error).self) { try result.get() }
        session.handleIfUnauthorized(error)

        #expect(session.phase == .idle)
        #expect(session.settings.email == "second@test.com")
        #expect(try tokens.load() != nil)
    }

    @Test(arguments: Load.allCases) func aLateListIsNotGivenToTheNextDriver(load: Load) async throws {
        first.vehicles = [Vehicle(id: "bus-1", label: "Bus 1")]
        let (session, result) = try await answer(load)

        #expect(throws: TripSessionError.notSignedIn) { try result.get() }
        #expect(session.vehicles.isEmpty)
    }

    /// The next driver would find it there when they do sign in.
    @Test func aLateVehicleListIsNotKeptOnceSignedOut() async throws {
        first.vehicles = [Vehicle(id: "bus-1", label: "Bus 1")]
        let (session, result) = try await answer(.vehicles, nextSignsIn: false)

        #expect(throws: TripSessionError.notSignedIn) { try result.get() }
        #expect(session.phase == .signedOut)
        #expect(session.vehicles.isEmpty)
    }
}
