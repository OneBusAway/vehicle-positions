import Foundation
import Testing
@testable import VehicleTracker

/// The same table as Android's `LastStopArrivalTest`.
@Suite struct LastStopArrivalTests {
    let t1 = TripFixtures.t1
    let loop = TripFixtures.loop

    /// Judges each position against the one before, as the session does.
    private final class Drive {
        let evaluator: AdherenceEvaluator
        var arrival: LastStopArrival?
        var latestOnRoute: Adherence?

        init(_ trip: TripGeometry, justStarted: Bool = false, marksBefore: TripMarks = []) throws {
            evaluator = try #require(AdherenceEvaluator(trip: trip, justStarted: justStarted))
            arrival = LastStopArrival(evaluator: evaluator, marksBefore: marksBefore)
        }

        /// `north` and `east` metres from where both fixtures start. T1 runs
        /// north, so there `north` is along its shape.
        func at(_ north: Double, east: Double = 0) -> Bool {
            let lat = 47.6000 + north / Geo.distance(GeoPoint(47, 0), GeoPoint(48, 0))
            let lon = -122.3300 + east / (Geo.metresPerDegree * cos(Geo.rad(47.6)))
            let judged = evaluator.evaluate(TripFixtures.fix(lat: lat, lon: lon, at: TripFixtures.at(8, 10)), previous: latestOnRoute)
            if judged.isOnRoute { latestOnRoute = judged }
            arrival?.onFix(judged)
            return arrival?.marks.contains(.reachedLastStop) == true
        }

        /// The loop's corners, driven in order from 100 metres out, and back
        /// to the terminal.
        func driveRound() -> [Bool] {
            [at(100), at(500), at(500, east: 490), at(0, east: 490), at(0, east: 240), at(0, east: 100), at(0, east: 10)]
        }
    }

    private func resumed(_ trip: TripGeometry) throws -> Drive { try Drive(trip, marksBefore: .driven) }
    private func justStarted(_ trip: TripGeometry) throws -> Drive { try Drive(trip, justStarted: true) }

    /// Whether one fix there, on a resumed trip, is at the last stop.
    private func isThere(_ trip: TripGeometry, _ north: Double, east: Double = 0) throws -> Bool {
        let drive = try resumed(trip)
        return drive.at(north, east: east)
    }

    @Test func from50MetresBeforeTheLastStop() throws {
        #expect(try isThere(t1, 952))
        #expect(try !isThere(t1, 950))
    }

    @Test func pastTheLastStopOnAShapeThatRunsOn() throws {
        var runsOn = t1
        runsOn.shape.points.append([47.6130, -122.3300])
        #expect(try isThere(runsOn, 1300))
    }

    @Test func notOffTheRouteHoweverNearTheLastStop() throws {
        #expect(try !isThere(t1, 1000, east: 100))
        #expect(try isThere(t1, 1000, east: 40))
    }

    @Test func forGoodWhereverTheVehicleGoesFromThere() throws {
        let drive = try resumed(t1)
        #expect(drive.at(1000))
        #expect(drive.at(1500, east: 800), "off the route, on the way to the depot")
        #expect(drive.at(300), "back along it")
    }

    @Test func aTripDrivenFromItsStartGetsThereOnce() throws {
        let drive = try justStarted(t1)
        #expect([drive.at(0), drive.at(400), drive.at(900), drive.at(990)] == [false, false, false, true])
    }

    @Test func aTripStartedBesideItsLastStopHasStillToBeDriven() throws {
        let drive = try justStarted(t1)
        #expect(!drive.at(1000), "at the depot")
        #expect(!drive.at(500), "on the way to the first stop")
        #expect(!drive.at(0))
        #expect(drive.at(1000))
    }

    @Test func onALoopJustStartedNotAtTheTerminalButOnceRoundIt() throws {
        let drive = try justStarted(loop)
        // Parked, its fixes wander from the first leg to the last.
        for (north, east) in [(0, 0), (35, 0), (0, 35), (40, 2), (2, 45)] as [(Double, Double)] {
            #expect(!drive.at(north, east: east))
        }
        #expect(drive.driveRound() == [false, false, false, false, false, false, true])
    }

    @Test func onALoopResumedAtTheTerminalNotUntilItHasBeenDriven() throws {
        let drive = try resumed(loop)
        #expect(!drive.at(3, east: 7), "the last leg is the nearer one")
        #expect(!drive.at(0, east: 40))
        #expect(drive.driveRound() == [false, false, false, false, false, false, true])
    }

    /// North for a kilometre and halfway back, to a last stop the vehicle
    /// passes on its way out.
    private var outAndBack: TripGeometry {
        var trip = t1
        trip.shape.points = [[47.6000, -122.3300], [47.6090, -122.3300], [47.6045, -122.3300]]
        trip.stops = [t1.stops[0], t1.stops[2]]
        trip.stops[1].alongShapeM = 1500
        return trip
    }

    @Test func onAnOutAndBackNotAsTheVehiclePassesTheLastStopsStreetOnItsWayOut() throws {
        let drive = try justStarted(outAndBack)
        #expect([drive.at(0), drive.at(250), drive.at(500), drive.at(750), drive.at(1000), drive.at(520)]
            == [false, false, false, false, false, true])
        #expect(try !isThere(outAndBack, 500), "resumed there, it could be on its way out")
    }

    /// Out for a kilometre and back beside itself, on a trip that ends halfway
    /// out.
    private var runsBack: TripGeometry {
        var trip = t1
        trip.shape.points = [[47.6000, -122.3300], [47.6090, -122.3300], [47.6000, -122.32987]]
        trip.stops = [t1.stops[0], t1.stops[2]]
        trip.stops[1].alongShapeM = 500
        return trip
    }

    @Test func onAShapeThatRunsOnPastTheLastStopAndBackOverTheRoute() throws {
        let started = try justStarted(runsBack)
        #expect([started.at(0), started.at(100), started.at(400), started.at(460)] == [false, false, false, true])
        let resumed = try resumed(runsBack)
        #expect(!resumed.at(100, east: 9), "on its way out, but nearer the way back")
        #expect(resumed.at(480))
    }

    @Test func onAShapeDrawnThroughTheStopsOnlyNearThoseLines() throws {
        var drawn = t1
        drawn.shape.fromStops = true
        #expect(try isThere(drawn, 1000))
        #expect(try !isThere(drawn, 1400), "the road goes far past the end of the line and back")
    }

    @Test func onARunFrequenciesTxtRuns() throws {
        var frequent = t1
        frequent.fromFrequencies = true
        #expect(try isThere(frequent, 1000))
    }

    @Test func neverWithNothingToComeToTheEndOf() throws {
        var oneStop = t1
        oneStop.stops = [t1.stops[2]]
        #expect(try !isThere(oneStop, 1000), "one stop")
        var short = t1
        short.stops = [t1.stops[0], t1.stops[2]]
        short.stops[1].alongShapeM = 150
        #expect(try !isThere(short, 150), "shorter than what counts as the end")
        var unplaced = t1
        for index in unplaced.stops.indices { unplaced.stops[index].alongShapeM = 0 }
        #expect(try !isThere(unplaced, 1000), "stops with no place along the route")
    }

    @Test func aTripResumedBeforeItWasDrivenHasStillToBeDriven() throws {
        let drive = try Drive(t1)
        #expect(!drive.at(1000), "beside its last stop, where it was started")
        #expect(drive.arrival?.marks == [])
        #expect(!drive.at(500))
        #expect(drive.arrival?.marks == .driven)
        #expect(drive.at(1000))
    }

    @Test func aTripResumedAfterItsLastStopStaysThereWhereverTheVehicleIs() throws {
        let before: TripMarks = [.driven, .reachedLastStop, .keepGoing]
        let drive = try Drive(t1, marksBefore: before)
        #expect(drive.at(1500, east: 800), "off the route")
        #expect(drive.at(300))
        #expect(drive.arrival?.marks == before)
    }
}
