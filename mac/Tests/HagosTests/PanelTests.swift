import AppKit
import Testing
@testable import Hagos

/// The panel's window is taller than its card, for the shadow, so under the
/// menu bar icon its top edge is up in the menu bar. AppKit must not move it
/// down from there: the card would jump just after it opens.
@MainActor @Test func panelIsNotMovedOutOfTheMenuBar() {
    _ = NSApplication.shared
    guard let screen = NSScreen.main else { return } // no screen, nothing to test
    let r = NSRect(x: screen.frame.midX, y: screen.visibleFrame.maxY + 30 - 200, width: 300, height: 200)
    #expect(FloatingPanel().constrainFrameRect(r, to: screen) == r)
}
