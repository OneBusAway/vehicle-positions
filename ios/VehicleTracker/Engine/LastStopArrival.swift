/// Whether the trip has come to its last stop, judged fix by fix: on the
/// route, and at most `arrivalM` short of the stop along it or anywhere past
/// it. Once there it stays so for the trip: a vehicle that drives on to the
/// depot with its trip still open is just the one whose driver forgot to end
/// it. A port of Android's `LastStopArrival`.
///
/// Being placed there is not always enough. A trip not yet `.driven` has its
/// route still to drive, even when the driver starts it from a depot beside
/// the last stop. And where the route takes the same street twice, as a loop
/// does at its terminal, the first fix of a resumed trip can be placed on the
/// last pass while the vehicle is on an earlier one. Both wait until the
/// vehicle has been on a part of the route that is nowhere near its end.
nonisolated struct LastStopArrival: Sendable {
    /// How far short of the last stop still counts as at it: room for a queue
    /// at the terminal and for GPS error.
    static let arrivalM = 50.0
    /// How much of the route up to the last stop is its last part. Longer
    /// than a parked vehicle's fixes wander.
    private static let lastPartM = 200.0

    /// The trip's marks from before its tracking started or resumed, and those
    /// its fixes have earned since.
    private(set) var marks: TripMarks

    private let evaluator: AdherenceEvaluator
    private let lastStopM: Double
    private let earlierPart: ShapeGeometry
    private let lastPart: ShapeGeometry
    private let hadDriven: Bool
    private var hasDriven = false

    /// Nil on a trip with a single stop, or one too short to tell its last
    /// part from the rest of it.
    init?(evaluator: AdherenceEvaluator, marksBefore: TripMarks) {
        guard let first = evaluator.trip.stops.first, let last = evaluator.trip.stops.last else { return nil }
        let lastPartFromM = last.alongShapeM - Self.lastPartM
        guard lastPartFromM > first.alongShapeM,
              let earlierPart = Self.part(of: evaluator.shape, from: 0, to: lastPartFromM),
              let lastPart = Self.part(of: evaluator.shape, from: lastPartFromM, to: last.alongShapeM) else { return nil }
        self.evaluator = evaluator
        self.lastStopM = last.alongShapeM
        self.earlierPart = earlierPart
        self.lastPart = lastPart
        marks = marksBefore
        hadDriven = marksBefore.contains(.driven)
    }

    private static func part(of shape: ShapeGeometry, from: Double, to: Double) -> ShapeGeometry? {
        let between = zip(shape.points, shape.cumulative).filter { $1 > from && $1 < to }.map(\.0)
        return ShapeGeometry(points: [shape.point(at: from)] + between + [shape.point(at: to)])
    }

    mutating func onFix(_ adherence: Adherence) {
        guard !marks.contains(.reachedLastStop) else { return }
        let point = GeoPoint(adherence.fix.latitude, adherence.fix.longitude)
        let tolerance = evaluator.tolerance(of: adherence.fix)
        let nearEarlierPart = earlierPart.project(point, hint: nil).distanceToShape <= tolerance
        let nearLastPart = lastPart.project(point, hint: nil).distanceToShape <= tolerance
        // A shape can run on past the last stop, and back over the earlier
        // part: a vehicle placed there has not driven it.
        let alongShapeM = adherence.projection.alongShape
        if nearEarlierPart, !nearLastPart, alongShapeM < lastStopM - Self.lastPartM {
            hasDriven = true
            marks.insert(.driven)
        }

        // Its own test for being on the route: on a shape drawn through the
        // stops the evaluator's passes every fix, but those lines do meet the
        // road at the stops.
        let isOnRoute = adherence.projection.distanceToShape <= tolerance
        let isAtLastStop = isOnRoute && alongShapeM >= lastStopM - Self.arrivalM
        if isAtLastStop, hasDriven || hadDriven && !nearEarlierPart { marks.insert(.reachedLastStop) }
    }
}
