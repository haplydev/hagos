import SwiftUI

struct NotificationSettings: View {
    @Environment(AppModel.self) private var model
    @Environment(\.openURL) private var openURL
    let hubID: UUID
    private var notifications: Notifications { model.notifications }

    var body: some View {
        Form {
            if let hub = model.store.hub(hubID) {
                Section {
                    Text(hub.name).font(.headline)
                    Text(hub.address.origin).font(.footnote.monospaced()).textSelection(.enabled)
                } footer: {
                    Text("Only turn this on for a trusted hub. It will receive this device’s push token and a key for encrypting alerts.")
                }
                if notifications.denied {
                    Section {
                        Text("Notifications are off for Hagos on this device.")
                        Button("Open Settings") {
                            if let url = URL(string: UIApplication.openNotificationSettingsURLString) { openURL(url) }
                        }
                    }
                }
                if let settings = hub.alerts {
                    controls(hub, settings)
                } else if !notifications.denied {
                    Section {
                        Button {
                            Task { await notifications.enable(hub) }
                        } label: {
                            if notifications.enabling.contains(hub.id) { ProgressView() }
                            else { Label("Turn on notifications", systemImage: "bell") }
                        }
                        .disabled(notifications.enabling.contains(hub.id))
                    } footer: {
                        Text("If you also use the Home Screen web app, pause its bell to avoid duplicate alerts.")
                    }
                }
                if let error = notifications.errors[hub.address] ?? (hub.alerts == nil ? nil : notifications.registrationError) {
                    Section {
                        Text(error).foregroundStyle(.secondary)
                        if hub.alerts != nil || model.store.retired.values.contains(hub.address) {
                            Button("Retry") { notifications.retry(hub.address) }
                        }
                    }
                } else if model.store.retired.values.contains(hub.address) {
                    Text("Waiting for the hub to stop sending. Generic alerts may still arrive until it reconnects.")
                }
            }
        }
        .navigationTitle("Notifications")
        .navigationBarTitleDisplayMode(.inline)
    }

    @ViewBuilder private func controls(_ hub: Hub, _ settings: AlertSettings) -> some View {
        Section {
            TimelineView(.periodic(from: .now, by: 30)) { context in
                let paused = (settings.paused ?? .distantPast) > context.date
                VStack(alignment: .leading, spacing: 12) {
                    Label(settings.status(at: context.date), systemImage: paused ? "bell.slash" : "bell")
                    if paused {
                        Button("Resume now") { pause(hub, until: nil) }
                    } else {
                        Menu("Pause notifications") {
                            Button("For 1 hour") { pause(hub, until: .now.addingTimeInterval(3600)) }
                            Button("Until 08:00") { pause(hub, until: AlertSettings.morning(after: .now)) }
                            Button("Until I resume") { pause(hub, until: .distantFuture) }
                        }
                    }
                }
                .buttonStyle(.borderless)
            }
        } footer: {
            if settings.pending { Text("The hub keeps using the previous settings until it confirms the change.") }
        }
        Section("Notify me about") {
            ForEach(AlertEvent.allCases, id: \.self) { event in
                Toggle(event.label, isOn: Binding(get: { settings.events.contains(event) }, set: { enabled in
                    guard let current = model.store.hub(hubID), var next = current.alerts else { return }
                    if enabled { next.events.insert(event) } else { next.events.remove(event) }
                    notifications.update(current, next)
                }))
            }
        }
        Section {
            Button("Turn off notifications", role: .destructive) { notifications.disable(hub) }
        } footer: {
            Text("Turning off removes this hub’s notification key. Pausing keeps your event choices.")
        }
    }

    private func pause(_ hub: Hub, until: Date?) {
        guard let current = model.store.hub(hub.id), var next = current.alerts else { return }
        next.paused = until
        notifications.update(current, next)
    }
}
