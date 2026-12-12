import SafariServices
import SwiftUI

/// Add when there are no hubs; else the selected hub's page.
struct RootView: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        @Bindable var model = model
        Group {
            if let hub = model.store.selected {
                HubScreen(hub: hub, page: model.page(for: hub))
                    .id(hub.id)
            } else {
                NavigationStack {
                    AddHubView(first: true)
                }
            }
        }
        .sheet(isPresented: $model.showHubs) {
            HubsSheet()
        }
        .sheet(item: $model.safari) { link in
            SafariView(url: link.url).ignoresSafeArea()
        }
        .onReceive(NotificationCenter.default.publisher(for: UIApplication.didReceiveMemoryWarningNotification)) { _ in
            model.releaseHidden()
        }
        .task { await model.cleanup() }
    }
}

/// A hub's page. When the page has no Hubs button of its own (an older
/// hub, a plugin page, while it loads or failed) a bar above it has one.
struct HubScreen: View {
    @Environment(AppModel.self) private var model
    let hub: Hub
    let page: HubPage

    var body: some View {
        let bar = !(page.phase == .ready && page.hasSwitcher)
        VStack(spacing: 0) {
            if bar {
                HubBar(hub: hub, page: page)
            }
            ZStack {
                HubWebContainer(page: page)
                switch page.phase {
                case .checking, .loading:
                    ProgressView {
                        Text(page.phase == .checking ? "Reaching \(hub.name)…" : "Loading…")
                    }
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
                    .background(.background)
                case .failed(let result):
                    HubProblem(hub: hub, result: result) { page.start() }
                        .background(.background)
                case .ready:
                    EmptyView()
                }
            }
            .ignoresSafeArea(.all, edges: bar ? [.bottom, .horizontal] : .all)
        }
    }
}

/// The native bar: the hub's name and address, Home on a plugin page,
/// reload, and Hubs.
struct HubBar: View {
    @Environment(AppModel.self) private var model
    let hub: Hub
    let page: HubPage

    var body: some View {
        HStack(spacing: 12) {
            VStack(alignment: .leading, spacing: 1) {
                Text(hub.name).font(.headline).lineLimit(1)
                Text(hub.address.host).font(.caption).foregroundStyle(.secondary).lineLimit(1).truncationMode(.middle)
            }
            Spacer(minLength: 8)
            if page.phase == .ready && !page.onAppPage {
                Button("Home", systemImage: "house") { page.goHome() }
                    .labelStyle(.iconOnly)
            }
            if page.phase == .ready {
                Button("Reload", systemImage: "arrow.clockwise") { page.reload() }
                    .labelStyle(.iconOnly)
            }
            Button("Hubs") { model.showHubs = true }
                .buttonStyle(.bordered)
        }
        .padding(.horizontal, 16)
        .padding(.vertical, 6)
        .background(.bar)
    }
}

/// Why a hub's page is not shown, and what to do.
struct HubProblem: View {
    @Environment(AppModel.self) private var model
    let hub: Hub
    let result: ProbeResult
    let retry: () -> Void

    var body: some View {
        VStack(spacing: 16) {
            Image(systemName: icon).font(.largeTitle).foregroundStyle(.secondary)
            Text(title).font(.title3.bold())
            Text(result.message).multilineTextAlignment(.center).foregroundStyle(.secondary)
            VStack(spacing: 2) {
                Text(hub.address.origin).font(.footnote.monospaced()).textSelection(.enabled)
                Text("Tailnet \(hub.address.tailnet)").font(.footnote).foregroundStyle(.secondary)
            }
            HStack {
                Button("Try again", action: retry).buttonStyle(.borderedProminent)
                Button("Hubs") { model.showHubs = true }.buttonStyle(.bordered)
            }
        }
        .padding(32)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }

    private var icon: String {
        switch result {
        case .denied: "lock"
        case .unreachable: "moon.zzz"
        default: "exclamationmark.triangle"
        }
    }

    private var title: String {
        switch result {
        case .denied: "No access"
        case .unreachable: "\(hub.name) does not answer"
        default: "Not a Hagos hub"
        }
    }
}

/// Holds the selected hub's web view. Only that one is in the window, so
/// WebKit treats the others as hidden too.
struct HubWebContainer: UIViewRepresentable {
    let page: HubPage

    func makeUIView(context: Context) -> UIView {
        let view = UIView()
        view.backgroundColor = .clear
        return view
    }

    func updateUIView(_ view: UIView, context: Context) {
        let web = page.webView
        guard web.superview !== view else { return }
        for sub in view.subviews { sub.removeFromSuperview() }
        web.frame = view.bounds
        web.autoresizingMask = [.flexibleWidth, .flexibleHeight]
        view.addSubview(web)
    }
}

struct SafariView: UIViewControllerRepresentable {
    let url: URL

    func makeUIViewController(context: Context) -> SFSafariViewController {
        SFSafariViewController(url: url)
    }

    func updateUIViewController(_ controller: SFSafariViewController, context: Context) {}
}
