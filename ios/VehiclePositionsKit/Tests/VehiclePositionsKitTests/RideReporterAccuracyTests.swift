import Foundation
import Testing
@testable import VehiclePositionsKit

@Suite(.serialized) struct RideReporterAccuracyTests {
    @Test func accuracyLimitedFixesAreWarnedButNeitherBufferedNorUploaded() async throws {
        let transport = FakeRideTransport()
        transport.script("POST register", FakeRideTransport.ok(201, json: #"{"rider_id":"r1","token":"tok","report_interval_seconds":5,"max_batch_size":3}"#))
        transport.script("POST rides", FakeRideTransport.ok(201, json: #"{"ride_id":"ride1","state":"pending","report_interval_seconds":5,"max_batch_size":3}"#))
        transport.script("POST positions", FakeRideTransport.ok(json: #"{"state":"verified","published":false,"corroboration":"unavailable","accepted":1,"ignored":0,"off_route_streak":0,"ended":false,"end_reason":""}"#))
        transport.script("POST end", FakeRideTransport.ok(json: #"{"status":"ride ended","summary":{"points":1,"matched":1,"corroborated":0,"duration_seconds":10}}"#))

        let location = FakeLocationSource()
        let clock = ManualRideClock()
        let config = RideReporterConfiguration(serverURL: URL(string: "https://vp.example.org")!, appID: "org.test", appVersion: "1")
        let reporter = RideReporter(
            configuration: config,
            transport: transport,
            locationSource: location,
            credentialStore: InMemoryCredentialStore(),
            clock: clock
        )

        let stream = try await reporter.start(TripDescriptor(tripID: "T1"))
        let events = EventCollector(stream)
        #expect(await events.wait { $0.contains(.started(rideID: "ride1")) })

        // Emit three coarse fixes (matching maxBatchSize = 3); none may buffer or upload.
        for i in 0..<3 {
            let fix = LocationFix(
                latitude: 47.6000 + Double(i) * 0.001,
                longitude: -122.33,
                horizontalAccuracy: 3_000,
                speed: 8,
                course: 0,
                timestamp: clock.now.addingTimeInterval(Double(i))
            )
            location.emit(LocationSample(fix: fix, diagnostic: .accuracyLimited))
        }
        #expect(await events.wait { $0.contains(.warning(.accuracyLimited)) })
        try await Task.sleep(for: .milliseconds(30))
        #expect(await reporter.pendingFixCount == 0)
        #expect(transport.requests(matching: "POST positions").isEmpty)

        // Precise fix afterwards still buffers cleanly.
        location.emitFix(lat: 47.6050, lon: -122.33, at: clock.now.addingTimeInterval(10))
        #expect(await poll { await reporter.pendingFixCount == 1 })

        await reporter.end()
        #expect(await events.waitForEnd() == .userRequested)
    }
}
