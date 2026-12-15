import CryptoKit
import Foundation
import Security

/// The app and service extension share only this Keychain group. Each
/// opt-in gets its own ID and secret, even after re-adding the same hub.
nonisolated struct PushSecret: Codable, Sendable {
    var name: String
    var key: Data

    static func create(name: String) -> PushSecret {
        let key = SymmetricKey(size: .bits256).withUnsafeBytes { Data($0) }
        return PushSecret(name: name, key: key)
    }

    private static func query(_ id: String) -> [String: Any] {
        [kSecClass as String: kSecClassGenericPassword,
         kSecAttrService as String: "dev.hagos.notification.v1",
         kSecAttrAccount as String: id]
    }

    func save(_ id: String) -> Bool {
        guard let data = try? JSONEncoder().encode(self) else { return false }
        var item = Self.query(id)
        item[kSecValueData as String] = data
        item[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly
        let status = SecItemAdd(item as CFDictionary, nil)
        if status == errSecDuplicateItem {
            return SecItemUpdate(Self.query(id) as CFDictionary, [kSecValueData as String: data] as CFDictionary) == errSecSuccess
        }
        return status == errSecSuccess
    }

    static func read(_ id: String) -> PushSecret? {
        var item = query(id)
        item[kSecReturnData as String] = true
        var result: CFTypeRef?
        guard SecItemCopyMatching(item as CFDictionary, &result) == errSecSuccess,
              let data = result as? Data else { return nil }
        return try? JSONDecoder().decode(Self.self, from: data)
    }

    static func remove(_ id: String) -> Bool {
        let status = SecItemDelete(query(id) as CFDictionary)
        return status == errSecSuccess || status == errSecItemNotFound
    }
}

nonisolated struct PushMessage: Sendable {
    struct Content: Decodable, Sendable {
        let title: String
        let body: String
        let path: String?
    }
    let id: String
    let name: String
    let content: Content

    static func open(_ info: [AnyHashable: Any], read: (String) -> PushSecret? = PushSecret.read) -> Self? {
        guard info["v"] as? Int == 1, let id = info["h"] as? String,
              UUID(uuidString: id)?.uuidString.lowercased() == id,
              let encoded = info["e"] as? String, encoded.utf8.count <= 4096,
              let secret = read(id), secret.key.count == 32 else { return nil }
        var b64 = encoded.replacingOccurrences(of: "-", with: "+").replacingOccurrences(of: "_", with: "/")
        while b64.utf8.count % 4 != 0 { b64.append("=") }
        guard let bytes = Data(base64Encoded: b64),
              let box = try? AES.GCM.SealedBox(combined: bytes),
              let data = try? AES.GCM.open(box, using: SymmetricKey(data: secret.key), authenticating: Data("hagos:1:\(id)".utf8)),
              let content = try? JSONDecoder().decode(Content.self, from: data) else { return nil }
        return Self(id: id, name: secret.name, content: content)
    }
}
