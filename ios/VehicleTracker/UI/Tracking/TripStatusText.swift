import Foundation

/// Every word the Tracking screen, CarPlay's Tracking templates and the Live
/// Activity show, in Android's words (`res/values/strings.xml`, `tracking_*`)
/// with "vehicle" for "bus". One place for all of them, so the phone, the car
/// and the Lock Screen cannot differ.
enum TripStatusText {
    // MARK: The status card

    static var waitingForGPS: String {
        String(localized: "Waiting for GPS", comment: "Status card answer before the trip's first position fix.")
    }

    static var onTime: String {
        String(localized: "On time", comment: "Status card answer while the vehicle is inside the on-time window.")
    }

    static func minutesLate(_ minutes: Int) -> String {
        String(localized: "\(minutes) min late", comment: "Status card answer: whole minutes behind the schedule, e.g. '3 min late'.")
    }

    static func minutesEarly(_ minutes: Int) -> String {
        String(localized: "\(minutes) min early", comment: "Status card answer: whole minutes ahead of the schedule, e.g. '2 min early'.")
    }

    /// "On time" within a minute of the schedule, otherwise whole minutes late
    /// or early, rounded to the nearest minute: Android's `deviationText`.
    static func deviation(_ seconds: TimeInterval) -> String {
        let minutes = deviationMinutes(seconds)
        if minutes > 0 { return minutesLate(minutes) }
        if minutes < 0 { return minutesEarly(-minutes) }
        return onTime
    }

    /// Whole minutes off the schedule, positive behind it, and 0 within a
    /// minute either way.
    static func deviationMinutes(_ seconds: TimeInterval) -> Int {
        guard abs(seconds) >= 60 else { return 0 }
        let minutes = Int((abs(seconds) / 60).rounded())
        return seconds > 0 ? minutes : -minutes
    }

    static var noSchedule: String {
        String(localized: "No schedule", comment: "Status card answer on a run frequencies.txt runs, whose stops' times are only the pattern every run follows, so the run is not judged early or late; also Help's row for it.")
    }

    static func offRoute(distance: String) -> String {
        String(localized: "Off route · \(distance)", comment: "Status card answer: how far the vehicle is from the route, e.g. 'Off route · 120 m'.")
    }

    /// The off-route answer as VoiceOver reads it: the distance changes with
    /// every fix, so it is left out (as Android).
    static var offRouteShort: String {
        String(localized: "Off route", comment: "The off-route answer without its distance, for VoiceOver, the stop list's vehicle row, and CarPlay's off-route banner where the distance doesn't fit.")
    }

    static var offSchedule: String {
        String(localized: "Off schedule", comment: "Status card line 1 beyond the server's schedule window. The answer above it says how far off, e.g. '20 min late'.")
    }

    static var rightRun: String {
        String(localized: "Is this the right run?", comment: "Status card line 1 after 'Off schedule': the driver most likely picked the wrong run.")
    }

    static var next: String {
        String(localized: "status.next", defaultValue: "Next", comment: "Status card line 1, before the next stop's name.")
    }

    static var from: String {
        String(localized: "From", comment: "Status card line 1 while waiting for GPS, before the trip's first stop.")
    }

    /// Two facts on one line: "7:18 AM · 232 m", "Run 1503 · Block 599-20",
    /// or "Off schedule · Next ST2 · 8:05 AM".
    /// Every join of two facts goes through here, so a language whose zero
    /// looks like "·" (Arabic and Persian digits) joins them its own way.
    nonisolated static func pair(_ first: String, _ second: String) -> String {
        String(localized: "\(first) · \(second)", comment: "Two facts on one line, e.g. a stop's scheduled time then the distance to it ('7:18 AM · 232 m'), a run's number then its block ('Run 1503 · Block 599-20'), a problem then what it means ('No connection · Riders can't see you'), or 'Off schedule' then the next stop and its time. A language whose digits can look like '·' may join them another way.")
    }

    /// `pair`, or the one fact there is: a run with no block, or a route the
    /// feed gives only one name. Nil with neither.
    nonisolated static func pairOrEither(_ first: String?, _ second: String?) -> String? {
        guard let first, let second else { return first ?? second }
        return pair(first, second)
    }

    /// The mark between the trip bar's time and its reports sent, which are
    /// separate views and can't be one `pair`.
    static var separator: String {
        String(localized: "·", comment: "The trip bar: the mark between the time since the trip started and the reports sent, e.g. '12:04 · 142 sent'. A language whose digits can look like '·' may use another mark.")
    }

    /// The next stop and when it is due: status card line 2 while off
    /// schedule, and the Live Activity's next-stop line.
    static func nextStopAndTime(name: String, time: String) -> String {
        String(localized: "Next \(name) · \(time)", comment: "The next stop's name, then its scheduled time in the agency's zone: status card line 2 while off schedule, and the Live Activity's second line.")
    }

    /// The Live Activity's next-stop line on a run frequencies.txt runs, whose
    /// stops' times are only the pattern's: the stop alone.
    static func nextStop(name: String) -> String {
        String(localized: "Next \(name)", comment: "The Live Activity's second line on a run with no times of its own (frequencies.txt): the next stop's name alone, e.g. 'Next 3rd Ave & Seneca St'.")
    }

    /// Status card line 2 while waiting for GPS on a run frequencies.txt
    /// runs, which has no start of its own: the vehicle alone.
    static func vehicle(_ name: String) -> String {
        String(localized: "Vehicle \(name)", comment: "Status card line 2 while waiting for GPS on a run with no start time of its own: the vehicle's label or fleet number, e.g. 'Vehicle 4317'.")
    }

    static func runVehicle(time: String, vehicle: String) -> String {
        String(localized: "\(time) run · \(vehicle)", comment: "Status card line 2 while waiting for GPS: the run's start time in the agency's zone, then the vehicle, e.g. '6:58 AM run · 4317'.")
    }

    static func reportsWaiting(_ count: Int) -> String {
        String(localized: "\(count) reports to send when online", comment: "Status card line 2 while reports saved with no connection wait on the iPhone, in place of the next stop's time and distance, Help's example of it, and Settings, under 'Ready to report'. The count is grouped, e.g. '1,244 reports to send when online', as the iPhone keeps up to 8,640.")
    }

    // MARK: The card for VoiceOver

    /// The card in one sentence: "On time. Next stop 3rd Ave and Seneca St,
    /// 7:18 AM, 232 metres". With no distance when none should be read.
    static func spokenNextStop(_ answer: String, name: String, time: String?, distance: String?) -> String {
        guard let time else {
            // A run frequencies.txt runs: its stops' times are the pattern's.
            if let distance {
                return String(localized: "spoken.next_stop_distance", defaultValue: "\(answer). Next stop \(name), \(distance)", comment: "VoiceOver: the status card in one sentence on a run with no times of its own. The card's answer, then the next stop's name and the distance to it, e.g. 'No schedule. Next stop 3rd Ave & Seneca St, 232 metres'.")
            }
            return String(localized: "\(answer). Next stop \(name)", comment: "VoiceOver: the status card in one sentence on a run with no times of its own, off the route. The card's answer, then the next stop's name, e.g. 'Off route. Next stop 3rd Ave & Seneca St'.")
        }
        if let distance {
            return String(localized: "\(answer). Next stop \(name), \(time), \(distance)", comment: "VoiceOver: the status card in one sentence. The card's answer, then the next stop's name, its scheduled time and the distance to it, e.g. 'On time. Next stop 3rd Ave & Seneca St, 7:18 AM, 232 metres'.")
        }
        return String(localized: "\(answer). Next stop \(name), \(time)", comment: "VoiceOver: the status card in one sentence, with no distance. The card's answer, then the next stop's name and its scheduled time, e.g. '3 min late. Next stop 3rd Ave & Seneca St, 7:18 AM'.")
    }

    static func spokenOffSchedule(_ answer: String, name: String, time: String) -> String {
        String(localized: "\(answer). Off schedule, is this the right run? Next stop \(name), \(time)", comment: "VoiceOver: the status card in one sentence while off schedule. The card's answer, then the next stop's name and its scheduled time, e.g. '20 min late. Off schedule, is this the right run? Next stop 3rd Ave & Seneca St, 7:18 AM'.")
    }

    static func spokenWaiting(name: String, vehicle: String) -> String {
        String(localized: "Waiting for GPS. From \(name), vehicle \(vehicle)", comment: "VoiceOver: the status card in one sentence before the first fix, on a run with no start time of its own. The trip's first stop, then the vehicle's label or fleet number, e.g. 'Waiting for GPS. From Northgate Station, vehicle 4317'.")
    }

    static func spokenWaiting(name: String, time: String, vehicle: String) -> String {
        String(localized: "Waiting for GPS. From \(name), \(time) run, vehicle \(vehicle)", comment: "VoiceOver: the status card in one sentence before the first fix. The trip's first stop, the run's start time in the agency's zone, then the vehicle's label or fleet number, e.g. 'Waiting for GPS. From Northgate Station, 6:58 AM run, vehicle 4317'.")
    }

    /// A distance in words, for VoiceOver: whole metres below a kilometre,
    /// then kilometres to one decimal place, rounded as the card's "1.3 km".
    static func spokenDistance(_ metres: Double) -> String {
        guard metres >= Formatters.metresPerKilometre else {
            let whole = Int(metres.rounded())
            return String(localized: "\(whole) metres", comment: "VoiceOver: a distance under a kilometre in whole metres, read in place of '232 m', e.g. '232 metres'.")
        }
        return String(localized: "\(Formatters.kilometres(metres), specifier: "%.1f") kilometres", comment: "VoiceOver: a distance in kilometres to one decimal place, read in place of '1.3 km', e.g. '1.3 kilometres'.")
    }

    // MARK: Problems under the card

    static var locationStopped: String {
        String(localized: "Location stopped", comment: "Problem line: the location stream ended during the trip.")
    }

    static var tapResume: String {
        String(localized: "Tap Resume", comment: "Problem line, after 'Location stopped': what to do. The Resume button is on the same line.")
    }

    static var resume: String {
        String(localized: "Resume", comment: "The button on the 'Location stopped' problem line that restarts location.")
    }

    static var openAppOnIPhone: String {
        String(localized: "Open the app on iPhone", comment: "Problem line: iOS refused a background location session because the app was not in the foreground.")
    }

    static var reportsStartWhenYouDo: String {
        String(localized: "Reports start when you do", comment: "Problem line, after 'Open the app on iPhone': opening the app is what restarts reporting.")
    }

    static var locationOff: String {
        String(localized: "Location off", comment: "Problem line: location access was turned off for the app during the trip.")
    }

    static var preciseLocationOff: String {
        String(localized: "Precise Location off", comment: "Problem line: Precise Location was turned off during the trip, so every fix is too coarse to report.")
    }

    static var tapToFix: String {
        String(localized: "Tap to fix", comment: "Problem line, after 'Location off' or 'Precise Location off': tapping the line opens the app's page in Settings.")
    }

    static var noGPSSignal: String {
        String(localized: "No GPS signal", comment: "Problem line: the phone has no position fix.")
    }

    static var positionPaused: String {
        String(localized: "Position paused", comment: "Problem line, after 'No GPS signal': riders see the last position until a fix returns.")
    }

    static var reportsRefused: String {
        String(localized: "Reports refused", comment: "Problem line: the server refuses the vehicle's reports (not assigned, deactivated, or no active trip).")
    }

    static var askYourDispatcher: String {
        String(localized: "Ask your dispatcher", comment: "Problem line, after 'Reports refused': only dispatch can fix the assignment.")
    }

    static var serverError: String {
        String(localized: "Server error", comment: "Problem line: the server fails or refuses the reports for a reason the driver cannot fix (a server error), so they are not in the feed.")
    }

    static var phoneClockWrong: String {
        String(localized: "Phone clock is wrong", comment: "Problem line: the server rejects the reports' timestamps.")
    }

    static var setAutomaticTime: String {
        String(localized: "Set automatic time", comment: "Problem line, after 'Phone clock is wrong': turn on automatic date and time in Settings.")
    }

    static var noConnection: String {
        String(localized: "No connection", comment: "Problem line: the app cannot reach the server.")
    }

    static var ridersCantSeeYou: String {
        String(localized: "Riders can't see you", comment: "Problem line, after 'No connection': the vehicle has dropped off riders' maps.")
    }

    /// The problem line as VoiceOver reads it: "No connection, Riders can't see you".
    static func spokenProblem(what: String, meaning: String) -> String {
        String(localized: "\(what), \(meaning)", comment: "VoiceOver: the problem line in one sentence: what happened, then what it means or what to do, e.g. 'No connection, Riders can't see you'.")
    }

    static var opensSettings: String {
        String(localized: "Opens Settings", comment: "VoiceOver hint on a problem line, or on the Language row, that opens the app's page in Settings.")
    }

    // MARK: Signed out

    static var signedOut: String {
        String(localized: "Signed out", comment: "The card that takes the status card's place once the driver's sign-in has expired.")
    }

    static var signedOutMessage: String {
        String(localized: "Reports have stopped. Your trip is still open.", comment: "Under 'Signed out': what the expired sign-in means for the trip.")
    }

    static var spokenSignedOut: String {
        String(localized: "Signed out. \(signedOutMessage)", comment: "VoiceOver: the Signed out card in one announcement, when it takes the status card's place. Then the card's message, 'Reports have stopped. Your trip is still open.'")
    }

    static var signIn: String {
        String(localized: "Sign in", comment: "The button on the Signed out card that opens the sign-in sheet.")
    }

    // MARK: The trip sheet

    static func sent(_ count: Int) -> String {
        String(localized: "\(count) sent", comment: "Trip bar: how many reports have reached the server, e.g. '142 sent'.")
    }

    /// The trip bar as VoiceOver reads it: "Route 7 to Downtown Seattle, 142 reports sent".
    static func spokenTripBar(route: String, headsign: String, sent: Int) -> String {
        if route.isEmpty {
            return String(localized: "\(headsign), \(sent) reports sent", comment: "VoiceOver: the trip bar in one sentence for a route with no short name: the headsign, then how many reports have reached the server, e.g. 'Downtown Seattle, 142 reports sent'.")
        }
        return String(localized: "Route \(route) to \(headsign), \(sent) reports sent", comment: "VoiceOver: the trip bar in one sentence: the route's short name, the headsign, then how many reports have reached the server, e.g. 'Route 7 to Downtown Seattle, 142 reports sent'.")
    }

    static var endTrip: String {
        String(localized: "End trip", comment: "The button on the trip bar and on the last stop's card that ends the trip, and the confirming button in the 'End this trip?' alert.")
    }

    static var ending: String {
        String(localized: "Ending…", comment: "On the End trip button while the end is being sent to the server.")
    }

    static var run: String {
        String(localized: "Run", comment: "Trip sheet row label: the run's start time and the vehicle follow it.")
    }

    static var reports: String {
        String(localized: "Reports", comment: "Trip sheet row label: whether reports are reaching the server follows it.")
    }

    static var reporting: String {
        String(localized: "Reporting", comment: "Trip sheet Reports row: reports are reaching the server.")
    }

    static var notReporting: String {
        String(localized: "Not reporting", comment: "Trip sheet Reports row: reports are not reaching the server (no connection, refused, or a wrong clock).")
    }

    static var noGPS: String {
        String(localized: "No GPS", comment: "Trip sheet Reports row: there is no position to report.")
    }

    static var reportsStopped: String {
        String(localized: "Reports stopped", comment: "Trip sheet Reports row: the sign-in expired, so nothing is sent until the driver signs in again.")
    }

    static func stopsPassed(_ count: Int) -> String {
        String(localized: "\(count) stops passed", comment: "Trip sheet stop list: the folded row standing in for the stops the vehicle has already passed, e.g. '6 stops passed'.")
    }

    static var expanded: String {
        String(localized: "expanded", comment: "VoiceOver value of the folded stops row while the stops it stands for are showing.")
    }

    static var collapsed: String {
        String(localized: "collapsed", comment: "VoiceOver value of the folded stops row while the stops it stands for are hidden.")
    }

    /// A stop row in one sentence: "3rd Ave and Seneca St, next stop, 7:18 AM".
    static func spokenStopRow(name: String, time: String?, kind: StopRows.Kind) -> String {
        guard let time else {
            // A run frequencies.txt runs: its stops' times are the pattern's.
            return switch kind {
            case .next: String(localized: "\(name), next stop", comment: "VoiceOver: a stop list row for the next stop on a run with no times of its own: the stop's name, e.g. '3rd Ave & Seneca St, next stop'.")
            case .last: String(localized: "\(name), last stop", comment: "VoiceOver: a stop list row for the end of the line on a run with no times of its own: the stop's name, e.g. 'Downtown Transit Center, last stop'.")
            case .passed: String(localized: "\(name), passed", comment: "VoiceOver: a stop list row for a passed stop on a run with no times of its own: the stop's name, e.g. 'Northgate Station, passed'.")
            case .upcoming: name
            }
        }
        return switch kind {
        case .next:
            String(localized: "\(name), next stop, \(time)", comment: "VoiceOver: a stop list row for the next stop: the stop's name, then its scheduled time, e.g. '3rd Ave & Seneca St, next stop, 7:18 AM'.")
        case .last:
            String(localized: "\(name), last stop, \(time)", comment: "VoiceOver: a stop list row for the end of the line: the stop's name, then its scheduled time, e.g. 'Downtown Transit Center, last stop, 7:52 AM'.")
        case .passed:
            String(localized: "\(name), passed, \(time)", comment: "VoiceOver: a stop list row for a stop the vehicle has passed: the stop's name, then its scheduled time, e.g. 'Northgate Station, passed, 6:58 AM'.")
        case .upcoming:
            String(localized: "\(name), \(time)", comment: "VoiceOver: a stop list row for a stop still ahead: the stop's name, then its scheduled time, e.g. 'Pine St & 4th Ave, 7:24 AM'.")
        }
    }

    /// The next stop's mark on the map: "Next stop, 3rd Ave and Seneca St".
    static func spokenNextStopMark(name: String) -> String {
        String(localized: "Next stop, \(name)", comment: "VoiceOver: the next stop's mark on the map, with the stop's name, e.g. 'Next stop, 3rd Ave & Seneca St'.")
    }

    /// The vehicle's row in one sentence: "Vehicle 4317, 3 min late".
    static func spokenVehicleRow(name: String, status: String?) -> String {
        guard let status else {
            return String(localized: "Vehicle \(name)", comment: "VoiceOver: the vehicle's row of the stop list before the first fix, and the vehicle on the map: its label or fleet number, e.g. 'Vehicle 4317'.")
        }
        return String(localized: "Vehicle \(name), \(status)", comment: "VoiceOver: the vehicle's row of the stop list: its label or fleet number, then the status card's answer, e.g. 'Vehicle 4317, 3 min late'.")
    }

    static var recenter: String {
        String(localized: "Re-center", comment: "The button over the map, once the driver has dragged it away from the vehicle, that makes the map follow the vehicle again.")
    }

    static var recenterAccessibilityLabel: String {
        String(localized: "Re-center the map on the vehicle", comment: "VoiceOver label of the Re-center button over the map.")
    }

    // MARK: Ending the trip

    static var endTripTitle: String {
        String(localized: "End this trip?", comment: "Title of the alert that confirms ending the trip.")
    }

    static func endTripMessage(route: String, time: String, count: Int) -> String {
        String(localized: "Reports stop, and route \(route)'s \(time) run is marked complete. \(count) reports were sent.", comment: "Message of the 'End this trip?' alert: the route's short name, the run's start time in the agency's zone, then how many reports reached the server, e.g. 'Reports stop, and route 7's 6:58 AM run is marked complete. 142 reports were sent.'")
    }

    /// The same, for a trip whose route has no short name.
    static func endTripMessage(count: Int) -> String {
        String(localized: "Reports stop, and this run is marked complete. \(count) reports were sent.", comment: "Message of the 'End this trip?' alert for a route with no short name: how many reports reached the server, e.g. 'Reports stop, and this run is marked complete. 142 reports were sent.'")
    }

    static var keepGoing: String {
        String(localized: "Keep going", comment: "The button that closes the last stop's card, and the cancel button of the 'End this trip?' and 'Trip not ended yet' alerts: the trip carries on.")
    }

    static var lastStopTitle: String {
        String(localized: "You've reached the last stop", comment: "On a card with End trip and Keep going, once the vehicle has come to the last stop of its trip.")
    }

    static var notEndedTitle: String {
        String(localized: "Trip not ended yet", comment: "Title of the alert shown when the server did not confirm the end of the trip.")
    }

    static var notEndedMessage: String {
        String(localized: "The server didn't confirm the end. Check your signal and try again, or stop reporting on this phone now.", comment: "Message of the 'Trip not ended yet' alert.")
    }

    static var tryAgain: String {
        String(localized: "Try again", comment: "Button in the 'Trip not ended yet' alert, and on the Resume screen after a failed end: send the end again.")
    }

    static var endOnThisPhone: String {
        String(localized: "End on this phone", comment: "Button in the 'Trip not ended yet' alert, and on the Resume screen after a failed end: stop reporting now; the end is sent before the driver's next start.")
    }

    // MARK: The Live Activity

    /// Once the app has stopped updating the Live Activity: suspended or
    /// closed, so nothing is being sent (Android's resume notification).
    static var reportsPaused: String {
        String(localized: "Reports paused", comment: "Live Activity, once the app has stopped updating it: reports are not being sent. Followed by 'Open the app to keep reporting.'")
    }

    /// What a location problem's line says on the Live Activity, in place of
    /// "Tap Resume" or "Tap to fix": a Live Activity can't take the tap, and
    /// the car can't open Settings. Also what to do once reports have paused.
    static var openTheAppToKeepReporting: String {
        String(localized: "Open the app to keep reporting.", comment: "Live Activity: what to do about a location problem, or about reports that have paused, which only the app can fix.")
    }

    static var openTheAppToSignIn: String {
        String(localized: "Open the app to sign in.", comment: "Live Activity, under 'Signed out': the sign-in expired and reports have stopped until the driver signs in again.")
    }

    /// The minutes off schedule in the compact Dynamic Island: "6 min".
    static func minutesShort(_ minutes: Int) -> String {
        String(localized: "\(minutes) min", comment: "Live Activity, the compact Dynamic Island: whole minutes late or early, beside the status symbol.")
    }

    /// The Live Activity in one sentence: "Route 7 to Downtown Seattle. On
    /// time. Next stop 3rd Ave and Seneca St, 7:18 AM".
    static func spokenLiveActivity(route: String, headsign: String, status: String) -> String {
        if route.isEmpty {
            return String(localized: "\(headsign). \(status)", comment: "VoiceOver: the Live Activity in one sentence for a route with no short name: the headsign, then the status card's or the problem's sentence.")
        }
        return String(localized: "Route \(route) to \(headsign). \(status)", comment: "VoiceOver: the Live Activity in one sentence: the route's short name, the headsign, then the status card's or the problem's sentence.")
    }
}
