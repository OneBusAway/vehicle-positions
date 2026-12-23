import Foundation
import Testing
@testable import VehicleTracker

/// Real `UserDefaults` suites, so a relaunch is a second choice reading the
/// same store, with the sign-in read back from it as the app does.
@Suite struct OccupancyChoiceTests {
    func withDefaults(_ body: (UserDefaults) throws -> Void) rethrows {
        let name = "OccupancyChoiceTests-\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: name)!
        defer { defaults.removePersistentDomain(forName: name) }
        try body(defaults)
    }

    @Test func aTripStartsWithNone() {
        withDefaults { defaults in
            let choice = OccupancyChoice(defaults: defaults, settings: .signedIn(defaults))
            #expect(choice.occupancy(tripID: "T1", serviceDate: "20260902") == nil)
        }
    }

    @Test func aTapSetsItAndAnotherChangesIt() {
        withDefaults { defaults in
            let choice = OccupancyChoice(defaults: defaults, settings: .signedIn(defaults))
            choice.choose(.fewSeatsAvailable, tripID: "T1", serviceDate: "20260902")
            #expect(choice.occupancy(tripID: "T1", serviceDate: "20260902") == .fewSeatsAvailable)
            choice.choose(.full, tripID: "T1", serviceDate: "20260902")
            #expect(choice.occupancy(tripID: "T1", serviceDate: "20260902") == .full)
        }
    }

    @Test func tappingTheSelectedOneClearsIt() {
        withDefaults { defaults in
            let settings = AppSettings.signedIn(defaults)
            let choice = OccupancyChoice(defaults: defaults, settings: settings)
            choice.choose(.standingRoomOnly, tripID: "T1", serviceDate: "20260902")
            choice.choose(.standingRoomOnly, tripID: "T1", serviceDate: "20260902")
            #expect(choice.occupancy(tripID: "T1", serviceDate: "20260902") == nil)
            #expect(OccupancyChoice(defaults: defaults, settings: settings).occupancy(tripID: "T1", serviceDate: "20260902") == nil,
                    "cleared in the store too, so a relaunch does not bring it back")
        }
    }

    @Test func aNewTripStartsWithNone() {
        withDefaults { defaults in
            let choice = OccupancyChoice(defaults: defaults, settings: .signedIn(defaults))
            choice.choose(.full, tripID: "T1", serviceDate: "20260902")
            #expect(choice.occupancy(tripID: "T2", serviceDate: "20260902") == nil)
            #expect(choice.occupancy(tripID: "T1", serviceDate: "20260903") == nil, "the same trip id on another day is another trip")
        }
    }

    /// A frequencies.txt trip has one id for every run of the day, so a full
    /// vehicle's choice must not go out with the next, empty one.
    @Test func theNextRunOfTheSameTripStartsWithNone() async throws {
        let api = FakeTrackerAPI()
        try await withSession(api) { defaults, session in
            let choice = OccupancyChoice(defaults: defaults, session: session)
            try await session.start(vehicle: Vehicle(id: "bus-1", label: "Bus 1"), tripID: "T1")
            choice.choose(.full, tripID: "T1", serviceDate: "20260902")
            #expect(choice.occupancy(tripID: "T1", serviceDate: "20260902") == .full)

            try await session.end()
            api.startedID += 1
            try await session.start(vehicle: Vehicle(id: "bus-1", label: "Bus 1"), tripID: "T1")

            #expect(choice.occupancy(tripID: "T1", serviceDate: "20260902") == nil)
        }
    }

    /// The build before kept no server number, so its choice can't be told
    /// from an earlier run's.
    @Test func aChoiceSavedWithoutTheServersTripIsNotTakenUp() async throws {
        struct Unnumbered: Codable {
            var ownerKey: String
            var tripID: String
            var serviceDate: String
            var occupancy: Occupancy
        }
        try await withSession(FakeTrackerAPI()) { defaults, session in
            let owner = try #require(OfflineFixQueue.Owner(server: session.settings.serverURLString, email: session.settings.email))
            defaults.set(try JSONCoding.encoder.encode(Unnumbered(ownerKey: owner.key, tripID: "T1", serviceDate: "20260902", occupancy: .full)),
                         forKey: OccupancyChoice.key)
            try await session.start(vehicle: Vehicle(id: "bus-1", label: "Bus 1"), tripID: "T1")

            #expect(OccupancyChoice(defaults: defaults, session: session).occupancy(tripID: "T1", serviceDate: "20260902") == nil)
        }
    }

    /// Runs `body` with a driver signed in to `api`.
    private func withSession(_ api: FakeTrackerAPI, _ body: (UserDefaults, TripSession) async throws -> Void) async throws {
        let name = "OccupancyChoiceTests-\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: name))
        defer { defaults.removePersistentDomain(forName: name) }
        let session = TripSession(settings: AppSettings(defaults: defaults), tokens: InMemoryTokenStore(), store: InMemoryActiveTripStore(),
                                  locations: FakeLocationSource(), access: FakeLocationAccess(), makeAPI: { _, _ in api })
        try await session.signIn(serverURL: URL(string: "https://transit.example.org")!, email: "ana@example.org", password: "pw")
        try await body(defaults, session)
    }

    @Test func theSameDriverOnTheSameServerHasItAfterARelaunch() {
        withDefaults { defaults in
            OccupancyChoice(defaults: defaults, settings: .signedIn(defaults)).choose(.full, tripID: "T1", serviceDate: "20260902")
            let relaunched = OccupancyChoice(defaults: defaults, settings: AppSettings(defaults: defaults))
            #expect(relaunched.occupancy(tripID: "T1", serviceDate: "20260902") == .full)
        }
    }

    /// Phones are handed on between shifts: the next driver starting the same
    /// trip that day must not send the last one's choice.
    @Test func anotherDriverOnTheSameServerStartsWithNone() {
        withDefaults { defaults in
            let settings = AppSettings.signedIn(defaults)
            let choice = OccupancyChoice(defaults: defaults, settings: settings)
            choice.choose(.full, tripID: "T1", serviceDate: "20260902")
            settings.email = "ben@example.org"
            #expect(choice.occupancy(tripID: "T1", serviceDate: "20260902") == nil)
            let relaunched = OccupancyChoice(defaults: defaults, settings: AppSettings(defaults: defaults))
            #expect(relaunched.occupancy(tripID: "T1", serviceDate: "20260902") == nil, "nor after a relaunch")
        }
    }

    /// Trip ids are the agency's, so another server can have one of the same
    /// name on the same day.
    @Test func theSameDriverOnAnotherServerStartsWithNone() {
        withDefaults { defaults in
            let settings = AppSettings.signedIn(defaults)
            let choice = OccupancyChoice(defaults: defaults, settings: settings)
            choice.choose(.full, tripID: "T1", serviceDate: "20260902")
            settings.serverURLString = "https://other-agency.example.org"
            #expect(choice.occupancy(tripID: "T1", serviceDate: "20260902") == nil)
            let relaunched = OccupancyChoice(defaults: defaults, settings: AppSettings(defaults: defaults))
            #expect(relaunched.occupancy(tripID: "T1", serviceDate: "20260902") == nil, "nor after a relaunch")
        }
    }

    /// The same driver and server as the session itself tells them apart:
    /// email case, a trailing slash or a written-out port don't make another.
    @Test func theSameDriverAndServerWrittenDifferentlyStillHaveIt() {
        withDefaults { defaults in
            let settings = AppSettings.signedIn(defaults)
            let choice = OccupancyChoice(defaults: defaults, settings: settings)
            choice.choose(.full, tripID: "T1", serviceDate: "20260902")
            settings.email = "Ana@Example.org"
            settings.serverURLString = "https://transit.example.org:443/"
            #expect(choice.occupancy(tripID: "T1", serviceDate: "20260902") == .full)
        }
    }

    /// A choice saved by the build before this one says nothing of who made
    /// it, so it is not taken up by whoever is signed in now.
    @Test func aChoiceSavedWithoutItsDriverIsNotTakenUp() throws {
        struct Unowned: Codable {
            var tripID: String
            var serviceDate: String
            var occupancy: Occupancy
        }
        try withDefaults { defaults in
            let saved = try JSONCoding.encoder.encode(Unowned(tripID: "T1", serviceDate: "20260902", occupancy: .full))
            defaults.set(saved, forKey: OccupancyChoice.key)
            let choice = OccupancyChoice(defaults: defaults, settings: .signedIn(defaults))
            #expect(choice.occupancy(tripID: "T1", serviceDate: "20260902") == nil)
        }
    }

    /// A choice saved by a build with plaintext `driverEmail` is not taken up
    /// and its payload is removed from `UserDefaults`.
    @Test func aLegacyChoiceWithPlaintextEmailIsDroppedAndCleared() throws {
        try withDefaults { defaults in
            let legacy = #"{"driverEmail":"ana@example.org","serverURL":"https://transit.example.org","tripID":"T1","serviceDate":"20260902","occupancy":"FULL"}"#
            defaults.set(Data(legacy.utf8), forKey: OccupancyChoice.key)
            let choice = OccupancyChoice(defaults: defaults, settings: .signedIn(defaults))
            #expect(choice.occupancy(tripID: "T1", serviceDate: "20260902") == nil)
            #expect(defaults.data(forKey: OccupancyChoice.key) == nil)
        }
    }

    /// Neither the driver's email nor the server URL is stored in the clear in
    /// `UserDefaults`, so signing out leaves no plaintext email behind.
    @Test func theStoredChoiceKeepsNeitherEmailNorServerInTheClear() throws {
        try withDefaults { defaults in
            let settings = AppSettings.signedIn(defaults)
            let choice = OccupancyChoice(defaults: defaults, settings: settings)
            choice.choose(.full, tripID: "T1", serviceDate: "20260902")

            let stored = String(decoding: try #require(defaults.data(forKey: OccupancyChoice.key)), as: UTF8.self)
            #expect(!stored.localizedCaseInsensitiveContains("ana@example.org"))
            #expect(!stored.localizedCaseInsensitiveContains("transit.example.org"))

            settings.email = ""
            #expect(choice.occupancy(tripID: "T1", serviceDate: "20260902") == nil)
        }
    }

    @Test func settingOccupancyWhileSignedOutStoresNothing() {
        withDefaults { defaults in
            let choice = OccupancyChoice(defaults: defaults, settings: AppSettings(defaults: defaults))
            choice.set(.full, tripID: "T1", serviceDate: "20260902")
            #expect(choice.occupancy(tripID: "T1", serviceDate: "20260902") == nil)
            #expect(defaults.data(forKey: OccupancyChoice.key) == nil)
        }
    }

    /// The trip sheet and the reporter share one choice, which must go by the
    /// app's own sign-in and trip, not a copy of them read at launch.
    @Test func theSharedChoiceGoesByTheAppsSession() {
        #expect(OccupancyChoice.shared.session === AppContainer.shared.session)
    }
}

extension OccupancyChoice {
    /// One for a phone signed in as `settings` says, with no trip in hand.
    convenience init(defaults: UserDefaults, settings: AppSettings) {
        self.init(defaults: defaults, session: TripSession(
            settings: settings, tokens: InMemoryTokenStore(), store: InMemoryActiveTripStore(), locations: FakeLocationSource(),
            access: FakeLocationAccess(), makeAPI: { _, _ in FakeTrackerAPI() }))
    }
}

extension AppSettings {
    /// The settings a sign-in leaves in `defaults`.
    static func signedIn(_ defaults: UserDefaults, email: String = "ana@example.org",
                         server: String = "https://transit.example.org") -> AppSettings {
        let settings = AppSettings(defaults: defaults)
        settings.email = email
        settings.serverURLString = server
        return settings
    }
}
