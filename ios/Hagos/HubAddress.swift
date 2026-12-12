import Foundation

/// The address of a hub: what `hagos phone` prints and puts in its QR code,
/// `https://<host>.<tailnet>.ts.net:8400`. Every request to the hub is built
/// from this origin, never from a page or a name.
nonisolated struct HubAddress: Hashable, Codable, Sendable {
    /// Lowercase, like `mac.tail1234.ts.net`.
    let host: String
    let port: Int

    /// `https://host:port`, the key two hubs are told apart by.
    var origin: String { port == 443 ? "https://\(host)" : "https://\(host):\(port)" }

    /// The app's root page.
    var root: URL { URL(string: origin + "/")! }

    /// The machine's own name: the first label.
    var machine: String { String(host.split(separator: ".").first ?? "") }

    /// The tailnet, like `tail1234.ts.net`: a hint for which Tailscale
    /// account the phone must be on.
    var tailnet: String { host.split(separator: ".").dropFirst().joined(separator: ".") }

    init(host: String, port: Int) {
        self.host = host
        self.port = port
    }

    /// Reads an address someone typed, pasted or scanned. Only the scheme,
    /// host and port may be there, with an optional trailing slash.
    static func parse(_ text: String) throws(HubAddressError) -> HubAddress {
        let text = text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !text.isEmpty else { throw .empty }
        guard text.count <= 300 else { throw .notHagos }
        // URLComponents takes things a hub address never has (spaces,
        // Unicode it encodes); refuse them first.
        guard text.unicodeScalars.allSatisfy({ $0.isASCII && $0.value > 0x20 && $0.value < 0x7f }) else {
            throw .badHost
        }
        guard let c = URLComponents(string: text), let scheme = c.scheme?.lowercased() else {
            throw .notHagos
        }
        guard scheme == "https" else { throw .notHTTPS }
        if c.user != nil || c.password != nil || text.contains("@") { throw .credentials }
        guard c.path.isEmpty || c.path == "/" else { throw .path }
        guard c.query == nil, c.fragment == nil, !text.contains("?"), !text.contains("#") else { throw .path }
        guard let rawHost = c.host, !rawHost.isEmpty else { throw .badHost }
        let host = rawHost.lowercased()
        guard validHost(host) else { throw .badHost }
        guard host.hasSuffix(".ts.net"), host.split(separator: ".").count >= 4 else { throw .notTailnet }
        let port: Int
        if let p = c.port {
            guard (1...65535).contains(p) else { throw .badPort }
            port = p
        } else {
            // "https://host:" or "https://host:0x10": URLComponents gives no port.
            let afterScheme = text.dropFirst("https://".count)
            if afterScheme.contains(":") { throw .badPort }
            port = 443
        }
        return HubAddress(host: host, port: port)
    }

    /// DNS labels of letters, digits and hyphens, 1 to 63 long, no hyphen
    /// first or last; 253 in all.
    private static func validHost(_ host: String) -> Bool {
        guard host.count <= 253 else { return false }
        let labels = host.split(separator: ".", omittingEmptySubsequences: false)
        return labels.allSatisfy { label in
            guard (1...63).contains(label.count), label.first != "-", label.last != "-" else { return false }
            return label.allSatisfy { ("a"..."z").contains($0) || ("0"..."9").contains($0) || $0 == "-" }
        }
    }
}

nonisolated enum HubAddressError: Error, Equatable, Sendable {
    case empty, notHagos, notHTTPS, credentials, path, badHost, notTailnet, badPort

    var message: String {
        switch self {
        case .empty: "Paste or scan the address hagos phone prints."
        case .notHagos: "That is not an address. Use the one hagos phone prints, like https://mac.tail1234.ts.net:8400."
        case .notHTTPS: "The address must start with https://."
        case .credentials: "Leave out the user name and password: Tailscale says who you are."
        case .path: "Use just the address, with nothing after the port."
        case .badHost: "The machine's name has characters a tailnet name cannot have."
        case .notTailnet: "Use the tailnet name hagos phone prints, ending in .ts.net."
        case .badPort: "The port is not a number from 1 to 65535."
        }
    }
}
