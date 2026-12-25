import Foundation
import Testing
@testable import Hagos

private let streamJSON = """
{"name":"gift-cards","goal":"Pay with a gift card","status":"planning","waits":"you: your go to the plan",
 "go":true,"done":1,"repos":["shop","api"],"leadCommand":"hagos --repo workstreams -b gift-cards",
 "pieces":[
  {"name":"gift-api","repo":"api","status":"merged","pr":"https://github.com/acme/api/pull/91","prState":"merged"},
  {"name":"gift-shop","repo":"shop","pane":"w2:p1","status":"working"},
  {"repo":"app","status":"queued","queue":7,"waits":"waits for gift-api to be merged"}]}
"""

@Test func decodesWorkstreams() throws {
    let json = """
    {"agents":[{"pane":"w1:p1","name":"gift-cards","repo":"workstreams","workstream":"gift-cards","lead":true}],
     "workstreams":[\(streamJSON)],"streamsError":""}
    """
    let s = try JSONDecoder().decode(AppState.self, from: Data(json.utf8))

    #expect(s.agents[0].workstream == "gift-cards" && s.agents[0].lead)
    let w = try #require(s.workstreams.first)
    #expect(w.go && w.planning)
    #expect(w.progress == "1 of 3 done")
    #expect(w.pieces.map(\.title) == ["gift-api", "gift-shop", "Queued #7"])
    #expect(w.pieces.map(\.prNumber) == [91, 0, 0])
}

@Test func anOlderWatchServiceHasNoWorkstreams() throws {
    let s = try JSONDecoder().decode(AppState.self, from: Data(#"{"agents":[{"pane":"1","repo":"o/a"}]}"#.utf8))

    #expect(s.workstreams.isEmpty && s.streamsError.isEmpty && !s.old)
    #expect(Grouping.byRepo(Grouping.outside(s.workstreams, s.agents)).count == 1)
}

@Test func knowsAStateFromABusyMac() throws {
    let s = try JSONDecoder().decode(AppState.self, from: Data(#"{"old":true,"agents":[]}"#.utf8))

    #expect(s.old)
}

@Test func anAgentIsInItsWorkstreamAndNotAlsoInItsRepo() {
    let agents = [
        Agent(pane: "1", name: "gift", repo: "workstreams", workstream: "gift", lead: true),
        Agent(pane: "2", name: "shop", repo: "o/shop", workstream: "gift"),
        Agent(pane: "3", name: "new", repo: "o/app", workstream: "gift"), // not in the pieces yet
        Agent(pane: "4", name: "old", repo: "o/shop", workstream: "ended"),
        Agent(pane: "5", name: "other", repo: "o/shop"),
    ]
    let streams = [Workstream(name: "gift", pieces: [
        Piece(name: "api", repo: "api", status: "merged"), Piece(name: "shop", repo: "shop", pane: "2", status: "idle"),
    ])]

    let g = Grouping.byStream(streams, agents)
    #expect(g.count == 1)
    #expect(g[0].leads.map(\.pane) == ["1"])
    #expect(g[0].work.map { $0.agent?.pane } == [nil, "2"])
    #expect(g[0].others.map(\.pane) == ["3"])
    #expect(g[0].agents.count == 3)

    #expect(Grouping.outside(streams, agents).map(\.pane) == ["4", "5"])
}

@Test func saysHowTheLeadComesBack() {
    var w = Workstream(name: "gift")
    #expect(w.noLead == "The lead’s agent has stopped.") // an older watch service sends no command

    w.leadCommand = "hagos --repo workstreams -b gift"
    #expect(w.noLead.hasSuffix("To start it again, run: hagos --repo workstreams -b gift"))

    w.leadReturns = true
    #expect(w.noLead.contains("when something happens to a piece. To start it now, run:"))

    w.leadFull = true
    #expect(w.noLead.contains("This Mac is full."))
}

@Test func opensOnlyWebPages() {
    #expect(webURL("https://github.com/acme/api/pull/91") != nil)
    for bad in ["", "file:///etc/passwd", "javascript:alert(1)", "x-apple.systempreferences:", "https:", "/pull/1"] {
        #expect(webURL(bad) == nil, "\(bad)")
    }
    #expect(Piece(pr: "https://github.com/acme/api/issues/91").prNumber == 0)
}

@Test func readsAPlan() {
    let plan = """

    # Gift cards #1

    1. **api** keeps the balance.
      - a new table
    12) last


    | a | b |
    ```sql
    # not a heading

    ```
    **Order:** api first.
    repos: api, shop
    """
    #expect(PlanLine.parse(plan) == [
        PlanLine(kind: .heading, text: "Gift cards #1"),
        PlanLine(kind: .blank),
        PlanLine(kind: .item("1.", 0), text: "**api** keeps the balance."),
        PlanLine(kind: .item("•", 1), text: "a new table"),
        PlanLine(kind: .item("12)", 0), text: "last"),
        PlanLine(kind: .blank),
        PlanLine(kind: .code, text: "| a | b |"),
        PlanLine(kind: .code, text: "# not a heading"),
        PlanLine(kind: .code, text: ""),
        PlanLine(kind: .text, text: "**Order:** api first."),
        PlanLine(kind: .text, text: "repos: api, shop"),
    ])
    #expect(PlanLine.parse("").isEmpty)
    #expect(PlanLine.parse("a\r\nb").map(\.text) == ["a", "b"])
    #expect(String(PlanLine(kind: .text, text: "**Order:** `api`").inline.characters) == "Order: api")
}

@Test func aPlanLosesNoTextToCodeFences() {
    let span = "```repos: api, shop``` and more"
    #expect(PlanLine.parse(span + "\nnext") == [PlanLine(kind: .text, text: span), PlanLine(kind: .text, text: "next")])
    #expect(String(PlanLine(kind: .text, text: span).inline.characters) == "repos: api, shop and more")

    // Only a bare fence, as long as the first or longer, ends a block.
    let block = PlanLine.parse("````md\n```\n```` not the end\n`````\nafter")
    #expect(block == [
        PlanLine(kind: .code, text: "```"),
        PlanLine(kind: .code, text: "```` not the end"),
        PlanLine(kind: .text, text: "after"),
    ])
    #expect(PlanLine.parse("~~~ a`b\nx\n~~~\ny").map(\.kind) == [.code, .text])
}

@MainActor @Test func theLampCountsPlans() {
    #expect(AppDelegate.tooltip(blocked: 0, plans: 0) == "Hagos")
    #expect(AppDelegate.tooltip(blocked: 1, plans: 0) == "1 agent needs you")
    #expect(AppDelegate.tooltip(blocked: 2, plans: 1) == "2 agents need you, 1 plan waits for your go")
    #expect(AppDelegate.tooltip(blocked: 0, plans: 2) == "2 plans wait for your go")
}

// MARK: Your go

/// A watch service with one workstream, which answers a go with code and text.
private actor FakeHub {
    var state = #"{"agents":[],"workstreams":[\#(streamJSON)]}"#
    var plan = #"{"plan":"1. api","at":"2026-12-25T10:00:00.123456789+01:00"}"#
    var planCode = 200
    var goes: [String] = []
    var goCode = 200
    var goText = #"{"message":"gift-cards may start work in: api, shop."}"#
    var down = false

    func set(_ change: @Sendable (isolated FakeHub) -> Void) { change(self) }

    func answer(_ r: URLRequest) throws -> (Data, URLResponse) {
        let path = r.url!.path()
        var (code, text) = (200, "{}")
        switch path {
        case "/api/state": text = state
        case "/api/workstreams/gift-cards": (code, text) = (planCode, plan)
        case "/api/workstreams/gift-cards/go":
            goes.append(String(decoding: r.httpBody ?? Data(), as: UTF8.self))
            if down { throw URLError(.timedOut) }
            (code, text) = (goCode, goText)
        default: code = 404
        }
        return (Data(text.utf8), HTTPURLResponse(url: r.url!, statusCode: code, httpVersion: nil, headerFields: nil)!)
    }
}

/// A store that has seen the workstream and its plan, as with the card open.
@MainActor private func openStore(_ hub: FakeHub) async -> Store {
    let store = Store(client: Client(
        base: "http://127.0.0.1:1/", readKey: { "key" }, send: { r, _ in try await hub.answer(r) }
    ))

    store.watchers = 1
    store.openStreams = ["gift-cards"]
    await store.refresh()
    return store
}

/// Go and then yes, to the plan on the screen.
@MainActor private func sayGo(_ store: Store, _ w: Workstream) async {
    store.askGo(w, store.plans[w.name]?.plan ?? WorkstreamPlan())
    await store.go(w)
}

@MainActor @Test func onlyANewStateSaysThatTheLeadHasStopped() async throws {
    let hub = FakeHub()
    let lead = #"{"pane":"w1:p1","name":"gift-cards","workstream":"gift-cards","lead":true}"#
    await hub.set { $0.state = #"{"old":true,"agents":[],"workstreams":[\#(streamJSON)]}"# }
    let store = await openStore(hub)
    #expect(store.leadless.isEmpty) // it can still run

    func leadless(old: Bool, agents: String) async -> Bool {
        await hub.set { $0.state = #"{"old":\#(old),"agents":[\#(agents)],"workstreams":[\#(streamJSON)]}"# }
        await store.refresh()
        return store.leadless.contains("gift-cards")
    }

    #expect(await leadless(old: false, agents: ""))
    #expect(await leadless(old: true, agents: "")) // the text must not come and go
    #expect(await !leadless(old: true, agents: lead))
    #expect(await !leadless(old: true, agents: ""))
}

@MainActor @Test func goSendsBackTheTimeOfThePlanYouSaw() async throws {
    let hub = FakeHub()
    let store = await openStore(hub)
    let w = try #require(store.state.workstreams.first)
    #expect(store.needs == 1)
    #expect(store.canGo(w))

    await sayGo(store, w)

    let sent = await hub.goes
    #expect(sent.count == 1)
    #expect(sent[0].contains("2026-12-25T10:00:00.123456789+01:00"))
    #expect(store.goReplies["gift-cards"] == .init(text: "gift-cards may start work in: api, shop."))
    #expect(store.going.isEmpty)
}

@MainActor @Test func aRefusedGoSaysWhyAndShowsTheNewPlan() async throws {
    let hub = FakeHub()
    let store = await openStore(hub)
    let w = try #require(store.state.workstreams.first)
    await hub.set {
        $0.goCode = 409
        $0.goText = "the plan has changed since you saw it"
        $0.plan = #"{"plan":"2. new","at":"2026-12-25T11:00:00Z"}"#
    }

    await sayGo(store, w)

    #expect(store.goReplies["gift-cards"] == .init(text: "the plan has changed since you saw it", failed: true))
    #expect(store.plans["gift-cards"]?.plan?.plan == "2. new")
    #expect(store.canGo(w)) // to the new one
}

@MainActor @Test func goAsksFirstAndKeepsThePlanYouSaw() async throws {
    let hub = FakeHub()
    let store = await openStore(hub)
    let w = try #require(store.state.workstreams.first)
    let seen = try #require(store.plans["gift-cards"]?.plan)

    await store.go(w) // with no question first
    #expect(await hub.goes.isEmpty)

    store.askGo(w, seen)
    store.cancelGo(w.name)
    await store.go(w)
    #expect(await hub.goes.isEmpty)

    store.askGo(w, seen)
    store.forgetGo() // the panel closed
    await store.go(w)
    #expect(await hub.goes.isEmpty)

    // A new plan comes while the question is there.
    store.askGo(w, seen)
    store.plans["gift-cards"] = .init(plan: WorkstreamPlan(plan: "2. new", at: "2026-12-25T11:00:00Z"))
    await store.go(w)
    await store.go(w) // a second click

    let sent = await hub.goes
    #expect(sent.count == 1)
    #expect(sent[0].contains(seen.at))
    #expect(store.asking.isEmpty)
}

@MainActor @Test func aGoWithNoAnswerCanStillHaveComeThrough() async throws {
    let hub = FakeHub()
    let store = await openStore(hub)
    let w = try #require(store.state.workstreams.first)
    await hub.set { $0.down = true }

    await sayGo(store, w)
    #expect(store.going.isEmpty) // you can try again

    let reply = try #require(store.goReplies["gift-cards"])
    #expect(reply.failed && reply.text.contains("can still have come through"))
}

@MainActor @Test func noGoToAPlanThatIsNotReady() async throws {
    let hub = FakeHub()
    let store = await openStore(hub)
    let w = try #require(store.state.workstreams.first)

    for status in ["working", "blocked"] {
        store.state.agents = [Agent(pane: "1", status: status, workstream: "gift-cards", lead: true)]
        #expect(!store.canGo(w), "\(status)")
    }
    store.state.agents = [Agent(pane: "1", status: "idle", workstream: "gift-cards", lead: true)]
    #expect(store.canGo(w))

    store.plans["gift-cards"]?.error = "HTTP 500" // the text can be old
    #expect(!store.canGo(w))
    store.plans["gift-cards"] = .init(plan: WorkstreamPlan())
    #expect(!store.canGo(w))

    await sayGo(store, w)
    #expect(await hub.goes.isEmpty)
}

@MainActor @Test func anEndedWorkstreamIsForgotten() async {
    let hub = FakeHub()
    let store = await openStore(hub)
    #expect(store.plans["gift-cards"] != nil)

    await hub.set { $0.state = #"{"agents":[],"workstreams":[],"streamsError":"Could not read the workstreams"}"# }
    await store.refresh()
    #expect(store.openStreams == ["gift-cards"]) // only not read now

    await hub.set { $0.state = #"{"agents":[],"workstreams":[]}"# }
    await store.refresh()
    #expect(store.openStreams.isEmpty)
    #expect(store.plans.isEmpty)
}
