import SwiftUI

/// Add a hub: scan the QR code `hagos phone` prints, or paste its address.
/// The app shows the full address and what the hub said before it adds it.
struct AddHubView: View {
    @Environment(AppModel.self) private var model
    /// No hubs yet: this is the first screen.
    let first: Bool

    @State private var text = ""
    @State private var problem: String?
    @State private var address: HubAddress?
    @State private var result: ProbeResult?
    @State private var name = ""
    @State private var scanning = false
    /// The check whose answer counts; an older one's is dropped.
    @State private var checkID = UUID()

    var body: some View {
        Form {
            if first {
                Section {
                    VStack(alignment: .leading, spacing: 8) {
                        Text("Add a hub").font(.title2.bold())
                        Text("A hub is a Mac or other machine that runs Hagos. On it, run **hagos phone** and scan the QR code it prints, or paste its address.")
                            .foregroundStyle(.secondary)
                    }
                    .padding(.vertical, 4)
                }
            }
            Section {
                TextField("Address", text: $text, prompt: Text(verbatim: "https://mac.tail1234.ts.net:8400").foregroundStyle(.secondary))
                    .keyboardType(.URL)
                    .textContentType(.URL)
                    .textInputAutocapitalization(.never)
                    .autocorrectionDisabled()
                    .submitLabel(.go)
                    .onSubmit { check(text) }
                    .font(.body.monospaced())
                HStack {
                    Button("Scan QR code", systemImage: "qrcode.viewfinder") { scanning = true }
                    Spacer()
                    PasteButton(payloadType: String.self) { strings in
                        guard let s = strings.first else { return }
                        Task { @MainActor in
                            text = s
                            check(s)
                        }
                    }
                    .labelStyle(.titleAndIcon)
                }
                .buttonStyle(.borderless)
            } header: {
                Text("Address")
            } footer: {
                if let problem {
                    Text(problem).foregroundStyle(.red)
                }
                if first { AppVersion() }
            }
            if let address {
                found(address)
            }
            Section {
                Button("Try the demo", systemImage: "play.circle") { model.startDemo() }
            } footer: {
                Text("No hub yet? See Hagos with made-up agents. Nothing leaves this device.")
            }
        }
        .navigationTitle(first ? "" : "Add a hub")
        .navigationBarTitleDisplayMode(.inline)
        .sheet(isPresented: $scanning) {
            ScanSheet { code in
                scanning = false
                text = code
                check(code)
            }
        }
    }

    @ViewBuilder
    private func found(_ address: HubAddress) -> some View {
        Section {
            LabeledContent("Address") {
                Text(address.origin).font(.callout.monospaced()).textSelection(.enabled).multilineTextAlignment(.trailing)
            }
            LabeledContent("Tailnet", value: address.tailnet)
            if let old = model.store.hub(at: address) {
                Text("Already added as \(old.name).")
                Button("Open \(old.name)") { done(select: old.id) }
            } else {
                switch result {
                case nil:
                    HStack {
                        ProgressView()
                        Text("Asking the hub…").foregroundStyle(.secondary).padding(.leading, 6)
                    }
                case .hub?, .legacy?:
                    TextField("Name", text: $name)
                    if result == .legacy {
                        Text("This hub runs an older Hagos. Its page works; update Hagos on it for its own Hubs button.")
                            .font(.footnote).foregroundStyle(.secondary)
                    }
                    Button("Add \(HubStore.name(name, for: address))") {
                        add(address, pending: false, legacy: result == .legacy)
                    }
                    .bold()
                case .unreachable(let why)?:
                    Text(why).foregroundStyle(.secondary)
                    Button("Try again") { check(address.origin) }
                    Button("Save it and try later") { add(address, pending: true, legacy: false) }
                case .denied?, .temporaryFailure?, .broken?:
                    Text(result?.message ?? "").foregroundStyle(.red)
                    Button("Try again") { check(address.origin) }
                }
            }
        } header: {
            Text("Check the address")
        } footer: {
            Text("Add only an address you got from hagos phone on your own machine.")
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
                let r = await HubProbe.live.probe(a)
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
        var info: HubInfo?
        if case .hub(let i)? = result { info = i }
        model.add(address, name: name, pending: pending, legacy: legacy, info: info)
        done(select: nil)
    }

    private func done(select id: UUID?) {
        if let id { model.select(id) }
        model.showHubs = false
    }
}
