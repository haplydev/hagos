import Foundation

/// Where a hub's web view may go. The phone app and its plugin pages stay
/// on the hub's own origin. Links you tap to other sites (a PR, a shared
/// app) open outside it, without the bridge: from the app's own page in
/// the app that claims the link, like the GitHub app, else in Safari's
/// sheet. Anything else is
/// stopped: a redirect away, a page that opens other sites by itself,
/// other schemes.
nonisolated enum Navigation: Equatable, Sendable {
    case allow
    /// A new window on the hub's origin: load it in the hub's view.
    case loadHere(URL)
    case openOutside(URL)
    case cancel

    static func decide(_ url: URL?, hub: HubAddress, mainFrame: Bool, newWindow: Bool, tapped: Bool) -> Navigation {
        guard let url, let scheme = url.scheme?.lowercased() else { return .cancel }
        if scheme == "about" {
            // Empty frames a page makes for itself.
            let s = url.absoluteString.lowercased()
            return !mainFrame && !newWindow && (s == "about:blank" || s == "about:srcdoc") ? .allow : .cancel
        }
        guard scheme == "https" || scheme == "http", let host = url.host?.lowercased() else { return .cancel }
        if scheme == "https", host == hub.host, (url.port ?? 443) == hub.port, url.user == nil, url.password == nil {
            return newWindow ? .loadHere(url) : .allow
        }
        if (mainFrame || newWindow) && tapped && url.user == nil && url.password == nil {
            return .openOutside(url)
        }
        return .cancel
    }
}
