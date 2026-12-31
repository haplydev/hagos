import AppKit
import SwiftUI
import Testing
import WebKit
@testable import HagosWeb

/// Stands in for macOS opening a link: keeps what was asked, and is done
/// when the test says.
private final class FakeOpener {
    var asked: [String] = []
    private var waiting: [CheckedContinuation<Void, Never>] = []

    var open: HubsModel.OpenOutside {
        { url, inApp in
            self.asked.append("\(url.host()!) \(inApp)")
            await withCheckedContinuation { self.waiting.append($0) }
        }
    }

    func done() { waiting.removeFirst().resume() }
}

@MainActor
struct HubsModelTests {
    let defaults = MemoryDefaults()
    let work = try! HubAddress.parse("https://work.tail1.ts.net:8400")
    let home = try! HubAddress.parse("https://home.tail2.ts.net:8400")
    let pr = URL(string: "https://github.com/me/app/pull/5")!

    private func model(_ opener: FakeOpener = FakeOpener()) -> HubsModel {
        let offline = HubProbe { _ in throw URLError(.notConnectedToInternet) }
        let model = HubsModel(store: HubStore(defaults: defaults), probe: offline, defaults: defaults, openOutside: opener.open)
        model.onScreen = true
        model.active = true
        // Pending: a known hub's page would load, from a real address.
        model.add(work, name: "Work", pending: true, legacy: false)
        return model
    }

    private func settle() async {
        for _ in 0..<20 { await Task.yield() }
    }

    /// Runs body with a model, then removes its hubs and their website data.
    private func withModel(_ opener: FakeOpener = FakeOpener(), _ body: (HubsModel) async throws -> Void) async throws {
        let model = model(opener)
        try await body(model)

        let ids = model.store.hubs.map(\.id)
        for id in ids { model.remove(id) }
        for id in ids {
            for _ in 0..<100 {
                if (try? await WKWebsiteDataStore.remove(forIdentifier: id)) != nil { break }
                try await Task.sleep(for: .milliseconds(50))
            }
        }
    }

    @Test func aTappedLinkOpensOutsideOnce() async throws {
        let opener = FakeOpener()
        try await withModel(opener) { model in
            let page = model.page(for: model.store.selected!)

            model.open(pr, from: page, inApp: true)
            model.open(pr, from: page, inApp: true)
            await settle()
            #expect(opener.asked == ["github.com true"])

            opener.done()
            await settle()
            model.open(pr, from: page, inApp: false)
            await settle()
            #expect(opener.asked == ["github.com true", "github.com false"])
            opener.done()
        }
    }

    /// A script can fake a tap, so a page you do not look at opens nothing.
    @Test func aPageThatIsNotInFrontOpensNothing() async throws {
        let opener = FakeOpener()
        try await withModel(opener) { model in
            let page = model.page(for: model.store.selected!)

            model.active = false
            model.open(pr, from: page, inApp: true)
            model.active = true
            model.onScreen = false
            model.open(pr, from: page, inApp: true)
            model.onScreen = true
            model.add(home, name: "Home", pending: true, legacy: false)
            model.open(pr, from: page, inApp: true)

            await settle()
            #expect(opener.asked.isEmpty)
        }
    }

    @Test func onlyTheShownPageCanAskForTheHubs() async throws {
        try await withModel { model in
            let page = model.page(for: model.store.selected!)
            model.onScreen = false
            model.showSwitcher(from: page)
            #expect(!model.showHubs)

            model.onScreen = true
            model.showSwitcher(from: page)
            #expect(model.showHubs)
        }
    }

    /// A page that cannot be told to stop would go on polling.
    @Test func switchingHubReleasesAPageWithoutVisibility() async throws {
        try await withModel { model in
            let first = model.store.selected!
            let page = model.page(for: first)
            #expect(model.page(for: first) === page)

            model.add(home, name: "Home", pending: true, legacy: false)
            #expect(page.owner == nil)

            model.select(first.id)
            #expect(model.page(for: first) !== page)
        }
    }

    @Test func aHubThatDidNotAnswerIsTriedAgainWhenYouComeBack() async throws {
        try await withModel { model in
            let page = model.page(for: model.store.selected!)
            let limit = ContinuousClock.now + .seconds(5)
            while page.phase == .checking, ContinuousClock.now < limit { try await Task.sleep(for: .milliseconds(20)) }
            guard case .failed(.unreachable) = page.phase else {
                Issue.record("the phase is \(page.phase)")
                return
            }

            model.active = false
            #expect(page.phase != .checking)
            model.active = true
            #expect(page.phase == .checking)
        }
    }

    @Test func aRemovedHubLeavesNoWebsiteData() async throws {
        let model = model()
        let id = model.store.selected!.id
        _ = model.page(for: model.store.selected!)

        model.remove(id)
        #expect(model.store.hubs.isEmpty && model.store.cleanup == [id])

        let limit = ContinuousClock.now + .seconds(10)
        while !model.store.cleanup.isEmpty, ContinuousClock.now < limit {
            try await Task.sleep(for: .milliseconds(500))
            // As when you come back to the app.
            model.active = false
            model.active = true
        }
        #expect(model.store.cleanup.isEmpty)
        #expect(await !WKWebsiteDataStore.allDataStoreIdentifiers.contains(id))
    }

    @Test func zoomIsKeptAndIsForAllPages() async throws {
        try await withModel { model in
            let page = model.page(for: model.store.selected!)
            #expect(page.webView.pageZoom == 1)

            model.zoom = Zoom.larger(than: model.zoom)
            #expect(page.webView.pageZoom == 1.1)

            let again = HubsModel(store: HubStore(defaults: defaults), defaults: defaults)
            #expect(again.zoom == 1.1)
        }
    }

    @Test func zoomStopsAtItsEnds() {
        #expect(Zoom.larger(than: 3) == 3)
        #expect(Zoom.smaller(than: 0.5) == 0.5)
        #expect(Zoom.smaller(than: 1) == 0.9)

        // Nothing saved, or not one of the steps.
        #expect(Zoom.valid(0) == 1)
        #expect(Zoom.valid(40) == 1)
    }

    /// WebKit asks for it by its Objective-C name. Without it the page's
    /// photo button does nothing.
    @Test func thePageCanAskForFiles() {
        let name = #selector(WKUIDelegate.webView(_:runOpenPanelWith:initiatedByFrame:completionHandler:))
        #expect(HubPage.instancesRespond(to: name))
    }

    @Test func theFirstNineHubsHaveAKey() {
        #expect(WebCommands.key(0)?.key == "1")
        #expect(WebCommands.key(8)?.key == "9")
        #expect(WebCommands.key(9) == nil)
    }
}
