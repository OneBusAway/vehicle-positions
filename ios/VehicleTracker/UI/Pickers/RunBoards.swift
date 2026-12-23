import Foundation

/// Whether the highlighted run is the one under way or the next one to start.
nonisolated enum RunHighlight: Equatable {
    case now, next
}

/// One run as the departure board draws it.
nonisolated struct BoardRun: Equatable, Identifiable {
    let id: String
    let startsAt: Date
    /// A run frequencies.txt runs: `startsAt` is its pattern's, so the row
    /// says No schedule in its place.
    var fromFrequencies = false
    let headsign: String
    let label: RunLabel
    /// Gone: every run before the one starting nearest now, or all of them
    /// once the day's runs are over.
    let past: Bool
    let highlight: RunHighlight?
}

/// One direction of a route's runs as the board's switch offers it:
/// `headsign` is the one most of its runs show, for the switch's "To" label,
/// and `firstStop` and `lastStop` are the ends most of them run between.
nonisolated struct RunDirection: Equatable {
    let id: Int
    let headsign: String
    let firstStop: String
    let lastStop: String
}

/// One direction's departures, or all of a route's when the runs do not
/// split into two directions; `direction` is nil for that single board,
/// which has no switch over it.
nonisolated struct Board: Equatable {
    let direction: RunDirection?
    let runs: [BoardRun]
    /// Where the Now line goes: before the run at this index, after the last
    /// once every run has gone; nil while no run has gone yet.
    let nowAt: Int?
    /// The run the board opens at: the one before the run tagged Now or Next,
    /// most often the run just gone, so the Now line and the tagged run sit
    /// under it. With no run tagged, the one before the Now line, which is the
    /// last run once all are over; nil for an empty board.
    let openAt: String?

    /// The run the board's tip points at: the one tagged Now or Next, or
    /// once the day is over the run the board opens at, the first on screen.
    var tipRun: String? {
        runs.first { $0.highlight != nil }?.id ?? openAt
    }
}

/// A route's boards at one moment, and the index of the one the screen opens
/// on: a port of Android's `departureBoardsOf` and `directionsOf`.
nonisolated struct RunBoards: Equatable {
    let boards: [Board]
    let start: Int

    /// Each board has its own Now or Next run, so switching direction shows
    /// where that direction's day is. The screen opens on the direction of
    /// the route's Now or Next run, and on the first once the day is over.
    /// After a run the driver has just `finished` that day, the tag goes to
    /// the run after it. With none left to tag, the screen opens on the
    /// direction of the run starting nearest now.
    static func of(_ page: RouteTripsPage, now: Date, after finished: FinishedRun? = nil) -> RunBoards {
        let finished = page.trips.first { $0.id == finished?.runID && page.serviceDate == finished?.serviceDate }
        guard let directions = directions(of: page.trips) else {
            return RunBoards(boards: [board(nil, page.trips, of: page, now: now, after: finished)], start: 0)
        }
        let boards = directions.map { direction in
            board(direction, page.trips.filter { $0.directionID == direction.id }, of: page, now: now, after: finished)
        }
        let opening = TripRun.highlighted(in: page.trips, now: now, after: finished) ?? nearest(page.trips, now: now, after: finished)
        let start = opening.flatMap { run in directions.firstIndex { $0.id == run.directionID } } ?? 0
        return RunBoards(boards: boards, start: start)
    }

    /// The run starting nearest now, by the clock alone, but not the one just
    /// `finished`.
    private static func nearest(_ trips: [TripSummary], now: Date, after finished: TripSummary?) -> TripSummary? {
        TripRun.highlighted(in: trips.filter { $0.id != finished?.id }, now: now)
    }

    /// Runs frequencies.txt runs have only their pattern's times, so, like
    /// all-day entries in a calendar, they go first and are never gone, Now
    /// or Next: the Now line and the tags are the timetabled runs' alone.
    /// Once a timetabled run has gone the board still opens on it, as
    /// Android's does, so Now or Next is in view; the frequencies.txt runs
    /// are a scroll up. Before that it opens at the top, with them in view.
    private static func board(_ direction: RunDirection?, _ trips: [TripSummary], of page: RouteTripsPage, now: Date, after finished: TripSummary?) -> Board {
        let frequent = trips.filter(\.fromFrequencies)
        let timetabled = trips.filter { !$0.fromFrequencies }
        let highlighted = TripRun.highlighted(in: timetabled, now: now, after: finished, route: page.trips)
        let nearest = nearest(timetabled, now: now, after: finished)
        func place(of run: TripSummary?) -> Int { run.flatMap { timetabled.firstIndex(of: $0) } ?? timetabled.count }
        // The runs come in first-departure order, so every run before the one
        // starting nearest now has gone. After a finished run the driver's
        // next can be a later one, with others still to go before it, or one
        // already leaving.
        let gone = min(place(of: highlighted), place(of: nearest))
        let opening = place(of: highlighted ?? nearest)
        func run(_ trip: TripSummary, past: Bool) -> BoardRun {
            BoardRun(id: trip.id, startsAt: trip.startsAt, fromFrequencies: trip.fromFrequencies, headsign: trip.headsign,
                     label: RunLabel(number: trip.shortName, block: trip.blockID), past: past,
                     highlight: trip == highlighted ? (trip.startsAt <= now ? .now : .next) : nil)
        }
        let runs = frequent.map { run($0, past: false) } + timetabled.enumerated().map { index, trip in run(trip, past: index < gone) }
        return Board(direction: direction, runs: runs, nowAt: gone > 0 ? frequent.count + gone : nil,
                     openAt: opening > 0 ? timetabled[opening - 1].id : runs.first?.id)
    }

    /// The board's two directions, in `direction_id` order, or nil when the
    /// runs do not split into exactly two: a feed without `direction_id`, or
    /// one that gives only some runs one, keeps a single board.
    private static func directions(of trips: [TripSummary]) -> [RunDirection]? {
        var ids: [Int] = []
        for trip in trips {
            guard let id = trip.directionID else { return nil }
            if !ids.contains(id) { ids.append(id) }
        }
        guard ids.count == 2 else { return nil }
        var directions: [RunDirection] = []
        for id in ids.sorted() {
            let inDirection = trips.filter { $0.directionID == id }
            guard let headsign = mostCommon(inDirection.map(\.headsign)),
                  let ends = mostCommon(inDirection.map { StopPair(first: $0.firstStop, last: $0.lastStop) }) else { return nil }
            directions.append(RunDirection(id: id, headsign: headsign, firstStop: ends.first, lastStop: ends.last))
        }
        return directions
    }

    private struct StopPair: Hashable {
        let first: String
        let last: String
    }

    /// The value most of these give, a tie going to the one that comes first.
    private static func mostCommon<Value: Hashable>(_ values: [Value]) -> Value? {
        var counts: [Value: Int] = [:]
        var order: [Value] = []
        for value in values {
            if counts[value] == nil { order.append(value) }
            counts[value, default: 0] += 1
        }
        // `max` keeps an earlier value over a later equal one.
        return order.max { (counts[$0] ?? 0) < (counts[$1] ?? 0) }
    }
}
