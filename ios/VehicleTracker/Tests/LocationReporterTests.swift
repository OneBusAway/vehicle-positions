import Foundation
import Testing
import VehiclePositionsKit
@testable import VehicleTracker

@Suite struct LocationReporterTests {
    let api = FakeTrackerAPI()
    let clock = ManualClock(start: TripFixtures.at(8, 0))

    func reporter() -> LocationReporter { LocationReporter(api: api, now: { clock.now }) }

    func fix(bearing: Double = 90, speed: Double = 8, accuracy: Double = 5) -> LocationFix {
        LocationFix(latitude: 47.6, longitude: -122.33, horizontalAccuracy: accuracy, speed: speed, course: bearing, timestamp: clock.now)
    }

    @Test func sendsTheFixAsAReport() async {
        let r = reporter()
        #expect(r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"))
        await r.waitForInFlightSend()
        #expect(api.posted.count == 1)
        let p = api.posted[0]
        #expect(p.vehicleID == "bus-1")
        #expect(p.tripID == "T1")
        #expect(p.bearing == 90)
        #expect(p.speed == 8)
        #expect(p.accuracy == 5)
        #expect(p.timestamp == Int64(TripFixtures.at(8, 0).timeIntervalSince1970))
        #expect(r.fixesSent == 1)
        #expect(r.problem == .none)
    }

    /// After a relaunch the count carries on from what was kept (P44).
    @Test func aReporterGivenACountCarriesOnFromIt() async {
        let r = LocationReporter(api: api, now: { clock.now }, sent: 142)
        #expect(r.fixesSent == 142)
        r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
        await r.waitForInFlightSend()
        #expect(r.fixesSent == 143)
    }

    @Test func dropsUnknownBearingSpeedAndAccuracy() async throws {
        let r = reporter()
        r.report(fix(bearing: -1, speed: -1, accuracy: -1), vehicleID: "bus-1", gtfsTripID: "T1")
        await r.waitForInFlightSend()
        let p = try #require(api.posted.first)
        #expect(p.bearing == nil)
        #expect(p.speed == nil, "Core Location's -1 is no speed at all, not a vehicle standing still")
        #expect(p.accuracy == nil)
        // Left out of the body, so the server keeps no speed and the feed gives none.
        let body = try #require(JSONSerialization.jsonObject(with: JSONCoding.encoder.encode(p)) as? [String: Any])
        #expect(body["speed"] == nil)
    }

    /// Standing still is a speed, and the feed should say so.
    @Test func aVehicleStandingStillReportsItsSpeed() async throws {
        let r = reporter()
        r.report(fix(speed: 0), vehicleID: "bus-1", gtfsTripID: "T1")
        await r.waitForInFlightSend()
        #expect(try #require(api.posted.first).speed == 0)
    }

    @Test func throttlesToOneReportPerFiveSeconds() async {
        let r = reporter()
        #expect(r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"))
        await r.waitForInFlightSend()
        clock.advance(2)
        #expect(!r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"))
        clock.advance(3)
        #expect(r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"))
        await r.waitForInFlightSend()
        #expect(api.posted.count == 2)
    }

    /// A vehicle deactivated or unassigned mid-shift, or a trip no longer active
    /// on the server: every report is refused, and the banner must say so.
    @Test func refusedReportsTurnTheBannerRed() async {
        let r = reporter()
        for (code, message) in [(403, "vehicle is inactive"), (409, "driver has no active trip on this vehicle")] {
            api.postError = APIError.status(code, message: message)
            r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
            await r.waitForInFlightSend()
            #expect(r.problem == .refused, "HTTP \(code)")
            clock.advance(5)
        }
        #expect(r.fixesSent == 0)

        api.postError = nil
        r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
        await r.waitForInFlightSend()
        #expect(r.problem == .none, "the next accepted report clears it")
    }

    @Test func mapsServerErrors() async {
        let r = reporter()
        api.postError = APIError.status(401, message: "invalid token")
        r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
        await r.waitForInFlightSend()
        #expect(r.problem == .authExpired)

        clock.advance(5)
        api.postError = APIError.status(429, message: "rate limit exceeded")
        r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
        await r.waitForInFlightSend()
        #expect(r.problem == .authExpired, "429 is dropped silently and leaves the status alone")

        clock.advance(5)
        api.postError = APIError.transport("offline")
        r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
        await r.waitForInFlightSend()
        #expect(r.problem == .noNetwork)

        clock.advance(5)
        api.postError = nil
        r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
        await r.waitForInFlightSend()
        #expect(r.problem == .none)
        #expect(r.fixesSent == 1)
    }

    @Test func serverErrorsTurnTheBannerRed() async {
        let r = reporter()
        r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
        await r.waitForInFlightSend()
        #expect(r.problem == .none)

        for (code, message) in [(500, "failed to save location"), (503, "service unavailable"), (400, "latitude must be between -90 and 90"), (404, "not found")] {
            clock.advance(5)
            api.postError = APIError.status(code, message: message)
            r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
            await r.waitForInFlightSend()
            #expect(r.problem == .serverError, "HTTP \(code)")
        }
        #expect(r.fixesSent == 1, "a refused report is not counted as sent")

        clock.advance(5)
        api.postError = nil
        r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
        await r.waitForInFlightSend()
        #expect(r.problem == .none, "the next accepted report clears it")
    }

    @Test func threeTimestampRejectsMeanClockSkew() async {
        let r = reporter()
        api.postError = APIError.status(400, message: "timestamp must be within 5 minutes of server time")
        for _ in 0..<2 {
            r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
            await r.waitForInFlightSend()
            clock.advance(5)
        }
        #expect(r.problem == .none)

        // An interleaved, unrelated server error breaks the run: the two
        // prior timestamp rejects no longer count toward the threshold.
        api.postError = APIError.status(500, message: "internal error")
        r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
        await r.waitForInFlightSend()
        clock.advance(5)

        api.postError = APIError.status(400, message: "timestamp must be within 5 minutes of server time")
        for _ in 0..<2 {
            r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
            await r.waitForInFlightSend()
            clock.advance(5)
        }
        #expect(r.problem == .serverError, "only two consecutive timestamp rejects since the 500 broke the run")

        r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
        await r.waitForInFlightSend()
        #expect(r.problem == .clockSkew)
        clock.advance(5)
        api.postError = nil
        r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
        await r.waitForInFlightSend()
        #expect(r.problem == .none)
    }

    /// "Phone clock wrong · Set automatic time": a clock that runs fast is put
    /// right by setting it back, and the last report then carries a later
    /// time than now. Taken for one sent less than five seconds ago, it would
    /// hold every report until the clock had passed that time again.
    @Test func aClockSetBackDoesNotHoldTheNextReport() async {
        let r = reporter()
        api.postError = APIError.status(400, message: "timestamp must be within 5 minutes of server time")
        for _ in 0..<3 {
            r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
            await r.waitForInFlightSend()
            clock.advance(5)
        }
        #expect(r.problem == .clockSkew)

        clock.advance(-600)
        api.postError = nil
        #expect(r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"), "the first fix after the clock was set back is sent")
        await r.waitForInFlightSend()
        #expect(r.problem == .none)
        #expect(r.fixesSent == 1)

        // The five seconds are counted from that report on.
        clock.advance(2)
        #expect(!r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"))
        clock.advance(3)
        #expect(r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"))
        await r.waitForInFlightSend()
        #expect(r.fixesSent == 2)
    }

    @Test func aFailedSendStillCountsForTheThrottle() async {
        let r = reporter()
        api.postError = APIError.transport("offline")
        #expect(r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"))
        await r.waitForInFlightSend()
        #expect(!r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"), "no clock advance: still inside the five-second window even though the first send failed")
        #expect(api.posted.count == 1)
    }

    /// A slow POST must not hold up the fix behind it: `report` hands the
    /// send over and returns, so the caller is never parked on the network.
    @Test func reportDoesNotWaitForTheSend() async {
        let r = reporter()
        #expect(r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"))
        #expect(api.posted.isEmpty, "the send has not run yet, and the caller already has control back")
        await r.waitForInFlightSend()
        #expect(api.posted.count == 1)
    }

    /// While a send is still out, a later fix is dropped rather than queued
    /// behind it — a position that old is no use by the time it would land.
    @Test func aSendInFlightBlocksTheNextReport() async {
        let r = reporter()
        #expect(r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"))
        clock.advance(10)
        #expect(!r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"), "the throttle window has passed, but the first send has not finished")
        await r.waitForInFlightSend()
        #expect(api.posted.count == 1)
        #expect(r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"), "once it lands, the next fix goes out")
        await r.waitForInFlightSend()
        #expect(api.posted.count == 2)
    }

    /// The feed keeps occupancy from the latest report alone, so while the
    /// driver has one set every report carries it, and once it is cleared
    /// they leave it out.
    @Test func everyReportCarriesTheTripsOccupancy() async throws {
        let name = "LocationReporterTests-\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: name))
        defer { defaults.removePersistentDomain(forName: name) }
        let choice = OccupancyChoice(defaults: defaults, settings: .signedIn(defaults))
        let r = LocationReporter(api: api, now: { clock.now }, occupancy: choice)
        func send() async {
            clock.advance(5)
            r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1", startDate: "20260902")
            await r.waitForInFlightSend()
        }

        await send()
        choice.choose(.full, tripID: "T1", serviceDate: "20260902")
        await send()
        await send()
        choice.choose(.full, tripID: "T1", serviceDate: "20260902")
        await send()
        #expect(api.posted.map(\.occupancyStatus) == [nil, .full, .full, nil])

        let body = { (i: Int) throws -> [String: Any] in
            try #require(JSONSerialization.jsonObject(with: JSONCoding.encoder.encode(api.posted[i])) as? [String: Any])
        }
        #expect(try body(1)["occupancy_status"] as? String == "FULL")
        #expect(try body(3)["occupancy_status"] == nil, "left out, not sent as null")
    }

    /// A choice made on another trip is not this one's.
    @Test func anotherTripsOccupancyIsNotSent() async throws {
        let name = "LocationReporterTests-\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: name))
        defer { defaults.removePersistentDomain(forName: name) }
        let choice = OccupancyChoice(defaults: defaults, settings: .signedIn(defaults))
        choice.choose(.full, tripID: "T0", serviceDate: "20260902")
        let r = LocationReporter(api: api, now: { clock.now }, occupancy: choice)
        r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1", startDate: "20260902")
        await r.waitForInFlightSend()
        #expect(try #require(api.posted.first).occupancyStatus == nil)
    }

    /// A phone handed on mid-day: the next driver on the same trip sends no
    /// occupancy until they choose one.
    @Test func theNextDriversReportsCarryNoOccupancy() async throws {
        let name = "LocationReporterTests-\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: name))
        defer { defaults.removePersistentDomain(forName: name) }
        let settings = AppSettings.signedIn(defaults)
        let choice = OccupancyChoice(defaults: defaults, settings: settings)
        choice.choose(.full, tripID: "T1", serviceDate: "20260902")
        let first = LocationReporter(api: api, now: { clock.now }, occupancy: choice)
        first.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1", startDate: "20260902")
        await first.waitForInFlightSend()

        settings.email = "ben@example.org"
        clock.advance(5)
        let next = LocationReporter(api: api, now: { clock.now }, occupancy: choice)
        next.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1", startDate: "20260902")
        await next.waitForInFlightSend()

        try #require(api.posted.count == 2)
        let body = { (i: Int) throws -> [String: Any] in
            try #require(JSONSerialization.jsonObject(with: JSONCoding.encoder.encode(api.posted[i])) as? [String: Any])
        }
        #expect(try body(0)["occupancy_status"] as? String == "FULL", "the driver who chose it sends it")
        #expect(try body(1)["occupancy_status"] == nil)
    }

    /// Stopping the reporter cancels any in-flight send, ignores its result
    /// or failure if it unwinds later, and refuses further fixes.
    @Test func stopCancelsInFlightSendWithoutUpdatingStateOrKeepingHistory() async throws {
        let directory = URL.temporaryDirectory.appending(path: "Application Support \(UUID().uuidString)")
        let defaultsName = "LocationReporterStopTests-\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: defaultsName))
        defer {
            try? FileManager.default.removeItem(at: directory)
            defaults.removePersistentDomain(forName: defaultsName)
        }
        let settings = AppSettings.signedIn(defaults)
        let queue = OfflineFixQueue(directory: directory)
        let ana = try #require(OfflineFixQueue.Owner(server: "https://transit.example.org", email: "ana@example.org"))
        let history = HistoryUploader(queue: queue, settings: settings, now: { clock.now },
                                      backgroundTasks: FakeBackgroundTaskScheduler())
        var changes = 0
        let r = LocationReporter(api: api, now: { clock.now }, history: history) { changes += 1 }

        let gate = ManualSleep()
        api.whilePosting = { try await gate.sleep(for: .zero) }
        api.postError = APIError.transport("offline")

        #expect(r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"))
        #expect(await eventually { gate.asked.count == 1 })

        r.stop()
        clock.advance(5)
        #expect(!r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"), "stopped reporter refuses further fixes")
        await r.waitForInFlightSend()

        #expect(r.fixesSent == 0)
        #expect(r.problem == .none)
        #expect(changes == 0)
        #expect(api.historyUploads.isEmpty)
        #expect(try await queue.oldest(10, for: ana).isEmpty)
    }

    /// Even if an in-flight POST completes without throwing CancellationError
    /// after `stop()`, the stopped reporter must neither commit success nor
    /// flush queued history.
    @Test func stopIgnoresInFlightSendThatFinishesNormally() async throws {
        let directory = URL.temporaryDirectory.appending(path: "Application Support \(UUID().uuidString)")
        let defaultsName = "LocationReporterStopFinishTests-\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: defaultsName))
        defer {
            try? FileManager.default.removeItem(at: directory)
            defaults.removePersistentDomain(forName: defaultsName)
        }
        let settings = AppSettings.signedIn(defaults)
        let queue = OfflineFixQueue(directory: directory)
        let ana = try #require(OfflineFixQueue.Owner(server: "https://transit.example.org", email: "ana@example.org"))
        try await queue.add(LocationReport(vehicleID: "bus-1", tripID: "T1", latitude: 47.6, longitude: -122.33,
                                           bearing: 90, speed: 8, accuracy: 5,
                                           timestamp: Int64(clock.now.timeIntervalSince1970) - 10), for: ana)
        let history = HistoryUploader(queue: queue, settings: settings, now: { clock.now },
                                      backgroundTasks: FakeBackgroundTaskScheduler())
        var changes = 0
        let r = LocationReporter(api: api, now: { clock.now }, history: history) { changes += 1 }

        var continuation: CheckedContinuation<Void, Never>?
        api.whilePosting = {
            await withCheckedContinuation { continuation = $0 }
        }

        #expect(r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"))
        #expect(await eventually { continuation != nil })

        r.stop()
        continuation?.resume()
        await r.waitForInFlightSend()

        #expect(r.fixesSent == 0)
        #expect(r.problem == .none)
        #expect(changes == 0)
        #expect(api.historyUploads.isEmpty)
        #expect(try await queue.oldest(10, for: ana).count == 1)
    }

    /// If another driver or server becomes active while a report is still in
    /// flight, its outcome neither writes to the new account's offline queue
    /// nor uploads the new account's queued fixes through the old API client.
    @Test func driverSwitchWhileInFlightNeitherKeepsNorUploadsUnderWrongOwner() async throws {
        let directory = URL.temporaryDirectory.appending(path: "Application Support \(UUID().uuidString)")
        let defaultsName = "LocationReporterOwnerTests-\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: defaultsName))
        defer {
            try? FileManager.default.removeItem(at: directory)
            defaults.removePersistentDomain(forName: defaultsName)
        }
        let settings = AppSettings.signedIn(defaults)
        let queue = OfflineFixQueue(directory: directory)
        let ana = try #require(OfflineFixQueue.Owner(server: "https://transit.example.org", email: "ana@example.org"))
        let ben = try #require(OfflineFixQueue.Owner(server: "https://transit.example.org", email: "ben@example.org"))
        let bensFix = LocationReport(vehicleID: "bus-2", tripID: "T2", latitude: 47.61, longitude: -122.34,
                                     bearing: 90, speed: 8, accuracy: 5,
                                     timestamp: Int64(clock.now.timeIntervalSince1970) - 10)
        try await queue.add(bensFix, for: ben)
        let history = HistoryUploader(queue: queue, settings: settings, now: { clock.now },
                                      backgroundTasks: FakeBackgroundTaskScheduler())

        // 1. Failure after account switch must not write Ana's fix under Ben.
        let r1 = LocationReporter(api: api, now: { clock.now }, history: history)
        var c1: CheckedContinuation<Void, Never>?
        api.whilePosting = { await withCheckedContinuation { c1 = $0 } }
        api.postError = APIError.transport("offline")
        #expect(r1.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"))
        #expect(await eventually { c1 != nil })

        settings.email = "ben@example.org"
        c1?.resume()
        await r1.waitForInFlightSend()
        #expect(try await queue.oldest(10, for: ana).isEmpty)
        #expect(try await queue.oldest(10, for: ben) == [bensFix])

        // 2. Success after account switch must not upload Ben's fixes via Ana's client.
        settings.email = "ana@example.org"
        clock.advance(5)
        let r2 = LocationReporter(api: api, now: { clock.now }, history: history)
        var c2: CheckedContinuation<Void, Never>?
        api.whilePosting = { await withCheckedContinuation { c2 = $0 } }
        api.postError = nil
        #expect(r2.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"))
        #expect(await eventually { c2 != nil })

        settings.email = "ben@example.org"
        c2?.resume()
        await r2.waitForInFlightSend()
        #expect(api.historyUploads.isEmpty)
        #expect(try await queue.oldest(10, for: ben) == [bensFix])
    }

    /// Report A's follow-up history upload can outlive `post` and overlap with
    /// report B five seconds later; `stop()` cancels both tasks, not only B.
    @Test func stopCancelsEarlierHistoryUploadAfterLaterSendStarted() async throws {
        let directory = URL.temporaryDirectory.appending(path: "Application Support \(UUID().uuidString)")
        let defaultsName = "LocationReporterMultiTaskStopTests-\(UUID().uuidString)"
        let defaults = try #require(UserDefaults(suiteName: defaultsName))
        defer {
            try? FileManager.default.removeItem(at: directory)
            defaults.removePersistentDomain(forName: defaultsName)
        }
        let settings = AppSettings.signedIn(defaults)
        let queue = OfflineFixQueue(directory: directory)
        let ana = try #require(OfflineFixQueue.Owner(server: "https://transit.example.org", email: "ana@example.org"))
        try await queue.add(LocationReport(vehicleID: "bus-1", tripID: "T1", latitude: 47.6, longitude: -122.33,
                                           bearing: 90, speed: 8, accuracy: 5,
                                           timestamp: Int64(clock.now.timeIntervalSince1970) - 10), for: ana)
        let history = HistoryUploader(queue: queue, settings: settings, now: { clock.now },
                                      backgroundTasks: FakeBackgroundTaskScheduler())
        let r = LocationReporter(api: api, now: { clock.now }, history: history)

        var historyContinuation: CheckedContinuation<Void, Never>?
        var historyCancelled = false
        api.whileUploadingHistory = {
            await withCheckedContinuation { historyContinuation = $0 }
            historyCancelled = Task.isCancelled
            try Task.checkCancellation()
        }
        #expect(r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"))
        #expect(await eventually { historyContinuation != nil })

        clock.advance(5)
        var postContinuation: CheckedContinuation<Void, Never>?
        var postCancelled = false
        api.whilePosting = {
            await withCheckedContinuation { postContinuation = $0 }
            postCancelled = Task.isCancelled
        }
        #expect(r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"))
        #expect(await eventually { postContinuation != nil })

        r.stop()
        historyContinuation?.resume()
        postContinuation?.resume()
        await r.waitForInFlightSend()

        #expect(historyCancelled)
        #expect(postCancelled)
        #expect(r.fixesSent == 1)
        #expect(api.historyUploads.isEmpty)
        #expect(try await queue.oldest(10, for: ana).count == 1)
    }

    /// Sends a report and holds it in flight, runs `meanwhile`, then lets it
    /// finish with `error`.
    private func finishLate(_ r: LocationReporter, with error: APIError, after meanwhile: () -> Void) async {
        var continuation: CheckedContinuation<Void, Never>?
        api.whilePosting = { await withCheckedContinuation { continuation = $0 } }
        api.postError = error
        #expect(r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"))
        #expect(await eventually { continuation != nil })

        meanwhile()

        api.whilePosting = nil
        continuation?.resume()
        await r.waitForInFlightSend()
    }

    /// The driver signed in again while the report was out, so its 401 is
    /// about the old token.
    @Test func lateRejectionDoesNotExpireANewSignIn() async {
        let r = reporter()
        r.markAuthExpired()
        await finishLate(r, with: .status(401, message: "expired")) { r.clearAuthProblem() }
        #expect(r.problem == .none)
    }

    @Test(arguments: [APIError.status(403, message: "vehicle is inactive"),
                      .status(409, message: "no active trip"),
                      .status(500, message: "internal error"),
                      .status(503, message: ""),
                      .transport("offline")])
    func lateFailureDoesNotHideAnExpiredSignIn(error: APIError) async {
        let r = reporter()
        await finishLate(r, with: error) { r.markAuthExpired() }
        #expect(r.problem == .authExpired)
    }

    @Test func lateFailureDoesNotChangeANewSessionsStatus() async {
        let r = reporter()
        r.markAuthExpired()
        await finishLate(r, with: .transport("offline")) { r.clearAuthProblem() }
        #expect(r.problem == .none)
    }

    /// The third timestamp rejection would blame the clock, but not when it
    /// belongs to a report from before the sign-in expired.
    @Test func lateTimestampRejectionDoesNotHideAnExpiredSignIn() async {
        let r = reporter()
        let rejection = APIError.status(400, message: "timestamp must be within 5 minutes of server time")
        api.postError = rejection
        for _ in 0..<2 {
            r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
            await r.waitForInFlightSend()
            clock.advance(5)
        }
        await finishLate(r, with: rejection) { r.markAuthExpired() }
        #expect(r.problem == .authExpired)
    }

    /// Timestamp rejections from before a sign-in expired or before the driver
    /// signed in again must not carry over to blame the clock after sign-in,
    /// even when a late report from the old session lands accepted in between.
    @Test func timestampRejectCountResetsWhenAuthGenerationAdvances() async {
        let rejection = APIError.status(400, message: "timestamp must be within 5 minutes of server time")
        let r = reporter()
        api.postError = rejection
        for _ in 0..<2 {
            r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
            await r.waitForInFlightSend()
            clock.advance(5)
        }

        // A late 2xx from the earlier generation lands across markAuthExpired + clearAuthProblem.
        var continuation: CheckedContinuation<Void, Never>?
        api.postError = nil
        api.whilePosting = { await withCheckedContinuation { continuation = $0 } }
        #expect(r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"))
        #expect(await eventually { continuation != nil })
        r.markAuthExpired()
        r.clearAuthProblem()
        api.whilePosting = nil
        continuation?.resume()
        await r.waitForInFlightSend()
        #expect(r.problem == .none)

        clock.advance(5)
        api.postError = rejection
        for _ in 0..<2 {
            r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
            await r.waitForInFlightSend()
            clock.advance(5)
        }
        #expect(r.problem == .none, "two rejections after sign-in still wait for the third")

        r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
        await r.waitForInFlightSend()
        #expect(r.problem == .clockSkew)

        // Each auth-generation boundary resets the count on its own as well.
        clock.advance(5)
        let afterExpired = reporter()
        for _ in 0..<2 {
            afterExpired.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
            await afterExpired.waitForInFlightSend()
            clock.advance(5)
        }
        afterExpired.markAuthExpired()
        afterExpired.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
        await afterExpired.waitForInFlightSend()
        #expect(afterExpired.problem == .authExpired)

        clock.advance(5)
        let afterClear = reporter()
        for _ in 0..<2 {
            afterClear.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
            await afterClear.waitForInFlightSend()
            clock.advance(5)
        }
        afterClear.clearAuthProblem()
        for _ in 0..<2 {
            afterClear.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1")
            await afterClear.waitForInFlightSend()
            clock.advance(5)
        }
        #expect(afterClear.problem == .none)
    }

    @Test func markAuthExpiredSetsProblemAndNotifiesUnlessStopped() {
        var changes = 0
        let r = LocationReporter(api: api, now: { clock.now }) { changes += 1 }
        r.markAuthExpired()
        #expect(r.problem == .authExpired)
        #expect(changes == 1)

        r.markAuthExpired()
        #expect(changes == 1)

        r.clearAuthProblem()
        #expect(r.problem == .none)

        r.stop()
        r.markAuthExpired()
        #expect(r.problem == .none)
        #expect(changes == 1)
    }

    /// An in-flight report started before a concurrent 401 still counts as
    /// accepted when it lands with 2xx, without clearing `.authExpired`. A
    /// subsequent report started with fresh credentials recovers `.none`, and a
    /// later 401 restores `.authExpired`.
    @Test func inFlightSuccessDoesNotClearAuthExpiredMarker() async {
        let r = reporter()
        var continuation: CheckedContinuation<Void, Never>?
        api.whilePosting = { await withCheckedContinuation { continuation = $0 } }
        #expect(r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"))
        #expect(await eventually { continuation != nil })

        r.markAuthExpired()
        #expect(r.problem == .authExpired)

        api.whilePosting = nil
        continuation?.resume()
        await r.waitForInFlightSend()
        #expect(r.fixesSent == 1)
        #expect(r.problem == .authExpired)

        clock.advance(5)
        #expect(r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"))
        await r.waitForInFlightSend()
        #expect(r.fixesSent == 2)
        #expect(r.problem == .none)

        clock.advance(5)
        api.postError = APIError.status(401, message: "expired")
        #expect(r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"))
        await r.waitForInFlightSend()
        #expect(r.problem == .authExpired)
    }
}

/// What the reporter keeps for location history when a report can't be sent
/// for want of a connection, and when it sends it.
@Suite struct LocationReporterHistoryTests {
    let api = FakeTrackerAPI()
    let clock = ManualClock(start: TripFixtures.at(8, 0))
    let directory = URL.temporaryDirectory.appending(path: "Application Support \(UUID().uuidString)")
    let defaultsName = "LocationReporterHistoryTests-\(UUID().uuidString)"
    var ana: OfflineFixQueue.Owner { OfflineFixQueue.Owner(server: "https://transit.example.org", email: "ana@example.org")! }

    /// A reporter whose uploader keeps reports in `directory`, for
    /// ana@example.org on https://transit.example.org, as a fresh launch
    /// would make it.
    func reporter(queueIn directory: URL? = nil) throws -> (LocationReporter, OfflineFixQueue) {
        let settings = AppSettings.signedIn(try #require(UserDefaults(suiteName: defaultsName)))
        let queue = OfflineFixQueue(directory: directory ?? self.directory)
        let history = HistoryUploader(queue: queue, settings: settings, now: { clock.now },
                                      backgroundTasks: FakeBackgroundTaskScheduler())
        return (LocationReporter(api: api, now: { clock.now }, history: history), queue)
    }

    func cleanUp() {
        try? FileManager.default.removeItem(at: directory)
        UserDefaults(suiteName: defaultsName)?.removePersistentDomain(forName: defaultsName)
    }

    func fix() -> LocationFix {
        LocationFix(latitude: 47.6, longitude: -122.33, horizontalAccuracy: 5, speed: 8, course: 90, timestamp: clock.now)
    }

    /// Sends a fix taken now, waits for it and its batch, then moves on five
    /// seconds, so the next one is due.
    func send(_ r: LocationReporter) async {
        #expect(r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1", routeID: "R1", startDate: "20260902"))
        await r.waitForInFlightSend()
        clock.advance(5)
    }

    @Test func aReportThatCannotBeSentForWantOfAConnectionIsKept() async throws {
        defer { cleanUp() }
        let (r, queue) = try reporter()
        api.postError = APIError.transport("The Internet connection appears to be offline.")
        await send(r)
        await send(r)

        #expect(r.problem == .noNetwork)
        #expect(r.fixesSent == 0)
        #expect(try await queue.oldest(10, for: ana) == api.posted, "each kept as it was posted, in order")
        #expect(api.historyUploads.isEmpty, "nothing goes until a report gets through")
    }

    /// A report the server turned down would be turned down again, and one
    /// the rate limit held back has the next one five seconds behind it.
    @Test(arguments: [400, 401, 403, 409, 429, 500])
    func aReportTheServerTurnsDownIsNotKept(status: Int) async throws {
        defer { cleanUp() }
        let (r, queue) = try reporter()
        api.postError = APIError.status(status, message: "refused")
        await send(r)

        #expect(api.posted.count == 1)
        #expect(try await queue.oldest(10, for: ana).isEmpty)
    }

    /// The connection is back: the live report goes first, and the reports
    /// kept while it was gone follow it as one batch.
    @Test func keptReportsGoOnceTheNextReportGetsThrough() async throws {
        defer { cleanUp() }
        let (r, queue) = try reporter()
        api.postError = APIError.transport("offline")
        await send(r)
        await send(r)
        let kept = api.posted

        var postedBeforeTheBatch: Int?
        api.whileUploadingHistory = { postedBeforeTheBatch = api.posted.count }
        api.postError = nil
        await send(r)

        #expect(r.fixesSent == 1)
        #expect(r.problem == .none)
        #expect(postedBeforeTheBatch == 3, "the live report went first")
        #expect(api.historyUploads == [LocationHistoryRequest(vehicleID: "bus-1", reports: kept)])
        #expect(try await queue.oldest(10, for: ana).isEmpty)
    }

    /// The batch is not part of the report: a slow one must not hold back
    /// the live fixes behind it.
    @Test func aLiveReportStillGoesWhileABatchIsOut() async throws {
        defer { cleanUp() }
        let (r, _) = try reporter()
        api.postError = APIError.transport("offline")
        await send(r)
        api.postError = nil
        let held = ManualSleep()
        // Only the first upload is held, so a second that should never have
        // been sent fails the test rather than hanging it.
        api.whileUploadingHistory = { if held.asked.isEmpty { try await held.sleep(for: .zero) } }

        #expect(r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"))
        #expect(await eventually { held.asked.count == 1 })
        clock.advance(5)
        #expect(r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"), "the batch out does not hold the report")
        #expect(await eventually { r.fixesSent == 2 })
        #expect(api.posted.count == 3)
        #expect(api.historyUploads.isEmpty, "the first batch is still out, and the second report started none")

        held.fire()
        #expect(await eventually { api.historyUploads.count == 1 })
    }

    /// A late failure leaves the status alone, but its fix is still history.
    @Test func aLateTransportFailureIsStillKept() async throws {
        defer { cleanUp() }
        let (r, queue) = try reporter()
        var continuation: CheckedContinuation<Void, Never>?
        api.whilePosting = { await withCheckedContinuation { continuation = $0 } }
        api.postError = APIError.transport("offline")
        #expect(r.report(fix(), vehicleID: "bus-1", gtfsTripID: "T1"))
        #expect(await eventually { continuation != nil })

        r.markAuthExpired()
        continuation?.resume()
        await r.waitForInFlightSend()

        #expect(r.problem == .authExpired)
        #expect(try await queue.oldest(10, for: ana) == api.posted)
    }

    @Test func nothingIsUploadedWhileReportsStillFail() async throws {
        defer { cleanUp() }
        let (r, _) = try reporter()
        api.postError = APIError.transport("offline")
        await send(r)
        api.postError = APIError.status(500, message: "failed to save location")
        await send(r)
        #expect(api.historyUploads.isEmpty)
    }

    /// The app is stopped with reports kept, and launched again: the next
    /// launch's queue reads them back, and its reporter sends them.
    @Test func keptReportsSurviveARelaunch() async throws {
        defer { cleanUp() }
        let (before, _) = try reporter()
        api.postError = APIError.transport("offline")
        await send(before)
        await send(before)
        let kept = api.posted

        let (after, queue) = try reporter()
        api.postError = nil
        await send(after)
        #expect(api.historyUploads == [LocationHistoryRequest(vehicleID: "bus-1", reports: kept)])
        #expect(try await queue.oldest(10, for: ana).isEmpty)
    }

    /// A full disk, say: the report is lost, and the trip goes on reporting.
    @Test func aReportThatCannotBeKeptIsLostNotTheTrip() async throws {
        defer { cleanUp() }
        // A file where the queue's folder should be, so nothing can be kept.
        let blocked = directory.appending(path: "blocked")
        try FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
        try Data().write(to: blocked)
        let (r, queue) = try reporter(queueIn: blocked)
        api.postError = APIError.transport("offline")
        await send(r)
        #expect(r.problem == .noNetwork)
        #expect(try await queue.oldest(10, for: ana).isEmpty)

        api.postError = nil
        await send(r)
        #expect(r.problem == .none)
        #expect(r.fixesSent == 1)
    }
}

/// A clock the test moves by hand.
@MainActor final class ManualClock {
    private(set) var now: Date
    init(start: Date) { now = start }
    func advance(_ seconds: TimeInterval) { now = now.addingTimeInterval(seconds) }
}
