import Foundation

// What the watch service's API sends (internal/phone). Fields the app does
// not use are left out; every field has a default, so an older or newer
// watch service does not break decoding.

struct AppState: Decodable, Equatable {
    /// The Mac is busy: something here is from its last look, so an agent
    /// that is not in here can still run.
    var old: Bool = false
    var agents: [Agent] = []
    var repos: [String] = []
    var defaultRepo: String = ""
    var kinds: [String] = []
    var choices: [String: Choices] = [:]
    var harness: String = ""
    var jobs: [Job] = []
    var machines: [String] = []
    /// The workstreams that have not ended, oldest first.
    var workstreams: [Workstream] = []
    /// Why the workstreams could not be read.
    var streamsError: String = ""

    init() {}

    init(from d: Decoder) throws {
        let c = try d.container(keyedBy: K.self)
        old = (try? c.decode(Bool.self, forKey: .old)) ?? false
        agents = (try? c.decode([Agent].self, forKey: .agents)) ?? []
        repos = (try? c.decode([String].self, forKey: .repos)) ?? []
        defaultRepo = (try? c.decode(String.self, forKey: .defaultRepo)) ?? ""
        kinds = (try? c.decode([String].self, forKey: .kinds)) ?? []
        choices = (try? c.decode([String: Choices].self, forKey: .choices)) ?? [:]
        harness = (try? c.decode(String.self, forKey: .harness)) ?? ""
        jobs = (try? c.decode([Job].self, forKey: .jobs)) ?? []
        machines = (try? c.decode([String].self, forKey: .machines)) ?? []
        workstreams = (try? c.decode([Workstream].self, forKey: .workstreams)) ?? []
        streamsError = (try? c.decode(String.self, forKey: .streamsError)) ?? ""
    }

    enum K: String, CodingKey { case old, agents, repos, defaultRepo, kinds, choices, harness, jobs, machines, workstreams, streamsError }
}

struct Choices: Decodable, Equatable {
    var models: [String] = []
    var efforts: [String] = []

    init(from d: Decoder) throws {
        let c = try d.container(keyedBy: K.self)
        models = (try? c.decode([String].self, forKey: .models)) ?? []
        efforts = (try? c.decode([String].self, forKey: .efforts)) ?? []
    }

    enum K: String, CodingKey { case models, efforts }
}

enum AgentStatus: String, Equatable, CaseIterable {
    case blocked, working, done, idle, unknown

    init(raw: String) { self = AgentStatus(rawValue: raw) ?? .unknown }

    var label: String {
        switch self {
        case .blocked: "needs you"
        case .working: "working"
        case .done: "done"
        case .idle: "idle"
        case .unknown: "unknown"
        }
    }

    /// Order in lists: what needs you first.
    var rank: Int {
        switch self {
        case .blocked: 0
        case .working: 1
        case .done: 2
        case .idle: 3
        case .unknown: 4
        }
    }
}

struct Agent: Decodable, Equatable, Identifiable {
    var pane: String
    var name: String = ""
    var repo: String = ""
    var branch: String = ""
    var kind: String = ""
    var statusRaw: String = ""
    var description: String = ""
    var review: String = ""
    var url: String = ""
    var pr: String = ""
    var prNumber: Int = 0
    var prStatus: String = ""
    var main: Bool = false
    var started: Date?
    var issue: String = ""
    var machine: String = ""
    /// The workstream it works in, also one that ended.
    var workstream: String = ""
    /// It leads the workstream.
    var lead: Bool = false

    var id: String { pane }
    var status: AgentStatus { AgentStatus(raw: statusRaw) }

    /// The repo's short name: hagos for haplydev/hagos.
    var repoShort: String { repo.split(separator: "/").last.map(String.init) ?? repo }

    /// What to call the agent: its worktree's folder, else the branch.
    var title: String { name.isEmpty ? branch : name }

    /// The name hagos go finds it by: repo/name, as a bare name can be a
    /// worktree in more than one repo. On another machine, with @machine.
    var goName: String {
        let n = repoShort.isEmpty ? title : "\(repoShort)/\(title)"
        return machine.isEmpty ? n : "\(n)@\(machine)"
    }

    init(pane: String, name: String = "", repo: String = "", status: String = "idle", description: String = "", machine: String = "",
         workstream: String = "", lead: Bool = false) {
        self.pane = pane
        self.name = name
        self.repo = repo
        self.statusRaw = status
        self.description = description
        self.machine = machine
        self.workstream = workstream
        self.lead = lead
    }

    init(from d: Decoder) throws {
        let c = try d.container(keyedBy: K.self)
        pane = try c.decode(String.self, forKey: .pane)
        func s(_ k: K) -> String { (try? c.decode(String.self, forKey: k)) ?? "" }
        name = s(.name); repo = s(.repo); branch = s(.branch); kind = s(.kind)
        statusRaw = s(.status); description = s(.description); review = s(.review)
        url = s(.url); pr = s(.pr); prStatus = s(.prStatus); issue = s(.issue); machine = s(.machine)
        prNumber = (try? c.decode(Int.self, forKey: .prNumber)) ?? 0
        main = (try? c.decode(Bool.self, forKey: .main)) ?? false
        workstream = s(.workstream)
        lead = (try? c.decode(Bool.self, forKey: .lead)) ?? false
        started = ISO8601DateFormatter().date(from: s(.started))
    }

    enum K: String, CodingKey {
        case pane, name, repo, branch, kind, status, description, review, url, pr, prNumber, prStatus, main, started, issue, machine,
             workstream, lead
    }
}

struct Job: Decodable, Equatable, Identifiable {
    var id: String
    var text: String = ""
    var repo: String = ""
    var status: String = ""
    var log: String = ""
    var name: String = ""
    var loop: String = ""

    init(from d: Decoder) throws {
        let c = try d.container(keyedBy: K.self)
        id = try c.decode(String.self, forKey: .id)
        func s(_ k: K) -> String { (try? c.decode(String.self, forKey: k)) ?? "" }
        text = s(.text); repo = s(.repo); status = s(.status); log = s(.log); name = s(.name); loop = s(.loop)
    }

    enum K: String, CodingKey { case id, text, repo, status, log, name, loop }

    var finished: Bool { status == "done" || status == "failed" || status == "queued" }
}

struct StartReply: Decodable {
    var id: String
    var message: String
}

struct Machine: Decodable, Equatable, Identifiable {
    var name: String
    var local: Bool = false
    var status: String = ""
    var via: String = ""
    var agents: Int = 0
    var working: Int = 0
    var maxAgents: Int = 0
    var maxWorking: Int = 0
    var load: Double = 0
    var cpus: Int = 0
    var version: String = ""
    var repos: [String] = []

    var id: String { name }
    var online: Bool { status == "online" }

    /// The load per CPU, 0...1 and more when overloaded.
    var pressure: Double { cpus > 0 ? load / Double(cpus) : 0 }

    init(name: String, local: Bool = false, status: String = "online", agents: Int = 0, working: Int = 0, load: Double = 0, cpus: Int = 0) {
        self.name = name
        self.local = local
        self.status = status
        self.agents = agents
        self.working = working
        self.load = load
        self.cpus = cpus
    }

    init(from d: Decoder) throws {
        let c = try d.container(keyedBy: K.self)
        name = try c.decode(String.self, forKey: .name)
        func s(_ k: K) -> String { (try? c.decode(String.self, forKey: k)) ?? "" }
        func i(_ k: K) -> Int { (try? c.decode(Int.self, forKey: k)) ?? 0 }
        local = (try? c.decode(Bool.self, forKey: .local)) ?? false
        status = s(.status); via = s(.via); version = s(.version)
        agents = i(.agents); working = i(.working); maxAgents = i(.maxAgents); maxWorking = i(.maxWorking); cpus = i(.cpus)
        load = (try? c.decode(Double.self, forKey: .load)) ?? 0
        repos = (try? c.decode([String].self, forKey: .repos)) ?? []
    }

    enum K: String, CodingKey { case name, local, status, via, agents, working, maxAgents, maxWorking, load, cpus, version, repos }
}

struct MachinesReply: Decodable {
    var machines: [Machine]
}

/// GET /api/usage: how much of each subscription's limits is used, as
/// hagos usage shows it at the top.
struct UsageReply: Decodable, Equatable {
    var plans: [UsagePlan] = []
    /// What to do when Claude Code's limits are not seen yet.
    var hint: String = ""

    init() {}

    init(from d: Decoder) throws {
        let c = try d.container(keyedBy: K.self)
        plans = (try? c.decode([UsagePlan].self, forKey: .plans)) ?? []
        hint = (try? c.decode(String.self, forKey: .hint)) ?? ""
    }

    enum K: String, CodingKey { case plans, hint }

    /// The windows of all plans, shortest first: the columns.
    var windows: [UsageWindow.Column] {
        var seen: [String: String] = [:]
        for p in plans { for w in p.windows where seen[w.name] == nil { seen[w.name] = w.title } }
        return seen.map { UsageWindow.Column(name: $0.key, title: $0.value) }
            .sorted { ($0.minutes, $0.name) < ($1.minutes, $1.name) }
    }
}

struct UsagePlan: Decodable, Equatable, Identifiable {
    var tool: String = ""
    var title: String
    /// For people: near the limit, limit reached. "" when all is well.
    var status: String = ""
    var limited: Bool = false
    var seen: Date?
    var windows: [UsageWindow] = []

    var id: String { tool + "\u{0}" + title }

    init(from d: Decoder) throws {
        let c = try d.container(keyedBy: K.self)
        func s(_ k: K) -> String { (try? c.decode(String.self, forKey: k)) ?? "" }
        tool = s(.tool); title = s(.title); status = s(.status)
        if title.isEmpty { title = tool }
        limited = (try? c.decode(Bool.self, forKey: .limited)) ?? false
        seen = parseTime(s(.seen))
        windows = (try? c.decode([UsageWindow].self, forKey: .windows)) ?? []
    }

    enum K: String, CodingKey { case tool, title, status, limited, seen, windows }

    func window(_ name: String) -> UsageWindow? { windows.first { $0.name == name } }
}

struct UsageWindow: Decodable, Equatable {
    var name: String
    var title: String = ""
    /// Percent used; can be over 100.
    var used: Double = 0
    var resetsAt: Date?

    init(name: String, title: String = "", used: Double, resetsAt: Date? = nil) {
        self.name = name
        self.title = title.isEmpty ? name : title
        self.used = used
        self.resetsAt = resetsAt
    }

    init(from d: Decoder) throws {
        let c = try d.container(keyedBy: K.self)
        name = (try? c.decode(String.self, forKey: .name)) ?? ""
        title = (try? c.decode(String.self, forKey: .title)) ?? ""
        if title.isEmpty { title = name }
        used = (try? c.decode(Double.self, forKey: .used)) ?? 0
        resetsAt = parseTime((try? c.decode(String.self, forKey: .resetsAt)) ?? "")
    }

    enum K: String, CodingKey { case name, title, used, resetsAt }

    /// Whether the window started over since the limits were seen: then
    /// nothing of it is used yet.
    func reset(at now: Date) -> Bool { resetsAt.map { $0 < now } ?? false }

    /// What is used at now, in percent, 0...999: a number out of all
    /// reason must not break the panel.
    func used(at now: Date) -> Double {
        guard !reset(at: now), used.isFinite else { return 0 }
        return min(max(used, 0), 999)
    }

    /// The bar's color: green, then yellow from 70%, red from 90%, as in
    /// hagos usage.
    enum Level { case ok, high, full }

    static func level(_ used: Double) -> Level { used >= 90 ? .full : used >= 70 ? .high : .ok }

    /// A column of the usage grid: one window, like 5 hours.
    struct Column: Equatable, Identifiable {
        var name: String
        var title: String
        var id: String { name }
        var minutes: Int { UsageWindow.minutes(name) }
    }

    /// The length of a window named like 5h or 7d, for sorting. Names it
    /// does not know go last.
    static func minutes(_ name: String) -> Int {
        guard let unit = name.last, let n = Int(name.dropLast()) else { return Int.max }
        switch unit {
        case "d": return n * 1440
        case "h": return n * 60
        case "m": return n
        default: return Int.max
        }
    }
}

/// When a limit resets, short, as hagos usage writes it: 16:00 today,
/// Thu 12:00 within a week, else Dec 2 14:05.
func shortWhen(_ t: Date, now: Date = Date(), calendar: Calendar = .current, locale: Locale = .current) -> String {
    let f = DateFormatter()
    f.calendar = calendar
    f.timeZone = calendar.timeZone
    f.locale = locale
    if calendar.isDate(t, inSameDayAs: now) {
        f.setLocalizedDateFormatFromTemplate("jmm")
    } else if abs(t.timeIntervalSince(now)) < 6 * 86400 {
        f.setLocalizedDateFormatFromTemplate("EEEjmm")
    } else {
        f.setLocalizedDateFormatFromTemplate("MMMdjmm")
    }
    return f.string(from: t)
}

/// A time as Go writes it in JSON (RFC 3339, with or without fractions of
/// a second). nil when empty or not a time.
func parseTime(_ s: String) -> Date? {
    guard !s.isEmpty else { return nil }
    let f = ISO8601DateFormatter()
    f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
    if let d = f.date(from: s) { return d }
    f.formatOptions = [.withInternetDateTime]
    return f.date(from: s)
}

/// One line of an agent's terminal, as the phone gets it.
struct ScreenLine: Decodable, Equatable {
    var runs: [ScreenRun] = []
    var bar: String = ""

    init(from d: Decoder) throws {
        let c = try d.container(keyedBy: K.self)
        runs = (try? c.decode([ScreenRun].self, forKey: .runs)) ?? []
        bar = (try? c.decode(String.self, forKey: .bar)) ?? ""
    }

    enum K: String, CodingKey { case runs, bar }

    var text: String { runs.map(\.t).joined() }
}

struct ScreenRun: Decodable, Equatable {
    var t: String = ""
    var fg: String = ""
    var bg: String = ""
    var b: Bool = false
    var dim: Bool = false
    var i: Bool = false
    var u: Bool = false
    var s: Bool = false
    var link: Bool = false

    init(from d: Decoder) throws {
        let c = try d.container(keyedBy: K.self)
        func s(_ k: K) -> String { (try? c.decode(String.self, forKey: k)) ?? "" }
        func f(_ k: K) -> Bool { (try? c.decode(Bool.self, forKey: k)) ?? false }
        t = s(.t); fg = s(.fg); bg = s(.bg)
        b = f(.b); dim = f(.dim); i = f(.i); u = f(.u); self.s = f(.s); link = f(.link)
    }

    enum K: String, CodingKey { case t, fg, bg, b, dim, i, u, s, link }
}

struct Screen: Decodable, Equatable {
    var status: String = ""
    var lines: [ScreenLine] = []

    init() {}

    init(from d: Decoder) throws {
        let c = try d.container(keyedBy: K.self)
        status = (try? c.decode(String.self, forKey: .status)) ?? ""
        lines = (try? c.decode([ScreenLine].self, forKey: .lines)) ?? []
    }

    enum K: String, CodingKey { case status, lines }
}

/// A repo and its agents, for the status list.
struct RepoGroup: Identifiable, Equatable {
    var repo: String
    var agents: [Agent]
    var id: String { repo }

    var short: String { repo.split(separator: "/").last.map(String.init) ?? repo }

    func count(_ s: AgentStatus) -> Int { agents.filter { $0.status == s }.count }
}

enum Grouping {
    /// Groups agents by repo: repos with an agent that needs you first, then
    /// by name. In a repo: needs you, working, done, idle, then by name.
    static func byRepo(_ agents: [Agent]) -> [RepoGroup] {
        var groups: [String: [Agent]] = [:]
        for a in agents {
            groups[a.repo.isEmpty ? "other" : a.repo, default: []].append(a)
        }
        return groups.map { repo, list in
            RepoGroup(repo: repo, agents: list.sorted {
                $0.status.rank != $1.status.rank ? $0.status.rank < $1.status.rank : $0.title < $1.title
            })
        }.sorted {
            let a = $0.count(.blocked) > 0, b = $1.count(.blocked) > 0
            return a != b ? a : $0.short < $1.short
        }
    }

    /// The agents that started to need you since the last state: their
    /// panes. An agent that already needed you is not new.
    static func newlyBlocked(old: [Agent], new: [Agent]) -> [Agent] {
        let before = Set(old.filter { $0.status == .blocked }.map(\.pane))
        return new.filter { $0.status == .blocked && !before.contains($0.pane) }
    }
}
