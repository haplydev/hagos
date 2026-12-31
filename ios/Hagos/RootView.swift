import SafariServices
import SwiftUI
import WebKit

/// Add when there are no hubs; else the selected hub's page.
struct RootView: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        @Bindable var model = model
        Group {
            if let demo = model.demo {
                DemoScreen(page: demo)
            } else if let hub = model.store.selected {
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
        .sheet(isPresented: $model.showDemoInfo) {
            DemoSheet()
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

/// Keep the web view at its full size from the first layout. Only a
/// finished page without its own Hubs button needs the native top bar.
struct HubScreen: View {
    @Environment(AppModel.self) private var model
    let hub: Hub
    let page: HubPage

    var body: some View {
        let bar = page.showsBar
        VStack(spacing: 0) {
            if bar {
                HubBar(hub: hub, page: page)
            }
            ZStack {
                HubWebContainer(webView: page.webView,
                                onStatusBarTap: page.takesStatusBarTap && !model.covered ? { page.scrollToTop() } : nil)
                    .ignoresSafeArea(.all, edges: bar ? [.bottom, .horizontal] : .all)
                    .allowsHitTesting(page.phase == .ready)
                    .accessibilityHidden(page.phase != .ready)
                switch page.phase {
                case .checking, .loading, .suspended:
                    HubLoading(hub: hub, checking: page.phase == .checking)
                case .failed(let result):
                    HubProblem(hub: hub, result: result) { page.start() }
                        .background(.background)
                case .ready:
                    EmptyView()
                }
            }
        }
    }
}

/// The switcher stays in the same corner as the page's floating button,
/// even if the hub takes a long time to answer.
private struct HubLoading: View {
    @Environment(AppModel.self) private var model
    let hub: Hub
    let checking: Bool

    var body: some View {
        LaunchArtwork()
            .ignoresSafeArea()
            .accessibilityHidden(true)
            .overlay(alignment: .bottomLeading) {
                Button {
                    model.showHubs = true
                } label: {
                    HStack(spacing: 12) {
                        ProgressView()
                        VStack(alignment: .leading, spacing: 1) {
                            Text(hub.name).font(.subheadline.weight(.semibold))
                            Text(checking ? "Connecting…" : "Loading…")
                                .font(.caption)
                                .foregroundStyle(.secondary)
                        }
                        .lineLimit(1)
                        Image(systemName: "chevron.up.chevron.down").font(.subheadline.weight(.semibold))
                    }
                    .padding(.horizontal, 18)
                    .padding(.vertical, 6)
                    .frame(minHeight: 56)
                    .background(.background, in: Capsule())
                    .shadow(color: .black.opacity(0.12), radius: 12, y: 4)
                }
                .buttonStyle(.plain)
                .accessibilityLabel("Switch hub, now \(hub.name)")
                .accessibilityValue(checking ? "Connecting" : "Loading")
                .padding(.horizontal, 16)
                .padding(.bottom, 16)
            }
    }
}

/// Reuse the system launch screen so the mark stays put as SwiftUI takes over.
struct LaunchArtwork: UIViewControllerRepresentable {
    func makeUIViewController(context: Context) -> UIViewController {
        UIStoryboard(name: "LaunchScreen", bundle: .main).instantiateInitialViewController() ?? UIViewController()
    }

    func updateUIViewController(_ controller: UIViewController, context: Context) {}
}

/// The native bar, one slim line: the hub's name, Home on a plugin page,
/// reload, and Hubs. The address is in the Hubs sheet.
struct HubBar: View {
    @Environment(AppModel.self) private var model
    let hub: Hub
    let page: HubPage

    var body: some View {
        HStack(spacing: 12) {
            Text(hub.name).font(.subheadline.weight(.semibold)).lineLimit(1)
            Spacer(minLength: 8)
            if !page.onAppPage {
                Button("Home", systemImage: "house") { page.goHome() }
                    .labelStyle(.iconOnly)
            }
            Button("Reload", systemImage: "arrow.clockwise") { page.reload() }
                .labelStyle(.iconOnly)
            Button("Hubs") { model.showHubs = true }
                .buttonStyle(.bordered)
                .controlSize(.small)
        }
        .padding(.horizontal, 16)
        .padding(.vertical, 4)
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
        case .temporaryFailure: "\(hub.name) returned an error"
        default: "Not a Hagos hub"
        }
    }
}

/// Holds the selected hub's web view, or the demo's. Only that one is in
/// the window, so WebKit treats the others as hidden too.
struct HubWebContainer: UIViewRepresentable {
    let webView: WKWebView
    /// nil: the web view takes the tap itself, as a plugin page or an older
    /// hub's page needs.
    let onStatusBarTap: (() -> Void)?

    func makeUIView(context: Context) -> HubWebHost { HubWebHost(frame: .zero) }

    func updateUIView(_ view: HubWebHost, context: Context) {
        view.show(webView, onStatusBarTap: onStatusBarTap)
    }
}

/// WebKit can move the whole page up for the keyboard. Keep the background
/// behind the clock and signal icons on the screen as the page moves.
class HubWebHost: UIView {
    private let tap = StatusBarTap(frame: .zero)
    private let shade = UIView()
    private let fade = CAGradientLayer()
    private var offsetObservation: NSKeyValueObservation?

    override init(frame: CGRect) {
        super.init(frame: frame)
        tap.frame = bounds
        addSubview(tap)

        shade.isHidden = true
        shade.isUserInteractionEnabled = false
        shade.backgroundColor = UIColor(resource: .launchBackground)
        fade.colors = [UIColor.black.cgColor, UIColor.clear.cgColor]
        fade.startPoint = CGPoint(x: 0.5, y: 0.75)
        shade.layer.mask = fade
        addSubview(shade)
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) { fatalError("not in a storyboard") }

    override func safeAreaInsetsDidChange() {
        super.safeAreaInsetsDidChange()
        setNeedsLayout()
    }

    override func layoutSubviews() {
        super.layoutSubviews()
        // No shade in landscape without a status bar, or below HubBar.
        let top = safeAreaInsets.top
        shade.frame = CGRect(x: 0, y: 0, width: bounds.width, height: top > 0 ? top + 8 : 0)
        fade.frame = shade.bounds
    }

    func show(_ web: WKWebView, onStatusBarTap: (() -> Void)?) {
        // On an iPhone, two that want the tap means that none gets it.
        web.scrollView.scrollsToTop = onStatusBarTap == nil
        tap.tapped = onStatusBarTap
        guard web.superview !== self else { return }

        offsetObservation?.invalidate()
        for sub in subviews where sub is WKWebView { sub.removeFromSuperview() }
        web.frame = bounds
        web.autoresizingMask = [.flexibleWidth, .flexibleHeight]
        insertSubview(web, belowSubview: shade)

        // At rest the page paints this area itself, including the backdrop
        // of a sheet or photo. Only follow movement of the whole page.
        offsetObservation = web.scrollView.observe(\.contentOffset, options: .initial) { [weak shade] scroll, _ in
            MainActor.assumeIsolated {
                shade?.isHidden = scroll.contentOffset.y <= 0
            }
        }
    }
}

struct SafariView: UIViewControllerRepresentable {
    let url: URL

    func makeUIViewController(context: Context) -> SFSafariViewController {
        SFSafariViewController(url: url)
    }

    func updateUIViewController(_ controller: SFSafariViewController, context: Context) {}
}
