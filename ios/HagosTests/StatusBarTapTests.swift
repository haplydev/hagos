import Foundation
import Testing
import UIKit
import WebKit
@testable import Hagos

/// Answers the app's check of the hub, and stops the load that follows, so
/// the test can put its own page there.
@MainActor
private final class StoppedLoad: NSObject, WKNavigationDelegate {
    var stopped = false

    let probe = HubProbe { request in
        let response = HTTPURLResponse(url: request.url!, statusCode: 200, httpVersion: nil,
                                       headerFields: ["Content-Type": "application/json"])!
        return (Data(#"{"app":"hagos"}"#.utf8), response)
    }

    func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction) async -> WKNavigationActionPolicy {
        stopped = true
        return .cancel
    }
}

@MainActor
struct StatusBarTapTests {
    let defaults: UserDefaults
    let work = try! HubAddress.parse("https://work.tail1.ts.net:8400")

    init() {
        let suite = "hagos-tests-\(UUID().uuidString)"
        defaults = UserDefaults(suiteName: suite)!
        defaults.removePersistentDomain(forName: suite)
    }

    private func wait(_ condition: () async throws -> Bool) async throws {
        let limit = ContinuousClock.now + .seconds(5)
        while ContinuousClock.now < limit {
            if try await condition() { return }
            try await Task.sleep(for: .milliseconds(10))
        }
        Issue.record("waited 5 seconds")
    }

    /// A page that says hello with these features, and keeps the events it gets.
    private func html(features: String) -> String {
        """
        <div id="root"><p>Agents</p></div>
        <script>
        window.events = [];
        addEventListener("hagos-shell", e => events.push(JSON.stringify(e.detail)));
        webkit.messageHandlers.hagos.postMessage({type: "hello", version: 1, features: \(features)})
          .then(r => { window.answer = r; }, e => { window.refused = String(e); });
        </script>
        """
    }

    /// The hub's page on screen, at a path of the hub.
    private func open(features: String, path: String = "/") async throws -> (AppModel, HubPage) {
        let load = StoppedLoad()
        let model = AppModel(store: HubStore(defaults: defaults), probe: load.probe)
        model.add(work, name: "Work", pending: true, legacy: false)
        let page = model.page(for: model.store.selected!)
        page.webView.navigationDelegate = load
        try await wait { load.stopped }

        page.webView.navigationDelegate = page
        page.webView.loadHTMLString(html(features: features), baseURL: URL(string: path, relativeTo: work.root)!.absoluteURL)
        try await wait {
            let answered = try await page.webView.evaluateJavaScript("!!(window.answer || window.refused)")
            return page.phase == .ready && answered as? Bool == true
        }
        return (model, page)
    }

    /// Says hello again from a page that is open, and keeps its events.
    private func hello(_ page: WKWebView, features: [String]) async throws {
        _ = try await page.callAsyncJavaScript("""
            if (!window.events) {
              window.events = [];
              addEventListener("hagos-shell", e => events.push(JSON.stringify(e.detail)));
            }
            await webkit.messageHandlers.hagos.postMessage({type: "hello", version: 1, features});
            """, arguments: ["features": features], in: nil, contentWorld: .page)
    }

    /// The events so far. The last one marks the end, as they arrive in order.
    private func events(_ page: WKWebView) async throws -> [String] {
        page.sendShellEvent(["end": true])
        var got: [String] = []
        try await wait {
            got = try await page.evaluateJavaScript("window.events") as? [String] ?? []
            return got.last == #"{"end":true}"#
        }
        return got.dropLast()
    }

    @Test func thePageThatAskedGetsTheEvent() async throws {
        let (_, page) = try await open(features: #"["scroll-to-top"]"#)
        defer { page.close() }
        #expect(page.takesStatusBarTap)

        page.scrollToTop()
        page.scrollToTop()

        #expect(try await events(page.webView) == [#"{"scrollToTop":true}"#, #"{"scrollToTop":true}"#])
    }

    @Test func anOlderPageGetsNoEvent() async throws {
        let (_, page) = try await open(features: #"["switcher", "haptic"]"#)
        defer { page.close() }
        #expect(!page.takesStatusBarTap)

        page.scrollToTop()

        #expect(try await events(page.webView).isEmpty)
    }

    @Test func aPluginPageGetsNoEvent() async throws {
        let (_, page) = try await open(features: #"["scroll-to-top"]"#, path: "/api/plugins/digest/")
        defer { page.close() }
        #expect(!page.onAppPage && !page.takesStatusBarTap)

        page.scrollToTop()

        #expect(try await events(page.webView).isEmpty)
    }

    @Test func aHiddenPageGetsNoEvent() async throws {
        let (model, page) = try await open(features: #"["scroll-to-top"]"#)
        defer { page.close() }

        model.active = false
        page.scrollToTop()

        #expect(try await events(page.webView).isEmpty)
    }

    @Test func aNewDocumentMustAskAgain() async throws {
        let (_, page) = try await open(features: #"["scroll-to-top"]"#)
        defer { page.close() }

        page.webView(page.webView, didCommit: WKNavigation())

        #expect(!page.takesStatusBarTap)
    }

    @Test func sheetsCoverThePage() {
        let model = AppModel(store: HubStore(defaults: defaults))
        #expect(!model.covered)

        model.showHubs = true
        #expect(model.covered)

        model.showHubs = false
        model.showDemoInfo = true
        #expect(model.covered)

        model.showDemoInfo = false
        model.safari = SafariLink(url: URL(string: "https://github.com/me/app/pull/5")!)
        #expect(model.covered)
    }

    @Test func theDemoOffersIt() {
        #expect(DemoPage.features.contains("scroll-to-top"))
        #expect(Set(DemoPage.features).isSubset(of: Bridge.features))
    }

    @Test func theDemoPageGetsTheEventOnceItAsks() async throws {
        let demo = DemoPage()
        defer { demo.close() }
        try await wait { demo.ready && !demo.webView.isLoading }
        // Its own hello, from the phone page in the app, may ask already. Say it again without.
        try await hello(demo.webView, features: ["switcher"])
        #expect(!demo.takesStatusBarTap)
        demo.scrollToTop()

        try await hello(demo.webView, features: ["scroll-to-top"])
        #expect(demo.takesStatusBarTap)
        demo.scrollToTop()

        #expect(try await events(demo.webView) == [#"{"scrollToTop":true}"#])
    }

    @Test func theViewTakesTheTapOnlyWhenAsked() {
        let view = StatusBarTap(frame: CGRect(x: 0, y: 0, width: 390, height: 844))
        #expect(!view.scrollsToTop)

        var taps = 0
        view.tapped = { taps += 1 }
        #expect(view.scrollsToTop)
        #expect(!view.scrollViewShouldScrollToTop(view))
        #expect(taps == 1)

        view.tapped = nil
        #expect(!view.scrollsToTop)
        #expect(!view.scrollViewShouldScrollToTop(view))
        #expect(taps == 1)
    }

    /// At its top UIKit would not ask it, also after a turn of the screen.
    @Test func theViewIsNeverAtItsTop() {
        let view = StatusBarTap(frame: .zero)

        for size in [CGSize(width: 390, height: 844), CGSize(width: 844, height: 390)] {
            view.frame.size = size
            view.layoutIfNeeded()

            #expect(view.contentOffset.y > -view.adjustedContentInset.top)
            #expect(view.contentSize.height > view.bounds.height)
        }
    }

    @Test func theShadeOnlyShowsWhileThePageIsLifted() throws {
        let host = InsetHost(frame: CGRect(x: 0, y: 0, width: 390, height: 844))
        let web = WKWebView()
        host.show(web, onStatusBarTap: nil)
        host.layoutIfNeeded()
        let shade = try #require(host.subviews.last)
        #expect(shade.isHidden)

        web.scrollView.contentOffset.y = 336
        #expect(!shade.isHidden)

        web.scrollView.contentOffset.y = 0
        #expect(shade.isHidden)

        web.scrollView.contentOffset.y = -10
        #expect(shade.isHidden)
    }

    @Test func theShadeFollowsTheStatusBarAndLetsTouchesThrough() throws {
        let host = InsetHost(frame: CGRect(x: 0, y: 0, width: 390, height: 844))
        let web = WKWebView()

        host.show(web, onStatusBarTap: nil)
        host.layoutIfNeeded()
        web.scrollView.contentOffset.y = 336

        let shade = try #require(host.subviews.last)
        let fade = try #require(shade.layer.mask as? CAGradientLayer)
        let colors = try #require(fade.colors as? [CGColor])
        #expect(colors.first?.alpha == 1 && colors.last?.alpha == 0)
        #expect(fade.frame == shade.bounds)
        #expect(!shade.isUserInteractionEnabled)
        #expect(shade.frame.minY == 0 && shade.frame.width == host.bounds.width)
        #expect(shade.frame.height > host.safeAreaInsets.top)

        host.top = 0
        host.frame.size = CGSize(width: 844, height: 390)
        host.layoutIfNeeded()

        #expect(shade.frame.isEmpty)
        #expect(web.frame == host.bounds)
    }

    @Test func switchingPagesKeepsOneShadeOverTheWebView() throws {
        let host = InsetHost(frame: CGRect(x: 0, y: 0, width: 390, height: 844))
        let web = WKWebView()
        host.show(web, onStatusBarTap: nil)
        web.scrollView.contentOffset.y = 336
        let shade = try #require(host.subviews.last)
        #expect(!shade.isHidden)
        #expect(web.scrollView.scrollsToTop)

        let next = WKWebView()
        host.show(next, onStatusBarTap: nil)
        host.show(next, onStatusBarTap: {})

        #expect(web.superview == nil)
        #expect(host.subviews.last === shade)
        #expect(host.subviews.dropLast().last === next)
        #expect(next.frame == host.bounds)
        #expect(!next.scrollView.scrollsToTop)
        #expect(shade.isHidden)

        next.scrollView.contentOffset.y = 100
        web.scrollView.contentOffset.y = 0
        #expect(!shade.isHidden)
    }
}

private final class InsetHost: HubWebHost {
    var top: CGFloat = 59

    override var safeAreaInsets: UIEdgeInsets { UIEdgeInsets(top: top, left: 0, bottom: 0, right: 0) }
}
