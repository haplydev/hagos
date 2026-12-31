import Foundation

/// What `GET /api/hub` says about a hub (internal/phone/hub.go).
nonisolated struct HubInfo: Equatable, Sendable {
    var name: String
    var version: String
    var features: [String]
    var apns: [String: String] = [:]
    var apnsHubID: String?
}

/// What the app learned when it asked a hub who it is.
nonisolated enum ProbeResult: Equatable, Sendable {
    /// A Hagos hub that answers GET /api/hub.
    case hub(HubInfo)
    /// A Hagos hub from before GET /api/hub: its page works, nothing more.
    case legacy
    /// Tailscale or the hub said no.
    case denied
    /// Asleep, off, on another tailnet or no network. Worth trying again.
    case unreachable(String)
    /// A temporary HTTP failure. Retry existing requests without offering
    /// to save an unverified address as an offline hub.
    case temporaryFailure(Int)
    /// Not a Hagos hub, or not safe to talk to: a bad certificate, a
    /// redirect, another app. Ask for a fresh address.
    case broken(String)

    var message: String {
        switch self {
        case .hub, .legacy: ""
        case .denied: "Access denied. Check your Tailscale account and run hagos doctor on the hub."
        case .unreachable(let why): why
        case .temporaryFailure(let status): "The hub answered with an error (\(status)). Try again later."
        case .broken(let why): why
        }
    }
}

/// Asks a hub who it is: `GET /api/hub`, and for a hub that does not know
/// it, the phone app's manifest. Requests go to the hub's own origin over
/// TLS with the system's checks, follow no redirects and carry no cookies
/// or keys: Tailscale Serve says who calls.
nonisolated struct HubProbe: Sendable {
    typealias Fetch = @Sendable (URLRequest) async throws -> (Data, HTTPURLResponse)

    var fetch: Fetch

    static let live = HubProbe(fetch: NoRedirects.fetch)

    /// The most of an answer read; a hub's answers are small.
    static let maxBody = 64 * 1024

    func probe(_ address: HubAddress) async -> ProbeResult {
        let hub: (Data, HTTPURLResponse)
        do {
            hub = try await get(address, "api/hub")
        } catch {
            return Self.result(for: error)
        }
        switch hub.1.statusCode {
        case 200:
            guard let info = Self.parse(hub.0, hub.1) else {
                return .broken("This address answers, but not as a Hagos hub. Run hagos phone on the hub and use the address it prints.")
            }
            return .hub(info)
        case 401, 403:
            return .denied
        case 404:
            // A hub from before GET /api/hub serves its manifest. A 404 by
            // itself could be a broken Serve target.
            guard let manifest = try? await get(address, "manifest.webmanifest"),
                  manifest.1.statusCode == 200, Self.isHagosManifest(manifest.0) else {
                return .broken("This address has no Hagos phone app. Run hagos phone on the hub and use the address it prints.")
            }
            return .legacy
        case 300..<400:
            return .broken("The hub sent the app somewhere else. Run hagos phone on the hub and use the address it prints.")
        case 502, 503, 504:
            return .unreachable("Tailscale reached the machine, but the Hagos watch service does not answer. Is it running?")
        case 408, 429, 500..<600:
            return .temporaryFailure(hub.1.statusCode)
        default:
            return .broken("The hub answered with an error (\(hub.1.statusCode)).")
        }
    }

    private func get(_ address: HubAddress, _ path: String) async throws -> (Data, HTTPURLResponse) {
        var req = URLRequest(url: address.root.appending(path: path))
        req.timeoutInterval = 8
        req.cachePolicy = .reloadIgnoringLocalAndRemoteCacheData
        req.httpShouldHandleCookies = false
        req.setValue("application/json", forHTTPHeaderField: "Accept")
        let (data, resp) = try await fetch(req)
        // A redirect is never followed: the answer must come from the origin asked.
        if let url = resp.url, url.host?.lowercased() != address.host || (url.port ?? 443) != address.port {
            throw URLError(.redirectToNonExistentLocation)
        }
        return (data, resp)
    }

    /// Reads GET /api/hub's answer, or nil when it is not a Hagos hub's.
    static func parse(_ data: Data, _ resp: HTTPURLResponse) -> HubInfo? {
        guard data.count <= maxBody,
              resp.value(forHTTPHeaderField: "Content-Type")?.lowercased().hasPrefix("application/json") == true,
              let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              obj["app"] as? String == "hagos" else { return nil }
        let features = (obj["features"] as? [Any] ?? []).compactMap { $0 as? String }.filter { $0.count <= 40 }.prefix(64)
        let version = (obj["version"] as? String).map { plainText($0, max: 80) } ?? ""
        return HubInfo(name: plainText(obj["name"] as? String ?? "", max: 40), version: version, features: Array(features),
                       apns: obj["apns"] as? [String: String] ?? [:], apnsHubID: obj["apnsHubID"] as? String)
    }

    static func isHagosManifest(_ data: Data) -> Bool {
        guard data.count <= maxBody,
              let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else { return false }
        return obj["name"] as? String == "Hagos"
    }

    /// Sorts a failed request: worth trying again later, or not safe.
    static func result(for error: Error) -> ProbeResult {
        guard let e = error as? URLError else {
            return .unreachable("The hub did not answer.")
        }
        switch e.code {
        case .serverCertificateUntrusted, .serverCertificateHasBadDate, .serverCertificateNotYetValid,
             .serverCertificateHasUnknownRoot, .clientCertificateRejected, .clientCertificateRequired,
             .appTransportSecurityRequiresSecureConnection:
            return .broken("The hub's certificate is not valid, so the app will not talk to it. Run hagos phone on the hub again.")
        case .redirectToNonExistentLocation, .httpTooManyRedirects:
            return .broken("The hub sent the app somewhere else. Run hagos phone on the hub and use the address it prints.")
        case .cannotFindHost, .dnsLookupFailed:
            return .unreachable("This device cannot find the hub. Is Tailscale on, with the account of this tailnet?")
        case .secureConnectionFailed:
            // No certificate to judge yet: tailscale serve may still be getting
            // one. A hub saved now is checked again before its page loads.
            return .unreachable("The secure connection failed. If you just ran hagos phone, wait a minute and try again.")
        case .notConnectedToInternet, .dataNotAllowed, .internationalRoamingOff:
            return .unreachable("This device is offline.")
        default:
            return .unreachable("The hub does not answer. It may be asleep, or this device is on another tailnet.")
        }
    }
}

/// plainText is s as one line of plain text, at most max characters: no
/// control or format characters (which could reorder what is shown).
nonisolated func plainText(_ s: String, max: Int) -> String {
    var out = ""
    var space = false
    for c in s.unicodeScalars {
        if c.properties.isWhitespace { space = true; continue }
        let p = c.properties.generalCategory
        if p == .control || p == .format || c == "\u{FFFD}" { continue }
        if space && !out.isEmpty { out.unicodeScalars.append(" ") }
        space = false
        out.unicodeScalars.append(c)
    }
    if out.count > max { out = String(out.prefix(max)).trimmingCharacters(in: .whitespaces) }
    return out
}

/// A URLSession that never follows redirects and keeps nothing between
/// requests.
nonisolated final class NoRedirects: NSObject, URLSessionTaskDelegate, Sendable {
    static let session = makeSession(timeout: 15)
    private static let uploadSession = makeSession(timeout: 90)

    private static func makeSession(timeout: TimeInterval) -> URLSession {
        let config = URLSessionConfiguration.ephemeral
        config.httpCookieStorage = nil
        config.urlCache = nil
        config.timeoutIntervalForRequest = 8
        config.timeoutIntervalForResource = timeout
        config.waitsForConnectivity = false
        return URLSession(configuration: config, delegate: NoRedirects(), delegateQueue: nil)
    }

    static let fetch: HubProbe.Fetch = { req in
        try await response(for: req, using: session)
    }

    static let upload: HubProbe.Fetch = { req in
        try await response(for: req, using: uploadSession)
    }

    private static func response(for req: URLRequest, using session: URLSession) async throws -> (Data, HTTPURLResponse) {
        let (data, resp) = try await session.data(for: req)
        guard let http = resp as? HTTPURLResponse else { throw URLError(.badServerResponse) }
        guard data.count <= HubProbe.maxBody else { throw URLError(.dataLengthExceedsMaximum) }
        return (data, http)
    }

    // The completion form: the async one crashes the Swift 6.4 compiler.
    func urlSession(_ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse,
                    newRequest request: URLRequest, completionHandler: @escaping @Sendable (URLRequest?) -> Void) {
        completionHandler(nil)
    }
}
