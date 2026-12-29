import OSLog
import UIKit

/// Tells a background relaunch by iOS from a launch the driver makes. iOS
/// relaunches an app that had a background location session when it was
/// terminated mid-trip, without showing it: no scene comes to the
/// foreground, on the phone or in the car.
enum BackgroundRelaunch {
    /// What can be seen of the app: its own state and each scene's.
    typealias Sight = (application: UIApplication.State, scenes: [UIScene.ActivationState])

    /// How long a launch has to stay unseen before it counts as a background
    /// relaunch. An ordinary launch looks the same until its scene has
    /// connected, which can be later than the first turn of the main queue.
    static let settle: Duration = .seconds(2)
    private static let step: Duration = .milliseconds(100)

    /// Whether nothing of the app is on screen. A scene still being connected
    /// (`.unattached`) is one coming to the foreground, so it counts as on
    /// screen.
    static func isInBackground(application: UIApplication.State, scenes: [UIScene.ActivationState]) -> Bool {
        application == .background && scenes.allSatisfy { $0 == .background }
    }

    /// Whether the app stays unseen for the whole of `window`. It is checked
    /// at once and then every `step`, and a scene that connects or comes to
    /// the foreground at any of those ends the wait with no.
    @MainActor
    static func staysInBackground(for window: Duration = settle,
                                  sight: () -> Sight,
                                  sleep: (Duration) async -> Void) async -> Bool {
        var waited = Duration.zero
        while true {
            let now = sight()
            guard isInBackground(application: now.application, scenes: now.scenes) else { return false }
            if waited >= window { return !Task.isCancelled }
            await sleep(step)
            waited += step
            if Task.isCancelled { return false }
        }
    }

    /// Carries on the stored trip if the launch stays unseen for `settle`.
    /// The wait runs under a background task, so iOS does not suspend the app
    /// in the middle of it.
    static func resumeIfInBackground(_ session: TripSession, time: any BackgroundTime = ApplicationBackgroundTime()) {
        Task { @MainActor in
            let sight: () -> Sight = { (UIApplication.shared.applicationState, UIApplication.shared.connectedScenes.map(\.activationState)) }
            let waiting = Task { @MainActor in
                await staysInBackground(sight: sight) { try? await Task.sleep(for: $0) }
            }
            let held = time.begin("background-relaunch-check") { waiting.cancel() }
            let background = await waiting.value
            if held != .invalid { time.end(held) }
            // What the decision saw, for checking it on a device in Console
            // (docs/ios-smoke-test.md, Check 4).
            let now = sight()
            Logger(subsystem: "org.onebusaway.vehicletracker", category: "launch").notice(
                "launch: application \(String(describing: now.application.rawValue), privacy: .public), scenes \(String(describing: now.scenes.map(\.rawValue)), privacy: .public), background relaunch \(background, privacy: .public)")
            guard background else { return }
            session.resumeAfterBackgroundLaunch()
        }
    }
}
