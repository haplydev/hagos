import AppKit
import Observation
import SwiftUI

/// The reply panel's state: which agent, its screen, and the draft.
@MainActor @Observable
final class ReplyModel {
    var pane: String
    var screen = Screen()
    var screenError: String?
    var text = ""
    var sending = false
    var error: String?
    /// A key just pressed, to flash its button.
    var pressed: String?
    let dictation = Dictation()
    private var poll: Task<Void, Never>?

    init(pane: String) { self.pane = pane }

    func follow(_ store: Store) {
        poll?.cancel()
        let pane = self.pane
        poll = Task { [weak self] in
            while !Task.isCancelled {
                guard let self else { return }
                do {
                    let s = try await store.client.screen(pane)
                    // Switched to another agent meanwhile: this is old.
                    guard !Task.isCancelled, pane == self.pane else { return }
                    if s != self.screen { self.screen = s }
                    self.screenError = nil
                } catch {
                    guard !Task.isCancelled, pane == self.pane else { return }
                    self.screenError = error.localizedDescription
                }
                try? await Task.sleep(for: .milliseconds(1200))
            }
        }
    }

    func stop() {
        poll?.cancel()
        poll = nil
        if dictation.listening { dictation.stop() }
    }

    func show(_ pane: String, store: Store) {
        guard pane != self.pane else { return }
        self.pane = pane
        screen = Screen()
        text = ""
        error = nil
        follow(store)
    }
}

struct ReplyView: View {
    @Bindable var model: ReplyModel
    var store: Store
    var close: () -> Void
    var focusInHerdr: (Agent) -> Void

    private var agent: Agent? { store.agent(model.pane) }
    private var waiting: [Agent] { store.blocked }

    var body: some View {
        VStack(spacing: 0) {
            header
            TerminalView(lines: model.screen.lines, error: agent == nil ? "This agent has stopped." : model.screenError)
                .frame(height: 300)
                .padding(.horizontal, 12)
            keys
                .padding(.horizontal, 14)
                .padding(.top, 10)
            if model.dictation.listening {
                DictationBar(dictation: model.dictation, locale: Binding(get: { model.dictation.localeID }, set: {
                    model.dictation.localeID = $0
                    model.dictation.restart()
                }))
                .padding(.horizontal, 14)
                .padding(.top, 10)
                .transition(.opacity.combined(with: .move(edge: .top)))
            }
            if let err = model.error {
                Label(err, systemImage: "exclamationmark.triangle.fill")
                    .font(.system(size: 12))
                    .foregroundStyle(Theme.bad)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.horizontal, 16)
                    .padding(.top, 8)
            }
            HStack(alignment: .bottom, spacing: 10) {
                PromptEditor(
                    text: $model.text,
                    ghost: ghost,
                    placeholder: agent?.status == .blocked ? "Answer, or ⌘⏎ to press Enter" : "Reply…",
                    font: .systemFont(ofSize: 14),
                    minHeight: 22,
                    maxHeight: 140,
                    steady: model.dictation.listening,
                    onSubmit: send,
                    onCancel: cancel,
                    onKey: key
                )
                .padding(.vertical, 9)
                .padding(.horizontal, 12)
                .background(RoundedRectangle(cornerRadius: 12, style: .continuous).fill(.primary.opacity(0.06)))
                .overlay(RoundedRectangle(cornerRadius: 12, style: .continuous).strokeBorder(.primary.opacity(0.08), lineWidth: 0.5))
                MicButton(dictation: model.dictation) { toggleDictation() }
                    .padding(.bottom, 4)
            }
            .padding(14)
        }
        .frame(width: 640)
        .panelSurface(radius: 22)
        .popIn()
        .animation(Theme.snappy, value: model.dictation.listening)
        .animation(Theme.snappy, value: model.error)
        .onChange(of: model.dictation.final) { _, new in
            guard !new.isEmpty else { return }
            model.text = PrompterModel.join(model.text, new)
            model.dictation.final = ""
        }
    }

    private var header: some View {
        HStack(spacing: 10) {
            StatusDot(status: agent?.status ?? .unknown, size: 8)
            VStack(alignment: .leading, spacing: 1) {
                HStack(spacing: 6) {
                    Text(agent?.title ?? "Agent").font(.system(size: 14, weight: .semibold))
                    if let a = agent, !a.machine.isEmpty { Tag(text: a.machine, icon: "server.rack") }
                    if let a = agent, a.prNumber > 0 { Tag(text: "#\(a.prNumber)", icon: "arrow.triangle.pull") }
                }
                Text(subtitle).font(.system(size: 11.5)).foregroundStyle(.secondary).lineLimit(1)
            }
            Spacer()
            if waiting.count > 1 || (waiting.count == 1 && waiting[0].pane != model.pane) {
                Pager(waiting: waiting, current: model.pane) { model.show($0.pane, store: store) }
            }
            if let a = agent {
                IconButton(icon: "macwindow", help: "Show it in Herdr") { focusInHerdr(a) }
            }
            IconButton(icon: "xmark", help: "Close (Esc)", action: close)
        }
        .padding(.horizontal, 16)
        .padding(.top, 14)
        .padding(.bottom, 12)
    }

    private var subtitle: String {
        guard let a = agent else { return "gone" }
        let parts = [a.status.label, a.repoShort, a.description.isEmpty ? a.branch : a.description].filter { !$0.isEmpty }
        return parts.joined(separator: " · ")
    }

    private var keys: some View {
        HStack(spacing: 6) {
            ForEach(["1", "2", "3"], id: \.self) { k in
                AgentKey(label: k, hint: "⌘\(k)", pressed: model.pressed == k) { press(k) }
            }
            Spacer().frame(width: 6)
            AgentKey(label: "y", hint: "⌘Y", pressed: model.pressed == "y") { press("y") }
            AgentKey(label: "n", hint: "⌘N", pressed: model.pressed == "n") { press("n") }
            Spacer().frame(width: 6)
            AgentKey(symbol: "arrow.up", hint: "⌘↑", pressed: model.pressed == "up") { press("up") }
            AgentKey(symbol: "arrow.down", hint: "⌘↓", pressed: model.pressed == "down") { press("down") }
            Spacer()
            AgentKey(label: "Esc", hint: "⌘.", pressed: model.pressed == "esc") { press("esc") }
            AgentKey(symbol: "return", hint: "⌘⏎", wide: true, pressed: model.pressed == "enter") { press("enter") }
        }
    }

    private var ghost: String {
        let v = model.dictation.volatile.trimmingCharacters(in: .whitespaces)
        guard !v.isEmpty else { return "" }
        return model.text.isEmpty || model.text.hasSuffix(" ") ? v : " " + v
    }

    private func toggleDictation() {
        if model.dictation.listening { model.dictation.stop() } else { model.dictation.start() }
    }

    private func key(_ e: NSEvent) -> Bool {
        if Dictation.isDone(e), model.dictation.listening {
            model.dictation.stop()
            return true
        }
        let mods = e.modifierFlags.intersection([.command, .option, .control, .shift])
        guard mods == .command else { return false }
        switch e.keyCode {
        case 126: press("up"); return true
        case 125: press("down"); return true
        case 36: press("enter"); return true
        default: break
        }
        switch e.charactersIgnoringModifiers {
        case "1", "2", "3", "4", "y", "n":
            press(e.charactersIgnoringModifiers!)
            return true
        case ".":
            press("esc")
            return true
        case "d":
            toggleDictation()
            return true
        case "]":
            step(1)
            return true
        case "[":
            step(-1)
            return true
        default:
            return false
        }
    }

    private func step(_ d: Int) {
        guard !waiting.isEmpty else { return }
        let i = waiting.firstIndex { $0.pane == model.pane } ?? -1
        let next = waiting[(i + d + waiting.count) % waiting.count]
        model.show(next.pane, store: store)
    }

    private func press(_ k: String) {
        withAnimation(.easeOut(duration: 0.08)) { model.pressed = k }
        Task {
            if let err = await store.press(model.pane, [k]) { model.error = err } else { model.error = nil }
            try? await Task.sleep(for: .milliseconds(160))
            withAnimation(.easeOut(duration: 0.2)) { model.pressed = nil }
            await store.refresh()
        }
    }

    private func cancel() {
        if model.dictation.listening { model.dictation.stop(); return }
        close()
    }

    private func send() {
        if model.dictation.listening {
            model.dictation.stop()
            Task {
                while model.dictation.phase == .stopping { try? await Task.sleep(for: .milliseconds(40)) }
                send()
            }
            return
        }
        let text = model.text.trimmingCharacters(in: .whitespacesAndNewlines)
        // An empty box does nothing: Enter takes the agent's default choice,
        // often "Yes", so it needs its own key (⌘⏎), not a stray ⏎ or a
        // dictation that heard nothing.
        guard !text.isEmpty else { return }
        guard !model.sending else { return }
        model.sending = true
        Task {
            let err = await store.reply(model.pane, text: text)
            model.sending = false
            if let err {
                model.error = err
            } else {
                model.text = ""
                model.error = nil
                // Done here: go to the next agent that needs you, else close.
                if let next = store.blocked.first(where: { $0.pane != model.pane }) {
                    model.show(next.pane, store: store)
                } else {
                    close()
                }
            }
        }
    }
}

/// "2 of 3" with arrows to the other agents that need you.
struct Pager: View {
    var waiting: [Agent]
    var current: String
    var go: (Agent) -> Void

    var body: some View {
        let i = waiting.firstIndex { $0.pane == current }
        HStack(spacing: 2) {
            IconButton(icon: "chevron.left", help: "Previous agent that needs you (⌘[)") { step(-1, i) }
            Text(i.map { "\($0 + 1) of \(waiting.count)" } ?? "\(waiting.count) waiting")
                .font(.system(size: 11, weight: .semibold))
                .foregroundStyle(Theme.blocked)
                .monospacedDigit()
            IconButton(icon: "chevron.right", help: "Next agent that needs you (⌘])") { step(1, i) }
        }
        .padding(.horizontal, 2)
        .background(Capsule().fill(Theme.blocked.opacity(0.1)))
    }

    private func step(_ d: Int, _ i: Int?) {
        let n = waiting.count
        go(waiting[((i ?? -1) + d + n) % n])
    }
}

struct AgentKey: View {
    var label: String = ""
    var symbol: String = ""
    var hint: String
    var wide = false
    var pressed = false
    var action: () -> Void
    @State private var hover = false

    var body: some View {
        Button(action: action) {
            Group {
                if symbol.isEmpty {
                    Text(label).font(.system(size: 12, weight: .semibold, design: .monospaced))
                } else {
                    Image(systemName: symbol).font(.system(size: 11, weight: .semibold))
                }
            }
            .frame(minWidth: wide ? 44 : 28, minHeight: 26)
            .padding(.horizontal, label.count > 1 ? 6 : 0)
            .foregroundStyle(pressed ? .black : .primary)
            .background(
                RoundedRectangle(cornerRadius: 7, style: .continuous)
                    .fill(pressed ? AnyShapeStyle(Theme.blocked) : AnyShapeStyle(.primary.opacity(hover ? 0.12 : 0.07)))
            )
            .overlay(
                RoundedRectangle(cornerRadius: 7, style: .continuous)
                    .strokeBorder(.primary.opacity(0.1), lineWidth: 0.5)
            )
            .overlay(alignment: .bottom) {
                // The key's lower edge, like a real key cap.
                RoundedRectangle(cornerRadius: 7, style: .continuous)
                    .fill(.black.opacity(0.25)).frame(height: 1.5).padding(.horizontal, 2).offset(y: 0.5)
                    .opacity(pressed ? 0 : 1)
            }
            .scaleEffect(pressed ? 0.94 : 1)
        }
        .buttonStyle(.plain)
        .help("Press \(symbol.isEmpty ? label : symbolName) in the agent (\(hint))")
        .onHover { h in withAnimation(.easeOut(duration: 0.1)) { hover = h } }
    }

    private var symbolName: String {
        switch symbol {
        case "arrow.up": "Up"
        case "arrow.down": "Down"
        case "return": "Enter"
        default: symbol
        }
    }
}

/// The agent's terminal: the last lines, in color, scrolled to the end.
struct TerminalView: View {
    var lines: [ScreenLine]
    var error: String?

    var body: some View {
        ZStack {
            RoundedRectangle(cornerRadius: 12, style: .continuous).fill(Color(hex: 0x010409).opacity(0.85))
            if lines.isEmpty {
                if let error {
                    Text(error).font(.system(size: 12)).foregroundStyle(.secondary)
                } else {
                    ProgressView().controlSize(.small)
                }
            } else {
                ScrollViewReader { sv in
                    ScrollView(.vertical) {
                        LazyVStack(alignment: .leading, spacing: 1) {
                            ForEach(Array(lines.suffix(400).enumerated()), id: \.offset) { i, l in
                                TerminalLine(line: l).id(i)
                            }
                            Color.clear.frame(height: 1).id("end")
                        }
                        .padding(12)
                        .textSelection(.enabled)
                    }
                    .scrollIndicators(.automatic)
                    .defaultScrollAnchor(.bottom)
                    .onChange(of: lines) { _, _ in sv.scrollTo("end", anchor: .bottom) }
                }
            }
        }
        .overlay(RoundedRectangle(cornerRadius: 12, style: .continuous).strokeBorder(.white.opacity(0.06), lineWidth: 0.5))
        .environment(\.colorScheme, .dark)
    }
}

struct TerminalLine: View {
    var line: ScreenLine

    var body: some View {
        Text(attributed)
            .font(Theme.mono)
            .lineSpacing(2)
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(.vertical, line.bar.isEmpty ? 0 : 2)
            .background(Color(css: line.bar).map { $0.opacity(0.5) } ?? .clear)
    }

    private var attributed: AttributedString {
        var out = AttributedString()
        for r in line.runs {
            var a = AttributedString(r.t.isEmpty ? " " : r.t)
            a.foregroundColor = Color(css: r.fg) ?? Color(hex: 0xE6EDF3)
            if let bg = Color(css: r.bg) { a.backgroundColor = bg }
            if r.b { a.font = Font.system(size: 11.5, weight: .bold, design: .monospaced) }
            if r.i { a.font = Font.system(size: 11.5, design: .monospaced).italic() }
            if r.u || r.link { a.underlineStyle = .single }
            if r.s { a.strikethroughStyle = .single }
            if r.dim { a.foregroundColor = (Color(css: r.fg) ?? Color(hex: 0xE6EDF3)).opacity(0.55) }
            if r.link, let u = URL(string: r.t.trimmingCharacters(in: .whitespaces)) { a.link = u }
            out += a
        }
        if out.characters.isEmpty { out = AttributedString(" ") }
        return out
    }
}
