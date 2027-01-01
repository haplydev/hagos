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

/// Takes the keys the panel sends on, as a text box does.
private final class KeyView: NSView {
    var got: [String] = []

    override var acceptsFirstResponder: Bool { true }

    override func keyDown(with event: NSEvent) { got.append(event.characters ?? "") }
}

@MainActor private func press(_ key: String, _ flags: NSEvent.ModifierFlags) -> NSEvent {
    NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: flags, timestamp: 0, windowNumber: 0,
                     context: nil, characters: key, charactersIgnoringModifiers: key, isARepeat: false, keyCode: 0)!
}

/// A key the panel does not take goes on to the menus, where ⌘Q quits Hagos
/// and ⌘W and ⌘R are for the window behind the panel.
@MainActor @Test func panelKeepsTheMenusKeysExceptEdit() {
    _ = NSApplication.shared
    let panel = FloatingPanel()
    let view = KeyView()
    panel.contentView = view
    panel.makeFirstResponder(view)

    for key in ["q", "w", "r", "h", "m", "1", "["] {
        #expect(panel.performKeyEquivalent(with: press(key, .command)), "⌘\(key) goes to the menus")
    }
    #expect(panel.performKeyEquivalent(with: press("v", [.command, .option])))
    #expect(view.got == ["q", "w", "r", "h", "m", "1", "[", "v"])

    view.got = []
    for key in ["x", "c", "v", "a", "z"] {
        #expect(!panel.performKeyEquivalent(with: press(key, .command)), "⌘\(key) does not reach Edit")
    }
    #expect(!panel.performKeyEquivalent(with: press("Z", [.command, .shift])))
    #expect(!panel.performKeyEquivalent(with: press("q", [])))
    #expect(view.got.isEmpty)
}

/// A view that does not take the key gives it to the next responder, and
/// the last one is the panel. It must not start over from there.
@MainActor @Test func aKeyNoViewTakesEndsInThePanel() {
    _ = NSApplication.shared
    let panel = FloatingPanel()
    let button = NSButton(title: "New", target: nil, action: nil)
    let view = NSView()
    view.addSubview(button)
    panel.contentView = view

    for focused in [button, view, panel] as [NSResponder] {
        panel.makeFirstResponder(focused)
        for key in ["q", "w", "\u{F702}"] {
            #expect(panel.performKeyEquivalent(with: press(key, .command)))
        }
    }
}

/// macOS shows all of a hidden app again when a window that can hide comes
/// up. The card for an agent that needs you would bring back the window you
/// hid with ⌘H.
@MainActor @Test func panelLeavesAHiddenWindowHidden() {
    _ = NSApplication.shared
    #expect(!FloatingPanel().canHide)
}
