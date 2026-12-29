import Foundation
import Testing
import VehiclePositionsKit
@testable import VehicleTracker

@Suite struct HistoryUploaderTests {
    let api = FakeTrackerAPI()
    let clock = ManualClock(start: TripFixtures.at(8, 0))
    let directory = URL.temporaryDirectory.appending(path: "Application Support \(UUID().uuidString)")
    let defaultsName = "HistoryUploaderTests-\(UUID().uuidString)"

    /// Signed in as ana@example.org to https://transit.example.org.
    func uploader() throws -> (HistoryUploader, OfflineFixQueue, AppSettings) {
        let settings = AppSettings.signedIn(try #require(UserDefaults(suiteName: defaultsName)))
        let queue = OfflineFixQueue(directory: directory)
        let history = HistoryUploader(queue: queue, settings: settings, now: { clock.now },
                                      backgroundTasks: FakeBackgroundTaskScheduler())
        return (history, queue, settings)
    }

    func cleanUp() {
        try? FileManager.default.removeItem(at: directory)
        UserDefaults(suiteName: defaultsName)?.removePersistentDomain(forName: defaultsName)
    }

    /// A report taken `ago` seconds before the clock's now.
    func report(_ ago: Int64, vehicle: String = "bus-1") -> LocationReport {
        LocationReport(vehicleID: vehicle, tripID: "T1", latitude: 47.6, longitude: -122.33,
                       bearing: 90, speed: 8, accuracy: 5, timestamp: Int64(clock.now.timeIntervalSince1970) - ago)
    }

    /// One with every field the history takes, and measurements as long as
    /// Core Location's are once written out.
    func reportAsThePhoneTakesIt(_ ago: Int64) -> LocationReport {
        LocationReport(vehicleID: "bus-1", tripID: "trip-0830-weekday",
                       latitude: 47.60450123456789, longitude: -122.33003456789012,
                       bearing: Double(Float(182.34567)), speed: Double(Float(8.513333)),
                       accuracy: Double(Float(3.7900925)), timestamp: report(ago).timestamp,
                       routeID: "route-12", startDate: "20260902")
    }

    var ana: OfflineFixQueue.Owner { OfflineFixQueue.Owner(server: "https://transit.example.org", email: "ana@example.org")! }

    @Test func keptReportsGoAsOneUploadForTheirVehicle() async throws {
        defer { cleanUp() }
        let (history, queue, _) = try uploader()
        var withOccupancy = report(20)
        withOccupancy.occupancyStatus = .full
        await history.keep(withOccupancy)
        await history.keep(report(10))

        #expect(await history.uploadIfIdle(through: api) == .batchSent)
        try #require(api.historyUploads.count == 1)
        #expect(api.historyUploads[0] == LocationHistoryRequest(vehicleID: "bus-1", reports: [withOccupancy, report(10)]))
        #expect(try await queue.oldest(10, for: ana).isEmpty, "the server took them, so they are gone")
        #expect(await history.uploadIfIdle(through: api) == .nothingQueued)
        #expect(api.historyUploads.count == 1)
    }

    /// A phone coming out of a dead zone is often on weak 2G, about 2,500
    /// bytes a second up. A batch that can't go inside the client's ten
    /// second timeout there is kept and starts over each time, so it never
    /// goes. Eight seconds of it leave two for the headers, longer ids and a
    /// live report sharing the link.
    @Test func aFullBatchFitsTheTimeoutOnWeak2GAndTheNextTakesTheRest() async throws {
        defer { cleanUp() }
        let (history, queue, _) = try uploader()
        for ago in (1...150).reversed() {
            try await queue.add(reportAsThePhoneTakesIt(Int64(ago)), for: ana)
        }

        #expect(await history.uploadIfIdle(through: api) == .batchSent)
        try #require(api.historyUploads.count == 1)
        #expect(try JSONCoding.encoder.encode(api.historyUploads[0]).count <= 8 * 2_500)
        #expect(api.historyUploads[0].points.map(\.timestamp) == (71...150).reversed().map { report(Int64($0)).timestamp })

        #expect(await history.uploadIfIdle(through: api) == .batchSent)
        try #require(api.historyUploads.count == 2)
        #expect(api.historyUploads[1].points.map(\.timestamp) == (1...70).reversed().map { report(Int64($0)).timestamp })
        #expect(try await queue.oldest(10, for: ana).isEmpty)
    }

    /// An upload names one vehicle, so a driver who changed vehicles between
    /// two dead zones sends each vehicle's reports apart.
    @Test func anUploadStopsWhereTheVehicleChanges() async throws {
        defer { cleanUp() }
        let (history, _, _) = try uploader()
        await history.keep(report(30))
        await history.keep(report(20))
        await history.keep(report(10, vehicle: "bus-2"))

        #expect(await history.uploadIfIdle(through: api) == .batchSent)
        #expect(await history.uploadIfIdle(through: api) == .batchSent)
        #expect(api.historyUploads.map(\.vehicleID) == ["bus-1", "bus-2"])
        #expect(api.historyUploads.map(\.points.count) == [2, 1])
    }

    /// The server says only how many of a batch were skipped, not which, so an
    /// upload stops where the trip changes (even on the same vehicle) and keeps
    /// each trip's count apart (#1255).
    @Test func anUploadStopsWhereTheTripChangesAndCountsAcceptedReportsOnly() async throws {
        defer { cleanUp() }
        let (history, queue, _) = try uploader()
        var counted: [UploadedBatch] = []
        history.onUploaded { counted.append(UploadedBatch(tripID: $0, count: $1)) }

        await history.keep(report(50), serverTripID: 6)
        await history.keep(report(40), serverTripID: 6)
        await history.keep(report(30), serverTripID: 7)
        await history.keep(report(20), serverTripID: 7)
        await history.keep(report(10), serverTripID: 7)

        api.historyResult = HistoryUploaded(invalid: 0, ignored: 0)
        #expect(await history.uploadIfIdle(through: api) == .batchSent)
        #expect(counted == [UploadedBatch(tripID: 6, count: 2)])

        // Trip 7's 3-fix batch had 1 invalid and 1 ignored, so only 1 counts.
        api.historyResult = HistoryUploaded(invalid: 1, ignored: 1)
        #expect(await history.uploadIfIdle(through: api) == .batchSent)
        #expect(counted == [UploadedBatch(tripID: 6, count: 2), UploadedBatch(tripID: 7, count: 1)])
        #expect(api.historyUploads.map(\.points.count) == [2, 3])
        #expect(try await queue.oldest(10, for: ana).isEmpty)
    }

    /// A batch dropped on permanent refusal or with an unreadable reply is
    /// removed without inflating any trip's count.
    @Test func refusedAndUnreadableUploadsAreDroppedWithoutCounting() async throws {
        defer { cleanUp() }
        let (history, queue, _) = try uploader()
        var counted: [UploadedBatch] = []
        history.onUploaded { counted.append(UploadedBatch(tripID: $0, count: $1)) }

        await history.keep(report(20), serverTripID: 7)
        api.historyError = APIError.status(403, message: "not assigned")
        #expect(await history.uploadIfIdle(through: api) == .batchSent)

        await history.keep(report(10), serverTripID: 7)
        api.historyError = APIError.decoding("not json")
        #expect(await history.uploadIfIdle(through: api) == .batchSent)

        #expect(counted.isEmpty)
        #expect(try await queue.oldest(10, for: ana).isEmpty)
    }

    /// The connection drops again between two batches: the one that went is
    /// gone, the one that didn't is kept whole and goes next time.
    @Test func aBatchThatFailsIsKeptAndTheOnesBeforeItStayGone() async throws {
        defer { cleanUp() }
        let (history, queue, _) = try uploader()
        for ago in (1...150).reversed() {
            try await queue.add(report(Int64(ago)), for: ana)
        }
        #expect(await history.uploadIfIdle(through: api) == .batchSent)

        api.historyError = APIError.transport("offline")
        #expect(await history.uploadIfIdle(through: api) == .kept)
        #expect(try await queue.oldest(.max, for: ana).count == 70)

        api.historyError = nil
        #expect(await history.uploadIfIdle(through: api) == .batchSent)
        try #require(api.historyUploads.count == 3)
        #expect(api.historyUploads[2] == api.historyUploads[1], "the same 70 again")
        #expect(try await queue.oldest(10, for: ana).isEmpty)
    }

    /// Bad data, a vehicle no longer assigned and a server without the
    /// endpoint would be refused however often they were sent; anything else
    /// fails for now. A 401 here has already been through a refresh.
    @Test(arguments: [(400, true), (403, true), (404, true), (401, false), (429, false), (500, false), (503, false)])
    func aBatchRefusedForGoodIsDroppedAndOneThatFailedForNowKept(status: Int, dropped: Bool) async throws {
        defer { cleanUp() }
        let (history, queue, _) = try uploader()
        await history.keep(report(10))
        api.historyError = APIError.status(status, message: "refused")

        #expect(await history.uploadIfIdle(through: api) == (dropped ? .batchSent : .kept))
        #expect(try await queue.oldest(10, for: ana).count == (dropped ? 0 : 1))
    }

    /// The server takes a report up to a day old; the phone gives itself ten
    /// minutes less. One older is dropped, not sent.
    @Test func aReportTooOldToUploadIsDroppedNotSent() async throws {
        defer { cleanUp() }
        let (history, queue, _) = try uploader()
        await history.keep(report(HistoryUploader.maxAgeSeconds + 1))
        await history.keep(report(HistoryUploader.maxAgeSeconds))

        #expect(await history.uploadIfIdle(through: api) == .batchSent)
        try #require(api.historyUploads.count == 1)
        #expect(api.historyUploads[0].points.map(\.timestamp) == [report(HistoryUploader.maxAgeSeconds).timestamp])
        #expect(try await queue.oldest(10, for: ana).isEmpty)
    }

    @Test func moreTooOldReportsThanABatchHoldsAreAllDroppedUnsent() async throws {
        defer { cleanUp() }
        let (history, queue, _) = try uploader()
        for over in (1...600).reversed() {
            try await queue.add(report(HistoryUploader.maxAgeSeconds + Int64(over)), for: ana)
        }
        try await queue.add(report(20), for: ana)
        try await queue.add(report(10), for: ana)

        #expect(await history.uploadIfIdle(through: api) == .batchSent)
        try #require(api.historyUploads.count == 1)
        #expect(api.historyUploads[0].points.map(\.timestamp) == [report(20).timestamp, report(10).timestamp])
        #expect(try await queue.oldest(10, for: ana).isEmpty)
    }

    @Test func onlyTooOldReportsLeaveNothingToSend() async throws {
        defer { cleanUp() }
        let (history, queue, _) = try uploader()
        await history.keep(report(HistoryUploader.maxAgeSeconds + 1))

        #expect(await history.uploadIfIdle(through: api) == .nothingQueued)
        #expect(api.historyUploads.isEmpty)
        #expect(try await queue.oldest(10, for: ana).isEmpty)
    }

    /// A phone handed on: the next driver's sign-in never sends the reports
    /// kept for the driver before, which would store them as theirs.
    @Test func anotherDriversReportsAreNotSent() async throws {
        defer { cleanUp() }
        let (history, _, settings) = try uploader()
        await history.keep(report(20))
        await history.keep(report(10))

        settings.email = "ben@example.org"
        #expect(await history.uploadIfIdle(through: api) == .nothingQueued)
        settings.email = "ana@example.org"
        settings.serverURLString = "https://other.example.org"
        #expect(await history.uploadIfIdle(through: api) == .nothingQueued)
        #expect(api.historyUploads.isEmpty)

        settings.serverURLString = "https://transit.example.org/"
        #expect(await history.uploadIfIdle(through: api) == .batchSent, "the same server, retyped")
        #expect(api.historyUploads.map(\.points.count) == [2])
    }

    @Test func nothingIsKeptOrSentWithNoDriverSignedIn() async throws {
        defer { cleanUp() }
        let (history, queue, settings) = try uploader()
        settings.email = ""
        await history.keep(report(10))
        #expect(await history.uploadIfIdle(through: api) == .notSignedIn)

        settings.email = "ana@example.org"
        #expect(try await queue.oldest(10, for: ana).isEmpty, "kept for nobody")
    }

    /// A batch stays at the front of the queue until it has gone, so a second
    /// upload started meanwhile would send it again.
    @Test func oneUploadAtATime() async throws {
        defer { cleanUp() }
        let (history, _, _) = try uploader()
        await history.keep(report(10))
        let held = ManualSleep()
        // Only the first upload is held, so a second that should never have
        // been sent fails the test rather than hanging it.
        api.whileUploadingHistory = { if held.asked.isEmpty { try await held.sleep(for: .zero) } }

        let first = Task { await history.uploadIfIdle(through: api) }
        #expect(await eventually { held.asked.count == 1 })
        #expect(await history.uploadIfIdle(through: api) == nil)
        #expect(held.asked.count == 1, "the second asked the server nothing")

        held.fire()
        #expect(await first.value == .batchSent)
        #expect(api.historyUploads.count == 1)
    }

    @Test func expectedOwnerGuardsKeepAndUploadIfIdleAfterAccountChange() async throws {
        defer { cleanUp() }
        let (history, queue, settings) = try uploader()
        let expected = try #require(history.currentOwner)
        let ben = try #require(OfflineFixQueue.Owner(server: "https://transit.example.org", email: "ben@example.org"))
        let bensFix = report(15)
        try await queue.add(bensFix, for: ben)

        settings.email = "ben@example.org"
        await history.keep(report(5), for: expected)
        #expect(try await queue.oldest(10, for: ana).isEmpty)
        #expect(try await queue.oldest(10, for: ben) == [bensFix])

        #expect(await history.uploadIfIdle(through: api, expectedOwner: expected) == .ownerChanged)
        settings.email = ""
        #expect(await history.uploadIfIdle(through: api, expectedOwner: expected) == .notSignedIn)
        #expect(api.historyUploads.isEmpty)
    }
}

/// The session hands its uploader to every trip's reporter.
@Suite struct TripSessionHistoryTests {
    let api = FakeTrackerAPI()
    let locations = FakeLocationSource()
    let clock = ManualClock(start: TripFixtures.at(8, 0))
    let directory = URL.temporaryDirectory.appending(path: "Application Support \(UUID().uuidString)")
    let defaultsName = "TripSessionHistoryTests-\(UUID().uuidString)"

    @Test func aTripKeepsWhatItCannotSendAndUploadsItOnceAReportGetsThrough() async throws {
        defer {
            try? FileManager.default.removeItem(at: directory)
            UserDefaults(suiteName: defaultsName)?.removePersistentDomain(forName: defaultsName)
        }
        let settings = AppSettings(defaults: try #require(UserDefaults(suiteName: defaultsName)))
        let queue = OfflineFixQueue(directory: directory)
        let session = TripSession(settings: settings, tokens: InMemoryTokenStore(), store: InMemoryActiveTripStore(),
                                  locations: locations, access: FakeLocationAccess(),
                                  history: HistoryUploader(queue: queue, settings: settings, now: { clock.now },
                                                           backgroundTasks: FakeBackgroundTaskScheduler()),
                                  makeAPI: { _, _ in api }, now: { clock.now })
        try await session.signIn(serverURL: URL(string: "https://positions.example.org")!, email: "d@test.com", password: "pw")
        try await session.start(vehicle: Vehicle(id: "bus-1", label: "Bus 1"), tripID: "T1")
        let owner = try #require(OfflineFixQueue.Owner(server: "https://positions.example.org", email: "d@test.com"))

        api.postError = APIError.transport("offline")
        locations.emitFix(lat: 47.6045, lon: -122.3300, at: TripFixtures.at(8, 5))
        #expect(await eventually { session.reporting == .noNetwork })
        #expect(try await queue.oldest(10, for: owner).map(\.timestamp) == [Int64(TripFixtures.at(8, 5).timeIntervalSince1970)])

        api.postError = nil
        clock.advance(5)
        locations.emitFix(lat: 47.6046, lon: -122.3300, at: TripFixtures.at(8, 5, 5))
        #expect(await eventually { session.fixesSent == 2 })
        #expect(api.historyUploads.first?.points.map(\.timestamp) == [Int64(TripFixtures.at(8, 5).timeIntervalSince1970)])
        #expect(session.reporting == .connected)
    }
}

/// A drain: the backlog sent batch after batch with no trip running.
@Suite struct BacklogDrainTests {
    let api = FakeTrackerAPI()
    let clock = ManualClock(start: TripFixtures.at(8, 0))
    let background = FakeBackgroundTime()
    /// The wait between two batches, fired by hand.
    let interval = ManualSleep()
    let directory = URL.temporaryDirectory.appending(path: "Application Support \(UUID().uuidString)")
    let defaultsName = "BacklogDrainTests-\(UUID().uuidString)"

    /// Signed in as ana@example.org to https://transit.example.org.
    func uploader() throws -> (HistoryUploader, OfflineFixQueue, AppSettings) {
        let settings = AppSettings.signedIn(try #require(UserDefaults(suiteName: defaultsName)))
        let queue = OfflineFixQueue(directory: directory)
        let history = HistoryUploader(queue: queue, settings: settings, now: { clock.now },
                                      backgroundTime: background, backgroundTasks: FakeBackgroundTaskScheduler(),
                                      sleep: interval.sleep(for:))
        return (history, queue, settings)
    }

    func cleanUp() {
        try? FileManager.default.removeItem(at: directory)
        UserDefaults(suiteName: defaultsName)?.removePersistentDomain(forName: defaultsName)
    }

    func report(_ ago: Int64) -> LocationReport {
        LocationReport(vehicleID: "bus-1", tripID: "T1", latitude: 47.6, longitude: -122.33,
                       bearing: 90, speed: 8, accuracy: 5, timestamp: Int64(clock.now.timeIntervalSince1970) - ago)
    }

    var ana: OfflineFixQueue.Owner { OfflineFixQueue.Owner(server: "https://transit.example.org", email: "ana@example.org")! }
    var ben: OfflineFixQueue.Owner { OfflineFixQueue.Owner(server: "https://transit.example.org", email: "ben@example.org")! }

    func keep(_ count: Int, for owner: OfflineFixQueue.Owner, in queue: OfflineFixQueue) async throws {
        for ago in (1...count).reversed() {
            try await queue.add(report(Int64(ago)), for: owner)
        }
    }

    /// The server takes one upload every five seconds, so the drain waits
    /// that long between batches, and stops once nothing is left.
    @Test func aDrainSendsBatchAfterBatchFiveSecondsApartUntilNothingIsLeft() async throws {
        defer { cleanUp() }
        let (history, queue, _) = try uploader()
        try await keep(150, for: ana, in: queue)

        history.drain { api }
        #expect(await eventually { interval.asked.count == 1 })
        #expect(api.historyUploads.map(\.points.count) == [80], "the second batch waits")
        #expect(interval.asked == [HistoryUploader.drainInterval])
        #expect(HistoryUploader.drainInterval == .seconds(5))

        interval.fire()
        #expect(await eventually { interval.asked.count == 2 })
        #expect(api.historyUploads.map(\.points.count) == [80, 70])
        #expect(background.running == 1, "still draining")

        interval.fire()
        #expect(await eventually { background.running == 0 })
        #expect(background.begun.count == 1)
        #expect(api.historyUploads.count == 2)
        #expect(try await queue.oldest(10, for: ana).isEmpty)
    }

    /// No connection yet: the batch stays, and the drain stops rather than
    /// try again every five seconds. The next one sends it.
    @Test func aDrainStopsAtABatchThatFailsForNowAndTheNextSendsIt() async throws {
        defer { cleanUp() }
        let (history, queue, _) = try uploader()
        try await keep(2, for: ana, in: queue)
        api.historyError = APIError.transport("offline")

        history.drain { api }
        #expect(await eventually { background.running == 0 })
        #expect(api.historyUploads.count == 1)
        #expect(interval.asked.isEmpty)
        #expect(try await queue.oldest(10, for: ana).count == 2)

        api.historyError = nil
        history.drain { api }
        #expect(await eventually { interval.asked.count == 1 })
        #expect(api.historyUploads.count == 2)
        interval.fire()
        #expect(await eventually { background.running == 0 })
        #expect(background.begun.count == 2)
        #expect(try await queue.oldest(10, for: ana).isEmpty)
    }

    @Test func aDrainSendsNothingWithNobodySignedIn() async throws {
        defer { cleanUp() }
        let (history, queue, settings) = try uploader()
        try await keep(2, for: ana, in: queue)
        settings.email = ""

        history.drain { api }
        #expect(await eventually { background.running == 0 })
        #expect(api.historyUploads.isEmpty)
        #expect(interval.asked.isEmpty)
    }

    /// The Privacy page says kept reports go after a day. With nobody signed
    /// in no upload runs to drop them, so the drain does, for every driver.
    @Test func aSignedOutDriversReportsAreDroppedAfterADay() async throws {
        defer { cleanUp() }
        let (history, queue, settings) = try uploader()
        let tooOld = HistoryUploader.maxAgeSeconds + 1
        try await queue.add(report(tooOld), for: ana)
        try await queue.add(report(10), for: ana)
        try await queue.add(report(tooOld), for: ben)
        settings.email = ""

        await history.drain { api }.value
        #expect(api.historyUploads.isEmpty)
        let onDisk = OfflineFixQueue(directory: directory)
        #expect(try await onDisk.oldest(10, for: ana) == [report(10)], "a report younger than a day stays")
        #expect(try await onDisk.oldest(10, for: ben).isEmpty)
    }

    /// Each batch goes through what the caller hands over then: none, as
    /// when the driver has signed out or a trip has started, stops it.
    @Test func aDrainStopsOnceItIsHandedNoServer() async throws {
        defer { cleanUp() }
        let (history, queue, _) = try uploader()
        try await keep(150, for: ana, in: queue)
        let handed = Handed(api)

        history.drain { handed.api }
        #expect(await eventually { interval.asked.count == 1 })
        handed.api = nil
        interval.fire()
        #expect(await eventually { background.running == 0 })
        #expect(api.historyUploads.count == 1)
        #expect(try await queue.oldest(.max, for: ana).count == 70)
    }

    @Test func oneDrainAtATimeAndANewOneOnceItIsOver() async throws {
        defer { cleanUp() }
        let (history, queue, _) = try uploader()
        try await keep(2, for: ana, in: queue)

        history.drain { api }
        #expect(await eventually { interval.asked.count == 1 })
        history.drain { api }
        #expect(background.begun.count == 1, "left to the drain that runs")
        interval.fire()
        #expect(await eventually { background.running == 0 })
        #expect(api.historyUploads.count == 1)

        try await keep(1, for: ana, in: queue)
        history.drain { api }
        #expect(await eventually { api.historyUploads.count == 2 })
        #expect(background.begun.count == 2)
        interval.fire()
        #expect(await eventually { background.running == 0 })
    }

    /// A batch from a trip's last report may still be out when the drain
    /// starts: the drain tries again after the interval rather than giving
    /// up or sending that batch a second time.
    @Test func aDrainWaitsForAnUploadAlreadyOut() async throws {
        defer { cleanUp() }
        let (history, _, _) = try uploader()
        await history.keep(report(20))
        let held = ManualSleep()
        api.whileUploadingHistory = { if held.asked.isEmpty { try await held.sleep(for: .zero) } }
        let tripsUpload = Task { await history.uploadIfIdle(through: api) }
        #expect(await eventually { held.asked.count == 1 })
        await history.keep(report(10))

        history.drain { api }
        #expect(await eventually { interval.asked.count == 1 })
        #expect(api.historyUploads.isEmpty, "nothing sent beside the batch out")

        held.fire()
        #expect(await tripsUpload.value == .batchSent)
        interval.fire()
        #expect(await eventually { interval.asked.count == 2 })
        #expect(api.historyUploads.map(\.points.count) == [1, 1])
        #expect(api.historyUploads.map(\.points.first?.timestamp) == [report(20).timestamp, report(10).timestamp])
        interval.fire()
        #expect(await eventually { background.running == 0 })
    }

    /// iOS takes the background time back with a batch out: the drain stops,
    /// the batch stays for the next one, and the time is ended once, in
    /// time.
    @Test func runningOutOfBackgroundTimeStopsTheDrainAndKeepsTheBatchOut() async throws {
        defer { cleanUp() }
        let (history, queue, _) = try uploader()
        try await keep(2, for: ana, in: queue)
        let held = ManualSleep()
        api.whileUploadingHistory = { if held.asked.isEmpty { try await held.sleep(for: .zero) } }

        history.drain { api }
        #expect(await eventually { held.asked.count == 1 })
        background.expire()
        #expect(background.running == 0, "ended before the expiry returns")
        #expect(await eventually { interval.asked.isEmpty && api.historyUploads.isEmpty && background.ended.count == 1 })
        #expect(try await queue.oldest(10, for: ana).count == 2)

        // The drain has stopped, so the next can start.
        history.drain { api }
        #expect(await eventually { api.historyUploads.map(\.points.count) == [2] })
        interval.fire()
        #expect(await eventually { background.running == 0 })
        #expect(background.ended.map(\.rawValue) == [1, 2], "each time ended once")
    }

    @Test func dropsOnlyTheReportsKeptForOtherSignIns() async throws {
        defer { cleanUp() }
        let (history, queue, _) = try uploader()
        try await keep(2, for: ana, in: queue)
        try await keep(3, for: ben, in: queue)

        await history.dropReportsKeptForOthers()
        #expect(try await queue.oldest(10, for: ana).count == 2)
        #expect(try await queue.oldest(10, for: ben).isEmpty)
        #expect(try await OfflineFixQueue(directory: directory).oldest(10, for: ben).isEmpty, "and off disk")
    }

    @Test func drainStopsIfOwnerChangesBetweenBatches() async throws {
        defer { cleanUp() }
        let (history, queue, settings) = try uploader()
        try await keep(150, for: ana, in: queue)
        let staleClient = FakeTrackerAPI()
        let handed = Handed(staleClient)

        history.drain { handed.api }
        #expect(await eventually { interval.asked.count == 1 })
        #expect(staleClient.historyUploads.map(\.points.count) == [80])

        // Another driver signs in (even before the caller's api closure rotates)
        // with their own queued report.
        settings.email = "ben@example.org"
        try await keep(1, for: ben, in: queue)

        interval.fire()
        #expect(await eventually { background.running == 0 })
        #expect(staleClient.historyUploads.count == 1, "ana's drain must not continue after owner changes")
        #expect(try await queue.oldest(10, for: ben).count == 1)
    }

    @Test func drainReplacesStaleDrainWhenOwnerChanges() async throws {
        defer { cleanUp() }
        let (history, queue, settings) = try uploader()
        try await keep(150, for: ana, in: queue)
        let anaAPI = FakeTrackerAPI()
        let benAPI = FakeTrackerAPI()

        let anaDrain = history.drain { anaAPI }
        #expect(await eventually { interval.asked.count == 1 })

        settings.email = "ben@example.org"
        try await keep(1, for: ben, in: queue)

        let benDrain = history.drain { benAPI }
        await anaDrain.value
        #expect(await eventually { interval.asked.count == 2 })
        #expect(benAPI.historyUploads.map(\.points.count) == [1])

        interval.fire()
        await benDrain.value
        #expect(await eventually { background.running == 0 })
        #expect(anaAPI.historyUploads.count == 1)
        #expect(try await queue.oldest(10, for: ben).isEmpty)
    }

    @Test func withNobodySignedInNothingIsDropped() async throws {
        defer { cleanUp() }
        let (history, queue, settings) = try uploader()
        try await keep(2, for: ben, in: queue)
        settings.email = ""

        await history.dropReportsKeptForOthers()
        #expect(try await OfflineFixQueue(directory: directory).oldest(10, for: ben).count == 2)
    }
}

/// What a drain is handed for each batch, changed by a test while it runs.
@MainActor private final class Handed {
    var api: (any TrackerAPI)?
    init(_ api: any TrackerAPI) { self.api = api }
}

private nonisolated struct UploadedBatch: Sendable, Equatable {
    let tripID: Int64
    let count: Int
}
