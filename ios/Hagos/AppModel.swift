import Observation
import UIKit
import WebKit

/// The app's state: the hubs, their pages, and what is on screen.
@Observable
final class AppModel {
    let store: HubStore
    let notifications: Notifications
    var showHubs = false
    /// A link to another site, open in Safari's sheet.
    var safari: SafariLink?
    /// The demo hub, while it is on screen in place of your hubs.
    private(set) var demo: DemoPage? {
        didSet { updateShown() }
    }
    var showDemoInfo = false
    /// A sheet is over the page, so a tap on the status bar is not for it.
    var covered: Bool { showHubs || showDemoInfo || safari != nil }
    /// A tapped link is being offered to the app that claims it.
    @ObservationIgnored private var opening = false
    /// The app is in front. Pages poll only then.
    var active = true {
        didSet {
            updateShown()
            if active && !oldValue {
                retrySelected()
                Task { await notifications.refresh(); await cleanup() }
            }
        }
    }

    /// The pages made so far, by hub. A page is made the first time its
    /// hub is shown, and released when hidden if it cannot be told to stop
    /// polling, or when memory runs low.
    @ObservationIgnored private var pages: [UUID: HubPage] = [:]
    @ObservationIgnored private let probe: HubProbe
    @ObservationIgnored private let openInApp: OpenInApp

    /// Opens a link in the app that claims it (a universal link, like a PR
    /// in the GitHub app). False when no installed app claims it.
    typealias OpenInApp = @MainActor (URL) async -> Bool

    static let liveOpenInApp: OpenInApp = { url in
        await UIApplication.shared.open(url, options: [.universalLinksOnly: true])
    }

    init(store: HubStore, probe: HubProbe = .live, openInApp: @escaping OpenInApp = AppModel.liveOpenInApp) {
        self.store = store
        notifications = Notifications(store: store, client: PushClient(probe: probe))
        self.probe = probe
        self.openInApp = openInApp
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
        // Not now: this runs while SwiftUI draws, and start changes what it draws.
        Task { [weak page] in
            // Closed already (removed, or memory ran low) before it began.
            guard let page, page.owner != nil else { return }
            page.start()
        }
        return page
    }

    func add(_ address: HubAddress, name: String, pending: Bool, legacy: Bool, info: HubInfo? = nil) {
        let before = store.selectedID
        store.add(address, name: name, pending: pending, legacy: legacy, push: info.map(notifications.client.canSend))
        selected(from: before)
    }

    /// Shows the demo hub (DemoHub) in place of your hubs.
    func startDemo() {
        showHubs = false
        guard demo == nil else { return }
        let page = DemoPage()
        page.showInfo = { [weak self] in self?.showDemoInfo = true }
        demo = page
    }

    /// Back to your hubs, or to adding the first one. The demo's page and
    /// what was typed in it go.
    func endDemo() {
        showDemoInfo = false
        demo?.close()
        demo = nil
    }

    func openNotification(_ message: PushMessage?) {
        safari = nil
        endDemo()
        guard let message, let hub = store.hubs.first(where: { $0.alerts?.id == message.id }) else {
            showHubs = true
            return
        }
        showHubs = false
        select(hub.id)
        page(for: hub).openNotification(message.content.path)
    }

    func select(_ id: UUID) {
        let before = store.selectedID
        store.select(id)
        selected(from: before)
    }

    func rename(_ id: UUID, to name: String) {
        store.rename(id, to: name)
        if let hub = store.hub(id) {
            pages[id]?.name = hub.name
            if hub.alerts != nil { notifications.retry(hub.address) }
        }
    }

    /// Removes a hub: its page stops, then its website data is deleted.
    /// What cannot be deleted now is tried again 2 seconds later, then each
    /// time the app comes to the front.
    func remove(_ id: UUID) {
        let before = store.selectedID
        pages.removeValue(forKey: id)?.close()
        if let hub = store.hub(id) { notifications.disable(hub) }
        store.remove(id)
        selected(from: before)
        // WebKit lets go of the data store only once the view is gone, which
        // SwiftUI does after this; what is still in use waits for the next
        // time the app comes to the front.
        Task {
            try? await Task.sleep(for: .seconds(2))
            await cleanup()
        }
    }

    /// Deletes the website data of removed hubs: at launch, after a remove,
    /// and when the app comes to the front.
    func cleanup() async {
        for id in store.cleanup where pages[id] == nil {
            do {
                try await WKWebsiteDataStore.remove(forIdentifier: id)
                store.cleaned(id)
            } catch {
                // Still in use, or WebKit is busy: tried again when the app next comes to the front.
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
        if let before, before != store.selectedID { pages[before]?.pendingNotice = nil }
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
            page.setShown(active && demo == nil && id == store.selectedID)
        }
    }
}

extension AppModel: HubPageOwner {
    func isShown(_ page: HubPage) -> Bool {
        active && demo == nil && page.hubID == store.selectedID && pages[page.hubID] === page
    }

    func showSwitcher(from page: HubPage) {
        guard isShown(page) else { return }
        showHubs = true
    }

    /// A tapped link to another site: in the app that claims it, like a PR
    /// in the GitHub app, else in Safari's sheet. A second tap while iOS
    /// answers is dropped.
    func open(_ url: URL, from page: HubPage, inApp: Bool) {
        guard isShown(page), safari == nil, !opening else { return }
        guard inApp else {
            safari = SafariLink(url: url)
            return
        }
        opening = true
        Task {
            let opened = await openInApp(url)
            opening = false
            // Switched hub or left the app meanwhile: no sheet over another page.
            guard !opened, isShown(page), safari == nil else { return }
            safari = SafariLink(url: url)
        }
    }

    func checked(_ page: HubPage, _ result: ProbeResult) {
        switch result {
        case .hub(let info):
            store.checked(page.hubID, legacy: false, name: info.name, push: notifications.client.canSend(info))
        case .legacy: store.checked(page.hubID, legacy: true, name: "")
        default: break
        }
    }

    func died(_ page: HubPage) {
        // SwiftUI still holds the selected view while the app is in the
        // background. Keep it attached so setShown can restore its page.
        guard page.hubID != store.selectedID, pages[page.hubID] === page else { return }
        page.close()
        pages[page.hubID] = nil
    }
}

struct SafariLink: Identifiable {
    let id = UUID()
    let url: URL
}
