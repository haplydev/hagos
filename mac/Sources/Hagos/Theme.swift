import AppKit
import SwiftUI

/// The look: the Hagos board (dark slate), its track (near white) and its
/// signal lamp (amber), with the phone app's status colors, so an agent has
/// the same color everywhere.
enum Theme {
    static let lamp = Color(hex: 0xFFB000)
    static let track = Color(hex: 0xE9EDF2)
    static let board = Color(hex: 0x0E1116)
    static let boardTop = Color(hex: 0x1B2028)

    static let blocked = Color(hex: 0x58A6FF)
    static let working = Color(hex: 0xE3A72F)
    static let done = Color(hex: 0x3FB950)
    static let idle = Color.secondary
    static let bad = Color(hex: 0xF85149)

    static func color(_ s: AgentStatus) -> Color {
        switch s {
        case .blocked: blocked
        case .working: working
        case .done: done
        case .idle, .unknown: idle
        }
    }

    static let mono = Font.system(size: 11.5, weight: .regular, design: .monospaced)
    static let monoSmall = Font.system(size: 10.5, weight: .medium, design: .monospaced)

    /// Springs that feel the same in every panel.
    static let snappy = Animation.spring(response: 0.32, dampingFraction: 0.86)
    static let soft = Animation.spring(response: 0.5, dampingFraction: 0.9)
}

extension Color {
    init(hex: UInt32, alpha: Double = 1) {
        self.init(.sRGB,
                  red: Double((hex >> 16) & 0xFF) / 255,
                  green: Double((hex >> 8) & 0xFF) / 255,
                  blue: Double(hex & 0xFF) / 255,
                  opacity: alpha)
    }

    /// #rrggbb from the screen API; nil for anything else.
    init?(css: String) {
        guard css.hasPrefix("#"), css.count == 7, let v = UInt32(css.dropFirst(), radix: 16) else { return nil }
        self.init(hex: v)
    }
}

/// A status dot. A working agent's dot breathes; one that needs you has a
/// halo, like the lamp in the mark.
struct StatusDot: View {
    var status: AgentStatus
    var size: CGFloat = 7
    @State private var on = false

    var body: some View {
        let c = Theme.color(status)
        Circle()
            .fill(c)
            .frame(width: size, height: size)
            .background {
                if status == .blocked {
                    Circle().fill(c.opacity(0.28)).frame(width: size * 2.2, height: size * 2.2)
                        .scaleEffect(on ? 1 : 0.6).opacity(on ? 0.9 : 0.3)
                }
            }
            .opacity(status == .working ? (on ? 1 : 0.45) : 1)
            .onAppear {
                guard status == .working || status == .blocked else { return }
                withAnimation(.easeInOut(duration: status == .working ? 1.1 : 1.4).repeatForever(autoreverses: true)) { on = true }
            }
            .frame(width: size * 2.2, height: size * 2.2)
            .accessibilityLabel(status.label)
    }
}

/// A small key cap, for shortcuts shown in the panels.
struct KeyCap: View {
    var text: String

    var body: some View {
        Text(text)
            .font(.system(size: 10.5, weight: .medium, design: .rounded))
            .foregroundStyle(.secondary)
            .padding(.horizontal, 5)
            .frame(minWidth: 18, minHeight: 17)
            .background(RoundedRectangle(cornerRadius: 4.5, style: .continuous).fill(.primary.opacity(0.07)))
            .overlay(RoundedRectangle(cornerRadius: 4.5, style: .continuous).strokeBorder(.primary.opacity(0.1), lineWidth: 0.5))
    }
}

/// A row of a hint and its keys: "Start ⏎".
struct Hint: View {
    var label: String
    var keys: [String]

    var body: some View {
        HStack(spacing: 4) {
            Text(label).font(.system(size: 11)).foregroundStyle(.tertiary)
            ForEach(keys, id: \.self) { KeyCap(text: $0) }
        }
    }
}

/// The Hagos mark (track that branches off main, and the signal lamp),
/// drawn so it can be the menu bar icon and the panels' logo.
struct HagosMark: Shape {
    func path(in r: CGRect) -> Path {
        // The mark's own grid is 512 wide; the strokes are drawn by the caller.
        let s = min(r.width, r.height) / 512
        let ox = r.midX - 256 * s, oy = r.midY - 256 * s
        func p(_ x: CGFloat, _ y: CGFloat) -> CGPoint { CGPoint(x: ox + x * s, y: oy + y * s) }
        var path = Path()
        path.move(to: p(158, 84))
        path.addLine(to: p(158, 428))
        path.move(to: p(158, 190))
        path.addCurve(to: p(342, 353), control1: p(158, 300), control2: p(342, 243))
        path.addLine(to: p(342, 428))
        return path
    }
}

struct HagosLogo: View {
    var size: CGFloat = 22
    var lamp: Color = Theme.lamp

    var body: some View {
        ZStack {
            HagosMark().stroke(.primary, style: StrokeStyle(lineWidth: size * 52 / 512 * 1.15, lineCap: .butt))
            Circle().fill(lamp)
                .frame(width: size * 84 / 512 * 1.15, height: size * 84 / 512 * 1.15)
                .shadow(color: lamp.opacity(0.7), radius: size * 0.12)
                .position(x: size * 342 / 512, y: size * 139 / 512)
        }
        .frame(width: size, height: size)
    }
}

enum MenuBarIcon {
    /// The menu bar image: the mark as a template (it follows the menu
    /// bar's color), with the lamp lit when something needs you. A lit lamp
    /// makes the image non-template, so the lamp keeps its color.
    static func image(lit: Bool, offline: Bool) -> NSImage {
        let size = NSSize(width: 18, height: 18)
        let img = NSImage(size: size, flipped: true) { rect in
            let s = rect.width / 512
            let ink: NSColor = lit ? .labelColor : .black
            ink.withAlphaComponent(offline ? 0.4 : 1).setStroke()
            let path = NSBezierPath()
            path.lineWidth = 60 * s
            path.move(to: NSPoint(x: 158 * s, y: 70 * s))
            path.line(to: NSPoint(x: 158 * s, y: 442 * s))
            path.move(to: NSPoint(x: 158 * s, y: 190 * s))
            path.curve(to: NSPoint(x: 342 * s, y: 353 * s),
                       controlPoint1: NSPoint(x: 158 * s, y: 300 * s),
                       controlPoint2: NSPoint(x: 342 * s, y: 243 * s))
            path.line(to: NSPoint(x: 342 * s, y: 442 * s))
            path.stroke()
            let r = (lit ? 64 : 50) * s
            let lamp = NSBezierPath(ovalIn: NSRect(x: 342 * s - r, y: 139 * s - r, width: r * 2, height: r * 2))
            if lit {
                NSColor(red: 0.345, green: 0.651, blue: 1, alpha: 1).setFill()
                lamp.fill()
            } else if offline {
                ink.setStroke()
                lamp.lineWidth = 34 * s
                lamp.stroke()
            } else {
                ink.setFill()
                lamp.fill()
            }
            return true
        }
        img.isTemplate = !lit
        img.accessibilityDescription = lit ? "Hagos: something needs you" : "Hagos"
        return img
    }
}
