import Foundation

// The workstreams in the watch service's API (internal/phone/workstreams.go),
// and how the status panel groups them.

/// One goal in more repos (hagos workstream), with a lead agent and a piece
/// of the work in each repo.
struct Workstream: Decodable, Equatable, Identifiable {
    var name: String
    var goal: String = ""
    /// planning, active or paused.
    var status: String = ""
    /// What it waits for, for people.
    var waits: String = ""
    /// Its plan waits for your go.
    var go: Bool = false
    /// How many pieces have nothing left to do.
    var done: Int = 0
    var pieces: [Piece] = []
    /// Starts its lead again, in a terminal.
    var leadCommand: String = ""
    /// Hagos starts a lead by itself when something happens to a piece.
    var leadReturns: Bool = false
    /// Something has happened, and a new lead waits for room on this Mac.
    var leadFull: Bool = false

    var id: String { name }
    var planning: Bool { status == "planning" }

    /// "1 of 3 done", or "" with no pieces yet.
    var progress: String { pieces.isEmpty ? "" : "\(done) of \(pieces.count) done" }

    /// What to say when no lead runs.
    var noLead: String {
        var s = "The lead’s agent has stopped. "
        if leadFull {
            s += "This Mac is full. Hagos starts it again when there is room. "
        } else if leadReturns {
            s += "Hagos starts it again when something happens to a piece. "
        }
        guard !leadCommand.isEmpty else { return s.trimmingCharacters(in: .whitespaces) }
        return s + "To start it \(leadReturns ? "now" : "again"), run: \(leadCommand)"
    }

    init(name: String, status: String = "active", go: Bool = false, done: Int = 0, pieces: [Piece] = []) {
        self.name = name
        self.status = status
        self.go = go
        self.done = done
        self.pieces = pieces
    }

    init(from d: Decoder) throws {
        let c = try d.container(keyedBy: K.self)
        name = try c.decode(String.self, forKey: .name)
        func s(_ k: K) -> String { (try? c.decode(String.self, forKey: k)) ?? "" }
        func f(_ k: K) -> Bool { (try? c.decode(Bool.self, forKey: k)) ?? false }
        goal = s(.goal); status = s(.status); waits = s(.waits); leadCommand = s(.leadCommand)
        go = f(.go); leadReturns = f(.leadReturns); leadFull = f(.leadFull)
        done = (try? c.decode(Int.self, forKey: .done)) ?? 0
        pieces = (try? c.decode([Piece].self, forKey: .pieces)) ?? []
    }

    enum K: String, CodingKey { case name, goal, status, waits, go, done, pieces, leadCommand, leadReturns, leadFull }
}

/// One part of a workstream: an agent in one repo.
struct Piece: Decodable, Equatable {
    /// Its worktree. "" while it is queued.
    var name: String = ""
    var repo: String = ""
    var machine: String = ""
    var pane: String = ""
    var task: String = ""
    /// The agent's status, queued, failed, merged, closed or removed.
    var status: String = ""
    /// Its number in the queue.
    var queue: Int = 0
    /// Why it waits, or what went wrong.
    var waits: String = ""
    var pr: String = ""

    var title: String { name.isEmpty ? "Queued #\(queue)" : name }

    /// Its PR on the web. nil for anything that is not a web address.
    var prURL: URL? { webURL(pr) }

    /// 91 for .../pull/91, else 0.
    var prNumber: Int {
        guard let u = prURL, u.pathComponents.count > 2, u.pathComponents[u.pathComponents.count - 2] == "pull" else { return 0 }
        return Int(u.lastPathComponent) ?? 0
    }

    init(name: String = "", repo: String = "", pane: String = "", status: String = "", queue: Int = 0, pr: String = "") {
        self.name = name
        self.repo = repo
        self.pane = pane
        self.status = status
        self.queue = queue
        self.pr = pr
    }

    init(from d: Decoder) throws {
        let c = try d.container(keyedBy: K.self)
        func s(_ k: K) -> String { (try? c.decode(String.self, forKey: k)) ?? "" }
        name = s(.name); repo = s(.repo); machine = s(.machine); pane = s(.pane); task = s(.task)
        status = s(.status); waits = s(.waits); pr = s(.pr)
        queue = (try? c.decode(Int.self, forKey: .queue)) ?? 0
    }

    enum K: String, CodingKey { case name, repo, machine, pane, task, status, queue, waits, pr }
}

/// What the lead wrote: GET /api/workstreams/<name>.
struct WorkstreamPlan: Decodable, Equatable {
    var plan: String = ""
    /// plan is only its start.
    var truncated: Bool = false
    /// When the plan was written. Your go sends it back as it came: read as a
    /// Date it would lose the last digits, and the go would be refused.
    var at: String = ""

    /// There is a plan you can say go to.
    var ready: Bool { !plan.isEmpty && !at.isEmpty }

    init(plan: String = "", at: String = "") {
        self.plan = plan
        self.at = at
    }

    init(from d: Decoder) throws {
        let c = try d.container(keyedBy: K.self)
        plan = (try? c.decode(String.self, forKey: .plan)) ?? ""
        truncated = (try? c.decode(Bool.self, forKey: .truncated)) ?? false
        at = (try? c.decode(String.self, forKey: .at)) ?? ""
    }

    enum K: String, CodingKey { case plan, truncated, at }
}

/// s as an address to open in the browser. nil for file:, other apps' links
/// and what is no address: an agent can have written it.
func webURL(_ s: String) -> URL? {
    guard let u = URL(string: s), ["http", "https"].contains(u.scheme?.lowercased() ?? ""), u.host() != nil else { return nil }
    return u
}

/// A workstream with its agents, for the status list.
struct StreamGroup: Identifiable, Equatable {
    struct Work: Equatable {
        var piece: Piece
        var agent: Agent?
    }

    var stream: Workstream
    var leads: [Agent] = []
    var work: [Work] = []
    /// Agents in no piece: the pieces are looked up less often than the agents.
    var others: [Agent] = []

    var id: String { stream.name }
    var agents: [Agent] { leads + work.compactMap(\.agent) + others }
}

extension Grouping {
    /// The workstreams in the order they came, each with its agents.
    static func byStream(_ streams: [Workstream], _ agents: [Agent]) -> [StreamGroup] {
        streams.map { w in
            let mine = agents.filter { $0.workstream == w.name }
            let pieces = mine.filter { !$0.lead }
            let panes = Set(w.pieces.map(\.pane))
            return StreamGroup(
                stream: w,
                leads: mine.filter(\.lead),
                work: w.pieces.map { p in StreamGroup.Work(piece: p, agent: pieces.first { $0.pane == p.pane }) },
                others: pieces.filter { !panes.contains($0.pane) }.sorted { $0.title < $1.title }
            )
        }
    }

    /// The agents that are in none of streams. One whose workstream has ended
    /// is a normal agent again.
    static func outside(_ streams: [Workstream], _ agents: [Agent]) -> [Agent] {
        let names = Set(streams.map(\.name))
        return agents.filter { !names.contains($0.workstream) }
    }
}

/// A line of a plan, for showing it: plans are markdown, but the panel needs
/// only headings, lists and code.
struct PlanLine: Equatable {
    enum Kind: Equatable {
        case text, heading, code, blank
        /// Its marker (• or 1.), and how deep it is.
        case item(String, Int)
    }

    var kind: Kind
    var text: String = ""

    static func parse(_ plan: String) -> [PlanLine] {
        var out: [PlanLine] = []
        var fence = ""
        for raw in plan.split(omittingEmptySubsequences: false, whereSeparator: \.isNewline) {
            let line = String(raw)
            let body = line.trimmingCharacters(in: .whitespaces)

            if !fence.isEmpty {
                // Only a line with nothing else ends the block, so no text is lost.
                let ends = body.hasPrefix(fence) && body.allSatisfy { $0 == fence.first }
                if ends { fence = "" } else { out.append(PlanLine(kind: .code, text: line)) }
                continue
            }
            if let m = body.prefixMatch(of: #/`{3,}|~{3,}/#) {
                // Backticks later in the line: a code span, not the start of a block.
                let span = m.0.first == "`" && body[m.range.upperBound...].contains("`")
                if !span {
                    fence = String(m.0)
                    continue
                }
            }

            if body.isEmpty {
                if let last = out.last, last.kind != .blank { out.append(PlanLine(kind: .blank)) }
            } else if body.hasPrefix("|") { // a table: its columns line up only in code
                out.append(PlanLine(kind: .code, text: line))
            } else if let m = body.wholeMatch(of: #/#{1,6}\s+(.+)/#) {
                out.append(PlanLine(kind: .heading, text: String(m.1)))
            } else if let m = body.wholeMatch(of: #/([-*+]|\d{1,3}[.)])\s+(.+)/#) {
                let marker = m.1.first?.isNumber == true ? String(m.1) : "•"
                let indent = line.prefix { $0 == " " || $0 == "\t" }.reduce(0) { $0 + ($1 == "\t" ? 4 : 1) }
                out.append(PlanLine(kind: .item(marker, min(indent / 2, 4)), text: String(m.2)))
            } else {
                out.append(PlanLine(kind: .text, text: body))
            }
        }
        if out.last?.kind == .blank { out.removeLast() }
        return out
    }

    /// The text with its bold, code and links.
    var inline: AttributedString {
        let options = AttributedString.MarkdownParsingOptions(interpretedSyntax: .inlineOnlyPreservingWhitespace)
        return (try? AttributedString(markdown: text, options: options)) ?? AttributedString(text)
    }
}
