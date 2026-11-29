import Foundation
import Testing
@testable import VehicleTracker

/// A trip ended on this phone alone keeps when the driver ended it, so the
/// server can end it then rather than when it first hears (#706).
@MainActor @Suite struct PendingEndTimeTests {
    let api = FakeTrackerAPI()
    let store = InMemoryActiveTripStore()
    let clock = ManualClock(start: TripFixtures.at(8, 0))
    let defaults = UserDefaults(suiteName: "PendingEndTimeTests-\(UUID().uuidString)")!
    let server = URL(string: "https://positions.example.org")!

    func onATrip() async throws -> TripSession {
        let session = TripSession(settings: AppSettings(defaults: defaults), tokens: InMemoryTokenStore(), store: store,
                                  locations: FakeLocationSource(), access: FakeLocationAccess(), makeAPI: { _, _ in api },
                                  now: { clock.now })
        try await session.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await session.start(vehicle: Vehicle(id: "bus-1", label: "Bus 1"), tripID: "T1")
        return session
    }

    @Test func aTripEndedOnThisPhoneKeepsWhenTheDriverEndedIt() async throws {
        let session = try await onATrip()
        clock.advance(55 * 60)

        session.endLocally()

        #expect(try store.loadPendingEnds().map(\.endedAt) == [TripFixtures.at(8, 55)])
    }

    @Test func itsEndIsSentWithThatTime() async throws {
        let session = try await onATrip()
        clock.advance(55 * 60)
        session.endLocally()
        clock.advance(60 * 60)

        _ = try await session.myTrips(limit: 50, offset: 0)

        #expect(api.ends == [42])
        #expect(api.endTimes == [TripFixtures.at(8, 55)], "when the driver ended it, not an hour later")
    }

    @Test func anEndTheServerHearsAsItHappensSaysNoTime() async throws {
        let session = try await onATrip()

        try await session.end()

        #expect(api.ends == [42])
        #expect(api.endTimes == [nil])
    }
}
