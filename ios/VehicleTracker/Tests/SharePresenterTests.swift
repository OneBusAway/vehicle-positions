import Foundation
import Testing
import UIKit
@testable import VehicleTracker

/// Share diagnostics hands its file to the system share sheet, which can come
/// up only over a screen with nothing else up. One at a time: a window put up
/// while another's sheet is still coming keeps that sheet from showing.
@MainActor @Suite(.serialized) struct SharePresenterTests {
    /// A screen in a window, and the host for the sheet inside it, as Settings
    /// has it.
    func screen() throws -> (UIWindow, UIViewController) {
        let scene = try #require(UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }.first)
        let window = UIWindow(windowScene: scene)
        let root = UIViewController()
        window.rootViewController = root
        window.isHidden = false
        let host = UIViewController()
        root.addChild(host)
        root.view.addSubview(host.view)
        host.didMove(toParent: root)
        window.layoutIfNeeded()
        try #require(host.view.window === window, "UIKit presents only from a screen that is in its window")
        return (window, host)
    }

    /// Takes down whatever is up and then the window, so the next test's
    /// sheet can show.
    func close(_ window: UIWindow) async {
        window.rootViewController?.dismiss(animated: false)
        _ = await eventually(within: 5) { window.rootViewController?.presentedViewController == nil }
        window.isHidden = true
    }

    func file() throws -> URL {
        let url = URL.temporaryDirectory.appending(path: "share-\(UUID().uuidString).txt")
        try Data("diagnostics".utf8).write(to: url)
        return url
    }

    /// The share sheet takes a moment to come up for a file: it reads the
    /// file's details first.
    func sheetUp(over host: UIViewController) async -> Bool {
        await eventually(within: 10) { host.presentedViewController is UIActivityViewController }
    }

    @Test func theSheetComesUpWithTheFile() async throws {
        let (window, host) = try screen()
        let url = try file()
        defer { DiagnosticsFile.remove(url) }
        var done = false

        SharePresenter().offer(url, from: host) { done = true }

        #expect(await sheetUp(over: host))
        #expect(!done)
        await close(window)
    }

    /// The screen is drawn again while the sheet is up: it stays, with its
    /// file.
    @Test func theSheetStaysUpWhenTheScreenIsDrawnAgain() async throws {
        let (window, host) = try screen()
        let url = try file()
        defer { DiagnosticsFile.remove(url) }
        let presenter = SharePresenter()
        var done = false
        presenter.offer(url, from: host) { done = true }
        try #require(await sheetUp(over: host))
        let sheet = try #require(host.presentedViewController)

        presenter.offer(url, from: host) { done = true }
        await Task.yield()

        #expect(host.presentedViewController === sheet)
        #expect(FileManager.default.fileExists(atPath: url.path()))
        #expect(!done)
        await close(window)
    }

    /// The welcome came up over Settings while the file was being written. The
    /// sheet can't show over it, so the file goes and Share diagnostics works
    /// again, rather than staying disabled until the driver leaves Settings.
    @Test func aFileForACoveredScreenIsLetGo() async throws {
        let (window, host) = try screen()
        let welcome = UIViewController()
        window.rootViewController?.present(welcome, animated: false)
        try #require(await eventually { host.presentedViewController === welcome })
        let url = try file()
        var done = false

        SharePresenter().offer(url, from: host) { done = true }

        #expect(await eventually { done })
        #expect(!FileManager.default.fileExists(atPath: url.path()))
        #expect(host.presentedViewController === welcome)
        await close(window)
    }
}
