import Foundation

/// UserDefaults that keep nothing on disk: the tests also run on a Mac
/// (make mac-test), where each suite would leave a file in
/// ~/Library/Preferences.
nonisolated final class MemoryDefaults: UserDefaults, @unchecked Sendable {
    private let lock = NSLock()
    private var values: [String: Any] = [:]

    override func object(forKey key: String) -> Any? { lock.withLock { values[key] } }

    override func data(forKey key: String) -> Data? { object(forKey: key) as? Data }

    override func double(forKey key: String) -> Double { object(forKey: key) as? Double ?? 0 }

    override func set(_ value: Any?, forKey key: String) { lock.withLock { values[key] = value } }

    override func set(_ value: Double, forKey key: String) { set(value as Any?, forKey: key) }
}
