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

    /// Panels that are open; while any is, the poll is fast.
    var watchers = 0

    /// Called with agents that just started to need you.
    var onNewlyBlocked: (([Agent]) -> Void)?
    /// Called when the count of agents that need you changes.
    var onChange: (() -> Void)?

    let client = Client()
    private var pollTask: Task<Void, Never>?
    private var machinesAt = Date.distantPast
    private var usageAt = Date.distantPast

    struct StartItem: Identifiable, Equatable {
        var id: String
        var text: String
        var message: String
        var job: Job?
        var error: String?
        var at = Date()
    }

    var agents: [Agent] { state.agents }
    var groups: [RepoGroup] { Grouping.byRepo(state.agents) }
    var blocked: [Agent] { state.agents.filter { $0.status == .blocked } }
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
            let before = blocked.count
            let wasDown = error != nil
            if s != state { state = s }
            error = nil
            loaded = true
            if !newly.isEmpty { onNewlyBlocked?(newly) }
            if wasDown || before != blocked.count { onChange?() }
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
        await followStarts()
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
