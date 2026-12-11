import AppKit
import SwiftUI

/// A text box on NSTextView: it grows with the text up to a limit, ⏎ sends,
/// ⇧⏎ makes a new line, Esc cancels, and while you dictate the words it is
/// not sure of yet are shown lighter after the text. Those words are not
/// part of the text: what you type goes before them. macOS's own dictation
/// (Fn Fn) works in it too.
struct PromptEditor: NSViewRepresentable {
    @Binding var text: String
    /// Dictated text that may still change: shown after text, not part of it.
    var ghost: String = ""
    var placeholder: String
    var font: NSFont = .systemFont(ofSize: 17, weight: .regular)
    var minHeight: CGFloat = 26
    var maxHeight: CGFloat = 220
    /// While true the box grows but does not shrink, so words that come
    /// and go while you talk do not make it jump. Set it while dictating.
    var steady: Bool = false
    var focus: Bool = true
    var onSubmit: () -> Void
    var onCancel: () -> Void
    /// Keys the editor does not handle itself, like ⌘1. True: taken.
    var onKey: ((NSEvent) -> Bool)?

    func makeCoordinator() -> Coordinator { Coordinator(self) }

    /// As high as the text at the width offered, between min and max.
    func sizeThatFits(_ proposal: ProposedViewSize, nsView: EditorScroll, context: Context) -> CGSize? {
        let width = proposal.width ?? 400
        let c = context.coordinator
        var height = nsView.textHeight(width: width)
        if steady {
            // Per width: SwiftUI also asks at other widths to lay out.
            height = max(height, c.tallest[width] ?? 0)
            c.tallest[width] = height
        } else {
            c.tallest = [:]
        }
        return CGSize(width: width, height: height)
    }

    func makeNSView(context: Context) -> EditorScroll {
        let scroll = EditorScroll()
        scroll.drawsBackground = false
        scroll.hasVerticalScroller = true
        scroll.autohidesScrollers = true
        scroll.scrollerStyle = .overlay
        scroll.borderType = .noBorder

        let tv = EditorTextView()
        tv.coordinator = context.coordinator
        tv.delegate = context.coordinator
        tv.isRichText = false
        tv.allowsUndo = true
        tv.drawsBackground = false
        tv.font = font
        tv.textColor = .labelColor
        tv.insertionPointColor = NSColor(Theme.lamp)
        tv.textContainerInset = NSSize(width: 0, height: 3)
        tv.textContainer?.lineFragmentPadding = 0
        tv.textContainer?.widthTracksTextView = true
        tv.isVerticallyResizable = true
        tv.isHorizontallyResizable = false
        tv.autoresizingMask = [.width]
        tv.isAutomaticQuoteSubstitutionEnabled = false
        tv.isAutomaticDashSubstitutionEnabled = false
        tv.isAutomaticTextReplacementEnabled = false
        tv.isContinuousSpellCheckingEnabled = false
        tv.isGrammarCheckingEnabled = false
        tv.isAutomaticSpellingCorrectionEnabled = false
        tv.placeholder = placeholder
        tv.placeholderFont = font
        let para = NSMutableParagraphStyle()
        para.lineSpacing = 3
        tv.defaultParagraphStyle = para
        tv.typingAttributes = [.font: font, .foregroundColor: NSColor.labelColor, .paragraphStyle: para]
        scroll.documentView = tv
        context.coordinator.textView = tv
        context.coordinator.scroll = scroll
        if focus {
            DispatchQueue.main.async { tv.window?.makeFirstResponder(tv) }
        }
        return scroll
    }

    func updateNSView(_ scroll: EditorScroll, context: Context) {
        let c = context.coordinator
        c.parent = self
        guard let tv = c.textView else { return }
        tv.placeholder = placeholder
        let shown = c.composed()
        if tv.string != shown.string || c.lastGhost != ghost {
            let sel = tv.selectedRanges
            tv.textStorage?.setAttributedString(shown)
            c.lastGhost = ghost
            if ghost.isEmpty {
                tv.selectedRanges = sel.compactMap { r in
                    let v = r.rangeValue
                    return v.upperBound <= text.utf16.count ? r : NSValue(range: NSRange(location: text.utf16.count, length: 0))
                }
            } else {
                // While dictating, keep the end in view.
                tv.setSelectedRange(NSRange(location: text.utf16.count, length: 0))
                tv.scrollToEndOfDocument(nil)
            }
            tv.needsDisplay = true
        }
        scroll.invalidateIntrinsicContentSize()
    }

    @MainActor
    final class Coordinator: NSObject, NSTextViewDelegate {
        var parent: PromptEditor
        weak var textView: EditorTextView?
        weak var scroll: EditorScroll?
        /// The ghost shown now, after the text.
        var lastGhost = ""
        /// The highest it has been while steady, by width.
        var tallest: [CGFloat: CGFloat] = [:]

        init(_ p: PromptEditor) { parent = p }

        func composed() -> NSAttributedString {
            let para = NSMutableParagraphStyle()
            para.lineSpacing = 3
            let s = NSMutableAttributedString(string: parent.text, attributes: [
                .font: parent.font, .foregroundColor: NSColor.labelColor, .paragraphStyle: para,
            ])
            if !parent.ghost.isEmpty {
                s.append(NSAttributedString(string: parent.ghost, attributes: [
                    .font: parent.font, .foregroundColor: NSColor.secondaryLabelColor, .paragraphStyle: para,
                ]))
            }
            return s
        }

        func textDidChange(_ n: Notification) {
            guard let tv = textView else { return }
            // The ghost is still dictation's: it comes back as final words.
            parent.text = Ghost.strip(tv.string, ghost: lastGhost)
            scroll?.invalidateIntrinsicContentSize()
        }

        /// Edits that reach into the ghost change only the text before it.
        func textView(_ tv: NSTextView, shouldChangeTextIn r: NSRange, replacementString s: String?) -> Bool {
            guard !lastGhost.isEmpty else { return true }
            let end = tv.string.utf16.count - lastGhost.utf16.count
            let kept = Ghost.clamp(r, textEnd: end)
            if kept == r { return true }
            if let s, !(s.isEmpty && kept.length == 0) {
                tv.insertText(s, replacementRange: kept)
                let typed = NSRange(location: kept.location, length: s.utf16.count)
                tv.textStorage?.addAttribute(.foregroundColor, value: NSColor.labelColor, range: typed)
            }
            return false
        }

        func textView(_ tv: NSTextView, doCommandBy sel: Selector) -> Bool {
            switch sel {
            case #selector(NSResponder.insertNewline(_:)):
                if NSEvent.modifierFlags.contains(.shift) || NSEvent.modifierFlags.contains(.option) {
                    tv.insertNewlineIgnoringFieldEditor(nil)
                } else {
                    parent.onSubmit()
                }
                return true
            case #selector(NSResponder.insertLineBreak(_:)), #selector(NSResponder.insertNewlineIgnoringFieldEditor(_:)):
                tv.insertNewlineIgnoringFieldEditor(nil)
                return true
            case #selector(NSResponder.cancelOperation(_:)):
                parent.onCancel()
                return true
            default:
                return false
            }
        }

        var maxHeight: CGFloat { parent.maxHeight }
        var minHeight: CGFloat { parent.minHeight }
    }
}

/// The scroll view's height is the text's, between min and max.
final class EditorScroll: NSScrollView {
    func textHeight(width: CGFloat) -> CGFloat {
        guard let tv = documentView as? EditorTextView, let lm = tv.layoutManager, let tc = tv.textContainer,
              let c = tv.coordinator else { return 26 }
        if width > 0, abs(tc.size.width - width) > 0.5 {
            tc.size = NSSize(width: width, height: .greatestFiniteMagnitude)
        }
        lm.ensureLayout(for: tc)
        var h = lm.usedRect(for: tc).height
        if tv.string.isEmpty { h = max(h, (tv.font ?? .systemFont(ofSize: 17)).boundingRectForFont.height) }
        h += tv.textContainerInset.height * 2
        return ceil(min(max(h, c.minHeight), c.maxHeight))
    }

    override var intrinsicContentSize: NSSize {
        NSSize(width: NSView.noIntrinsicMetric, height: textHeight(width: contentSize.width))
    }
}

final class EditorTextView: NSTextView {
    weak var coordinator: PromptEditor.Coordinator?
    var placeholder = ""
    var placeholderFont: NSFont = .systemFont(ofSize: 17)

    override func keyDown(with event: NSEvent) {
        if let c = coordinator, let k = c.parent.onKey, k(event) { return }
        super.keyDown(with: event)
    }

    override func performKeyEquivalent(with event: NSEvent) -> Bool {
        if let c = coordinator, let k = c.parent.onKey, k(event) { return true }
        return super.performKeyEquivalent(with: event)
    }

    override func draw(_ dirtyRect: NSRect) {
        super.draw(dirtyRect)
        guard string.isEmpty, !placeholder.isEmpty else { return }
        let attrs: [NSAttributedString.Key: Any] = [.font: placeholderFont, .foregroundColor: NSColor.placeholderTextColor]
        NSAttributedString(string: placeholder, attributes: attrs)
            .draw(at: NSPoint(x: textContainerInset.width, y: textContainerInset.height))
    }
}

/// Dictated words shown after the text but not part of it.
enum Ghost {
    /// The text in a box that shows text + ghost, after an edit.
    static func strip(_ shown: String, ghost: String) -> String {
        guard !ghost.isEmpty else { return shown }
        let s = shown as NSString
        guard s.hasSuffix(ghost) else { return shown }
        return s.substring(to: s.length - (ghost as NSString).length)
    }

    /// An edit's range, cut so it ends before the ghost, which starts at textEnd.
    static func clamp(_ r: NSRange, textEnd: Int) -> NSRange {
        let lo = min(r.location, textEnd)
        let hi = min(r.location + r.length, textEnd)
        return NSRange(location: lo, length: max(0, hi - lo))
    }
}
