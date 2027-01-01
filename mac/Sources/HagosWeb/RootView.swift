import AppKit
import SwiftUI
import WebKit

/// Add when there are no hubs; else the selected hub's page.
struct RootView: View {
    @Environment(HubsModel.self) private var model
    /// The window closed.
    let closed: () -> Void

    var body: some View {
        @Bindable var model = model
        Group {
            if let hub = model.store.selected {
                HubView(hub: hub, page: model.page(for: hub))
                    .id(hub.id)
            } else {
                AddHubView(first: true) {}
                    .frame(maxWidth: 560)
                    .frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
        // The page's phone layout fits in the smallest window.
        .frame(minWidth: 390, minHeight: 500)
        .background(Color.launchBackground.ignoresSafeArea())
        .background(WindowWatcher(changed: { [model] in model.onScreen = $0 }, closed: closed))
        .navigationTitle(model.store.selected?.name ?? "Hagos")
        .sheet(isPresented: $model.showHubs) { HubsSheet() }
    }
}

/// A hub's page under a title bar of the same colour. Only a finished page
/// without its own Hubs button needs the native bar.
struct HubView: View {
    let hub: Hub
    let page: HubPage
    /// The page's own colour, which follows the theme you picked in it.
    @State private var pageColor: NSColor?

    var body: some View {
        VStack(spacing: 0) {
            if page.showsBar {
                HubBar(hub: hub, page: page)
            }
            ZStack {
                HubWebContainer(webView: page.webView, ready: page.phase == .ready)
                    .allowsHitTesting(page.phase == .ready)
                    .accessibilityHidden(page.phase != .ready)
                switch page.phase {
                case .checking, .loading, .suspended:
                    HubLoading(hub: hub, checking: page.phase == .checking)
                        .background(Color.launchBackground)
                case .failed(let result):
                    HubProblem(hub: hub, result: result) { page.start() }
                        .background(Color.launchBackground)
                case .ready:
                    EmptyView()
                }
            }
        }
        .background {
            titleColor.ignoresSafeArea()
        }
        .onReceive(page.webView.publisher(for: \.themeColor)) { pageColor = $0 }
    }

    private var titleColor: Color {
        guard page.phase == .ready, !page.showsBar, let pageColor else { return .launchBackground }
        return Color(nsColor: pageColor)
    }
}

extension Color {
    /// The page's own background (phone/src/template.html), so the window
    /// does not blink when the page shows.
    static let launchBackground = Color(nsColor: NSColor(name: nil) { appearance in
        appearance.bestMatch(from: [.aqua, .darkAqua]) == .darkAqua
            ? NSColor(srgbRed: 0x10 / 255, green: 0x12 / 255, blue: 0x16 / 255, alpha: 1)
            : NSColor(srgbRed: 0xF4 / 255, green: 0xF5 / 255, blue: 0xF7 / 255, alpha: 1)
    })
}

/// Hubs is there from the start, even if the hub takes a long time to answer.
private struct HubLoading: View {
    @Environment(HubsModel.self) private var model
    let hub: Hub
    let checking: Bool

    var body: some View {
        VStack(spacing: 14) {
            Image(nsImage: NSApp.applicationIconImage)
                .resizable()
                .frame(width: 96, height: 96)
                .accessibilityHidden(true)
            Text(hub.name).font(.title3.weight(.semibold)).lineLimit(1)
            HStack(spacing: 8) {
                ProgressView().controlSize(.small)
                Text(checking ? "Connecting…" : "Loading…").foregroundStyle(.secondary)
            }
            Button("Hubs") { model.showHubs = true }
        }
        .padding(32)
        .frame(maxWidth: .infinity, maxHeight: .infinity)
    }
}

/// The native bar, one slim line: the hub's name, Home on a plugin page,
/// reload, and Hubs.
private struct HubBar: View {
    @Environment(HubsModel.self) private var model
    let hub: Hub
    let page: HubPage

    var body: some View {
        HStack(spacing: 10) {
            Text(hub.name).fontWeight(.semibold).lineLimit(1)
            Spacer(minLength: 8)
            Group {
                if !page.onAppPage {
                    Button("Home", systemImage: "house") { page.goHome() }.help("Back to the hub's page")
                }
                Button("Reload", systemImage: "arrow.clockwise") { page.reload() }.help("Reload")
            }
            .labelStyle(.iconOnly)
            Button("Hubs") { model.showHubs = true }
        }
        .controlSize(.small)
        .padding(.horizontal, 14)
        .padding(.bottom, 8)
    }
}

/// Why a hub's page is not shown, and what to do.
private struct HubProblem: View {
    @Environment(HubsModel.self) private var model
    let hub: Hub
    let result: ProbeResult
    let retry: () -> Void

    var body: some View {
        VStack(spacing: 16) {
            Image(systemName: icon).font(.largeTitle).foregroundStyle(.secondary)
            Text(title).font(.title3.bold())
            Text(result.message).multilineTextAlignment(.center).foregroundStyle(.secondary).frame(maxWidth: 420)
            VStack(spacing: 2) {
                Text(hub.address.origin).font(.callout.monospaced()).textSelection(.enabled)
                Text("Tailnet \(hub.address.tailnet)").font(.callout).foregroundStyle(.secondary)
            }
            HStack {
                Button("Hubs") { model.showHubs = true }
                Button("Try again", action: retry).buttonStyle(.borderedProminent)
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
        case .temporaryFailure: "\(hub.name) returned an error"
        default: "Not a Hagos hub"
        }
    }
}
