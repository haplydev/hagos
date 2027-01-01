import AppKit
import SwiftUI
import Testing
@testable import HagosWeb

@MainActor
struct HubsWindowTests {
    private let model = HubsModel(store: HubStore(defaults: MemoryDefaults()), defaults: MemoryDefaults())

    /// The Dock icon and the menus come with the window and go with it.
    @Test func hagosIsInTheDockOnlyWhileTheWindowIsOpen() {
        var log: [String] = []
        let window = HubsWindow(model: model) { log.append($0 == .regular ? "dock" : "menu bar") }
        window.open = { log.append("open") }
        #expect(log.isEmpty)

        window.show()
        #expect(log == ["dock", "open"])

        window.closed()
        window.show()
        #expect(log == ["dock", "open", "menu bar", "dock", "open"])
    }

    /// The app can ask for the window before SwiftUI is ready.
    @Test func theWindowOpensOnceSwiftUIIsReady() async {
        var opened = 0
        let window = HubsWindow(model: model) { _ in }
        window.show()

        // SwiftUI makes the menus again each time a hub changes.
        window.open = { opened += 1 }
        window.open = { opened += 1 }
        for _ in 0..<20 { await Task.yield() }
        #expect(opened == 1)
    }

    @Test func aClosedWindowIsTold() {
        var closed = 0
        let window = NSWindow(contentRect: NSRect(x: 0, y: 0, width: 100, height: 100), styleMask: [.titled, .closable],
                              backing: .buffered, defer: true)
        window.isReleasedWhenClosed = false
        window.contentView = WindowWatcher.WatcherView({ _ in }, { closed += 1 })

        window.close()
        #expect(closed == 1)
    }
}
