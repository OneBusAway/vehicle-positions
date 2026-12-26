import Foundation
import Observation
import OSLog
import VehiclePositionsKit

/// Errors this session raises itself, as opposed to ones the server sent
/// (``APIError``).
nonisolated enum TripSessionError: Error, Equatable, LocalizedError {
    /// A call that needs the server was made while signed out, or a trip
    /// was started while signing out.
    case notSignedIn
    /// The fetched trip has no usable shape or no stops: nothing to judge
    /// adherence against, so it is refused before anything is started.
    case unusableTrip
    /// `start()` was called while a trip was already starting or running.
    case busy
    /// A trip this driver ended on the phone only is still open on the
    /// server and its end could not be sent, so nothing was started: the
    /// server would refuse the new trip while that one is open.
    case previousTripNotEnded
    /// Location is refused for this app, or a restriction forbids it.
    case locationDenied
    /// The location prompt got no answer in time: typically it never showed,
    /// on a start from the car with the phone app in the background, so the
    /// driver was never asked and nothing in Settings is off.
    case locationNotAsked
    /// Location Services are off for the whole phone.
    case locationServicesOff
    /// Precise Location is off, so every fix would be dropped as too coarse.
    case preciseLocationOff
    /// The account is a viewer's, which the server signs in for its admin
    /// site and refuses every driver call. A sign-in keeps nothing of it, and
    /// the vehicle list ends a viewer's session it finds on the phone.
    case viewerAccount

    var errorDescription: String? {
        switch self {
        case .notSignedIn:
            String(localized: "Sign in first.", comment: "Error when a server call is made while signed out.")
        case .unusableTrip:
            String(localized: "This run has no route or stops to follow. Pick another run.", comment: "Refusal when the run's geometry has no shape or no stops to judge adherence against.")
        case .busy:
            String(localized: "A trip is already starting or running.", comment: "Error when a start is attempted while a trip is already starting or running.")
        case .previousTripNotEnded:
            String(localized: "Your previous trip could not be ended yet. Check your connection and try again.", comment: "Refusal when the end of a trip ended on this phone only could not be sent before the next start.")
        case .locationDenied:
            String(localized: "Location is off for OBA Vehicle Tracker. Turn it on in Settings to start a trip.", comment: "Refusal when the app has no location access.")
        case .locationNotAsked:
            String(localized: "Open OBA Vehicle Tracker on your iPhone to allow location.", comment: "Refusal when the location prompt got no answer, usually because it never showed: the driver was never asked.")
        case .locationServicesOff:
            String(localized: "Location Services are off on this iPhone. Turn them on in Settings > Privacy & Security > Location Services.", comment: "Refusal when Location Services are off for the whole phone.")
        case .preciseLocationOff:
            String(localized: "Precise Location is off. Turn it on in Settings so the vehicle shows on the right street.", comment: "Refusal when the app has only approximate location.")
        case .viewerAccount:
            SignInText.viewerAccount
        }
    }

    /// The driver fixes this in Settings, so the screen offers a way there.
    /// iOS has no link to the Location Services page itself, so for
    /// `locationServicesOff` the app's own page is the nearest and the message
    /// names the path.
    var opensSettings: Bool {
        switch self {
        case .locationDenied, .locationServicesOff, .preciseLocationOff: true
        case .notSignedIn, .unusableTrip, .busy, .previousTripNotEnded, .locationNotAsked, .viewerAccount: false
        }
    }
}

/// Tells the driver, outside the app, that the trip has stopped reporting and
/// needs them. iOS can relaunch the app in the background mid-trip, where
/// nothing on screen would reach them.
@MainActor
protocol DriverAlerting: AnyObject {
    /// Asks once for permission to alert. Called when a trip starts, which the
    /// driver does from the foreground.
    func requestPermission()
    /// The trip is not reporting, and only the driver opening the app can fix
    /// it: `status` is `.needsForeground`, `.locationLost` or `.authExpired`.
    func reportingStopped(_ status: TripSession.ReportingStatus)
    /// A background relaunch found a trip it could not carry on by itself,
    /// such as one open on another server than the one signed in to.
    func tripNeedsResume()
    /// A background relaunch found this driver's trip in the store, but the
    /// sign-in can no longer be renewed, so nothing can be reported until
    /// they sign in again.
    func signInToResume()
    /// Withdraws any alert above: reporting recovered, the trip started,
    /// resumed or ended, or the driver signed out. An alert left on the lock
    /// screen would say the bus isn't reporting while it is.
    func reportingRecovered()
}

/// The one source of truth for the driver's trip (spec §5.3): sign-in state,
/// the active trip, the location stream, adherence, and reporting status. The
/// phone screens and the CarPlay scene both observe it and nothing else.
@MainActor @Observable
final class TripSession {
    enum Phase: Equatable {
        case signedOut
        case idle
        case starting
        case active(ActiveTrip)
        case paused(ActiveTrip)
        case ending(ActiveTrip)

        /// A start is in flight, on the phone or from the car; the run list
        /// on either must not offer another until the server answers.
        var isStarting: Bool {
            if case .starting = self { return true }
            return false
        }

        /// The trip is being ended: both screens spend the End button on the
        /// first tap and say so until the server answers.
        var isEnding: Bool {
            if case .ending = self { return true }
            return false
        }
    }

    enum ReportingStatus: Equatable {
        /// Reporting normally. How many fixes have been accepted is
        /// `fixesSent`, which outlives a problem rather than being replaced
        /// by it, so it is not carried here.
        case connected
        case noNetwork
        case noGPS
        case authExpired
        case clockSkew
        /// The server refuses the reports: the vehicle was deactivated or
        /// unassigned, or the trip is no longer active on the server.
        case refused
        /// The server refused the reports for another reason the phone
        /// cannot fix: a server error, or a 4xx it does not expect.
        case serverError
        /// Core Location refused a background session because the app was not
        /// in the foreground; the driver must open the app on the phone.
        case needsForeground
        /// The location stream itself ended (thrown or finished) while a trip
        /// was active. Distinct from `needsForeground`: the app does not know
        /// why, only that it must be resumed from the foreground.
        case locationLost
        /// Location was turned off for this app (or for the whole phone)
        /// during the trip. Not a lost signal: the driver fixes it in Settings.
        case locationDenied
        /// Precise Location was turned off during the trip, so every fix is
        /// too coarse to report and is dropped.
        case preciseLocationOff
    }

    private(set) var phase: Phase
    private(set) var latest: Adherence?
    /// The latest *on-route* judgement, which is what the next fix is projected
    /// against. An off-route fix is judged and shown like any other, but it never
    /// becomes that baseline: as the server's `Session.LatestMatched` puts it, an
    /// off-route point is exactly the position the next point must not be judged
    /// against. Keeping it apart from `latest` is what stops a bus rejoining the
    /// route after a detour from snapping to the wrong pass of a loop.
    private var latestOnRoute: Adherence?
    /// What the trip in hand has come to by its last stop, for good, even if
    /// the location stream ends or iOS closes the app after that.
    private var marks: TripMarks = []
    /// The run just driven to its last stop and ended, until the pickers have
    /// opened at the one after it.
    private(set) var finishedRun: FinishedRun?
    private(set) var reporting: ReportingStatus = .connected
    /// Fixes accepted by the server on this trip. The banner carries the
    /// status, so the footer's counter must survive a problem rather than be
    /// replaced by it.
    private(set) var fixesSent = 0
    private(set) var vehicles: [Vehicle] = []
    /// Bumped by every sign-in. A 401 while a logout is out ends the session
    /// on the phone and shows Sign in, so the next driver can sign in before
    /// that logout returns; it then belongs to an earlier generation and must
    /// leave the new session alone.
    @ObservationIgnored private(set) var sessionGeneration = 0
    /// The generation whose sign-out is waiting on the server, if any.
    private var signingOutGeneration: Int?
    private var isSendingPendingEnds = false
    private(set) var pendingEndsWaiters: [Int: CheckedContinuation<Void, any Error>] = [:]
    private var nextPendingEndsWaiterID = 0
    /// A sign-out is waiting on the server for the current session. No trip
    /// may start or resume meanwhile: the logout is revoking the token it
    /// would report with.
    var isSigningOut: Bool { signingOutGeneration == sessionGeneration }
    /// The vehicle list found the session to be a viewer's and ended it on
    /// this phone. The pickers stay up to say why (`RootScreen.next`) until
    /// the driver goes on to Sign in (`showSignIn()`).
    private(set) var viewerSignedOut = false
    let settings: AppSettings

    private let tokens: any TokenStoring
    private let store: any ActiveTripStoring
    private let locations: any LocationSource
    /// Read by Before you start, which asks through it before a run starts:
    /// one object, so the sheet and `start()`'s own check see the same answers.
    let locationAccess: any LocationAccess
    /// Handed to each trip's reporter, to keep what it can't send for want of
    /// a connection and upload it once a report gets through; with no trip
    /// running, `sendKeptReports()` uploads it.
    private let history: HistoryUploader?
    private let makeAPI: (URL, any TokenStoring) throws -> any TrackerAPI
    private let now: () -> Date
    private let sleep: (Duration) async throws -> Void
    /// The wait between two looks at a phone standing still, apart from
    /// `sleep` so a test can fire one without the other.
    private let waitWhileStill: (Duration) async throws -> Void
    private let alerts: (any DriverAlerting)?
    /// Whether the trip this launch took up as paused was reporting when the
    /// app last ran, which only `resumeAfterBackgroundLaunch()` reads. The
    /// store's flag is cleared as the trip is taken up, so a later launch
    /// that finds the driver at Resume your trip? has nothing to carry on.
    private var wasReportingBeforeLaunch = false
    private let log = Logger(subsystem: "org.onebusaway.vehicletracker", category: "trip-session")

    private var api: (any TrackerAPI)?
    private var reporter: LocationReporter?
    private var evaluator: AdherenceEvaluator?
    private var arrival: LastStopArrival?
    private var streamTask: Task<Void, Never>?
    /// Bumped by every `beginTracking`, so a superseded stream task that
    /// notices its cancellation afterwards cannot report the new stream lost.
    private var streamGeneration = 0
    private var backgroundHandle: (any BackgroundActivityHandle)?
    private var gpsAvailable = true
    private var needsForeground = false
    /// `.locationDenied` or `.preciseLocationOff` once the stream says access
    /// was taken away; cleared, like `gpsAvailable`, by the next good fix.
    private var accessProblem: ReportingStatus?
    /// Set when the location stream itself ends while a trip is active; only
    /// `resume()` or a fresh `start()` clears it.
    private var streamEnded = false
    /// Core Location said the phone stopped moving: it pauses its updates
    /// until the phone moves again, so no fix comes to report.
    private var standingStill = false
    /// When the latest fix came in, on the session's clock.
    private var lastFixAt: Date?
    private var stillTask: Task<Void, Never>?

    /// How long a phone standing still goes without a fix before its last
    /// position is sent again: the report interval of the Android app.
    static let standingStillInterval: TimeInterval = 10

    /// The coarsest fix, in metres, that is a position at all: the server's
    /// `model.MaxAccuracy`, past which it ignores a report. A phone that has
    /// lost its satellites still gets fixes, from cell towers, hundreds of
    /// metres out, and on-route is judged with a fix's own accuracy allowed
    /// for, so one of those would pass for a place on the route.
    static let maxFixAccuracy: Double = 100

    init(
        settings: AppSettings,
        tokens: any TokenStoring,
        store: any ActiveTripStoring,
        locations: any LocationSource,
        access: any LocationAccess,
        history: HistoryUploader? = nil,
        makeAPI: @escaping (URL, any TokenStoring) throws -> any TrackerAPI,
        now: @escaping () -> Date = Date.init,
        sleep: @escaping (Duration) async throws -> Void = { try await Task.sleep(for: $0) },
        waitWhileStill: @escaping (Duration) async throws -> Void = { try await Task.sleep(for: $0) },
        alerts: (any DriverAlerting)? = nil
    ) {
        self.settings = settings
        self.tokens = tokens
        self.store = store
        self.locations = locations
        self.locationAccess = access
        self.history = history
        self.makeAPI = makeAPI
        self.now = now
        self.sleep = sleep
        self.waitWhileStill = waitWhileStill
        self.alerts = alerts

        // A token that can still be used or renewed and a known server mean
        // the driver stays signed in; a stored trip on top of that is one iOS
        // interrupted, shown paused until the driver resumes it from the
        // foreground, or until `resumeAfterBackgroundLaunch()` takes it up.
        if let token = try? tokens.load(), token.isSignedIn(now: now()),
           let url = settings.serverURL, let api = try? makeAPI(url, tokens) {
            self.api = api
            phase = .idle
            adoptStoredTrip()
        } else {
            // Deleting the app clears UserDefaults while keeping the Keychain;
            // without a saved server URL, drop any orphaned credentials.
            if settings.serverURL == nil {
                try? tokens.clear()
            }
            phase = .signedOut
        }
    }

    /// Takes up the stored trip as `.paused`, but only if this driver is the
    /// one who started it: phones are shared between shifts, and reporting
    /// another driver's run under this account would put the wrong vehicle on
    /// the map. A record belonging to anyone else is dropped, its end kept for
    /// that driver, as ending it on this phone would: the server keeps it open
    /// until then, and refuses their next start.
    private func adoptStoredTrip() {
        guard let active = try? store.load() else { return }
        if active.driverEmail.caseInsensitiveCompare(settings.email) == .orderedSame {
            // Ended from Resume or the car without tracking again, the trip
            // still counts what it sent before the relaunch.
            fixesSent = store.loadSent(for: active.serverTripID)
            wasReportingBeforeLaunch = store.loadReporting(for: active.serverTripID)
            if wasReportingBeforeLaunch {
                do {
                    try store.saveReporting(false, for: active.serverTripID)
                } catch {
                    log.error("could not clear that the trip was reporting: \(String(describing: error), privacy: .public)")
                }
            }
            phase = .paused(active)
        } else {
            log.notice("dropping a stored trip started by another driver")
            rememberEnd(of: active)
            try? store.clear()
        }
    }

    var activeTrip: ActiveTrip? {
        switch phase {
        case .active(let t), .paused(let t), .ending(let t): t
        default: nil
        }
    }

    /// Whether Tracking asks to end the trip, which has come to its last stop.
    /// Not while an end is on its way.
    var asksToEnd: Bool {
        guard case .active = phase else { return false }
        return marks.contains(.reachedLastStop) && !marks.contains(.keepGoing)
    }

    /// Keep going, at the last stop: the driver is not asked again on this trip.
    func keepGoing() {
        guard case .active = phase else { return }
        gain(.keepGoing)
    }

    /// The pickers have opened at the run after `finishedRun`; the next time
    /// they open is not about it.
    func finishedRunShown() {
        finishedRun = nil
    }

    /// The server the trip in hand is open on, or without one, the session's.
    /// Sign in again goes there.
    var currentServerURL: URL? {
        activeTrip?.server(sessionServer: settings.serverURL) ?? settings.serverURL
    }

    /// The paused trip is open on another server than the one signed in to,
    /// which its reports would go to: Resume opens Sign in again for the
    /// trip's server first. Never for a trip saved before servers were
    /// recorded, which is on the session's.
    var resumeNeedsSignIn: Bool {
        guard case .paused(let active) = phase, let tripServer = active.serverURL else { return false }
        return !isSameServer(tripServer.absoluteString, settings.serverURLString)
    }

    // MARK: Sign-in

    /// The sign-in screens show a fixed sentence for each failure, never the
    /// error itself, so the cause is logged here.
    func signIn(serverURL: URL, email: String, password: String) async throws {
        do {
            try await logIn(serverURL: serverURL, email: email, password: password)
        } catch {
            log.error("could not sign in to \(serverURL.host() ?? "the server", privacy: .public): \(String(describing: error), privacy: .public)")
            throw error
        }
    }

    private func logIn(serverURL: URL, email: String, password: String) async throws {
        let api = try makeAPI(serverURL, tokens)
        let issued = StoredToken(try await api.login(email: email, password: password), receivedAt: now())
        // Refused before anything on the phone changes. The viewer is not
        // logged out either: the server would end its other sessions too.
        // The tokens go unused and expire.
        if issued.isViewer { throw TripSessionError.viewerAccount }
        try dropTripFromAnotherServer(than: serverURL)
        try tokens.save(issued)
        sessionGeneration += 1
        reporter?.credentialsChanged()
        settings.serverURLString = serverURL.absoluteString
        settings.email = email
        self.api = api
        if case .signedOut = phase {
            phase = .idle
            adoptStoredTrip()
        }
        await history?.dropReportsKeptForOthers()
        await history?.countWaiting()
        sendKeptReports()
    }

    /// A trip stored for another server stays open there, and would otherwise
    /// be taken up here, its reports sent to `serverURL`. Dropped once the
    /// sign-in has worked, and before its token is saved, so the new token
    /// never sits next to it. The old server's admin can end it there; it is
    /// not kept as a pending end, which only that server could take. A trip
    /// that can't be dropped fails the sign-in: one saved by an older build
    /// has no server, and would go by the new one.
    private func dropTripFromAnotherServer(than serverURL: URL) throws {
        guard let stored = try? store.load(), let tripServer = stored.server(sessionServer: settings.serverURL),
              !isSameServer(tripServer.absoluteString, serverURL.absoluteString) else { return }
        log.notice("dropping trip \(stored.serverTripID): it is open on another server than the one signed in to")
        do {
            try store.clear()
        } catch {
            log.error("could not drop trip \(stored.serverTripID), so the sign-in is refused: \(String(describing: error), privacy: .public)")
            throw error
        }
    }

    /// Signs in again with the stored email, to the trip's server, keeping any
    /// running trip.
    func reauthenticate(password: String) async throws {
        guard let url = currentServerURL else { throw TripSessionError.notSignedIn }
        try await signIn(serverURL: url, email: settings.email, password: password)
        // A fresh token clears an auth problem at once; every client reads
        // the store on every request, so the token itself takes effect on the
        // next report without further work here.
        reporter?.clearAuthProblem()
        refreshReporting()
    }

    /// How long a sign-out waits on the server, for the pending ends and the
    /// logout together, as Android's `SIGN_OUT_WAIT_MS` does.
    static let signOutWait: Duration = .seconds(10)

    /// The driver's sign-out: ends the session on the server, then on this
    /// phone, from `.idle` or `.paused` only, as `endSessionLocally()` does.
    /// This driver's pending ends go first and the logout second, because the
    /// client reads the token from the store for every request. The server
    /// gets `signOutWait` for both, and a failure of either still signs out
    /// here: a driver handing the phone on must never be left signed in. An
    /// end that is not sent waits for this driver's next start. The email
    /// goes too, for the next driver to type their own; the server stays.
    func signOut() async {
        switch phase {
        case .idle, .paused:
            guard !isSigningOut else { return }
            let generation = sessionGeneration
            signingOutGeneration = generation
            // A later sign-out, from a driver who signed in meanwhile, owns
            // the flag by then and clears it itself.
            defer { if signingOutGeneration == generation { signingOutGeneration = nil } }
            let toldServer = Task { await tellServerOfSignOut(generation) }
            let deadline = Task {
                try await sleep(Self.signOutWait)
                toldServer.cancel()
            }
            await toldServer.value
            deadline.cancel()
            if toldServer.isCancelled {
                log.notice("the server took longer than \(Self.signOutWait, privacy: .public); signing out on this phone only")
            }
            // The driver who asked to sign out is gone if a 401 ended the
            // session while the server was being told; whoever signed in
            // since keeps their session.
            guard generation == sessionGeneration else {
                log.notice("a new sign-in landed while signing out; leaving it signed in")
                return
            }
            endSessionLocally()
            settings.email = ""
            await history?.countWaiting()
        default:
            return
        }
    }

    /// The server's part of `signOut()`. Each failure is logged and none is
    /// thrown: the phone signs out whatever the server says.
    private func tellServerOfSignOut(_ generation: Int) async {
        do {
            let api = try requireAPI()
            do {
                try await sendPendingEnds(api)
            } catch {
                log.notice("could not send the trips ended on this phone; they wait for this driver's next start: \(String(describing: error), privacy: .public)")
            }
            // The client sends the stored token, which is a newer sign-in's
            // if one landed during the ends: this logout would end that
            // driver's session. Past the deadline, nothing more is sent.
            guard generation == sessionGeneration, !Task.isCancelled else { return }
            try await api.logout()
            log.notice("logged out on the server")
        } catch {
            log.notice("could not log out on the server; signing out on this phone only: \(String(describing: error), privacy: .public)")
        }
    }

    /// Signs out on this phone only, telling the server nothing: for a
    /// session the server has already ended. Works from `.idle` and
    /// `.paused`: a paused trip's record is left in the store so the next
    /// sign-in returns to it.
    func endSessionLocally() {
        switch phase {
        case .idle, .paused:
            try? tokens.clear()
            api = nil
            vehicles = []
            finishedRun = nil
            phase = .signedOut
            alerts?.reportingRecovered()
        default:
            return
        }
    }

    /// Sign in, from the vehicle screen that told a viewer it can't drive.
    func showSignIn() {
        viewerSignedOut = false
    }

    // MARK: Catalog

    /// Asks `api`, the client of the driver signed in now. Nothing stops a
    /// load when its driver signs out, from the car or from Try again on the
    /// phone, so it can be answered once the next driver has signed in. That
    /// answer is not theirs: neither its list nor its 401, which would sign
    /// them out, is passed on, and ``TripSessionError/notSignedIn`` is thrown
    /// instead.
    private func load<Answer>(from api: any TrackerAPI, _ request: (any TrackerAPI) async throws -> Answer) async throws -> Answer {
        let generation = sessionGeneration
        do {
            let answer = try await request(api)
            guard generation == sessionGeneration else { throw TripSessionError.notSignedIn }
            return answer
        } catch {
            guard generation == sessionGeneration else { throw TripSessionError.notSignedIn }
            throw error
        }
    }

    // The pickers show a fixed sentence when a load fails, so each failure
    // is logged here, once, with its cause.

    /// The driver API refuses a viewer with a 403, this list first. A viewer's
    /// session can be on the phone although Sign in keeps none: one signed in
    /// before this build, or a driver's account made a viewer since, whose
    /// next refreshed token says so. The token tells it from any other 403,
    /// which reads as before. Its session ends here as a 401's does, with no
    /// logout, and ``TripSessionError/viewerAccount`` is thrown.
    func loadVehicles() async throws {
        do {
            let answer = try await load(from: requireAPI()) { try await $0.myVehicles() }
            // The driver signed out while it was loading, and nobody has
            // signed in since.
            guard api != nil else { throw TripSessionError.notSignedIn }
            vehicles = answer
        } catch {
            log.error("could not load the vehicles: \(String(describing: error), privacy: .public)")
            if case APIError.status(403, _) = error, (try? tokens.load())?.isViewer == true {
                endSessionLocally()
                // Only from idle or paused: a running trip goes on, signed in.
                if phase == .signedOut { viewerSignedOut = true }
                throw TripSessionError.viewerAccount
            }
            throw error
        }
    }

    func routes() async throws -> [RouteInfo] {
        do {
            return try await load(from: requireAPI()) { try await $0.routes() }
        } catch {
            log.error("could not load the routes: \(String(describing: error), privacy: .public)")
            throw error
        }
    }

    func trips(routeID: String) async throws -> RouteTripsPage {
        do {
            return try await load(from: requireAPI()) { try await $0.trips(routeID: routeID) }
        } catch {
            log.error("could not load the runs of route \(routeID): \(String(describing: error), privacy: .public)")
            throw error
        }
    }

    /// A page of the driver's own trips, for My trips. A 401 is the caller's,
    /// as for the pickers' loads (`handleIfUnauthorized`). A load cancelled
    /// because the driver left the page didn't fail, so it isn't logged.
    ///
    /// The first page goes after the ends of the trips this driver ended on
    /// this phone alone: the server still has each open until it hears, and
    /// lists a trip only once it has ended (#706). One that can't be sent
    /// waits for the next start or sign-out, as before, and the page is asked
    /// for either way.
    func myTrips(limit: Int, offset: Int) async throws -> MyTripsPage {
        do {
            let generation = sessionGeneration
            let api = try requireAPI()
            if offset == 0 {
                await sendKeptEnds(api)
                guard generation == sessionGeneration else { throw TripSessionError.notSignedIn }
            }
            return try await load(from: api) { try await $0.myTrips(limit: limit, offset: offset) }
        } catch {
            if !Task.isCancelled {
                log.error("could not load the driver's trips from \(offset): \(String(describing: error), privacy: .public)")
            }
            throw error
        }
    }

    // MARK: Trip lifecycle

    func start(vehicle: Vehicle, tripID: String) async throws {
        guard !isSigningOut else { throw TripSessionError.notSignedIn }
        guard case .idle = phase else { throw TripSessionError.busy }
        let generation = sessionGeneration
        let driverEmail = settings.email
        let serverURL = settings.serverURL
        let api = try requireAPI()
        alerts?.requestPermission()
        phase = .starting
        do {
            // Before the server hears anything: a trip started without
            // location stays open on the server with nothing to report.
            try await requireLocationAccess()
            guard generation == sessionGeneration else { throw TripSessionError.notSignedIn }
            try await sendPendingEnds(api)
            guard generation == sessionGeneration else { throw TripSessionError.notSignedIn }
            let trip = try await api.trip(id: tripID)
            guard generation == sessionGeneration else { throw TripSessionError.notSignedIn }
            // Validate the geometry before telling the server anything: if
            // there is nothing to judge adherence against, nothing should be
            // started, so a retry does not run into "trip already active".
            guard let evaluator = AdherenceEvaluator(trip: trip, justStarted: true) else {
                throw TripSessionError.unusableTrip
            }
            let serverID = try await api.startTrip(vehicleID: vehicle.id, routeID: trip.routeID, gtfsTripID: trip.id)
            let active = ActiveTrip(serverTripID: serverID, vehicle: vehicle, trip: trip,
                                    startedAt: now(), driverEmail: driverEmail, serverURL: serverURL)
            guard generation == sessionGeneration else {
                // The server already started this trip under the old session;
                // remember its end for that driver and server so the next start
                // is not refused as already active.
                rememberEnd(of: active)
                throw TripSessionError.notSignedIn
            }
            do {
                try store.save(active)
            } catch {
                // The server now believes this trip is running but the phone
                // could not persist it; end it best-effort so the driver is
                // not locked out of starting again.
                try? await api.endTrip(id: serverID)
                throw error
            }
            settings.rememberRoute(trip.routeID)
            settings.rememberVehicle(vehicle.id)
            try beginTracking(active, evaluator: evaluator)
        } catch {
            // The screens show a fixed sentence for each refusal, never the
            // server's words, so the cause is only here, and in the clear.
            log.error("could not start trip \(tripID) on vehicle \(vehicle.id): \(String(describing: error), privacy: .public)")
            if case .starting = phase { phase = .idle }
            throw error
        }
    }

    /// Sends the end of every trip this driver ended on this phone only, in
    /// the order they were ended: before a start, which the server would
    /// refuse while the trip is open, before a sign-out, the last moment this
    /// driver's token works, and before the first page of My trips, which
    /// lists a trip only once it has ended (`sendKeptEnds`). Each is forgotten
    /// as soon as its own end is confirmed, and a 404 confirms it too. If one
    /// cannot be sent, ``TripSessionError/previousTripNotEnded`` is thrown, or
    /// the 401 itself when the sign-in has ended, and the rest are kept: a
    /// start is refused, a sign-out goes on without them, and My trips only
    /// logs it. Other drivers' ends wait for that driver's own next start,
    /// sign-out or My trips: their open trips do not block this driver's. Ends
    /// owed to another server wait until the driver signs in there again.
    private func sendPendingEnds(_ api: any TrackerAPI) async throws {
        // Only one caller drains pending ends at a time so concurrent triggers
        // (such as My trips, Start, and Sign out) do not send duplicates or
        // overwrite each other's store updates across await points.
        let generation = sessionGeneration
        try await acquirePendingEndsTurn()
        defer { releasePendingEndsTurn() }

        guard generation == sessionGeneration else { return }

        let pending = try store.loadPendingEnds()
        for pendingEnd in pending where pendingEnd.isOwed(to: settings.serverURLString)
            && pendingEnd.driverEmail.caseInsensitiveCompare(settings.email) == .orderedSame {
            guard generation == sessionGeneration else { return }
            do {
                try await api.endTrip(id: pendingEnd.serverTripID, endedAt: pendingEnd.endedAt)
                log.notice("sent the end of trip \(pendingEnd.serverTripID), which was ended on this phone only")
            } catch APIError.status(404, _) {
                log.notice("the server had no open trip \(pendingEnd.serverTripID) to end; forgetting its pending end")
            } catch {
                log.error("could not send the end of trip \(pendingEnd.serverTripID), which was ended on this phone only: \(String(describing: error), privacy: .public)")
                // The client has already tried a refresh, so the sign-in is
                // over: the caller sends the driver to sign in again, which
                // checking the connection would never fix.
                if case APIError.status(401, _) = error { throw error }
                throw TripSessionError.previousTripNotEnded
            }
            var remaining = try store.loadPendingEnds()
            remaining.removeAll { $0 == pendingEnd }
            try store.savePendingEnds(remaining)
        }
    }

    private func acquirePendingEndsTurn() async throws {
        while isSendingPendingEnds {
            try Task.checkCancellation()
            let id = nextPendingEndsWaiterID
            nextPendingEndsWaiterID += 1
            try await withTaskCancellationHandler {
                try await withCheckedThrowingContinuation { (continuation: CheckedContinuation<Void, any Error>) in
                    if Task.isCancelled {
                        continuation.resume(throwing: CancellationError())
                    } else {
                        pendingEndsWaiters[id] = continuation
                    }
                }
            } onCancel: {
                Task { @MainActor [weak self] in
                    self?.pendingEndsWaiters.removeValue(forKey: id)?.resume(throwing: CancellationError())
                }
            }
        }
        try Task.checkCancellation()
        isSendingPendingEnds = true
    }

    private func releasePendingEndsTurn() {
        isSendingPendingEnds = false
        let waiters = pendingEndsWaiters
        pendingEndsWaiters = [:]
        for waiter in waiters.values {
            waiter.resume()
        }
    }

    /// `sendPendingEnds` for My trips, where a failure goes no further than
    /// the log: the ends wait for the next start or sign-out.
    private func sendKeptEnds(_ api: any TrackerAPI) async {
        do {
            try await sendPendingEnds(api)
        } catch {
            log.notice("could not send the trips ended on this phone before listing the driver's trips; they wait for this driver's next start: \(String(describing: error), privacy: .public)")
        }
    }

    /// Asks for what is missing, once each, and throws if a trip still could
    /// not get precise positions. The phase is already `.starting`, so the run
    /// lists stay disabled while a prompt is up.
    private func requireLocationAccess() async throws {
        var state = locationAccess.current()
        if state == .notDetermined { state = await locationAccess.request() }
        if state == .approximateOnly { state = await locationAccess.requestPrecise() }
        let refusal: TripSessionError
        switch state {
        case .allowed: return
        case .notDetermined: refusal = .locationNotAsked
        case .denied, .restricted: refusal = .locationDenied
        case .servicesOff: refusal = .locationServicesOff
        case .approximateOnly: refusal = .preciseLocationOff
        }
        log.notice("refusing to start a trip: location access is \(String(describing: state))")
        throw refusal
    }

    /// Restarts location delivery: for a trip a relaunch found in the store
    /// (`.paused`), or after the location stream itself ended (`.active`
    /// with `streamEnded`). Neither case makes a server call. Called from the
    /// foreground, or from a background relaunch through
    /// `resumeAfterBackgroundLaunch()`, which is the one time iOS lets the
    /// session be recreated without the app on screen. A paused trip that
    /// `resumeNeedsSignIn` stays paused.
    func resume() {
        guard !isSigningOut else { return }
        switch phase {
        case .paused where resumeNeedsSignIn:
            log.notice("not resuming: the trip is open on another server than the one signed in to")
        case .paused(let active):
            guard let evaluator = AdherenceEvaluator(trip: active.trip) else {
                // A trip we cannot judge adherence for is one we cannot
                // resume; end it locally rather than leaving a dead entry in
                // the store that would just fail the same way every launch.
                try? store.clear()
                phase = .idle
                return
            }
            resume(active, evaluator: evaluator)
        case .active(let active) where streamEnded:
            guard let evaluator = AdherenceEvaluator(trip: active.trip) else { return }
            resume(active, evaluator: evaluator)
        default:
            return
        }
    }

    /// Carries on the stored trip when iOS relaunched the app in the background
    /// after terminating it mid-trip (memory pressure or a crash), if it was
    /// reporting then: a trip the driver was left to resume stays paused, as
    /// iOS also launches the app in the background for other work. No one can
    /// see Resume your trip? then, and waiting for the driver to open the app
    /// would drop the bus from the feed. Core Location lets an app that had a
    /// background session recreate it at such a launch; if it refuses, the
    /// status turns `.needsForeground` and the driver is alerted. A trip that
    /// can't be carried on here (open on another server, say) stays paused,
    /// and the driver is alerted to open the app. One `resume()` drops as
    /// unusable is gone, so there is nothing to ask them to resume. A launch
    /// the driver makes still asks, so this is never called for one.
    func resumeAfterBackgroundLaunch() {
        if case .signedOut = phase {
            // The sign-in ran out while the app was closed, so the stored trip
            // was not taken up. It is still this driver's if the email
            // matches, and the next sign-in returns to it.
            if let stored = try? store.load(),
               stored.driverEmail.caseInsensitiveCompare(settings.email) == .orderedSame,
               store.loadReporting(for: stored.serverTripID) {
                log.notice("a background relaunch found a stored trip but no usable sign-in; asking the driver to sign in")
                alerts?.signInToResume()
            }
            return
        }
        guard case .paused = phase else { return }
        // A trip the driver was left to resume was not reporting when the app
        // ended, so iOS launching it for another reason, such as the upload of
        // kept reports, is no cause to start reporting.
        let wasReporting = wasReportingBeforeLaunch
        wasReportingBeforeLaunch = false
        guard wasReporting else {
            log.notice("a background launch found a stored trip that was not reporting; leaving it paused")
            return
        }
        resume()
        switch phase {
        case .active:
            return
        case .paused:
            log.notice("a background relaunch could not carry on the stored trip; asking the driver to open the app")
            alerts?.tripNeedsResume()
        default:
            log.notice("a background relaunch found a stored trip it could not carry on, and it is no longer open on this phone")
        }
    }

    /// Resumes tracking, or — if the account has gone in the meantime — says
    /// so: without a server there is nothing to report to, and signed out is
    /// the truthful state to show rather than a trip that silently sends
    /// nothing.
    private func resume(_ active: ActiveTrip, evaluator: AdherenceEvaluator) {
        do {
            try beginTracking(active, evaluator: evaluator)
        } catch {
            log.error("cannot resume without a signed-in account: \(String(describing: error), privacy: .public)")
            phase = .signedOut
        }
    }

    /// Ends the trip on the server, then stops tracking. Proceeds only from
    /// `.active`/`.paused`; a second call while one is already `.ending` (or
    /// any other phase) is a no-op, so `end()` is never sent twice at once.
    /// If the server cannot be reached the trip stays active and the error is
    /// thrown; the driver can retry or `endLocally()`. A 404 is not a failure:
    /// the server has no open trip under that id, so an earlier end got
    /// through and only its reply was lost, or a dispatcher ended it. If
    /// something else (namely `endLocally()`) already moved the phase on while
    /// the request was in flight, that change is left alone rather than
    /// resurrected.
    ///
    /// A 401 is thrown like any other failure, after the phase is put back.
    /// Ending an active trip, it also marks reporting `.authExpired` through
    /// `LocationReporter.markAuthExpired()`, so the driver is asked to sign in
    /// again while tracking goes on. A paused trip has no reporter to mark:
    /// the caller's `handleIfUnauthorized` signs the phone out, keeping the
    /// paused trip in the store for the next sign-in.
    func end() async throws {
        let before: Phase
        switch phase {
        case .active, .paused:
            before = phase
        default:
            return
        }
        guard let active = activeTrip else { return }
        // A trip open on another server cannot be ended through the signed-in
        // client: it would hit the wrong host, and a 404 there would drop a
        // live trip.
        if let tripServer = active.serverURL, !isSameServer(tripServer.absoluteString, settings.serverURLString) {
            throw TripSessionError.notSignedIn
        }
        guard let api else { return }
        let startedGeneration = sessionGeneration
        let reportingBefore = reporting
        phase = .ending(active)
        do {
            try await api.endTrip(id: active.serverTripID)
        } catch APIError.status(404, _) {
            log.notice("the server had no open trip \(active.serverTripID) to end; treating it as ended")
        } catch {
            if phase == .ending(active) {
                phase = before
                if case APIError.status(401, _) = error, startedGeneration == sessionGeneration {
                    reporter?.markAuthExpired()
                }
                // A stop that happened while the end was out raised no alert,
                // as the trip was ending then. It is running again, so say so.
                if case .active = phase, reporting != reportingBefore, Self.needsTheDriver(reporting) {
                    alerts?.reportingStopped(reporting)
                }
            }
            throw error
        }
        // `endLocally()` may have torn this trip down while the request was in
        // flight, and a new one could even have been started since; only the
        // phase this call set is ours to end.
        guard phase == .ending(active) else { return }
        stopTracking()
    }

    /// Stops tracking without waiting for the server. The end is remembered
    /// under the driver who started the trip and sent before that driver's
    /// next start, sign-out or first page of My trips (`sendPendingEnds`).
    func endLocally() {
        guard let active = activeTrip else { return }
        rememberEnd(of: active)
        stopTracking()
    }

    /// The driver asked to stop, so a failure to remember the end does not
    /// keep them on the trip; it is logged, and the trip stays open on the
    /// server.
    private func rememberEnd(of active: ActiveTrip) {
        do {
            var pending = try store.loadPendingEnds()
            let server = active.server(sessionServer: settings.serverURL)?.absoluteString ?? settings.serverURLString
            if !pending.contains(where: { $0.serverTripID == active.serverTripID && $0.isOwed(to: server) }) {
                pending.append(PendingTripEnd(serverTripID: active.serverTripID, driverEmail: active.driverEmail,
                                              serverURL: server, endedAt: now()))
                try store.savePendingEnds(pending)
            }
            log.notice("remembered the end of trip \(active.serverTripID) for the next start")
        } catch {
            log.error("could not remember the end of trip \(active.serverTripID); it stays open on the server: \(String(describing: error), privacy: .public)")
        }
    }

    // MARK: Kept reports

    /// The reports kept for want of a connection, waiting on the phone for
    /// the driver signed in, for the trip card.
    var reportsWaiting: ReportsWaiting {
        history?.waiting ?? ReportsWaiting()
    }

    /// Sends the reports kept for want of a connection while no trip is
    /// running, as the server takes them with no trip open: when a trip
    /// ends, after a sign-in, each time the app comes to the front, and when
    /// iOS runs the background task. During a trip each report that gets
    /// through takes a batch with it, so the drain stops once one starts.
    @discardableResult
    func sendKeptReports() -> Task<Void, Never>? {
        history?.drain { [weak self] in
            guard let self, reporter == nil else { return nil }
            return api
        }
    }

    // MARK: Tracking

    private func beginTracking(_ active: ActiveTrip, evaluator: AdherenceEvaluator) throws {
        reporter?.stop()
        reporter = nil
        guard let api else { throw TripSessionError.notSignedIn }
        self.evaluator = evaluator
        // What a background relaunch after iOS ends the app goes by: only a
        // trip that was reporting is carried on without the driver.
        do {
            try store.saveReporting(true, for: active.serverTripID)
        } catch {
            log.error("could not keep that the trip is reporting: \(String(describing: error), privacy: .public)")
        }
        // A fresh trip has no count kept, so it starts at 0.
        reporter = LocationReporter(api: api, now: now, sent: store.loadSent(for: active.serverTripID),
                                    history: history) { [weak self] in
            // A send finishes long after the fix that started it was handed
            // over, so its outcome has to be published when it lands.
            self?.refreshReporting()
        }
        gpsAvailable = true
        needsForeground = false
        accessProblem = nil
        streamEnded = false
        // Added to those in hand: one that could not be written holds for as
        // long as the app runs.
        marks.formUnion(store.loadMarks(for: active.serverTripID))
        arrival = LastStopArrival(evaluator: evaluator, marksBefore: marks)
        finishedRun = nil
        // Resuming a trip whose stream died leaves the previous session open;
        // Core Location keeps it alive until it is invalidated.
        backgroundHandle?.invalidate()
        backgroundHandle = locations.beginBackgroundActivity()
        // A second subscription must not run alongside the first: the old one
        // would keep feeding this session fixes it has already moved past.
        streamTask?.cancel()
        streamGeneration += 1
        let generation = streamGeneration
        let stream = locations.updates()
        streamTask = Task { [weak self] in
            do {
                for try await sample in stream {
                    guard let self else { return }
                    self.handle(sample, active: active)
                }
                self?.markStreamEnded(active, generation: generation)
            } catch {
                self?.markStreamEnded(active, generation: generation)
            }
        }
        stillTask?.cancel()
        standingStill = false
        lastFixAt = nil
        let wait = waitWhileStill
        stillTask = Task { [weak self] in
            while true {
                do {
                    try await wait(.seconds(Self.standingStillInterval))
                } catch {
                    return
                }
                guard let self, !Task.isCancelled else { return }
                self.reportStandingStill(active)
            }
        }
        phase = .active(active)
        alerts?.reportingRecovered()
        refreshReporting()
    }

    private func stopTracking() {
        if marks.contains(.reachedLastStop), let activeTrip { finishedRun = FinishedRun(activeTrip) }
        marks = []
        streamTask?.cancel()
        streamTask = nil
        stillTask?.cancel()
        stillTask = nil
        standingStill = false
        lastFixAt = nil
        backgroundHandle?.invalidate()
        backgroundHandle = nil
        reporter?.stop()
        reporter = nil
        evaluator = nil
        arrival = nil
        latest = nil
        latestOnRoute = nil
        gpsAvailable = true
        needsForeground = false
        accessProblem = nil
        streamEnded = false
        do {
            try store.clear()
        } catch {
            log.error("failed to clear the stored active trip: \(String(describing: error), privacy: .public)")
        }
        phase = .idle
        alerts?.reportingRecovered()
        refreshReporting()
        sendKeptReports()
    }

    private func handle(_ sample: LocationSample, active: ActiveTrip) {
        // A sample whose fix is too coarse to place the bus on a street is no
        // position at all (spec §8): the map holds the last good one and the
        // driver is told Precise Location is off, rather than being shown, and
        // riders being sent, a guess that could be a block out.
        var dropsFix = false
        switch sample.diagnostic {
        case .authorizationDenied:
            if accessProblem != .locationDenied { log.warning("location access was turned off during a trip") }
            accessProblem = .locationDenied
        case .locationUnavailable:
            gpsAvailable = false
        case .insufficientlyInUse:
            needsForeground = true
        case .accuracyLimited:
            if accessProblem != .preciseLocationOff { log.warning("Precise Location was turned off during a trip") }
            accessProblem = .preciseLocationOff
            dropsFix = true
        case nil:
            break
        }
        // A fix coarser than `maxFixAccuracy` is no position either. Core
        // Location does not call that unavailable, so it is said here: No
        // GPS, until a good fix clears it. A fix with no accuracy (negative)
        // is used, as the server takes a report without one.
        if let fix = sample.fix, fix.horizontalAccuracy > Self.maxFixAccuracy {
            gpsAvailable = false
            dropsFix = true
        }
        standingStill = sample.isStationary
        if !dropsFix, let fix = sample.fix, let evaluator, let reporter {
            lastFixAt = now()
            // A fix ends what earlier samples said was wrong, not what its
            // own sample says alongside it, which would otherwise show as
            // fixed and let a still phone resend through it (#950).
            if sample.diagnostic != .locationUnavailable { gpsAvailable = true }
            if sample.diagnostic != .insufficientlyInUse { needsForeground = false }
            if sample.diagnostic != .authorizationDenied { accessProblem = nil }
            let judged = evaluator.evaluate(fix, previous: latestOnRoute)
            latest = judged
            if judged.isOnRoute { latestOnRoute = judged }
            arrival?.onFix(judged)
            gain(arrival?.marks ?? [])
            // Not awaited: the send runs on its own so the fixes behind it
            // keep reaching the map (spec §8).
            reporter.report(fix, vehicleID: active.vehicle.id, gtfsTripID: active.trip.id,
                            routeID: active.trip.routeID, startDate: active.trip.serviceDate)
        }
        refreshReporting()
    }

    /// Sends the last position again while the phone stands still. Core
    /// Location pauses its updates then, so a vehicle waiting at a terminal
    /// or in traffic would send nothing, set off "Gone quiet" for dispatch
    /// and leave the feed. It is stamped now: the server turns down a
    /// timestamp over five minutes old, and keeps a vehicle in the feed from
    /// the latest report it receives. Each one that gets through also takes
    /// a batch of the reports kept while there was no connection. Never
    /// while the signal or location access is lost, when the last position
    /// may no longer be where the vehicle is.
    private func reportStandingStill(_ active: ActiveTrip) {
        guard standingStill, activeTrip == active, !streamEnded, gpsAvailable, !needsForeground,
              accessProblem == nil, let reporter, let fix = latest?.fix, let lastFixAt,
              now().timeIntervalSince(lastFixAt) >= Self.standingStillInterval else { return }
        let still = LocationFix(latitude: fix.latitude, longitude: fix.longitude,
                                horizontalAccuracy: fix.horizontalAccuracy, speed: 0, course: fix.course,
                                timestamp: now())
        reporter.report(still, vehicleID: active.vehicle.id, gtfsTripID: active.trip.id,
                        routeID: active.trip.routeID, startDate: active.trip.serviceDate)
        refreshReporting()
    }

    /// The stream ended (thrown or finished) while this trip was still the
    /// one in hand. The phase does not matter: a stream that dies during
    /// `.ending` must still show as lost if that end then fails and the phase
    /// is restored. A trip that is already gone, or a stream a later
    /// `beginTracking` has already replaced, is ignored.
    private func markStreamEnded(_ active: ActiveTrip, generation: Int) {
        guard generation == streamGeneration, activeTrip == active else { return }
        streamEnded = true
        needsForeground = false
        refreshReporting()
    }

    private func refreshReporting() {
        let before = reporting
        updateReporting()
        guard reporting != before else { return }
        // Only the statuses the driver must open the app for, and only on
        // the change: one alert per stop, not one per fix. A change from one
        // of them to another replaces the alert; leaving them takes it down.
        if case .active = phase, Self.needsTheDriver(reporting) {
            alerts?.reportingStopped(reporting)
        } else if Self.needsTheDriver(before) {
            alerts?.reportingRecovered()
        }
    }

    /// The statuses only the driver can fix, by opening the app: resuming, or
    /// signing in again. A 401 reaches the reporter only once the token could
    /// not be renewed, so `.authExpired` needs them too.
    private static func needsTheDriver(_ status: ReportingStatus) -> Bool {
        status == .needsForeground || status == .locationLost || status == .authExpired
    }

    private func updateReporting() {
        if let reporter, reporter.fixesSent != fixesSent {
            fixesSent = reporter.fixesSent
            keepSent()
        }
        let sent = Self.status(for: reporter?.problem ?? .none)
        // Signed out comes before the location problems: a driver who is
        // signed out and has also lost the stream has to sign in before
        // Resume can do anything, so Sign in shows first, and Location
        // stopped once they have (DESIGN-iOS §4.7.2).
        if sent == .authExpired {
            reporting = .authExpired
        } else if streamEnded {
            reporting = .locationLost
        } else if needsForeground {
            reporting = .needsForeground
        } else if let accessProblem {
            reporting = accessProblem
        } else if !gpsAvailable {
            reporting = .noGPS
        } else {
            reporting = sent
        }
    }

    /// Writes the trip's marks down when it gains one, so a relaunch still has
    /// them. A failed write costs only the mark, never the trip.
    private func gain(_ gained: TripMarks) {
        guard !marks.isSuperset(of: gained), let active = activeTrip else { return }
        marks.formUnion(gained)
        do {
            try store.saveMarks(marks, for: active.serverTripID)
        } catch {
            log.error("could not keep the marks of trip \(active.serverTripID): \(String(describing: error), privacy: .public)")
        }
    }

    /// Writes the count down as it changes, so a relaunch carries on from it
    /// (P44). A failed write costs only the count, never the trip.
    private func keepSent() {
        guard let active = activeTrip else { return }
        do {
            try store.saveSent(fixesSent, for: active.serverTripID)
        } catch {
            log.error("could not keep the sent count of trip \(active.serverTripID): \(String(describing: error), privacy: .public)")
        }
    }

    /// The reporter's send problem as the driver sees it.
    private static func status(for problem: ReportingProblem) -> ReportingStatus {
        switch problem {
        case .none: .connected
        case .noNetwork: .noNetwork
        case .authExpired: .authExpired
        case .clockSkew: .clockSkew
        case .refused: .refused
        case .serverError: .serverError
        }
    }

    /// The agency's privacy policy link, from the server signed in. Nil when it
    /// gives none, when it is older than the link and answers 404, when it
    /// can't be reached, and when the link is not https: it opens in the
    /// browser as it is.
    func privacyPolicyLink() async -> URL? {
        guard let api else { return nil }
        do {
            return try await api.agency().privacyPolicyURL.flatMap(PrivacyPolicy.httpsLink)
        } catch APIError.status(404, _) {
            return nil
        } catch {
            log.notice("no privacy policy link: \(String(describing: error), privacy: .public)")
            return nil
        }
    }

    /// Changes the driver's password. The server signs out every other phone
    /// signed in as them, and this one stays signed in: its next request
    /// refreshes the access token the change ended. A 401 is the caller's,
    /// as for the pickers' loads (`handleIfUnauthorized`).
    func changePassword(current: String, new: String) async throws {
        do {
            try await requireAPI().changePassword(current: current, new: new)
        } catch {
            log.error("could not change the password: \(String(describing: error), privacy: .public)")
            throw error
        }
    }

    private func requireAPI() throws -> any TrackerAPI {
        guard let api else { throw TripSessionError.notSignedIn }
        return api
    }
}
