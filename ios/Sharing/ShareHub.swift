import Foundation
import Security

/// The only state shared with HagosShare. Its Keychain group is separate
/// from the notification keys and the app's private website data.
nonisolated struct ShareHub: Identifiable, Codable, Equatable, Sendable {
    let id: UUID
    let name: String
    let address: HubAddress

    private static var query: [String: Any] {
        [kSecClass as String: kSecClassGenericPassword,
         kSecAttrService as String: "dev.hagos.sharing.v1",
         kSecAttrAccount as String: "hubs"]
    }

    /// Called by the app. The extension only reads its own default group.
    static func save(_ hubs: [Self]) {
        guard let group = Bundle.main.object(forInfoDictionaryKey: "HagosShareGroup") as? String,
              let data = try? JSONEncoder().encode(hubs) else { return }
        var item = query
        item[kSecAttrAccessGroup as String] = group
        if hubs.isEmpty {
            SecItemDelete(item as CFDictionary)
            return
        }
        let values = [kSecValueData as String: data]
        var status = SecItemUpdate(item as CFDictionary, values as CFDictionary)
        if status == errSecItemNotFound {
            item[kSecValueData as String] = data
            item[kSecAttrAccessible as String] = kSecAttrAccessibleWhenUnlockedThisDeviceOnly
            status = SecItemAdd(item as CFDictionary, nil)
        }
        if status != errSecSuccess {
            // Never offer a stale destination if the update failed.
            SecItemDelete(item as CFDictionary)
            NSLog("Could not update Hagos Share hubs (%d).", status)
        }
    }

    static func load() -> [Self] {
        var item = query
        item[kSecReturnData as String] = true
        var value: CFTypeRef?
        guard SecItemCopyMatching(item as CFDictionary, &value) == errSecSuccess,
              let data = value as? Data,
              let hubs = try? JSONDecoder().decode([Self].self, from: data) else { return [] }
        return hubs.filter { (try? HubAddress.parse($0.address.origin)) == $0.address }
    }
}
