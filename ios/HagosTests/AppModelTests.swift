import Foundation
import Testing
import WebKit
@testable import Hagos

/// Stands in for iOS opening a universal link: keeps what was asked and
/// answers when the test says.
@MainActor
private final class FakeOpener {
    var asked: [URL] = []
    private var waiting: [CheckedContinuation<Bool, Never>] = []

    var open: AppModel.OpenInApp { { url in await self.ask(url) } }

    private func ask(_ url: URL) async -> Bool {
        asked.append(url)
        return await withCheckedContinuation { waiting.append($0) }
    }

    func answer(_ opened: Bool) {
        waiting.removeFirst().resume(returning: opened)
    }
}

/// Answer the native probe and intercept the web view's loads before
/// WebKit makes a network request.
@MainActor
private final class LaunchHub: NSObject, WKNavigationDelegate {
    var statuses: [Int]
    var checks = 0
    var loads: [URL] = []
    var policies: [URLRequest.CachePolicy] = []

    init(_ statuses: Int...) { self.statuses = statuses }

    var probe: HubProbe {
        HubProbe { [self] request in await answer(request) }
    }

    private func answer(_ request: URLRequest) -> (Data, HTTPURLResponse) {
        let status = statuses[min(checks, statuses.count - 1)]
        checks += 1
        let response = HTTPURLResponse(url: request.url!, statusCode: status, httpVersion: nil,
                                       headerFields: ["Content-Type": "application/json"])!
        return (Data(#"{"app":"hagos"}"#.utf8), response)
    }

    func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction) async -> WKNavigationActionPolicy {
        if let url = action.request.url {
            loads.append(url)
            policies.append(action.request.cachePolicy)
        }
        return .cancel
    }
}

@MainActor
struct AppModelTests {
    let defaults: UserDefaults
    let work = try! HubAddress.parse("https://work.tail1.ts.net:8400")
    let home = try! HubAddress.parse("https://home.tail2.ts.net:8400")
    let pr = URL(string: "https://github.com/me/app/pull/5")!
    let offline = HubProbe { _ in throw URLError(.notConnectedToInternet) }

    init() {
        let suite = "hagos-tests-\(UUID().uuidString)"
        defaults = UserDefaults(suiteName: suite)!
        defaults.removePersistentDomain(forName: suite)
    }

    private func model(_ opener: FakeOpener) -> (AppModel, HubPage) {
        let model = AppModel(store: HubStore(defaults: defaults), probe: offline, openInApp: opener.open)
        // Pending: a known hub's page would load, from a real address.
        model.add(work, name: "Work", pending: true, legacy: false)
        return (model, model.page(for: model.store.selected!))
    }

    private func settle() async {
        for _ in 0..<20 { await Task.yield() }
    }

    /// known: the hub answered on an earlier launch, so its page does not
    /// wait for the check.
    private func launch(_ hub: LaunchHub, known: Bool = false) -> (AppModel, HubPage) {
        let model = AppModel(store: HubStore(defaults: defaults), probe: hub.probe)
        model.add(work, name: "Work", pending: !known, legacy: false)
        let page = model.page(for: model.store.selected!)
        page.webView.navigationDelegate = hub
        return (model, page)
    }

    private func waitForLaunch(_ condition: () -> Bool) async throws {
        let limit = ContinuousClock.now + .seconds(5)
        while !condition() && ContinuousClock.now < limit {
            try await Task.sleep(for: .milliseconds(10))
        }
        try #require(condition())
    }

    @Test func retriesTemporaryFailureWithLatestNotice() async throws {
        let hub = LaunchHub(503, 200)
        let (model, page) = launch(hub)
        defer { page.close() }
        #expect(!page.showsBar)
        page.openNotification("#a/first")
        page.openNotification("#a/second")
        try await waitForLaunch { !hub.loads.isEmpty }
        #expect(hub.checks == 2)
        #expect(hub.loads == [Navigation.noticeURL("#a/second", hub: work)])
        #expect(page.phase == .loading && !page.showsBar)
        #expect(model.isShown(page))
    }

    @Test(arguments: [403, 500])
    func stopsAfterDenialOrOneRetry(status: Int) async throws {
        let hub = LaunchHub(status)
        let (model, page) = launch(hub)
        defer { page.close() }
        try await waitForLaunch { page.phase != .checking }
        #expect(page.phase == .failed(status == 403 ? .denied : .temporaryFailure(500)))
        #expect(hub.checks == (status == 403 ? 1 : 2))
        #expect(!page.showsBar && hub.loads.isEmpty)
        #expect(model.isShown(page))
    }

    @Test func discardedSelectedViewRestartsOnForeground() async throws {
        let hub = LaunchHub(200)
        let (model, page) = launch(hub)
        defer { page.close() }
        try await waitForLaunch { !hub.loads.isEmpty }
        model.active = false
        page.webViewWebContentProcessDidTerminate(page.webView)
        #expect(model.page(for: model.store.selected!) === page)
        #expect(page.phase == .suspended && !page.showsBar)
        page.openNotification("#a/fromBackground")
        #expect(hub.checks == 1 && hub.loads.count == 1)
        model.active = true
        // It has answered now, so its page loads beside the second check.
        try await waitForLaunch { hub.loads.count == 2 && hub.checks == 2 }
        #expect(hub.loads.last == Navigation.noticeURL("#a/fromBackground", hub: work))
        #expect(hub.policies == [.useProtocolCachePolicy, .returnCacheDataElseLoad])
    }

    /// A busy or sleeping hub must not hold back the page it had last time.
    @Test func knownHubOpensItsSavedPageWithoutWaiting() async throws {
        let hub = LaunchHub(503)
        let (model, page) = launch(hub, known: true)
        defer { page.close() }
        page.openNotification("#a/first")
        try await waitForLaunch { !hub.loads.isEmpty && hub.checks == 1 }
        await settle()
        #expect(hub.loads == [Navigation.noticeURL("#a/first", hub: work)])
        #expect(hub.policies == [.returnCacheDataElseLoad])
        #expect(page.phase == .loading && hub.checks == 1)
        #expect(model.isShown(page))
    }

    /// Without a saved page the load fails. The retry asks the hub first.
    @Test func knownHubWithoutSavedPageRetries() async throws {
        let hub = LaunchHub(503)
        let (_, page) = launch(hub, known: true)
        defer { page.close() }
        try await waitForLaunch { !hub.loads.isEmpty && hub.checks == 1 }
        let navigation = WKNavigation()
        page.webView(page.webView, didStartProvisionalNavigation: navigation)
        page.webView(page.webView, didFailProvisionalNavigation: navigation, withError: URLError(.timedOut))
        #expect(page.phase == .checking)
        try await waitForLaunch { page.phase != .checking }
        guard case .failed(.unreachable) = page.phase else {
            Issue.record("the phase is \(page.phase)")
            return
        }
        #expect(hub.checks == 2 && hub.loads.count == 1)
    }

    @Test func deniedKnownHubLosesItsPage() async throws {
        let hub = LaunchHub(403)
        let (_, page) = launch(hub, known: true)
        defer { page.close() }
        try await waitForLaunch { page.phase == .failed(.denied) }
        // Trying again asks first now.
        page.start()
        #expect(page.phase == .checking)
        try await waitForLaunch { page.phase == .failed(.denied) }
        #expect(hub.checks == 2)
    }

    /// What a plugin shows changes, so a saved copy is no use.
    @Test func pluginPageOfAKnownHubComesFromTheHub() async throws {
        let hub = LaunchHub(200)
        let (_, page) = launch(hub, known: true)
        defer { page.close() }
        page.openNotification("api/plugins/digest/")
        try await waitForLaunch { !hub.loads.isEmpty }
        #expect(hub.policies == [.useProtocolCachePolicy])
    }

    @Test func onlyTheCurrentNavigationCanFailLaunch() async throws {
        let hub = LaunchHub(200)
        let (model, page) = launch(hub)
        defer { page.close() }
        try await waitForLaunch { !hub.loads.isEmpty }
        let old = WKNavigation(), current = WKNavigation()
        page.webView(page.webView, didStartProvisionalNavigation: old)
        page.webView(page.webView, didStartProvisionalNavigation: current)
        page.webView(page.webView, didFailProvisionalNavigation: old, withError: URLError(.timedOut))
        page.webView(page.webView, didFinish: old)
        #expect(page.phase == .loading)
        page.webView(page.webView, didFailProvisionalNavigation: current, withError: URLError(.timedOut))
        #expect(page.phase == .checking)
        try await waitForLaunch { hub.loads.count == 2 }
        #expect(hub.checks == 2 && model.isShown(page))
    }

    @Test func pluginNoticeShowsOnCommitWithoutWaitingForResources() async throws {
        let hub = LaunchHub(200)
        let (model, page) = launch(hub)
        defer { page.close() }
        let path = "api/plugins/digest/"
        page.openNotification(path)
        try await waitForLaunch { !hub.loads.isEmpty }
        #expect(hub.loads == [Navigation.noticeURL(path, hub: work)])
        let navigation = WKNavigation()
        page.webView(page.webView, didStartProvisionalNavigation: navigation)
        page.webView(page.webView, didCommit: navigation)
        #expect(page.phase == .ready && page.showsBar)
        #expect(!page.onAppPage && model.isShown(page))
    }

    @Test func claimedLinkOpensInItsApp() async {
        let opener = FakeOpener()
        let (model, page) = model(opener)
        model.open(pr, from: page, inApp: true)
        await settle()
        #expect(opener.asked == [pr])
        opener.answer(true)
        await settle()
        #expect(model.safari == nil)
    }

    @Test func unclaimedLinkOpensInSafari() async {
        let opener = FakeOpener()
        let (model, page) = model(opener)
        model.open(pr, from: page, inApp: true)
        await settle()
        opener.answer(false)
        await settle()
        #expect(model.safari?.url == pr)
    }

    @Test func secondTapWhileAskingIsDropped() async {
        let opener = FakeOpener()
        let (model, page) = model(opener)
        model.open(pr, from: page, inApp: true)
        model.open(pr, from: page, inApp: true)
        await settle()
        #expect(opener.asked == [pr])
        opener.answer(false)
        await settle()
        #expect(model.safari?.url == pr)
        // Closed again: the next tap is asked.
        model.safari = nil
        model.open(pr, from: page, inApp: true)
        await settle()
        #expect(opener.asked == [pr, pr])
        opener.answer(true)
        await settle()
        #expect(model.safari == nil)
    }

    @Test func noSheetAfterSwitchingHub() async {
        let opener = FakeOpener()
        let (model, page) = model(opener)
        model.open(pr, from: page, inApp: true)
        await settle()
        model.add(home, name: "Home", pending: false, legacy: false)
        opener.answer(false)
        await settle()
        #expect(model.safari == nil)
    }

    @Test func pluginPageGetsSafariOnly() async {
        let opener = FakeOpener()
        let (model, page) = model(opener)
        model.open(pr, from: page, inApp: false)
        await settle()
        #expect(opener.asked.isEmpty)
        #expect(model.safari?.url == pr)
    }

    @Test func hiddenPageCannotOpen() async {
        let opener = FakeOpener()
        let (model, page) = model(opener)
        model.active = false
        model.open(pr, from: page, inApp: true)
        await settle()
        #expect(opener.asked.isEmpty)
        #expect(model.safari == nil)
    }

    @Test func demoHidesYourHubAndGoesAway() async {
        let opener = FakeOpener()
        let (model, page) = model(opener)
        #expect(model.isShown(page))
        model.showHubs = true
        model.startDemo()
        let demo = model.demo
        #expect(demo != nil && !model.showHubs)
        // Your hub's page stops polling while the demo is on screen.
        #expect(!model.isShown(page))
        model.startDemo()
        #expect(model.demo === demo)
        model.showDemoInfo = true
        model.endDemo()
        #expect(model.demo == nil && !model.showDemoInfo)
        #expect(model.isShown(page))
        // A tapped alert leaves the demo too.
        model.startDemo()
        model.openNotification(nil)
        #expect(model.demo == nil && model.showHubs)
    }
}
