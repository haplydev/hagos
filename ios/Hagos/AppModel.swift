import Observation
import UIKit
import WebKit

/// The app's state: the hubs, their pages, and what is on screen.
@Observable
final class AppModel {
    let store: HubStore
    var showHubs = false
    /// A link to another site, open in Safari's sheet.
    var safari: SafariLink?
    /// The app is in front. Pages poll only then.
    var active = true {
        didSet {
            updateShown()
            if active && !oldValue { retrySelected() }
        }
    }

    /// The pages made so far, by hub. A page is made the first time its
    /// hub is shown, and released when hidden if it cannot be told to stop
    /// polling, or when memory runs low.
    @ObservationIgnored private var pages: [UUID: HubPage] = [:]
    @ObservationIgnored private let probe: HubProbe

    init(store: HubStore, probe: HubProbe = .live) {
        self.store = store
        self.probe = probe
    }

    /// The hub's page, made and started the first time.
    func page(for hub: Hub) -> HubPage {
        if let page = pages[hub.id] {
            if page.name != hub.name { page.name = hub.name }
            return page
        }
        let page = HubPage(hub: hub, probe: probe)
        page.owner = self
        pages[hub.id] = page
        page.start()
        return page
    }

    func add(_ address: HubAddress, name: String, pending: Bool, legacy: Bool) {
        let before = store.selectedID
        store.add(address, name: name, pending: pending, legacy: legacy)
        selected(from: before)
    }

    func select(_ id: UUID) {
        let before = store.selectedID
        store.select(id)
        selected(from: before)
    }

    func rename(_ id: UUID, to name: String) {
        store.rename(id, to: name)
        if let hub = store.hub(id) { pages[id]?.name = hub.name }
    }

    /// Removes a hub: its page stops, then its website data is deleted.
    /// What cannot be deleted now is tried again at the next launch.
    func remove(_ id: UUID) {
        let before = store.selectedID
        pages.removeValue(forKey: id)?.close()
        store.remove(id)
        selected(from: before)
        Task { await cleanup() }
    }

    /// Deletes the website data of removed hubs.
    func cleanup() async {
        for id in store.cleanup where pages[id] == nil {
            do {
                try await WKWebsiteDataStore.remove(forIdentifier: id)
                store.cleaned(id)
            } catch {
                // Still in use, or WebKit is busy: next launch.
            }
        }
    }

    /// Low memory: hidden pages go first. Their drafts are in their own
    /// storage, so they come back.
    func releaseHidden() {
        for (id, page) in pages where id != store.selectedID {
            page.close()
            pages[id] = nil
        }
    }

    /// The selected hub changed from before.
    private func selected(from before: UUID?) {
        if let before, before != store.selectedID, let old = pages[before], !old.hasVisibility {
            // An older page, or a plugin page, would go on polling hidden.
            old.close()
            pages[before] = nil
        }
        updateShown()
    }

    /// Back in front, maybe from the Tailscale app on another account: a
    /// hub that did not answer gets another try.
    private func retrySelected() {
        guard let id = store.selectedID, let page = pages[id], case .failed = page.phase else { return }
        page.start()
    }

    private func updateShown() {
        for (id, page) in pages {
            page.setShown(active && id == store.selectedID)
        }
    }
}

extension AppModel: HubPageOwner {
    func isShown(_ page: HubPage) -> Bool {
        active && page.hubID == store.selectedID && pages[page.hubID] === page
    }

    func showSwitcher(from page: HubPage) {
        guard isShown(page) else { return }
        showHubs = true
    }

    func open(_ url: URL, from page: HubPage) {
        guard isShown(page), safari == nil else { return }
        safari = SafariLink(url: url)
    }

    func checked(_ page: HubPage, _ result: ProbeResult) {
        switch result {
        case .hub: store.checked(page.hubID, legacy: false)
        case .legacy: store.checked(page.hubID, legacy: true)
        default: break
        }
    }

    func died(_ page: HubPage) {
        guard pages[page.hubID] === page else { return }
        page.close()
        pages[page.hubID] = nil
    }
}

struct SafariLink: Identifiable {
    let id = UUID()
    let url: URL
}
