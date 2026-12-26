import Foundation
import Testing
import VehiclePositionsKit
@testable import VehicleTracker

@Suite struct TripSessionTests {
    let api = FakeTrackerAPI()
    let locations = FakeLocationSource()
    let access = FakeLocationAccess()
    let tokens = InMemoryTokenStore()
    let store = InMemoryActiveTripStore()
    let clock = ManualClock(start: TripFixtures.at(8, 0))
    let defaults = UserDefaults(suiteName: "TripSessionTests-\(UUID().uuidString)")!

    func session() -> TripSession {
        TripSession(settings: AppSettings(defaults: defaults), tokens: tokens, store: store, locations: locations,
                    access: access, makeAPI: { _, _ in api }, now: { clock.now })
    }

    let bus = Vehicle(id: "bus-1", label: "Bus 1")
    let server = URL(string: "https://positions.example.org")!

    /// A trip with no stops: `AdherenceEvaluator(trip:)` refuses it, so
    /// nothing can be judged against it.
    var unusableTrip: TripGeometry {
        var trip = TripFixtures.t1
        trip.stops = []
        return trip
    }

    /// A session whose sign-out deadline the test fires by hand.
    func session(deadline: ManualSleep) -> TripSession {
        TripSession(settings: AppSettings(defaults: defaults), tokens: tokens, store: store, locations: locations,
                    access: access, makeAPI: { _, _ in api }, now: { clock.now }, sleep: deadline.sleep(for:))
    }

    /// What a relaunch finds: a fresh token, a known server and this driver's
    /// own trip in the store, which the session takes up as `.paused`.
    func pausedSession(trip: TripGeometry = TripFixtures.t1) throws -> (session: TripSession, active: ActiveTrip) {
        try tokens.save(StoredToken(token: "jwt", issuedAt: clock.now.addingTimeInterval(-60)))
        defaults.set("https://positions.example.org", forKey: "serverURL")
        defaults.set("d@test.com", forKey: "email")
        let active = ActiveTrip(serverTripID: 7, vehicle: bus, trip: trip,
                                startedAt: clock.now.addingTimeInterval(-600), driverEmail: "d@test.com")
        try store.save(active)
        return (session(), active)
    }

    /// Before you start asks through the same object the start checks, so
    /// the two can't disagree about what was allowed.
    @Test func theLocationAccessIsTheOneTheStartChecks() {
        #expect(session().locationAccess as? FakeLocationAccess === access)
    }

    @Test func startsSignedOutWithoutAToken() {
        #expect(session().phase == .signedOut)
    }

    /// Reinstalling after deletion leaves Keychain items without UserDefaults;
    /// launching with no saved server drops the orphaned token cleanly.
    @Test func aReinstallWithoutAServerClearsTheOrphanedToken() throws {
        try tokens.save(StoredToken(token: "old", issuedAt: clock.now.addingTimeInterval(-60),
                                    refreshToken: "refresh-old", expiresAt: clock.now.addingTimeInterval(900)))
        let s = session()
        #expect(s.phase == .signedOut)
        #expect(try tokens.load() == nil)
    }

    @Test func anExpiredTokenWithNothingToRenewItMeansSignedOut() throws {
        try tokens.save(StoredToken(token: "old", issuedAt: clock.now.addingTimeInterval(-3600),
                                    expiresAt: clock.now.addingTimeInterval(-2700)))
        defaults.set("https://positions.example.org", forKey: "serverURL")
        #expect(session().phase == .signedOut)
    }

    @Test func anExpiredTokenWithARefreshTokenSkipsLogin() throws {
        try tokens.save(StoredToken(token: "old", issuedAt: clock.now.addingTimeInterval(-3600),
                                    refreshToken: "refresh-1", expiresAt: clock.now.addingTimeInterval(-2700)))
        defaults.set("https://positions.example.org", forKey: "serverURL")
        #expect(session().phase == .idle)
    }

    @Test func freshTokenSkipsLogin() throws {
        try tokens.save(StoredToken(token: "jwt", issuedAt: clock.now.addingTimeInterval(-3600)))
        defaults.set("https://positions.example.org", forKey: "serverURL")
        #expect(session().phase == .idle)
    }

    @Test func signInStoresTheTokenAndSettings() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        #expect(s.phase == .idle)
        #expect(api.logins.count == 1)
        #expect(try tokens.load() == StoredToken(token: "jwt", issuedAt: clock.now, refreshToken: "refresh-1",
                                                 expiresAt: clock.now.addingTimeInterval(900)))
        #expect(s.settings.serverURLString == "https://positions.example.org")
        #expect(s.settings.email == "d@test.com")
        #expect(s.settings.signInServerURL == server)
    }

    @Test func signInFailureStaysSignedOut() async {
        api.loginError = APIError.status(401, message: "invalid credentials")
        let s = session()
        await #expect(throws: APIError.status(401, message: "invalid credentials")) {
            try await s.signIn(serverURL: server, email: "d@test.com", password: "bad")
        }
        #expect(s.phase == .signedOut)
    }

    /// The token and any trip belong to the server that issued them, so a
    /// relaunch and a re-login stay there after the agency names another.
    @Test func aRelaunchAndAReloginKeepTheSavedServerWhenTheAgencyNamesAnother() async throws {
        try tokens.save(StoredToken(token: "jwt", issuedAt: clock.now.addingTimeInterval(-3600)))
        defaults.set("https://positions.example.org", forKey: "serverURL")
        defaults.set([AppSettings.managedServerURLKey: "https://other.example.org"],
                     forKey: AppSettings.managedConfigurationKey)
        var servers: [URL] = []
        let s = TripSession(settings: AppSettings(defaults: defaults), tokens: tokens, store: store, locations: locations,
                            access: access, makeAPI: { url, _ in servers.append(url); return api }, now: { clock.now })
        try await s.reauthenticate(password: "pw")
        #expect(s.phase == .idle)
        #expect(servers == [server, server])
    }

    @Test func startFetchesGeometryThenStartsTheServerTrip() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")
        #expect(api.tripRequests == ["T1"])
        #expect(api.starts.count == 1)
        #expect(api.starts[0] == ("bus-1", "R1", "T1"))
        guard case .active(let active) = s.phase else { Issue.record("expected active"); return }
        #expect(active.serverTripID == 42)
        #expect(active.vehicle == bus)
        #expect(active.trip == TripFixtures.t1)
        #expect(active.serverURL == server, "the trip keeps the server it was started on")
        #expect(try store.load() == active)
        #expect(locations.handles.count == 1)
        #expect(locations.subscriptions == 1)
        #expect(s.settings.recentRouteIDs == ["R1"])
        #expect(s.settings.recentVehicleIDs == ["bus-1"])
    }

    /// The vehicle joins Recent only once the server has started a trip on it.
    @Test func startRemembersTheVehicleOnlyOnceTheServerHasStartedTheTrip() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        api.startError = APIError.status(403, message: "driver is not assigned to this vehicle")
        await #expect(throws: APIError.status(403, message: "driver is not assigned to this vehicle")) {
            try await s.start(vehicle: bus, tripID: "T1")
        }
        #expect(s.settings.recentVehicleIDs.isEmpty)

        api.startError = nil
        try await s.start(vehicle: bus, tripID: "T1")
        #expect(s.settings.recentVehicleIDs == ["bus-1"])
        #expect(AppSettings(defaults: defaults).recentVehicleIDs == ["bus-1"], "a relaunch finds it")
    }

    /// Favourites and recent vehicles belong to the phone, not the account.
    @Test func signOutKeepsTheFavoritesAndRecentVehicles() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        s.settings.toggleFavorite("4317")
        try await s.start(vehicle: bus, tripID: "T1")
        try await s.end()

        await s.signOut()
        #expect(s.phase == .signedOut)
        #expect(s.settings.favoriteVehicleIDs == ["4317"])
        #expect(s.settings.recentVehicleIDs == ["bus-1"])
    }

    /// So does the theme.
    @Test func signOutKeepsTheTheme() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        s.settings.theme = .dark

        await s.signOut()
        #expect(s.phase == .signedOut)
        #expect(s.settings.theme == .dark)
    }

    /// And what Tracking does during a trip.
    @Test func signOutKeepsTheTripSettings() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        s.settings.screenOn = .always
        s.settings.mapUp = .north
        s.settings.vibratesOnProblem = false

        await s.signOut()
        #expect(s.phase == .signedOut)
        #expect(s.settings.screenOn == .always)
        #expect(s.settings.mapUp == .north)
        #expect(!s.settings.vibratesOnProblem)
    }

    @Test func startFailureReturnsToIdle() async throws {
        api.startError = APIError.status(409, message: "driver already has an active trip")
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        await #expect(throws: APIError.status(409, message: "driver already has an active trip")) {
            try await s.start(vehicle: bus, tripID: "T1")
        }
        #expect(s.phase == .idle)
        #expect(try store.load() == nil)
        #expect(locations.handles.isEmpty)
    }

    @Test func startWithAnUnusableTripThrowsBeforeStartingTheServerTrip() async throws {
        api.geometry = unusableTrip
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        await #expect(throws: TripSessionError.unusableTrip) {
            try await s.start(vehicle: bus, tripID: "T1")
        }
        #expect(api.starts.isEmpty, "the server trip must not have been started")
        #expect(try store.load() == nil)
        #expect(s.phase == .idle)
    }

    @Test func startWhileNotIdleThrowsBusy() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")
        await #expect(throws: TripSessionError.busy) {
            try await s.start(vehicle: bus, tripID: "T1")
        }
        #expect(api.starts.count == 1)
    }

    /// The server must not hear of a trip the phone cannot report: the
    /// geometry fetch counts too, so a refused start makes no request at all,
    /// not even the end of a trip this driver ended on this phone only.
    @Test(arguments: [
        (LocationAccessState.denied, TripSessionError.locationDenied),
        (.restricted, .locationDenied),
        (.servicesOff, .locationServicesOff),
    ])
    func aRefusedLocationStopsTheStartBeforeAnyServerCall(state: LocationAccessState, refusal: TripSessionError) async throws {
        let owed = PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: server.absoluteString)
        try store.savePendingEnds([owed])
        access.state = state
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        await #expect(throws: refusal) {
            try await s.start(vehicle: bus, tripID: "T1")
        }
        #expect(api.ends.isEmpty, "the pending end must not have been sent")
        #expect(try store.loadPendingEnds() == [owed], "kept for the next start")
        #expect(api.tripRequests.isEmpty, "the geometry must not have been fetched")
        #expect(api.starts.isEmpty, "the server trip must not have been started")
        #expect(s.phase == .idle)
        #expect(try store.load() == nil)
        #expect(locations.handles.isEmpty)
        #expect(access.requests == 0, "a driver who already answered is not asked again")
        #expect(access.preciseRequests == 0)
    }

    @Test func anAllowedLocationStartsWithoutAPrompt() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")
        #expect(access.requests == 0)
        #expect(access.preciseRequests == 0)
        #expect(api.starts.count == 1)
    }

    @Test func aDriverNotAskedYetIsAskedOnceAndTheStartGoesAhead() async throws {
        access.state = .notDetermined
        access.requestAnswer = .allowed
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")
        #expect(access.requests == 1)
        #expect(access.preciseRequests == 0)
        #expect(api.starts.count == 1)
        if case .active = s.phase {} else { Issue.record("expected active") }
    }

    @Test func refusingThePromptStopsTheStartBeforeAnyServerCall() async throws {
        let owed = PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: server.absoluteString)
        try store.savePendingEnds([owed])
        access.state = .notDetermined
        access.requestAnswer = .denied
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        await #expect(throws: TripSessionError.locationDenied) {
            try await s.start(vehicle: bus, tripID: "T1")
        }
        #expect(access.requests == 1)
        #expect(api.ends.isEmpty)
        #expect(try store.loadPendingEnds() == [owed])
        #expect(api.tripRequests.isEmpty)
        #expect(api.starts.isEmpty)
        #expect(s.phase == .idle)
    }

    /// The prompt's wait ran out with the driver still not asked, as on a
    /// start from the car with the phone app in the background. Nothing is
    /// off in Settings, so the refusal must not say it is.
    @Test func aPromptThatTimedOutRefusesAsNotAskedNotDenied() async throws {
        let owed = PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: server.absoluteString)
        try store.savePendingEnds([owed])
        access.state = .notDetermined
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        await #expect(throws: TripSessionError.locationNotAsked) {
            try await s.start(vehicle: bus, tripID: "T1")
        }
        #expect(access.requests == 1)
        #expect(api.ends.isEmpty)
        #expect(try store.loadPendingEnds() == [owed])
        #expect(api.tripRequests.isEmpty)
        #expect(api.starts.isEmpty)
        #expect(s.phase == .idle)
    }

    @Test func approximateLocationAsksOnceForPreciseAndTheStartGoesAhead() async throws {
        access.state = .approximateOnly
        access.preciseAnswer = .allowed
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")
        #expect(access.preciseRequests == 1)
        #expect(access.requests == 0)
        #expect(api.starts.count == 1)
    }

    @Test func keepingApproximateLocationStopsTheStartBeforeAnyServerCall() async throws {
        let owed = PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: server.absoluteString)
        try store.savePendingEnds([owed])
        access.state = .approximateOnly
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        await #expect(throws: TripSessionError.preciseLocationOff) {
            try await s.start(vehicle: bus, tripID: "T1")
        }
        #expect(access.preciseRequests == 1)
        #expect(api.ends.isEmpty)
        #expect(try store.loadPendingEnds() == [owed])
        #expect(api.tripRequests.isEmpty)
        #expect(api.starts.isEmpty)
        #expect(s.phase == .idle)
    }

    /// The first prompt has its own Precise switch; a driver who turns it off
    /// there is asked for precise location once before the start is refused.
    @Test func allowingWithoutPreciseAtThePromptAsksForPreciseOnce() async throws {
        access.state = .notDetermined
        access.requestAnswer = .approximateOnly
        access.preciseAnswer = .allowed
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")
        #expect(access.requests == 1)
        #expect(access.preciseRequests == 1)
        #expect(api.starts.count == 1)
    }

    @Test func theSessionStaysStartingWhileThePromptIsUp() async throws {
        access.state = .notDetermined
        access.requestAnswer = .allowed
        access.holdsRequest = true
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")

        let starting = Task { try await s.start(vehicle: bus, tripID: "T1") }
        #expect(await eventually { access.isHoldingRequest }, "expected the prompt to be up")
        #expect(s.phase == .starting, "the run lists stay disabled while the driver decides")
        await #expect(throws: TripSessionError.busy) {
            try await s.start(vehicle: bus, tripID: "T1")
        }
        #expect(api.tripRequests.isEmpty)

        access.answer()
        try await starting.value
        #expect(access.requests == 1)
        #expect(api.starts.count == 1)
    }

    @Test func resumeWithAnUnusableStoredTripClearsIt() throws {
        let (s, stuck) = try pausedSession(trip: unusableTrip)
        #expect(s.phase == .paused(stuck))

        s.resume()
        #expect(s.phase == .idle)
        #expect(try store.load() == nil)
        #expect(locations.handles.isEmpty)
    }

    @Test func fixesDriveAdherenceAndThrottledReports() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")

        locations.emitFix(lat: 47.6045, lon: -122.3300, at: TripFixtures.at(8, 5))
        #expect(await eventually { s.latest != nil })
        #expect(s.latest?.status == .onTime)
        #expect(await eventually { s.fixesSent == 1 })
        #expect(s.reporting == .connected)
        #expect(api.posted.count == 1)
        #expect(api.posted[0].tripID == "T1")
        #expect(api.posted[0].vehicleID == "bus-1")

        clock.advance(2)
        locations.emitFix(lat: 47.6050, lon: -122.3300, at: TripFixtures.at(8, 5, 2))
        // The second fix has been handled once the map shows it; one more
        // turn is all a send it had started would need to record itself.
        #expect(await eventually { s.latest?.fix.latitude == 47.6050 })
        await Task.yield()
        #expect(api.posted.count == 1, "a fix 2 s later updates the map but is not sent")

        clock.advance(4)
        locations.emitFix(lat: 47.6055, lon: -122.3300, at: TripFixtures.at(8, 5, 6))
        #expect(await eventually { api.posted.count == 2 })
        #expect(s.reporting == .connected)
        #expect(s.fixesSent == 2)
    }

    /// P44: Resume carries the sent count on from before the relaunch.
    @Test func theSentCountCarriesOnAfterARelaunch() async throws {
        let (s, active) = try pausedSession()
        try store.saveSent(142, for: active.serverTripID)
        s.resume()
        #expect(s.fixesSent == 142)
        locations.emitFix(lat: 47.6045, lon: -122.3300, at: TripFixtures.at(8, 5))
        #expect(await eventually { s.fixesSent == 143 })
        #expect(store.loadSent(for: active.serverTripID) == 143)
    }

    @Test func aFreshTripCountsFromZeroKeepsEachReportAndDropsTheCountWhenItEnds() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        // A count kept for an earlier trip is not this one's.
        try store.saveSent(99, for: api.startedID - 1)
        try await s.start(vehicle: bus, tripID: "T1")
        #expect(s.fixesSent == 0)
        locations.emitFix(lat: 47.6045, lon: -122.3300, at: TripFixtures.at(8, 5))
        #expect(await eventually { s.fixesSent == 1 })
        #expect(store.loadSent(for: api.startedID) == 1)
        clock.advance(6)
        locations.emitFix(lat: 47.6050, lon: -122.3300, at: TripFixtures.at(8, 5, 6))
        #expect(await eventually { s.fixesSent == 2 })
        #expect(store.loadSent(for: api.startedID) == 2)

        try await s.end()
        #expect(store.loadSent(for: api.startedID) == 0)
    }

    @Test func anOffRouteFixKeepsTheLastOnRouteHint() async throws {
        // The evaluator already ignores an off-route `previous`
        // (`offRoutePreviousDoesNotHint`). What this pins is what the session
        // hands it: storing the off-route judgement as the hint would erase the
        // one before it, and on a loop the next fix would then snap to the wrong
        // pass. A straight shape cannot show this, so the trip is the loop, whose
        // shared start/end point is told apart by the hint alone.
        api.geometry = TripFixtures.loop
        let shapeLength = AdherenceEvaluator(trip: TripFixtures.loop)!.shape.length
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "L")

        locations.emitFix(lat: 47.6001, lon: -122.3292, at: TripFixtures.at(9, 15))
        #expect(await eventually { s.latest != nil })
        #expect(s.latest?.isOnRoute == true)

        // A detour 112 m west of the first leg. Off route, and its own
        // projection is back on the first pass: the position the next fix must
        // not be judged against.
        clock.advance(120)
        locations.emitFix(lat: 47.6040, lon: -122.3315, at: TripFixtures.at(9, 17))
        #expect(await eventually { s.latest?.isOnRoute == false })
        #expect(s.latest?.projection.alongShape ?? 0 < 600)

        clock.advance(180)
        locations.emitFix(lat: 47.6000, lon: -122.3300, at: TripFixtures.at(9, 20))
        #expect(await eventually { s.latest?.fix.timestamp == TripFixtures.at(9, 20) })
        #expect(s.latest?.projection.alongShape ?? 0 > shapeLength - 60,
                "the hint from before the detour still picks the last pass")
        // On the first pass the bus would read 20 minutes late for the rest of
        // the trip.
        #expect(s.latest?.status == .onTime)
    }

    @Test func reportingStatusReflectsProblems() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")

        api.postError = APIError.transport("offline")
        locations.emitFix(lat: 47.6045, lon: -122.3300, at: TripFixtures.at(8, 5))
        #expect(await eventually { s.reporting == .noNetwork })

        locations.emit(LocationSample(fix: nil, diagnostic: .locationUnavailable))
        #expect(await eventually { s.reporting == .noGPS })

        locations.emit(LocationSample(fix: nil, diagnostic: .insufficientlyInUse))
        #expect(await eventually { s.reporting == .needsForeground })

        clock.advance(5)
        api.postError = APIError.status(401, message: "invalid token")
        locations.emitFix(lat: 47.6046, lon: -122.3300, at: TripFixtures.at(8, 5, 5))
        #expect(await eventually { s.reporting == .authExpired })
        if case .active = s.phase {} else { Issue.record("a 401 keeps the trip running") }

        api.postError = nil
        try await s.reauthenticate(password: "pw")
        #expect(api.logins.count == 2)
        #expect(s.reporting == .connected, "reauthenticating clears the auth problem at once, before the next fix")
        clock.advance(5)
        locations.emitFix(lat: 47.6047, lon: -122.3300, at: TripFixtures.at(8, 5, 10))
        #expect(await eventually { s.fixesSent == 1 })
        #expect(s.reporting == .connected)
    }

    @Test func endStopsEverything() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")
        locations.emitFix(lat: 47.6045, lon: -122.3300, at: TripFixtures.at(8, 5))
        #expect(await eventually { s.latest != nil })

        locations.emit(LocationSample(fix: nil, diagnostic: .locationUnavailable))
        #expect(await eventually { s.reporting == .noGPS })

        try await s.end()
        #expect(api.ends == [42])
        #expect(s.phase == .idle)
        #expect(s.latest == nil)
        #expect(try store.load() == nil)
        #expect(locations.handles[0].invalidated)
        #expect(s.reporting == .connected)
    }

    @Test func endFailureKeepsTheTripUntilEndedLocally() async throws {
        api.endError = APIError.transport("offline")
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")
        await #expect(throws: APIError.transport("offline")) { try await s.end() }
        if case .active = s.phase {} else { Issue.record("a failed end keeps the trip active") }
        #expect(!locations.handles[0].invalidated)

        s.endLocally()
        #expect(s.phase == .idle)
        #expect(try store.load() == nil)
        #expect(locations.handles[0].invalidated)
    }

    /// Resume's End trip: a failed end leaves the trip as it was, paused, so
    /// the screen stays on Resume with the banner.
    @Test func aFailedEndOfAPausedTripLeavesItPaused() async throws {
        api.endError = APIError.transport("offline")
        let (s, active) = try pausedSession()
        await #expect(throws: APIError.transport("offline")) { try await s.end() }
        #expect(s.phase == .paused(active))
        #expect(try store.load() == active)
    }

    @Test func endIsNotReentrant() async throws {
        api.endDelay = .milliseconds(50)
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")

        let firstEnd = Task { try await s.end() }
        // Wait for the first call to move the phase to `.ending` before a
        // second one is attempted, so its early-return guard is exercised.
        #expect(await eventually { s.phase.isEnding },
                "expected .ending while the request is in flight")
        try await s.end()
        try await firstEnd.value

        #expect(api.ends.count == 1)
        #expect(s.phase == .idle)
    }

    @Test func endLocallyDuringAFailingEndWins() async throws {
        api.endError = APIError.transport("offline")
        api.endDelay = .milliseconds(50)
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")

        let ending = Task { try await s.end() }
        #expect(await eventually { s.phase.isEnding },
                "expected .ending while the request is in flight")
        s.endLocally()

        await #expect(throws: APIError.transport("offline")) { try await ending.value }
        #expect(s.phase == .idle, "endLocally wins: the failed end's restore is skipped because the phase already moved on")
        #expect(try store.load() == nil)
    }

    /// A successful `end()` must tear down the trip it was given, not
    /// whatever happens to be running by the time the server answers.
    @Test func aSucceedingEndDoesNotTearDownATripStartedSince() async throws {
        api.endDelay = .milliseconds(50)
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")

        let ending = Task { try await s.end() }
        #expect(await eventually { s.phase.isEnding },
                "expected .ending while the request is in flight")
        s.endLocally()
        api.startedID = 43
        try await s.start(vehicle: bus, tripID: "T1")

        try await ending.value
        if case .active(let current) = s.phase {
            #expect(current.serverTripID == 43, "the newer trip is left running")
        } else {
            Issue.record("the trip started while the end was in flight must still be active")
        }
        #expect(try store.load()?.serverTripID == 43, "the newer trip's record survives the older end")
        // The second is the End locally's own end, sent before the new start.
        #expect(api.ends == [42, 42], "only the trip the call was given was ended on the server")
    }

    /// A stream that dies while the trip is being ended, whose end then fails,
    /// must still read as lost once the phase is restored.
    @Test func aStreamLostDuringAFailingEndIsStillReported() async throws {
        api.endError = APIError.transport("offline")
        api.endDelay = .milliseconds(50)
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")

        let ending = Task { try await s.end() }
        #expect(await eventually { s.phase.isEnding },
                "expected .ending while the request is in flight")
        locations.finish(throwing: APIError.transport("dropped"))

        await #expect(throws: APIError.transport("offline")) { try await ending.value }
        if case .active = s.phase {} else { Issue.record("a failed end restores the active trip") }
        #expect(await eventually { s.reporting == .locationLost })
    }

    @Test func streamFailureIsReportedAndResumable() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")
        locations.emitFix(lat: 47.6045, lon: -122.3300, at: TripFixtures.at(8, 5))
        #expect(await eventually { s.latest != nil })

        locations.finish(throwing: APIError.transport("dropped"))
        #expect(await eventually { s.reporting == .locationLost })
        if case .active = s.phase {} else { Issue.record("a lost stream keeps the trip active") }

        s.resume()
        #expect(locations.handles.count == 2, "resuming after a lost stream re-subscribes without ending the trip")
        #expect(locations.handles[0].invalidated, "the superseded background session is released, not leaked")
        #expect(!locations.handles[1].invalidated)
        #expect(api.starts.count == 1, "resuming after a lost stream makes no server call")
        #expect(await eventually { s.reporting == .connected })

        locations.emitFix(lat: 47.6050, lon: -122.3300, at: TripFixtures.at(8, 5, 5))
        #expect(await eventually { api.posted.count == 1 })
    }

    /// A 404 means the server has no open trip under that id: an earlier end
    /// got through and only its reply was lost, or a dispatcher ended it.
    @Test func endTreatsA404AsAlreadyEnded() async throws {
        api.endError = APIError.status(404, message: "active trip not found")
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")

        try await s.end()
        #expect(api.ends == [42])
        #expect(s.phase == .idle)
        #expect(try store.load() == nil)
        #expect(locations.handles[0].invalidated)
    }

    /// Only a 404 means the trip is already ended; any other status is a
    /// failure the driver has to see, so a new server error is not mistaken
    /// for success.
    @Test func endTreatsOtherStatusesAsFailures() async throws {
        api.endError = APIError.status(500, message: "")
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")

        await #expect(throws: APIError.status(500, message: "")) { try await s.end() }
        if case .active = s.phase {} else { Issue.record("a failed end keeps the trip active") }
        #expect(try store.load() != nil)
        #expect(!locations.handles[0].invalidated)
    }

    /// A 401 when ending an active trip restores `.active` with `.authExpired`
    /// so the driver sees the expired-session prompt while tracking goes on.
    @Test func a401EndingAnActiveTripMarksAuthExpiredAndKeepsTripActive() async throws {
        api.endError = APIError.status(401, message: "invalid token")
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")

        await #expect(throws: APIError.status(401, message: "invalid token")) { try await s.end() }
        if case .active = s.phase {} else { Issue.record("a 401 end keeps the trip active") }
        #expect(s.reporting == .authExpired)
        #expect(s.handleIfUnauthorized(APIError.status(401, message: "invalid token")))
        if case .active = s.phase {} else { Issue.record("handling the 401 keeps the active trip running for reauthentication") }
        #expect(try store.load() != nil)
        #expect(!locations.handles[0].invalidated)
    }

    /// The pending end belongs to the driver who started the trip, not to
    /// whoever is signed in when it is ended locally: only the starter's next
    /// start may send it.
    @Test func endLocallyRemembersTheEndForTheDriverWhoStartedTheTrip() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "a@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")
        s.settings.email = "b@test.com"

        s.endLocally()
        #expect(try store.loadPendingEnds() == [PendingTripEnd(serverTripID: 42, driverEmail: "a@test.com", serverURL: server.absoluteString,
                                                               endedAt: clock.now)])
        #expect(try store.load() == nil)
        #expect(s.phase == .idle)
        #expect(api.ends.isEmpty, "ending locally does not call the server")
    }

    /// Ending a trip cancels any in-flight location send so that if another
    /// driver signs in before that old request unwinds, the stopped reporter
    /// neither keeps fixes in the new driver's queue nor uploads through the
    /// old session's API client.
    @Test func endingATripStopsInFlightLocationSendBeforeAnotherDriverSignsIn() async throws {
        let directory = URL.temporaryDirectory.appending(path: "Application Support \(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: directory) }
        let settings = AppSettings(defaults: defaults)
        let queue = OfflineFixQueue(directory: directory)
        let ana = try #require(OfflineFixQueue.Owner(server: server.absoluteString, email: "a@test.com"))
        let ben = try #require(OfflineFixQueue.Owner(server: server.absoluteString, email: "b@test.com"))
        let history = HistoryUploader(queue: queue, settings: settings, now: { clock.now },
                                      backgroundTasks: FakeBackgroundTaskScheduler())
        let apiA = FakeTrackerAPI()
        let apiB = FakeTrackerAPI()
        var currentAPI = apiA
        let s = TripSession(settings: settings, tokens: tokens, store: store, locations: locations, access: access,
                            history: history, makeAPI: { _, _ in currentAPI }, now: { clock.now })

        try await s.signIn(serverURL: server, email: "a@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")

        var continuation: CheckedContinuation<Void, Never>?
        var wasCancelled = false
        apiA.whilePosting = {
            await withCheckedContinuation { continuation = $0 }
            wasCancelled = Task.isCancelled
        }
        apiA.postError = APIError.transport("offline")
        locations.emitFix(lat: 47.6045, lon: -122.3300, at: TripFixtures.at(8, 5))
        #expect(await eventually { continuation != nil })

        s.endLocally()
        await s.signOut()
        currentAPI = apiB
        try await s.signIn(serverURL: server, email: "b@test.com", password: "pw")

        continuation?.resume()
        #expect(await eventually { apiA.posted.count == 1 })
        await Task.yield()

        #expect(wasCancelled)
        #expect(try await queue.oldest(10, for: ana).isEmpty)
        #expect(try await queue.oldest(10, for: ben).isEmpty)
        #expect(apiA.historyUploads.isEmpty)
    }

    /// A report that was already out when the new token was saved belongs to
    /// the old one, so its 401 does not expire the new sign-in.
    @Test func aLate401FromBeforeASignInDoesNotExpireTheNewToken() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")

        var continuation: CheckedContinuation<Void, Never>?
        api.whilePosting = { await withCheckedContinuation { continuation = $0 } }
        api.postError = APIError.status(401, message: "expired")
        locations.emitFix(lat: 47.6045, lon: -122.3300, at: TripFixtures.at(8, 5))
        #expect(await eventually { continuation != nil })

        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        api.whilePosting = nil
        continuation?.resume()
        #expect(await eventually { api.posted.count == 1 })
        for _ in 0..<20 { await Task.yield() }

        #expect(s.reporting != .authExpired)
    }

    /// The server still has the trip open and would refuse the start with
    /// 409, so its end goes first.
    @Test func theNextStartSendsTheRememberedEndFirst() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")
        s.endLocally()

        api.startedID = 43
        try await s.start(vehicle: bus, tripID: "T1")
        #expect(api.calls == ["trip T1", "start T1", "end 42", "trip T1", "start T1"])
        #expect(try store.loadPendingEnds().isEmpty)
        #expect(s.activeTrip?.serverTripID == 43)
    }

    /// A 404 means the server has no open trip under that id, which is what
    /// the end was for.
    @Test func aPendingEndAnswered404CountsAsSent() async throws {
        try store.savePendingEnds([PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: server.absoluteString)])
        api.endError = APIError.status(404, message: "active trip not found")
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")

        try await s.start(vehicle: bus, tripID: "T1")
        #expect(api.ends == [7])
        #expect(try store.loadPendingEnds().isEmpty)
        #expect(api.starts.count == 1)
        #expect(s.activeTrip?.serverTripID == 42)
    }

    /// The server would refuse the start while the old trip is open, so it
    /// is not asked for anything else: no trip fetched, no trip started.
    @Test(arguments: [APIError.transport("offline"), APIError.status(500, message: "")])
    func aPendingEndThatCannotBeSentRefusesTheStart(_ failure: APIError) async throws {
        let owed = PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: server.absoluteString)
        try store.savePendingEnds([owed])
        api.endError = failure
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")

        await #expect(throws: TripSessionError.previousTripNotEnded) {
            try await s.start(vehicle: bus, tripID: "T1")
        }
        #expect(api.ends == [7])
        #expect(api.tripRequests.isEmpty)
        #expect(api.starts.isEmpty)
        #expect(try store.loadPendingEnds() == [owed], "kept for the next start")
        #expect(s.phase == .idle)
    }

    /// A 401 the refresh could not fix means the sign-in is over, so the start
    /// fails with the 401 itself, which the phone and CarPlay both answer by
    /// signing out. The end waits for this driver's next sign-in.
    @Test func aPendingEndRefused401SendsTheDriverToSignIn() async throws {
        let owed = PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: server.absoluteString)
        try store.savePendingEnds([owed])
        api.endError = APIError.status(401, message: "invalid token")
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")

        var refusal: (any Error)?
        do {
            try await s.start(vehicle: bus, tripID: "T1")
        } catch {
            refusal = error
        }
        let error = try #require(refusal)
        #expect(api.ends == [7])
        #expect(api.tripRequests.isEmpty)
        #expect(api.starts.isEmpty)
        #expect(s.handleIfUnauthorized(error))
        #expect(s.phase == .signedOut)
        #expect(try store.loadPendingEnds() == [owed], "kept for the next sign-in")
    }

    /// Another driver's open trip does not block this driver's start, and
    /// their pending end waits for their own next start. The email matches
    /// case-insensitively, as it does for a stored trip.
    @Test func onlyThisDriversPendingEndsAreSent() async throws {
        let theirs = PendingTripEnd(serverTripID: 7, driverEmail: "a@test.com", serverURL: server.absoluteString)
        try store.savePendingEnds([theirs, PendingTripEnd(serverTripID: 8, driverEmail: "B@Test.com", serverURL: server.absoluteString)])
        let s = session()
        try await s.signIn(serverURL: server, email: "b@test.com", password: "pw")

        try await s.start(vehicle: bus, tripID: "T1")
        #expect(api.ends == [8])
        #expect(try store.loadPendingEnds() == [theirs])
        #expect(s.activeTrip?.serverTripID == 42)
    }

    /// The server lists a trip ended on this phone alone only once it hears
    /// the end, so My trips' first page sends it first (#706). The next page
    /// doesn't: a pull to refresh or Try again asks for the first again.
    @Test func myTripsSendsTheEndsKeptOnThisPhoneBeforeItsFirstPage() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")
        s.endLocally()

        _ = try await s.myTrips(limit: 50, offset: 0)
        #expect(Array(api.calls.suffix(2)) == ["end 42", "trips 0"])
        #expect(try store.loadPendingEnds().isEmpty)

        try store.savePendingEnds([PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: server.absoluteString)])
        _ = try await s.myTrips(limit: 50, offset: 50)
        #expect(api.calls.last == "trips 50")
        #expect(api.ends == [42], "the next page sends nothing")
    }

    /// An end that can't be sent waits for the next start or sign-out, as
    /// before, and the list loads anyway.
    @Test func aKeptEndThatCannotBeSentStillLetsMyTripsLoad() async throws {
        let owed = PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: server.absoluteString)
        try store.savePendingEnds([owed])
        api.endError = APIError.transport("offline")
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")

        let page = try await s.myTrips(limit: 50, offset: 0)
        #expect(page.trips.isEmpty)
        #expect(api.ends == [7])
        #expect(try store.loadPendingEnds() == [owed], "kept for the next start")
    }

    /// A trip ended locally twice (its record outlived the first time, as it
    /// does if clearing it fails) is still one pending end.
    @Test func endingTheSameTripLocallyTwiceRemembersItOnce() throws {
        let (first, active) = try pausedSession()
        first.endLocally()
        try store.save(active)
        let second = session()
        #expect(second.phase == .paused(active))

        second.endLocally()
        #expect(try store.loadPendingEnds() == [PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: server.absoluteString,
                                                               endedAt: clock.now)])
    }

    /// The driver asked to stop; a disk that cannot hold the pending end does
    /// not keep them on the trip.
    @Test func endLocallyStopsEvenIfTheEndCannotBeRemembered() async throws {
        let unwritable = UnwritablePendingEndsStore()
        let s = TripSession(settings: AppSettings(defaults: defaults), tokens: tokens, store: unwritable,
                            locations: locations, access: access, makeAPI: { _, _ in api }, now: { clock.now })
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")

        s.endLocally()
        #expect(s.phase == .idle)
        #expect(try unwritable.load() == nil)
        #expect(locations.handles[0].invalidated)
    }

    /// Trip ids are numbered per server, so an end owed to another server is
    /// not sent here, where the same id could be another trip; it waits for
    /// the driver to sign in there again. A retyped address is still this
    /// server, or its end would be held back and the start refused.
    @Test func aPendingEndOwedToAnotherServerIsLeftForIt() async throws {
        let elsewhere = PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: "https://other.example.org")
        try store.savePendingEnds([elsewhere, PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com",
                                                             serverURL: "https://Positions.example.org/")])
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")

        try await s.start(vehicle: bus, tripID: "T1")
        #expect(api.ends == [7])
        #expect(try store.loadPendingEnds() == [elsewhere])
        #expect(s.activeTrip?.serverTripID == 42)
    }

    @Test func theSameTripIDOnAnotherServerIsAnotherPendingEnd() throws {
        let elsewhere = PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: "https://other.example.org")
        try store.savePendingEnds([elsewhere])
        let (s, _) = try pausedSession()

        s.endLocally()
        #expect(try store.loadPendingEnds() == [
            elsewhere, PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: server.absoluteString, endedAt: clock.now),
        ])
    }

    /// Concurrent triggers (e.g. My trips opening right before another load or
    /// sign-out) wait their turn instead of sending duplicates of the same end.
    @Test func concurrentPendingEndsSendOnceWithoutSendingDuplicates() async throws {
        let owed = PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: server.absoluteString)
        try store.savePendingEnds([owed])
        let gate = ManualSleep()
        api.whileEnding = { try await gate.sleep(for: .zero) }
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")

        let first = Task { try await s.myTrips(limit: 50, offset: 0) }
        #expect(await eventually { gate.asked.count == 1 })

        let second = Task { try await s.myTrips(limit: 50, offset: 0) }
        #expect(await eventually { s.pendingEndsWaiters.count == 1 })
        #expect(gate.asked.count == 1, "the second caller waits for the first instead of sending a duplicate")

        gate.fire()
        _ = try await first.value
        _ = try await second.value

        #expect(api.ends == [7])
        #expect(try store.loadPendingEnds().isEmpty)
    }

    /// A sign-in to another server landing while a second caller is waiting for
    /// the pending-ends turn must not let either caller send the new server's
    /// pending ends or subsequent `myTrips` requests through the old API client.
    @Test func signInToAnotherServerWhileWaitingDoesNotSendViaOldClient() async throws {
        let otherServer = URL(string: "https://other.example.org")!
        let oldAPI = FakeTrackerAPI()
        let newAPI = FakeTrackerAPI()
        let firstOwed = PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: server.absoluteString)
        let otherOwed = PendingTripEnd(serverTripID: 88, driverEmail: "d@test.com", serverURL: otherServer.absoluteString)
        try store.savePendingEnds([firstOwed, otherOwed])

        let gate = ManualSleep()
        oldAPI.whileEnding = { try await gate.sleep(for: .zero) }
        let s = TripSession(settings: AppSettings(defaults: defaults), tokens: tokens, store: store, locations: locations,
                            access: access, makeAPI: { url, _ in url == server ? oldAPI : newAPI }, now: { clock.now })
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")

        let first = Task { try await s.myTrips(limit: 50, offset: 0) }
        #expect(await eventually { gate.asked.count == 1 })

        let second = Task { try await s.myTrips(limit: 50, offset: 0) }
        #expect(await eventually { s.pendingEndsWaiters.count == 1 })

        try await s.signIn(serverURL: otherServer, email: "d@test.com", password: "pw")

        gate.fire()
        await #expect(throws: TripSessionError.notSignedIn) { _ = try await first.value }
        await #expect(throws: TripSessionError.notSignedIn) { _ = try await second.value }

        #expect(oldAPI.ends == [7])
        #expect(oldAPI.myTripsRequests.isEmpty)
        #expect(newAPI.ends.isEmpty)
        #expect(newAPI.myTripsRequests.isEmpty)
        #expect(try store.loadPendingEnds() == [otherOwed])

        _ = try await s.myTrips(limit: 50, offset: 0)
        #expect(newAPI.ends == [88])
        #expect(newAPI.myTripsRequests.count == 1)
        #expect(try store.loadPendingEnds().isEmpty)
    }

    /// If another sign-in replaces the session while `start` is waiting on its
    /// pending-ends flush, `start` aborts before fetching or starting on the
    /// stale API client.
    @Test func startSupersededBySignInAbortsBeforeCallingStaleClient() async throws {
        let otherServer = URL(string: "https://other.example.org")!
        let oldAPI = FakeTrackerAPI()
        let newAPI = FakeTrackerAPI()
        let firstOwed = PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: server.absoluteString)
        let otherOwed = PendingTripEnd(serverTripID: 88, driverEmail: "d@test.com", serverURL: otherServer.absoluteString)
        try store.savePendingEnds([firstOwed, otherOwed])

        let gate = ManualSleep()
        oldAPI.whileEnding = { try await gate.sleep(for: .zero) }
        let s = TripSession(settings: AppSettings(defaults: defaults), tokens: tokens, store: store, locations: locations,
                            access: access, makeAPI: { url, _ in url == server ? oldAPI : newAPI }, now: { clock.now })
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")

        let starting = Task { try await s.start(vehicle: bus, tripID: "T1") }
        #expect(await eventually { gate.asked.count == 1 })

        try await s.signIn(serverURL: otherServer, email: "d@test.com", password: "pw")

        gate.fire()
        await #expect(throws: TripSessionError.notSignedIn) { try await starting.value }

        #expect(oldAPI.ends == [7])
        #expect(oldAPI.tripRequests.isEmpty)
        #expect(oldAPI.starts.isEmpty)
        #expect(newAPI.ends.isEmpty)
        #expect(s.phase == .idle)
        #expect(try store.loadPendingEnds() == [otherOwed])
    }

    /// If another sign-in replaces the session while `api.startTrip` is in
    /// flight, `start` aborts before saving the old trip under the new driver
    /// or server, updating remembered selections, or starting tracking.
    @Test func startSupersededBySignInAfterStartTripAbortsWithoutTracking() async throws {
        let otherServer = URL(string: "https://other.example.org")!
        let oldAPI = FakeTrackerAPI()
        let newAPI = FakeTrackerAPI()
        let gate = ManualSleep()
        oldAPI.whileStarting = { try await gate.sleep(for: .zero) }
        let settings = AppSettings(defaults: defaults)
        let s = TripSession(settings: settings, tokens: tokens, store: store, locations: locations,
                            access: access, makeAPI: { url, _ in url == server ? oldAPI : newAPI }, now: { clock.now })
        try await s.signIn(serverURL: server, email: "first@test.com", password: "pw")

        let starting = Task { try await s.start(vehicle: bus, tripID: "T1") }
        #expect(await eventually { gate.asked.count == 1 })

        try await s.signIn(serverURL: otherServer, email: "second@test.com", password: "pw")

        gate.fire()
        await #expect(throws: TripSessionError.notSignedIn) { try await starting.value }

        #expect(s.phase == .idle)
        #expect(try store.load() == nil)
        #expect(locations.handles.isEmpty)
        #expect(settings.recentRouteIDs.isEmpty)
        #expect(settings.recentVehicleIDs.isEmpty)
        #expect(oldAPI.ends.isEmpty)
        #expect(newAPI.ends.isEmpty)
        #expect(try store.loadPendingEnds() == [
            PendingTripEnd(serverTripID: 42, driverEmail: "first@test.com", serverURL: server.absoluteString, endedAt: clock.now),
        ])
    }

    /// A sign-out whose deadline expires while another pending-end flush holds
    /// the turn aborts its wait instead of hanging past the deadline.
    @Test func cancellingAWaitingPendingEndCallerUnblocksPromptly() async throws {
        let owed = PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: server.absoluteString)
        try store.savePendingEnds([owed])
        let gate = ManualSleep()
        let deadline = ManualSleep()
        api.whileEnding = { try await gate.sleep(for: .zero) }
        let s = session(deadline: deadline)
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")

        let loading = Task { try await s.myTrips(limit: 50, offset: 0) }
        #expect(await eventually { gate.asked.count == 1 })

        let signingOut = Task { await s.signOut() }
        #expect(await eventually { deadline.asked == [.seconds(10)] })
        deadline.fire()
        await signingOut.value

        #expect(s.phase == .signedOut)
        #expect(api.logouts == 0)
        #expect(api.ends.isEmpty, "the first send is still held at the gate")

        gate.fire()
        _ = try await loading.value
        #expect(api.ends == [7])
        #expect(try store.loadPendingEnds().isEmpty)
    }

    /// A pending end written while an earlier send is in flight must not be
    /// overwritten when that send finishes and saves back to the store.
    @Test func aPendingEndAddedWhileSendingAnotherSurvives() async throws {
        let first = PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: server.absoluteString)
        let added = PendingTripEnd(serverTripID: 99, driverEmail: "d@test.com", serverURL: server.absoluteString)
        try store.savePendingEnds([first])
        let gate = ManualSleep()
        api.whileEnding = { try await gate.sleep(for: .zero) }
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")

        let loading = Task { try await s.myTrips(limit: 50, offset: 0) }
        #expect(await eventually { gate.asked.count == 1 })

        try store.savePendingEnds([first, added])
        api.whileEnding = nil
        gate.fire()
        _ = try await loading.value

        #expect(try store.loadPendingEnds() == [added])

        _ = try await s.myTrips(limit: 50, offset: 0)
        #expect(api.ends == [7, 99])
        #expect(try store.loadPendingEnds().isEmpty)
    }

    @Test func relaunchWithAStoredTripIsPausedAndResumes() async throws {
        let (s, active) = try pausedSession()
        #expect(s.phase == .paused(active))
        #expect(locations.handles.isEmpty)

        s.resume()
        #expect(s.phase == .active(active))
        #expect(api.starts.isEmpty, "resume does not start a second server trip")
        #expect(locations.handles.count == 1)

        locations.emitFix(lat: 47.6045, lon: -122.3300, at: TripFixtures.at(8, 5))
        #expect(await eventually { api.posted.count == 1 })
        #expect(api.posted[0].tripID == "T1")
        // The same TripDescriptor fields Android sends.
        #expect(api.posted[0].routeID == TripFixtures.t1.routeID)
        #expect(api.posted[0].startDate == TripFixtures.t1.serviceDate)

        try await s.end()
        #expect(api.ends == [7])
    }

    /// Spec §8: a fix the phone cannot trust is no position at all. It must
    /// not move the map and must not be reported, and the driver has to be
    /// told rather than left looking at a stale bus that reads as live.
    @Test func accuracyLimitedFreezesAdherenceAndNamesPreciseLocation() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")

        locations.emitFix(lat: 47.6045, lon: -122.3300, at: TripFixtures.at(8, 5))
        #expect(await eventually { api.posted.count == 1 })
        let good = s.latest

        clock.advance(10)
        locations.emit(LocationSample(
            fix: TripFixtures.fix(lat: 47.6060, lon: -122.3300, at: TripFixtures.at(8, 5, 10), accuracy: 400),
            diagnostic: .accuracyLimited))
        #expect(await eventually { s.reporting == .preciseLocationOff })
        #expect(s.latest == good, "the map holds the last fix it could trust")
        await Task.yield()
        #expect(api.posted.count == 1, "an accuracy-limited fix is not reported")

        clock.advance(10)
        locations.emitFix(lat: 47.6065, lon: -122.3300, at: TripFixtures.at(8, 5, 20))
        #expect(await eventually { s.fixesSent == 2 })
        #expect(s.reporting == .connected)
        #expect(s.latest?.fix.latitude == 47.6065)
    }

    /// A phone with no satellites still gets fixes, from cell towers, and
    /// Core Location names no problem with them. One coarser than the server
    /// takes is no position: not judged, not reported, and shown as No GPS
    /// until a good fix comes.
    @Test func aFixTooCoarseToUseIsNoGPSAndIsNotReported() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")

        locations.emit(LocationSample(
            fix: TripFixtures.fix(lat: 47.6045, lon: -122.3300, at: TripFixtures.at(8, 5),
                                  accuracy: TripSession.maxFixAccuracy)))
        #expect(await eventually { api.posted.count == 1 }, "a fix at the limit is used")
        #expect(s.reporting == .connected)
        let good = s.latest

        clock.advance(10)
        locations.emit(LocationSample(
            fix: TripFixtures.fix(lat: 47.6060, lon: -122.3300, at: TripFixtures.at(8, 5, 10),
                                  accuracy: TripSession.maxFixAccuracy + 0.5)))
        #expect(await eventually { s.reporting == .noGPS })
        clock.advance(10)
        locations.emit(LocationSample(
            fix: TripFixtures.fix(lat: 47.6090, lon: -122.3300, at: TripFixtures.at(8, 5, 20), accuracy: 600)))
        await Task.yield()
        #expect(s.reporting == .noGPS)
        #expect(s.latest == good, "the card holds the last fix it could trust")
        #expect(api.posted.count == 1, "a coarse fix is not reported")
        #expect(s.fixesSent == 1)

        clock.advance(10)
        locations.emitFix(lat: 47.6065, lon: -122.3300, at: TripFixtures.at(8, 5, 30))
        #expect(await eventually { s.fixesSent == 2 })
        #expect(s.reporting == .connected)
        #expect(s.latest?.fix.latitude == 47.6065)
    }

    /// A refused location is not a lost signal: the driver can turn it back on
    /// in Settings, and the banner has to say so.
    @Test func locationTurnedOffDuringATripIsNamedNotNoGPS() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")

        locations.emit(LocationSample(fix: nil, diagnostic: .authorizationDenied))
        #expect(await eventually { s.reporting == .locationDenied })

        locations.emitFix(lat: 47.6045, lon: -122.3300, at: TripFixtures.at(8, 5))
        #expect(await eventually { s.reporting == .connected }, "a good fix means access is back")
        #expect(await eventually { api.posted.count == 1 })
    }

    /// One sample can carry a fix and a problem together. The fix ends what
    /// earlier samples said was wrong, but the problem its own sample names
    /// stays (#950). The fix is still sent.
    @Test(arguments: [LocationDiagnostic.locationUnavailable, .authorizationDenied, .insufficientlyInUse])
    func aProblemThatComesWithAFixStays(_ diagnostic: LocationDiagnostic) async throws {
        let expected: TripSession.ReportingStatus = switch diagnostic {
        case .locationUnavailable: .noGPS
        case .authorizationDenied: .locationDenied
        default: .needsForeground
        }
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")

        locations.emit(LocationSample(fix: LocationFix(latitude: 47.6045, longitude: -122.3300, horizontalAccuracy: 5,
                                                       speed: 8, course: 0, timestamp: TripFixtures.at(8, 5)),
                                      diagnostic: diagnostic))
        #expect(await eventually { api.posted.count == 1 })
        #expect(await eventually { s.reporting == expected })
    }

    /// A new stream starts clean, as it does for the signal: if access is
    /// still off, that stream says so again. An ended trip shows nothing.
    @Test func resumingOrEndingClearsALocationAccessProblem() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")

        locations.emit(LocationSample(fix: nil, diagnostic: .authorizationDenied))
        #expect(await eventually { s.reporting == .locationDenied })
        locations.finish(throwing: APIError.transport("dropped"))
        #expect(await eventually { s.reporting == .locationLost })
        s.resume()
        #expect(s.reporting == .connected)

        locations.emit(LocationSample(fix: nil, diagnostic: .authorizationDenied))
        #expect(await eventually { s.reporting == .locationDenied })
        try await s.end()
        #expect(s.reporting == .connected)
    }

    /// Under signed out, most serious first: a dead stream, then the app
    /// needing the foreground, then location access, then the signal. Each
    /// step changes what the screen says, so each one is known to have been
    /// handled.
    @Test func locationAccessRanksBetweenTheForegroundAndTheSignal() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")

        locations.emit(LocationSample(fix: nil, diagnostic: .locationUnavailable))
        #expect(await eventually { s.reporting == .noGPS })

        locations.emit(LocationSample(fix: nil, diagnostic: .authorizationDenied))
        #expect(await eventually { s.reporting == .locationDenied }, "access outranks the signal")

        locations.emit(LocationSample(fix: nil, diagnostic: .insufficientlyInUse))
        #expect(await eventually { s.reporting == .needsForeground }, "the foreground outranks access")

        locations.finish(throwing: APIError.transport("dropped"))
        #expect(await eventually { s.reporting == .locationLost }, "a dead stream outranks the rest")
    }

    /// Signing in comes before Resume: a driver who is signed out and has
    /// also lost the location stream sees Sign in, and Location stopped once
    /// signed in again. Here the 401 lands after the stream has gone.
    @Test func signedOutOutranksALostStream() async throws {
        api.postError = APIError.status(401, message: "invalid token")
        api.postDelay = .milliseconds(500)
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")

        locations.emitFix(lat: 47.6045, lon: -122.3300, at: TripFixtures.at(8, 5))
        locations.finish(throwing: APIError.transport("dropped"))
        #expect(await eventually { s.reporting == .locationLost }, "the stream is gone before the server answers")
        #expect(await eventually { s.reporting == .authExpired }, "signed out outranks the lost stream")

        api.postError = nil
        try await s.reauthenticate(password: "pw")
        #expect(s.reporting == .locationLost, "signed in again, the lost stream shows with its Resume")
    }

    /// Phones are shared between shifts: a trip left in the store by the
    /// previous driver must never be taken up under the next one's account.
    /// Its end is kept for that driver's next start, which the server would
    /// otherwise refuse while the trip is open.
    @Test func aStoredTripForAnotherDriverIsDropped() async throws {
        let theirs = ActiveTrip(serverTripID: 7, vehicle: bus, trip: TripFixtures.t1,
                                startedAt: clock.now.addingTimeInterval(-600), driverEmail: "first@test.com")
        try store.save(theirs)

        let s = session()
        #expect(s.phase == .signedOut)
        try await s.signIn(serverURL: server, email: "second@test.com", password: "pw")
        #expect(s.phase == .idle, "signing in as someone else does not adopt their trip")
        #expect(try store.load() == nil, "and the record is dropped, not left to be adopted later")
        let kept = PendingTripEnd(serverTripID: 7, driverEmail: "first@test.com", serverURL: server.absoluteString, endedAt: clock.now)
        #expect(try store.loadPendingEnds() == [kept], "its end waits for the driver who started it")
        #expect(!api.calls.contains("end 7"), "not sent under this driver's sign-in")

        // A relaunch reads the same store and must make the same judgement.
        try store.save(theirs)
        let relaunched = session()
        #expect(relaunched.phase == .idle)
        #expect(try store.load() == nil)
        #expect(try store.loadPendingEnds() == [kept], "kept once")
    }

    /// `resume()` needs a server to report to. Signing out from `.paused`
    /// takes the API away while leaving the stored trip behind, so a resume
    /// afterwards has to say signed out rather than pretend to track.
    @Test func resumeWithoutAnAPIGoesToSignedOut() async throws {
        let (s, active) = try pausedSession()
        #expect(s.phase == .paused(active))
        await s.signOut()
        #expect(s.phase == .signedOut)

        s.resume()
        #expect(s.phase == .signedOut)
        #expect(locations.handles.isEmpty, "nothing was subscribed to")
    }

    /// The client reads the token from the store for every request, so the
    /// logout has to go out before the store is cleared.
    @Test func signOutLogsOutOnTheServerWhileTheTokenIsStillStored() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.loadVehicles()
        var storedDuringLogout: StoredToken?
        var phaseDuringLogout: TripSession.Phase?
        var signingOutDuringLogout = false
        api.whileLoggingOut = {
            storedDuringLogout = try? tokens.load()
            phaseDuringLogout = s.phase
            signingOutDuringLogout = s.isSigningOut
        }

        await s.signOut()
        #expect(api.logouts == 1)
        #expect(storedDuringLogout != nil, "the logout went out with the token")
        #expect(phaseDuringLogout == .idle)
        #expect(signingOutDuringLogout)
        #expect(!s.isSigningOut)
        #expect(try tokens.load() == nil)
        #expect(s.vehicles.isEmpty)
        #expect(s.phase == .signedOut)
        await #expect(throws: TripSessionError.notSignedIn) { try await s.loadVehicles() }
    }

    /// A driver handing the phone on must never be left signed in, whatever
    /// the server said.
    @Test(arguments: [
        APIError.transport("The Internet connection appears to be offline."),
        APIError.status(500, message: "internal server error"),
        APIError.status(401, message: "invalid token"),
    ])
    func aLogoutThatFailsStillSignsOut(error: APIError) async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.loadVehicles()
        api.logoutError = error

        await s.signOut()
        #expect(api.logouts == 1)
        #expect(try tokens.load() == nil)
        #expect(s.vehicles.isEmpty)
        #expect(s.phase == .signedOut)
        await #expect(throws: TripSessionError.notSignedIn) { try await s.loadVehicles() }
    }

    /// A running trip reports with this sign-in, so the driver ends the trip
    /// before signing out.
    @Test func signOutDuringATripDoesNothing() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")
        let during = s.phase
        try #require(s.activeTrip != nil)

        await s.signOut()
        #expect(api.logouts == 0)
        #expect(try tokens.load() != nil)
        #expect(s.phase == during)
    }

    /// The client has already tried a refresh, so a 401 on the pickers means
    /// the server ended the session: it is ended here without a logout.
    @Test func a401OnThePickersEndsTheSessionWithoutALogout() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")

        #expect(s.handleIfUnauthorized(APIError.status(401, message: "invalid token")))
        #expect(try tokens.load() == nil)
        #expect(s.phase == .signedOut)
        await Task.yield()
        #expect(api.logouts == 0)
    }

    /// A 401 when ending a paused trip signs the phone out without a logout,
    /// while preserving the paused trip on disk for when the driver signs back in.
    @Test func a401WhenPausedEndsTheSessionKeepingPausedTrip() async throws {
        api.endError = APIError.status(401, message: "invalid token")
        let (s, active) = try pausedSession()

        await #expect(throws: APIError.status(401, message: "invalid token")) { try await s.end() }
        #expect(s.phase == .paused(active))
        #expect(s.handleIfUnauthorized(APIError.status(401, message: "invalid token")))
        #expect(s.phase == .signedOut)
        #expect(try tokens.load() == nil)
        #expect(try store.load() == active)
        await Task.yield()
        #expect(api.logouts == 0)
    }

    /// A 401 from an in-flight `end()` after the driver ended locally and
    /// another sign-in replaced the session belongs to the earlier trip and
    /// `sessionGeneration`, so `handleEndFailure` ignores both authorization and
    /// server errors instead of tearing down the new session.
    @Test func staleEndFailureIsIgnoredAfterTripIsReplaced() async throws {
        let gate = ManualSleep()
        api.whileEnding = { try await gate.sleep(for: .zero) }
        let s = session()
        try await s.signIn(serverURL: server, email: "first@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")
        let startGeneration = s.sessionGeneration
        let active = try #require(s.activeTrip)

        let ending = Task { try await s.end() }
        #expect(await eventually { gate.asked.count == 1 })
        api.whileEnding = nil

        s.endLocally()
        await s.signOut()
        api.tokens = AuthTokens(accessToken: "jwt-2", refreshToken: "refresh-2", expiresIn: 900)
        try await s.signIn(serverURL: server, email: "second@test.com", password: "pw")
        let stale401 = APIError.status(401, message: "invalid token")
        api.endError = stale401
        gate.fire()

        await #expect(throws: stale401) { try await ending.value }
        #expect(s.handleEndFailure(stale401, generation: startGeneration, trip: active) == .ignore)
        #expect(s.handleEndFailure(APIError.status(500, message: "err"), generation: startGeneration, trip: active) == .ignore,
                "a trip already replaced no longer offers retry")
        #expect(s.phase == .idle)
        #expect(try tokens.load()?.token == "jwt-2")
        #expect(s.settings.email == "second@test.com")
    }

    /// Reauthenticating while `end()` is in flight bumps `sessionGeneration`
    /// without replacing the active trip: a stale 401 from the pre-reauth
    /// request must not re-mark reporting as expired, and both 401 and 500
    /// failures still offer `.retry` so the driver can retry ending the trip.
    @Test func reauthenticatedEndFailureOffersRetryWhileTripRemainsCurrent() async throws {
        let gate = ManualSleep()
        api.whileEnding = { try await gate.sleep(for: .zero) }
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")
        let beforeReauth = s.sessionGeneration
        let retainedTrip = try #require(s.activeTrip)

        let ending = Task { try await s.end() }
        #expect(await eventually { gate.asked.count == 1 })
        api.whileEnding = nil

        try await s.reauthenticate(password: "pw")
        #expect(s.sessionGeneration != beforeReauth)

        let stale401 = APIError.status(401, message: "invalid token")
        api.endError = stale401
        gate.fire()

        await #expect(throws: stale401) { try await ending.value }
        #expect(s.activeTrip == retainedTrip)
        #expect(s.phase == .active(retainedTrip))
        #expect(s.reporting == .connected,
                "a stale 401 from a pre-reauth end must not mark the fresh session expired")
        #expect(s.handleEndFailure(stale401, generation: beforeReauth, trip: retainedTrip) == .retry)
        #expect(s.handleEndFailure(APIError.status(500, message: "err"), generation: beforeReauth, trip: retainedTrip) == .retry)
        #expect(s.handleEndFailure(stale401, generation: s.sessionGeneration, trip: retainedTrip) == .reauthenticate)
    }

    /// The phone stays with the agency and goes to the next driver: the
    /// server stays filled in, the email does not.
    @Test func signOutForgetsTheEmailButKeepsTheServer() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")

        await s.signOut()
        #expect(s.settings.email == "")
        #expect(s.settings.signInServerURL == server)
        #expect(AppSettings(defaults: defaults).email == "", "a relaunch finds it gone too")
    }

    /// A 401 ends this driver's session, not their turn with the phone: the
    /// sign-in screen still has their email.
    @Test func a401KeepsTheEmailForSigningBackIn() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")

        s.handleIfUnauthorized(APIError.status(401, message: "invalid token"))
        #expect(s.phase == .signedOut)
        #expect(s.settings.email == "d@test.com")
    }

    /// A start from the car can come while the logout is out. It is refused:
    /// the logout is revoking the token the trip would report with.
    @Test func aStartWhileTheLogoutIsOutIsRefused() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        var startError: (any Error)?
        api.whileLoggingOut = {
            do { try await s.start(vehicle: bus, tripID: "T1") } catch { startError = error }
        }

        await s.signOut()
        #expect(startError as? TripSessionError == .notSignedIn)
        #expect(api.calls == ["logout"], "the server heard nothing of the start")
        #expect(s.phase == .signedOut)
        #expect(try tokens.load() == nil)
        #expect(s.settings.email == "")
    }

    /// The same for a paused trip resumed while the logout is out.
    @Test func aResumeWhileTheLogoutIsOutIsRefused() async throws {
        let (s, active) = try pausedSession()
        api.whileLoggingOut = { s.resume() }

        await s.signOut()
        #expect(locations.handles.isEmpty, "nothing was subscribed to")
        #expect(s.phase == .signedOut)
        #expect(try tokens.load() == nil)
        #expect(try store.load() == active)
    }

    @Test func aSecondSignOutWhileTheFirstIsOutSendsNoSecondLogout() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        var signingOutAfterTheSecond = false
        api.whileLoggingOut = {
            api.whileLoggingOut = nil
            await s.signOut()
            signingOutAfterTheSecond = s.isSigningOut
        }

        await s.signOut()
        #expect(api.logouts == 1)
        #expect(signingOutAfterTheSecond, "the second call did not end the first one's sign-out")
        #expect(s.phase == .signedOut)
    }

    /// A 401 while the logout is out ends the session on the phone and shows
    /// Sign in, so the next driver can sign in before the logout returns. That
    /// logout was the first driver's: it must not clear the second's session.
    @Test func aSignInWhileTheLogoutIsOutIsKeptWhenTheLogoutReturns() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "first@test.com", password: "pw")
        var secondSignInError: (any Error)?
        var signingOutAfterTheSecondSignIn = true
        api.whileLoggingOut = {
            s.handleIfUnauthorized(APIError.status(401, message: "invalid token"))
            api.tokens = AuthTokens(accessToken: "jwt-2", refreshToken: "refresh-2", expiresIn: 900)
            do {
                try await s.signIn(serverURL: server, email: "second@test.com", password: "pw")
            } catch {
                secondSignInError = error
            }
            signingOutAfterTheSecondSignIn = s.isSigningOut
        }

        await s.signOut()
        #expect(secondSignInError == nil)
        #expect(api.logouts == 1)
        #expect(!signingOutAfterTheSecondSignIn, "the second driver can start a trip at once")
        #expect(s.phase == .idle)
        #expect(try tokens.load()?.token == "jwt-2")
        #expect(s.settings.email == "second@test.com")
        #expect(!s.isSigningOut)
        try await s.loadVehicles()
    }

    /// The second driver can sign out too while the first logout is still
    /// out. Theirs is a new sign-out with its own logout, and the first one
    /// returning must not end it early: a start from the car would then slip
    /// through while the second logout is revoking the token.
    @Test func theFirstLogoutReturningDoesNotEndASecondDriversSignOut() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "first@test.com", password: "pw")
        let (firstReturned, release) = AsyncStream.makeStream(of: Void.self)
        var second: Task<Void, Never>?
        var secondSignInError: (any Error)?
        var secondWasOutWhenTheFirstReturned = false
        var signingOutWhenTheFirstReturned = false
        api.whileLoggingOut = {
            s.handleIfUnauthorized(APIError.status(401, message: "invalid token"))
            do {
                try await s.signIn(serverURL: server, email: "second@test.com", password: "pw")
            } catch {
                secondSignInError = error
            }
            api.whileLoggingOut = {
                secondWasOutWhenTheFirstReturned = true
                for await _ in firstReturned { break }
                signingOutWhenTheFirstReturned = s.isSigningOut
            }
            second = Task { await s.signOut() }
            // Lets the second sign-out reach its logout before the first returns.
            await Task.yield()
        }

        await s.signOut()
        #expect(secondSignInError == nil)
        #expect(secondWasOutWhenTheFirstReturned)
        release.yield(())
        await second?.value
        #expect(signingOutWhenTheFirstReturned, "the first logout's return did not end the second sign-out")
        #expect(api.logouts == 2)
        #expect(s.phase == .signedOut)
        #expect(try tokens.load() == nil)
        #expect(s.settings.email == "")
        #expect(!s.isSigningOut)
    }

    /// Sign-out is the last moment this driver's token works, so the trips
    /// they ended on this phone are ended on the server first. Another
    /// driver's end waits for that driver.
    @Test func signOutSendsThisDriversPendingEndsBeforeTheLogout() async throws {
        let theirs = PendingTripEnd(serverTripID: 8, driverEmail: "a@test.com", serverURL: server.absoluteString)
        try store.savePendingEnds([PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: server.absoluteString), theirs])
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")

        await s.signOut()
        #expect(api.calls == ["end 7", "logout"])
        #expect(try store.loadPendingEnds() == [theirs])
        #expect(s.phase == .signedOut)
        #expect(s.settings.email == "")
    }

    /// An end the server doesn't take is kept for this driver's next start,
    /// and the sign-out goes on: the logout, then the phone.
    @Test(arguments: [APIError.transport("offline"), APIError.status(500, message: "")])
    func aPendingEndThatFailsAtSignOutIsKeptAndTheSignOutGoesOn(_ failure: APIError) async throws {
        let owed = PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: server.absoluteString)
        try store.savePendingEnds([owed])
        api.endError = failure
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")

        await s.signOut()
        #expect(api.calls == ["end 7", "logout"])
        #expect(try store.loadPendingEnds() == [owed], "kept for the next start")
        #expect(s.phase == .signedOut)
        #expect(try tokens.load() == nil)
    }

    /// A sign-out sends what this driver owes this server and nothing else,
    /// as a start does: another driver's end waits for that driver, and an
    /// end owed to another server for a sign-in there.
    @Test func aSignOutSendsNoOtherDriversOrServersEnds() async throws {
        let theirs = PendingTripEnd(serverTripID: 7, driverEmail: "a@test.com", serverURL: server.absoluteString)
        let elsewhere = PendingTripEnd(serverTripID: 8, driverEmail: "d@test.com", serverURL: "https://other.example.org")
        try store.savePendingEnds([theirs, elsewhere])
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")

        await s.signOut()
        #expect(api.calls == ["logout"])
        #expect(try store.loadPendingEnds() == [theirs, elsewhere])
    }

    /// A server that takes the end and never answers holds the sign-out for
    /// `signOutWait` at most. Then the end is cancelled and no logout goes
    /// out, and the phone signs out. The end stays stored: a cancelled end
    /// wasn't sent.
    @Test(.timeLimit(.minutes(1)))
    func aServerThatDoesNotAnswerHoldsTheSignOutForTenSecondsAtMost() async throws {
        let owed = PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: server.absoluteString)
        try store.savePendingEnds([owed])
        let deadline = ManualSleep()
        let s = session(deadline: deadline)
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        var endIsOut = false
        api.whileEnding = {
            endIsOut = true
            // Throws when cancelled, as a cancelled request does.
            try await Task.sleep(for: .seconds(3600))
        }

        let signingOut = Task { await s.signOut() }
        try #require(await eventually { endIsOut })
        deadline.fire()
        try #require(await eventually { !s.isSigningOut }, "the sign-out returned")
        await signingOut.value
        #expect(deadline.asked == [.seconds(10)])
        #expect(s.phase == .signedOut)
        #expect(try tokens.load() == nil)
        #expect(s.settings.email == "")
        #expect(api.logouts == 0)
        #expect(try store.loadPendingEnds() == [owed], "a cancelled end was not sent")
    }

    /// The same limit covers the logout: the ends and the logout share it,
    /// so one that never answers is cancelled there too.
    @Test(.timeLimit(.minutes(1)))
    func aLogoutThatDoesNotAnswerIsCancelledAtTheSameDeadline() async throws {
        try store.savePendingEnds([PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: server.absoluteString)])
        let deadline = ManualSleep()
        let s = session(deadline: deadline)
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        var logoutIsOut = false
        api.whileLoggingOut = {
            logoutIsOut = true
            try await Task.sleep(for: .seconds(3600))
        }

        let signingOut = Task { await s.signOut() }
        try #require(await eventually { logoutIsOut })
        deadline.fire()
        try #require(await eventually { !s.isSigningOut }, "the sign-out returned")
        await signingOut.value
        #expect(deadline.asked == [.seconds(10)], "one limit for both")
        #expect(api.calls == ["end 7"])
        #expect(try store.loadPendingEnds().isEmpty)
        #expect(s.phase == .signedOut)
        #expect(try tokens.load() == nil)
    }

    /// A 401 during the ends shows Sign in, and the next driver can sign in
    /// before the sign-out goes on. No logout may go out then: the client
    /// sends the stored token, which is the new driver's by now, so it would
    /// end their session on the server. The first driver's session is over
    /// already; the 401 said so.
    @Test func aSignInDuringThePendingEndsIsNotLoggedOut() async throws {
        let owed = PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: server.absoluteString)
        try store.savePendingEnds([owed])
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        var secondSignInError: (any Error)?
        api.whileEnding = {
            s.handleIfUnauthorized(APIError.status(401, message: "invalid token"))
            api.tokens = AuthTokens(accessToken: "jwt-2", refreshToken: "refresh-2", expiresIn: 900)
            do {
                try await s.signIn(serverURL: server, email: "second@test.com", password: "pw")
            } catch {
                secondSignInError = error
            }
            // The end went out with the first driver's token, which is refused.
            api.endError = APIError.status(401, message: "invalid token")
        }

        await s.signOut()
        #expect(secondSignInError == nil)
        #expect(api.logouts == 0, "a logout now would have gone out with jwt-2")
        #expect(try tokens.load()?.token == "jwt-2")
        #expect(s.settings.email == "second@test.com")
        #expect(s.phase == .idle)
        #expect(!s.isSigningOut)
        #expect(try store.loadPendingEnds() == [owed])
    }

    /// The limit is not a wait: a server that answers at once signs out at
    /// once, with the real 10 s sleep behind it.
    @Test func aQuickSignOutDoesNotWaitForTheDeadline() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")

        let started = ContinuousClock.now
        await s.signOut()
        #expect(ContinuousClock.now - started < .seconds(2))
        #expect(s.phase == .signedOut)
    }

    @Test func signOutFromPausedKeepsTheStoredTripForNextSignIn() async throws {
        let (s, active) = try pausedSession()
        #expect(s.phase == .paused(active))

        await s.signOut()
        #expect(api.logouts == 1)
        #expect(s.phase == .signedOut)
        #expect(try tokens.load() == nil)
        #expect(try store.load() == active, "the stored trip survives a sign-out")

        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        #expect(s.phase == .paused(active))
    }

    // MARK: The trip's server

    let tripServer = URL(string: "https://trip.example.org")!

    func trip(on serverURL: URL?) -> ActiveTrip {
        ActiveTrip(serverTripID: 7, vehicle: bus, trip: TripFixtures.t1, startedAt: clock.now.addingTimeInterval(-600),
                   driverEmail: "d@test.com", serverURL: serverURL)
    }

    /// Reports go to the server signed in to. A trip open on another one
    /// stays paused, and Sign in again goes to the trip's server, after
    /// which Resume works.
    @Test func resumingATripOnAnotherServerSignsInToItsServerFirst() async throws {
        try tokens.save(StoredToken(token: "jwt", issuedAt: clock.now.addingTimeInterval(-60)))
        defaults.set(server.absoluteString, forKey: "serverURL")
        defaults.set("d@test.com", forKey: "email")
        let active = trip(on: tripServer)
        try store.save(active)
        var servers: [URL] = []
        let s = TripSession(settings: AppSettings(defaults: defaults), tokens: tokens, store: store, locations: locations,
                            access: access, makeAPI: { url, _ in servers.append(url); return api }, now: { clock.now })
        #expect(s.phase == .paused(active))
        #expect(s.resumeNeedsSignIn)

        s.resume()
        #expect(s.phase == .paused(active), "nothing is reported to a server the trip isn't on")
        #expect(locations.handles.isEmpty)

        try await s.reauthenticate(password: "pw")
        #expect(servers.last == tripServer)
        #expect(!s.resumeNeedsSignIn)
        s.resume()
        #expect(s.phase == .active(active))
    }

    /// The trip stays open on the old server; taken up here, its reports
    /// would come here. A refused sign-in changes nothing, and the trip is
    /// gone before the new token is saved, so the two never sit together.
    @Test func signingInToAnotherServerDropsTheTripStoredForTheOldOne() async throws {
        try store.save(trip(on: tripServer))
        let watched = TripWatchingTokenStore(trips: store)
        let s = TripSession(settings: AppSettings(defaults: defaults), tokens: watched, store: store, locations: locations,
                            access: access, makeAPI: { _, _ in api }, now: { clock.now })

        api.loginError = APIError.status(401, message: "invalid credentials")
        await #expect(throws: APIError.self) {
            try await s.signIn(serverURL: server, email: "d@test.com", password: "bad")
        }
        #expect(try store.load() == trip(on: tripServer), "a refused sign-in changes nothing")

        api.loginError = nil
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        #expect(s.phase == .idle)
        #expect(try store.load() == nil)
        #expect(watched.tripsAtSave == [nil])
    }

    /// A sign-in saves the address it went to, which may be typed another
    /// way than the trip's: still the trip's server.
    @Test func signingInToTheTripsOwnServerKeepsItHoweverItsAddressIsTyped() async throws {
        let active = trip(on: URL(string: "https://Positions.example.org/")!)
        try store.save(active)
        let s = session()

        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        #expect(s.phase == .paused(active))
        #expect(!s.resumeNeedsSignIn)
    }

    /// A trip saved by an older build has no server, and goes by the
    /// session's, as the builds before took it; with neither known, it is kept.
    @Test func anOlderBuildsTripGoesByTheSessionsServer() async throws {
        let older = trip(on: nil)
        try store.save(older)
        let first = session()
        try await first.signIn(serverURL: server, email: "d@test.com", password: "pw")
        #expect(first.phase == .paused(older), "no server known before this sign-in, so it is kept")
        #expect(!first.resumeNeedsSignIn)
        await first.signOut()

        let again = session()
        try await again.signIn(serverURL: server, email: "d@test.com", password: "pw")
        #expect(again.phase == .paused(older), "on the session's server")
        await again.signOut()

        defaults.set("https://old.example.org", forKey: "serverURL")
        let moved = session()
        try await moved.signIn(serverURL: server, email: "d@test.com", password: "pw")
        #expect(moved.phase == .idle)
        #expect(try store.load() == nil)
    }

    /// An older build's trip would go by the new server once the sign-in is
    /// saved, so a trip that can't be dropped fails the sign-in, with the
    /// banner any other failure on the phone shows.
    @Test func aTripThatCannotBeDroppedFailsTheSignInToAnotherServer() async throws {
        let older = trip(on: nil)
        let unclearable = UnclearableTripStore(older)
        defaults.set("https://old.example.org", forKey: "serverURL")
        let s = TripSession(settings: AppSettings(defaults: defaults), tokens: tokens, store: unclearable,
                            locations: locations, access: access, makeAPI: { _, _ in api }, now: { clock.now })

        let error = await #expect(throws: CocoaError.self) {
            try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        }
        #expect(try tokens.load() == nil, "no token is saved")
        #expect(s.settings.serverURLString == "https://old.example.org")
        #expect(s.phase == .signedOut, "the trip is not taken up")
        #expect(try unclearable.load() == older)

        var form = SignInForm()
        form.failed(try #require(error), server: server.absoluteString)
        #expect(form.failure == .serverError)
    }

    @Test func endingATripOnAnotherServerThrowsWithoutCallingTheSignedInServer() async throws {
        try tokens.save(StoredToken(token: "jwt", issuedAt: clock.now.addingTimeInterval(-60)))
        defaults.set(server.absoluteString, forKey: "serverURL")
        defaults.set("d@test.com", forKey: "email")
        let active = trip(on: tripServer)
        try store.save(active)
        let s = session()
        try #require(s.resumeNeedsSignIn)

        await #expect(throws: TripSessionError.notSignedIn) { try await s.end() }
        #expect(api.ends.isEmpty, "the signed-in server must not be asked to end another server's trip")
        #expect(s.phase == .paused(active))
        #expect(try store.load() == active)
    }

    @Test func endLocallyRemembersTheEndForTheTripsServerNotTheSignedInServer() throws {
        try tokens.save(StoredToken(token: "jwt", issuedAt: clock.now.addingTimeInterval(-60)))
        defaults.set(server.absoluteString, forKey: "serverURL")
        defaults.set("d@test.com", forKey: "email")
        let active = trip(on: tripServer)
        try store.save(active)
        let s = session()
        try #require(s.resumeNeedsSignIn)

        s.endLocally()
        #expect(s.phase == .idle)
        #expect(try store.load() == nil)
        #expect(try store.loadPendingEnds() == [
            PendingTripEnd(serverTripID: 7, driverEmail: "d@test.com", serverURL: tripServer.absoluteString, endedAt: clock.now),
        ])
    }

    // MARK: A viewer's account

    /// The server signs a viewer in for its admin site but refuses it every
    /// driver call, so the phone keeps nothing of the sign-in: no token, no
    /// settings, and the trip stored for another server stays. No logout
    /// either, which would end the viewer's other sessions.
    @Test func aViewersSignInIsRefusedAndNothingOnThePhoneChanges() async throws {
        try store.save(trip(on: tripServer))
        defaults.set(tripServer.absoluteString, forKey: "serverURL")
        defaults.set("d@test.com", forKey: "email")
        api.tokens = AuthTokens(accessToken: fakeJWT(role: "viewer"), refreshToken: "refresh-1", expiresIn: 900)
        let s = session()

        let error = await #expect(throws: TripSessionError.self) {
            try await s.signIn(serverURL: server, email: "v@test.com", password: "pw")
        }
        #expect(error == .viewerAccount)
        #expect(api.logins.count == 1)
        #expect(try tokens.load() == nil, "no token is saved")
        #expect(try store.load() == trip(on: tripServer), "the trip stored for another server stays")
        #expect(s.settings.serverURLString == tripServer.absoluteString)
        #expect(s.settings.email == "d@test.com")
        #expect(s.phase == .signedOut)
        #expect(api.logouts == 0)

        var form = SignInForm()
        form.failed(try #require(error), server: server.absoluteString)
        #expect(form.failure == .viewerAccount)
    }

    @Test(arguments: ["driver", "admin"])
    func aDriversOrAnAdminsSignInIsKept(role: String) async throws {
        api.tokens = AuthTokens(accessToken: fakeJWT(role: role), refreshToken: "refresh-1", expiresIn: 900)
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        #expect(s.phase == .idle)
        #expect(try tokens.load()?.token == fakeJWT(role: role))
    }

    /// A viewer's session already on the phone: signed in before this build,
    /// or a driver's account made a viewer since. The vehicle list's 403
    /// ends it on the phone with no logout, keeping the server and the email,
    /// and the pickers stay up to say why until the driver goes on to Sign in.
    @Test func aViewersVehicleListEndsTheSessionAndThePickersSayWhy() async throws {
        try tokens.save(StoredToken(token: fakeJWT(role: "viewer"), issuedAt: clock.now.addingTimeInterval(-60)))
        defaults.set(server.absoluteString, forKey: "serverURL")
        defaults.set("d@test.com", forKey: "email")
        let s = session()
        try #require(s.phase == .idle)
        api.vehiclesError = APIError.status(403, message: "forbidden")

        let error = await #expect(throws: TripSessionError.self) { try await s.loadVehicles() }
        #expect(error == .viewerAccount)
        #expect(try tokens.load() == nil)
        #expect(s.phase == .signedOut)
        #expect(s.viewerSignedOut)
        #expect(s.settings.signInServerURL == server)
        #expect(s.settings.email == "d@test.com")
        #expect(RootScreen.next(phase: s.phase, showing: .pickers, welcomeSeen: true, viewerSignedOut: s.viewerSignedOut) == .pickers)
        #expect(s.handleIfUnauthorized(try #require(error)), "the screens show no failure of their own")
        await Task.yield()
        #expect(api.logouts == 0)

        s.showSignIn()
        #expect(!s.viewerSignedOut)
        #expect(RootScreen.next(phase: s.phase, showing: .pickers, welcomeSeen: true, viewerSignedOut: s.viewerSignedOut) == .signIn)
    }

    /// The vehicle list is loaded only between trips today, but a running trip
    /// is never ended here: its session goes on, so the pickers must not say
    /// the viewer was signed out.
    @Test func aViewersVehicleListDuringATripLeavesTheSessionSignedIn() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")
        try tokens.save(StoredToken(token: fakeJWT(role: "viewer"), issuedAt: clock.now.addingTimeInterval(-60)))
        api.vehiclesError = APIError.status(403, message: "forbidden")

        await #expect(throws: TripSessionError.viewerAccount) { try await s.loadVehicles() }
        guard case .active = s.phase else { Issue.record("expected the trip to go on"); return }
        #expect(!s.viewerSignedOut)
        #expect(try tokens.load() != nil)
    }

    /// Only the token tells a viewer's 403 from any other. A driver's 403, a
    /// token with no role, or a viewer's 500 reads as before, and the
    /// session stays.
    @Test(arguments: [(fakeJWT(role: "driver"), 403), ("jwt", 403), (fakeJWT(role: "viewer"), 500)])
    func onlyAViewersTokenMakesTheVehicleListsRefusalAViewers(token: String, code: Int) async throws {
        try tokens.save(StoredToken(token: token, issuedAt: clock.now.addingTimeInterval(-60)))
        defaults.set(server.absoluteString, forKey: "serverURL")
        let s = session()
        api.vehiclesError = APIError.status(code, message: "")

        await #expect(throws: APIError.status(code, message: "")) { try await s.loadVehicles() }
        #expect(s.phase == .idle)
        #expect(!s.viewerSignedOut)
        #expect(try tokens.load()?.token == token)
    }

    /// Leaving My trips mid-load cancels the load, and the request then
    /// fails: only a load that failed on its own is logged as an error.
    @Test func aMyTripsLoadCancelledByLeavingThePageIsNotLoggedAsAnError() async throws {
        let s = session()
        try await s.signIn(serverURL: server, email: "d@test.com", password: "pw")
        let cancelled = UUID().uuidString
        let failed = UUID().uuidString
        api.myTripsAnswers = [.failure(Described(cancelled)), .failure(Described(failed))]

        let left = Task { try await s.myTrips(limit: 50, offset: 0) }
        left.cancel()
        _ = await left.result
        await #expect(throws: Described(failed)) { try await s.myTrips(limit: 50, offset: 0) }

        // The log hands a line back a moment after it is written, and the
        // cancelled load's would come before the failed one's.
        var lines: [LoggedError] = []
        for _ in 0..<30 {
            lines = try #require(DiagnosticsFile.recentErrors(limit: .max))
            if lines.contains(where: { $0.pieces.contains(.shown(failed)) }) { break }
            try await Task.sleep(for: .milliseconds(100))
        }
        #expect(lines.contains { $0.pieces.contains(.shown(failed)) })
        #expect(!lines.contains { $0.pieces.contains(.shown(cancelled)) })
    }
}

/// An error that describes itself in the log as just its words.
nonisolated struct Described: Error, Equatable, CustomStringConvertible {
    let description: String
    init(_ description: String) { self.description = description }
}

/// Keeps the token in memory and notes, at each save, the trip stored then.
nonisolated final class TripWatchingTokenStore: TokenStoring, @unchecked Sendable {
    private let tokens = InMemoryTokenStore()
    private let trips: any ActiveTripStoring
    private(set) var tripsAtSave: [ActiveTrip?] = []

    init(trips: any ActiveTripStoring) { self.trips = trips }

    func load() throws -> StoredToken? { try tokens.load() }
    func save(_ token: StoredToken) throws {
        tripsAtSave.append(try trips.load())
        try tokens.save(token)
    }
    func clear() throws { try tokens.clear() }
}

/// Holds the active trip but cannot write pending ends, as a full disk would.
nonisolated final class UnwritablePendingEndsStore: ActiveTripStoring, @unchecked Sendable {
    private let trips = InMemoryActiveTripStore()

    func load() throws -> ActiveTrip? { try trips.load() }
    func save(_ trip: ActiveTrip) throws { try trips.save(trip) }
    func clear() throws { try trips.clear() }
    func loadMarks(for serverTripID: Int64) -> TripMarks { trips.loadMarks(for: serverTripID) }
    func saveMarks(_ marks: TripMarks, for serverTripID: Int64) throws { try trips.saveMarks(marks, for: serverTripID) }
    func loadSent(for serverTripID: Int64) -> Int { trips.loadSent(for: serverTripID) }
    func saveSent(_ count: Int, for serverTripID: Int64) throws { try trips.saveSent(count, for: serverTripID) }
    func loadReporting(for serverTripID: Int64) -> Bool { trips.loadReporting(for: serverTripID) }
    func saveReporting(_ reporting: Bool, for serverTripID: Int64) throws { try trips.saveReporting(reporting, for: serverTripID) }
    func loadPendingEnds() throws -> [PendingTripEnd] { [] }
    func savePendingEnds(_ ends: [PendingTripEnd]) throws { throw CocoaError(.fileWriteOutOfSpace) }
}

/// Holds the active trip but cannot write its marks, as a full disk would.
nonisolated final class UnwritableMarksStore: ActiveTripStoring, @unchecked Sendable {
    private let trips = InMemoryActiveTripStore()

    func load() throws -> ActiveTrip? { try trips.load() }
    func save(_ trip: ActiveTrip) throws { try trips.save(trip) }
    func clear() throws { try trips.clear() }
    func loadMarks(for serverTripID: Int64) -> TripMarks { trips.loadMarks(for: serverTripID) }
    func saveMarks(_ marks: TripMarks, for serverTripID: Int64) throws { throw CocoaError(.fileWriteOutOfSpace) }
    func loadSent(for serverTripID: Int64) -> Int { trips.loadSent(for: serverTripID) }
    func saveSent(_ count: Int, for serverTripID: Int64) throws { try trips.saveSent(count, for: serverTripID) }
    func loadPendingEnds() throws -> [PendingTripEnd] { try trips.loadPendingEnds() }
    func savePendingEnds(_ ends: [PendingTripEnd]) throws { try trips.savePendingEnds(ends) }
}

/// Holds a trip that can't be removed, as a file the app can't delete.
nonisolated final class UnclearableTripStore: ActiveTripStoring, @unchecked Sendable {
    private let trips: InMemoryActiveTripStore

    init(_ trip: ActiveTrip) { trips = InMemoryActiveTripStore(trip) }

    func load() throws -> ActiveTrip? { try trips.load() }
    func save(_ trip: ActiveTrip) throws { try trips.save(trip) }
    func clear() throws { throw CocoaError(.fileWriteNoPermission) }
    func loadMarks(for serverTripID: Int64) -> TripMarks { trips.loadMarks(for: serverTripID) }
    func saveMarks(_ marks: TripMarks, for serverTripID: Int64) throws { try trips.saveMarks(marks, for: serverTripID) }
    func loadSent(for serverTripID: Int64) -> Int { trips.loadSent(for: serverTripID) }
    func saveSent(_ count: Int, for serverTripID: Int64) throws { try trips.saveSent(count, for: serverTripID) }
    func loadReporting(for serverTripID: Int64) -> Bool { trips.loadReporting(for: serverTripID) }
    func saveReporting(_ reporting: Bool, for serverTripID: Int64) throws { try trips.saveReporting(reporting, for: serverTripID) }
    func loadPendingEnds() throws -> [PendingTripEnd] { try trips.loadPendingEnds() }
    func savePendingEnds(_ ends: [PendingTripEnd]) throws { try trips.savePendingEnds(ends) }
}

/// Stands in for `Task.sleep` in the sign-out's deadline: it records what it
/// was asked for and returns when the test fires it, not 10 s later.
/// Cancelled first, it throws `CancellationError`, as `Task.sleep` does.
@MainActor final class ManualSleep {
    private(set) var asked: [Duration] = []
    private let fired: AsyncStream<Void>
    private let continuation: AsyncStream<Void>.Continuation

    init() { (fired, continuation) = AsyncStream.makeStream(of: Void.self) }

    func sleep(for duration: Duration) async throws {
        asked.append(duration)
        for await _ in fired { return }
        throw CancellationError()
    }

    func fire() { continuation.yield() }
}

@Suite struct TripSessionErrorTests {
    @Test func onlyTheLocationRefusalsOpenSettings() {
        #expect(TripSessionError.locationDenied.opensSettings)
        #expect(TripSessionError.locationServicesOff.opensSettings)
        #expect(TripSessionError.preciseLocationOff.opensSettings)
        #expect(!TripSessionError.notSignedIn.opensSettings)
        #expect(!TripSessionError.unusableTrip.opensSettings)
        #expect(!TripSessionError.busy.opensSettings)
        #expect(!TripSessionError.previousTripNotEnded.opensSettings)
        #expect(!TripSessionError.locationNotAsked.opensSettings, "nothing in Settings is off")
        #expect(!TripSessionError.viewerAccount.opensSettings)
    }

    @Test func eachLocationRefusalSaysWhatToChange() {
        #expect(TripSessionError.locationDenied.localizedDescription
            == "Location is off for OBA Vehicle Tracker. Turn it on in Settings to start a trip.")
        #expect(TripSessionError.locationNotAsked.localizedDescription
            == "Open OBA Vehicle Tracker on your iPhone to allow location.")
        #expect(TripSessionError.locationServicesOff.localizedDescription
            == "Location Services are off on this iPhone. Turn them on in Settings > Privacy & Security > Location Services.")
        #expect(TripSessionError.preciseLocationOff.localizedDescription
            == "Precise Location is off. Turn it on in Settings so the vehicle shows on the right street.")
    }
}

/// Records what the session asked the driver alerts to do.
@MainActor
final class RecordingDriverAlerts: DriverAlerting {
    var permissionRequests = 0
    var stops: [TripSession.ReportingStatus] = []
    var needsResume = 0
    var withdrawals = 0
    var signInsAsked = 0
    func requestPermission() { permissionRequests += 1 }
    func signInToResume() { signInsAsked += 1 }
    func reportingStopped(_ status: TripSession.ReportingStatus) { stops.append(status) }
    func tripNeedsResume() { needsResume += 1 }
    func reportingRecovered() { withdrawals += 1 }
}

@Suite struct TripSessionBackgroundRelaunchTests {
    let api = FakeTrackerAPI()
    let locations = FakeLocationSource()
    let access = FakeLocationAccess()
    let tokens = InMemoryTokenStore()
    let store = InMemoryActiveTripStore()
    let clock = ManualClock(start: TripFixtures.at(8, 0))
    let defaults = UserDefaults(suiteName: "TripSessionBackgroundRelaunchTests-\(UUID().uuidString)")!
    let alerts = RecordingDriverAlerts()
    let bus = Vehicle(id: "bus-1", label: "Bus 1")

    func session() -> TripSession {
        TripSession(settings: AppSettings(defaults: defaults), tokens: tokens, store: store, locations: locations,
                    access: access, makeAPI: { _, _ in api }, now: { clock.now }, alerts: alerts)
    }

    /// What iOS relaunching the app mid-trip finds: a usable token, a known
    /// server and this driver's trip in the store.
    func relaunched(serverURL: URL? = nil, trip: TripGeometry = TripFixtures.t1,
                    wasReporting: Bool = true) throws -> (session: TripSession, active: ActiveTrip) {
        try tokens.save(StoredToken(token: "jwt", issuedAt: clock.now.addingTimeInterval(-60)))
        defaults.set("https://positions.example.org", forKey: "serverURL")
        defaults.set("d@test.com", forKey: "email")
        let active = ActiveTrip(serverTripID: 7, vehicle: bus, trip: trip,
                                startedAt: clock.now.addingTimeInterval(-600), driverEmail: "d@test.com",
                                serverURL: serverURL)
        try store.save(active)
        try store.saveReporting(wasReporting, for: active.serverTripID)
        return (session(), active)
    }

    /// iOS also launches the app in the background for the upload of kept
    /// reports. A trip the driver was left to resume was not reporting, and
    /// is not theirs to be started without them.
    @Test func aTripLeftAtTheResumePromptStaysPausedOnABackgroundLaunch() throws {
        let (s, active) = try relaunched(wasReporting: false)
        s.resumeAfterBackgroundLaunch()
        #expect(s.phase == .paused(active))
        #expect(locations.handles.isEmpty, "no background session")
        #expect(api.starts.isEmpty)
        #expect(alerts.needsResume == 0, "the driver was not relying on it")
        #expect(alerts.stops.isEmpty)
    }

    /// The driver opens the app and is left at Resume your trip?. A background
    /// launch after that has nothing to carry on, though the trip was reporting
    /// when iOS ended the app.
    @Test func aLaunchTheDriverMakesTakesTheFlagSoALaterBackgroundLaunchLeavesTheTripPaused() throws {
        let (first, active) = try relaunched()
        #expect(first.phase == .paused(active))
        #expect(!store.loadReporting(for: active.serverTripID), "the launch cleared it")

        let later = session()
        later.resumeAfterBackgroundLaunch()
        #expect(later.phase == .paused(active))
        #expect(locations.handles.isEmpty)
        #expect(alerts.needsResume == 0)
    }

    /// Resume from the foreground is reporting again, so the next time iOS
    /// ends the app, the relaunch carries on.
    @Test func resumingMarksTheTripAsReportingForTheNextRelaunch() throws {
        let (first, active) = try relaunched(wasReporting: false)
        first.resume()
        #expect(first.phase == .active(active))
        #expect(store.loadReporting(for: active.serverTripID))

        let afterIOSEndedTheApp = session()
        afterIOSEndedTheApp.resumeAfterBackgroundLaunch()
        #expect(afterIOSEndedTheApp.phase == .active(active))
    }

    @Test func endingTheTripForgetsThatItWasReporting() async throws {
        let (s, active) = try relaunched()
        s.resumeAfterBackgroundLaunch()
        try await s.end()
        #expect(!store.loadReporting(for: active.serverTripID))
    }

    @Test func aSignedOutRelaunchOfATripThatWasNotReportingAsksNothing() throws {
        _ = try relaunched(wasReporting: false)
        try tokens.save(StoredToken(token: "jwt", issuedAt: clock.now.addingTimeInterval(-30 * 24 * 3600)))
        session().resumeAfterBackgroundLaunch()
        #expect(alerts.signInsAsked == 0)
    }

    @Test func aBackgroundRelaunchCarriesOnReportingTheStoredTrip() async throws {
        let (s, active) = try relaunched()
        #expect(s.phase == .paused(active), "a launch still takes the trip up paused")

        s.resumeAfterBackgroundLaunch()
        #expect(s.phase == .active(active), "no tap on Resume needed")
        #expect(locations.handles.count == 1, "the background session is recreated")
        #expect(api.starts.isEmpty, "the server trip is the one already running")

        locations.emitFix(lat: 47.6045, lon: -122.3300, at: TripFixtures.at(8, 5))
        #expect(await eventually { api.posted.count == 1 })
        #expect(alerts.stops.isEmpty)
        #expect(alerts.needsResume == 0)
    }

    /// If iOS will not let the session be recreated from the background, the
    /// driver is told once, outside the app.
    @Test func aRefusedSessionAlertsTheDriverOnce() async throws {
        let (s, _) = try relaunched()
        s.resumeAfterBackgroundLaunch()

        locations.emit(LocationSample(fix: nil, diagnostic: .insufficientlyInUse))
        #expect(await eventually { s.reporting == .needsForeground })
        locations.emit(LocationSample(fix: nil, diagnostic: .insufficientlyInUse))
        // Samples are handled in order: once the fix behind it has cleared
        // the status, the second refusal has been handled too.
        locations.emitFix(lat: 47.6045, lon: -122.3300, at: TripFixtures.at(8, 5))
        #expect(await eventually { s.reporting != .needsForeground })
        #expect(alerts.stops == [.needsForeground])
    }

    /// The lock screen must not keep saying the bus isn't reporting once it
    /// is: a good fix after the refusal takes the alert back down.
    @Test func recoveringWithdrawsTheAlert() async throws {
        let (s, _) = try relaunched()
        s.resumeAfterBackgroundLaunch()
        locations.emit(LocationSample(fix: nil, diagnostic: .insufficientlyInUse))
        #expect(await eventually { s.reporting == .needsForeground })
        let before = alerts.withdrawals

        locations.emitFix(lat: 47.6045, lon: -122.3300, at: TripFixtures.at(8, 5))
        #expect(await eventually { s.reporting == .connected })
        #expect(alerts.withdrawals == before + 1)
    }

    /// The driver opens the app and taps Resume after the stream stopped.
    @Test func resumingWithdrawsTheAlert() async throws {
        let (s, _) = try relaunched()
        s.resumeAfterBackgroundLaunch()
        locations.finish(throwing: APIError.transport("dropped"))
        #expect(await eventually { s.reporting == .locationLost })
        let before = alerts.withdrawals

        s.resume()
        #expect(alerts.withdrawals > before)
        #expect(s.reporting != .locationLost)
    }

    @Test func endingTheTripWithdrawsTheAlert() async throws {
        let (s, _) = try relaunched()
        s.resumeAfterBackgroundLaunch()
        locations.emit(LocationSample(fix: nil, diagnostic: .insufficientlyInUse))
        #expect(await eventually { s.reporting == .needsForeground })
        let before = alerts.withdrawals

        try await s.end()
        #expect(s.phase == .idle)
        #expect(alerts.withdrawals > before)
    }

    /// The trip that could not be carried on is still waiting in the store
    /// when the driver signs out; its alert goes with the session.
    @Test func signingOutWithdrawsTheAlert() async throws {
        let (s, _) = try relaunched(serverURL: URL(string: "https://other.example.org")!)
        s.resumeAfterBackgroundLaunch()
        #expect(alerts.needsResume == 1)
        let before = alerts.withdrawals

        await s.signOut()
        #expect(s.phase == .signedOut)
        #expect(alerts.withdrawals == before + 1)
    }

    /// The sign-in ran out while the app was closed: the trip can't be taken
    /// up, but the driver who started it is told to sign in, and nothing is
    /// reported in the meantime.
    @Test func aRelaunchWithoutAUsableSignInAsksTheDriverToSignIn() throws {
        let (_, active) = try relaunched()
        // The session built above took the trip up and cleared the flag, as
        // the launch before the sign-in ran out would have.
        try store.saveReporting(true, for: active.serverTripID)
        try tokens.save(StoredToken(token: "jwt", issuedAt: clock.now.addingTimeInterval(-30 * 24 * 3600)))
        let s = session()
        #expect(s.phase == .signedOut)

        s.resumeAfterBackgroundLaunch()
        #expect(s.phase == .signedOut)
        #expect(locations.handles.isEmpty)
        #expect(alerts.signInsAsked == 1)
        #expect(alerts.needsResume == 0)
    }

    /// Another driver's trip left on a shared phone is theirs, not this
    /// driver's to be told about.
    @Test func aRelaunchWithoutASignInIgnoresAnotherDriversTrip() throws {
        let (_, active) = try relaunched()
        // The session built above took the trip up and cleared the flag, as
        // the launch before the sign-in ran out would have.
        try store.saveReporting(true, for: active.serverTripID)
        try tokens.save(StoredToken(token: "jwt", issuedAt: clock.now.addingTimeInterval(-30 * 24 * 3600)))
        defaults.set("next@test.com", forKey: "email")
        session().resumeAfterBackgroundLaunch()
        #expect(alerts.signInsAsked == 0)
    }

    /// A send landing after the stream stopped can turn Location stopped into
    /// signed out. The alert is replaced, not taken down: the bus still isn't
    /// reporting.
    @Test func signedOutAfterAStopKeepsTheDriverAlerted() async throws {
        api.postError = APIError.status(401, message: "invalid token")
        api.postDelay = .milliseconds(500)
        let (s, _) = try relaunched()
        s.resumeAfterBackgroundLaunch()

        locations.emitFix(lat: 47.6045, lon: -122.3300, at: TripFixtures.at(8, 5))
        locations.finish(throwing: APIError.transport("dropped"))
        #expect(await eventually { s.reporting == .locationLost })
        let withdrawn = alerts.withdrawals
        #expect(await eventually { s.reporting == .authExpired })

        #expect(alerts.stops == [.locationLost, .authExpired])
        #expect(alerts.withdrawals == withdrawn, "nothing takes the alert down while the bus isn't reporting")
    }

    /// The stream stops while an end is out: no alert then, since the trip
    /// is ending. The end fails and the trip runs again, stopped, so the
    /// driver is told.
    @Test func aStreamLostDuringAFailingEndAlertsTheDriver() async throws {
        api.endError = APIError.transport("offline")
        api.endDelay = .milliseconds(50)
        let (s, _) = try relaunched()
        s.resumeAfterBackgroundLaunch()

        let ending = Task { try await s.end() }
        #expect(await eventually { s.phase.isEnding })
        locations.finish(throwing: APIError.transport("dropped"))
        #expect(await eventually { s.reporting == .locationLost })
        #expect(alerts.stops.isEmpty, "the trip is ending")

        await #expect(throws: APIError.transport("offline")) { try await ending.value }
        if case .active = s.phase {} else { Issue.record("a failed end restores the active trip") }
        #expect(alerts.stops == [.locationLost])
    }

    /// `resume()` drops a trip it can't judge adherence for: there is no trip
    /// left, so nothing asks the driver to resume one.
    @Test func aDroppedTripSendsNoResumeAlert() throws {
        var unusable = TripFixtures.t1
        unusable.stops = []
        let (s, _) = try relaunched(trip: unusable)
        s.resumeAfterBackgroundLaunch()
        #expect(s.phase == .idle)
        #expect(alerts.needsResume == 0)
    }

    @Test func aStreamThatEndsAlertsTheDriver() async throws {
        let (s, _) = try relaunched()
        s.resumeAfterBackgroundLaunch()

        locations.finish(throwing: APIError.transport("dropped"))
        #expect(await eventually { s.reporting == .locationLost })
        #expect(alerts.stops == [.locationLost])
    }

    /// Resume on another server than the trip's opens Sign in again first,
    /// which needs the driver: the trip stays paused and they are asked to
    /// open the app.
    @Test func aTripThatCantBeCarriedOnAsksTheDriverToOpenTheApp() throws {
        let (s, active) = try relaunched(serverURL: URL(string: "https://other.example.org")!)
        s.resumeAfterBackgroundLaunch()
        #expect(s.phase == .paused(active))
        #expect(locations.handles.isEmpty)
        #expect(alerts.needsResume == 1)
    }

    @Test func aRelaunchWithNoStoredTripDoesNothing() {
        let s = session()
        s.resumeAfterBackgroundLaunch()
        #expect(s.phase == .signedOut)
        #expect(locations.handles.isEmpty)
        #expect(alerts.needsResume == 0)
    }

    /// A launch the driver makes never calls it, but a trip already running
    /// must not be touched if it were.
    @Test func aRunningTripIsLeftAlone() throws {
        let (s, active) = try relaunched()
        s.resume()
        s.resumeAfterBackgroundLaunch()
        #expect(s.phase == .active(active))
        #expect(locations.handles.count == 1, "no second session")
    }

    @Test func startingATripAsksForAlertPermission() async throws {
        let s = session()
        try await s.signIn(serverURL: URL(string: "https://positions.example.org")!, email: "d@test.com", password: "pw")
        try await s.start(vehicle: bus, tripID: "T1")
        #expect(alerts.permissionRequests == 1)
    }
}

@Suite struct BackgroundRelaunchTests {
    @Test func onlyALaunchNoOneCanSeeIsInTheBackground() {
        #expect(BackgroundRelaunch.isInBackground(application: .background, scenes: []))
        #expect(BackgroundRelaunch.isInBackground(application: .background, scenes: [.background]))
        #expect(BackgroundRelaunch.isInBackground(application: .background, scenes: [.background, .background]))

        #expect(!BackgroundRelaunch.isInBackground(application: .inactive, scenes: []))
        #expect(!BackgroundRelaunch.isInBackground(application: .active, scenes: [.foregroundActive]))
        #expect(!BackgroundRelaunch.isInBackground(application: .background, scenes: [.unattached]),
                "a scene being connected is coming to the foreground")
        #expect(!BackgroundRelaunch.isInBackground(application: .background, scenes: [.background, .foregroundInactive]),
                "the car's scene in the foreground is someone looking")
    }

    private typealias Sight = BackgroundRelaunch.Sight
    private let unseen: Sight = (.background, [])
    private let seen: Sight = (.active, [.foregroundActive])

    /// What a launch looks like to each check, one entry per check, the last
    /// one repeating; and the time spent waiting between them.
    @MainActor
    private func staysInBackground(_ sights: [Sight]) async -> (result: Bool, waited: Duration) {
        var checks = 0
        var waited = Duration.zero
        let result = await BackgroundRelaunch.staysInBackground(sight: {
            defer { checks += 1 }
            return sights[min(checks, sights.count - 1)]
        }, sleep: { waited += $0 })
        return (result, waited)
    }

    @Test @MainActor func aLaunchNoOneEverSeesIsABackgroundRelaunchOnceItHasSettled() async {
        let (result, waited) = await staysInBackground([unseen])
        #expect(result)
        #expect(waited >= BackgroundRelaunch.settle)
    }

    /// The scene of an ordinary launch can connect after the first check.
    @Test @MainActor func aSceneThatConnectsAfterTheFirstCheckIsNotABackgroundRelaunch() async {
        let (result, waited) = await staysInBackground([unseen, unseen, (.background, [.unattached])])
        #expect(!result)
        #expect(waited < BackgroundRelaunch.settle, "the wait ends when the scene shows")
    }

    @Test @MainActor func aSceneComingToTheForegroundLateIsNotABackgroundRelaunch() async {
        let (result, _) = await staysInBackground(Array(repeating: unseen, count: 15) + [seen])
        #expect(!result)
    }

    @Test @MainActor func aLaunchTheDriverCanSeeNeedsNoWait() async {
        let (result, waited) = await staysInBackground([seen])
        #expect(!result)
        #expect(waited == .zero)
    }
}
