import Foundation
import Testing
@testable import Hagos

@Test func decodesStateFromTheWatchService() throws {
    let json = """
    {"agents":[{"pane":"w1:p1","name":"eng-123","repo":"acme/app","branch":"me/eng-123","kind":"claude",
      "status":"blocked","description":"fix the login","review":"-","prNumber":42,"prStatus":"✅",
      "started":"2026-12-11T08:00:00Z"},
     {"pane":"w2:p1@vm-1","name":"x","repo":"acme/app","status":"working","machine":"vm-1","newField":1}],
     "repos":["acme/app"],"defaultRepo":"acme/app","kinds":["claude-code"],
     "choices":{"claude-code":{"models":["anthropic/opus"],"efforts":["high"]}},
     "harness":"claude-code","jobs":[],"loops":[],"pages":[],"machines":[]}
    """
    let s = try JSONDecoder().decode(AppState.self, from: Data(json.utf8))
    #expect(s.agents.count == 2)
    #expect(s.agents[0].status == .blocked)
    #expect(s.agents[0].prNumber == 42)
    #expect(s.agents[0].started != nil)
    #expect(s.agents[1].machine == "vm-1")
    #expect(s.choices["claude-code"]?.models == ["anthropic/opus"])
    #expect(AgentStatus(raw: "something new") == .unknown)
}

@Test func goNameHasTheRepoSoItIsNotAmbiguous() {
    #expect(Agent(pane: "1", name: "python", repo: "o/camino").goName == "camino/python")
    #expect(Agent(pane: "1", name: "python", repo: "o/camino", machine: "vm-1").goName == "camino/python@vm-1")
    #expect(Agent(pane: "1", name: "python").goName == "python")
}

@Test func decodesMachines() throws {
    let json = """
    {"machines":[{"name":"mac","local":true,"status":"online","agents":3,"working":1,"maxAgents":10,
      "maxWorking":5,"load":2.3,"cpus":8,"version":"v","repos":["hagos"]},
     {"name":"vm-1","status":"offline","repos":[]}]}
    """
    let m = try JSONDecoder().decode(MachinesReply.self, from: Data(json.utf8)).machines
    #expect(m.count == 2)
    #expect(m[0].online && m[0].local)
    #expect(abs(m[0].pressure - 2.3 / 8) < 0.0001)
    #expect(!m[1].online)
    #expect(m[1].pressure == 0)
}

@Test func groupsByRepoWithWhatNeedsYouFirst() {
    let agents = [
        Agent(pane: "1", name: "b", repo: "o/zeta", status: "idle"),
        Agent(pane: "2", name: "a", repo: "o/zeta", status: "working"),
        Agent(pane: "3", name: "c", repo: "o/alpha", status: "done"),
        Agent(pane: "4", name: "d", repo: "o/zeta", status: "blocked"),
    ]
    let g = Grouping.byRepo(agents)
    #expect(g.map(\.short) == ["zeta", "alpha"]) // zeta has one that needs you
    #expect(g[0].agents.map(\.pane) == ["4", "2", "1"])
    #expect(g[0].count(.blocked) == 1)
}

@Test func newlyBlockedOnlyCountsChanges() {
    let old = [Agent(pane: "1", status: "blocked"), Agent(pane: "2", status: "working")]
    let new = [Agent(pane: "1", status: "blocked"), Agent(pane: "2", status: "blocked"), Agent(pane: "3", status: "blocked")]
    #expect(Grouping.newlyBlocked(old: old, new: new).map(\.pane) == ["2", "3"])
}

@Test func joinsDictatedText() {
    #expect(PrompterModel.join("", " hello") == "hello")
    #expect(PrompterModel.join("fix", "the login") == "fix the login")
    #expect(PrompterModel.join("fix ", "the login") == "fix the login")
    #expect(PrompterModel.join("line\n", "next") == "line\nnext")
}

@Test func escapesPanesAsOnePathSegment() {
    #expect(Client.escape("w1:p1@vm-1") == "w1:p1@vm-1")
    #expect(Client.escape("a/b c") == "a%2Fb%20c")
}

@Test func showsShortcuts() {
    #expect(HotKey.Combo.prompt.label == "⌥⇧Space")
    #expect(HotKey.Combo.reply.label == "⌥⇧A")
}

@Test func findsTheTerminalThatRunsHerdr() {
    let ghostty = Terminal.App(pid: 10, bundleID: "com.mitchellh.ghostty")
    let rex = Terminal.App(pid: 50, bundleID: "com.superlogical.rex")
    let procs: [Int32: Terminal.Proc] = [
        2: .init(ppid: 1, path: "/opt/homebrew/bin/herdr"), // the server
        3: .init(ppid: 4, path: "/opt/homebrew/bin/herdr"), // herdr agent start
        4: .init(ppid: 1, path: "/Users/me/.local/bin/hagos"),
        11: .init(ppid: 10, path: "/bin/zsh"),
        12: .init(ppid: 11, path: "/opt/homebrew/bin/herdr"),
        10: .init(ppid: 1, path: "/Applications/Ghostty.app/Contents/MacOS/ghostty"),
    ]
    #expect(Terminal.pick(procs, apps: [rex, ghostty]) == ghostty)

    // Rex runs its shells in a server outside Rex.app.
    let viaRex: [Int32: Terminal.Proc] = [
        20: .init(ppid: 1, path: "/Users/me/Library/Application Support/com.superlogical.rex/RexServer/Versions/1/Rex Server.app/Contents/MacOS/rex"),
        21: .init(ppid: 20, path: "/usr/bin/login"),
        22: .init(ppid: 21, path: "/bin/zsh"),
        23: .init(ppid: 22, path: "/opt/homebrew/bin/herdr"),
    ]
    #expect(Terminal.pick(viaRex, apps: [ghostty, rex]) == rex)

    #expect(Terminal.pick([2: procs[2]!, 3: procs[3]!, 4: procs[4]!], apps: [ghostty, rex]) == nil)
    // A loop in the parents (pids reused while reading) ends.
    #expect(Terminal.pick([5: .init(ppid: 6, path: "herdr"), 6: .init(ppid: 5, path: "/bin/zsh")], apps: []) == nil)
}

@Test func decodesUsage() throws {
    // As the watch service sends it: Go's times have fractions of a second
    // or none, and a newer service may send fields we do not know.
    let json = """
    {"plans":[{"tool":"claude-code","title":"Claude Code","seen":"2026-12-11T14:39:17.653273+01:00","limited":false,
      "windows":[{"name":"5h","title":"5 hours","used":52,"resetsAt":"2026-12-11T16:00:00+01:00"},
                 {"name":"7d","title":"week","used":28.999999999999996,"resetsAt":"2026-12-17T12:00:00+01:00"}]},
     {"tool":"antigravity","title":"Antigravity (gemini)","status":"limit reached","limited":true,"seen":"2026-12-11T14:28:00Z",
      "windows":[{"name":"7d","title":"week","used":104},{"name":"1d","title":"1d","used":3},{"name":"x"}],"newField":1}],
     "hint":"Claude Code's limits are not seen yet"}
    """
    let u = try JSONDecoder().decode(UsageReply.self, from: Data(json.utf8))
    #expect(u.plans.count == 2)
    #expect(u.hint.hasPrefix("Claude Code"))
    let claude = u.plans[0]
    #expect(claude.seen != nil)
    #expect(claude.window("5h")?.resetsAt != nil)
    #expect(claude.window("5h")?.used == 52)
    #expect(u.plans[1].limited && u.plans[1].status == "limit reached")
    #expect(u.plans[1].window("7d")?.resetsAt == nil)
    // A window with only a name: its name is its title, nothing used.
    #expect(u.plans[1].window("x")?.title == "x")
    #expect(u.plans[1].window("x")?.used == 0)
    // The columns: every window once, shortest first, unknown last.
    #expect(u.windows.map(\.name) == ["5h", "1d", "7d", "x"])
    #expect(u.windows.map(\.title) == ["5 hours", "1d", "week", "x"])

    // An older watch service has no /api/usage; a broken reply is empty.
    let empty = try JSONDecoder().decode(UsageReply.self, from: Data(#"{"plans":null}"#.utf8))
    #expect(empty.plans.isEmpty && empty.hint.isEmpty)
}

@Test func usageWindowResetsAndColors() {
    let now = Date(timeIntervalSince1970: 1_800_000_000)
    let w = UsageWindow(name: "5h", used: 80, resetsAt: now.addingTimeInterval(60))
    #expect(!w.reset(at: now))
    #expect(w.used(at: now) == 80)
    // Once the window started over, nothing of it is used yet.
    #expect(w.reset(at: now.addingTimeInterval(120)))
    #expect(w.used(at: now.addingTimeInterval(120)) == 0)
    // Odd numbers stay in bounds, so the % text cannot trap.
    #expect(UsageWindow(name: "5h", used: 1e300).used(at: now) == 999)
    #expect(UsageWindow(name: "5h", used: -5).used(at: now) == 0)
    #expect(UsageWindow(name: "5h", used: .nan).used(at: now) == 0)
    // No reset time: never reset.
    #expect(!UsageWindow(name: "5h", used: 10).reset(at: now))

    #expect(UsageWindow.level(0) == .ok)
    #expect(UsageWindow.level(69.9) == .ok)
    #expect(UsageWindow.level(70) == .high)
    #expect(UsageWindow.level(90) == .full)
    #expect(UsageWindow.level(250) == .full)

    #expect(UsageWindow.minutes("5h") == 300)
    #expect(UsageWindow.minutes("7d") == 7 * 1440)
    #expect(UsageWindow.minutes("90m") == 90)
    #expect(UsageWindow.minutes("") == Int.max)
    #expect(UsageWindow.minutes("7d_opus") == Int.max)
}

@Test func shortWhenIsShortNearNow() {
    var cal = Calendar(identifier: .gregorian)
    cal.timeZone = TimeZone(identifier: "Europe/Oslo")!
    let locale = Locale(identifier: "en_GB")
    let now = parseTime("2026-12-11T14:00:00+01:00")!
    #expect(shortWhen(parseTime("2026-12-11T16:00:00+01:00")!, now: now, calendar: cal, locale: locale) == "16:00")
    #expect(shortWhen(parseTime("2026-12-17T12:00:00+01:00")!, now: now, calendar: cal, locale: locale) == "Thu 12:00")
    // Further off: the date too, in the Mac's own way ("30 Dec, 09:05").
    let far = shortWhen(parseTime("2026-12-30T09:05:00+01:00")!, now: now, calendar: cal, locale: locale)
    #expect(far.contains("30") && far.contains("Dec") && far.contains("09:05"))
    #expect(parseTime("") == nil)
    #expect(parseTime("yesterday") == nil)
}
