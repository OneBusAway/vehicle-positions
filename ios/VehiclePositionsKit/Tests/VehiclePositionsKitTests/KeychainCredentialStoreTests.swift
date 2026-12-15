#if os(iOS)
import Foundation
import Security
import Testing
@testable import VehiclePositionsKit

/// The keychain answers `errSecMissingEntitlement` (-34018) to a process with no
/// application identifier, and that is exactly what a SwiftPM test bundle is on
/// the simulator: it is loaded by the runtime's `xctest` helper rather than by a
/// signed host app. So the round trip runs wherever the keychain is usable — a
/// device, or a host app embedding these tests — and reports itself skipped here.
@Suite(.serialized, .enabled(if: KeychainProbe.isUsable, "the test bundle has no keychain entitlement"))
struct KeychainCredentialStoreTests {
    @Test func roundTripAndClear() throws {
        let store = KeychainCredentialStore(
            service: "org.onebusaway.vehiclepositionskit.tests",
            account: UUID().uuidString
        )
        #expect(try store.load() == nil)
        let creds = RiderCredentials(installationID: "inst", riderID: "r1", token: "tok")
        try store.save(creds)
        #expect(try store.load() == creds)
        try store.save(RiderCredentials(installationID: "inst", riderID: "r1", token: "tok2"))
        #expect(try store.load()?.token == "tok2", "save overwrites")
        try store.clear()
        #expect(try store.load() == nil)
        try store.clear() // idempotent
    }

    @Test func separateServerURLsIsolateCredentials() throws {
        let service = "org.onebusaway.vehiclepositionskit.tests.\(UUID().uuidString)"
        let storeA = KeychainCredentialStore(serverURL: URL(string: "https://a.example.org")!, service: service)
        let storeB = KeychainCredentialStore(serverURL: URL(string: "https://b.example.org")!, service: service)
        defer {
            try? storeA.clear()
            try? storeB.clear()
        }

        let credsA = RiderCredentials(installationID: "inst-a", riderID: "ra", token: "tok-a")
        try storeA.save(credsA)
        #expect(try storeA.load() == credsA)
        #expect(try storeB.load() == nil)
    }

    @Test func scopedLoadDeletesLegacyItemWithoutAdoptingIt() throws {
        let service = "org.onebusaway.vehiclepositionskit.tests.\(UUID().uuidString)"
        let legacy = KeychainCredentialStore(service: service, account: KeychainCredentialStore.legacyAccount)
        let scoped = KeychainCredentialStore(serverURL: URL(string: "https://a.example.org")!, service: service)
        defer {
            try? legacy.clear()
            try? scoped.clear()
        }

        try legacy.save(RiderCredentials(installationID: "old", riderID: "r0", token: "tok-old"))
        #expect(try scoped.load() == nil)
        #expect(try legacy.load() == nil)
    }

    @Test func scopedClearDeletesLegacyItem() throws {
        let service = "org.onebusaway.vehiclepositionskit.tests.\(UUID().uuidString)"
        let legacy = KeychainCredentialStore(service: service, account: KeychainCredentialStore.legacyAccount)
        let scoped = KeychainCredentialStore(serverURL: URL(string: "https://a.example.org")!, service: service)
        defer { try? legacy.clear() }

        try legacy.save(RiderCredentials(installationID: "old", token: "tok-old"))
        try scoped.clear()
        #expect(try legacy.load() == nil)
    }
}

@Suite struct KeychainCredentialAccountTests {
    @Test func isolatesDistinctServersAndNormalizesEquivalentURLs() {
        let canonical = KeychainCredentialStore.account(for: URL(string: "https://vp.example.org")!)
        let upperTrailingDefaultPort = KeychainCredentialStore.account(for: URL(string: "https://VP.EXAMPLE.ORG:443/")!)
        #expect(canonical == upperTrailingDefaultPort)

        let otherHost = KeychainCredentialStore.account(for: URL(string: "https://staging.example.org")!)
        let otherScheme = KeychainCredentialStore.account(for: URL(string: "http://vp.example.org")!)
        let otherPort = KeychainCredentialStore.account(for: URL(string: "https://vp.example.org:8443")!)
        let pathA = KeychainCredentialStore.account(for: URL(string: "https://vp.example.org/agency-a")!)
        let pathATrailing = KeychainCredentialStore.account(for: URL(string: "https://vp.example.org/agency-a/")!)
        let pathB = KeychainCredentialStore.account(for: URL(string: "https://vp.example.org/agency-b")!)

        #expect(pathA == pathATrailing)
        #expect(Set([canonical, otherHost, otherScheme, otherPort, pathA, pathB]).count == 6)
    }

    @Test func keepsEncodedSlashDistinctFromPathSeparator() {
        let encoded = KeychainCredentialStore.account(for: URL(string: "https://vp.example.org/agency%2Fa")!)
        let separated = KeychainCredentialStore.account(for: URL(string: "https://vp.example.org/agency/a")!)

        #expect(encoded != separated)
    }

    @Test func isolatesExtraSlashesThatTransportPreserves() {
        let root = KeychainCredentialStore.account(for: URL(string: "https://vp.example.org")!)
        let rootTrailing = KeychainCredentialStore.account(for: URL(string: "https://vp.example.org/")!)
        let rootDouble = KeychainCredentialStore.account(for: URL(string: "https://vp.example.org//")!)
        #expect(root == rootTrailing)
        #expect(root != rootDouble)

        let path = KeychainCredentialStore.account(for: URL(string: "https://vp.example.org/agency-a")!)
        let pathTrailing = KeychainCredentialStore.account(for: URL(string: "https://vp.example.org/agency-a/")!)
        let pathDoubleTrailing = KeychainCredentialStore.account(for: URL(string: "https://vp.example.org/agency-a//")!)
        let pathDoubleLeading = KeychainCredentialStore.account(for: URL(string: "https://vp.example.org//agency-a")!)
        #expect(path == pathTrailing)
        #expect(Set([path, pathDoubleTrailing, pathDoubleLeading]).count == 3)
    }
}

/// Asks the keychain one harmless question to find out whether this process may
/// talk to it at all. Only the missing entitlement disables the suite: every
/// other failure is a real one and belongs in the test, not in the gate.
enum KeychainProbe {
    static let isUsable: Bool = {
        do {
            _ = try KeychainCredentialStore(
                service: "org.onebusaway.vehiclepositionskit.tests.probe",
                account: UUID().uuidString
            ).load()
            return true
        } catch KeychainError.status(errSecMissingEntitlement) {
            return false
        } catch {
            return true
        }
    }()
}
#endif
