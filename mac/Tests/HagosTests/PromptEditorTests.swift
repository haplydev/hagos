import AppKit
import SwiftUI
import Testing
@testable import Hagos

@Test func stripsTheGhostFromTheEnd() {
    #expect(Ghost.strip("fix the bug\t and the", ghost: " and the") == "fix the bug\t")
    #expect(Ghost.strip("fix", ghost: "") == "fix")
    #expect(Ghost.strip("", ghost: "") == "")
    // The ghost is gone (say, all selected and deleted): keep what is there.
    #expect(Ghost.strip("new", ghost: " and the") == "new")
    // Not ASCII: counted in UTF-16, like NSTextView.
    #expect(Ghost.strip("blåbær 👍 og", ghost: " og") == "blåbær 👍")
}

@Test func clampsEditsOutOfTheGhost() {
    // Before the ghost: as is.
    #expect(Ghost.clamp(NSRange(location: 2, length: 3), textEnd: 10) == NSRange(location: 2, length: 3))
    #expect(Ghost.clamp(NSRange(location: 10, length: 0), textEnd: 10) == NSRange(location: 10, length: 0))
    // Across the ghost's start: cut at it.
    #expect(Ghost.clamp(NSRange(location: 8, length: 5), textEnd: 10) == NSRange(location: 8, length: 2))
    // Inside the ghost: moved to where it starts.
    #expect(Ghost.clamp(NSRange(location: 12, length: 2), textEnd: 10) == NSRange(location: 10, length: 0))
    #expect(Ghost.clamp(NSRange(location: 0, length: 0), textEnd: 0) == NSRange(location: 0, length: 0))
}

/// A text view wired to a PromptEditor's coordinator, showing text + ghost
/// the way updateNSView does.
@MainActor
private final class Harness {
    final class Box { var text = "" }
    let box = Box()
    var text: String { box.text }
    let tv = EditorTextView()
    let coordinator: PromptEditor.Coordinator

    init(text: String, ghost: String) {
        box.text = text
        let box = self.box
        let binding = Binding<String>(get: { box.text }, set: { box.text = $0 })
        coordinator = PromptEditor.Coordinator(PromptEditor(text: binding, ghost: ghost, placeholder: "",
                                                           onSubmit: {}, onCancel: {}))
        tv.delegate = coordinator
        tv.coordinator = coordinator
        coordinator.textView = tv
        tv.textStorage?.setAttributedString(coordinator.composed())
        coordinator.lastGhost = ghost
        tv.setSelectedRange(NSRange(location: text.utf16.count, length: 0))
    }

    func type(_ s: String) { tv.insertText(s, replacementRange: tv.selectedRange()) }
}

@MainActor @Test func typingWhileDictatingDoesNotTakeTheGhost() {
    let h = Harness(text: "fix the login", ghost: " and the sign")
    h.type("\t")
    #expect(h.text == "fix the login\t")
    #expect(h.tv.string == "fix the login\t and the sign")
    h.type("x")
    #expect(h.text == "fix the login\tx")
}

@MainActor @Test func typingInTheGhostGoesBeforeIt() {
    let h = Harness(text: "fix", ghost: " the bug")
    // Caret clicked into the ghost.
    h.tv.setSelectedRange(NSRange(location: 6, length: 0))
    h.type("!")
    #expect(h.text == "fix!")
    #expect(h.tv.string == "fix! the bug")
    // Select everything and delete: the text goes, the ghost stays dictation's.
    h.tv.setSelectedRange(NSRange(location: 0, length: h.tv.string.utf16.count))
    h.tv.delete(nil)
    #expect(h.text == "")
    #expect(h.tv.string == " the bug")
}

@MainActor @Test func typingWithoutDictationIsPlain() {
    let h = Harness(text: "abc", ghost: "")
    h.type("d")
    #expect(h.text == "abcd")
}

@Test func tabWhileListeningMeansDone() throws {
    func key(_ code: UInt16, _ chars: String, _ mods: NSEvent.ModifierFlags = []) throws -> NSEvent {
        try #require(NSEvent.keyEvent(with: .keyDown, location: .zero, modifierFlags: mods, timestamp: 0,
                                      windowNumber: 0, context: nil, characters: chars,
                                      charactersIgnoringModifiers: chars, isARepeat: false, keyCode: code))
    }
    #expect(Dictation.isDone(try key(48, "\t")))
    #expect(Dictation.isDone(try key(48, "\t", .capsLock)))
    #expect(!Dictation.isDone(try key(48, "\t", .shift)))
    #expect(!Dictation.isDone(try key(36, "\r")))
}
