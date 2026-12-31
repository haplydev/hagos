import AppKit
import Observation
import WebKit

/// The app's state: the hubs, their pages, and which one is on screen. The
/// iOS app has its own (ios/Hagos/AppModel.swift), with notifications, the
/// demo and Safari's sheet.
@Observable
final class HubsModel {
    let store: HubStore
    var showHubs = false

    /// The window is on screen: not closed, minimised or fully covered.
    /// Pages poll only then.
    @ObservationIgnored var onScreen = false {
        didSet {
            guard onScreen != oldValue else { return }
            updateShown()
            if onScreen { retrySelected() }
        }
    }

    /// The app is in front.
    @ObservationIgnored var active = false {
        didSet {
            guard active, !oldValue else { return }
            retrySelected()
            Task { await cleanup() }
        }
    }

    /// How big the pages are drawn, as in a browser. The same for all hubs.
    var zoom: Double {
        didSet {
            defaults.set(zoom, forKey: Self.zoomKey)
            for page in pages.values { page.webView.pageZoom = zoom }
        }
    }

    /// The pages made so far, by hub. A page is made the first time its hub
    /// is shown, and released when hidden if it cannot be told to stop
    /// polling.
    @ObservationIgnored private var pages: [UUID: HubPage] = [:]
    @ObservationIgnored private let probe: HubProbe
    @ObservationIgnored private let defaults: UserDefaults
    @ObservationIgnored private let openOutside: OpenOutside
    /// A tapped link is on its way to another app.
    @ObservationIgnored private var opening = false
    private static let zoomKey = "zoom"

    init(store: HubStore, probe: HubProbe = .live, defaults: UserDefaults = .standard,
         openOutside: @escaping OpenOutside = HubsModel.liveOpenOutside) {
        self.store = store
        self.probe = probe
        self.defaults = defaults
        self.openOutside = openOutside
        zoom = Zoom.valid(defaults.double(forKey: Self.zoomKey))
    }

    /// The hub's page, made and started the first time.
    func page(for hub: Hub) -> HubPage {
        if let page = pages[hub.id] { return page }
        let page = HubPage(hub: hub, probe: probe)
        page.owner = self
        page.webView.pageZoom = zoom
        pages[hub.id] = page
        // Not now: this runs while SwiftUI draws, and start changes what it draws.
        Task { [weak page] in
            // Closed already (removed) before it began.
            guard let page, page.owner != nil else { return }
            page.start()
        }
        return page
    }

    /// Asks a machine if it is a hub, before it is added.
    func ask(_ address: HubAddress) async -> ProbeResult { await probe.probe(address) }

    private var selectedPage: HubPage? { store.selectedID.flatMap { pages[$0] } }

    // MARK: Hubs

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
    /// What cannot be deleted now is tried again 2 seconds later, then each
    /// time the app comes to the front.
    func remove(_ id: UUID) {
        let before = store.selectedID
        pages.removeValue(forKey: id)?.close()
        store.remove(id)
        selected(from: before)
        // WebKit lets go of the data store only once the view is gone, which
        // SwiftUI does after this.
        Task {
            try? await Task.sleep(for: .seconds(2))
            await cleanup()
        }
    }

    /// Deletes the website data of removed hubs.
    private func cleanup() async {
        for id in store.cleanup where pages[id] == nil {
            do {
                try await WKWebsiteDataStore.remove(forIdentifier: id)
                store.cleaned(id)
            } catch {
                // Still in use, or WebKit is busy: tried again when the app next comes to the front.
            }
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

    /// Back on screen, maybe from Tailscale: a hub that did not answer gets
    /// another try.
    private func retrySelected() {
        guard let page = selectedPage, case .failed = page.phase else { return }
        page.start()
    }

    private func updateShown() {
        for (id, page) in pages { page.setShown(onScreen && id == store.selectedID) }
    }

    // MARK: The menus

    func reload() {
        guard let page = selectedPage else { return }
        switch page.phase {
        case .ready: page.reload()
        case .failed: page.start()
        case .checking, .loading, .suspended: break // It loads already, or when it is shown.
        }
    }

    func goBack() {
        if let page = selectedPage, page.phase == .ready { page.webView.goBack() }
    }

    func goForward() {
        if let page = selectedPage, page.phase == .ready { page.webView.goForward() }
    }
}

extension HubsModel: HubPageOwner {
    func isShown(_ page: HubPage) -> Bool {
        onScreen && page.hubID == store.selectedID && pages[page.hubID] === page
    }

    func showSwitcher(from page: HubPage) {
        guard isShown(page) else { return }
        showHubs = true
    }

    /// A tapped link to another site. A script can fake a tap, so only while
    /// the app is in front, and one at a time: the first one brings the
    /// browser to the front, and that stops the rest.
    func open(_ url: URL, from page: HubPage, inApp: Bool) {
        guard isShown(page), active, !opening else { return }
        opening = true
        Task {
            await openOutside(url, inApp)
            opening = false
        }
    }

    func checked(_ page: HubPage, _ result: ProbeResult) {
        switch result {
        case .hub(let info): store.checked(page.hubID, legacy: false, name: info.name)
        case .legacy: store.checked(page.hubID, legacy: true, name: "")
        default: return
        }
        // A hub added while it did not answer has its own name now.
        if let hub = store.hub(page.hubID), page.name != hub.name { page.name = hub.name }
    }

    func died(_ page: HubPage) {
        // The selected one stays, and setShown starts it again.
        guard page.hubID != store.selectedID, pages[page.hubID] === page else { return }
        page.close()
        pages[page.hubID] = nil
    }
}

/// The steps of Zoom In and Zoom Out.
nonisolated enum Zoom {
    static let steps = [0.5, 0.67, 0.75, 0.8, 0.9, 1, 1.1, 1.25, 1.5, 1.75, 2, 2.5, 3]

    static func larger(than zoom: Double) -> Double { steps.first { $0 > zoom } ?? steps.last! }

    static func smaller(than zoom: Double) -> Double { steps.last { $0 < zoom } ?? steps.first! }

    /// A saved zoom, or 1 when there is none (0) or it is not one of ours.
    static func valid(_ saved: Double) -> Double { steps.contains(saved) ? saved : 1 }
}
