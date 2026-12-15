import Observation
import UIKit
import WebKit

/// What a hub page asks of the app.
protocol HubPageOwner: AnyObject {
    /// Whether this page is the one on screen, with the app in front.
    func isShown(_ page: HubPage) -> Bool
    func showSwitcher(from page: HubPage)
    /// A tapped link to another site. inApp: it may open in the app that
    /// claims it, as it came from the hub's own app page.
    func open(_ url: URL, from page: HubPage, inApp: Bool)
    func checked(_ page: HubPage, _ result: ProbeResult)
    /// The page's web content process ended while it was hidden.
    func died(_ page: HubPage)
}

/// One hub's web view: the hub's own phone app, with its own website data
/// store, so cookies, drafts and history stay with the hub.
@Observable
final class HubPage: NSObject {
    enum Phase: Equatable {
        /// Asking the hub who it is, before the page loads.
        case checking
        case loading
        case ready
        case failed(ProbeResult)
    }

    let hubID: UUID
    let address: HubAddress
    var name: String
    private(set) var phase: Phase = .checking
    /// The app page said hello: what it can do. Empty for a plugin page,
    /// an older hub's page, or while loading.
    private(set) var features: [String] = []
    /// Remember which document committed. A plugin changing its address
    /// with the History API must never acquire the bridge.
    private(set) var onAppPage = false

    @ObservationIgnored let webView: WKWebView
    @ObservationIgnored weak var owner: HubPageOwner?
    @ObservationIgnored private let probe: HubProbe
    @ObservationIgnored var pendingNotice: URL?
    @ObservationIgnored private var checking: Task<Void, Never>?
    @ObservationIgnored private var lastShown: Bool?

    init(hub: Hub, probe: HubProbe = .live) {
        hubID = hub.id
        address = hub.address
        name = hub.name
        self.probe = probe
        let config = WKWebViewConfiguration()
        config.websiteDataStore = WKWebsiteDataStore(forIdentifier: hub.id)
        config.allowsInlineMediaPlayback = true
        config.applicationNameForUserAgent = "HagosApp/1"
        webView = WKWebView(frame: .zero, configuration: config)
        super.init()
        config.userContentController.addScriptMessageHandler(ReplyProxy(self), contentWorld: .page, name: "hagos")
        webView.navigationDelegate = self
        webView.uiDelegate = self
        // The page has its own swipe back and pull to refresh, as on the Home Screen.
        webView.allowsBackForwardNavigationGestures = false
        webView.scrollView.contentInsetAdjustmentBehavior = .never
        webView.isOpaque = false
        webView.backgroundColor = UIColor { $0.userInterfaceStyle == .dark ? UIColor(red: 0x0d / 255, green: 0x11 / 255, blue: 0x17 / 255, alpha: 1) : UIColor(red: 0xf6 / 255, green: 0xf7 / 255, blue: 0xf9 / 255, alpha: 1) }
        #if DEBUG
        webView.isInspectable = true
        #endif
    }

    /// The page has its own Hubs button.
    var hasSwitcher: Bool { features.contains("switcher") }
    var hasVisibility: Bool { features.contains("visibility") }

    /// Asks the hub who it is, then loads its page. It asks each time, so
    /// an upgrade or a rollback of the hub counts, and a hub saved while
    /// asleep is checked before any page loads.
    func start() {
        checking?.cancel()
        features = []
        phase = .checking
        let probe = probe, address = address
        checking = Task { [weak self] in
            let result = await probe.probe(address)
            guard !Task.isCancelled, let self else { return }
            self.owner?.checked(self, result)
            switch result {
            case .hub, .legacy:
                self.phase = .loading
                self.webView.load(URLRequest(url: self.pendingNotice ?? address.root))
                self.pendingNotice = nil
            default:
                self.phase = .failed(result)
            }
        }
    }

    func openNotification(_ path: String?) {
        pendingNotice = Navigation.noticeURL(path, hub: address)
        switch phase {
        case .failed: start()
        case .checking: break // The hub must answer its probe first.
        case .ready, .loading:
            webView.load(URLRequest(url: pendingNotice ?? address.root))
            pendingNotice = nil
        }
    }

    func reload() {
        webView.reload()
    }

    /// Back to the app's page from a plugin page.
    func goHome() {
        webView.load(URLRequest(url: address.root))
    }

    /// Tells the page whether it is on screen, so a hidden one stops polling.
    func setShown(_ shown: Bool) {
        guard hasVisibility, shown != lastShown else { return }
        lastShown = shown
        send(["visible": shown])
    }

    /// Stops the page for good: before its hub is removed or its view released.
    func close() {
        checking?.cancel()
        webView.stopLoading()
        webView.configuration.userContentController.removeAllScriptMessageHandlers()
        webView.navigationDelegate = nil
        webView.uiDelegate = nil
        webView.removeFromSuperview()
        owner = nil
    }

    /// Sends a hagos-shell event. The data goes as an argument, never as
    /// text in the script.
    private func send(_ detail: [String: Any]) {
        webView.callAsyncJavaScript("window.dispatchEvent(new CustomEvent('hagos-shell', { detail }))",
                                    arguments: ["detail": detail], in: nil, in: .page) { _ in }
    }

    /// Answers a message from the page.
    fileprivate func receive(_ message: WKScriptMessage) -> (Any?, String?) {
        let frame = message.frameInfo
        let origin = frame.securityOrigin
        guard message.webView === webView,
              Bridge.allowed(scheme: origin.protocol, host: origin.host, port: origin.port, isMainFrame: frame.isMainFrame,
                             url: frame.request.url, hub: address, appPageCommitted: onAppPage) else {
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
            features = Bridge.features.filter(theirs.contains)
            let shown = owner?.isShown(self) ?? false
            lastShown = hasVisibility ? shown : nil
            return (["version": Bridge.version, "features": Bridge.features, "visible": shown, "hub": ["name": name]], nil)
        case .switcher:
            // Only the page on screen can ask for the sheet.
            guard features.contains("switcher"), let owner, owner.isShown(self) else { return (nil, "not shown") }
            owner.showSwitcher(from: self)
            return (nil, nil)
        case .haptic:
            guard let owner, owner.isShown(self) else { return (nil, nil) }
            UIImpactFeedbackGenerator(style: .light).impactOccurred()
            return (nil, nil)
        }
    }

    /// The link came from the main frame of the hub's own app page, the
    /// page the bridge trusts. A script can fake a tap with a.click(), so a
    /// plugin page or a frame gets Safari's sheet, never another app.
    private func fromAppPage(_ action: WKNavigationAction) -> Bool {
        let source: WKFrameInfo? = action.sourceFrame
        guard let source else { return false }
        let origin = source.securityOrigin
        return Bridge.allowed(scheme: origin.protocol, host: origin.host, port: origin.port, isMainFrame: source.isMainFrame,
                              url: source.request.url, hub: address, appPageCommitted: onAppPage)
    }

    /// The page to load again after the web content process ended: where
    /// it was, when that is on the hub, else the app's page.
    private var safeURL: URL {
        if let url = webView.url, Navigation.decide(url, hub: address, mainFrame: true, newWindow: false, tapped: false) == .allow {
            return url
        }
        return address.root
    }
}

extension HubPage: WKNavigationDelegate {
    func webView(_ webView: WKWebView, decidePolicyFor action: WKNavigationAction) async -> WKNavigationActionPolicy {
        let mainFrame = action.targetFrame?.isMainFrame ?? true
        switch Navigation.decide(action.request.url, hub: address, mainFrame: mainFrame, newWindow: false,
                                 tapped: action.navigationType == .linkActivated) {
        case .allow:
            return .allow
        case .openOutside(let url):
            owner?.open(url, from: self, inApp: fromAppPage(action))
            return .cancel
        case .loadHere, .cancel:
            return .cancel
        }
    }

    func webView(_ webView: WKWebView, decidePolicyFor response: WKNavigationResponse) async -> WKNavigationResponsePolicy {
        guard response.isForMainFrame, let http = response.response as? HTTPURLResponse else { return .allow }
        switch http.statusCode {
        case 401, 403:
            phase = .failed(.denied)
            return .cancel
        case 502, 503, 504:
            phase = .failed(.unreachable("Tailscale reached the machine, but the Hagos watch service does not answer. Is it running?"))
            return .cancel
        default:
            return .allow
        }
    }

    func webView(_ webView: WKWebView, didCommit navigation: WKNavigation!) {
        // A new document: it says hello again if it can.
        features = []
        lastShown = nil
        onAppPage = Bridge.isAppPage(webView.url, hub: address)
    }

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        if phase == .loading || phase == .checking { phase = .ready }
    }

    func webView(_ webView: WKWebView, didFail navigation: WKNavigation!, withError error: Error) {
        failed(error)
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        failed(error)
    }

    private func failed(_ error: Error) {
        let e = error as NSError
        // Stopped by the app (a link sent outside, a new load): not a failure.
        if e.domain == NSURLErrorDomain && e.code == NSURLErrorCancelled { return }
        if e.domain == WKError.errorDomain && e.code == 102 { return } // frame load interrupted by policy change
        if case .failed = phase { return }
        if e.domain == NSURLErrorDomain {
            phase = .failed(HubProbe.result(for: URLError(URLError.Code(rawValue: e.code))))
        } else {
            phase = .failed(.unreachable("The page did not load: \(e.localizedDescription)"))
        }
    }

    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
        onAppPage = false
        features = []
        lastShown = nil
        if owner?.isShown(self) == true {
            webView.load(URLRequest(url: safeURL))
        } else {
            owner?.died(self)
        }
    }
}

extension HubPage: WKUIDelegate {
    /// A link with target=_blank or window.open: the hub's own pages load
    /// here; other sites open outside it when you tapped.
    func webView(_ webView: WKWebView, createWebViewWith configuration: WKWebViewConfiguration,
                 for action: WKNavigationAction, windowFeatures: WKWindowFeatures) -> WKWebView? {
        switch Navigation.decide(action.request.url, hub: address, mainFrame: true, newWindow: true,
                                 tapped: action.navigationType == .linkActivated) {
        case .loadHere(let url):
            webView.load(URLRequest(url: url))
        case .openOutside(let url):
            owner?.open(url, from: self, inApp: fromAppPage(action))
        case .allow, .cancel:
            break
        }
        return nil
    }
}

/// The message handler holds the page weakly: WebKit keeps its handlers
/// alive, and the page must go when its hub does.
private final class ReplyProxy: NSObject, WKScriptMessageHandlerWithReply {
    weak var page: HubPage?

    init(_ page: HubPage) { self.page = page }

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
