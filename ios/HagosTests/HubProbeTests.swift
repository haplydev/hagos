import Foundation
import Testing
#if os(iOS)
@testable import Hagos
#else
@testable import HagosWeb
#endif

/// A fake hub: answers by path, and keeps what was asked.
nonisolated final class FakeHub: @unchecked Sendable {
    var answers: [String: (Int, String, String)] = [:] // path: status, content type, body
    var error: URLError?
    var redirectTo: String?
    private let lock = NSLock()
    private var _asked: [URLRequest] = []
    var asked: [URLRequest] { lock.withLock { _asked } }

    var probe: HubProbe {
        HubProbe { [self] req in
            lock.withLock { _asked.append(req) }
            if let error { throw error }
            let path = req.url!.path
            let (status, type, body) = answers[path] ?? (404, "text/plain", "404 page not found")
            let url = redirectTo.flatMap(URL.init(string:)) ?? req.url!
            let resp = HTTPURLResponse(url: url, statusCode: status, httpVersion: "HTTP/1.1", headerFields: ["Content-Type": type])!
            return (Data(body.utf8), resp)
        }
    }
}

struct HubProbeTests {
    let address = try! HubAddress.parse("https://mac.tail1234.ts.net:8400")

    @Test func hub() async {
        let fake = FakeHub()
        fake.answers["/api/hub"] = (200, "application/json", #"{"app":"hagos","name":"work‮ mac","version":"dev","features":["summary",7,"apns-v1"]}"#)
        let r = await fake.probe.probe(address)
        #expect(r == .hub(HubInfo(name: "work mac", version: "dev", features: ["summary", "apns-v1"])))
        let req = fake.asked.first
        #expect(req?.url?.absoluteString == "https://mac.tail1234.ts.net:8400/api/hub")
        // No keys or identity: Tailscale Serve says who calls.
        #expect(req?.value(forHTTPHeaderField: "Tailscale-User-Login") == nil)
        #expect(req?.value(forHTTPHeaderField: "Authorization") == nil)
        #expect(req?.httpShouldHandleCookies == false)
    }

    @Test func longNameIsCut() async {
        let fake = FakeHub()
        let long = String(repeating: "x", count: 100)
        fake.answers["/api/hub"] = (200, "application/json", #"{"app":"hagos","name":"\#(long)"}"#)
        guard case .hub(let info) = await fake.probe.probe(address) else { Issue.record("not a hub"); return }
        #expect(info.name.count == 40)
        #expect(info.features.isEmpty)
    }

    @Test(arguments: [
        (200, "application/json", #"{"app":"other"}"#),
        (200, "application/json", "not json"),
        (200, "application/json", "[1,2]"),
        (200, "text/html", #"{"app":"hagos"}"#),
    ])
    func notAHub(status: Int, type: String, body: String) async {
        let fake = FakeHub()
        fake.answers["/api/hub"] = (status, type, body)
        guard case .broken = await fake.probe.probe(address) else { Issue.record("want broken"); return }
    }

    @Test func olderHub() async {
        let fake = FakeHub()
        fake.answers["/manifest.webmanifest"] = (200, "application/manifest+json", #"{"name":"Hagos","short_name":"Hagos"}"#)
        #expect(await fake.probe.probe(address) == .legacy)
        #expect(fake.asked.map { $0.url!.path } == ["/api/hub", "/manifest.webmanifest"])
    }

    @Test func notFoundAnywhere() async {
        // A 404 by itself could be a broken Serve target: not an older hub.
        let fake = FakeHub()
        guard case .broken = await fake.probe.probe(address) else { Issue.record("want broken"); return }
        fake.answers["/manifest.webmanifest"] = (200, "application/json", #"{"name":"Other"}"#)
        guard case .broken = await fake.probe.probe(address) else { Issue.record("want broken"); return }
    }

    @Test func denied() async {
        let fake = FakeHub()
        fake.answers["/api/hub"] = (403, "text/plain", "forbidden: only this Mac's Tailscale user can use this")
        #expect(await fake.probe.probe(address) == .denied)
    }

    @Test func watchServiceDown() async {
        let fake = FakeHub()
        fake.answers["/api/hub"] = (502, "text/plain", "")
        guard case .unreachable = await fake.probe.probe(address) else { Issue.record("want unreachable"); return }
    }

    @Test func redirect() async {
        let fake = FakeHub()
        fake.answers["/api/hub"] = (302, "text/plain", "")
        guard case .broken = await fake.probe.probe(address) else { Issue.record("want broken"); return }
        // An answer from another origin, as if a redirect had been followed.
        let other = FakeHub()
        other.answers["/api/hub"] = (200, "application/json", #"{"app":"hagos"}"#)
        other.redirectTo = "https://evil.tail1234.ts.net:8400/api/hub"
        guard case .broken = await other.probe.probe(address) else { Issue.record("want broken"); return }
    }

    @Test(arguments: [URLError.Code.timedOut, .cannotConnectToHost, .networkConnectionLost, .cannotFindHost, .notConnectedToInternet, .secureConnectionFailed])
    func unreachable(code: URLError.Code) async {
        let fake = FakeHub()
        fake.error = URLError(code)
        guard case .unreachable(let why) = await fake.probe.probe(address) else { Issue.record("want unreachable"); return }
        #expect(!why.isEmpty)
    }

    @Test(arguments: [URLError.Code.serverCertificateUntrusted, .serverCertificateHasBadDate, .serverCertificateHasUnknownRoot, .httpTooManyRedirects])
    func notSafe(code: URLError.Code) async {
        let fake = FakeHub()
        fake.error = URLError(code)
        guard case .broken = await fake.probe.probe(address) else { Issue.record("want broken"); return }
    }

    @Test func plainTextNames() {
        #expect(plainText("  a \n b\tc  ", max: 40) == "a b c")
        #expect(plainText("bad\u{202E}gnp", max: 40) == "badgnp")
        #expect(plainText("a\u{0}b\u{1B}[31m", max: 40) == "ab[31m")
        #expect(plainText("éééé", max: 2) == "éé")
        #expect(plainText("", max: 40) == "")
    }
}
