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

extension Navigation {
    /// The hub's page for calls (phone/call.html). Plugin pages come from
    /// the same address, so the whole path must fit.
    static func isCallPage(_ url: URL?, hub: HubAddress) -> Bool {
        guard let url, decide(url, hub: hub, mainFrame: true, newWindow: false, tapped: false) == .allow else { return false }
        return url.scheme == "https" && url.path(percentEncoded: true) == "/call.html"
    }

    /// Only the page for calls may listen. committed is whether it was
    /// loaded as that page: a plugin's page can change its own address.
    static func mayListen(committed: Bool, origin: (scheme: String, host: String, port: Int), isMainFrame: Bool, hub: HubAddress) -> Bool {
        committed && isMainFrame && origin.scheme == "https" && origin.host.lowercased() == hub.host
            && (origin.port == 0 ? 443 : origin.port) == hub.port
    }
}

extension Navigation {
    /// Resolve only known routes, always from the confirmed root even
    /// when a plugin is currently showing. No nested escapes or separators.
    static func noticeURL(_ path: String?, hub: HubAddress) -> URL {
        guard let path, path.utf8.count <= 1500 else { return hub.root }
        let parts = path.split(separator: "/", omittingEmptySubsequences: false)
        if path.hasPrefix("#a/") || path.hasPrefix("#repeat/") {
            guard parts.count == 2 else { return hub.root }
        } else {
            guard path.hasPrefix("api/plugins/"), parts.count >= 4, !parts[2].isEmpty else { return hub.root }
        }
        for (index, part) in parts.enumerated() where index > 0 {
            if part.isEmpty && index == parts.count - 1 && !path.hasPrefix("#") { continue }
            guard let decoded = String(part).removingPercentEncoding, !decoded.isEmpty,
                  decoded != ".", decoded != "..",
                  decoded.rangeOfCharacter(from: CharacterSet(charactersIn: "/\\%?#").union(.controlCharacters)) == nil else {
                return hub.root
            }
        }
        guard let url = URL(string: path, relativeTo: hub.root)?.absoluteURL,
              decide(url, hub: hub, mainFrame: true, newWindow: false, tapped: false) == .allow else { return hub.root }
        return url
    }
}
