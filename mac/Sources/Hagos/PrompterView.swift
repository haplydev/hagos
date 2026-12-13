import AppKit
import Observation
import SwiftUI

/// What the prompter holds between openings: the text stays when you close
/// it, so a long dictated idea is not lost to a stray Esc. (⌘S keeps it as
/// a draft on the hub, for later: hagos drafts.)
@MainActor @Observable
final class PrompterModel {
    var text = ""
    var repo: String {
        didSet { UserDefaults.standard.set(repo, forKey: "prompterRepo") }
    }
    var harness: String {
        didSet { UserDefaults.standard.set(harness, forKey: "prompterHarness") }
    }
    var model = ""
    var effort = ""
    var ship: Bool {
        didSet { UserDefaults.standard.set(ship, forKey: "prompterShip") }
    }
    var machine = ""
    var sending = false
    var error: String?
    let dictation = Dictation()

    init() {
        let d = UserDefaults.standard
        repo = d.string(forKey: "prompterRepo") ?? ""
        harness = d.string(forKey: "prompterHarness") ?? ""
        ship = d.bool(forKey: "prompterShip")
    }

    /// The text with what dictation heard so far.
    var full: String {
        let heard = dictation.text
        guard !heard.isEmpty else { return text }
        return Self.join(text, heard)
    }

    /// Commits dictated text into the text.
    func takeDictation() {
        let heard = dictation.final
        guard !heard.isEmpty else { return }
        text = Self.join(text, heard)
        dictation.final = ""
    }

    nonisolated static func join(_ a: String, _ b: String) -> String {
        let b = b.trimmingCharacters(in: .whitespaces)
        if a.isEmpty { return b }
        if b.isEmpty { return a }
        return a.hasSuffix(" ") || a.hasSuffix("\n") ? a + b : a + " " + b
    }
}

struct PrompterView: View {
    @Bindable var model: PrompterModel
    var store: Store
    var close: () -> Void
    var started: (String) -> Void
    /// The text was saved as a draft, to start later.
    var drafted: (String) -> Void = { _ in }

    @State private var hover = false

    private var harnesses: [String] { store.state.kinds.isEmpty ? [store.state.harness].filter { !$0.isEmpty } : store.state.kinds }
    private var harness: String { model.harness.isEmpty || !harnesses.contains(model.harness) ? store.state.harness : model.harness }
    private var choices: Choices? { store.state.choices[harness] }

    var body: some View {
        VStack(spacing: 0) {
            HStack(alignment: .top, spacing: 14) {
                HagosLogo(size: 22, lamp: model.dictation.listening ? Theme.bad : Theme.lamp)
                    .padding(.top, 3)
                    .animation(Theme.snappy, value: model.dictation.listening)
                PromptEditor(
                    text: $model.text,
                    ghost: ghost,
                    placeholder: model.dictation.listening ? "Listening…" : "What should an agent do?",
                    steady: model.dictation.listening,
                    onSubmit: { submit() },
                    onCancel: cancel,
                    onKey: key
                )
                MicButton(dictation: model.dictation) { toggleDictation() }
            }
            .padding(.horizontal, 20)
            .padding(.top, 18)
            .padding(.bottom, 14)

            if model.dictation.listening || isFailed {
                DictationBar(dictation: model.dictation, locale: localeBinding)
                    .padding(.horizontal, 20)
                    .padding(.bottom, 12)
                    .transition(.opacity.combined(with: .move(edge: .top)))
            }

            if let err = model.error {
                Label(err, systemImage: "exclamationmark.triangle.fill")
                    .font(.system(size: 12))
                    .foregroundStyle(Theme.bad)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.horizontal, 20)
                    .padding(.bottom, 10)
                    .transition(.opacity)
            }

            Divider().opacity(0.5)

            HStack(spacing: 6) {
                ChipMenu(icon: "folder", value: model.repo.isEmpty ? "Auto" : short(model.repo),
                         help: "Repo. Auto picks it from the issue ID, else the default repo.") {
                    Button("Auto") { model.repo = "" }
                    Divider()
                    ForEach(store.state.repos, id: \.self) { r in
                        Button(r) { model.repo = r }
                    }
                }
                ChipMenu(icon: "cpu", value: agentLabel, help: "Harness and model") {
                    ForEach(harnesses, id: \.self) { h in
                        Section(h) {
                            Button("Default model") { pick(h, "") }
                            ForEach(store.state.choices[h]?.models ?? [], id: \.self) { m in
                                Button(m) { pick(h, m) }
                            }
                        }
                    }
                }
                if let c = choices, !c.efforts.isEmpty {
                    ChipMenu(icon: "gauge.with.dots.needle.50percent", value: model.effort.isEmpty ? "Effort" : model.effort, help: "Effort") {
                        Button("Default") { model.effort = "" }
                        Divider()
                        ForEach(c.efforts, id: \.self) { e in Button(e) { model.effort = e } }
                    }
                }
                if !store.state.machines.isEmpty {
                    ChipMenu(icon: "server.rack", value: model.machine.isEmpty ? "Any machine" : model.machine, help: "Machine") {
                        Button("Any machine") { model.machine = "" }
                        Divider()
                        ForEach(store.state.machines, id: \.self) { m in Button(m) { model.machine = m } }
                    }
                }
                Spacer(minLength: 8)
                DraftButton(enabled: canSend, action: { submit(draft: true) })
                ShipToggle(on: $model.ship)
                StartButton(sending: model.sending, enabled: canSend, action: { submit() })
            }
            .padding(.horizontal, 14)
            .padding(.vertical, 10)
            .background(.black.opacity(0.12))
        }
        .frame(width: 720)
        .panelSurface(radius: 24)
        .popIn()
        .animation(Theme.snappy, value: model.dictation.listening)
        .animation(Theme.snappy, value: model.error)
        .onChange(of: model.dictation.final) { _, _ in
            // Final words go in the text at once, so you can edit them.
            model.takeDictation()
        }
    }

    private var ghost: String {
        let v = model.dictation.volatile.trimmingCharacters(in: .whitespaces)
        guard !v.isEmpty else { return "" }
        return model.text.isEmpty || model.text.hasSuffix(" ") || model.text.hasSuffix("\n") ? v : " " + v
    }

    private var isFailed: Bool {
        if case .failed = model.dictation.phase { return true }
        return false
    }

    private var localeBinding: Binding<String> {
        Binding(get: { model.dictation.localeID }, set: { id in
            model.dictation.localeID = id
            model.dictation.restart()
        })
    }

    private var canSend: Bool {
        !model.sending && !model.full.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
    }

    /// "claude-code · opus", or only the harness on its default model.
    private var agentLabel: String {
        model.model.isEmpty ? harness : "\(harness) · \(shortModel(model.model))"
    }

    private func pick(_ h: String, _ m: String) {
        if h != harness { model.effort = "" }
        model.harness = h
        model.model = m
    }

    private func short(_ repo: String) -> String { repo.split(separator: "/").last.map(String.init) ?? repo }

    private func shortModel(_ m: String) -> String { m.split(separator: "/").last.map(String.init) ?? m }

    private func toggleDictation() {
        if model.dictation.listening {
            model.dictation.stop()
        } else {
            model.error = nil
            model.dictation.start()
        }
    }

    private func key(_ e: NSEvent) -> Bool {
        let mods = e.modifierFlags.intersection(.deviceIndependentFlagsMask)
        if Dictation.isDone(e), model.dictation.listening {
            model.dictation.stop()
            return true
        }
        if mods == .command, e.charactersIgnoringModifiers == "d" {
            toggleDictation()
            return true
        }
        if mods == .command, e.charactersIgnoringModifiers == "s" { // ⌘S: keep it as a draft
            submit(draft: true)
            return true
        }
        if mods == .command, e.keyCode == 36 { // ⌘⏎: start and open a PR when done
            model.ship = true
            submit()
            return true
        }
        return false
    }

    private func cancel() {
        if model.dictation.listening {
            model.dictation.stop()
            return
        }
        close()
    }

    /// Starts the text, or with draft saves it as a draft.
    private func submit(draft: Bool = false) {
        let go = { draft ? saveDraft() : send() }
        if model.dictation.listening {
            // Stop listening first; send once the last words are in.
            model.dictation.stop()
            Task {
                while model.dictation.phase == .stopping { try? await Task.sleep(for: .milliseconds(40)) }
                model.takeDictation()
                go()
            }
            return
        }
        go()
    }

    /// Saves the text as a draft (hagos drafts): only the idea, no repo,
    /// harness or PR; those are picked when it starts.
    private func saveDraft() {
        let text = model.text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !text.isEmpty, !model.sending else { return }
        model.sending = true
        model.error = nil
        Task {
            let err = await store.saveDraft(text)
            model.sending = false
            if let err {
                model.error = err
            } else {
                model.text = ""
                drafted(text)
            }
        }
    }

    private func send() {
        let text = model.text.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !text.isEmpty, !model.sending else { return }
        model.sending = true
        model.error = nil
        let s = Client.Start(text: text, repo: model.repo, harness: harness, model: model.model,
                             effort: model.effort, ship: model.ship, machine: model.machine)
        Task {
            let err = await store.startWork(s)
            model.sending = false
            if let err {
                model.error = err
            } else {
                model.text = ""
                started(text)
            }
        }
    }
}

/// A capsule that opens a menu: repo, harness, model.
struct ChipMenu<Content: View>: View {
    var icon: String
    var value: String
    var help: String
    @ViewBuilder var content: () -> Content
    @State private var hover = false

    var body: some View {
        Menu {
            content()
        } label: {
            HStack(spacing: 5) {
                Image(systemName: icon).font(.system(size: 10.5, weight: .semibold)).foregroundStyle(.secondary)
                Text(value).font(.system(size: 12, weight: .medium)).lineLimit(1)
                Image(systemName: "chevron.up.chevron.down").font(.system(size: 8, weight: .bold)).foregroundStyle(.tertiary)
            }
            .padding(.horizontal, 9)
            .frame(height: 26)
            .background(Capsule().fill(.primary.opacity(hover ? 0.1 : 0.06)))
            .contentShape(Capsule())
        }
        .menuStyle(.button)
        .buttonStyle(.plain)
        .menuIndicator(.hidden)
        .fixedSize()
        .help(help)
        .onHover { h in withAnimation(.easeOut(duration: 0.12)) { hover = h } }
    }
}

struct ShipToggle: View {
    @Binding var on: Bool
    @State private var hover = false

    var body: some View {
        Button {
            withAnimation(Theme.snappy) { on.toggle() }
        } label: {
            HStack(spacing: 5) {
                Image(systemName: on ? "arrow.triangle.pull" : "arrow.triangle.branch")
                    .font(.system(size: 10.5, weight: .semibold))
                Text(on ? "Open PR" : "No PR").font(.system(size: 12, weight: .medium))
            }
            .foregroundStyle(on ? Theme.done : .secondary)
            .padding(.horizontal, 9)
            .frame(height: 26)
            .background(Capsule().fill(on ? Theme.done.opacity(0.14) : .primary.opacity(hover ? 0.1 : 0.06)))
            .contentShape(Capsule())
        }
        .buttonStyle(.plain)
        .help(on ? "The agent opens a PR when done (⌘⏎ starts with this on)" : "The repo's auto_ship decides")
        .onHover { h in withAnimation(.easeOut(duration: 0.12)) { hover = h } }
    }
}

/// Keeps the text as a draft, to start later (⌘S).
struct DraftButton: View {
    var enabled: Bool
    var action: () -> Void
    @State private var hover = false

    var body: some View {
        Button(action: action) {
            HStack(spacing: 5) {
                Image(systemName: "lightbulb").font(.system(size: 10.5, weight: .semibold))
                Text("Draft").font(.system(size: 12, weight: .medium))
            }
            .foregroundStyle(enabled ? AnyShapeStyle(.secondary) : AnyShapeStyle(.tertiary))
            .padding(.horizontal, 9)
            .frame(height: 26)
            .background(Capsule().fill(.primary.opacity(hover && enabled ? 0.1 : 0.06)))
            .contentShape(Capsule())
        }
        .buttonStyle(.plain)
        .disabled(!enabled)
        .help("Save it as a draft, to start later (⌘S). hagos drafts and the phone have it too.")
        .onHover { h in withAnimation(.easeOut(duration: 0.12)) { hover = h } }
    }
}

struct StartButton: View {
    var sending: Bool
    var enabled: Bool
    var action: () -> Void
    @State private var hover = false

    var body: some View {
        Button(action: action) {
            HStack(spacing: 6) {
                if sending {
                    ProgressView().controlSize(.mini).tint(.black)
                } else {
                    Text("Start").font(.system(size: 12.5, weight: .semibold))
                    Image(systemName: "return").font(.system(size: 10, weight: .bold))
                }
            }
            .foregroundStyle(enabled ? AnyShapeStyle(.black.opacity(0.85)) : AnyShapeStyle(.tertiary))
            .padding(.horizontal, 12)
            .frame(height: 28)
            .background(Capsule().fill(enabled ? AnyShapeStyle(Theme.lamp.opacity(hover ? 1 : 0.92)) : AnyShapeStyle(.primary.opacity(0.07))))
            .shadow(color: Theme.lamp.opacity(enabled ? 0.35 : 0), radius: 8, y: 2)
        }
        .buttonStyle(.plain)
        .disabled(!enabled)
        .onHover { h in withAnimation(.easeOut(duration: 0.12)) { hover = h } }
    }
}

struct MicButton: View {
    var dictation: Dictation
    var action: () -> Void
    @State private var hover = false

    var body: some View {
        let on = dictation.listening
        Button(action: action) {
            ZStack {
                Circle().fill(on ? Theme.bad.opacity(0.18) : .primary.opacity(hover ? 0.1 : 0.05))
                if dictation.phase == .preparing {
                    ProgressView().controlSize(.small)
                } else {
                    Image(systemName: on ? "stop.fill" : "mic.fill")
                        .font(.system(size: on ? 11 : 13, weight: .semibold))
                        .foregroundStyle(on ? Theme.bad : .secondary)
                        .contentTransition(.symbolEffect(.replace))
                }
            }
            .frame(width: 32, height: 32)
            .overlay {
                if on {
                    Circle().strokeBorder(Theme.bad.opacity(0.5), lineWidth: 1)
                        .scaleEffect(1 + CGFloat(dictation.levels.last ?? 0) * 0.35)
                        .animation(.easeOut(duration: 0.1), value: dictation.levels.last)
                }
            }
        }
        .buttonStyle(.plain)
        .help(on ? "Stop (⌘D or ⇥), and keep the text" : "Dictate (⌘D), or hold the shortcut and talk")
        .onHover { h in withAnimation(.easeOut(duration: 0.12)) { hover = h } }
    }
}

/// While you talk: a live meter, the language, and how to stop.
struct DictationBar: View {
    var dictation: Dictation
    @Binding var locale: String

    var body: some View {
        HStack(spacing: 10) {
            if case let .failed(why) = dictation.phase {
                Label(why, systemImage: "mic.slash.fill")
                    .font(.system(size: 12))
                    .foregroundStyle(Theme.bad)
                Spacer()
            } else {
                Waveform(levels: dictation.levels)
                    .frame(width: 120, height: 18)
                Text(dictation.phase == .preparing ? "Getting ready…" : "Listening")
                    .font(.system(size: 12, weight: .medium))
                    .foregroundStyle(.secondary)
                Spacer()
                if Dictation.locales.count > 1 {
                    Picker("", selection: $locale) {
                        ForEach(Dictation.locales, id: \.identifier) { l in
                            Text(l.localizedString(forLanguageCode: l.language.languageCode?.identifier ?? "") ?? l.identifier)
                                .tag(l.identifier)
                        }
                    }
                    .pickerStyle(.segmented)
                    .labelsHidden()
                    .controlSize(.small)
                    .fixedSize()
                    .help("The language to listen for")
                }
                Hint(label: "Send", keys: ["⏎"])
                Hint(label: "Stop", keys: ["⌘D"])
                    .help("Stops listening and keeps the text. ⇥ does the same.")
            }
        }
        .padding(.horizontal, 12)
        .frame(height: 34)
        .background(RoundedRectangle(cornerRadius: 10, style: .continuous).fill(.primary.opacity(0.05)))
    }
}

struct Waveform: View {
    var levels: [Float]

    var body: some View {
        GeometryReader { g in
            let n = levels.count
            let w = g.size.width / CGFloat(n)
            HStack(alignment: .center, spacing: 0) {
                ForEach(0..<n, id: \.self) { i in
                    let v = CGFloat(levels[i])
                    Capsule()
                        .fill(Theme.bad.opacity(0.35 + 0.65 * Double(i) / Double(n)))
                        .frame(width: max(1.5, w - 2), height: max(2, v * g.size.height))
                        .frame(width: w)
                }
            }
            .frame(maxHeight: .infinity)
            .animation(.easeOut(duration: 0.08), value: levels)
        }
    }
}
