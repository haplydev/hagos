import AppKit
import SwiftUI

/// The app's window: a hub's web app, without a browser around it. It works
/// as the iOS app does, and shares its hub list, page and bridge (Shared/).
/// It stays closed when the app starts, until HubsWindow.show.
public struct HubsScene: Scene {
    private let window: HubsWindow

    public init(_ window: HubsWindow) { self.window = window }

    public var body: some Scene {
        Window("Hagos", id: HubsWindow.id) {
            RootView(closed: window.closed)
                .environment(window.model)
        }
        .windowStyle(.hiddenTitleBar)
        .defaultSize(width: 1280, height: 860)
        .defaultLaunchBehavior(.suppressed)
        .restorationBehavior(.disabled)
        .commands { WebCommands(window: window) }
    }
}

/// Opens the window. Hagos is in the Dock and has menus only while the
/// window is open, else it is only in the menu bar.
public final class HubsWindow {
    static let id = "main"

    let model: HubsModel
    /// SwiftUI's way to open the window. WebCommands sets it when the app starts.
    var open: (() -> Void)? {
        didSet {
            guard waiting, open != nil else { return }
            waiting = false
            // Not now: this runs while SwiftUI makes the menus.
            Task { show() }
        }
    }

    private let setPolicy: (NSApplication.ActivationPolicy) -> Void
    /// show came before SwiftUI made the menus.
    private var waiting = false

    public convenience init() {
        self.init(model: HubsModel(store: HubStore())) { NSApp.setActivationPolicy($0) }
    }

    init(model: HubsModel, setPolicy: @escaping (NSApplication.ActivationPolicy) -> Void) {
        self.model = model
        self.setPolicy = setPolicy
    }

    /// The app is in front.
    public var active: Bool {
        get { model.active }
        set { model.active = newValue }
    }

    /// Opens the window, or brings it to the front.
    public func show() {
        guard let open else {
            waiting = true
            return
        }
        setPolicy(.regular)
        open()
        // Plain activate() can leave it behind the app you were in, as Hagos
        // had no Dock icon until now.
        NSApp?.activate(ignoringOtherApps: true)
    }

    /// The page stays as it was, and does not poll, until the window opens again.
    func closed() { setPolicy(.accessory) }
}

/// What a browser's menus have, and the hubs.
struct WebCommands: Commands {
    let window: HubsWindow
    @Environment(\.openWindow) private var openWindow

    private var model: HubsModel { window.model }

    var body: some Commands {
        let _ = window.open = { openWindow(id: HubsWindow.id) }
        CommandGroup(replacing: .appInfo) {
            Button("About Hagos") {
                NSApp.orderFrontStandardAboutPanel(options: [.applicationVersion: Self.version, .version: ""])
            }
        }
        // With nothing to open or save, SwiftUI leaves out the File menu.
        CommandGroup(replacing: .saveItem) {
            Button("Close") { NSApp.keyWindow?.performClose(nil) }.keyboardShortcut("w")
        }
        CommandGroup(before: .toolbar) {
            Group {
                Button("Reload") { model.reload() }.keyboardShortcut("r")
                Button("Back") { model.goBack() }.keyboardShortcut("[")
                Button("Forward") { model.goForward() }.keyboardShortcut("]")
                Divider()
                Button("Actual Size") { model.zoom = 1 }.keyboardShortcut("0")
                Button("Zoom In") { model.zoom = Zoom.larger(than: model.zoom) }.keyboardShortcut("+")
                Button("Zoom Out") { model.zoom = Zoom.smaller(than: model.zoom) }.keyboardShortcut("-")
            }
            .disabled(model.store.selected == nil)
            Divider()
        }
        CommandGroup(replacing: .help) {
            Link("Hagos Website", destination: URL(string: "https://hagos.dev")!)
        }
        CommandMenu("Hubs") {
            ForEach(Array(model.store.hubs.enumerated()), id: \.element.id) { index, hub in
                Toggle(hub.name, isOn: Binding(get: { hub.id == model.store.selectedID }, set: { _ in
                    model.select(hub.id)
                    window.show()
                }))
                .keyboardShortcut(Self.key(index))
            }
            Divider()
            Button("Manage Hubs…") {
                window.show()
                model.showHubs = true
            }
            .keyboardShortcut("h", modifiers: [.command, .shift])
            .disabled(model.store.hubs.isEmpty) // The window has Add a hub then.
        }
    }

    /// ⌘1 to ⌘9, for the first nine hubs.
    static func key(_ index: Int) -> KeyboardShortcut? {
        guard (0..<9).contains(index) else { return nil }
        return KeyboardShortcut(KeyEquivalent(Character("\(index + 1)")))
    }

    /// The release's or commit's, which the numeric version cannot hold.
    static let version = Bundle.main.object(forInfoDictionaryKey: "HagosVersion") as? String ?? "dev"
}
