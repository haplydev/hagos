import Observation
import WebKit
#if os(iOS)
import UIKit
#endif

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
/// store, so cookies, drafts and history stay with the hub. The Mac app's
/// window (mac/Sources/HagosWeb) uses this file too.
@Observable
final class HubPage: NSObject {
    enum Phase: Equatable {
        /// Asking the hub who it is, before the page loads. A known hub's
        /// page loads at the same time instead.
        case checking
        case loading
        /// WebKit discarded the document while the app was in the background.
        case suspended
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
    /// The page for calls was loaded, so it may use the microphone. Like
    /// onAppPage it is set at the commit: a plugin can change its address.
    private(set) var onCallPage = false

    @ObservationIgnored let webView: WKWebView
    @ObservationIgnored weak var owner: HubPageOwner?
    @ObservationIgnored private let probe: HubProbe
    @ObservationIgnored var pendingNotice: URL?
    @ObservationIgnored private var work: Task<Void, Never>?
    @ObservationIgnored private var deadline: Task<Void, Never>?
    @ObservationIgnored private var navigation: WKNavigation?
    @ObservationIgnored private var canRetry = false
    /// The hub has answered as a Hagos hub, now or on an earlier launch. Its
    /// saved page shows while the app asks again.
    @ObservationIgnored private var known: Bool
    @ObservationIgnored private var check: Task<Void, Never>?
    /// The version the hub runs, until the page is compared with it. Empty
    /// when it does not tell one page from another.
    @ObservationIgnored private var hubVersion: String?
    /// A load that replaces the page on screen with the hub's new one. Until
    /// it commits, the page stays, also when the load fails.
    @ObservationIgnored private var renewal: WKNavigation?
    /// The main frame goes back or forward in its history.
    @ObservationIgnored private var revisiting = false
    @ObservationIgnored private var lastShown: Bool?

    init(hub: Hub, probe: HubProbe = .live) {
        hubID = hub.id
        address = hub.address
        name = hub.name
        known = !hub.pending && !hub.legacy
        self.probe = probe
        let config = WKWebViewConfiguration()
        config.websiteDataStore = WKWebsiteDataStore(forIdentifier: hub.id)
        #if os(iOS)
        config.allowsInlineMediaPlayback = true
        #else
        config.preferences.isElementFullscreenEnabled = true // the button on a video
        #endif
        config.applicationNameForUserAgent = "HagosApp/1"
        config.userContentController.addUserScript(Self.touchScript)
        webView = WKWebView(frame: .zero, configuration: config)
        super.init()
        config.userContentController.addScriptMessageHandler(ReplyProxy(self), contentWorld: .page, name: "hagos")
        webView.navigationDelegate = self
        webView.uiDelegate = self
        #if os(iOS)
        // The page has its own swipe back here. With both, the page moves twice.
        webView.allowsBackForwardNavigationGestures = false
        webView.scrollView.contentInsetAdjustmentBehavior = .never
        webView.isOpaque = false
        webView.backgroundColor = UIColor(resource: .launchBackground)
        #else
        // The page's own swipe is for fingers. This is the one of the trackpad.
        webView.allowsBackForwardNavigationGestures = true
        #endif
        #if DEBUG
        webView.isInspectable = true
        #endif
    }

    /// Only a loaded page without its own switcher needs the top bar.
    var showsBar: Bool { phase == .ready && !features.contains("switcher") }
    var hasVisibility: Bool { features.contains("visibility") }
    /// The page scrolls itself to its top. A plugin page has no features, and
    /// keeps WebKit's own way.
    var takesStatusBarTap: Bool { features.contains("scroll-to-top") }

    /// Asks the hub who it is, and loads its page. It asks each time, so an
    /// upgrade or a rollback of the hub counts. A hub that has not answered
    /// before is checked before any page loads. For a known one the page does
    /// not wait: a busy hub can take many seconds to answer.
    func start() {
        connect(retrying: false)
    }

    private func connect(retrying: Bool) {
        cancelLoad()
        resetBridge()
        canRetry = !retrying
        if known && !retrying {
            beginLoading()
            navigation = webView.load(savedRequest(pendingNotice ?? address.root))
            checkBeside()
            return
        }

        phase = .checking
        let probe = probe, address = address
        work = Task { [weak self] in
            if retrying { try? await Task.sleep(for: .seconds(1)) }
            guard !Task.isCancelled else { return }
            let result = await probe.probe(address)
            guard !Task.isCancelled, let self else { return }
            self.owner?.checked(self, result)
            switch result {
            case .hub, .legacy:
                self.known = result != .legacy
                self.beginLoading()
                self.navigation = self.webView.load(URLRequest(url: self.pendingNotice ?? address.root))
            default:
                self.fail(result)
            }
        }
    }

    /// The app's page from the copy WebKit saved, however old, and only
    /// without one from the hub. A plugin's page always comes from the hub.
    private func savedRequest(_ url: URL) -> URLRequest {
        let saved = known && Bridge.isAppPage(url, hub: address)
        return URLRequest(url: url, cachePolicy: saved ? .returnCacheDataElseLoad : .useProtocolCachePolicy)
    }

    /// Asks a known hub who it is while its page loads.
    private func checkBeside() {
        let probe = probe, address = address
        check = Task { [weak self] in
            let result = await probe.probe(address)
            guard !Task.isCancelled, let self else { return }
            self.owner?.checked(self, result)
            switch result {
            case .hub(let info):
                // Two builds without a commit of their own have the same version.
                let vague = info.version == "dev" || info.version.hasSuffix("-dirty")
                self.hubVersion = vague ? "" : info.version
                self.renewIfOld()
            case .legacy:
                self.known = false
                self.hubVersion = ""
                self.renewIfOld()
            case .unreachable, .temporaryFailure:
                // The saved page says so itself, above the list from last
                // time. Without one its load fails, and that is tried again.
                break
            case .denied, .broken:
                self.known = false
                self.fail(result)
            }
        }
    }

    /// Notes a touch or a key, in the app's own script world, which the page
    /// cannot see.
    private static let touchScript = WKUserScript(
        source: """
        var touched = false;
        for (const type of ["pointerdown", "keydown"]) {
          addEventListener(type, () => { touched = true; }, { capture: true, passive: true });
        }
        """,
        injectionTime: .atDocumentStart, forMainFrameOnly: true, in: .defaultClient)

    /// After an upgrade of the hub the saved page is the one from before.
    /// Loads the new one, but not when you already use the page: then the
    /// next launch gets it.
    private func renewIfOld() {
        guard let version = hubVersion, phase == .ready, onAppPage else { return }
        hubVersion = nil
        let shown = navigation
        check = Task { [weak self, webView] in
            let answer = try? await webView.callAsyncJavaScript(
                "return document.documentElement.dataset.version === version ? 'same' : touched ? 'used' : 'old'",
                arguments: ["version": version], in: nil, contentWorld: .defaultClient)
            guard !Task.isCancelled, let self, self.phase == .ready, self.navigation === shown else { return }
            switch answer as? String {
            case "old":
                self.renewal = webView.reload()
            case "used":
                self.forgetSavedPage()
            default:
                break
            }
        }
    }

    private var renewing: Bool { renewal != nil && navigation === renewal }

    /// Keeps the page on screen for a notice, and leaves the new one to the
    /// next launch.
    private func stopRenewal() {
        guard renewal != nil else { return }
        renewal = nil
        webView.stopLoading()
        forgetSavedPage()
    }

    /// The next launch gets the page from the hub.
    private func forgetSavedPage() {
        let store = webView.configuration.websiteDataStore
        Task {
            await store.removeData(
                ofTypes: [WKWebsiteDataTypeDiskCache, WKWebsiteDataTypeMemoryCache], modifiedSince: .distantPast)
        }
    }

    /// You have touched the page on screen, or it does not say.
    private func touched() async -> Bool {
        let answer = try? await webView.callAsyncJavaScript("return touched", in: nil, contentWorld: .defaultClient)
        return answer as? Bool ?? true
    }

    /// A cancelled navigation or a stalled content process may never
    /// report a finish or an error. Bound the whole wait, including JS.
    private func beginLoading() {
        phase = .loading
        deadline?.cancel()
        deadline = Task { [weak self] in
            try? await Task.sleep(for: .seconds(15))
            guard !Task.isCancelled else { return }
            self?.fail(.unreachable("The hub page took too long to load. Try again."))
        }
    }

    private func cancelLoad() {
        work?.cancel()
        check?.cancel()
        deadline?.cancel()
        navigation = nil
        renewal = nil
        hubVersion = nil
        webView.stopLoading()
    }

    private func resetBridge() {
        onAppPage = false
        onCallPage = false
        features = []
        lastShown = nil
    }

    private func ready() {
        guard phase == .loading else { return }
        work?.cancel()
        deadline?.cancel()
        canRetry = false
        pendingNotice = nil
        phase = .ready
        renewIfOld()
    }

    /// Give the network a moment to come back on launch. Only replay the
    /// probe and the initial GET, never an action taken inside the page.
    private func fail(_ result: ProbeResult) {
        if canRetry {
            switch result {
            case .unreachable, .temporaryFailure:
                connect(retrying: true)
                return
            default: break
            }
        }
        cancelLoad()
        resetBridge()
        phase = .failed(result)
    }

    func openNotification(_ path: String?) {
        pendingNotice = Navigation.noticeURL(path, hub: address)
        switch phase {
        case .failed: start()
        case .checking, .suspended: break // start opens it.
        case .loading:
            webView.load(savedRequest(pendingNotice ?? address.root))
        case .ready:
            stopRenewal() // It would take you back from the notice.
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
        if shown && phase == .suspended { start() }
        guard hasVisibility, shown != lastShown else { return }
        lastShown = shown
        webView.sendShellEvent(["visible": shown])
    }

    /// The status bar was tapped.
    func scrollToTop() {
        guard takesStatusBarTap, owner?.isShown(self) == true else { return }
        webView.sendShellEvent(["scrollToTop": true])
    }

    /// Stops the page for good: before its hub is removed or its view released.
    func close() {
        webView.navigationDelegate = nil
        webView.uiDelegate = nil
        cancelLoad()
        webView.configuration.userContentController.removeAllScriptMessageHandlers()
        webView.removeFromSuperview()
        owner = nil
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
            // The dashboard has mounted. Don't wait for secondary resources
            // such as the browser header's icon to finish downloading.
            ready()
            return (["version": Bridge.version, "features": Bridge.features, "visible": shown, "hub": ["name": name]], nil)
        case .switcher:
            // Only the page on screen can ask for the sheet.
            guard features.contains("switcher"), let owner, owner.isShown(self) else { return (nil, "not shown") }
            owner.showSwitcher(from: self)
            return (nil, nil)
        case .haptic(let kind):
            guard let owner, owner.isShown(self) else { return (nil, nil) }
            kind.play()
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
            if mainFrame { revisiting = action.navigationType == .backForward }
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
        guard phase == .loading || phase == .ready else { return .cancel }
        if renewing {
            guard http.statusCode == 200 else { return .cancel }
            // A busy hub took its time, and you may have opened something.
            // It counts as a renewal until its failure is told: see failed.
            if await touched() {
                forgetSavedPage()
                return .cancel
            }
            guard renewing else { return .cancel }
        }
        switch http.statusCode {
        case 401, 403:
            fail(.denied)
            return .cancel
        case 502, 503, 504:
            fail(.unreachable("Tailscale reached the machine, but the Hagos watch service does not answer. Is it running?"))
            return .cancel
        case 408, 429, 500..<600:
            guard Bridge.isAppPage(http.url, hub: address) else { return .allow }
            fail(.temporaryFailure(http.statusCode))
            return .cancel
        default:
            return .allow
        }
    }

    func webView(_ webView: WKWebView, didStartProvisionalNavigation navigation: WKNavigation!) {
        guard phase == .loading || phase == .ready else { return }
        self.navigation = navigation
    }

    func webView(_ webView: WKWebView, didCommit navigation: WKNavigation!) {
        // Never carry a previous document's bridge across a commit.
        resetBridge()
        renewal = nil
        guard self.navigation === navigation, phase == .loading || phase == .ready else { return }
        // Cover the dashboard while it remounts, including on the trip
        // home from a plugin. A plugin can draw as its resources arrive.
        work?.cancel()
        onAppPage = Bridge.isAppPage(webView.url, hub: address)
        onCallPage = Navigation.isCallPage(webView.url, hub: address)
        if !onAppPage {
            ready()
            return
        }
        if phase == .ready { beginLoading() }
        // WebKit can show the page as you left it. It said hello then, and
        // does not say it again, so its Hubs button would do nothing.
        if revisiting { self.navigation = webView.reload() }
    }

    func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
        guard self.navigation === navigation, phase == .loading, onAppPage else { return }
        // WebKit can finish before React mounts. Give hello a chance to
        // arrive before showing the bar for an older or unbridged page.
        work = Task { [weak self] in
            try? await Task.sleep(for: .milliseconds(500))
            guard !Task.isCancelled, self?.navigation === navigation else { return }
            let content = try? await webView.evaluateJavaScript(
                "(document.getElementById('root') ?? document.body)?.childElementCount > 0"
            )
            guard !Task.isCancelled, let self, self.navigation === navigation else { return }
            if content as? Bool == true {
                self.ready()
            } else {
                self.fail(.unreachable("The hub page did not start. Try again."))
            }
        }
    }

    func webView(_ webView: WKWebView, didFail navigation: WKNavigation!, withError error: Error) {
        guard self.navigation === navigation else { return }
        failed(error)
    }

    func webView(_ webView: WKWebView, didFailProvisionalNavigation navigation: WKNavigation!, withError error: Error) {
        guard self.navigation === navigation else { return }
        failed(error)
    }

    private func failed(_ error: Error) {
        let e = error as NSError
        // Stopped by the app (a link sent outside, a new load): not a failure.
        if e.domain == NSURLErrorDomain && e.code == NSURLErrorCancelled { return }
        if e.domain == WKError.errorDomain && e.code == 102 { return } // frame load interrupted by policy change
        guard phase == .loading || phase == .ready else { return }
        if renewing { return } // The page on screen still works.
        if e.domain == NSURLErrorDomain {
            fail(HubProbe.result(for: URLError(URLError.Code(rawValue: e.code))))
        } else {
            fail(.unreachable("The page did not load: \(e.localizedDescription)"))
        }
    }

    func webViewWebContentProcessDidTerminate(_ webView: WKWebView) {
        resetBridge()
        // A pending probe must still succeed before anything can load.
        guard phase == .ready || phase == .loading else { return }
        if pendingNotice == nil { pendingNotice = safeURL }
        if owner?.isShown(self) != true {
            cancelLoad()
            phase = .suspended
            owner?.died(self)
        } else if phase == .loading {
            fail(.unreachable("The hub page stopped while loading. Try again."))
        } else {
            start()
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

    /// The system asks you once for the whole app. This says which page may
    /// use it.
    func webView(_ webView: WKWebView, decideMediaCapturePermissionsFor origin: WKSecurityOrigin,
                 initiatedBy frame: WKFrameInfo, type: WKMediaCaptureType) async -> WKPermissionDecision {
        let listens = type == .microphone
            && Navigation.mayListen(committed: onCallPage, origin: (origin.protocol, origin.host, origin.port),
                                    isMainFrame: frame.isMainFrame, hub: address)
        return listens ? .grant : .deny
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

/// What a hub's page and the demo's share on the app's side of the bridge.
extension WKWebView {
    /// Sends a hagos-shell event. The data goes as an argument, never as
    /// text in the script.
    func sendShellEvent(_ detail: [String: Any]) {
        callAsyncJavaScript("window.dispatchEvent(new CustomEvent('hagos-shell', { detail }))",
                            arguments: ["detail": detail], in: nil, in: .page) { _ in }
    }
}
