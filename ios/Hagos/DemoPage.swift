import Observation
import SwiftUI
import UIKit
import WebKit

/// The demo hub's web view (DemoHub). Its data store is not kept, so
/// nothing you type in the demo stays after you leave it. It loads only
/// the demo's own pages and opens no other site.
@Observable
final class DemoPage: NSObject {
    /// As Bridge.features, but the demo has nothing to poll for.
    static let features = ["switcher", "haptic", "scroll-to-top"]

    /// The page said hello, or did not in time: show it.
    private(set) var ready = false
    /// The page scrolls itself to its top.
    private(set) var takesStatusBarTap = false

    @ObservationIgnored let webView: WKWebView
    @ObservationIgnored var showInfo: () -> Void = {}
    @ObservationIgnored private var deadline: Task<Void, Never>?

    override init() {
        let config = WKWebViewConfiguration()
        config.websiteDataStore = .nonPersistent()
        config.setURLSchemeHandler(DemoSchemeHandler(), forURLScheme: DemoHub.scheme)
        config.allowsInlineMediaPlayback = true
        config.applicationNameForUserAgent = "HagosApp/1"
        webView = WKWebView(frame: .zero, configuration: config)
        super.init()
        config.userContentController.addScriptMessageHandler(DemoReplyProxy(self), contentWorld: .page, name: "hagos")
        webView.navigationDelegate = self
        webView.uiDelegate = self
        webView.allowsBackForwardNavigationGestures = false
        webView.scrollView.contentInsetAdjustmentBehavior = .never
        webView.isOpaque = false
        webView.backgroundColor = UIColor(resource: .launchBackground)
        #if DEBUG
        webView.isInspectable = true
        #endif
        webView.load(URLRequest(url: DemoHub.root))
        // Show the page even if it never says hello.
        deadline = Task { [weak self] in
            try? await Task.sleep(for: .seconds(3))
            if !Task.isCancelled { self?.ready = true }
        }
    }

    /// Stops the page for good, when you leave the demo.
    func close() {
        deadline?.cancel()
        webView.navigationDelegate = nil
        webView.uiDelegate = nil
        webView.stopLoading()
        webView.configuration.userContentController.removeAllScriptMessageHandlers()
        webView.removeFromSuperview()
    }

    /// The status bar was tapped.
    func scrollToTop() {
        guard takesStatusBarTap else { return }
        webView.sendShellEvent(["scrollToTop": true])
    }

    /// The bridge, as for a hub (Bridge.swift), from the demo's main frame only.
    fileprivate func receive(_ message: WKScriptMessage) -> (Any?, String?) {
        let frame = message.frameInfo
        guard message.webView === webView, frame.isMainFrame, frame.securityOrigin.protocol == DemoHub.scheme,
              frame.securityOrigin.host == DemoHub.host, DemoHub.isDemo(frame.request.url) else {
            return (nil, "not allowed here")
        }
        let msg: Bridge.Message
        do {
            msg = try Bridge.parse(message.body)
        } catch {
            return (nil, "unknown message")
        }
        switch msg {
        case .hello(let version, let theirs):
            guard version >= 1 else { return (nil, "unknown version") }
            deadline?.cancel()
            ready = true
            takesStatusBarTap = theirs.contains("scroll-to-top")
            return (["version": Bridge.version, "features": Self.features, "hub": ["name": DemoHub.name]], nil)
        case .switcher:
            showInfo()
            return (nil, nil)
        case .haptic(let kind):
            kind.play()
            return (nil, nil)
        }
    }
}

extension DemoPage: WKNavigationDelegate {
    func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction) async -> WKNavigationActionPolicy {
        DemoHub.isDemo(action.request.url) ? .allow : .cancel
    }

    /// A new document has not said hello yet.
    func webView(_ webView: WKWebView, didCommit navigation: WKNavigation!) {
        takesStatusBarTap = false
    }

    /// WebKit ended the page, often while the app was in the background:
    /// load it again, as it needs nothing from outside.
    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
        webView.load(URLRequest(url: DemoHub.root))
    }
}

extension DemoPage: WKUIDelegate {
    func webView(_ webView: WKWebView, createWebViewWith configuration: WKWebViewConfiguration,
                 for action: WKNavigationAction, windowFeatures: WKWindowFeatures) -> WKWebView? {
        nil
    }
}

/// Answers the demo page's requests from DemoHub, inside the app.
private final class DemoSchemeHandler: NSObject, WKURLSchemeHandler {
    /// The hub's phone page and the script that draws its diffs, copied into
    /// the app at build time.
    private lazy var page = file("index", "html")
    private lazy var diffLibrary = file("diff", "js")

    private func file(_ name: String, _ type: String) -> Data? {
        Bundle.main.url(forResource: name, withExtension: type).flatMap { try? Data(contentsOf: $0) }
    }

    func webView(_ webView: WKWebView, start task: any WKURLSchemeTask) {
        guard let url = task.request.url else {
            task.didFailWithError(URLError(.badURL))
            return
        }
        let answer = DemoHub.answer(method: task.request.httpMethod ?? "GET", url: url, page: page, diffLibrary: diffLibrary)
        let response = HTTPURLResponse(url: url, statusCode: answer.status, httpVersion: "HTTP/1.1", headerFields: [
            "Content-Type": answer.type,
            "Content-Length": String(answer.body.count),
            "Cache-Control": "no-store",
        ])!
        task.didReceive(response)
        task.didReceive(answer.body)
        task.didFinish()
    }

    // Each answer is sent whole in start, so there is nothing to stop.
    func webView(_ webView: WKWebView, stop task: any WKURLSchemeTask) {}
}

private final class DemoReplyProxy: NSObject, WKScriptMessageHandlerWithReply {
    weak var page: DemoPage?

    init(_ page: DemoPage) { self.page = page }

    func userContentController(_ controller: WKUserContentController, didReceive message: WKScriptMessage,
                               replyHandler: @escaping @MainActor @Sendable (Any?, String?) -> Void) {
        guard let page else {
            replyHandler(nil, "gone")
            return
        }
        let (result, error) = page.receive(message)
        replyHandler(result, error)
    }
}

/// The demo hub on screen. Its Hubs button opens DemoSheet.
struct DemoScreen: View {
    @Environment(AppModel.self) private var model
    let page: DemoPage

    var body: some View {
        ZStack {
            HubWebContainer(webView: page.webView,
                            onStatusBarTap: page.takesStatusBarTap && !model.covered ? { page.scrollToTop() } : nil)
                .ignoresSafeArea()
                .allowsHitTesting(page.ready)
                .accessibilityHidden(!page.ready)
            if !page.ready {
                LaunchArtwork().ignoresSafeArea().accessibilityHidden(true)
            }
        }
    }
}

/// What the demo is, and the way out.
struct DemoSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss

    var body: some View {
        NavigationStack {
            Form {
                Section {
                    VStack(alignment: .leading, spacing: 8) {
                        Text("This is a demo").font(.title3.bold())
                        Text("The agents, repos and pull requests here are made up, and nothing you do leaves this device. With your own hub, the same screens show your real agents, and you can start them and answer them.")
                            .foregroundStyle(.secondary)
                    }
                    .padding(.vertical, 4)
                }
                Section {
                    Button(model.store.hubs.isEmpty ? "Add your own hub" : "Back to your hubs") {
                        model.endDemo()
                    }
                    .bold()
                } footer: {
                    Text("A hub is a Mac or other machine that runs Hagos. Install it from hagos.dev, then run hagos phone on it.")
                }
            }
            .navigationTitle(DemoHub.name)
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .confirmationAction) {
                    Button("Done") { dismiss() }
                }
            }
        }
    }
}
