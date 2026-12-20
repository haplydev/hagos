import SwiftUI

/// The hubs: switch to one, add, rename and remove.
struct HubsSheet: View {
    @Environment(AppModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var renaming: Hub?
    @State private var newName = ""
    @State private var removing: Hub?
    @State private var notifications: UUID?

    var body: some View {
        NavigationStack {
            List {
                Section {
                    ForEach(model.store.hubs) { hub in
                        HStack {
                            Button {
                                model.select(hub.id)
                                dismiss()
                            } label: {
                                HubRow(hub: hub, selected: hub.id == model.store.selectedID)
                            }
                            .buttonStyle(.plain)
                            // Only a hub with a push key for this app can send alerts.
                            if hub.showsBell {
                                Button {
                                    notifications = hub.id
                                } label: {
                                    Image(systemName: hub.alerts == nil ? "bell" : "bell.fill")
                                        .frame(minWidth: 44, minHeight: 44)
                                }
                                .buttonStyle(.borderless)
                                .accessibilityLabel("Notifications for \(hub.name)")
                            }
                        }
                        .swipeActions {
                            Button("Remove", role: .destructive) { removing = hub }
                            Button("Rename") { newName = hub.name; renaming = hub }
                        }
                        .contextMenu {
                            Button("Rename", systemImage: "pencil") { newName = hub.name; renaming = hub }
                            Button("Remove", systemImage: "trash", role: .destructive) { removing = hub }
                        }
                    }
                } footer: {
                    if model.store.hubs.contains(where: \.showsBell) {
                        Text("Tap a bell to manage notifications for that hub on this device.")
                    }
                }
                Section {
                    NavigationLink {
                        AddHubView(first: false)
                    } label: {
                        Label("Add a hub", systemImage: "plus")
                    }
                } footer: {
                    AppVersion()
                }
            }
            .navigationDestination(item: $notifications) { id in
                NotificationSettings(hubID: id)
            }
            .navigationTitle("Hubs")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .confirmationAction) {
                    Button("Done") { dismiss() }
                }
            }
            .alert("Rename hub", isPresented: Binding(get: { renaming != nil }, set: { if !$0 { renaming = nil } })) {
                TextField("Name", text: $newName)
                Button("Save") {
                    if let hub = renaming { model.rename(hub.id, to: newName) }
                    renaming = nil
                }
                Button("Cancel", role: .cancel) { renaming = nil }
            } message: {
                if let hub = renaming { Text(hub.address.host) }
            }
            .confirmationDialog("Remove \(removing?.name ?? "hub")?", isPresented: Binding(get: { removing != nil }, set: { if !$0 { removing = nil } }), titleVisibility: .visible) {
                Button("Remove", role: .destructive) {
                    if let hub = removing { model.remove(hub.id) }
                    removing = nil
                }
            } message: {
                Text("This removes its sign-in, drafts, history and notification key. If offline, alerts may still arrive until the hub reconnects.")
            }
        }
    }
}

/// The installed app has its own release, independent of each hub's web page.
struct AppVersion: View {
    var body: some View {
        Text("Hagos for iOS \(Self.version(in: Bundle.main.infoDictionary ?? [:]))")
            .textSelection(.enabled)
    }

    static func version(in info: [String: Any]) -> String {
        let version = info["CFBundleShortVersionString"] as? String ?? ""
        let build = info["CFBundleVersion"] as? String ?? ""
        return (version.isEmpty ? "dev" : version) + (build.isEmpty ? "" : " (\(build))")
    }
}

struct HubRow: View {
    let hub: Hub
    let selected: Bool

    var body: some View {
        HStack(spacing: 12) {
            VStack(alignment: .leading, spacing: 2) {
                Text(hub.name).font(.body.weight(.semibold)).lineLimit(1)
                Text(hub.address.host).font(.caption.monospaced()).foregroundStyle(.secondary).lineLimit(1).truncationMode(.middle)
                if hub.pending {
                    Text("Not checked yet: it did not answer when added").font(.caption).foregroundStyle(.orange)
                } else if hub.legacy {
                    Text("Older Hagos: update it for the Hubs button").font(.caption).foregroundStyle(.secondary)
                }
            }
            Spacer()
            if selected {
                Image(systemName: "checkmark").foregroundStyle(.tint).accessibilityLabel("Selected")
            }
        }
        .contentShape(Rectangle())
        .accessibilityElement(children: .combine)
    }
}
