import Foundation
import VehiclePositionsKit

/// How the driver is keeping to the route and the schedule, judged from one
/// position fix.
nonisolated enum AdherenceStatus: Sendable, Equatable {
    case onTime, early, late, offSchedule, offRoute
    /// On the route, on a run frequencies.txt runs
    /// (`TripGeometry.fromFrequencies`): its stops' times are the pattern's,
    /// not this run's, so there are none to judge it by. The feed calls a run
    /// by headway UNSCHEDULED, and times an exact-times run from its
    /// frequencies.txt row, which the app isn't sent.
    case unscheduled
}

nonisolated struct Adherence: Sendable, Equatable {
    var fix: LocationFix
    var projection: Projection
    var isOnRoute: Bool
    /// The schedule time at this position, or the closest time within the
    /// stop's dwell window.
    var scheduledTime: Date
    /// Seconds behind schedule; negative is early.
    var scheduleDeviation: TimeInterval
    var nextStop: TripStop
    /// Metres along the shape to the next stop.
    var distanceToNextStop: Double
    /// Seconds to the next stop at the current speed.
    var timeToNextStop: TimeInterval
    var status: AdherenceStatus
}

/// Judges each fix against the trip's shape and schedule with the rules the
/// server's rider engine applies (spec §5.5): the on-route tolerance is the
/// server's shape distance plus the fix's own accuracy, and the schedule
/// window is the server's. A vehicle at a scheduled dwell is judged against
/// the stop's arrival and departure, as in the driver report path. The display
/// cut-offs for early and late are this app's own.
nonisolated struct AdherenceEvaluator: Sendable {
    /// More than a minute ahead of schedule shows as early.
    static let earlyThreshold: TimeInterval = -60
    /// More than five minutes behind shows as late.
    static let lateThreshold: TimeInterval = 300
    /// Speed floor for the time-to-next-stop estimate, so a stopped or
    /// speed-less fix still yields a finite time.
    static let minimumSpeed = 3.0
    /// Along-shape distance to a stop, matching the server's
    /// `tracking.StoppedAtDistance`.
    private static let stoppedAtDistance = 30.0

    let trip: TripGeometry
    let shape: ShapeGeometry
    /// Whether the driver has just started the trip, rather than taken it up
    /// again part of the way round.
    let justStarted: Bool

    /// Nil for a trip with no usable shape or no stops: nothing to judge against.
    init?(trip: TripGeometry, justStarted: Bool = false) {
        guard let shape = ShapeGeometry(points: trip.shapePoints), !trip.stops.isEmpty else { return nil }
        self.trip = trip
        self.shape = shape
        self.justStarted = justStarted
    }

    /// How far from the shape `fix` can be and still be on it: the server's
    /// distance, plus the fix's own accuracy.
    func tolerance(of fix: LocationFix) -> Double {
        trip.thresholds.maxShapeDistanceM + max(fix.horizontalAccuracy, 0)
    }

    func evaluate(_ fix: LocationFix, previous: Adherence?) -> Adherence {
        // The previous match keeps loops and out-and-backs from snapping to
        // the wrong pass; an off-route fix says nothing about where on the
        // shape the vehicle is, so it does not advance the hint. A trip just
        // started is matched from the start of its shape, as the server does:
        // a loop passes its first stop again at the end.
        let hint = (previous?.isOnRoute == true) ? previous?.projection.alongShape : (justStarted ? 0 : nil)
        let projection = shape.project(GeoPoint(fix.latitude, fix.longitude), hint: hint)

        // A shape drawn through the stops says nothing about how far from it
        // the route runs, so it gets no distance test, as in the server's
        // `rider.Verify`. Progress along it and the schedule are still judged.
        let isOnRoute = trip.shape.fromStops || projection.distanceToShape <= tolerance(of: fix)

        // On route at a stop with a scheduled hold, any time from arrival to
        // departure is on time, as in the server's `DeviationAtStop`.
        let nearbyStop = trip.stops.min {
            abs($0.alongShapeM - projection.alongShape) < abs($1.alongShapeM - projection.alongShape)
        }
        let dwellStop = nearbyStop.flatMap { stop in
            isOnRoute
                && abs(stop.alongShapeM - projection.alongShape) <= Self.stoppedAtDistance
                && stop.departureAt > stop.arrivalAt ? stop : nil
        }
        let scheduledTime = dwellStop.map { min(max(fix.timestamp, $0.arrivalAt), $0.departureAt) }
            ?? ScheduleInterpolator.scheduledTime(at: projection.alongShape, stops: trip.stops)
            ?? fix.timestamp
        let deviation = fix.timestamp.timeIntervalSince(scheduledTime)

        let nextStop = trip.stops.first { $0.alongShapeM > projection.alongShape } ?? trip.stops[trip.stops.count - 1]
        let distance = max(0, nextStop.alongShapeM - projection.alongShape)
        let time = distance / max(fix.speed, Self.minimumSpeed)

        let status: AdherenceStatus
        switch true {
        case !isOnRoute:
            status = .offRoute
        case trip.fromFrequencies:
            status = .unscheduled
        case deviation < -Double(trip.thresholds.scheduleEarlyS), deviation > Double(trip.thresholds.scheduleLateS):
            status = .offSchedule
        case deviation < Self.earlyThreshold:
            status = .early
        case deviation > Self.lateThreshold:
            status = .late
        default:
            status = .onTime
        }

        return Adherence(
            fix: fix, projection: projection, isOnRoute: isOnRoute,
            scheduledTime: scheduledTime, scheduleDeviation: deviation,
            nextStop: nextStop, distanceToNextStop: distance, timeToNextStop: time,
            status: status
        )
    }
}
