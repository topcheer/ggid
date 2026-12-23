import Foundation
import Security

/// ``SessionStoring`` backed by the iOS / macOS Keychain.
///
/// One generic password item holds the JSON-encoded ``Session``. The item is
/// `kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly`, so tokens never leave
/// the device through backups and are readable once the user has unlocked
/// once (including in background). Pass a custom `accessGroup` to share the
/// session between an app and an extension.
public struct KeychainSessionStore: SessionStoring {
    private let service: String
    private let account: String
    private let accessGroup: String?

    /// `account` should separate sessions per client and tenant, e.g.
    /// `"\(clientID).\(tenantID)"` (what `GGIDClient` does by default).
    public init(account: String, accessGroup: String? = nil) {
        service = "dev.ggid.sdk.swift.session"
        self.account = account
        self.accessGroup = accessGroup
    }

    public func loadSession() -> Session? {
        var query = baseQuery()
        query[kSecReturnData as String] = true
        query[kSecMatchLimit as String] = kSecMatchLimitOne
        var item: CFTypeRef?
        let status = SecItemCopyMatching(query as CFDictionary, &item)
        guard status == errSecSuccess, let data = item as? Data else { return nil }
        guard let session = try? JSONDecoder().decode(Session.self, from: data) else {
            // Unreadable leftovers would keep the app signed out forever.
            clearSession()
            return nil
        }
        return session
    }

    public func saveSession(_ session: Session) throws {
        let data: Data
        do {
            data = try JSONEncoder().encode(session)
        } catch {
            throw GGIDError.storage(underlying: error)
        }
        var query = baseQuery()
        let attributes: [String: Any] = [kSecValueData as String: data]
        let update = SecItemUpdate(query as CFDictionary, attributes as CFDictionary)
        if update == errSecSuccess { return }
        guard update == errSecItemNotFound else {
            throw GGIDError.storage(underlying: KeychainError(status: update))
        }
        query[kSecValueData as String] = data
        query[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly
        let add = SecItemAdd(query as CFDictionary, nil)
        guard add == errSecSuccess else {
            throw GGIDError.storage(underlying: KeychainError(status: add))
        }
    }

    public func clearSession() {
        SecItemDelete(baseQuery() as CFDictionary)
    }

    private func baseQuery() -> [String: Any] {
        var query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
        ]
        if let accessGroup {
            query[kSecAttrAccessGroup as String] = accessGroup
        }
        return query
    }
}

struct KeychainError: Error, CustomStringConvertible {
    let status: OSStatus

    var description: String {
        "Keychain status \(status)"
    }
}
