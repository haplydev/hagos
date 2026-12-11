import AppKit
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

/// The panel's window is taller than its card, for the shadow, so under the
/// menu bar icon its top edge is up in the menu bar. AppKit must not move it
/// down from there: the card would jump just after it opens.
@MainActor @Test func panelIsNotMovedOutOfTheMenuBar() {
    _ = NSApplication.shared
    guard let screen = NSScreen.main else { return } // no screen, nothing to test
    let r = NSRect(x: screen.frame.midX, y: screen.visibleFrame.maxY + 30 - 200, width: 300, height: 200)
    #expect(FloatingPanel().constrainFrameRect(r, to: screen) == r)
}
