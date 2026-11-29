import Foundation
import SwiftUI
import Testing
import UIKit
@testable import VehicleTracker

/// During a trip in Low Power Mode, which lets the screen lock even on the
/// charger: "On while charging" says so while it is on, and only then.
@MainActor @Suite(.serialized) struct TripSettingsLowPowerTests {
    let power = FakePowerSource()

    func shown() throws -> UIWindow {
        try AccessibilityClient.turnOn()
        let api = FakeTrackerAPI()
        let defaults = UserDefaults(suiteName: "TripSettingsLowPowerTests-\(UUID().uuidString)")!
        let session = TripSession(settings: AppSettings(defaults: defaults), tokens: InMemoryTokenStore(), store: InMemoryActiveTripStore(),
                                  locations: FakeLocationSource(), access: FakeLocationAccess(), makeAPI: { _, _ in api })
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        window.rootViewController = UIHostingController(
            rootView: NavigationStack { TripSettingsView() }
                .environment(session)
                .environment(ScreenAwakeCoordinator(power: power, idleTimer: FakeIdleTimer()))
        )
        window.isHidden = false
        window.layoutIfNeeded()
        return window
    }

    /// Whether anything on the page, as VoiceOver walks it, has `text` in its label.
    func says(_ text: String, in window: UIWindow) -> Bool {
        AccessibilityClient.elements(in: window).contains { $0.accessibilityLabel?.contains(text) == true }
    }

    @Test func theLineComesAndGoesWithLowPowerMode() async throws {
        let window = try shown()
        defer { window.isHidden = true }
        #expect(await eventually(within: 5) { says(TripSettingsText.name(of: .charging), in: window) })
        #expect(!says(TripSettingsText.lowPowerMode, in: window), "not while Low Power Mode is off")

        power.setLowPowerMode(true)
        #expect(await eventually(within: 5) { says(TripSettingsText.lowPowerMode, in: window) })

        power.setLowPowerMode(false)
        #expect(await eventually(within: 5) { !says(TripSettingsText.lowPowerMode, in: window) })
    }

    @Test func itShowsAtOnceWhenThePageOpensInLowPowerMode() async throws {
        power.setLowPowerMode(true)
        let window = try shown()
        defer { window.isHidden = true }
        #expect(await eventually(within: 5) { says(TripSettingsText.lowPowerMode, in: window) })
    }
}
