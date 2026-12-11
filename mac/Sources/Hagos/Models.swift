import Foundation

// What the watch service's API sends (internal/phone). Fields the app does
// not use are left out; every field has a default, so an older or newer
// watch service does not break decoding.

struct AppState: Decodable, Equatable {
    var agents: [Agent] = []
    var repos: [String] = []
    var defaultRepo: String = ""
    var kinds: [String] = []
    var choices: [String: Choices] = [:]
    var harness: String = ""
    var jobs: [Job] = []
    var machines: [String] = []

    init() {}

    init(from d: Decoder) throws {
        let c = try d.container(keyedBy: K.self)
        agents = (try? c.decode([Agent].self, forKey: .agents)) ?? []
        repos = (try? c.decode([String].self, forKey: .repos)) ?? []
        defaultRepo = (try? c.decode(String.self, forKey: .defaultRepo)) ?? ""
        kinds = (try? c.decode([String].self, forKey: .kinds)) ?? []
        choices = (try? c.decode([String: Choices].self, forKey: .choices)) ?? [:]
        harness = (try? c.decode(String.self, forKey: .harness)) ?? ""
        jobs = (try? c.decode([Job].self, forKey: .jobs)) ?? []
        machines = (try? c.decode([String].self, forKey: .machines)) ?? []
    }

    enum K: String, CodingKey { case agents, repos, defaultRepo, kinds, choices, harness, jobs, machines }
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

    init(pane: String, name: String = "", repo: String = "", status: String = "idle", description: String = "", machine: String = "") {
        self.pane = pane
        self.name = name
        self.repo = repo
        self.statusRaw = status
        self.description = description
        self.machine = machine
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
        started = ISO8601DateFormatter().date(from: s(.started))
    }

    enum K: String, CodingKey {
        case pane, name, repo, branch, kind, status, description, review, url, pr, prNumber, prStatus, main, started, issue, machine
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
