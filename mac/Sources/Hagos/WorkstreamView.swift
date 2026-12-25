import AppKit
import SwiftUI

/// The workstreams in the status panel: a card each, with the plan and your
/// go, the lead and the pieces folded in it.
struct WorkstreamsSection: View {
    var store: Store
    var focus: (Agent) -> Void
    var write: (Agent) -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            SectionTitle(text: "Workstreams")
            if !store.state.streamsError.isEmpty {
                Text(store.state.streamsError)
                    .font(.system(size: 11.5))
                    .foregroundStyle(Theme.bad)
                    .fixedSize(horizontal: false, vertical: true)
                    .textSelection(.enabled)
                    .padding(.horizontal, 4)
            }
            ForEach(store.streams) { g in
                StreamCard(group: g, store: store, focus: focus, write: write)
            }
        }
    }
}

struct StreamCard: View {
    var group: StreamGroup
    var store: Store
    var focus: (Agent) -> Void
    var write: (Agent) -> Void
    @State private var hover = false

    private var stream: Workstream { group.stream }
    private var open: Bool { store.openStreams.contains(stream.name) }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            head
            if open {
                Divider().opacity(0.5).padding(.horizontal, 10)
                details
            }
        }
        .background(RoundedRectangle(cornerRadius: 12, style: .continuous)
            .fill(stream.go ? Theme.blocked.opacity(hover ? 0.14 : 0.1) : .primary.opacity(hover ? 0.08 : 0.055)))
        .overlay(RoundedRectangle(cornerRadius: 12, style: .continuous).strokeBorder(.primary.opacity(0.06), lineWidth: 0.5))
    }

    private var head: some View {
        Button { store.toggleStream(stream.name) } label: {
            VStack(alignment: .leading, spacing: 3) {
                HStack(spacing: 6) {
                    Text(stream.name)
                        .font(.system(size: 12.5, weight: .semibold))
                        .lineLimit(1)
                    Tag(text: stream.status, icon: icon, color: stream.go ? Theme.blocked : .secondary)
                        .fixedSize()
                    Spacer(minLength: 4)
                    StatusCounts(agents: group.agents)
                    Image(systemName: "chevron.right")
                        .font(.system(size: 10, weight: .semibold))
                        .foregroundStyle(.tertiary)
                        .rotationEffect(.degrees(open ? 90 : 0))
                }
                Text(stream.goal)
                    .font(.system(size: 11.5))
                    .foregroundStyle(.secondary)
                    .lineLimit(open ? 6 : 1)
                    .multilineTextAlignment(.leading)
                if !state.isEmpty {
                    Text(state)
                        .font(.system(size: 11, weight: .medium))
                        .foregroundStyle(stream.go ? AnyShapeStyle(Theme.blocked) : AnyShapeStyle(.tertiary))
                        .lineLimit(open ? 4 : 1)
                        .multilineTextAlignment(.leading)
                }
            }
            .padding(10)
            .frame(maxWidth: .infinity, alignment: .leading)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityValue(open ? "open" : "closed")
        .onHover { h in withAnimation(.easeOut(duration: 0.1)) { hover = h } }
    }

    private var icon: String {
        switch stream.status {
        case "planning": "list.bullet.clipboard"
        case "paused": "pause.fill"
        default: "arrow.triangle.branch"
        }
    }

    /// "1 of 3 done · Waits for the PR of ..."
    private var state: String {
        [stream.progress, stream.waits.isEmpty ? "" : "Waits for \(stream.waits)"].filter { !$0.isEmpty }.joined(separator: " · ")
    }

    private var details: some View {
        VStack(alignment: .leading, spacing: 8) {
            if stream.planning {
                PlanCard(group: group, store: store, write: write)
            } else if let r = store.goReplies[stream.name] {
                GoReplyText(reply: r).padding(.horizontal, 6)
            }
            VStack(alignment: .leading, spacing: 2) {
                if group.leads.isEmpty {
                    Text(store.leadless.contains(stream.name) ? stream.noLead : "Loading…")
                        .font(.system(size: 11.5))
                        .foregroundStyle(.secondary)
                        .fixedSize(horizontal: false, vertical: true)
                        .textSelection(.enabled)
                        .padding(6)
                }
                ForEach(group.leads) { a in
                    HStack(spacing: 2) {
                        AgentRow(agent: a, lead: true, focus: { focus(a) })
                        IconButton(icon: "bubble.left", help: "Write to the lead") { write(a) }
                    }
                }
                // By place: two pieces can have the same repo and name, when one is gone.
                ForEach(Array(group.work.enumerated()), id: \.offset) { _, w in
                    PieceRow(work: w, focus: focus)
                }
                ForEach(group.others) { a in
                    AgentRow(agent: a, repo: a.repoShort, focus: { focus(a) })
                }
            }
        }
        .padding(.horizontal, 4)
        .padding(.vertical, 8)
    }
}

/// A piece: its agent, or its PR and status when it has none.
struct PieceRow: View {
    var work: StreamGroup.Work
    var focus: (Agent) -> Void

    private var piece: Piece { work.piece }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            if let a = work.agent {
                AgentRow(agent: a, repo: piece.repo, focus: { focus(a) })
            } else if let url = piece.prURL {
                Button { NSWorkspace.shared.open(url) } label: { row }
                    .buttonStyle(.plain)
                    .help("Open the PR")
            } else {
                row
            }
            if !piece.waits.isEmpty {
                Text(piece.waits)
                    .font(.system(size: 11))
                    .foregroundStyle(piece.status == "failed" ? AnyShapeStyle(Theme.bad) : AnyShapeStyle(.tertiary))
                    .lineLimit(3)
                    .padding(.leading, 29) // under the name, after the dot
                    .padding(.bottom, 5)
            }
        }
    }

    private var row: some View {
        HStack(spacing: 8) {
            StatusDot(status: .idle)
            VStack(alignment: .leading, spacing: 2) {
                HStack(spacing: 6) {
                    Text(piece.title).font(.system(size: 12.5, weight: .semibold)).lineLimit(1)
                    Tag(text: piece.repo, icon: "folder")
                    if !piece.machine.isEmpty { Tag(text: piece.machine, icon: "server.rack") }
                    if piece.prNumber > 0 { Tag(text: "#\(piece.prNumber)", icon: "arrow.triangle.pull", color: color) }
                }
                if !piece.task.isEmpty {
                    Text(piece.task).font(.system(size: 11.5)).foregroundStyle(.secondary).lineLimit(1)
                }
            }
            Spacer(minLength: 4)
            Text(piece.status).font(.system(size: 11, weight: .medium)).foregroundStyle(color)
        }
        .padding(6)
        .contentShape(Rectangle())
    }

    private var color: Color {
        switch piece.status {
        case "merged": Color(hex: 0xA371F7)
        case "failed": Theme.bad
        default: .secondary
        }
    }
}

/// The plan of a workstream that has no go yet, with the Go button.
struct PlanCard: View {
    var group: StreamGroup
    var store: Store
    var write: (Agent) -> Void

    private var stream: Workstream { group.stream }

    var body: some View {
        let look = store.plans[stream.name]
        VStack(alignment: .leading, spacing: 9) {
            if let err = look?.error {
                Text(err).font(.system(size: 11.5)).foregroundStyle(Theme.bad)
                    .fixedSize(horizontal: false, vertical: true)
            }
            if let p = look?.plan {
                if p.ready {
                    PlanText(plan: p.plan)
                    if p.truncated {
                        Text("Cut short. The lead’s folder has the rest.").font(.system(size: 11)).foregroundStyle(.tertiary)
                    }
                    actions(p)
                    if let r = store.goReplies[stream.name] { GoReplyText(reply: r) }
                } else {
                    Text("The lead has no plan yet.").font(.system(size: 11.5)).foregroundStyle(.secondary)
                }
            } else if look?.error == nil {
                ProgressView().controlSize(.small).frame(maxWidth: .infinity)
            }
        }
        .padding(10)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(RoundedRectangle(cornerRadius: 10, style: .continuous).fill(.black.opacity(0.22)))
        .padding(.horizontal, 4)
    }

    private func actions(_ plan: WorkstreamPlan) -> some View {
        let asking = store.asking[stream.name] != nil
        let canAnswer = asking && store.canGo(stream)
        return HStack(spacing: 10) {
            // When go is not possible any more, why is what you need to read.
            Text(canAnswer ? "Say go to the plan? The lead starts an agent for each piece." : why)
                .font(.system(size: 11))
                .foregroundStyle(canAnswer ? .primary : .secondary)
                .fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: 0)
            if asking {
                // Cancel is where Go was, so a double click on Go starts nothing.
                goButton("Yes, go") { Task { await store.go(stream) } }
                textButton("Cancel") { store.cancelGo(stream.name) }
                    .frame(minWidth: 60, alignment: .trailing) // wider than Go
            } else {
                if let lead = group.leads.first {
                    textButton("Change…") { write(lead) }
                        .help("Write to the lead what to change")
                }
                goButton("Go") { store.askGo(stream, plan) }
            }
        }
    }

    private func textButton(_ label: String, action: @escaping () -> Void) -> some View {
        Button(label, action: action)
            .buttonStyle(.plain)
            .font(.system(size: 12, weight: .semibold))
            .fixedSize()
    }

    private func goButton(_ label: String, action: @escaping () -> Void) -> some View {
        Button(action: action) {
            HStack(spacing: 5) {
                if store.going.contains(stream.name) {
                    ProgressView().controlSize(.mini)
                } else {
                    Image(systemName: "play.fill").font(.system(size: 9.5))
                }
                Text(label).font(.system(size: 12, weight: .semibold)).fixedSize()
            }
            .foregroundStyle(.black.opacity(0.85))
            .padding(.horizontal, 12)
            .frame(height: 26)
            .background(Capsule().fill(Theme.lamp))
            .opacity(store.canGo(stream) ? 1 : 0.45)
        }
        .buttonStyle(.plain)
        .disabled(!store.canGo(stream))
    }

    private var why: String {
        if store.going.contains(stream.name) { return "Your go is on its way." }
        return switch group.leads.first?.status {
        case .working: "The lead still works on it."
        case .blocked: "The lead asks you something first."
        default: "Nothing starts before you say go."
        }
    }
}

/// What came of your go.
private struct GoReplyText: View {
    var reply: Store.GoReply

    var body: some View {
        Text(reply.text)
            .font(.system(size: 11.5, weight: .medium))
            .foregroundStyle(reply.failed ? Theme.bad : Theme.done)
            .fixedSize(horizontal: false, vertical: true)
            .textSelection(.enabled)
    }
}

/// A plan as text: headings, lists, code, bold and links.
struct PlanText: View {
    var plan: String

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            ForEach(Array(PlanLine.parse(plan).enumerated()), id: \.offset) { _, l in
                line(l)
            }
        }
        .font(.system(size: 12))
        .textSelection(.enabled)
        // The lead wrote the links: only web pages open.
        .environment(\.openURL, OpenURLAction { webURL($0.absoluteString) == nil ? .discarded : .systemAction })
    }

    @ViewBuilder private func line(_ l: PlanLine) -> some View {
        switch l.kind {
        case .blank:
            Color.clear.frame(height: 2)
        case .heading:
            Text(l.inline).font(.system(size: 12.5, weight: .bold)).fixedSize(horizontal: false, vertical: true)
        case .code:
            Text(l.text.isEmpty ? " " : l.text).font(Theme.monoSmall).foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
        case .text:
            Text(l.inline).fixedSize(horizontal: false, vertical: true)
        case let .item(marker, depth):
            HStack(alignment: .firstTextBaseline, spacing: 6) {
                Text(marker).foregroundStyle(.secondary).monospacedDigit()
                Text(l.inline).fixedSize(horizontal: false, vertical: true)
            }
            .padding(.leading, CGFloat(depth) * 12)
        }
    }
}
