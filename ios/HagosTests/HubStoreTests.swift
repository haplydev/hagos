import Foundation
import Testing
@testable import Hagos

@MainActor
struct HubStoreTests {
    let defaults: UserDefaults
    let work = try! HubAddress.parse("https://work.tail1.ts.net:8400")
    let home = try! HubAddress.parse("https://home.tail2.ts.net:8400")

    init() {
        let suite = "hagos-tests-\(UUID().uuidString)"
        defaults = UserDefaults(suiteName: suite)!
        defaults.removePersistentDomain(forName: suite)
    }

    @Test func addSelectsAndKeeps() {
        let store = HubStore(defaults: defaults)
        #expect(store.hubs.isEmpty && store.selected == nil)
        let w = store.add(work, name: "Work")
        let h = store.add(home, name: "")
        #expect(store.hubs.map(\.name) == ["Work", "home"])
        #expect(store.selectedID == h.id)
        store.select(w.id)

        let again = HubStore(defaults: defaults)
        #expect(again.hubs == store.hubs)
        #expect(again.selectedID == w.id)
    }

    @Test func shareDestinationsFollowVerifiedHubs() {
        var shared: [ShareHub] = []
        let store = HubStore(defaults: defaults) { shared = $0 }
        let w = store.add(work, name: "Work", pending: true)
        let h = store.add(home, name: "Home", legacy: true)
        #expect(shared.isEmpty)

        store.checked(w.id, legacy: false, name: "Work")
        store.checked(h.id, legacy: false, name: "Home")
        #expect(shared.map(\.id) == [h.id, w.id])
        store.select(w.id)
        store.rename(w.id, to: "Office")
        #expect(shared.first == ShareHub(id: w.id, name: "Office", address: work))

        var upgraded: [ShareHub] = []
        _ = HubStore(defaults: defaults) { upgraded = $0 }
        #expect(upgraded == shared)

        store.remove(w.id)
        #expect(shared.map(\.id) == [h.id])
        store.remove(h.id)
        #expect(shared.isEmpty)
    }

    @Test func sameAddressOnce() throws {
        let store = HubStore(defaults: defaults)
        let a = store.add(work, name: "Work")
        store.add(home, name: "Home")
        // Two scans of the same code that finish together, one written another way.
        let b = store.add(try HubAddress.parse("https://WORK.tail1.ts.net:8400/"), name: "Again")
        #expect(a.id == b.id)
        #expect(store.hubs.count == 2)
        #expect(store.selectedID == a.id)
        #expect(store.hub(id: a.id)?.name == "Work")
    }

    @Test func removeSelectsAnother() {
        let store = HubStore(defaults: defaults)
        let w = store.add(work, name: "Work")
        let h = store.add(home, name: "Home")
        store.remove(h.id)
        #expect(store.selectedID == w.id)
        #expect(store.cleanup == [h.id])
        store.remove(w.id)
        #expect(store.selected == nil)
        #expect(store.cleanup == [h.id, w.id])
        store.cleaned(h.id)
        #expect(HubStore(defaults: defaults).cleanup == [w.id])
    }

    @Test func readdGetsNewID() {
        let store = HubStore(defaults: defaults)
        let first = store.add(work, name: "Work")
        store.remove(first.id)
        let second = store.add(work, name: "Work")
        #expect(first.id != second.id)
    }

    @Test func rename() {
        let store = HubStore(defaults: defaults)
        let w = store.add(work, name: "Work")
        store.rename(w.id, to: "  Office\u{202E}  ")
        #expect(store.hub(id: w.id)?.name == "Office")
        store.rename(w.id, to: "   ")
        #expect(store.hub(id: w.id)?.name == "work")
        store.rename(w.id, to: String(repeating: "n", count: 99))
        #expect(store.hub(id: w.id)?.name.count == 40)
    }

    @Test func checkedClearsPending() {
        let store = HubStore(defaults: defaults)
        let w = store.add(work, name: "Work", pending: true)
        #expect(store.hub(id: w.id)?.pending == true)
        store.checked(w.id, legacy: true, name: "")
        #expect(store.hub(id: w.id)?.pending == false)
        #expect(store.hub(id: w.id)?.legacy == true)
        store.checked(w.id, legacy: false, name: "Other")
        #expect(store.hub(id: w.id)?.legacy == false)
        // Not pending any more, and named by you: the name stays.
        #expect(store.hub(id: w.id)?.name == "Work")
    }

    @Test func pendingHubTakesItsName() {
        let store = HubStore(defaults: defaults)
        // Saved while asleep: the machine's name.
        let w = store.add(work, name: "", pending: true)
        #expect(store.hub(id: w.id)?.name == "work")
        store.checked(w.id, legacy: false, name: "Work Mac\u{202E}")
        #expect(store.hub(id: w.id)?.name == "Work Mac")
        #expect(store.hub(id: w.id)?.pending == false)
        // Renamed before it answered: yours stays.
        let h = store.add(home, name: "Home", pending: true)
        store.checked(h.id, legacy: false, name: "Something")
        #expect(store.hub(id: h.id)?.name == "Home")
        // An empty name from the hub changes nothing.
        let other = store.add(try! HubAddress.parse("https://x.tail3.ts.net"), name: "", pending: true)
        store.checked(other.id, legacy: false, name: "  ")
        #expect(store.hub(id: other.id)?.name == "x")
    }

    @Test func bellOnlyForHubThatCanSend() {
        let store = HubStore(defaults: defaults)
        // Saved by an older app, or not asked yet: no bell.
        let w = store.add(work, name: "Work")
        #expect(store.hub(id: w.id)?.push == nil && store.hub(id: w.id)?.showsBell == false)
        store.checked(w.id, legacy: false, name: "", push: true)
        #expect(store.hub(id: w.id)?.showsBell == true)
        #expect(HubStore(defaults: defaults).hub(id: w.id)?.push == true)
        // The hub lost its key: the bell goes, unless alerts are on, so
        // you can still turn them off.
        store.checked(w.id, legacy: false, name: "", push: false)
        #expect(store.hub(id: w.id)?.showsBell == false)
        store.setAlerts(w.id, AlertSettings())
        #expect(store.hub(id: w.id)?.showsBell == true)
        let h = store.add(home, name: "Home", push: true)
        #expect(store.hub(id: h.id)?.showsBell == true)
    }

    @Test func hubSavedWithoutPushStillLoads() throws {
        // A hub saved before push was kept: the field is missing.
        let saved = #"{"hubs":[{"id":"00000000-0000-0000-0000-000000000001","address":{"host":"work.tail1.ts.net","port":8400},"name":"Work","pending":false,"legacy":false}],"cleanup":[]}"#
        defaults.set(Data(saved.utf8), forKey: "hubs.v1")
        let store = HubStore(defaults: defaults)
        #expect(store.hubs.map(\.name) == ["Work"])
        #expect(store.hubs.first?.push == nil)
    }

    @Test func brokenSaveStartsEmpty() {
        defaults.set(Data("not json".utf8), forKey: "hubs.v1")
        let store = HubStore(defaults: defaults)
        #expect(store.hubs.isEmpty)
    }
}

private extension HubStore {
    func hub(id: UUID) -> Hub? { hub(id) }
}
