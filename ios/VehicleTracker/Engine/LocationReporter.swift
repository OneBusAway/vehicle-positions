import Foundation
import Observation
import OSLog
import VehiclePositionsKit

/// A send-side problem the driver should see (spec §5.4). GPS availability is
/// the session's to judge; this is only about reaching the server.
nonisolated enum ReportingProblem: Sendable, Equatable {
    /// `refused` is the server turning reports down with a 403 (not assigned,
    /// vehicle deactivated) or a 409 (no active trip, or a trip mismatch).
    /// The driver cannot fix it from the phone; dispatch can.
    /// `serverError` is any other refusal the driver cannot fix: a 5xx, or a
    /// 4xx other than those, an expired sign-in, the rate limit or the clock.
    /// The bus is not in the feed either way, so the banner must not stay green.
    case none, noNetwork, authExpired, clockSkew, refused, serverError
}

/// Sends fixes to `POST /api/v1/locations`, one at a time, no more often than
/// the server accepts. A report that fails for want of a connection, or that
/// the proxy answers for a server that is down (`serverUnreachable`), is kept
/// for location history, and one batch of those goes after each report that
/// gets through; any other the server turns down is dropped. A copy of the
/// Android app's `TripReporter` rules so both clients behave the same.
@MainActor @Observable
final class LocationReporter {
    /// The server allows one report per five seconds per driver.
    static let minimumInterval: TimeInterval = 5
    /// Consecutive timestamp rejections before the clock is blamed.
    static let clockSkewThreshold = 3
    /// What the proxy in front of the server (docs/deployment.md, section 7)
    /// answers when the server is down or too slow: the server never sends
    /// these on this endpoint itself. The report is kept, as one that fails
    /// for want of a connection is: the server didn't take it, or took it
    /// without the phone hearing so, and the history upload is stored once.
    static let serverUnreachable: Set<Int> = [502, 503, 504]

    private(set) var fixesSent = 0
    private(set) var problem: ReportingProblem = .none

    private let api: any TrackerAPI
    private let now: () -> Date
    /// Read at each report, so every report carries the choice standing when
    /// its fix came in.
    private let occupancy: OccupancyChoice
    /// Called after every send outcome, so the session can republish its
    /// reporting status without having waited for the POST.
    private let onChange: @MainActor () -> Void
    /// Where a report that could not reach the server is kept, and what
    /// uploads it. Without one it is dropped.
    private let history: HistoryUploader?
    private let serverTripID: Int64?
    private let onSent: @MainActor () -> Void
    private var lastSentAt: Date?
    private var consecutiveTimestampRejects = 0
    /// Incremented whenever reporting enters `.authExpired` and whenever a new
    /// token is saved. A report started under an earlier value says
    /// nothing about the session as it is now, so it leaves `problem` and the
    /// timestamp run alone when it finishes late.
    private var authGeneration = 0
    /// True from the moment a send is handed to its task until that task has
    /// recorded its outcome. Only one report is ever in flight.
    private var isSending = false
    private var isStopped = false
    private var sendTask: Task<Void, Never>?
    /// Every send task still running (including one finishing a history upload
    /// after `post` cleared `isSending` and a later live report replaced `sendTask`).
    private var activeTasks: [UUID: Task<Void, Never>] = [:]
    private let log = Logger(subsystem: "org.onebusaway.vehicletracker", category: "reporter")

    /// `sent` is how many reports of this trip the server already accepted,
    /// before a relaunch: the count carries on from there.
    init(api: any TrackerAPI, now: @escaping () -> Date, sent: Int = 0, serverTripID: Int64? = nil,
         occupancy: OccupancyChoice = .shared, history: HistoryUploader? = nil,
         onSent: @escaping @MainActor () -> Void = {}, onChange: @escaping @MainActor () -> Void = {}) {
        self.api = api
        self.now = now
        self.occupancy = occupancy
        fixesSent = sent
        self.serverTripID = serverTripID
        self.history = history
        self.onSent = onSent
        self.onChange = onChange
    }

    /// Hands the fix to a send that runs on its own, so a slow POST never
    /// holds up the fixes behind it (spec §8). Returns whether a send was
    /// started: `false` when one went out less than five seconds ago, or when
    /// one is still in flight. The outcome lands in `problem` and `fixesSent`
    /// later, and `onChange` fires when it does.
    @discardableResult
    func report(_ fix: LocationFix, vehicleID: String, gtfsTripID: String,
                routeID: String = "", startDate: String = "") -> Bool {
        guard !isStopped else { return false }
        let at = now()
        // Only a clock that has gone forward since the last report says how
        // long ago that was. Set back, as "Phone clock wrong" asks of one
        // that runs fast, it would hold every report until it passed the
        // last one's time again.
        if let last = lastSentAt, (0..<Self.minimumInterval).contains(at.timeIntervalSince(last)) {
            return false
        }
        // A send still in flight means the network, not the throttle, is the
        // limit; queueing behind it would only pile up stale positions. If
        // that send fails for want of a connection, its own report is kept.
        if isSending {
            return false
        }
        lastSentAt = at

        let report = LocationReport(
            vehicleID: vehicleID, tripID: gtfsTripID,
            latitude: fix.latitude, longitude: fix.longitude,
            bearing: (0...360).contains(fix.course) ? fix.course : nil,
            // Core Location gives -1 for a speed it does not know. Sent as 0
            // it would say the vehicle is standing still, so it is left out.
            speed: fix.speed >= 0 ? fix.speed : nil,
            accuracy: fix.horizontalAccuracy >= 0 ? fix.horizontalAccuracy : nil,
            timestamp: Int64(fix.timestamp.timeIntervalSince1970),
            routeID: routeID.isEmpty ? nil : routeID,
            startDate: startDate.isEmpty ? nil : startDate,
            occupancyStatus: occupancy.occupancy(tripID: gtfsTripID, serviceDate: startDate)
        )
        let owner = history?.currentOwner
        let startedAuthGeneration = authGeneration
        let taskID = UUID()
        isSending = true
        let task = Task { [weak self] in
            defer { self?.activeTasks[taskID] = nil }
            await self?.send(report, owner: owner, startedAuthGeneration: startedAuthGeneration)
        }
        activeTasks[taskID] = task
        sendTask = task
        return true
    }

    /// The report first, and only once the server has taken it, one batch of
    /// those kept while there was no connection. The batch is not part of the
    /// report: the next fix can go while it is out.
    private func send(_ report: LocationReport, owner: OfflineFixQueue.Owner?, startedAuthGeneration: Int) async {
        guard !isStopped, !Task.isCancelled else { return }
        guard await post(report, owner: owner, startedAuthGeneration: startedAuthGeneration), !isStopped, !Task.isCancelled else { return }
        if let history, let owner {
            await history.uploadIfIdle(through: api, expectedOwner: owner)
        }
    }

    /// Returns whether the server took `report`.
    private func post(_ report: LocationReport, owner: OfflineFixQueue.Owner?, startedAuthGeneration: Int) async -> Bool {
        defer {
            isSending = false
            if !isStopped {
                onChange()
            }
        }
        do {
            try await api.postLocation(report)
            guard !isStopped, !Task.isCancelled else { return false }
            fixesSent += 1
            if startedAuthGeneration == authGeneration {
                consecutiveTimestampRejects = 0
                problem = .none
            }
            onSent()
            return true
        } catch is CancellationError {
            return false
        } catch let APIError.status(code, message) where code == 400 && message.contains("timestamp") {
            guard !isStopped, !Task.isCancelled else { return false }
            // Only a run of consecutive timestamp rejections blames the
            // clock; anything else in between (success or another error)
            // starts the count over.
            guard startedAuthGeneration == authGeneration else { return false }
            consecutiveTimestampRejects += 1
            if consecutiveTimestampRejects >= Self.clockSkewThreshold {
                problem = .clockSkew
            }
        } catch let APIError.status(code, message) {
            guard !isStopped, !Task.isCancelled else { return false }
            // A late failure still gets logged and, where it applies, kept
            // for history; it just doesn't change what the driver is shown.
            let isCurrent = startedAuthGeneration == authGeneration
            if isCurrent {
                consecutiveTimestampRejects = 0
            }
            switch code {
            case 401:
                if isCurrent {
                    authGeneration &+= 1
                    problem = .authExpired
                }
            case 429:
                break // rate-limited: drop silently, keep the current status
            case 403, 409:
                // Every report is refused until dispatch fixes the vehicle or
                // the trip, so say so rather than stay green.
                log.warning("location report refused with HTTP \(code): \(message, privacy: .public)")
                if isCurrent { problem = .refused }
            case _ where Self.serverUnreachable.contains(code):
                log.warning("location report not sent: the proxy answered HTTP \(code) for the server; keeping it for history")
                if isCurrent { problem = .serverError }
                // Kept before the next report can start, as below, so the
                // queue keeps the order they were taken in.
                if let history, let owner {
                    await history.keep(report, for: owner, serverTripID: serverTripID)
                }
            default:
                log.warning("dropping location report after HTTP \(code): \(message, privacy: .public)")
                if isCurrent { problem = .serverError }
            }
        } catch {
            guard !isStopped, !Task.isCancelled else { return false }
            log.warning("location report not sent after transport failure: \(String(describing: error), privacy: .public)")
            if startedAuthGeneration == authGeneration {
                consecutiveTimestampRejects = 0
                problem = .noNetwork
            }
            // Too late for the realtime feed by the time it could go, but
            // still where the vehicle was. Kept before the next report can
            // start, so the queue keeps the order they were taken in.
            if let history, let owner {
                await history.keep(report, for: owner, serverTripID: serverTripID)
            }
        }
        return false
    }

    /// Awaits the send currently in flight, if any, and the batch of kept
    /// reports that follows it. For tests: nothing in the app waits on a
    /// report.
    func waitForInFlightSend() async {
        await sendTask?.value
        for task in Array(activeTasks.values) {
            await task.value
        }
    }

    /// Cancels any send in flight and stops accepting new reports so an
    /// unfinished request cannot commit state or write to history after the
    /// trip or session ends.
    func stop() {
        guard !isStopped else { return }
        isStopped = true
        isSending = false
        for task in activeTasks.values {
            task.cancel()
        }
    }

    /// The new token is saved: from here on, a report that was already out
    /// says nothing about this sign-in, so it no longer changes the status,
    /// and the run of timestamp rejections it belonged to starts over. Called
    /// when the token is saved rather than when the problem is cleared, as a
    /// report started in between uses the new token.
    func credentialsChanged() {
        authGeneration &+= 1
        consecutiveTimestampRejects = 0
    }

    /// Clears an auth problem the instant the driver signs in again, rather
    /// than waiting for the next accepted report to notice.
    func clearAuthProblem() {
        if problem == .authExpired {
            problem = .none
        }
    }

    /// Marks the session's auth as expired when a non-report call (such as
    /// ending the trip) receives a 401 while active tracking continues.
    func markAuthExpired() {
        guard !isStopped else { return }
        authGeneration &+= 1
        consecutiveTimestampRejects = 0
        guard problem != .authExpired else { return }
        problem = .authExpired
        onChange()
    }
}
