import Foundation
import Observation

/// A hub added to the app: one machine whose watch service serves
/// `hagos phone`.
nonisolated struct Hub: Codable, Identifiable, Hashable, Sendable {
    /// Made on this phone; also names the hub's own website data store,
    /// so cookies, drafts and history stay apart. Adding the same address
    /// again after removing it gives a new one.
    let id: UUID
    let address: HubAddress
    /// The name shown, which you can change. The host is shown next to it.
    var name: String
    /// Saved while the hub did not answer: it is checked before its page loads.
    var pending: Bool
    /// From before GET /api/hub.
    var legacy: Bool
}

/// The hubs, which one is selected, and the website data stores still to
/// delete. Kept in UserDefaults.
@Observable
final class HubStore {
    private(set) var hubs: [Hub] = []
    private(set) var selectedID: UUID?
    /// Data stores of removed hubs that could not be deleted yet.
    private(set) var cleanup: [UUID] = []

    @ObservationIgnored private let defaults: UserDefaults
    private static let key = "hubs.v1"

    init(defaults: UserDefaults = .standard) {
        self.defaults = defaults
        if let data = defaults.data(forKey: Self.key),
           let saved = try? JSONDecoder().decode(Saved.self, from: data) {
            hubs = saved.hubs
            cleanup = saved.cleanup
            selectedID = hubs.contains { $0.id == saved.selected } ? saved.selected : hubs.first?.id
        }
    }

    var selected: Hub? { hubs.first { $0.id == selectedID } }

    func hub(_ id: UUID) -> Hub? { hubs.first { $0.id == id } }

    /// The hub already added with this address, if any.
    func hub(at address: HubAddress) -> Hub? { hubs.first { $0.address.origin == address.origin } }

    /// Adds a hub and selects it. An address added already is not added
    /// twice, even when two scans finish together: the hub there is
    /// selected and returned.
    @discardableResult
    func add(_ address: HubAddress, name: String, pending: Bool = false, legacy: Bool = false) -> Hub {
        if let old = hub(at: address) {
            selectedID = old.id
            save()
            return old
        }
        let hub = Hub(id: UUID(), address: address, name: Self.name(name, for: address), pending: pending, legacy: legacy)
        hubs.append(hub)
        selectedID = hub.id
        save()
        return hub
    }

    func select(_ id: UUID) {
        guard hubs.contains(where: { $0.id == id }) else { return }
        selectedID = id
        save()
    }

    func rename(_ id: UUID, to name: String) {
        guard let i = hubs.firstIndex(where: { $0.id == id }) else { return }
        hubs[i].name = Self.name(name, for: hubs[i].address)
        save()
    }

    /// What the hub said when it was last checked. A hub saved while it did
    /// not answer got the machine's name; it takes the hub's own name, unless
    /// you renamed it.
    func checked(_ id: UUID, legacy: Bool, name: String) {
        guard let i = hubs.firstIndex(where: { $0.id == id }) else { return }
        guard hubs[i].pending || hubs[i].legacy != legacy else { return }
        if hubs[i].pending, hubs[i].name == hubs[i].address.machine, !plainText(name, max: 40).isEmpty {
            hubs[i].name = Self.name(name, for: hubs[i].address)
        }
        hubs[i].pending = false
        hubs[i].legacy = legacy
        save()
    }

    /// Removes a hub. Its data store goes on the cleanup list, as it can be
    /// deleted only once its page is closed. Another hub is selected, or
    /// none.
    func remove(_ id: UUID) {
        guard let i = hubs.firstIndex(where: { $0.id == id }) else { return }
        hubs.remove(at: i)
        if !cleanup.contains(id) { cleanup.append(id) }
        if selectedID == id { selectedID = hubs.isEmpty ? nil : hubs[min(i, hubs.count - 1)].id }
        save()
    }

    /// The data store of a removed hub is gone.
    func cleaned(_ id: UUID) {
        cleanup.removeAll { $0 == id }
        save()
    }

    /// name as shown: plain text, 40 characters at most, or the machine's
    /// name when empty.
    static func name(_ name: String, for address: HubAddress) -> String {
        let n = plainText(name, max: 40)
        return n.isEmpty ? address.machine : n
    }

    private struct Saved: Codable {
        var hubs: [Hub]
        var selected: UUID?
        var cleanup: [UUID]
    }

    private func save() {
        if let data = try? JSONEncoder().encode(Saved(hubs: hubs, selected: selectedID, cleanup: cleanup)) {
            defaults.set(data, forKey: Self.key)
        }
    }
}
