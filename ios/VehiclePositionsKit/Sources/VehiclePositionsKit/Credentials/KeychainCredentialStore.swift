#if os(iOS)
import CryptoKit
import Foundation
import Security

/// A Keychain call that failed for a reason the SDK cannot act on.
public enum KeychainError: Error, Equatable {
    case status(OSStatus)
}

/// The shipping ``CredentialStore``: a generic-password item per account scope,
/// readable after the first unlock and never synced off the device, holding the
/// JSON-encoded ``RiderCredentials``.
public final class KeychainCredentialStore: CredentialStore {
    /// The unscoped account written before credentials were keyed by server.
    /// Nothing records which server issued that item, so it is never read or
    /// adopted, only deleted.
    static let legacyAccount = "rider-credentials"

    private let service: String
    private let account: String
    private let removesLegacyItem: Bool

    /// Scopes credentials to `serverURL` so a token and `installationID` registered
    /// with one server cannot be sent to another.
    ///
    /// A store made this way also deletes the legacy unscoped item, on `load()`
    /// and on `clear()`, so its bearer token is not left behind in the Keychain.
    public init(
        serverURL: URL,
        service: String = "org.onebusaway.vehiclepositionskit"
    ) {
        self.service = service
        self.account = Self.account(for: serverURL)
        self.removesLegacyItem = true
    }

    /// A store for exactly the item named by `service` and `account`. It never
    /// touches any other item.
    public init(
        service: String = "org.onebusaway.vehiclepositionskit",
        account: String
    ) {
        self.service = service
        self.account = account
        self.removesLegacyItem = false
    }

    /// Derives a fixed-length Keychain account identifier scoped to `serverURL`.
    static func account(for serverURL: URL) -> String {
        let canonical = canonicalServerKey(serverURL)
        let digest = SHA256.hash(data: Data(canonical.utf8))
        let hex = digest.map { String(format: "%02x", $0) }.joined()
        return "\(legacyAccount):\(hex)"
    }

    private static func canonicalServerKey(_ url: URL) -> String {
        guard let scheme = url.scheme?.lowercased(), let host = url.host()?.lowercased() else {
            return url.absoluteString
        }
        let defaultPort: Int? = switch scheme {
        case "http": 80
        case "https": 443
        default: nil
        }
        let port = url.port ?? defaultPort
        // Encoded and normalized like RideTransport: remove at most one trailing
        // slash so `/agency-a/` and `/agency-a//` (or `//agency-a`) do not share
        // credentials when the transport hits distinct endpoint paths.
        var path = URLComponents(url: url, resolvingAgainstBaseURL: false)?.percentEncodedPath ?? url.path(percentEncoded: true)
        if path.hasSuffix("/") { path.removeLast() }
        let authority = port.map { "\(host):\($0)" } ?? host
        return "\(scheme)://\(authority)\(path)"
    }

    public func load() throws -> RiderCredentials? {
        // Best effort: a failed cleanup must not stop a ride, and the next
        // load tries again.
        if removesLegacyItem { try? delete(account: Self.legacyAccount) }

        var query = itemQuery
        query[kSecReturnData as String] = true
        query[kSecMatchLimit as String] = kSecMatchLimitOne

        var item: CFTypeRef?
        let status = SecItemCopyMatching(query as CFDictionary, &item)
        switch status {
        case errSecSuccess:
            guard let data = item as? Data else { throw KeychainError.status(errSecInvalidData) }
            do {
                return try JSONDecoder().decode(RiderCredentials.self, from: data)
            } catch is DecodingError {
                // An item written by an incompatible build. Throwing would make
                // every `start` fail forever; treat it as no credentials and
                // clear it, so the next call registers the device afresh.
                try? clear()
                return nil
            }
        case errSecItemNotFound:
            return nil
        default:
            throw KeychainError.status(status)
        }
    }

    /// Updates the item in place when it exists, and only adds when it does
    /// not. Deleting first would be simpler, but a failing `SecItemAdd` would
    /// then have thrown the stored `installationID` away — and that identity
    /// is what the server knows this device by, so losing it re-registers the
    /// device as a stranger. The accessibility attribute belongs to the item,
    /// so it is set on the add and left alone by the update.
    public func save(_ credentials: RiderCredentials) throws {
        let data = try JSONEncoder().encode(credentials)

        let updated = SecItemUpdate(
            itemQuery as CFDictionary,
            [kSecValueData as String: data] as CFDictionary
        )
        if updated == errSecSuccess { return }
        guard updated == errSecItemNotFound else { throw KeychainError.status(updated) }

        var attributes = itemQuery
        attributes[kSecValueData as String] = data
        attributes[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly
        let status = SecItemAdd(attributes as CFDictionary, nil)
        guard status == errSecSuccess else { throw KeychainError.status(status) }
    }

    public func clear() throws {
        try delete(account: account)
        if removesLegacyItem { try delete(account: Self.legacyAccount) }
    }

    private func delete(account: String) throws {
        let status = SecItemDelete(query(account: account) as CFDictionary)
        guard status == errSecSuccess || status == errSecItemNotFound else {
            throw KeychainError.status(status)
        }
    }

    /// Identifies the one item this store owns; every call starts from it.
    private var itemQuery: [String: Any] {
        query(account: account)
    }

    private func query(account: String) -> [String: Any] {
        [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
        ]
    }
}
#endif
