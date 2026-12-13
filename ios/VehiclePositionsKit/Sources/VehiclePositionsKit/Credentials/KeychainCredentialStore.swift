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
    private let service: String
    private let account: String

    /// Scopes credentials to `serverURL` so a token and `installationID` registered
    /// with one server cannot be sent to another.
    public convenience init(
        serverURL: URL,
        service: String = "org.onebusaway.vehiclepositionskit"
    ) {
        self.init(service: service, account: Self.account(for: serverURL))
    }

    public init(
        service: String = "org.onebusaway.vehiclepositionskit",
        account: String = "rider-credentials"
    ) {
        self.service = service
        self.account = account
    }

    /// Derives a fixed-length Keychain account identifier scoped to `serverURL`.
    static func account(for serverURL: URL) -> String {
        let canonical = canonicalServerKey(serverURL)
        let digest = SHA256.hash(data: Data(canonical.utf8))
        let hex = digest.map { String(format: "%02x", $0) }.joined()
        return "rider-credentials:\(hex)"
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
        let path = url.path(percentEncoded: false).trimmingCharacters(in: CharacterSet(charactersIn: "/"))
        let authority = port.map { "\(host):\($0)" } ?? host
        return "\(scheme)://\(authority)/\(path)"
    }

    public func load() throws -> RiderCredentials? {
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
        let status = SecItemDelete(itemQuery as CFDictionary)
        guard status == errSecSuccess || status == errSecItemNotFound else {
            throw KeychainError.status(status)
        }
    }

    /// Identifies the one item this store owns; every call starts from it.
    private var itemQuery: [String: Any] {
        [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
        ]
    }
}
#endif
