import Foundation
import Testing
import UserNotifications
@testable import Hagos

private final class FixtureBundle {}

@MainActor
struct NotificationsTests {
    let address = try! HubAddress.parse("https://work.tail1.ts.net:8400")
    let other = try! HubAddress.parse("https://home.tail2.ts.net:8400")

    @Test func decryptHubAlert() throws {
        let url = try #require(Bundle(for: FixtureBundle.self).url(forResource: "push", withExtension: "json"))
        let data = try Data(contentsOf: url)
        var info = try #require(JSONSerialization.jsonObject(with: data) as? [String: Any])
        let secret = PushSecret(name: "Work", key: Data(repeating: 0, count: 32))
        let message = try #require(PushMessage.open(info) { _ in secret })
        #expect(message.name == "Work")
        #expect(message.content.title == "Privat 🔔")
        #expect(message.content.body == "Ready")
        #expect(message.content.path == "#a/w1%3Ap3%40work")
        #expect(PushMessage.open(info) { _ in nil } == nil)
        info["v"] = 2
        #expect(PushMessage.open(info) { _ in secret } == nil)
        info["v"] = 1
        info["h"] = UUID().uuidString.lowercased()
        #expect(PushMessage.open(info) { _ in secret } == nil)
        info["h"] = message.id
        let encoded = try #require(info["e"] as? String)
        info["e"] = "A" + encoded.dropFirst()
        #expect(PushMessage.open(info) { _ in secret } == nil)
    }

    @Test func foregroundFallbackRequiresGenericText() throws {
        let url = try #require(Bundle(for: FixtureBundle.self).url(forResource: "push", withExtension: "json"))
        let alert = UNMutableNotificationContent()
        alert.userInfo = try #require(JSONSerialization.jsonObject(with: Data(contentsOf: url)) as? [String: Any])
        let id = try #require(alert.userInfo["h"] as? String)
        alert.title = "Hagos"
        alert.body = "Open to see"
        #expect(AppDelegate.foregroundID(alert) { _ in nil } == id)
        alert.body = "Unverified message"
        #expect(AppDelegate.foregroundID(alert) { _ in nil } == nil)
        alert.body = "Open to see"
        alert.subtitle = "Unverified hub"
        #expect(AppDelegate.foregroundID(alert) { _ in nil } == nil)
    }

    @Test func onlyKnownNotificationDestinations() {
        for path in ["#a/w1%3Ap3%40work", "api/plugins/digest/2026-12-10/", "#repeat/abc123"] {
            #expect(Navigation.noticeURL(path, hub: address).absoluteString == address.origin + "/" + path)
        }
        for path in ["//other.example", "https://outside.net/", "api/start", "#a/", "#a/p/q", "#a/%ZZ",
                     "api/plugins/a/../start", "api/plugins/a/%2e%2E", "api/plugins/a%2Fb/test",
                     "api/plugins/a/%255C", "api/plugins/a/q?x=1", "#a/a%23b"] {
            #expect(Navigation.noticeURL(path, hub: address) == address.root)
        }
    }

    @Test func pauseThroughRestartAndOfflineRemoval() {
        let suite = "hagos-tests-\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }
        let store = HubStore(defaults: defaults)
        let work = store.add(address, name: "Work")
        let home = store.add(other, name: "Home")
        var settings = AlertSettings()
        settings.paused = .distantFuture
        settings.events = [.blocked]
        store.setAlerts(work.id, settings)
        store.setAlerts(home.id, AlertSettings())
        let again = HubStore(defaults: defaults)
        #expect(again.hub(work.id)?.alerts == settings)
        #expect(again.hub(home.id)?.alerts?.paused == nil)
        again.remove(work.id)
        let replacement = again.add(address, name: "Work")
        #expect(replacement.alerts == nil)
        again.setAlerts(replacement.id, AlertSettings())
        let reloaded = HubStore(defaults: defaults)
        #expect(reloaded.retired == [settings.id: address])
        #expect(reloaded.hub(replacement.id)?.alerts?.id != settings.id)
        reloaded.removedRegistration(settings.id)
        #expect(HubStore(defaults: defaults).retired.isEmpty)
    }

    @Test func twoOriginsOfOneHubKeepTheFirstBell() throws {
        let suite = "hagos-tests-\(UUID().uuidString)"
        let defaults = UserDefaults(suiteName: suite)!
        defer { defaults.removePersistentDomain(forName: suite) }
        let store = HubStore(defaults: defaults)
        let first = store.add(address, name: "Work")
        let second = store.add(other, name: "Alias")
        let settings = AlertSettings(apnsHubID: "work")
        store.setAlerts(first.id, settings)
        let restored = HubStore(defaults: defaults)
        try restored.checkNotificationHub("work", for: first.id)
        try restored.checkNotificationHub("home", for: second.id)
        #expect(throws: PushClient.Problem.self) { try restored.checkNotificationHub("work", for: second.id) }
        #expect(throws: PushClient.Problem.self) { try restored.checkNotificationHub("changed", for: first.id) }
        #expect(restored.hub(first.id)?.alerts == settings)
        restored.setAlerts(first.id, nil)
        try restored.checkNotificationHub("work", for: second.id)
    }

    @Test func retryPendingChangesAfterTemporaryProbeFailures() async throws {
        for status in [401, 403, 408, 429, 500, 503, 302, 400] {
            let probe = HubProbe { request in
                let response = HTTPURLResponse(url: request.url!, statusCode: status, httpVersion: nil, headerFields: nil)!
                return (Data(), response)
            }
            let client = PushClient(probe: probe, env: "production", bundleID: "dev.hagos.ios")
            do {
                _ = try await client.check(address)
                Issue.record("Accepted a failed hub probe")
            } catch let error as PushClient.Problem {
                #expect(error.retryable == (status != 302 && status != 400))
            }
        }
    }

    @Test func certificateErrorsStopAutomaticRetries() async throws {
        let probe = HubProbe { _ in throw URLError(.serverCertificateUntrusted) }
        let client = PushClient(probe: probe, env: "production", bundleID: "dev.hagos.ios")
        do {
            _ = try await client.check(address)
            Issue.record("Accepted an untrusted hub certificate")
        } catch let error as PushClient.Problem {
            #expect(!error.retryable)
        }
        do {
            try await client.remove("phone", at: address)
            Issue.record("Accepted an untrusted certificate during removal")
        } catch let error as PushClient.Problem {
            #expect(!error.retryable)
        }
    }

    @Test func configurationAndRegistrationErrorsDiffer() async throws {
        for status in [302, 409, 422, 500] {
            let probe = HubProbe { request in
                let response = HTTPURLResponse(url: request.url!, statusCode: status, httpVersion: nil, headerFields: nil)!
                return (Data(), response)
            }
            let client = PushClient(probe: probe, env: "production", bundleID: "dev.hagos.ios")
            do {
                try await client.register(AlertSettings(), token: "fa21", secret: .create(name: "Work"), at: address)
                Issue.record("Accepted a failed registration")
            } catch let error as PushClient.Problem {
                #expect(error.message.contains("production") == (status == 422))
                #expect(error.message.contains("Registration changed") == (status == 409))
                #expect(error.retryable == (status == 500))
            }
        }
    }

    @Test func morningIsNextLocalEight() throws {
        var calendar = Calendar(identifier: .gregorian)
        calendar.timeZone = try #require(TimeZone(identifier: "Europe/Oslo"))
        let start = try #require(calendar.date(from: DateComponents(year: 2026, month: 3, day: 28, hour: 8)))
        #expect(AlertSettings.morning(after: start.addingTimeInterval(-1), calendar: calendar) == start)
        #expect(AlertSettings.morning(after: start, calendar: calendar) == start.addingTimeInterval(23 * 3600))
    }

    @Test func registerWithMatchedHub() async throws {
        let hub = address
        let probe = HubProbe { request in
            let url = try #require(request.url)
            #expect(url.host == hub.host)
            let response = HTTPURLResponse(url: url, statusCode: 200, httpVersion: nil,
                                           headerFields: ["Content-Type": "application/json"])!
            if url.path == "/api/hub" {
                return (Data(#"{"app":"hagos","features":["apns-v1"],"apns":{"sandbox":"dev.hagos.ios"},"apnsHubID":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}"#.utf8), response)
            }
            #expect(url.path == "/api/push/apns")
            #expect(request.httpMethod == "POST")
            #expect(!request.httpShouldHandleCookies)
            let body = try #require(request.httpBody)
            let obj = try #require(JSONSerialization.jsonObject(with: body) as? [String: Any])
            #expect(obj["events"] as? [String] == ["blocked", "review"])
            #expect(obj["token"] as? String == "fa21")
            #expect(obj["key"] as? String == String(repeating: "A", count: 43))
            #expect(obj["paused"] as? String == "1970-01-01T01:00:00Z")
            return (Data(#"{"ok":true}"#.utf8), response)
        }
        let client = PushClient(probe: probe, env: "sandbox", bundleID: "dev.hagos.ios")
        let identity = try await client.check(address)
        #expect(identity == String(repeating: "a", count: 64))
        let settings = AlertSettings(revision: 2, events: [.blocked, .review], paused: Date(timeIntervalSince1970: 3600))
        try await client.register(settings, token: "fa21", secret: PushSecret(name: "Work", key: Data(repeating: 0, count: 32)), at: address)
        let otherBuild = PushClient(probe: probe, env: "production", bundleID: "dev.hagos.ios")
        await #expect(throws: PushClient.Problem.self) { try await otherBuild.check(address) }
    }

    @Test func canSendNeedsKeyForThisBuild() {
        let id = String(repeating: "a", count: 64)
        let info = HubInfo(name: "Work", version: "1", features: ["apns-v1"], apns: ["production": "dev.hagos.ios"], apnsHubID: id)
        let client = PushClient(env: "production", bundleID: "dev.hagos.ios")
        #expect(client.canSend(info))
        // A hub of someone outside the team: no key at all.
        #expect(!client.canSend(HubInfo(name: "Work", version: "1", features: [])))
        // A key for another app, or for the other environment.
        #expect(!PushClient(env: "production", bundleID: "com.example.hagos").canSend(info))
        #expect(!PushClient(env: "sandbox", bundleID: "dev.hagos.ios").canSend(info))
        // A build without the push entitlement.
        #expect(!PushClient(env: "", bundleID: "dev.hagos.ios").canSend(info))
        var bad = info
        bad.apnsHubID = "not hex"
        #expect(!client.canSend(bad))
        bad.apnsHubID = nil
        #expect(!client.canSend(bad))
        bad = info
        bad.features = []
        #expect(!client.canSend(bad))
    }
}
