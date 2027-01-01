import AppKit
import SwiftUI
import WebKit

// What the Mac does for a page in its own way. The iOS app's is in
// ios/Hagos/Shell.swift.

extension HubsModel {
    /// Opens a link to another site. The Bool: the app that claims the link
    /// may have it, like a PR in the GitHub app. Else it goes to the browser.
    typealias OpenOutside = @MainActor (URL, Bool) async -> Void

    static let liveOpenOutside: OpenOutside = { url, inApp in
        let workspace = NSWorkspace.shared
        // macOS itself tells you when it cannot open the link.
        let options = NSWorkspace.OpenConfiguration()
        if !inApp, let browser = workspace.urlForApplication(toOpen: URL(string: "https://example.com")!) {
            _ = try? await workspace.open([url], withApplicationAt: browser, configuration: options)
        } else {
            _ = try? await workspace.open(url, configuration: options)
        }
    }
}

extension Bridge.Haptic {
    /// Nothing: a Mac does not say it has haptics (Bridge.features).
    func play() {}
}

extension HubPage {
    /// The page's file button (photos). iOS has its own menu for it, but a
    /// Mac app must show the panel itself.
    @objc(webView:runOpenPanelWithParameters:initiatedByFrame:completionHandler:)
    func webView(_ webView: WKWebView, runOpenPanelWith parameters: WKOpenPanelParameters,
                 initiatedByFrame frame: WKFrameInfo, completionHandler: @escaping @MainActor @Sendable ([URL]?) -> Void) {
        guard owner?.isShown(self) == true, let window = webView.window else {
            completionHandler(nil)
            return
        }
        let panel = NSOpenPanel()
        panel.allowsMultipleSelection = parameters.allowsMultipleSelection
        panel.canChooseDirectories = parameters.allowsDirectories
        panel.beginSheetModal(for: window) { answer in
            completionHandler(answer == .OK ? panel.urls : nil)
        }
    }
}

/// Holds the selected hub's web view. Only that one is in the window, so
/// WebKit treats the others as hidden too.
struct HubWebContainer: NSViewRepresentable {
    let webView: WKWebView
    /// The page is on screen, so it gets the keys you press.
    let ready: Bool

    func makeNSView(context: Context) -> HubWebHost { HubWebHost() }

    func updateNSView(_ view: HubWebHost, context: Context) { view.show(webView, ready: ready) }
}

final class HubWebHost: NSView {
    private var ready = false

    func show(_ web: WKWebView, ready: Bool) {
        if web.superview !== self {
            for sub in subviews { sub.removeFromSuperview() }
            web.frame = bounds
            web.autoresizingMask = [.width, .height]
            addSubview(web)
        }
        guard ready != self.ready else { return }
        self.ready = ready
        moveKeys()
    }

    /// The window can come after the first show.
    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        moveKeys()
    }

    /// The page's shortcuts (N, /, J, K) work at once, and a page behind
    /// the loading or error screen gets no keys.
    private func moveKeys() {
        guard let window, let web = subviews.first else { return }
        if ready {
            window.makeFirstResponder(web)
        } else if let view = window.firstResponder as? NSView, view.isDescendant(of: web) {
            window.makeFirstResponder(nil)
        }
    }
}

/// Tells when the window comes on screen and leaves it (closed, minimised,
/// on another Space or fully covered), and when it closes.
struct WindowWatcher: NSViewRepresentable {
    let changed: (Bool) -> Void
    let closed: () -> Void

    func makeNSView(context: Context) -> WatcherView { WatcherView(changed, closed) }

    func updateNSView(_ view: WatcherView, context: Context) {}

    final class WatcherView: NSView {
        private let changed: (Bool) -> Void
        private let closed: () -> Void

        init(_ changed: @escaping (Bool) -> Void, _ closed: @escaping () -> Void) {
            self.changed = changed
            self.closed = closed
            super.init(frame: .zero)
        }

        @available(*, unavailable)
        required init?(coder: NSCoder) { fatalError("not in a nib") }

        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            let center = NotificationCenter.default
            center.removeObserver(self)
            if let window {
                center.addObserver(self, selector: #selector(look), name: NSWindow.didChangeOcclusionStateNotification, object: window)
                center.addObserver(self, selector: #selector(willClose), name: NSWindow.willCloseNotification, object: window)
                // SwiftUI does not put the window back where you left it.
                window.setFrameAutosaveName(HubsWindow.id)
            }
            look()
        }

        @objc private func willClose() { closed() }

        /// Not at once: this can run while SwiftUI draws.
        @objc private func look() {
            Task { [weak self] in
                guard let self else { return }
                changed(window?.occlusionState.contains(.visible) ?? false)
            }
        }
    }
}
