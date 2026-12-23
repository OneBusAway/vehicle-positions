import Foundation
import Testing
@testable import VehicleTracker

/// When Tracking asks to end a trip at its last stop.
@Suite struct EndAtLastStopTests {
    let api = FakeTrackerAPI()
    let locations = FakeLocationSource()
    let clock = ManualClock(start: TripFixtures.at(8, 0))
    let vehicle = Vehicle(id: "4317", label: "Bus 4317")
    let session: TripSession

    init() {
        let defaults = UserDefaults(suiteName: "EndAtLastStopTests-\(UUID().uuidString)")!
        session = TripSession(settings: AppSettings(defaults: defaults), tokens: InMemoryTokenStore(), store: InMemoryActiveTripStore(),
                              locations: locations, access: FakeLocationAccess(), makeAPI: { [api] _, _ in api }, now: { [clock] in clock.now })
    }

    private func startT1() async throws {
        try await session.signIn(serverURL: URL(string: "https://positions.example.org")!, email: "d@test.com", password: "pw")
        try await session.start(vehicle: vehicle, tripID: "T1")
    }

    /// Sends a fix there and waits until the session has judged it.
    private func drive(to lat: Double) async {
        locations.emitFix(lat: lat, lon: -122.3300, at: clock.now)
        #expect(await eventually { session.latest?.fix.latitude == lat })
    }

    private func driveToTheLastStop() async throws {
        try await startT1()
        await drive(to: 47.6045)
        await drive(to: 47.6090)
    }

    @Test func asksOnceTheVehicleIsAtTheLastStop() async throws {
        try await startT1()
        #expect(!session.asksToEnd)
        await drive(to: 47.6045)
        #expect(!session.asksToEnd)
        await drive(to: 47.6090)
        #expect(session.asksToEnd)
        await drive(to: 47.6130)
        #expect(session.asksToEnd, "driven on to the depot")
    }

    @Test func keepGoingIsForTheRestOfTheTrip() async throws {
        try await driveToTheLastStop()
        session.keepGoing()
        #expect(!session.asksToEnd)
        await drive(to: 47.6085)
        #expect(!session.asksToEnd)

        try await session.end()
        try await session.start(vehicle: vehicle, tripID: "T1")
        await drive(to: 47.6045)
        #expect(!session.asksToEnd, "a new trip has its own last stop to come to")
        await drive(to: 47.6090)
        #expect(session.asksToEnd)
    }

    /// Core Location's stream ended, and Resume on the problem line opened a
    /// new one: the trip has still come to its last stop.
    @Test func stillAsksAfterTheStreamIsResumed() async throws {
        try await driveToTheLastStop()
        locations.finish()
        #expect(await eventually { session.reporting == .locationLost })
        #expect(session.asksToEnd)
        session.resume()
        #expect(session.asksToEnd)
    }

    @Test func anEndOnItsWayIsNotAskedForAgainAndAFailedOneIs() async throws {
        try await driveToTheLastStop()
        api.endError = APIError.transport("offline")
        api.endDelay = .milliseconds(50)
        let ending = Task { try await session.end() }
        #expect(await eventually { session.phase.isEnding })
        #expect(!session.asksToEnd)
        await #expect(throws: APIError.transport("offline")) { try await ending.value }
        #expect(session.asksToEnd)
    }
}
