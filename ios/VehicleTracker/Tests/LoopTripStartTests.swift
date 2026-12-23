import Foundation
import Testing
@testable import VehicleTracker

/// A loop ends where it starts, so at its terminal the fix alone can't say
/// whether the vehicle is about to leave or has just come back.
@Suite struct LoopTripStartTests {
    let api = FakeTrackerAPI()
    let locations = FakeLocationSource()
    let tokens = InMemoryTokenStore()
    let store = InMemoryActiveTripStore()
    let clock = ManualClock(start: TripFixtures.at(8, 58))
    let defaults = UserDefaults(suiteName: "LoopTripStartTests-\(UUID().uuidString)")!

    private func session() -> TripSession {
        TripSession(settings: AppSettings(defaults: defaults), tokens: tokens, store: store, locations: locations,
                    access: FakeLocationAccess(), makeAPI: { _, _ in api }, now: { clock.now })
    }

    /// Waiting at the terminal two minutes before the run leaves, 7 m along
    /// the leg that comes back into it.
    @Test func aTripJustStartedIsAtTheStartOfTheLoop() async throws {
        api.geometry = TripFixtures.loop
        let s = session()
        try await s.signIn(serverURL: URL(string: "https://positions.example.org")!, email: "d@test.com", password: "pw")
        try await s.start(vehicle: Vehicle(id: "bus-1", label: "Bus 1"), tripID: "L")

        locations.emitFix(lat: 47.6000, lon: -122.3299, at: clock.now, speed: 0)

        #expect(await eventually { s.latest != nil })
        let judged = try #require(s.latest)
        #expect(judged.projection.alongShape < 50)
        #expect(judged.status == .early, "two minutes early, not twenty")
    }

    /// iOS closed the app on the way round, and it came back at the terminal.
    @Test func aTripTakenUpAgainIsNotAssumedToBeAtItsStart() async throws {
        try tokens.save(StoredToken(token: "jwt", issuedAt: clock.now))
        defaults.set("https://positions.example.org", forKey: "serverURL")
        defaults.set("d@test.com", forKey: "email")
        try store.save(ActiveTrip(serverTripID: 7, vehicle: Vehicle(id: "bus-1", label: "Bus 1"), trip: TripFixtures.loop,
                                  startedAt: TripFixtures.at(9, 0), driverEmail: "d@test.com"))
        let s = session()
        s.resume()

        locations.emitFix(lat: 47.6000, lon: -122.3299, at: TripFixtures.at(9, 19))

        #expect(await eventually { s.latest != nil })
        #expect(try #require(s.latest).projection.alongShape > 1900)
    }
}
