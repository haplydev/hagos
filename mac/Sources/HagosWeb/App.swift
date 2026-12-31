import AppKit
import SwiftUI

/// Hagos Web: a hub's web app in a window of its own, without a browser
/// around it. It works as the iOS app does, and shares its hub list, page
/// and bridge (Shared/).
@main
struct HagosWebApp: App {
    @NSApplicationDelegateAdaptor(AppDelegate.self) private var delegate

    static let window = "main"

    var body: some Scene {
        Window("Hagos Web", id: Self.window) {
            RootView()
                .environment(delegate.model)
        }
        .windowStyle(.hiddenTitleBar)
        .defaultSize(width: 1280, height: 860)
        .commands { WebCommands(model: delegate.model) }
    }
}

final class AppDelegate: NSObject, NSApplicationDelegate {
    let model = HubsModel(store: HubStore())

    func applicationDidBecomeActive(_ notification: Notification) { model.active = true }

    func applicationDidResignActive(_ notification: Notification) { model.active = false }

    /// The page stays as it was, and does not poll, until you open the
    /// window again from the Dock.
    func applicationShouldTerminateAfterLastWindowClosed(_ app: NSApplication) -> Bool { false }
}

/// What a browser's menus have, and the hubs.
struct WebCommands: Commands {
    let model: HubsModel
    @Environment(\.openWindow) private var openWindow

    var body: some Commands {
        CommandGroup(replacing: .appInfo) {
            Button("About Hagos Web") {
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
                    openWindow(id: HagosWebApp.window)
                }))
                .keyboardShortcut(Self.key(index))
            }
            Divider()
            Button("Manage Hubs…") {
                openWindow(id: HagosWebApp.window)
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
