import Foundation
import Testing
import WebKit
#if os(iOS)
@testable import Hagos
#else
@testable import HagosWeb
#endif

/// Stands in for the app around a page.
private final class Owner: HubPageOwner {
    var shown = true
    var switches = 0

    func isShown(_ page: HubPage) -> Bool { shown }

    func showSwitcher(from page: HubPage) { switches += 1 }

    func open(_ url: URL, from page: HubPage, inApp: Bool) {}

    func checked(_ page: HubPage, _ result: ProbeResult) {}

    func died(_ page: HubPage) {}
}

/// Gives the page its navigations, but stops each one that would reach the
/// network: the page's first load, and a reload.
private final class Offline: NSObject, WKNavigationDelegate {
    weak var page: HubPage?
    var started = false
    var reloads: [URL?] = []

    func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction) async -> WKNavigationActionPolicy {
        guard started else {
            started = true
            return .cancel
        }
        if action.navigationType == .reload {
            reloads.append(action.request.url)
            return .cancel
        }
        return await page?.webView(webView, decidePolicyFor: action) ?? .cancel
    }

    func webView(_ webView: WKWebView, didStartProvisionalNavigation navigation: WKNavigation!) {
        page?.webView(webView, didStartProvisionalNavigation: navigation)
    }

    func webView(_ webView: WKWebView, didCommit navigation: WKNavigation!) {
        page?.webView(webView, didCommit: navigation)
    }

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        page?.webView(webView, didFinish: navigation)
    }
}

/// A step back or forward in the main frame.
private final class StepBack: WKNavigationAction {
    private let url: URL

    init(to url: URL) {
        self.url = url
        super.init()
    }

    override var request: URLRequest { URLRequest(url: url) }
    override var navigationType: WKNavigationType { .backForward }
    override var targetFrame: WKFrameInfo? { nil }
}

/// Never frees object: WebKit can crash when it frees one it did not make.
private func kept<T: AnyObject>(_ object: T) -> T {
    _ = Unmanaged.passRetained(object)
    return object
}

@MainActor
struct HubPageTests {
    let work = try! HubAddress.parse("https://work.tail1.ts.net:8400")

    /// Says hello, and keeps the answer.
    private let html = """
        <div id="root"><p>Agents</p></div>
        <script>
        webkit.messageHandlers.hagos.postMessage({type: "hello", version: 1, features: ["switcher", "visibility"]})
          .then(r => { window.answer = r; }, e => { window.refused = String(e); });
        </script>
        """

    private func wait(_ condition: () async throws -> Bool) async throws {
        let limit = ContinuousClock.now + .seconds(5)
        while ContinuousClock.now < limit {
            if try await condition() { return }
            try await Task.sleep(for: .milliseconds(10))
        }
        Issue.record("waited 5 seconds")
    }

    /// Puts html at a path of the hub.
    private func show(_ path: String, in page: HubPage) async throws {
        let url = URL(string: path, relativeTo: work.root)!.absoluteURL
        page.webView.loadSimulatedRequest(URLRequest(url: url), responseHTML: html)
        try await wait {
            let answered = try? await page.webView.evaluateJavaScript("!!(window.answer || window.refused)")
            return page.webView.url == url && page.phase == .ready && answered as? Bool == true
        }
    }

    /// Runs body with a started page, then removes the page's website data.
    private func withPage(_ body: (HubPage, Owner, Offline) async throws -> Void) async throws {
        let hub = Hub(id: UUID(), address: work, name: "Work", pending: true, legacy: false)
        try await run(hub, body)

        // WebKit lets go of it a moment after the view is gone.
        for _ in 0..<100 {
            if (try? await WKWebsiteDataStore.remove(forIdentifier: hub.id)) != nil { return }
            try await Task.sleep(for: .milliseconds(50))
        }
        Issue.record("the website data is still there")
    }

    private func run(_ hub: Hub, _ body: (HubPage, Owner, Offline) async throws -> Void) async throws {
        let probe = HubProbe { request in
            let response = HTTPURLResponse(url: request.url!, statusCode: 200, httpVersion: nil,
                                           headerFields: ["Content-Type": "application/json"])!
            return (Data(#"{"app":"hagos"}"#.utf8), response)
        }
        let page = HubPage(hub: hub, probe: probe), owner = Owner(), offline = Offline()
        defer { page.close() }
        page.owner = owner
        offline.page = page
        page.webView.navigationDelegate = offline

        page.start()
        try await wait { offline.started }
        try await body(page, owner, offline)
    }

    private func ask(_ type: String, _ page: HubPage) async throws {
        _ = try await page.webView.callAsyncJavaScript(
            "await webkit.messageHandlers.hagos.postMessage({type})", arguments: ["type": type], contentWorld: .page)
    }

    @Test func theAppPageGetsTheBridge() async throws {
        try await withPage { page, owner, _ in
            try await show("/", in: page)

            let answer = try await page.webView.evaluateJavaScript("[answer.hub.name, answer.visible, ...answer.features].join()")
            #expect(answer as? String == (["Work", "true"] + Bridge.features).joined(separator: ","))
            #expect(!page.showsBar && page.hasVisibility)

            try await ask("switcher", page)
            #expect(owner.switches == 1)
        }
    }

    /// A delegate method with a wrong name is never called, and then WebKit
    /// asks you for each page.
    @Test func webKitFindsTheMicrophoneRule() async throws {
        try await withPage { page, _, _ in
            let rule = NSSelectorFromString("webView:requestMediaCapturePermissionForOrigin:initiatedByFrame:type:decisionHandler:")
            #expect(page.responds(to: rule))
        }
    }

    /// The flag is set when a page is loaded, and never from the address
    /// later. WebKit ignores history.replaceState in a page that a test
    /// loads, so that trick is not tried here.
    @Test func onlyALoadedCallPageMayListen() async throws {
        try await withPage { page, _, _ in
            try await show("/call.html", in: page)
            #expect(page.onCallPage && !page.onAppPage)

            // The address is the new one before the page is: until then the
            // old page is there, and show can return. So wait for the flag.
            try await show("/api/plugins/digest/", in: page)
            try await wait { !page.onCallPage }
            #expect(page.webView.url?.path == "/api/plugins/digest" && !page.onAppPage)

            try await show("/call.html", in: page)
            try await wait { page.onCallPage }
            try await show("/", in: page)
            try await wait { page.onAppPage }
            #expect(!page.onCallPage)
        }
    }

    @Test func aHiddenPageCannotShowTheHubs() async throws {
        try await withPage { page, owner, _ in
            try await show("/", in: page)
            owner.shown = false

            await #expect(throws: (any Error).self) { try await ask("switcher", page) }
            #expect(owner.switches == 0)
        }
    }

    @Test func aPluginPageGetsTheBarAndNoBridge() async throws {
        try await withPage { page, owner, _ in
            try await show("/api/plugins/digest/", in: page)

            #expect(page.showsBar && !page.onAppPage)
            await #expect(throws: (any Error).self) { try await ask("switcher", page) }
            #expect(owner.switches == 0)
        }
    }

    /// WebKit can show the page as you left it, and then it does not say
    /// hello again. A test's pages are not in its history, so the test makes
    /// the step back itself.
    @Test func goingBackLoadsTheAppPageAgain() async throws {
        try await withPage { page, _, offline in
            try await show("/", in: page)
            #expect(offline.reloads.isEmpty)

            let policy = await page.webView(page.webView, decidePolicyFor: kept(StepBack(to: work.root)))
            #expect(policy == .allow)
            let navigation = kept(WKNavigation())
            page.webView(page.webView, didStartProvisionalNavigation: navigation)
            page.webView(page.webView, didCommit: navigation)

            try await wait { !offline.reloads.isEmpty }
            #expect(offline.reloads == [work.root])
            #expect(page.phase == .loading && page.onAppPage)
        }
    }
}
