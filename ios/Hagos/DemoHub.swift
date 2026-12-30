import Foundation

/// The demo hub: the hub's own phone page (`phone/index.html`, copied into
/// the app, with `diff.js`) with made-up agents, served inside the app at
/// `hagos-demo://demo/`. It lets you, and App Review, try Hagos without a
/// machine. Nothing goes over the network: reads get fixed answers, and
/// anything that would change something is refused with a note.
nonisolated enum DemoHub {
    static let scheme = "hagos-demo"
    static let host = "demo"
    static let root = URL(string: "\(scheme)://\(host)/")!
    static let name = "Demo"

    /// What a POST that would change something gets.
    static let refusal = "This is a demo with made-up agents. Add your own hub to start and answer agents."

    struct Answer: Equatable {
        var status: Int
        var type: String
        var body: Data

        static func json(_ value: Any) -> Answer {
            Answer(status: 200, type: "application/json",
                   body: (try? JSONSerialization.data(withJSONObject: value, options: [.sortedKeys])) ?? Data("{}".utf8))
        }

        static func text(_ status: Int, _ text: String) -> Answer {
            Answer(status: status, type: "text/plain; charset=utf-8", body: Data(text.utf8))
        }
    }

    /// Whether url is on the demo hub: the scheme and host, and nothing else.
    static func isDemo(_ url: URL?) -> Bool {
        guard let url, url.scheme?.lowercased() == scheme, url.host?.lowercased() == host else { return false }
        return url.user == nil && url.password == nil && url.port == nil
    }

    /// The answer to one request. page is the phone page, and diffLibrary the
    /// script it loads to draw a diff (`phone/diff.js`). Both are nil when the
    /// app was built without them.
    static func answer(method: String, url: URL, page: Data?, diffLibrary: Data? = nil, now: Date = .now) -> Answer {
        guard isDemo(url) else { return .text(404, "Not in the demo") }
        let path = url.path(percentEncoded: false)
        if method == "POST" {
            // Marking a reply or a report as read changes nothing that matters here.
            if path.hasPrefix("/api/"), path.hasSuffix("/seen") || path.hasSuffix("/read") {
                return .json(["message": "ok"])
            }
            return .text(403, refusal)
        }
        guard method == "GET" else { return .text(405, "Not in the demo") }
        switch path {
        case "/":
            guard let page else { return .text(404, "This build has no demo page.") }
            return Answer(status: 200, type: "text/html; charset=utf-8", body: page)
        case "/diff.js":
            guard let diffLibrary else { return .text(404, "This build has no diff page.") }
            return Answer(status: 200, type: "text/javascript; charset=utf-8", body: diffLibrary)
        case "/api/state": return .json(state(now))
        case "/api/usage": return .json(usage(now))
        case "/api/issues/counts": return .json(["repos": repos.map { ["repo": $0, "open": issues($0, now).count] }])
        case "/api/issues":
            let repo = URLComponents(url: url, resolvingAgainstBaseURL: false)?
                .queryItems?.first { $0.name == "repo" }?.value ?? ""
            return .json(["issues": issues(repo, now)])
        case "/api/merged": return .json(["prs": merged(now)])
        case "/api/gc": return .json(["remove": [] as [Any], "keep": [] as [Any]])
        case "/api/loops/choices": return .json(["loops": [] as [Any]])
        default: break
        }
        // Each loop row has a Prompt button: api/loops/<key>/prompt.
        if path.hasPrefix("/api/loops/"), path.hasSuffix("/prompt"),
           let prompt = loopPrompts[String(path.dropFirst("/api/loops/".count).dropLast("/prompt".count))] {
            return .json(["prompt": prompt])
        }
        // And an Edit button: api/loops/<key>/settings. Saving is refused.
        if path.hasPrefix("/api/loops/"), path.hasSuffix("/settings") {
            let key = String(path.dropFirst("/api/loops/".count).dropLast("/settings".count))
            if var mine = loopSchedules[key], let prompt = loopPrompts[key] {
                mine["prompt"] = prompt
                return .json(["file": "~/.config/hagos/config.toml", "mine": mine, "on": true])
            }
        }
        // api/agents/<pane>/screen, /messages, /diff, /pr, /merge and /commands.
        let parts = path.split(separator: "/", omittingEmptySubsequences: false)
        if parts.count == 5, parts[1] == "api", parts[2] == "agents",
           let agent = agents.first(where: { $0.pane == parts[3] }) {
            switch parts[4] {
            case "screen": return .json(["status": agent.status, "lines": agent.screen.map { ["runs": [["t": $0]]] }])
            case "messages":
                return .json(["status": agent.status, "more": 0,
                              "messages": agent.messages.map { ["from": $0.from, "text": $0.text] }])
            case "diff": return .json(["name": agent.name, "base": "main", "files": agent.files.map(\.json)])
            case "pr":
                guard let pr = agent.pr else { return .text(404, "No pull request") }
                return .json(pr)
            case "merge":
                guard let pr = agent.pr else { return .text(404, "No pull request") }
                return .json(["number": pr["number"] ?? 0, "state": "open", "head": String(repeating: "0", count: 40),
                              "base": "main", "method": "squash",
                              "blocks": [["reason": "The PR needs an approving review.", "next": "Ask someone to review it on GitHub."]]])
            case "commands": return .json(["commands": [["name": "plan", "about": "Make a plan first"]]])
            default: break
            }
        }
        return .text(404, "Not in the demo")
    }

    // MARK: Made-up data. Names and links are not real.

    static let repos = ["acme/app", "acme/server", "acme/ios"]

    struct Agent {
        var pane, name, repo, kind, status, description: String
        var minutes: Double
        var pr: [String: Any]?
        var screen: [String]
        /// What the Chat tab shows: who said it (you, agent), and what.
        var messages: [(from: String, text: String)] = []
        /// What the Diff page shows.
        var files: [File] = []
    }

    /// A changed file: its hunks, as git prints them.
    struct File {
        var path: String
        var isNew = false
        var hunks: String

        func count(_ sign: Character) -> Int {
            hunks.split(separator: "\n").count { $0.first == sign }
        }

        var json: [String: Any] {
            let patch = """
            diff --git a/\(path) b/\(path)
            \(isNew ? "new file mode 100644\n--- /dev/null" : "--- a/\(path)")
            +++ b/\(path)
            \(hunks)

            """
            return ["path": path, "added": count("+"), "deleted": count("-"), "patch": patch]
        }
    }

    static var agents: [Agent] { [
        Agent(pane: "w1:p1", name: "fix-login-redirect", repo: "acme/app", kind: "claude-code", status: "blocked",
              description: "Asks which page to open after sign-in", minutes: 24, pr: nil, screen: [
                "Two places send you on after sign-in:",
                "",
                "  1. session.ts keeps ?next=",
                "  2. router.ts always opens /home",
                "",
                "Keep ?next= (only for our own",
                "pages), or always open /home?",
              ], messages: [
                ("you", "After sign-in, open the page I came from."),
                ("agent", "Two places send you on after sign-in:\n\n1. `session.ts` keeps `?next=`\n2. `router.ts` always opens `/home`\n\nKeep `?next=` (only for our own pages), or always open /home?"),
              ]),
        Agent(pane: "w2:p1", name: "dark-mode-settings", repo: "acme/ios", kind: "codex", status: "working",
              description: "Adds a dark mode switch to Settings", minutes: 9, pr: nil, screen: [
                "Reading SettingsView.swift",
                "Adding Appearance: System, Light, Dark",
                "Running tests: 42 passed",
              ], messages: [
                ("you", "Let me switch to dark mode in Settings."),
                ("agent", "I added **Appearance** with System, Light and Dark options. System follows the phone’s setting."),
                ("you", "Will it remember my choice?"),
                ("agent", "Yes, it saves your choice on the device. All 42 tests passed. I’m checking the first launch too."),
              ], files: darkMode),
        Agent(pane: "w3:p1", name: "rate-limit-uploads", repo: "acme/server", kind: "claude-code", status: "done",
              description: "Limits uploads to 20 a minute per user", minutes: 95,
              pr: ["number": 142, "title": "Limit uploads to 20 a minute per user", "status": "waiting",
                   "url": "https://example.com/acme/server/pull/142",
                   "html": "<p>Uploads now stop at 20 a minute per user, with a clear error and a <code>Retry-After</code> header.</p><ul><li>Middleware in <code>uploads/limit.go</code></li><li>Tests for the limit and the reset</li></ul>",
                   "additions": limitUploads.map { $0.count("+") }.reduce(0, +),
                   "deletions": limitUploads.map { $0.count("-") }.reduce(0, +), "changedFiles": limitUploads.count],
              screen: [
                "Opened pull request #142.",
                "All checks passed.",
              ], messages: [
                ("you", "Limit uploads to 20 a minute per user."),
                ("agent", "Done. Uploads now stop at 20 a minute per user, with a clear error and a `Retry-After` header."),
                ("you", "ship it"),
                ("agent", "Opened pull request #142. All checks passed."),
              ], files: limitUploads),
    ] }

    static let darkMode = [
        File(path: "App/HagosDemoApp.swift", hunks: #"""
        @@ -4,8 +4,11 @@ import SwiftUI
         @main
         struct DemoApp: App {
        +    @AppStorage("appearance") private var appearance = Appearance.system
        +
             var body: some Scene {
                 WindowGroup {
                     HomeView()
        +                .preferredColorScheme(appearance.scheme)
                 }
             }
         }
        """#),
        File(path: "App/SettingsView.swift", hunks: #"""
        @@ -1,9 +1,25 @@
         import SwiftUI
         
        +enum Appearance: String, CaseIterable {
        +    case system, light, dark
        +
        +    var scheme: ColorScheme? {
        +        switch self {
        +        case .system: nil
        +        case .light: .light
        +        case .dark: .dark
        +        }
        +    }
        +}
        +
         struct SettingsView: View {
        +    @AppStorage("appearance") private var appearance = Appearance.system
        +
             var body: some View {
                 Form {
        -            Text("More settings soon")
        +            Picker("Appearance", selection: $appearance) {
        +                ForEach(Appearance.allCases, id: \.self) { Text($0.rawValue.capitalized) }
        +            }
                 }
             }
         }
        """#),
    ]

    static let limitUploads = [
        File(path: "uploads/handler.go", hunks: #"""
        @@ -18,7 +18,7 @@ import "net/http"
         
         // Routes adds the upload pages to mux.
         func Routes(mux *http.ServeMux, store Store) {
        -    mux.Handle("POST /uploads", upload(store))
        +    mux.Handle("POST /uploads", limit(20, time.Minute, upload(store)))
             mux.Handle("GET /uploads/{id}", show(store))
         }
         
        """#),
        File(path: "uploads/limit.go", isNew: true, hunks: #"""
        @@ -0,0 +1,17 @@
        +package uploads
        +
        +// limit lets each user through max times in every window. After that
        +// they get 429, and Retry-After says when to come back.
        +func limit(max int, window time.Duration, next http.Handler) http.Handler {
        +    seen := newCounter(window)
        +
        +    return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        +        n, reset := seen.add(userID(r))
        +        if n > max {
        +            w.Header().Set("Retry-After", seconds(time.Until(reset)))
        +            http.Error(w, "Too many uploads. Try again in a minute.", http.StatusTooManyRequests)
        +            return
        +        }
        +        next.ServeHTTP(w, r)
        +    })
        +}
        """#),
    ]

    static func state(_ now: Date) -> [String: Any] {
        let list: [[String: Any]] = agents.map { a in
            var o: [String: Any] = ["pane": a.pane, "name": a.name, "repo": a.repo, "kind": a.kind,
                                    "status": a.status, "started": iso(now, -a.minutes / 60)]
            o["description"] = a.description
            o["branch"] = "demo/\(a.name)"
            if let pr = a.pr {
                o["pr"] = pr["url"]
                o["prNumber"] = pr["number"]
                o["prStatus"] = pr["status"]
            }
            return o
        }
        let loops: [[String: Any]] = [
            ["key": "acme/app/dependencies", "name": "dependencies", "repo": "acme/app", "schedule": "at 02:00",
             "next": "in 9h", "on": true, "paused": false, "can_run": true, "busy": 0, "prs": 1, "unread": 1,
             "today": "-", "week": "$1.40",
             "last": ["text": "Updated 3 packages. Opened a pull request.", "started": iso(now, -7),
                      "pr": "https://example.com/acme/app/pull/88"]],
            ["key": "acme/server/flaky-tests", "name": "flaky-tests", "repo": "acme/server", "schedule": "at 06:00 on mon",
             "next": "in 3d", "on": true, "paused": false, "can_run": true, "busy": 0, "prs": 0, "unread": 0,
             "today": "-", "week": "-"],
        ]
        return [
            "agents": list, "loops": loops, "loopTemplates": [] as [Any], "jobs": [] as [Any], "queue": [] as [Any],
            "loopRunAgent": true,
            "drafts": [] as [Any], "pages": [] as [Any], "repos": repos, "repoDirs": [] as [Any],
            "defaultRepo": "acme/app", "kinds": ["claude-code", "codex"], "harness": "claude-code",
            "choices": ["claude-code": ["models": ["opus", "sonnet"], "efforts": ["low", "medium", "high"]],
                        "codex": ["models": ["gpt-5"], "efforts": ["low", "medium", "high"]]],
            "machines": [] as [Any], "gh": true,
        ]
    }

    /// The prompt of each loop in state, by key.
    static let loopPrompts = [
        "acme/app/dependencies": "Update outdated packages, run the tests, and open one pull request with the changes.",
        "acme/server/flaky-tests": "Find tests that failed and then passed on main this week. Fix the cause, or open an issue for each.",
    ]

    /// The schedules of the loops, as their tables in config.toml set them.
    static var loopSchedules: [String: [String: Any]] { [
        "acme/app/dependencies": ["at": ["02:00"]],
        "acme/server/flaky-tests": ["at": ["06:00"], "days": ["mon"]],
    ] }

    static func usage(_ now: Date) -> [String: Any] {
        ["plans": [
            ["tool": "claude-code", "title": "Claude Code", "status": "", "limited": false, "seen": iso(now, 0),
             "windows": [["name": "5h", "title": "5 hours", "used": 38, "resetsAt": iso(now, 2.5)],
                         ["name": "7d", "title": "week", "used": 61, "resetsAt": iso(now, 70)]]],
            ["tool": "codex", "title": "Codex", "status": "", "limited": false, "seen": iso(now, 0),
             "windows": [["name": "5h", "title": "5 hours", "used": 12, "resetsAt": iso(now, 4)]]],
        ]]
    }

    static func issues(_ repo: String, _ now: Date) -> [[String: Any]] {
        let all: [String: [(Int, String, Double)]] = [
            "acme/app": [(311, "Sign-in loses the page you came from", 3), (305, "Search box is too small on phones", 30)],
            "acme/server": [(140, "Uploads can be sent without a limit", 50)],
            "acme/ios": [(77, "Support dark mode", 5), (74, "Crash when the photo picker closes", 26), (70, "Show the build number in Settings", 120)],
        ]
        return (all[repo] ?? []).map { n, title, hours in
            var issue: [String: Any] = ["number": n, "title": title, "url": "https://example.com/\(repo)/issues/\(n)",
                                        "author": "demo", "updatedAt": iso(now, -hours)]
            if let a = agents.first(where: { $0.repo == repo && $0.status == "blocked" }), n == (all[repo]?.first?.0 ?? 0) {
                issue["pane"] = a.pane
                issue["agent"] = a.name
            }
            return issue
        }
    }

    static func merged(_ now: Date) -> [[String: Any]] {
        [
            ["repo": "acme/app", "number": 87, "title": "Cache the home page for a minute", "url": "https://example.com/acme/app/pull/87",
             "additions": 40, "deletions": 6, "mergedAt": iso(now, -5), "checkout": "acme/app"],
            ["repo": "acme/ios", "number": 31, "title": "Remember the last open tab", "url": "https://example.com/acme/ios/pull/31",
             "additions": 75, "deletions": 18, "mergedAt": iso(now, -28), "checkout": "acme/ios"],
        ]
    }

    /// now plus hours, as RFC 3339.
    static func iso(_ now: Date, _ hours: Double) -> String {
        now.addingTimeInterval(hours * 3600).formatted(.iso8601)
    }
}
