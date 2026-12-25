import Foundation

/// Talks to the watch service on 127.0.0.1:8399, with the Mac key the
/// watch service writes to ~/.local/state/hagos/mac-key.
struct Client: Sendable {
    /// HAGOS_MAC_API points the app at another API, for trying it out.
    var base: String = {
        guard let s = ProcessInfo.processInfo.environment["HAGOS_MAC_API"], !s.isEmpty else { return "http://127.0.0.1:8399/" }
        return s.hasSuffix("/") ? s : s + "/"
    }()

    /// Reads the key, and sends a request. Tests swap both.
    var readKey: @Sendable () -> String? = { Client.key() }
    var send: @Sendable (URLRequest, URLSession) async throws -> (Data, URLResponse) = { try await $1.data(for: $0) }

    enum Failure: LocalizedError, Equatable {
        case noKey
        case offline
        case http(Int, String)

        var errorDescription: String? {
            switch self {
            case .noKey: "No Mac key yet. Update Hagos and restart the watch service (hagos watch --install)."
            case .offline: "The watch service does not answer. Run hagos watch --install."
            case let .http(code, text): text.isEmpty ? "HTTP \(code)" : text
            }
        }
    }

    static var keyPath: String {
        if let d = ProcessInfo.processInfo.environment["XDG_STATE_HOME"], !d.isEmpty {
            return d + "/hagos/mac-key"
        }
        return NSHomeDirectory() + "/.local/state/hagos/mac-key"
    }

    /// The key, read each time: the watch service may make it after the app
    /// started.
    static func key() -> String? {
        guard let s = try? String(contentsOfFile: keyPath, encoding: .utf8) else { return nil }
        let k = s.trimmingCharacters(in: .whitespacesAndNewlines)
        return k.count == 64 ? k : nil
    }

    private static let session: URLSession = {
        let c = URLSessionConfiguration.ephemeral
        c.timeoutIntervalForRequest = 15
        c.requestCachePolicy = .reloadIgnoringLocalCacheData
        return URLSession(configuration: c)
    }()

    /// For what can take longer than session waits: the watch service asks
    /// other machines first.
    private static let patient: URLSession = {
        let c = URLSessionConfiguration.ephemeral
        c.timeoutIntervalForRequest = 45
        return URLSession(configuration: c)
    }()

    private func request(
        _ method: String, _ path: String, body: Encodable? = nil, on session: URLSession = Self.session
    ) async throws -> Data {
        guard let key = readKey() else { throw Failure.noKey }
        // The path is escaped already (escape), so no URL API escapes it again.
        guard let url = URL(string: base + path) else { throw Failure.http(0, "bad path \(path)") }
        // The key opens the whole API: never send it off this Mac, even when
        // HAGOS_MAC_API says so.
        guard ["127.0.0.1", "localhost"].contains(url.host() ?? "") else {
            throw Failure.http(0, "HAGOS_MAC_API must be on this Mac (127.0.0.1 or localhost)")
        }
        var req = URLRequest(url: url)
        req.httpMethod = method
        req.setValue("Bearer \(key)", forHTTPHeaderField: "Authorization")
        if let body {
            req.setValue("application/json", forHTTPHeaderField: "Content-Type")
            req.httpBody = try JSONEncoder().encode(body)
        }
        let data: Data, resp: URLResponse
        do {
            (data, resp) = try await send(req, session)
        } catch {
            throw Failure.offline
        }
        let code = (resp as? HTTPURLResponse)?.statusCode ?? 0
        guard (200..<300).contains(code) else {
            let text = String(data: data, encoding: .utf8)?.trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            throw Failure.http(code, text)
        }
        return data
    }

    private func get<T: Decodable>(_ path: String, as: T.Type) async throws -> T {
        try JSONDecoder().decode(T.self, from: try await request("GET", path))
    }

    func state() async throws -> AppState { try await get("api/state", as: AppState.self) }

    func machines() async throws -> [Machine] { try await get("api/machines", as: MachinesReply.self).machines }

    func usage() async throws -> UsageReply { try await get("api/usage", as: UsageReply.self) }

    func screen(_ pane: String) async throws -> Screen {
        try await get("api/agents/\(Self.escape(pane))/screen", as: Screen.self)
    }

    func job(_ id: String) async throws -> Job { try await get("api/jobs/\(Self.escape(id))", as: Job.self) }

    struct Start: Encodable {
        var text: String
        var repo: String
        var harness: String
        var model: String
        var effort: String
        var ship: Bool
        var machine: String
    }

    func start(_ s: Start) async throws -> StartReply {
        try JSONDecoder().decode(StartReply.self, from: try await request("POST", "api/start", body: s))
    }

    /// Saves a draft: an idea to start later, with no repo yet.
    func addDraft(text: String) async throws {
        struct Body: Encodable { var text: String }
        _ = try await request("POST", "api/drafts", body: Body(text: text))
    }

    func prompt(_ pane: String, text: String) async throws {
        struct Body: Encodable { var text: String }
        _ = try await request("POST", "api/agents/\(Self.escape(pane))/prompt", body: Body(text: text))
    }

    func keys(_ pane: String, _ keys: [String]) async throws {
        struct Body: Encodable { var keys: [String] }
        _ = try await request("POST", "api/agents/\(Self.escape(pane))/keys", body: Body(keys: keys))
    }

    /// What the lead of a workstream wrote.
    func plan(_ workstream: String) async throws -> WorkstreamPlan {
        try await get("api/workstreams/\(Self.escape(workstream))", as: WorkstreamPlan.self)
    }

    /// Your go to the plan written at. Returns what happened, for people.
    func go(_ workstream: String, plan at: String) async throws -> String {
        struct Body: Encodable { var plan: String }
        struct Reply: Decodable { var message: String }
        let data = try await request("POST", "api/workstreams/\(Self.escape(workstream))/go", body: Body(plan: at), on: Self.patient)
        return try JSONDecoder().decode(Reply.self, from: data).message
    }

    /// A pane like "w1:p2@vm-1" as one path segment.
    static func escape(_ s: String) -> String {
        var allowed = CharacterSet.urlPathAllowed
        allowed.remove(charactersIn: "/?#")
        return s.addingPercentEncoding(withAllowedCharacters: allowed) ?? s
    }
}
