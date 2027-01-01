import Foundation
import SwiftUI
import UIKit

/// Text the driver reads at a glance. Every string here is short on purpose.
enum Formatters {
    nonisolated static func clock(_ date: Date, timezone: String, locale: Locale = .current) -> String {
        let zone = TimeZone(identifier: timezone) ?? .current
        var style = Date.FormatStyle(date: .omitted, time: .shortened, locale: locale)
        style.timeZone = zone
        let time = date.formatted(style)
        guard wallTimeRepeats(date, in: zone) else { return time }
        // As Android's departure board: the offset tells apart the two
        // occurrences of a clock time that happens twice, as in the hour the
        // clocks go back. Every other time stays as it is.
        let seconds = zone.secondsFromGMT(for: date)
        let magnitude = abs(seconds)
        func twoDigits(_ value: Int) -> String { value < 10 ? "0\(value)" : "\(value)" }
        let offset = "GMT\(seconds < 0 ? "-" : "+")\(twoDigits(magnitude / 3600)):\(twoDigits((magnitude % 3600) / 60))"
        return "\(time) \(offset)"
    }

    /// Whether the wall-clock time at `date` happens twice on the zone's
    /// clock: once for each offset that maps that wall time to an instant the
    /// zone reads back as the same.
    private nonisolated static func wallTimeRepeats(_ date: Date, in zone: TimeZone) -> Bool {
        let offsets = Set([-2.0, 0, 2.0].map { zone.secondsFromGMT(for: date.addingTimeInterval($0 * 86_400)) })
        guard offsets.count > 1 else { return false }
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = zone
        let parts = calendar.dateComponents([.year, .month, .day, .hour, .minute, .second], from: date)
        var wallParts = DateComponents()
        wallParts.year = parts.year
        wallParts.month = parts.month
        wallParts.day = parts.day
        wallParts.hour = parts.hour
        wallParts.minute = parts.minute
        wallParts.second = parts.second
        var utc = Calendar(identifier: .gregorian)
        utc.timeZone = TimeZone(secondsFromGMT: 0)!
        guard let wall = utc.date(from: wallParts) else { return false }
        let occurrences = offsets.filter { offset in
            let back = calendar.dateComponents([.year, .month, .day, .hour, .minute, .second],
                                               from: wall.addingTimeInterval(-TimeInterval(offset)))
            return back.year == parts.year && back.month == parts.month && back.day == parts.day
                && back.hour == parts.hour && back.minute == parts.minute && back.second == parts.second
        }
        return occurrences.count > 1
    }

    /// "20261024" as "Saturday, October 24": the agency's service day in words.
    /// The date is built and formatted in the agency's zone, never the
    /// device's, so the day never shifts by the two zones' offset. A string
    /// that is not a service date comes back with dashes, "2026-10-24", or as
    /// it came (Android's `serviceDay` and `serviceDateLabel`).
    static func serviceDay(_ serviceDate: String, timezone: String, locale: Locale = .current) -> String {
        guard serviceDate.count == 8, let year = Int(serviceDate.prefix(4)), let month = Int(serviceDate.dropFirst(4).prefix(2)),
              let day = Int(serviceDate.suffix(2)), let zone = TimeZone(identifier: timezone) else {
            return serviceDateLabel(serviceDate)
        }
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = zone
        let components = DateComponents(year: year, month: month, day: day)
        guard components.isValidDate(in: calendar), let date = calendar.date(from: components) else {
            return serviceDateLabel(serviceDate)
        }
        return date.formatted(Date.FormatStyle(locale: locale, calendar: calendar, timeZone: zone).weekday(.wide).month(.wide).day())
    }

    /// "20260922" as "2026-09-22"; anything else as it came.
    static func serviceDateLabel(_ serviceDate: String) -> String {
        guard serviceDate.count == 8 else { return serviceDate }
        return "\(serviceDate.prefix(4))-\(serviceDate.dropFirst(4).prefix(2))-\(serviceDate.suffix(2))"
    }

    static let metresPerKilometre = 1000.0

    static func distance(_ metres: Double) -> String {
        guard metres >= metresPerKilometre else {
            let whole = Int(metres.rounded())
            return String(localized: "\(whole) m", comment: "A distance under a kilometre, in whole metres with the short unit: to the next stop on the status card and in CarPlay, and how far off the route, as in 'Off route · 120 m'. E.g. '350 m'.")
        }
        return String(localized: "\(kilometres(metres), specifier: "%.1f") km", comment: "A distance of a kilometre or more, in kilometres to one decimal place with the short unit: to the next stop on the status card and in CarPlay, and how far off the route. E.g. '1.3 km'.")
    }

    /// `metres` in kilometres to one decimal place, rounded away from zero on
    /// a tie: printf's round-half-to-even would print "1.2 km" for 1250 m.
    static func kilometres(_ metres: Double) -> Double {
        (metres / 100).rounded() / 10
    }
}

extension Adherence {
    /// OneBusAway's convention: green on time, red early, blue late.
    var tone: StatusTone {
        switch status {
        case .onTime: .onTime
        case .early: .early
        case .late: .late
        case .offSchedule: scheduleDeviation < 0 ? .early : .late
        case .offRoute, .unscheduled: .neutral
        }
    }
}

extension TripSession {
    /// An expired token looks like any other server error to the caller; the
    /// picker screens all want the same response, ending the session and
    /// letting `RootView` fall back to `SignInView`, instead of surfacing a raw
    /// "Server error 401" alongside the form. The client has already tried a
    /// refresh, so a 401 here means the server ended the session: there is
    /// nothing left to log out of. A viewer's session, which `loadVehicles()`
    /// has ended already, needs no failure shown either: the vehicle screen
    /// says why.
    ///
    /// Ending a trip goes through here too, from `TripSheet`, `ResumeView` and
    /// `CarPlayController`. A paused trip's session ends as above, its trip
    /// kept in the store for the next sign-in. An active trip is left running,
    /// as `endSessionLocally()` does nothing then: `TripSession.end()` has
    /// already marked reporting `.authExpired`, and `TripSheet` asks the
    /// driver to sign in again.
    @discardableResult
    func handleIfUnauthorized(_ error: any Error) -> Bool {
        switch error {
        case APIError.status(401, _):
            endSessionLocally()
            return true
        case TripSessionError.viewerAccount:
            return true
        default:
            return false
        }
    }

    /// What a trip-end screen should do after `DriverTips.shared.end` throws.
    enum EndFailureAction: Equatable {
        /// The active trip is still running, but the driver's sign-in expired.
        case reauthenticate
        /// Ending the paused trip hit a 401 and signed the session out, or the
        /// request was for a trip that is no longer current.
        case ignore
        /// The same trip is still current and ending failed: offer retry.
        case retry
    }

    /// Routes an `end()` failure using the `sessionGeneration` and `trip` that
    /// started the request. Once a trip is no longer current, every failure is
    /// ignored. While the same trip remains current, a current-generation 401
    /// either signs out a paused session (`.ignore`) or prompts an active one
    /// to reauthenticate; if reauthentication already bumped
    /// `sessionGeneration` while `end()` was in flight, even a stale 401 offers
    /// `.retry` rather than silently ignoring the failed end or signing out the
    /// newer session.
    func handleEndFailure(_ error: any Error, generation: Int, trip: ActiveTrip?) -> EndFailureAction {
        guard let trip, activeTrip == trip else { return .ignore }
        switch error {
        case APIError.status(401, _), TripSessionError.viewerAccount:
            guard generation == sessionGeneration else { return .retry }
            _ = handleIfUnauthorized(error)
            if case .active = phase { return .reauthenticate }
            return .ignore
        default:
            return .retry
        }
    }
}

extension URL {
    /// This app's page in the Settings app, where its location access is set.
    static var appSettings: URL {
        // A constant iOS defines; it always parses.
        URL(string: UIApplication.openSettingsURLString)!
    }
}

extension Color {
    /// A GTFS route colour: six hex digits, with or without a leading '#'.
    /// One parser, in `UIColor`, so the badge and the map cannot disagree
    /// about what a feed's colour means.
    init?(hex: String) {
        guard let ui = UIColor(hex: hex) else { return nil }
        self.init(uiColor: ui)
    }
}

/// Which run of a route the driver is most likely about to drive.
nonisolated enum TripRun {
    /// Of the runs not over yet, the one starting nearest `now`. Not the
    /// earliest still running: on a frequent route that run can be an hour in,
    /// and the driver is about to drive the one starting nearest now. A tie
    /// goes to the later start, since the earlier run is already under way.
    /// Never a run frequencies.txt runs, whose times are its pattern's.
    ///
    /// After a run the driver has just `finished`, it is that run's next
    /// instead, and never the finished run itself: the next on its block, as
    /// `nextOnBlock` in the server's `internal/alerting/alerts.go` has it, or
    /// else one that leaves once the finished run was due in, from the stop it
    /// ended at if any does. Its block is followed as far as a run
    /// frequencies.txt runs, which leaves at no set time, and not on to another
    /// route: `route` is all of this one's runs, where `trips` can be those of
    /// one direction. A finished run frequencies.txt runs has no times of its
    /// own to go by, so only the stop counts.
    static func highlighted(in trips: [TripSummary], now: Date, after finished: TripSummary? = nil, route: [TripSummary]? = nil) -> TripSummary? {
        let ahead = trips.filter { !$0.fromFrequencies && $0.endsAt >= now && $0.id != finished?.id }
        guard let finished else { return startingNearest(now, in: ahead) }
        if !finished.fromFrequencies, !finished.blockID.isEmpty {
            let restOfBlock = (route ?? trips).filter {
                $0.blockID == finished.blockID && $0.startsAt > finished.startsAt && ($0.fromFrequencies || $0.endsAt >= now)
            }
            let timetabled = restOfBlock.sorted { $0.startsAt < $1.startsAt }.prefix { !$0.fromFrequencies }
            if let next = timetabled.first(where: trips.contains) { return next }
        }
        let since = finished.fromFrequencies ? ahead : ahead.filter { $0.startsAt >= finished.endsAt }
        return startingNearest(now, in: since.filter { !finished.lastStop.isEmpty && $0.firstStop == finished.lastStop })
            ?? startingNearest(now, in: since)
    }

    private static func startingNearest(_ now: Date, in trips: [TripSummary]) -> TripSummary? {
        trips.min { a, b in
            let fromA = abs(a.startsAt.timeIntervalSince(now)), fromB = abs(b.startsAt.timeIntervalSince(now))
            return fromA == fromB ? a.startsAt > b.startsAt : fromA < fromB
        }
    }

    /// The run the list opens at: the one just before the highlighted run, so
    /// the highlighted run is in view under it, where Android's board opens.
    /// The last run once every run is over; nil for an empty list.
    static func openAt(in trips: [TripSummary], now: Date) -> String? {
        guard let marked = highlighted(in: trips, now: now), let index = trips.firstIndex(of: marked) else {
            return trips.last?.id
        }
        return trips[max(index - 1, 0)].id
    }
}
