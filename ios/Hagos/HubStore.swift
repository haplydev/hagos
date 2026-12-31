import Foundation
import Observation

/// A hub added to the app: one machine whose watch service serves
/// `hagos phone`.
nonisolated struct Hub: Codable, Identifiable, Hashable, Sendable {
    /// Made on this device; also names the hub's own website data store,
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
    var alerts: AlertSettings?
    /// The hub's last answer said it can send alerts to this app
    /// (`PushClient.canSend`). Nil before that answer, as for a hub saved
    /// by an older app. Only such a hub, or one with alerts on, gets a bell.
    var push: Bool?

    var showsBell: Bool { alerts != nil || push == true }
}

/// The hubs, which one is selected, and the website data stores still to
/// delete. Kept in UserDefaults.
@Observable
final class HubStore {
    private(set) var hubs: [Hub] = []
    private(set) var selectedID: UUID?
    /// Data stores of removed hubs that could not be deleted yet.
    private(set) var cleanup: [UUID] = []

    /// Old IDs stay here until the hub acknowledges removal, even offline.
    private(set) var retired: [String: HubAddress] = [:]

    @ObservationIgnored private let defaults: UserDefaults
    @ObservationIgnored private let publish: ([ShareHub]) -> Void
    private static let key = "hubs.v1"

    init(defaults: UserDefaults = .standard, publish: @escaping ([ShareHub]) -> Void = { _ in }) {
        self.publish = publish
        self.defaults = defaults
        if let data = defaults.data(forKey: Self.key),
           let saved = try? JSONDecoder().decode(Saved.self, from: data) {
            hubs = saved.hubs
            cleanup = saved.cleanup
            retired = saved.retired ?? [:]
            selectedID = hubs.contains { $0.id == saved.selected } ? saved.selected : hubs.first?.id
        }
        publishHubs()
    }

    /// Only verified hubs. Put the selected one first, also on the first
    /// launch after installing the extension over an existing app.
    private func publishHubs() {
        var shared = hubs.filter { !$0.pending && !$0.legacy }.map {
            ShareHub(id: $0.id, name: $0.name, address: $0.address)
        }
        if let index = shared.firstIndex(where: { $0.id == selectedID }) {
            shared.insert(shared.remove(at: index), at: 0)
        }
        publish(shared)
    }

    var selected: Hub? { hubs.first { $0.id == selectedID } }

    func hub(_ id: UUID) -> Hub? { hubs.first { $0.id == id } }

    /// The hub already added with this address, if any.
    func hub(at address: HubAddress) -> Hub? { hubs.first { $0.address.origin == address.origin } }

    /// Adds a hub and selects it. An address added already is not added
    /// twice, even when two scans finish together: the hub there is
    /// selected and returned.
    @discardableResult
    func add(_ address: HubAddress, name: String, pending: Bool = false, legacy: Bool = false, push: Bool? = nil) -> Hub {
        if let old = hub(at: address) {
            selectedID = old.id
            save()
            return old
        }
        let hub = Hub(id: UUID(), address: address, name: Self.name(name, for: address), pending: pending, legacy: legacy, push: push)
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
    /// you renamed it. push: whether it can send alerts to this app.
    func checked(_ id: UUID, legacy: Bool, name: String, push: Bool = false) {
        guard let i = hubs.firstIndex(where: { $0.id == id }) else { return }
        guard hubs[i].pending || hubs[i].legacy != legacy || hubs[i].push != push else { return }
        if hubs[i].pending, hubs[i].name == hubs[i].address.machine, !plainText(name, max: 40).isEmpty {
            hubs[i].name = Self.name(name, for: hubs[i].address)
        }
        hubs[i].pending = false
        hubs[i].legacy = legacy
        hubs[i].push = push
        save()
    }

    /// Two origins can reach the same registration file. Only one of
    /// them may own this device's subscription at a time.
    func checkNotificationHub(_ identity: String, for id: UUID) throws {
        if let previous = hub(id)?.alerts?.apnsHubID, previous != identity {
            throw PushClient.Problem("The hub at this address changed. Check its address, then turn notifications off and back on.")
        }
        if let other = hubs.first(where: { $0.id != id && $0.alerts?.apnsHubID == identity }) {
            throw PushClient.Problem("Notifications for this hub are already set up at \(other.address.origin). Use its bell instead.")
        }
    }

    func setAlerts(_ id: UUID, _ alerts: AlertSettings?) {
        guard let i = hubs.firstIndex(where: { $0.id == id }) else { return }
        if let old = hubs[i].alerts, old.id != alerts?.id { retired[old.id] = hubs[i].address }
        hubs[i].alerts = alerts
        save()
    }

    func removedRegistration(_ id: String) {
        retired[id] = nil
        save()
    }

    /// Removes a hub. Its data store goes on the cleanup list, as it can be
    /// deleted only once its page is closed. Another hub is selected, or
    /// none.
    func remove(_ id: UUID) {
        guard let i = hubs.firstIndex(where: { $0.id == id }) else { return }
        if let old = hubs[i].alerts { retired[old.id] = hubs[i].address }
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
        var retired: [String: HubAddress]?
    }

    private func save() {
        if let data = try? JSONEncoder().encode(Saved(hubs: hubs, selected: selectedID, cleanup: cleanup, retired: retired)) {
            defaults.set(data, forKey: Self.key)
            publishHubs()
        }
    }
}
