import Foundation
import Testing
@testable import Hagos

struct DemoHubTests {
    let page = Data("<!doctype html>".utf8)

    private func get(_ path: String) -> DemoHub.Answer {
        DemoHub.answer(method: "GET", url: URL(string: path, relativeTo: DemoHub.root)!.absoluteURL, page: page)
    }

    private func json(_ answer: DemoHub.Answer) throws -> [String: Any] {
        try #require(JSONSerialization.jsonObject(with: answer.body) as? [String: Any])
    }

    @Test func servesThePhonePage() {
        let root = get("/")
        #expect(root.status == 200 && root.body == page && root.type.hasPrefix("text/html"))
        // Built without the page: a plain error, not a blank screen.
        #expect(DemoHub.answer(method: "GET", url: DemoHub.root, page: nil).status == 404)
    }

    @Test func servesTheDiffLibrary() {
        let url = URL(string: "hagos-demo://demo/diff.js")!
        let script = DemoHub.answer(method: "GET", url: url, page: page, diffLibrary: Data("1".utf8))
        #expect(script.status == 200 && script.body == Data("1".utf8) && script.type.hasPrefix("text/javascript"))
        #expect(DemoHub.answer(method: "GET", url: url, page: page).status == 404)
    }

    @Test func agentsHaveADiff() throws {
        for agent in DemoHub.agents {
            let pane = agent.pane.addingPercentEncoding(withAllowedCharacters: .alphanumerics)!
            let files = try #require(try json(get("api/agents/\(pane)/diff"))["files"] as? [[String: Any]])
            // The one that asks has not changed anything yet.
            #expect(files.isEmpty == (agent.status == "blocked"), "\(agent.name)")
            for file in files {
                let path = try #require(file["path"] as? String)
                #expect((file["patch"] as? String)?.contains("+++ b/\(path)\n@@ ") == true, "\(path)")
                #expect((file["added"] as? Int ?? 0) > 0, "\(path)")
            }
        }
    }

    @Test func stateHasEachKindOfAgent() throws {
        let state = try json(get("api/state"))
        let agents = try #require(state["agents"] as? [[String: Any]])
        #expect(Set(agents.compactMap { $0["status"] as? String }) == ["blocked", "working", "done"])
        for key in ["loops", "jobs", "queue", "drafts", "pages", "repos", "kinds", "machines"] {
            #expect(state[key] is [Any], "\(key) is not a list")
        }
        // Each agent's screen answers, and only the one with a PR has one.
        for agent in agents {
            let pane = try #require(agent["pane"] as? String)
            let path = "api/agents/\(pane.addingPercentEncoding(withAllowedCharacters: .alphanumerics)!)"
            #expect(get(path + "/screen").status == 200)
            #expect(get(path + "/pr").status == (agent["prNumber"] == nil ? 404 : 200))
            #expect(get(path + "/merge").status == (agent["prNumber"] == nil ? 404 : 200))
            // Each demo agent has a conversation in Chat.
            let chat = try json(get(path + "/messages"))
            let messages = try #require(chat["messages"] as? [[String: Any]])
            #expect(chat["unsupported"] == nil)
            #expect(messages.first?["from"] as? String == "you", "\(pane)")
            #expect(messages.last?["from"] as? String == "agent", "\(pane)")
        }
    }

    @Test func readsAnswer() throws {
        for path in ["api/usage", "api/issues/counts", "api/merged", "api/gc", "api/loops/choices?repo=acme%2Fapp"] {
            #expect(get(path).status == 200, "\(path)")
        }
        let issues = try json(get("api/issues?repo=acme%2Fapp"))["issues"] as? [Any]
        #expect(issues?.isEmpty == false)
        let none = try json(get("api/issues?repo=other%2Frepo"))["issues"] as? [Any]
        #expect(none?.isEmpty == true)
        // Every loop's Prompt button gets its prompt, and its Edit button
        // its settings.
        let state = try json(get("api/state"))
        #expect(state["loopRunAgent"] as? Bool == true)
        let loops = try #require(state["loops"] as? [[String: Any]])
        #expect(!loops.isEmpty)
        for loop in loops {
            let key = try #require(loop["key"] as? String)
            let prompt = try json(get("api/loops/\(key)/prompt"))["prompt"] as? String
            #expect(prompt?.isEmpty == false, "\(key)")
            let mine = try json(get("api/loops/\(key)/settings"))["mine"] as? [String: Any]
            #expect(mine?["at"] != nil && mine?["prompt"] as? String == prompt, "\(key)")
        }
        #expect(get("api/loops/other/repo/nope/prompt").status == 404)
        #expect(get("api/loops/other/repo/nope/settings").status == 404)
        #expect(get("api/nothing").status == 404)
        #expect(get("api/agents/nobody/screen").status == 404)
    }

    @Test func changesAreRefused() {
        for path in ["api/start", "api/drafts", "api/agents/w1%3Ap1/prompt", "api/agents/w1%3Ap1/destroy", "api/gc",
                     "api/agents/w3%3Ap1/merge", "api/agents/w3%3Ap1/comments",
                     "api/loops/acme/app/dependencies/settings", "api/loops/acme/app/dependencies/run",
                     "api/loop-templates/x/remove"] {
            let answer = DemoHub.answer(method: "POST", url: URL(string: path, relativeTo: DemoHub.root)!.absoluteURL, page: page)
            #expect(answer.status == 403, "\(path)")
            #expect(String(decoding: answer.body, as: UTF8.self) == DemoHub.refusal)
        }
        let seen = DemoHub.answer(method: "POST", url: URL(string: "hagos-demo://demo/api/agents/w3%3Ap1/seen")!, page: page)
        #expect(seen.status == 200)
        #expect(DemoHub.answer(method: "DELETE", url: DemoHub.root, page: page).status == 405)
    }

    @Test func onlyTheDemoHost() {
        for url in ["hagos-demo://other/", "hagos-demo://demo:8080/", "hagos-demo://me@demo/", "https://demo/"] {
            #expect(!DemoHub.isDemo(URL(string: url)), "\(url)")
            #expect(DemoHub.answer(method: "GET", url: URL(string: url)!, page: page).status == 404, "\(url)")
        }
        #expect(DemoHub.isDemo(URL(string: "hagos-demo://demo/#a/w1%3Ap1")))
        #expect(DemoHub.isDemo(URL(string: "HAGOS-DEMO://DEMO/")))
    }
}
