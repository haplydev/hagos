import UIKit
import WebKit

/// What a hub's page and the demo's share on the app's side of the bridge.
extension Bridge.Haptic {
    /// Nothing is felt on an iPad, or with System Haptics off.
    @MainActor func play() {
        switch self {
        case .selection: UISelectionFeedbackGenerator().selectionChanged()
        case .impact: UIImpactFeedbackGenerator(style: .light).impactOccurred()
        case .success: UINotificationFeedbackGenerator().notificationOccurred(.success)
        case .error: UINotificationFeedbackGenerator().notificationOccurred(.error)
        }
    }
}

extension WKWebView {
    /// Sends a hagos-shell event. The data goes as an argument, never as
    /// text in the script.
    func sendShellEvent(_ detail: [String: Any]) {
        callAsyncJavaScript("window.dispatchEvent(new CustomEvent('hagos-shell', { detail }))",
                            arguments: ["detail": detail], in: nil, in: .page) { _ in }
    }
}

/// Takes the tap on the status bar for a page that scrolls inside itself.
///
/// UIKit gives that tap to one scroll view, and only when it is not at its
/// top. Scrolling inside the page leaves the web view at its top, and
/// WebKit turns the tap off for the scroll views inside the page.
/// This one sits a little below its own top, behind the web view where
/// no touch reaches it. It refuses to scroll, so it is ready for the next
/// tap. It is as big as the web view, as UIKit looks under the finger
/// (docs/ios-app-plan.md#a-tap-on-the-status-bar).
final class StatusBarTap: UIScrollView, UIScrollViewDelegate {
    private static let below: CGFloat = 10

    /// nil: the tap is not for this view.
    var tapped: (() -> Void)? {
        didSet { scrollsToTop = tapped != nil }
    }

    override init(frame: CGRect) {
        super.init(frame: frame)
        delegate = self
        scrollsToTop = false
        // Else the safe area is an inset, and the view can rest at its top.
        contentInsetAdjustmentBehavior = .never
        showsVerticalScrollIndicator = false
        accessibilityElementsHidden = true
        autoresizingMask = [.flexibleWidth, .flexibleHeight]
    }

    @available(*, unavailable)
    required init?(coder: NSCoder) { fatalError("not in a storyboard") }

    override func layoutSubviews() {
        super.layoutSubviews()
        let size = CGSize(width: bounds.width, height: bounds.height + Self.below)
        if contentSize != size { contentSize = size }
        if contentOffset.y != Self.below { contentOffset = CGPoint(x: 0, y: Self.below) }
    }

    func scrollViewShouldScrollToTop(_ scrollView: UIScrollView) -> Bool {
        tapped?()
        return false
    }
}
