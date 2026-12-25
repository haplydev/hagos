import Foundation
import Observation

/// The app's view of Hagos: agents, machines and starts, kept fresh by
/// polling the watch service. Polls fast while a panel is open, slower in
/// the background.
@MainActor @Observable
final class Store {
    var state = AppState()
    var machines: [Machine] = []
    /// This Mac's plan limits, as hagos usage shows them. Empty with an
    /// older watch service.
    var usage = UsageReply()
    var error: Client.Failure?
    var loaded = false
    /// Starts from this app that are not done yet, newest first.
    var starts: [StartItem] = []

    /// The workstreams that are open in the status panel, by name. Closed
    /// at first.
    var openStreams: Set<String> = []
    /// The ones whose lead has stopped, by name. Only a state that is not old
    /// can say so. An old one after it says nothing new.
    private(set) var leadless: Set<String> = []
    /// The plans of the open ones that wait for your go, by name.
    var plans: [String: PlanLook] = [:]
    /// The workstreams you are asked about after Go, with the time of the plan
    /// you saw then: a newer one can come while you read the question.
    var asking: [String: String] = [:]
    /// The workstreams your go is on its way to.
    var going: Set<String> = []
    /// What came of your go, by workstream, until the panel closes.
    var goReplies: [String: GoReply] = [:]

    /// Panels that are open; while any is, the poll is fast.
    var watchers = 0

    /// Called with agents that just started to need you.
    var onNewlyBlocked: (([Agent]) -> Void)?
    /// Called when how much needs you changes: agents, or plans that wait for
    /// your go.
    var onChange: (() -> Void)?

    let client: Client
    private var pollTask: Task<Void, Never>?
    private var machinesAt = Date.distantPast
    private var usageAt = Date.distantPast
    private var plansAt = Date.distantPast

    /// A plan as the watch service gave it last, and why the last look failed.
    struct PlanLook: Equatable {
        var plan: WorkstreamPlan?
        var error: String?
    }

    struct GoReply: Equatable {
        var text: String
        var failed = false
    }

    init(client: Client = Client()) { self.client = client }

    struct StartItem: Identifiable, Equatable {
        var id: String
        var text: String
        var message: String
        var job: Job?
        var error: String?
        var at = Date()
    }

    var agents: [Agent] { state.agents }
    /// The agents that are in no workstream, by repo.
    var groups: [RepoGroup] { Grouping.byRepo(Grouping.outside(state.workstreams, state.agents)) }
    var streams: [StreamGroup] { Grouping.byStream(state.workstreams, state.agents) }
    var blocked: [Agent] { state.agents.filter { $0.status == .blocked } }
    /// The workstreams with a plan that waits for your go.
    var waitForGo: [Workstream] { state.workstreams.filter(\.go) }
    /// How much needs you: the lamp is lit for it.
    var needs: Int { blocked.count + waitForGo.count }
    var working: Int { state.agents.filter { $0.status == .working }.count }
    var online: Bool { error == nil && loaded }

    func agent(_ pane: String) -> Agent? { state.agents.first { $0.pane == pane } }

    func start() {
        guard pollTask == nil else { return }
        pollTask = Task { [weak self] in
            while !Task.isCancelled {
                guard let self else { return }
                await self.refresh()
                let fast = self.watchers > 0 || !self.starts.isEmpty
                try? await Task.sleep(for: .seconds(fast ? 2 : 5))
            }
        }
    }

    func refresh() async {
        do {
            let s = try await client.state()
            let newly = loaded ? Grouping.newlyBlocked(old: state.agents, new: s.agents) : []
            let before = (blocked.count, waitForGo.count)
            let wasDown = error != nil
            if s != state { state = s }
            noteLeads()
            error = nil
            loaded = true
            if !newly.isEmpty { onNewlyBlocked?(newly) }
            if wasDown || before != (blocked.count, waitForGo.count) { onChange?() }
            forgetEnded()
        } catch {
            let f = error as? Client.Failure ?? .offline
            if self.error != f { self.error = f; onChange?() }
        }
        // Machines are slow to ask (other machines over the network, some
        // over ssh), and only the status panel shows them: ask while a
        // panel is open, not all day in the background.
        if error == nil, watchers > 0, Date().timeIntervalSince(machinesAt) > 8 {
            machinesAt = Date()
            if let m = try? await client.machines(), m != machines { machines = m }
        }
        // The limits change as agents work. Reading them looks at every
        // session log, so the watch service keeps them 30s: asking more
        // often gets nothing new.
        if error == nil, watchers > 0, Date().timeIntervalSince(usageAt) > 20 {
            usageAt = Date()
            if let u = try? await client.usage(), u != usage { usage = u }
        }
        // A plan changes while the lead works on it. Only the open ones, and
        // only while a panel is open.
        if error == nil, watchers > 0, Date().timeIntervalSince(plansAt) > 3.5 {
            plansAt = Date()
            await loadPlans()
        }
        await followStarts()
    }

    // MARK: Workstreams

    func toggleStream(_ name: String) {
        asking[name] = nil
        if openStreams.remove(name) != nil { return }
        openStreams.insert(name)
        Task { await loadPlans() }
    }

    private func loadPlans() async {
        for w in state.workstreams where w.planning && openStreams.contains(w.name) {
            do {
                let look = PlanLook(plan: try await client.plan(w.name))
                if plans[w.name] != look { plans[w.name] = look }
            } catch {
                // Keep the text you read, but no go to it: it can be old.
                plans[w.name, default: PlanLook()].error = error.localizedDescription
            }
        }
    }

    /// Sets leadless from the state that just came.
    private func noteLeads() {
        let without = Set(streams.filter(\.leads.isEmpty).map(\.stream.name))
        let now = state.old ? leadless.intersection(without) : without
        if now != leadless { leadless = now }
    }

    /// Drops what is kept about workstreams that are not there any more, so
    /// a new one with the same name does not get it.
    private func forgetEnded() {
        guard state.streamsError.isEmpty else { return } // they are only not read now
        let there = Set(state.workstreams.map(\.name))
        if !openStreams.isSubset(of: there) { openStreams.formIntersection(there) }
        for name in asking.keys where !there.contains(name) { asking[name] = nil }
        for name in plans.keys where !there.contains(name) { plans[name] = nil }
        for name in goReplies.keys where !there.contains(name) { goReplies[name] = nil }
    }

    /// Whether you can say go to the plan of w as it is shown now.
    func canGo(_ w: Workstream) -> Bool {
        guard let look = plans[w.name], look.error == nil, look.plan?.ready == true else { return false }
        let busy = state.agents.contains { $0.lead && $0.workstream == w.name && ($0.status == .working || $0.status == .blocked) }
        return w.planning && !busy && !going.contains(w.name)
    }

    /// The first click on Go, with the plan that was on the screen. go sends it.
    func askGo(_ w: Workstream, _ plan: WorkstreamPlan) {
        guard canGo(w) else { return }
        goReplies[w.name] = nil
        asking[w.name] = plan.at
    }

    func cancelGo(_ name: String) { asking[name] = nil }

    /// Your yes, to the plan you saw when you clicked Go. The watch service
    /// refuses it when the plan has changed since.
    func go(_ w: Workstream) async {
        guard canGo(w), let at = asking.removeValue(forKey: w.name) else { return }

        going.insert(w.name)
        do {
            goReplies[w.name] = GoReply(text: try await client.go(w.name, plan: at))
        } catch Client.Failure.offline {
            goReplies[w.name] = GoReply(text: "No answer from the watch service. Look here again in a moment: your go can still have come through.", failed: true)
        } catch {
            goReplies[w.name] = GoReply(text: error.localizedDescription, failed: true)
        }
        await refresh()
        await loadPlans() // a plan that changed shows at once
        going.remove(w.name)
    }

    /// The panel closed: a question or an answer from before is not for the
    /// next time.
    func forgetGo() {
        asking = [:]
        goReplies = [:]
    }

    /// Starts new work. Returns an error text, or nil when it went.
    func startWork(_ s: Client.Start) async -> String? {
        do {
            let r = try await client.start(s)
            starts.insert(StartItem(id: r.id, text: s.text, message: r.message), at: 0)
            return nil
        } catch {
            return error.localizedDescription
        }
    }

    /// Saves text as a draft (hagos drafts); nil when it worked, else why not.
    func saveDraft(_ text: String) async -> String? {
        do {
            try await client.addDraft(text: text)
            return nil
        } catch Client.Failure.http(404, _) {
            return "This watch service has no drafts yet. Update Hagos and restart it (hagos watch --install)."
        } catch {
            return error.localizedDescription
        }
    }

    private func followStarts() async {
        // By id, not index: a start can be dismissed while we wait for the
        // service.
        for it in starts {
            let age = Date().timeIntervalSince(it.at)
            if let j = it.job, j.finished {
                // Keep a finished start a while, so you see it went.
                if age > 12 { dismissStart(it.id) }
                continue
            }
            // A job the service never finishes (or forgot) must not keep
            // the poll fast for ever.
            if age > 15 * 60 { dismissStart(it.id); continue }
            guard let j = try? await client.job(it.id),
                  let i = starts.firstIndex(where: { $0.id == it.id }) else { continue }
            starts[i].job = j
            if j.finished { starts[i].at = Date() }
        }
    }

    func dismissStart(_ id: String) { starts.removeAll { $0.id == id } }

    func reply(_ pane: String, text: String) async -> String? {
        do { try await client.prompt(pane, text: text); await refresh(); return nil } catch { return error.localizedDescription }
    }

    func press(_ pane: String, _ keys: [String]) async -> String? {
        do { try await client.keys(pane, keys); return nil } catch { return error.localizedDescription }
    }
}
