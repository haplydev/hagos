import AppKit
import SwiftUI

/// A hosting view that makes its window follow its size. Content that
/// comes after the panel opened (the machines, the usage, a new agent)
/// would else be cut off: a window does not grow by itself for its
/// content view's intrinsic size.
final class FittingHostingView: NSHostingView<AnyView> {
    private var fitting = false

    override func invalidateIntrinsicContentSize() {
        super.invalidateIntrinsicContentSize()
        guard !fitting else { return }
        fitting = true
        // After this layout pass: asking for the size inside it lays out again.
        DispatchQueue.main.async { [weak self] in
            guard let self else { return }
            self.fitting = false
            self.fitWindow()
        }
    }

    func fitWindow() {
        guard let w = window, w.isVisible else { return }
        let size = fittingSize
        guard size.width > 0, size.height > 0, size != w.frame.size else { return }
        // FloatingPanel keeps the top edge where it is.
        w.setFrame(NSRect(origin: w.frame.origin, size: size), display: true)
    }
}

/// A floating panel with SwiftUI in it: no title bar, above other windows,
/// on every Space, and it takes the keyboard without making Hagos the
/// active app (like Spotlight), so the app you were in stays in front.
/// Its top edge stays put while its content grows or shrinks.
final class FloatingPanel: NSPanel {
    /// Called when the panel loses the keyboard: a click outside, or another app.
    var onResign: (() -> Void)?
    /// Esc, when no view inside took it.
    var onCancel: (() -> Void)?
    /// The y of the top edge to keep, in screen coordinates.
    var pinnedTop: CGFloat?

    private let host = FittingHostingView(rootView: AnyView(EmptyView()))

    init() {
        super.init(contentRect: NSRect(x: 0, y: 0, width: 600, height: 200),
                   styleMask: [.borderless, .nonactivatingPanel, .fullSizeContentView],
                   backing: .buffered, defer: true)
        isFloatingPanel = true
        level = .floating
        collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .transient]
        isMovableByWindowBackground = false
        backgroundColor = .clear
        isOpaque = false
        hasShadow = false // SwiftUI draws a softer one
        hidesOnDeactivate = false
        canHide = false // else a panel you open after ⌘H brings the hidden window back too
        animationBehavior = .none
        isReleasedWhenClosed = false
        host.sizingOptions = [.intrinsicContentSize]
        host.safeAreaRegions = []
        contentView = host
    }

    /// Puts a new view in the panel. A new view each time it opens, so
    /// its state and its pop-in start over.
    func setRoot<V: View>(_ view: V) {
        host.rootView = AnyView(view)
    }

    override var canBecomeKey: Bool { true }
    override var canBecomeMain: Bool { false }

    override func resignKey() {
        super.resignKey()
        if ProcessInfo.processInfo.environment["HAGOS_MAC_DEBUG"] != nil { NSLog("panel resignKey") }
        onResign?()
    }

    override func cancelOperation(_ sender: Any?) {
        onCancel?()
    }

    /// The menus are the window's: ⌘Q, ⌘W or ⌘R in a panel must not quit
    /// Hagos, or close or reload the page behind it. Only Edit works here.
    override func performKeyEquivalent(with event: NSEvent) -> Bool {
        if super.performKeyEquivalent(with: event) { return true }
        guard event.type == .keyDown, event.modifierFlags.contains(.command), !Self.isEdit(event) else { return false }

        // To the text box, as without menus: ⌘← and the like.
        if let focused = firstResponder, focused !== self { focused.keyDown(with: event) }
        return true
    }

    /// The end of the chain, for a key no view took. NSWindow would ask
    /// performKeyEquivalent again, which sends it here again, without end.
    override func keyDown(with event: NSEvent) {
        if !event.modifierFlags.contains(.command) { super.keyDown(with: event) }
    }

    /// Undo, redo, cut, copy, paste and select all.
    private static func isEdit(_ event: NSEvent) -> Bool {
        let extra = event.modifierFlags.intersection([.shift, .option, .control])
        // Not charactersIgnoringModifiers: in Cyrillic layouts only ⌘ gives the Latin letter.
        let key = event.characters?.lowercased() ?? ""
        return key == "z" ? extra.isSubset(of: .shift) : extra.isEmpty && ["x", "c", "v", "a"].contains(key)
    }

    override func setFrame(_ frameRect: NSRect, display flag: Bool) {
        super.setFrame(pinned(frameRect), display: flag)
    }

    override func setFrame(_ frameRect: NSRect, display displayFlag: Bool, animate animateFlag: Bool) {
        super.setFrame(pinned(frameRect), display: displayFlag, animate: animateFlag)
    }

    /// We place the panel ourselves. The window is taller than the card, for
    /// the shadow, so under the menu bar icon its top edge is up in the menu
    /// bar. AppKit moves such a window down out of the menu bar just after it
    /// shows, and the card jumps. Keep it where we put it.
    override func constrainFrameRect(_ frameRect: NSRect, to screen: NSScreen?) -> NSRect { frameRect }

    private func pinned(_ r: NSRect) -> NSRect {
        guard let top = pinnedTop else { return r }
        var r = r
        r.origin.y = top - r.height
        return r
    }

    /// Shows the panel with its top-left at origin (screen coordinates,
    /// top-left) and fades it in.
    func present(topLeft: NSPoint) {
        pinnedTop = topLeft.y
        let size = contentView?.fittingSize ?? frame.size
        setFrame(NSRect(x: topLeft.x, y: topLeft.y - size.height, width: size.width, height: size.height), display: true)
        alphaValue = 0
        makeKeyAndOrderFront(nil)
        if ProcessInfo.processInfo.environment["HAGOS_MAC_DEBUG"] != nil { NSLog("present window=\(windowNumber) \(frame)") }
        NSAnimationContext.runAnimationGroup { ctx in
            ctx.duration = 0.14
            ctx.timingFunction = CAMediaTimingFunction(name: .easeOut)
            animator().alphaValue = 1
        }
    }

    func dismiss(then: (() -> Void)? = nil) {
        guard isVisible else { then?(); return }
        NSAnimationContext.runAnimationGroup({ ctx in
            ctx.duration = 0.12
            ctx.timingFunction = CAMediaTimingFunction(name: .easeIn)
            animator().alphaValue = 0
        }, completionHandler: { [weak self] in
            self?.orderOut(nil)
            self?.alphaValue = 1
            then?()
        })
    }

    /// The screen with the mouse: where you are working.
    static var activeScreen: NSScreen {
        let p = NSEvent.mouseLocation
        return NSScreen.screens.first { NSMouseInRect(p, $0.frame, false) } ?? NSScreen.main ?? NSScreen.screens[0]
    }
}

/// The panels' surface: Liquid Glass on a rounded card, with a hairline and
/// a soft shadow.
struct PanelSurface: ViewModifier {
    var radius: CGFloat = 22

    func body(content: Content) -> some View {
        content
            // The content, not the glass: clipping the glass cuts its edge off at the corners.
            .clipShape(RoundedRectangle(cornerRadius: radius, style: .continuous))
            .background {
                // The board under the glass: deep, like the mark's tile.
                RoundedRectangle(cornerRadius: radius, style: .continuous)
                    .fill(LinearGradient(colors: [Theme.boardTop.opacity(0.55), Theme.board.opacity(0.7)],
                                         startPoint: .top, endPoint: .bottom))
            }
            .glassEffect(.regular.tint(Theme.board.opacity(0.35)), in: RoundedRectangle(cornerRadius: radius, style: .continuous))
            .overlay {
                RoundedRectangle(cornerRadius: radius, style: .continuous)
                    .strokeBorder(LinearGradient(colors: [.white.opacity(0.2), .white.opacity(0.04)],
                                                 startPoint: .top, endPoint: .bottom), lineWidth: 0.75)
            }
            // Blur and offset stay inside the padding, or the window's edge cuts the shadow off straight.
            .shadow(color: .black.opacity(0.45), radius: 13, y: 8)
            .shadow(color: .black.opacity(0.25), radius: 3, y: 1)
            // Dark always: the Hagos board, and status colors that read on it.
            .environment(\.colorScheme, .dark)
            // Room for the shadow inside the window, which has none of its own.
            .padding(36)
    }
}

extension View {
    func panelSurface(radius: CGFloat = 22) -> some View { modifier(PanelSurface(radius: radius)) }
}

/// Pops in like a sheet: a little scale and fade, once.
struct PopIn: ViewModifier {
    @State private var shown = false

    func body(content: Content) -> some View {
        content
            .scaleEffect(shown ? 1 : 0.965, anchor: .top)
            .opacity(shown ? 1 : 0)
            .onAppear { withAnimation(Theme.snappy) { shown = true } }
    }
}

extension View {
    func popIn() -> some View { modifier(PopIn()) }
}
