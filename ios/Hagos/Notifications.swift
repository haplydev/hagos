import Observation
import UIKit
import UserNotifications

/// Settings are local first. Serialize writes per origin, including removal
/// and re-add. A late response can acknowledge only its exact revision.
@Observable
final class Notifications {
    let store: HubStore
    let client: PushClient
    private(set) var denied = false
    private(set) var errors: [HubAddress: String] = [:]
    private(set) var enabling: Set<UUID> = []
    private(set) var registrationError: String?
    private var token: String?
    private var running: Set<HubAddress> = []
    private var changed: Set<HubAddress> = []
    @ObservationIgnored private var retries: [HubAddress: Task<Void, Never>] = [:]
    private var delays: [HubAddress: Int] = [:]
    @ObservationIgnored private var registrationTimeout: Task<Void, Never>?

    init(store: HubStore, client: PushClient = PushClient()) {
        self.store = store
        self.client = client
    }

    func refresh() async {
        for address in Set(store.retired.values) { sync(address) }
        let permission = await UNUserNotificationCenter.current().notificationSettings().authorizationStatus
        denied = permission == .denied
        guard !denied, store.hubs.contains(where: { $0.alerts != nil }) else { return }
        if token == nil {
            requestToken()
        } else {
            for hub in store.hubs where hub.alerts?.pending == true { sync(hub.address) }
        }
    }

    func enable(_ hub: Hub) async {
        guard enabling.insert(hub.id).inserted else { return }
        defer { enabling.remove(hub.id) }
        errors[hub.address] = nil
        do {
            let identity = try await client.check(hub.address)
            guard !Task.isCancelled, store.hub(hub.id) != nil else { return }
            try store.checkNotificationHub(identity, for: hub.id)
            let allowed = try await UNUserNotificationCenter.current().requestAuthorization(options: [.alert, .sound])
            denied = !allowed
            guard allowed, let current = store.hub(hub.id), current.alerts == nil else { return }
            // Another opt-in may have finished during the permission dialog.
            try store.checkNotificationHub(identity, for: hub.id)
            let settings = AlertSettings(apnsHubID: identity)
            guard PushSecret.create(name: current.name).save(settings.id) else {
                throw PushClient.Problem("Couldn’t save the notification key. Check this build’s Keychain access and retry.")
            }
            update(current, settings)
            if token == nil { requestToken() }
        } catch {
            errors[hub.address] = error.localizedDescription
        }
    }

    private func requestToken() {
        registrationError = nil
        UIApplication.shared.registerForRemoteNotifications()
        registrationTimeout?.cancel()
        registrationTimeout = Task { [weak self] in
            try? await Task.sleep(for: .seconds(20))
            if !Task.isCancelled, self?.token == nil { self?.registrationFailed() }
        }
    }

    func registrationFailed() {
        registrationTimeout?.cancel()
        registrationError = "Couldn’t register with Apple. Check your connection and the app’s push entitlement, then retry."
    }

    func registered(_ data: Data) {
        registrationTimeout?.cancel()
        registrationError = nil
        let value = data.map { String(format: "%02x", $0) }.joined()
        guard !value.isEmpty else { registrationFailed(); return }
        // A cold launch revalidates even a suspended token. Never persist
        // Apple's device token. Returning to the foreground only retries
        // settings that have not yet reached their hub.
        let rotated = token != value
        token = value
        for hub in store.hubs {
            guard let settings = hub.alerts else { continue }
            if rotated { update(hub, settings) } else if settings.pending { sync(hub.address) }
        }
    }

    func update(_ hub: Hub, _ settings: AlertSettings) {
        guard let current = store.hub(hub.id), current.alerts == hub.alerts,
              current.alerts == nil || settings.id == current.alerts?.id else { return }
        var next = settings
        next.revision += 1
        next.pending = true
        store.setAlerts(hub.id, next)
        sync(hub.address)
    }

    func disable(_ hub: Hub) {
        guard let old = store.hub(hub.id)?.alerts else { return }
        store.setAlerts(hub.id, nil)
        _ = PushSecret.remove(old.id)
        Task {
            let center = UNUserNotificationCenter.current()
            let alerts = await center.deliveredNotifications()
            center.removeDeliveredNotifications(withIdentifiers: alerts.compactMap {
                $0.request.content.userInfo["h"] as? String == old.id ? $0.request.identifier : nil
            })
        }
        sync(hub.address)
    }

    func retry(_ address: HubAddress) {
        if token == nil, store.hub(at: address)?.alerts != nil { requestToken() }
        sync(address)
    }

    private func sync(_ address: HubAddress) {
        retries.removeValue(forKey: address)?.cancel()
        errors[address] = nil
        guard running.insert(address).inserted else {
            changed.insert(address)
            return
        }
        Task { [self] in
            defer { running.remove(address) }
            repeat {
                changed.remove(address)
                do {
                    try await send(address)
                    delays[address] = nil
                    errors[address] = nil
                } catch {
                    if changed.contains(address) { continue }
                    errors[address] = error.localizedDescription
                    if let problem = error as? PushClient.Problem, !problem.retryable { return }
                    let delay = min(300, (delays[address] ?? 5) * 2)
                    delays[address] = delay
                    retries[address] = Task { [weak controller = self] in
                        try? await Task.sleep(for: .seconds(delay))
                        if !Task.isCancelled { controller?.sync(address) }
                    }
                }
            } while changed.contains(address)
        }
    }

    private func send(_ address: HubAddress) async throws {
        for (id, origin) in store.retired where origin == address {
            guard PushSecret.remove(id) else { throw PushClient.Problem("Couldn’t remove the notification key. Retry after unlocking.") }
            try await client.remove(id, at: address)
            store.removedRegistration(id)
        }
        guard let token, let hub = store.hub(at: address), var settings = hub.alerts else { return }
        let identity = try await client.check(address)
        guard store.hub(hub.id)?.alerts == settings, token == self.token else { return }
        try store.checkNotificationHub(identity, for: hub.id)
        if settings.apnsHubID == nil {
            settings.apnsHubID = identity
            store.setAlerts(hub.id, settings)
        }
        guard var secret = PushSecret.read(settings.id) else {
            throw PushClient.Problem("The notification key is missing. Turn notifications off and on again.")
        }
        if secret.name != hub.name {
            secret.name = hub.name
            guard secret.save(settings.id) else { throw PushClient.Problem("Couldn’t update the hub name in Keychain.") }
        }
        try await client.register(settings, token: token, secret: secret, at: address)
        if store.hub(hub.id)?.alerts == settings, settings.pending {
            settings.pending = false
            store.setAlerts(hub.id, settings)
        }
    }
}

/// Install the notification delegate before launch completes, including
/// when an alert tap launched the app.
final class AppDelegate: NSObject, UIApplicationDelegate, UNUserNotificationCenterDelegate {
    let model = AppModel(store: HubStore(publish: ShareHub.save))

    func application(_ application: UIApplication, didFinishLaunchingWithOptions options: [UIApplication.LaunchOptionsKey: Any]? = nil) -> Bool {
        UNUserNotificationCenter.current().delegate = self
        return true
    }

    func application(_ application: UIApplication, didRegisterForRemoteNotificationsWithDeviceToken deviceToken: Data) {
        model.notifications.registered(deviceToken)
    }

    func application(_ application: UIApplication, didFailToRegisterForRemoteNotificationsWithError error: Error) {
        model.notifications.registrationFailed()
    }

    /// The service extension leaves the generic alert intact when it
    /// cannot read the key. Never present arbitrary unverified text.
    nonisolated static func foregroundID(_ content: UNNotificationContent,
                                         read: (String) -> PushSecret? = PushSecret.read) -> String? {
        let info = content.userInfo
        if let message = PushMessage.open(info, read: read) { return message.id }
        guard content.title == "Hagos", content.body == "Open to see",
              content.subtitle.isEmpty, content.attachments.isEmpty,
              info["v"] as? Int == 1, info["e"] is String, let id = info["h"] as? String else { return nil }
        return id
    }

    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter, willPresent notification: UNNotification) async -> UNNotificationPresentationOptions {
        guard let id = Self.foregroundID(notification.request.content) else { return [] }
        let active = await MainActor.run { model.store.hubs.contains { $0.alerts?.id == id } }
        return active ? [.banner, .sound, .list] : []
    }

    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter, didReceive response: UNNotificationResponse) async {
        guard response.actionIdentifier == UNNotificationDefaultActionIdentifier else { return }
        let message = PushMessage.open(response.notification.request.content.userInfo)
        await model.openNotification(message)
    }
}
