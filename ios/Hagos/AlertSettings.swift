import Foundation

nonisolated enum AlertEvent: String, Codable, CaseIterable, Sendable {
    case blocked, done, review, other

    var label: String {
        switch self {
        case .blocked: "Agent needs input"
        case .done: "Agent finished"
        case .review: "Reviews"
        case .other: "Other hub and plugin alerts"
        }
    }
}

nonisolated struct AlertSettings: Hashable, Codable, Sendable {
    var id = UUID().uuidString.lowercased()
    var revision: Int64 = 0
    var events = Set(AlertEvent.allCases)
    var paused: Date?
    var pending = true
    var apnsHubID: String?

    static func morning(after date: Date, calendar: Calendar = .current) -> Date? {
        calendar.nextDate(after: date, matching: DateComponents(hour: 8, minute: 0, second: 0), matchingPolicy: .nextTime)
    }

    func status(at date: Date) -> String {
        if pending { return "Waiting to sync" }
        if let paused, paused > date {
            if paused == .distantFuture { return "Paused" }
            return "Paused until \(paused.formatted(date: .abbreviated, time: .shortened))"
        }
        return events.isEmpty ? "No events selected" : "On"
    }
}

nonisolated struct PushClient: Sendable {
    var probe = HubProbe.live
    var env: String = {
        #if APNS_PRODUCTION
        "production"
        #elseif APNS_SANDBOX
        "sandbox"
        #else
        ""
        #endif
    }()
    var bundleID = Bundle.main.bundleIdentifier ?? ""

    struct Problem: LocalizedError {
        let message: String
        let retryable: Bool
        init(_ message: String, retryable: Bool = false) {
            self.message = message
            self.retryable = retryable
        }
        var errorDescription: String? { message }
    }

    private var setupProblem: Problem {
        Problem("Update Hagos on this hub and configure \(env) push for \(bundleID). Run hagos phone apns --help on the hub.")
    }

    /// The hub can send alerts to this build: it has a push key for this
    /// bundle ID and APNs environment. Only then does the app offer its
    /// bell. A hub needs the app's own team key for that, so a hub of
    /// someone outside the Hagos team has none until a relay exists
    /// (docs/ios-app-plan.md).
    func canSend(_ info: HubInfo) -> Bool {
        guard !env.isEmpty, info.features.contains("apns-v1"), info.apns[env] == bundleID,
              let id = info.apnsHubID else { return false }
        return id.utf8.count == 64 && id.allSatisfy(\.isHexDigit)
    }

    func check(_ address: HubAddress) async throws -> String {
        guard !env.isEmpty else {
            throw Problem("This build has no push entitlement. Use a push-enabled build of Hagos.")
        }
        let result = await probe.probe(address)
        switch result {
        case .hub(let info):
            guard canSend(info), let id = info.apnsHubID else { throw setupProblem }
            return id
        // A pending change can outlast a Tailscale reconnect or a hub
        // restart. Each retry must pass the whole probe before registering.
        case .denied, .unreachable, .temporaryFailure: throw Problem(result.message, retryable: true)
        case .legacy: throw Problem("Update Hagos on this hub to use notifications.")
        case .broken: throw Problem(result.message)
        }
    }

    struct Registration: Encodable {
        var id: String
        var revision: Int64
        var env: String
        var bundleID: String
        var token: String
        var key: String
        var paused: Date?
        var events: [String]
    }

    func register(_ settings: AlertSettings, token: String, secret: PushSecret, at address: HubAddress) async throws {
        let key = secret.key.base64EncodedString().replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_").replacingOccurrences(of: "=", with: "")
        let body = Registration(id: settings.id, revision: settings.revision, env: env, bundleID: bundleID,
                                token: token, key: key, paused: settings.paused, events: settings.events.map(\.rawValue).sorted())
        try await post(body, to: address, path: "api/push/apns")
    }

    func remove(_ id: String, at address: HubAddress) async throws {
        try await post(["id": id], to: address, path: "api/push/apns/remove")
    }

    private func post(_ body: some Encodable, to address: HubAddress, path: String) async throws {
        let encoder = JSONEncoder()
        encoder.dateEncodingStrategy = .iso8601
        var request = URLRequest(url: address.root.appending(path: path))
        request.httpMethod = "POST"
        request.httpShouldHandleCookies = false
        request.timeoutInterval = 8
        request.setValue("application/json", forHTTPHeaderField: "Content-Type")
        request.httpBody = try encoder.encode(body)
        let data: Data
        let response: HTTPURLResponse
        do {
            (data, response) = try await probe.fetch(request)
        } catch {
            if case .broken(let message) = HubProbe.result(for: error) { throw Problem(message) }
            throw error
        }
        guard response.url == request.url, !(300..<400).contains(response.statusCode) else {
            throw Problem("The notification request was redirected.")
        }
        guard response.statusCode == 200,
              let result = try? JSONDecoder().decode([String: Bool].self, from: data), result["ok"] == true else {
            if response.statusCode == 409 {
                throw Problem("Registration changed. Check the hub’s push configuration, then turn notifications off and on again.")
            }
            if response.statusCode == 422 { throw setupProblem }
            throw Problem("The hub didn’t confirm the change. Check Tailscale and retry.", retryable: true)
        }
    }
}
