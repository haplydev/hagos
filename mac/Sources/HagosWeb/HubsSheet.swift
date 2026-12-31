import SwiftUI

/// The hubs: switch to one, add, rename and remove.
struct HubsSheet: View {
    @Environment(HubsModel.self) private var model
    @Environment(\.dismiss) private var dismiss
    @State private var adding = false
    @State private var renaming: Hub?
    @State private var newName = ""
    @State private var removing: Hub?

    var body: some View {
        VStack(spacing: 0) {
            if adding {
                AddHubView(first: false) { dismiss() }
            } else {
                list
            }
            Divider()
            HStack {
                if adding {
                    Button("Back") { adding = false }
                } else {
                    Button("Add a hub", systemImage: "plus") { adding = true }
                }
                Spacer()
                Button("Done") { dismiss() }.keyboardShortcut(.cancelAction)
            }
            .padding(14)
        }
        .frame(width: 500, height: 420)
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
        .confirmationDialog("Remove \(removing?.name ?? "hub")?", isPresented: Binding(get: { removing != nil }, set: { if !$0 { removing = nil } })) {
            Button("Remove", role: .destructive) {
                if let hub = removing { model.remove(hub.id) }
                removing = nil
                // The window has Add a hub when none is left.
                if model.store.hubs.isEmpty { dismiss() }
            }
        } message: {
            Text("This removes its sign-in, drafts and history from this Mac.")
        }
    }

    private var list: some View {
        Form {
            Section("Hubs") {
                ForEach(model.store.hubs) { hub in
                    HStack {
                        Button {
                            model.select(hub.id)
                            dismiss()
                        } label: {
                            HubRow(hub: hub, selected: hub.id == model.store.selectedID)
                        }
                        .buttonStyle(.plain)
                        Menu("More for \(hub.name)", systemImage: "ellipsis") {
                            Button("Rename…") { newName = hub.name; renaming = hub }
                            Button("Remove…", role: .destructive) { removing = hub }
                        }
                        .labelStyle(.iconOnly)
                        .menuStyle(.borderlessButton)
                        .menuIndicator(.hidden)
                        .fixedSize()
                    }
                }
            }
        }
        .formStyle(.grouped)
    }
}

private struct HubRow: View {
    let hub: Hub
    let selected: Bool

    var body: some View {
        HStack(spacing: 12) {
            VStack(alignment: .leading, spacing: 2) {
                Text(hub.name).fontWeight(.semibold).lineLimit(1)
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

/// Add a hub: paste the address `hagos phone` prints. The app shows the
/// full address and what the hub said before it adds it.
struct AddHubView: View {
    @Environment(HubsModel.self) private var model
    /// No hubs yet: this is the first screen.
    let first: Bool
    /// A hub was added or picked.
    let done: () -> Void

    @State private var text = ""
    @State private var problem: String?
    @State private var address: HubAddress?
    @State private var result: ProbeResult?
    @State private var name = ""
    /// The check whose answer counts; an older one's is dropped.
    @State private var checkID = UUID()
    @FocusState private var typing: Bool

    var body: some View {
        Form {
            Section {
                VStack(alignment: .leading, spacing: 6) {
                    Text("Add a hub").font(first ? .title.bold() : .headline)
                    Text("A hub is a Mac or other machine that runs Hagos, also this one. On it, run **hagos phone** and paste the address it prints. Tailscale must be on here too.")
                        .foregroundStyle(.secondary)
                }
                .padding(.vertical, 4)
            }
            Section {
                HStack {
                    TextField("Address", text: $text, prompt: Text(verbatim: "https://mac.tail1234.ts.net:8400"))
                        .labelsHidden()
                        .font(.body.monospaced())
                        .autocorrectionDisabled()
                        .focused($typing)
                        .onSubmit { check(text) }
                    Button("Check") { check(text) }
                        .disabled(text.isEmpty)
                }
            } header: {
                Text("Address")
            } footer: {
                if let problem {
                    Text(problem).foregroundStyle(.red)
                }
            }
            if let address {
                found(address)
            }
        }
        .formStyle(.grouped)
        .scrollContentBackground(first ? .hidden : .automatic)
        .onAppear { typing = true }
    }

    @ViewBuilder
    private func found(_ address: HubAddress) -> some View {
        Section {
            LabeledContent("Address") {
                Text(address.origin).font(.callout.monospaced()).textSelection(.enabled)
            }
            LabeledContent("Tailnet", value: address.tailnet)
            if let old = model.store.hub(at: address) {
                LabeledContent("Already added as \(old.name).") {
                    Button("Open \(old.name)") {
                        model.select(old.id)
                        done()
                    }
                }
            } else {
                answer(address)
            }
        } header: {
            Text("Check the address")
        } footer: {
            Text("Add only an address you got from hagos phone on your own machine.").foregroundStyle(.secondary)
        }
    }

    @ViewBuilder
    private func answer(_ address: HubAddress) -> some View {
        switch result {
        case nil:
            HStack(spacing: 8) {
                ProgressView().controlSize(.small)
                Text("Asking the hub…").foregroundStyle(.secondary)
            }
        case .hub?, .legacy?:
            TextField("Name", text: $name)
            if result == .legacy {
                Text("This hub runs an older Hagos. Its page works; update Hagos on it for its own Hubs button.")
                    .foregroundStyle(.secondary)
            }
            Button("Add \(HubStore.name(name, for: address))") { add(address, pending: false, legacy: result == .legacy) }
                .buttonStyle(.borderedProminent)
        case .unreachable(let why)?:
            Text(why).foregroundStyle(.secondary)
            HStack {
                Button("Try again") { check(address.origin) }
                Button("Save it and try later") { add(address, pending: true, legacy: false) }
            }
        case .denied?, .temporaryFailure?, .broken?:
            Text(result?.message ?? "").foregroundStyle(.red)
            Button("Try again") { check(address.origin) }
        }
    }

    /// Reads the address and asks the hub who it is.
    private func check(_ input: String) {
        let id = UUID()
        checkID = id
        result = nil
        do {
            let a = try HubAddress.parse(input)
            problem = nil
            address = a
            name = a.machine
            if model.store.hub(at: a) != nil { return }
            Task {
                let r = await model.ask(a)
                guard checkID == id else { return }
                result = r
                if case .hub(let info) = r, !info.name.isEmpty { name = info.name }
            }
        } catch {
            problem = error.message
            address = nil
        }
    }

    private func add(_ address: HubAddress, pending: Bool, legacy: Bool) {
        model.add(address, name: name, pending: pending, legacy: legacy)
        done()
    }
}
