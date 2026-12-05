import Foundation
import Testing
import VehiclePositionsKit
@testable import VehicleTracker

/// Core Location pauses its updates while the phone stands still. The trip
/// sends its last position again every report interval, so a vehicle waiting
/// at a terminal or in traffic stays in the feed.
@Suite struct StandingStillTests {
    let api = FakeTrackerAPI()
    let locations = FakeLocationSource()
    let clock = ManualClock(start: TripFixtures.at(8, 0))
    /// The wait between two looks at a still phone, fired by hand.
    let still = ManualAlarm()
    let background = FakeBackgroundTime()
    let directory = URL.temporaryDirectory.appending(path: "Application Support \(UUID().uuidString)")
    let defaultsName = "StandingStillTests-\(UUID().uuidString)"
    let server = URL(string: "https://positions.example.org")!
    let vehicle = Vehicle(id: "bus-1", label: "Vehicle 1")

    func started() async throws -> TripSession {
        let settings = AppSettings(defaults: try #require(UserDefaults(suiteName: defaultsName)))
        let history = HistoryUploader(queue: OfflineFixQueue(directory: directory), settings: settings, now: { clock.now },
                                      backgroundTime: background, backgroundTasks: FakeBackgroundTaskScheduler())
        let session = TripSession(settings: settings, tokens: InMemoryTokenStore(), store: InMemoryActiveTripStore(),
                                  locations: locations, access: FakeLocationAccess(), history: history,
                                  makeAPI: { _, _ in api }, now: { clock.now }, waitWhileStill: still.sleep(for:))
        try await session.signIn(serverURL: server, email: "d@test.com", password: "pw")
        try #require(await eventually { background.running == 0 })
        try await session.start(vehicle: vehicle, tripID: "T1")
        return session
    }

    func cleanUp() {
        try? FileManager.default.removeItem(at: directory)
        UserDefaults(suiteName: defaultsName)?.removePersistentDomain(forName: defaultsName)
    }

    func fix(stationary: Bool) {
        locations.emit(LocationSample(
            fix: LocationFix(latitude: 47.6045, longitude: -122.3300, horizontalAccuracy: 5,
                             speed: stationary ? 0.3 : 8, course: 90, timestamp: clock.now),
            isStationary: stationary))
    }

    /// Moves the clock on and ends the wait, then waits for the next one,
    /// by when the session has had its look.
    func wait(_ seconds: TimeInterval) async throws {
        try #require(await eventually { still.pending == 1 })
        clock.advance(seconds)
        still.fire()
        try #require(await eventually { still.pending == 1 })
    }

    @Test func aStillPhoneSendsItsLastPositionAgainStampedNow() async throws {
        defer { cleanUp() }
        let session = try await started()
        fix(stationary: true)
        try #require(await eventually { api.posted.count == 1 })

        try await wait(10)
        #expect(await eventually { session.fixesSent == 2 })
        let again = try #require(api.posted.last)
        #expect(again.latitude == 47.6045)
        #expect(again.longitude == -122.3300)
        #expect(again.timestamp == Int64(clock.now.timeIntervalSince1970), "older than 5 min, the server turns it down")
        #expect(again.speed == 0)
        #expect(again.bearing == 90)
        #expect(again.accuracy == 5)

        try await wait(10)
        #expect(await eventually { session.fixesSent == 3 })
        #expect(still.asked.allSatisfy { $0 == .seconds(10) })
    }

    /// A fix stopped coming while the phone was moving, as in a tunnel: its
    /// last position is no longer where the vehicle is.
    @Test func aMovingPhoneThatGoesQuietSendsNothingMore() async throws {
        defer { cleanUp() }
        let session = try await started()
        fix(stationary: false)
        try #require(await eventually { api.posted.count == 1 })

        try await wait(10)
        try await wait(10)
        #expect(api.posted.count == 1)
        #expect(session.fixesSent == 1)
    }

    @Test func aFixLessThanAnIntervalAgoIsNotSentAgain() async throws {
        defer { cleanUp() }
        let session = try await started()
        fix(stationary: true)
        try #require(await eventually { api.posted.count == 1 })

        try await wait(9)
        #expect(api.posted.count == 1)
        try await wait(1)
        #expect(await eventually { session.fixesSent == 2 })
    }

    @Test func aStillPhoneThatLosesTheSignalSendsNothingMore() async throws {
        defer { cleanUp() }
        let session = try await started()
        fix(stationary: true)
        try #require(await eventually { api.posted.count == 1 })
        locations.emit(LocationSample(fix: nil, isStationary: true, diagnostic: .locationUnavailable))
        try #require(await eventually { session.reporting == .noGPS })

        try await wait(10)
        #expect(api.posted.count == 1)
    }

    /// The same when the signal is lost in the sample that carries the fix:
    /// the fix doesn't clear it, so nothing is resent through it (#950).
    @Test func aStillPhoneWhoseFixComesWithALostSignalSendsNothingMore() async throws {
        defer { cleanUp() }
        let session = try await started()
        locations.emit(LocationSample(
            fix: LocationFix(latitude: 47.6045, longitude: -122.3300, horizontalAccuracy: 5,
                             speed: 0.3, course: 90, timestamp: clock.now),
            isStationary: true, diagnostic: .locationUnavailable))
        try #require(await eventually { api.posted.count == 1 })
        #expect(await eventually { session.reporting == .noGPS })

        try await wait(10)
        #expect(api.posted.count == 1)
    }

    /// After an outage, a still phone said No connection until it moved: the
    /// first report to get through takes the kept ones with it.
    @Test func theFirstToGetThroughAfterAnOutageSendsTheKeptReports() async throws {
        defer { cleanUp() }
        let session = try await started()
        api.postError = APIError.transport("offline")
        fix(stationary: true)
        try #require(await eventually { session.reporting == .noNetwork })
        api.postError = nil

        try await wait(10)
        #expect(await eventually { session.reporting == .connected })
        #expect(await eventually { api.historyUploads.count == 1 })
        #expect(api.historyUploads.first?.points.map(\.timestamp) == [Int64(TripFixtures.at(8, 0).timeIntervalSince1970)])
    }

    @Test func endingTheTripStopsTheWait() async throws {
        defer { cleanUp() }
        let session = try await started()
        fix(stationary: true)
        try #require(await eventually { api.posted.count == 1 })
        try #require(await eventually { still.pending == 1 })

        try await session.end()
        #expect(await eventually { still.pending == 0 })
        clock.advance(10)
        still.fire()
        await Task.yield()
        #expect(api.posted.count == 1)
    }
}
