import Foundation
import Testing
#if os(iOS)
@testable import Hagos
#else
@testable import HagosWeb
#endif

struct BridgeTests {
    let hub = try! HubAddress.parse("https://mac.tail1234.ts.net:8400")
    let app = URL(string: "https://mac.tail1234.ts.net:8400/")!

    @Test func parses() throws {
        #expect(try Bridge.parse(["type": "hello", "version": 1, "features": ["visibility", "switcher", 3, ""]])
            == .hello(version: 1, features: ["visibility", "switcher"]))
        #expect(try Bridge.parse(["type": "switcher"]) == .switcher)
        #expect(try Bridge.parse(["type": "haptic", "extra": true]) == .haptic(.impact))
    }

    @Test(arguments: [("selection", Bridge.Haptic.selection), ("impact", .impact), ("success", .success), ("error", .error)])
    func hapticKinds(kind: String, haptic: Bridge.Haptic) throws {
        #expect(try Bridge.parse(["type": "haptic", "kind": kind]) == .haptic(haptic))
    }

    /// A newer page may send a kind this app does not know.
    @Test func otherHapticsAreTheLightTick() throws {
        let kinds: [Any] = ["warning", "", "Success", 2, NSNull(), ["success"]]

        for kind in kinds {
            #expect(try Bridge.parse(["type": "haptic", "kind": kind]) == .haptic(.impact), "\(kind)")
        }
    }

    @Test func refuses() {
        #expect(throws: Bridge.Refusal.malformed) { try Bridge.parse("hello") }
        #expect(throws: Bridge.Refusal.malformed) { try Bridge.parse(["kind": "hello"]) }
        #expect(throws: Bridge.Refusal.malformed) { try Bridge.parse(["type": "hello"]) }
        #expect(throws: Bridge.Refusal.malformed) { try Bridge.parse(["type": "hello", "version": "1"]) }
        #expect(throws: Bridge.Refusal.malformed) { try Bridge.parse(["type": "hello", "version": 0]) }
        #expect(throws: Bridge.Refusal.malformed) {
            try Bridge.parse(["type": "hello", "version": 1, "features": Array(repeating: "x", count: 33)])
        }
        #expect(throws: Bridge.Refusal.unknown("fetch")) { try Bridge.parse(["type": "fetch", "url": "file:///etc/passwd"]) }
        #expect(throws: Bridge.Refusal.unknown("count")) { try Bridge.parse(["type": "count", "needs": 2]) }
        #expect(throws: Bridge.Refusal.tooBig) { try Bridge.parse(["type": "haptic", "pad": String(repeating: "x", count: 5000)]) }
    }

    @Test func onlyTheAppPage() {
        func allowed(scheme: String = "https", host: String = "mac.tail1234.ts.net", port: Int = 8400,
                     main: Bool = true, url: String? = "https://mac.tail1234.ts.net:8400/") -> Bool {
            Bridge.allowed(scheme: scheme, host: host, port: port, isMainFrame: main,
                           url: url.flatMap(URL.init(string:)), hub: hub, appPageCommitted: true)
        }
        #expect(allowed())
        #expect(allowed(url: "https://mac.tail1234.ts.net:8400/#a/w1%3Ap1"))
        #expect(!allowed(url: "https://mac.tail1234.ts.net:8400/index.html"))
        #expect(!allowed(url: "https://mac.tail1234.ts.net:8400//"))
        #expect(!allowed(url: "https://mac.tail1234.ts.net:8400/%2F"))
        #expect(allowed(host: "MAC.tail1234.ts.net"))
        #expect(!allowed(main: false))
        #expect(!allowed(scheme: "http"))
        #expect(!allowed(port: 8401))
        #expect(!allowed(port: 0))
        #expect(!allowed(host: "other.tail1234.ts.net"))
        #expect(!allowed(url: nil))
        // Plugins share the origin, not the bridge.
        #expect(!allowed(url: "https://mac.tail1234.ts.net:8400/api/plugins/digest/"))
        #expect(!allowed(url: "https://other.tail1234.ts.net:8400/"))
        // A hub on the scheme's own port: WebKit says 0.
        let plain = try! HubAddress.parse("https://mac.tail1234.ts.net")
        #expect(Bridge.allowed(scheme: "https", host: "mac.tail1234.ts.net", port: 0, isMainFrame: true,
                               url: URL(string: "https://mac.tail1234.ts.net/"), hub: plain, appPageCommitted: true))
    }

    @Test func notificationDestinationsMustCommitTheRootForBridgeAccess() {
        let plugin = Navigation.noticeURL("api/plugins/digest/today/", hub: hub)
        let agent = Navigation.noticeURL("#a/w1%3Ap1", hub: hub)
        func allowed(_ committed: URL?, _ sender: URL) -> Bool {
            Bridge.allowed(scheme: "https", host: hub.host, port: hub.port, isMainFrame: true, url: sender,
                           hub: hub, appPageCommitted: Bridge.isAppPage(committed, hub: hub))
        }
        #expect(!allowed(nil, app))
        #expect(!allowed(plugin, plugin))
        #expect(!allowed(plugin, app))
        #expect(!allowed(app, plugin))
        #expect(allowed(agent, agent))
    }
}

struct NavigationTests {
    let hub = try! HubAddress.parse("https://mac.tail1234.ts.net:8400")

    func decide(_ s: String, main: Bool = true, newWindow: Bool = false, tapped: Bool = true) -> Navigation {
        Navigation.decide(URL(string: s), hub: hub, mainFrame: main, newWindow: newWindow, tapped: tapped)
    }

    @Test func staysOnTheHub() {
        #expect(decide("https://mac.tail1234.ts.net:8400/") == .allow)
        #expect(decide("https://mac.tail1234.ts.net:8400/api/plugins/digest/", tapped: false) == .allow)
        #expect(decide("https://mac.tail1234.ts.net:8400/api/plugins/digest/", newWindow: true)
            == .loadHere(URL(string: "https://mac.tail1234.ts.net:8400/api/plugins/digest/")!))
        #expect(decide("about:blank", main: false) == .allow)
    }

    /// Plugin pages have the same origin, and must not hear you.
    @Test func onlyTheCallPageListens() {
        func isCall(_ s: String) -> Bool { Navigation.isCallPage(URL(string: s), hub: hub) }
        #expect(isCall("https://mac.tail1234.ts.net:8400/call.html"))
        #expect(!isCall("https://mac.tail1234.ts.net:8400/"))
        #expect(!isCall("https://mac.tail1234.ts.net:8400/api/plugins/digest/call.html"))
        #expect(!isCall("https://mac.tail1234.ts.net:8400/%63all.html"))
        #expect(!isCall("https://evil.example/call.html"))
        #expect(!Navigation.isCallPage(nil, hub: hub))

        func listens(committed: Bool = true, host: String = "mac.tail1234.ts.net", port: Int = 8400, main: Bool = true) -> Bool {
            Navigation.mayListen(committed: committed, origin: ("https", host, port), isMainFrame: main, hub: hub)
        }
        #expect(listens())
        #expect(!listens(committed: false))
        #expect(!listens(host: "evil.example"))
        #expect(!listens(port: 443))
        #expect(!listens(main: false))
    }

    @Test func otherSitesOutside() {
        let pr = URL(string: "https://github.com/me/app/pull/5")!
        #expect(decide(pr.absoluteString) == .openOutside(pr))
        #expect(decide(pr.absoluteString, newWindow: true) == .openOutside(pr))
        #expect(decide("http://mac.tail1234.ts.net:8400/") == .openOutside(URL(string: "http://mac.tail1234.ts.net:8400/")!))
        #expect(decide("https://mac.tail1234.ts.net:3000/") == .openOutside(URL(string: "https://mac.tail1234.ts.net:3000/")!))
    }

    @Test func stops() {
        // Not tapped: a redirect, or a page that goes away by itself.
        #expect(decide("https://evil.example/", tapped: false) == .cancel)
        #expect(decide("https://evil.example/", newWindow: true, tapped: false) == .cancel)
        // A frame of another site.
        #expect(decide("https://evil.example/", main: false) == .cancel)
        #expect(decide("javascript:alert(1)") == .cancel)
        #expect(decide("file:///etc/passwd") == .cancel)
        #expect(decide("tel:123") == .cancel)
        #expect(decide("data:text/html,hi") == .cancel)
        #expect(decide("about:blank") == .cancel)
        #expect(decide("https://me:pw@github.com/") == .cancel)
        #expect(Navigation.decide(nil, hub: hub, mainFrame: true, newWindow: false, tapped: true) == .cancel)
    }
}
