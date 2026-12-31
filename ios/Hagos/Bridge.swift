import Foundation

/// The bridge between a hub's page and the app (docs/ios-app-plan.md#the-bridge).
/// The page calls `window.webkit.messageHandlers.hagos.postMessage({type, ...})`
/// and gets a Promise back. The app sends `hagos-shell` events. Each side
/// uses only the features both say they have, so either can be upgraded
/// first.
nonisolated enum Bridge {
    static let version = 1

    /// What this app does for a page.
    #if os(iOS)
    static let features = ["switcher", "visibility", "haptic", "scroll-to-top"]
    #else
    // A Mac has no status bar to tap, and nothing to feel.
    static let features = ["switcher", "visibility"]
    #endif

    /// The most a message may be, as JSON.
    static let maxBytes = 4096

    enum Message: Equatable, Sendable {
        /// The page is ready, with its bridge version and features.
        case hello(version: Int, features: [String])
        /// Show the hubs sheet.
        case switcher
        case haptic(Haptic)
    }

    /// What a haptic says. The raw value is the message's `kind`.
    enum Haptic: String, Sendable {
        /// The choice moved, as in a picker.
        case selection
        /// A light tick.
        case impact
        case success, error
    }

    enum Refusal: Error, Equatable, Sendable {
        case malformed, tooBig, unknown(String)
    }

    /// Reads a message from a page. Unknown types and odd shapes are
    /// refused, not guessed at.
    static func parse(_ body: Any) throws(Refusal) -> Message {
        guard let obj = body as? [String: Any], JSONSerialization.isValidJSONObject(obj),
              let data = try? JSONSerialization.data(withJSONObject: obj) else { throw .malformed }
        guard data.count <= maxBytes else { throw .tooBig }
        guard let type = obj["type"] as? String else { throw .malformed }
        switch type {
        case "hello":
            guard let v = obj["version"] as? Int, v > 0, v < 1000 else { throw .malformed }
            let list = obj["features"] as? [Any] ?? []
            guard list.count <= 32 else { throw .malformed }
            let features = list.compactMap { $0 as? String }.filter { !$0.isEmpty && $0.count <= 32 }
            return .hello(version: v, features: features)
        case "switcher":
            return .switcher
        case "haptic":
            // An older page sends no kind, and a newer one may send one from later.
            return .haptic((obj["kind"] as? String).flatMap(Haptic.init) ?? .impact)
        default:
            throw .unknown(String(type.prefix(32)))
        }
    }

    /// Whether a message comes from where the bridge listens: the main
    /// frame of the hub's app page, on the hub's own origin. Plugin pages
    /// share the origin, so the path counts too.
    static func allowed(scheme: String, host: String, port: Int, isMainFrame: Bool,
                        url: URL?, hub: HubAddress, appPageCommitted: Bool) -> Bool {
        guard appPageCommitted, isMainFrame, scheme == "https", host.lowercased() == hub.host else { return false }
        // WebKit gives 0 for the scheme's own port.
        guard (port == 0 ? 443 : port) == hub.port else { return false }
        return isAppPage(url, hub: hub)
    }

    /// The app's own page: the root, as `hagos phone` serves it.
    static func isAppPage(_ url: URL?, hub: HubAddress) -> Bool {
        guard let url, url.scheme == "https", url.host?.lowercased() == hub.host,
              (url.port ?? 443) == hub.port, url.user == nil, url.password == nil else { return false }
        return url.path(percentEncoded: true) == "/"
    }
}
