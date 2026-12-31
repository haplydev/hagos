import AppKit
import HagosWeb
import ServiceManagement
import SwiftUI

/// Hagos: an icon in the menu bar with its panels (this folder), and a
/// window with a hub's web app (HagosWeb).
@main
struct HagosApp: App {
    @NSApplicationDelegateAdaptor(AppDelegate.self) private var delegate

    var body: some Scene { HubsScene(delegate.window) }
}

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate {
    let store = Store()
    let prompter = PrompterModel()
    let window = HubsWindow()
    private var item: NSStatusItem!
    private let statusPanel = FloatingPanel()
    private let prompterPanel = FloatingPanel()
    private let replyPanel = FloatingPanel()
    private let toastPanel = FloatingPanel()
    private var reply: ReplyModel?
    private var promptKey: HotKey?
    private var replyKey: HotKey?
    private var holdTimer: Timer?
    private var holding = false
    private var toastTimer: Timer?

    func applicationWillFinishLaunching(_ n: Notification) {
        NSApp.setActivationPolicy(.accessory) // menu bar only, no Dock icon, until the window opens
    }

    func applicationDidFinishLaunching(_ n: Notification) {
        item = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
        item.button?.target = self
        item.button?.action = #selector(toggleStatus)
        item.button?.sendAction(on: [.leftMouseUp, .rightMouseUp])
        updateIcon()

        statusPanel.onResign = { [weak self] in self?.hideStatus() }
        statusPanel.onCancel = { [weak self] in self?.hideStatus() }
        prompterPanel.onResign = { [weak self] in self?.hidePrompter() }
        prompterPanel.onCancel = { [weak self] in self?.hidePrompter() }
        replyPanel.onResign = { [weak self] in self?.hideReply() }
        replyPanel.onCancel = { [weak self] in self?.hideReply() }

        store.onChange = { [weak self] in self?.updateIcon() }
        store.onNewlyBlocked = { [weak self] agents in self?.announce(agents) }
        store.start()

        // Hold the prompt shortcut to talk: a short press opens the
        // prompter, a long one opens it listening until you let go.
        let pk = HotKey(.prompt)
        pk.onPress = { [weak self] in self?.promptPressed() }
        pk.onRelease = { [weak self] in self?.promptReleased() }
        promptKey = pk
        let rk = HotKey(.reply)
        rk.onPress = { [weak self] in self?.openNextReply() }
        replyKey = rk

        // HAGOS_MAC_SHOW opens a panel or the window at once, for screenshots while working on the app.
        if let show = ProcessInfo.processInfo.environment["HAGOS_MAC_SHOW"] {
            Task {
                await store.refresh()
                try? await Task.sleep(for: .seconds(1)) // the menu bar places the icon first
                switch show {
                case "status": showStatus()
                case "workstream":
                    if let w = store.state.workstreams.first { store.toggleStream(w.name) }
                    showStatus()
                case "prompter": showPrompter()
                case "reply": openNextReply()
                case "toast": announce(store.blocked)
                case "window": window.show()
                default: break
                }
            }
        } else if Launch.opensWindow(CommandLine.arguments, event: NSAppleEventManager.shared().currentAppleEvent) {
            window.show()
        }
    }

    // MARK: The window

    /// You opened Hagos again, or clicked it in the Dock.
    func applicationShouldHandleReopen(_ app: NSApplication, hasVisibleWindows: Bool) -> Bool {
        window.show()
        return false
    }

    /// Hagos stays in the menu bar.
    func applicationShouldTerminateAfterLastWindowClosed(_ app: NSApplication) -> Bool { false }

    func applicationDidBecomeActive(_ n: Notification) { window.active = true }

    func applicationDidResignActive(_ n: Notification) { window.active = false }

    // MARK: Menu bar icon

    private func updateIcon() {
        let lit = store.needs > 0
        item.button?.image = MenuBarIcon.image(lit: lit, offline: store.error != nil)
        item.button?.toolTip = store.error?.localizedDescription ?? Self.tooltip(blocked: store.blocked.count, plans: store.waitForGo.count)
    }

    static func tooltip(blocked: Int, plans: Int) -> String {
        var parts: [String] = []
        if blocked > 0 { parts.append(blocked == 1 ? "1 agent needs you" : "\(blocked) agents need you") }
        if plans > 0 { parts.append(plans == 1 ? "1 plan waits for your go" : "\(plans) plans wait for your go") }
        return parts.isEmpty ? "Hagos" : parts.joined(separator: ", ")
    }

    // MARK: Status panel

    @objc private func toggleStatus() {
        // A click on the icon while the panel is open first takes the
        // keyboard from the panel, which hides it; that click must not
        // open it again.
        if statusPanel.isVisible { hideStatus(); return }
        if let at = statusHiddenAt, Date().timeIntervalSince(at) < 0.3 { return }
        showStatus()
    }

    private var statusHiddenAt: Date?

    private func showStatus() {
        hideToast()
        store.watchers += 1
        Task { await store.refresh() }
        statusPanel.setRoot(StatusView(
            store: store,
            newWork: { [weak self] in self?.hideStatus(); self?.showPrompter() },
            openWindow: { [weak self] in self?.hideStatus(); self?.window.show() },
            focus: { [weak self] a in self?.hideStatus(); self?.focusInHerdr(a) },
            write: { [weak self] a in self?.hideStatus(); self?.showReply(a.pane) },
            promptKey: HotKey.Combo.prompt.label
        ))
        guard let button = item.button, let bw = button.window else { return }
        let b = bw.convertToScreen(button.convert(button.bounds, to: nil))
        let size = statusPanel.contentView?.fittingSize ?? NSSize(width: 472, height: 400)
        let screen = bw.screen ?? FloatingPanel.activeScreen
        var x = b.midX - size.width / 2
        x = min(max(x, screen.visibleFrame.minX - 30), screen.visibleFrame.maxX - size.width + 30)
        statusPanel.present(topLeft: NSPoint(x: x, y: b.minY + 36 - 6))
        item.button?.highlight(true)
    }

    private func hideStatus() {
        guard statusPanel.isVisible else { return }
        store.watchers = max(0, store.watchers - 1)
        item.button?.highlight(false)
        statusHiddenAt = Date()
        store.forgetGo()
        statusPanel.dismiss()
    }

    // MARK: Prompter

    private func promptPressed() {
        if !prompterPanel.isVisible { showPrompter() }
        holding = false
        holdTimer = Timer.scheduledTimer(withTimeInterval: 0.3, repeats: false) { [weak self] _ in
            MainActor.assumeIsolated {
                guard let self, self.prompterPanel.isVisible else { return }
                self.holding = true
                self.prompter.dictation.start()
            }
        }
    }

    private func promptReleased() {
        let wasHolding = holding
        holdTimer?.invalidate()
        holdTimer = nil
        holding = false
        if wasHolding {
            // Let go: stop listening, keep the text to read over and send.
            prompter.dictation.stop()
        } else if prompterPanel.isVisible, prompterPanel.alphaValue == 1, prompterOpenedAt.map({ Date().timeIntervalSince($0) > 0.4 }) == true {
            hidePrompter()
        }
    }

    private var prompterOpenedAt: Date?

    func showPrompter() {
        hideStatus()
        hideReply()
        guard !prompterPanel.isVisible else { prompterPanel.makeKeyAndOrderFront(nil); return }
        prompter.error = nil
        store.watchers += 1
        prompterPanel.setRoot(PrompterView(
            model: prompter, store: store,
            close: { [weak self] in self?.hidePrompter() },
            started: { [weak self] _ in self?.hidePrompter(); self?.showStartedToast() },
            drafted: { [weak self] text in self?.hidePrompter(); self?.showDraftedToast(text) }
        ))
        prompterPanel.present(topLeft: centeredTop(for: prompterPanel))
        prompterOpenedAt = Date()
    }

    private func hidePrompter() {
        guard prompterPanel.isVisible else { return }
        prompter.dictation.stop()
        store.watchers = max(0, store.watchers - 1)
        prompterPanel.dismiss()
    }

    private func centeredTop(for panel: FloatingPanel) -> NSPoint {
        let screen = FloatingPanel.activeScreen.visibleFrame
        let size = panel.contentView?.fittingSize ?? NSSize(width: 772, height: 200)
        return NSPoint(x: screen.midX - size.width / 2, y: screen.maxY - screen.height * 0.2 + 36)
    }

    // MARK: Reply

    private func openNextReply() {
        if replyPanel.isVisible { hideReply(); return }
        if let a = store.blocked.first {
            showReply(a.pane)
        } else {
            // Nobody waits: the overview is the next best thing.
            showStatus()
        }
    }

    func showReply(_ pane: String) {
        hideToast()
        hidePrompter()
        let wasOpen = replyPanel.isVisible
        let model = reply ?? ReplyModel(pane: pane)
        reply = model
        if wasOpen {
            model.show(pane, store: store)
            replyPanel.makeKeyAndOrderFront(nil)
            return
        }
        model.pane = pane
        model.screen = Screen()
        model.text = ""
        model.error = nil
        model.follow(store)
        store.watchers += 1
        replyPanel.setRoot(ReplyView(
            model: model, store: store,
            close: { [weak self] in self?.hideReply() },
            focusInHerdr: { [weak self] a in self?.hideReply(); self?.focusInHerdr(a) }
        ))
        replyPanel.present(topLeft: centeredTop(for: replyPanel))
    }

    private func hideReply() {
        guard replyPanel.isVisible else { return }
        reply?.stop()
        store.watchers = max(0, store.watchers - 1)
        replyPanel.dismiss()
    }

    // MARK: Toasts

    /// An agent started to need you: light the lamp, and show a small card
    /// under the icon that goes to the agent in Herdr. The watch service
    /// sends the macOS notification.
    private func announce(_ agents: [Agent]) {
        updateIcon()
        guard !agents.isEmpty else { return }
        guard !replyPanel.isVisible, !prompterPanel.isVisible, !statusPanel.isVisible else { return }
        guard UserDefaults.standard.object(forKey: "toasts") as? Bool ?? true else { return }
        showToast(ToastView(
            title: agents.count == 1 ? "\(agents[0].title) needs you" : "\(agents.count) agents need you",
            detail: agents.count == 1 ? agents[0].description : agents.map(\.title).joined(separator: ", "),
            key: HotKey.Combo.reply.label,
            tint: Theme.blocked,
            icon: "hand.raised.fill",
            tap: { [weak self] in self?.hideToast(); self?.focusInHerdr(agents[0]) },
            dismiss: { [weak self] in self?.hideToast() }
        ), seconds: 9)
    }

    private func showStartedToast() {
        guard let s = store.starts.first else { return }
        showToast(ToastView(
            title: "Starting", detail: s.text, key: nil, tint: Theme.lamp, icon: "bolt.fill",
            tap: { [weak self] in self?.hideToast(); self?.showStatus() },
            dismiss: { [weak self] in self?.hideToast() }
        ), seconds: 3.5)
    }

    private func showDraftedToast(_ text: String) {
        showToast(ToastView(
            title: "Saved as a draft", detail: text, key: nil, tint: Theme.lamp, icon: "lightbulb.fill",
            tap: { [weak self] in self?.hideToast() },
            dismiss: { [weak self] in self?.hideToast() }
        ), seconds: 3)
    }

    private func showToast<V: View>(_ view: V, seconds: Double) {
        toastTimer?.invalidate()
        toastPanel.setRoot(view)
        guard let button = item.button, let bw = button.window else { return }
        let b = bw.convertToScreen(button.convert(button.bounds, to: nil))
        let size = toastPanel.contentView?.fittingSize ?? NSSize(width: 400, height: 120)
        let screen = (bw.screen ?? FloatingPanel.activeScreen).visibleFrame
        let x = min(b.midX - size.width / 2, screen.maxX - size.width + 30)
        toastPanel.pinnedTop = b.minY + 36 - 6
        toastPanel.setFrame(NSRect(x: x, y: b.minY + 30 - size.height, width: size.width, height: size.height), display: true)
        toastPanel.alphaValue = 0
        toastPanel.orderFrontRegardless() // shown, but the keyboard stays where it is
        if ProcessInfo.processInfo.environment["HAGOS_MAC_DEBUG"] != nil { NSLog("present window=\(toastPanel.windowNumber)") }
        NSAnimationContext.runAnimationGroup { ctx in
            ctx.duration = 0.18
            toastPanel.animator().alphaValue = 1
        }
        toastTimer = Timer.scheduledTimer(withTimeInterval: seconds, repeats: false) { [weak self] _ in
            MainActor.assumeIsolated { self?.hideToast() }
        }
    }

    private func hideToast() {
        toastTimer?.invalidate()
        toastPanel.dismiss()
    }

    // MARK: Herdr

    /// hagos go, then bring the terminal that shows Herdr forward.
    func focusInHerdr(_ a: Agent) {
        HagosCLI.run(["go", a.goName]) { [weak self] err in
            if let err {
                self?.showToast(ToastView(
                    title: "Could not open \(a.title) in Herdr", detail: err, key: nil, tint: Theme.blocked,
                    icon: "exclamationmark.triangle.fill", tap: { [weak self] in self?.hideToast() },
                    dismiss: { [weak self] in self?.hideToast() }
                ), seconds: 6)
                return
            }
            Terminal.activate()
        }
    }
}

enum HagosCLI {
    /// The hagos binary: where make install puts it, else on PATH.
    static var path: String {
        let local = NSHomeDirectory() + "/.local/bin/hagos"
        if FileManager.default.isExecutableFile(atPath: local) { return local }
        for dir in ["/opt/homebrew/bin", "/usr/local/bin"] where FileManager.default.isExecutableFile(atPath: dir + "/hagos") {
            return dir + "/hagos"
        }
        return local
    }

    /// The app's environment, with the usual install folders on PATH. Started
    /// from Finder or as a login item, the app gets launchd's PATH
    /// (/usr/bin:/bin:/usr/sbin:/sbin), so hagos would not find herdr in
    /// /opt/homebrew/bin.
    static func environment(
        _ base: [String: String] = ProcessInfo.processInfo.environment, home: String = NSHomeDirectory()
    ) -> [String: String] {
        var env = base
        var dirs = (env["PATH"] ?? "").split(separator: ":").map(String.init)
        for dir in [home + "/.local/bin", "/opt/homebrew/bin", "/usr/local/bin"] where !dirs.contains(dir) {
            dirs.append(dir)
        }
        env["PATH"] = dirs.joined(separator: ":")
        return env
    }

    /// Runs hagos, then done on the main thread with its error text, or nil.
    static func run(_ args: [String], done: @escaping @MainActor (String?) -> Void) {
        let bin = path
        let p = Process()
        p.executableURL = URL(fileURLWithPath: bin)
        p.arguments = args
        p.environment = environment()
        p.standardOutput = FileHandle.nullDevice
        let errPipe = Pipe()
        p.standardError = errPipe
        DispatchQueue.global().async {
            do {
                try p.run()
            } catch {
                Task { @MainActor in done("\(bin): \(error.localizedDescription)") }
                return
            }
            // Read before the wait: a full pipe would keep hagos from ending.
            let text = String(decoding: errPipe.fileHandleForReading.readDataToEndOfFile(), as: UTF8.self)
                .trimmingCharacters(in: .whitespacesAndNewlines)
            p.waitUntilExit()
            let err: String? = p.terminationStatus == 0 ? nil : (text.isEmpty ? "hagos \(args.joined(separator: " ")) failed" : text)
            Task { @MainActor in done(err) }
        }
    }
}

enum Launch {
    /// Opens the window when you open Hagos yourself: not when macOS starts
    /// it at login, and not with --menu-bar (mac/build.sh).
    static func opensWindow(_ args: [String], event: NSAppleEventDescriptor?) -> Bool {
        if args.contains("--menu-bar") { return false }
        let why = event?.paramDescriptor(forKeyword: AEKeyword(keyAEPropData))
        return why?.enumCodeValue != OSType(keyAELaunchedAsLogInItem)
    }
}

enum LoginItem {
    @MainActor static var binding: Binding<Bool> {
        Binding(
            get: { SMAppService.mainApp.status == .enabled },
            set: { on in
                if on { try? SMAppService.mainApp.register() } else { try? SMAppService.mainApp.unregister() }
            }
        )
    }
}

struct ToastView: View {
    var title: String
    var detail: String
    var key: String?
    var tint: Color
    var icon: String
    var tap: () -> Void
    var dismiss: () -> Void
    @State private var hover = false

    var body: some View {
        Button(action: tap) {
            HStack(spacing: 11) {
                ZStack {
                    Circle().fill(tint.opacity(0.18))
                    Image(systemName: icon).font(.system(size: 12, weight: .semibold)).foregroundStyle(tint)
                }
                .frame(width: 30, height: 30)
                VStack(alignment: .leading, spacing: 2) {
                    Text(title).font(.system(size: 13, weight: .semibold)).lineLimit(1)
                    if !detail.isEmpty {
                        Text(detail).font(.system(size: 11.5)).foregroundStyle(.secondary).lineLimit(2)
                    }
                }
                Spacer(minLength: 6)
                if let key {
                    VStack(alignment: .trailing, spacing: 3) {
                        Text("Reply").font(.system(size: 11, weight: .semibold)).foregroundStyle(tint)
                        KeyCap(text: key)
                    }
                }
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 12)
            .frame(width: 340)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .overlay(alignment: .topTrailing) {
            if hover {
                Button(action: dismiss) {
                    Image(systemName: "xmark").font(.system(size: 8, weight: .bold)).foregroundStyle(.secondary)
                        .frame(width: 16, height: 16)
                        .background(Circle().fill(.regularMaterial))
                }
                .buttonStyle(.plain)
                .offset(x: -6, y: 6)
                .transition(.opacity)
            }
        }
        .onHover { h in withAnimation(.easeOut(duration: 0.12)) { hover = h } }
        .panelSurface(radius: 18)
        .popIn()
    }
}
