import AppKit
import SwiftUI

/// The panel under the menu bar icon: machines, then agents by repo.
struct StatusView: View {
    var store: Store
    var newWork: () -> Void
    var open: (Agent) -> Void
    var focus: (Agent) -> Void
    var promptKey: String

    var body: some View {
        VStack(spacing: 0) {
            header
            if let err = store.error {
                OfflineCard(error: err)
                    .padding(.horizontal, 12)
                    .padding(.bottom, 12)
            } else if !store.loaded {
                ProgressView().controlSize(.small).padding(30)
            } else {
                content
            }
            footer
        }
        .frame(width: 400)
        .panelSurface(radius: 20)
        .popIn()
    }

    private var header: some View {
        HStack(spacing: 10) {
            HagosLogo(size: 20, lamp: store.blocked.isEmpty ? Theme.lamp : Theme.blocked)
            VStack(alignment: .leading, spacing: 1) {
                Text("Hagos").font(.system(size: 13.5, weight: .semibold))
                Summary(store: store)
            }
            Spacer()
            Button(action: newWork) {
                HStack(spacing: 5) {
                    Image(systemName: "plus").font(.system(size: 10.5, weight: .bold))
                    Text("New").font(.system(size: 12, weight: .semibold))
                }
                .foregroundStyle(.black.opacity(0.85))
                .padding(.horizontal, 10)
                .frame(height: 26)
                .background(Capsule().fill(Theme.lamp))
            }
            .buttonStyle(.plain)
            .help("New work (\(promptKey))")
        }
        .padding(.horizontal, 16)
        .padding(.top, 14)
        .padding(.bottom, 12)
    }

    @ViewBuilder private var content: some View {
        ScrollView(.vertical) {
            VStack(alignment: .leading, spacing: 14) {
                if !store.starts.isEmpty {
                    VStack(spacing: 6) {
                        ForEach(store.starts) { s in StartRow(item: s) { store.dismissStart(s.id) } }
                    }
                }
                if !store.machines.isEmpty {
                    MachinesStrip(machines: store.machines)
                }
                if store.agents.isEmpty {
                    EmptyAgents(newWork: newWork, promptKey: promptKey)
                } else {
                    ForEach(store.groups) { g in
                        RepoSection(group: g, open: open, focus: focus)
                    }
                }
            }
            .padding(.horizontal, 12)
            .padding(.bottom, 12)
            .animation(Theme.snappy, value: store.state.agents)
            .animation(Theme.snappy, value: store.starts)
        }
        .scrollIndicators(.never)
        .frame(maxHeight: 520)
        .fixedSize(horizontal: false, vertical: true)
    }

    private var footer: some View {
        HStack(spacing: 12) {
            Hint(label: "New", keys: [promptKey])
            Spacer()
            Menu {
                Toggle("Open at login", isOn: LoginItem.binding)
                Button("hagos.dev") { NSWorkspace.shared.open(URL(string: "https://hagos.dev")!) }
                Divider()
                Button("Quit Hagos") { NSApp.terminate(nil) }
            } label: {
                Image(systemName: "ellipsis").font(.system(size: 12, weight: .semibold)).foregroundStyle(.secondary)
                    .frame(width: 22, height: 22)
                    .contentShape(Rectangle())
            }
            .menuStyle(.button)
            .buttonStyle(.plain)
            .menuIndicator(.hidden)
            .fixedSize()
        }
        .padding(.horizontal, 14)
        .frame(height: 36)
        .background(.black.opacity(0.1))
        .overlay(alignment: .top) { Divider().opacity(0.5) }
    }
}

/// "2 need you · 3 working", in the status colors.
struct Summary: View {
    var store: Store

    var body: some View {
        let need = store.blocked.count
        let work = store.working
        let all = store.agents.count
        HStack(spacing: 4) {
            if !store.online {
                Text(store.loaded ? "offline" : "connecting…").foregroundStyle(.secondary)
            } else if all == 0 {
                Text("no agents").foregroundStyle(.secondary)
            } else {
                if need > 0 { Text("\(need) need\(need == 1 ? "s" : "") you").foregroundStyle(Theme.blocked) }
                if need > 0 && work > 0 { Text("·").foregroundStyle(.tertiary) }
                if work > 0 { Text("\(work) working").foregroundStyle(Theme.working) }
                if need == 0 && work == 0 { Text("\(all) agent\(all == 1 ? "" : "s"), all quiet").foregroundStyle(.secondary) }
            }
        }
        .font(.system(size: 11.5, weight: .medium))
        .contentTransition(.numericText())
    }
}

struct MachinesStrip: View {
    var machines: [Machine]

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            SectionTitle(text: machines.count == 1 ? "This Mac" : "Machines")
            if machines.count <= 3 {
                // Few machines: share the row.
                HStack(alignment: .top, spacing: 8) {
                    ForEach(machines) { MachineCard(machine: $0, fill: true) }
                }
            } else {
                ScrollView(.horizontal) {
                    HStack(alignment: .top, spacing: 8) {
                        ForEach(machines) { MachineCard(machine: $0, fill: false) }
                    }
                }
                .scrollIndicators(.never)
                .mask(LinearGradient(stops: [.init(color: .black, location: 0.88), .init(color: .clear, location: 1)],
                                     startPoint: .leading, endPoint: .trailing))
            }
        }
    }
}

struct MachineCard: View {
    var machine: Machine
    var fill = false

    var body: some View {
        VStack(alignment: .leading, spacing: 7) {
            HStack(spacing: 6) {
                Circle().fill(machine.online ? Theme.done : (machine.status == "offline" ? Theme.bad : Theme.working))
                    .frame(width: 6, height: 6)
                Image(systemName: machine.local ? "laptopcomputer" : "server.rack")
                    .font(.system(size: 10.5))
                    .foregroundStyle(.secondary)
                Text(machine.local ? "This Mac" : machine.name)
                    .font(.system(size: 12, weight: .semibold))
                    .lineLimit(1)
            }
            if machine.online {
                HStack(spacing: 8) {
                    Text(agentsText).font(.system(size: 11, weight: .medium)).foregroundStyle(.secondary)
                        .monospacedDigit()
                        .lineLimit(1)
                        .minimumScaleFactor(0.85)
                    Spacer(minLength: 0)
                    LoadBar(pressure: machine.pressure)
                        .frame(width: 34, height: 4)
                        .help(String(format: "Load %.1f on %d CPUs", machine.load, machine.cpus))
                }
            } else {
                Text(machine.status).font(.system(size: 11, weight: .medium)).foregroundStyle(Theme.bad)
            }
        }
        .padding(10)
        .frame(minWidth: fill ? 0 : 132, maxWidth: fill ? .infinity : 132, alignment: .leading)
        .background(RoundedRectangle(cornerRadius: 12, style: .continuous).fill(.primary.opacity(0.055)))
        .overlay(RoundedRectangle(cornerRadius: 12, style: .continuous).strokeBorder(.primary.opacity(0.06), lineWidth: 0.5))
        .help(help)
    }

    private var help: String {
        var parts = [machine.name]
        if machine.working > 0 { parts.append("\(machine.working) working") }
        if !machine.via.isEmpty { parts.append("via \(machine.via)") }
        if !machine.version.isEmpty { parts.append(machine.version) }
        return parts.joined(separator: " · ")
    }

    private var agentsText: String {
        var s = machine.maxAgents > 0 ? "\(machine.agents)/\(machine.maxAgents)" : "\(machine.agents)"
        s += machine.agents == 1 && machine.maxAgents == 0 ? " agent" : " agents"
        return s
    }
}

struct LoadBar: View {
    var pressure: Double

    var body: some View {
        GeometryReader { g in
            ZStack(alignment: .leading) {
                Capsule().fill(.primary.opacity(0.1))
                Capsule().fill(color).frame(width: max(3, g.size.width * min(1, pressure)))
            }
        }
        .animation(Theme.soft, value: pressure)
    }

    private var color: Color { pressure > 0.9 ? Theme.bad : pressure > 0.6 ? Theme.working : Theme.done }
}

struct SectionTitle: View {
    var text: String

    var body: some View {
        Text(text.uppercased())
            .font(.system(size: 10, weight: .semibold))
            .tracking(0.6)
            .foregroundStyle(.tertiary)
            .padding(.horizontal, 4)
    }
}

struct RepoSection: View {
    var group: RepoGroup
    var open: (Agent) -> Void
    var focus: (Agent) -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            HStack(spacing: 6) {
                SectionTitle(text: group.short)
                Spacer()
                ForEach([AgentStatus.blocked, .working, .done, .idle], id: \.self) { s in
                    let n = group.count(s)
                    if n > 0 {
                        Text("\(n)")
                            .font(.system(size: 10, weight: .bold, design: .rounded))
                            .foregroundStyle(s == .idle ? Color.secondary : Theme.color(s))
                            .padding(.horizontal, 5)
                            .frame(minWidth: 16, minHeight: 15)
                            .background(Capsule().fill((s == .idle ? Color.primary : Theme.color(s)).opacity(0.13)))
                            .help("\(n) \(s.label)")
                    }
                }
            }
            .padding(.trailing, 4)
            VStack(spacing: 2) {
                ForEach(group.agents) { a in
                    AgentRow(agent: a, open: { open(a) }, focus: { focus(a) })
                }
            }
        }
    }
}

struct AgentRow: View {
    var agent: Agent
    var open: () -> Void
    var focus: () -> Void
    @State private var hover = false

    var body: some View {
        let blocked = agent.status == .blocked
        Button(action: open) {
            HStack(spacing: 8) {
                StatusDot(status: agent.status)
                VStack(alignment: .leading, spacing: 2) {
                    HStack(spacing: 6) {
                        Text(agent.main ? "main" : agent.title)
                            .font(.system(size: 12.5, weight: .semibold))
                            .lineLimit(1)
                        if !agent.machine.isEmpty {
                            Tag(text: agent.machine, icon: "server.rack")
                        }
                        if agent.prNumber > 0 {
                            Tag(text: "#\(agent.prNumber)", icon: "arrow.triangle.pull", color: prColor)
                        }
                    }
                    Text(subtitle)
                        .font(.system(size: 11.5))
                        .foregroundStyle(.secondary)
                        .lineLimit(1)
                        .truncationMode(.tail)
                }
                Spacer(minLength: 4)
                if hover {
                    IconButton(icon: "macwindow", help: "Show it in Herdr", action: focus)
                        .transition(.opacity)
                    Image(systemName: "chevron.right").font(.system(size: 10, weight: .semibold)).foregroundStyle(.tertiary)
                } else if blocked {
                    Text("Reply").font(.system(size: 11, weight: .semibold)).foregroundStyle(Theme.blocked)
                } else if let t = agent.started {
                    Text(t, format: .relative(presentation: .numeric, unitsStyle: .narrow))
                        .font(.system(size: 10.5, weight: .medium))
                        .foregroundStyle(.tertiary)
                        .monospacedDigit()
                }
            }
            .padding(.horizontal, 6)
            .padding(.vertical, 6)
            .background(
                RoundedRectangle(cornerRadius: 10, style: .continuous)
                    .fill(blocked ? Theme.blocked.opacity(hover ? 0.16 : 0.1) : .primary.opacity(hover ? 0.07 : 0))
            )
            .contentShape(RoundedRectangle(cornerRadius: 10, style: .continuous))
        }
        .buttonStyle(.plain)
        .onHover { h in withAnimation(.easeOut(duration: 0.1)) { hover = h } }
    }

    private var subtitle: String {
        if !agent.description.isEmpty { return agent.description }
        if agent.main { return "main checkout" + (agent.branch.isEmpty || agent.branch == "main" ? "" : " · \(agent.branch)") }
        if !agent.branch.isEmpty { return agent.branch }
        return agent.status.label
    }

    private var prColor: Color {
        switch agent.prStatus.lowercased() {
        case let s where s.contains("merged"): Color(hex: 0xA371F7)
        case let s where s.contains("fail") || s.contains("conflict") || s.contains("changes"): Theme.bad
        case let s where s.contains("pass") || s.contains("approved") || s.contains("ok"): Theme.done
        default: .secondary
        }
    }
}

struct Tag: View {
    var text: String
    var icon: String
    var color: Color = .secondary

    var body: some View {
        HStack(spacing: 3) {
            Image(systemName: icon).font(.system(size: 8.5, weight: .semibold))
            Text(text).font(.system(size: 10, weight: .semibold))
        }
        .foregroundStyle(color)
        .padding(.horizontal, 5)
        .frame(height: 16)
        .background(Capsule().fill(.primary.opacity(0.07)))
    }
}

struct IconButton: View {
    var icon: String
    var help: String
    var action: () -> Void
    @State private var hover = false

    var body: some View {
        Button(action: action) {
            Image(systemName: icon)
                .font(.system(size: 11, weight: .medium))
                .foregroundStyle(hover ? .primary : .secondary)
                .frame(width: 24, height: 22)
                .background(RoundedRectangle(cornerRadius: 6, style: .continuous).fill(.primary.opacity(hover ? 0.1 : 0)))
        }
        .buttonStyle(.plain)
        .help(help)
        .onHover { hover = $0 }
    }
}

struct StartRow: View {
    var item: Store.StartItem
    var dismiss: () -> Void

    var body: some View {
        HStack(spacing: 9) {
            icon.frame(width: 16)
            VStack(alignment: .leading, spacing: 1) {
                Text(item.text).font(.system(size: 12, weight: .medium)).lineLimit(1)
                Text(status).font(.system(size: 11)).foregroundStyle(.secondary).lineLimit(1)
            }
            Spacer()
            if item.job?.finished == true {
                IconButton(icon: "xmark", help: "Hide", action: dismiss)
            }
        }
        .padding(8)
        .background(RoundedRectangle(cornerRadius: 10, style: .continuous).fill(Theme.lamp.opacity(0.08)))
        .overlay(RoundedRectangle(cornerRadius: 10, style: .continuous).strokeBorder(Theme.lamp.opacity(0.18), lineWidth: 0.5))
    }

    @ViewBuilder private var icon: some View {
        switch item.job?.status {
        case "done": Image(systemName: "checkmark.circle.fill").foregroundStyle(Theme.done)
        case "failed": Image(systemName: "xmark.octagon.fill").foregroundStyle(Theme.bad)
        case "queued": Image(systemName: "hourglass").foregroundStyle(Theme.working)
        default: ProgressView().controlSize(.mini)
        }
    }

    private var status: String {
        guard let j = item.job else { return item.message }
        switch j.status {
        case "done": return j.name.isEmpty ? "Started" : "Started \(j.name)"
        case "failed": return lastLine(j.log) ?? "Could not start"
        case "queued": return "Waits in the queue for room"
        default: return lastLine(j.log) ?? "Starting…"
        }
    }

    private func lastLine(_ log: String) -> String? {
        log.split(separator: "\n").last { !$0.trimmingCharacters(in: .whitespaces).isEmpty }.map(String.init)
    }
}

struct EmptyAgents: View {
    var newWork: () -> Void
    var promptKey: String

    var body: some View {
        VStack(spacing: 10) {
            Image(systemName: "moon.stars").font(.system(size: 22)).foregroundStyle(.tertiary)
            Text("No agents running").font(.system(size: 12.5, weight: .medium)).foregroundStyle(.secondary)
            Button("Start one", action: newWork).buttonStyle(.plain).font(.system(size: 12, weight: .semibold))
                .foregroundStyle(Theme.lamp)
            Hint(label: "or press", keys: [promptKey])
        }
        .frame(maxWidth: .infinity)
        .padding(.vertical, 26)
    }
}

struct OfflineCard: View {
    var error: Client.Failure

    var body: some View {
        HStack(alignment: .top, spacing: 10) {
            Image(systemName: "bolt.horizontal.circle").font(.system(size: 18)).foregroundStyle(Theme.working)
            VStack(alignment: .leading, spacing: 3) {
                Text(error == .noKey ? "Not set up yet" : "Can't reach Hagos").font(.system(size: 12.5, weight: .semibold))
                Text(error.localizedDescription).font(.system(size: 11.5)).foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                    .textSelection(.enabled)
            }
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(RoundedRectangle(cornerRadius: 12, style: .continuous).fill(Theme.working.opacity(0.08)))
    }
}
