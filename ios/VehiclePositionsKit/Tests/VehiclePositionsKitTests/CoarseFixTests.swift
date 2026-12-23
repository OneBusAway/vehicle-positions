import Foundation
import Testing
@testable import VehiclePositionsKit

/// A phone with no view of the sky places itself by cell towers, with nothing
/// wrong to report but the accuracy of the fix.
@Suite struct CoarseFixTests {
    private let config = RideReporterConfiguration(serverURL: URL(string: "https://x")!, appID: "a", appVersion: "1")
    private let start = Date(timeIntervalSince1970: 0)

    private func sample(lat: Double, accuracy: Double, stationary: Bool = false) -> LocationSample {
        LocationSample(fix: LocationFix(latitude: lat, longitude: -122.33, horizontalAccuracy: accuracy, speed: -1, course: -1, timestamp: start),
                       isStationary: stationary)
    }

    @Test(arguments: [(5.0, true), (100, true), (100.5, false), (1_500, false), (-1, true)])
    func aFixIsUsableUpToTheServersLimit(accuracy: Double, usable: Bool) {
        #expect((sample(lat: 47.6, accuracy: accuracy).usableFix != nil) == usable)
    }

    /// The rider boards one stop from their own; the first fix is from a
    /// tower a kilometre back.
    @Test func aCoarseFirstFixIsNotTheStartOfTheJourney() {
        var e = EndConditionEvaluator(configuration: config, destination: Coordinate(latitude: 47.6090, longitude: -122.33))
        #expect(e.evaluate(sample(lat: 47.6000, accuracy: 1_500), now: start) == nil)
        #expect(e.evaluate(sample(lat: 47.6088, accuracy: 5), now: start) == nil, "the rider has not travelled yet")
    }

    @Test func aCoarseFixAtTheDestinationIsNotAnArrival() {
        var e = EndConditionEvaluator(configuration: config, destination: Coordinate(latitude: 47.6090, longitude: -122.33))
        #expect(e.evaluate(sample(lat: 47.6000, accuracy: 5), now: start) == nil)
        #expect(e.evaluate(sample(lat: 47.6090, accuracy: 1_500), now: start) == nil)
        #expect(e.evaluate(sample(lat: 47.6090, accuracy: 5), now: start) == .arrived)
    }

    @Test func aCoarseFixIsNotMovement() {
        var e = EndConditionEvaluator(configuration: config, destination: nil)
        #expect(e.evaluate(sample(lat: 47.6, accuracy: 5, stationary: true), now: start) == nil)
        #expect(e.evaluate(sample(lat: 47.61, accuracy: 1_500), now: start.addingTimeInterval(300)) == nil)
        #expect(e.evaluate(sample(lat: 47.6, accuracy: 5, stationary: true), now: start.addingTimeInterval(601)) == .stationary)
    }
}
