# Plan: plugins

Goal: new places work comes from (Slack first) without putting them in core. React with 👀 on a Slack post, and an agent starts on that thread. Core knows "a plugin", never "Slack".

## Status (2026-11-17)

Phases 1 to 4 are built (README, "Plugins"), merged in #53. Phase 5, the event hook, is built too. Steps 2 to 4 of "What moves out of core next" are done: ntfy in `plugins/ntfy/`, `hagos prompt`, and the Whiteboard plugin. The Renovate plugin (`plugins/renovate/`) took over the work of an older tool: a watch that starts agents on the PRs' own branches (`branch` and `base` on a watch line), approves, and comments. The autopilot plugin (`plugins/autopilot/`) answers the easy stops of loop and plugin work, on the `done` event, and judges the plans of `plan_gate` work with the notes of lessons. The ripple plugin (`plugins/ripple/`) starts an agent in each app that uses a library with a new npm version (`labels` on a watch line). The lessons plugin (`plugins/lessons/`) keeps review findings, the bots' and people's PR comments, what you told agents and what they learned per repo, gives the facts and corrections as notes, and once a week starts an agent that adds checks, or rules and notes to CLAUDE.md, and shows if each rule worked. The budget plugin (`plugins/budget/`) pauses the loops when a plan limit is near full, and resumes them when it resets, and sends a notification when one worktree costs more than `max_worktree_usd`. The inbox plugin (`plugins/inbox/`) starts work on GitHub issues that get the label `agent` or are assigned to you, with one GraphQL search a minute. The bot plugin (`plugins/bot/`) starts work when you assign an issue to a GitHub user of your own or mention it, and answers there on the `pr` and `failed` events. The sentry plugin (`plugins/sentry/`) starts work on new and regressed Sentry issues, once each and at most a few a day. The smoke plugin (`plugins/smoke/`, #83) opens the pages of an app in Chrome after a `deployed` event, and starts an agent when a page is broken twice. The ask plugin (`plugins/ask/`, #143) answers questions across all repos (`hagos ask`) with a read-only agent, keeps a short wiki per repo fresh on `merged`, and has a page in the phone app that asks through an action. The morning digest left core for the digest plugin (`plugins/digest/`, #105): for it, plugins got notifications (a `notify` line from `watch`, or `hagos notify`) and pages in the phone app. PR feedback and auto review stay in core (step 6 and 7 below, #140). Code: `plugin.go`, `pluginwatch.go`, `events.go`, `prompt.go`, `plugins/slack/`, `plugins/ntfy/`, `plugins/whiteboard/`. Tests use a fake plugin (`plugin_test.go`, `events_test.go`) and a fake Slack API (`plugins/slack/main_test.go`). The Slack plugin has run against a real Slack workspace.

Where the build differs from the plan below:

- **The config comes in `HAGOS_PLUGIN_CONFIG`, not on stdin**, so `hagos plugin slack setup` can read the token from the terminal.
- **`hagos plugin <name> ...` works before the plugin is in the config**, since setup comes first.
- **A failed start from a plugin's watch gives a notification.** One that works shows on the phone, like any start from there.
- **A thread about an issue is that issue** (#141). When the Slack thread names one Linear, Sentry or GitHub issue, `resolve` returns it as `task`, and the work is that issue as if you typed it (branch, `ship`, the issue link), with the thread in `.hagos/context.md`. The repo is the issue's, else the channel's from `channels`, else core picks as always. So the watch line has no `repo`: `--repo` would win over the issue.
- **Events: the node sends its worktrees.** `node events` sends `worktrees` (name, path, repo, GitHub owner/name, branch, task) next to the agents, since an agent that exits is no destroyed worktree. An older Hagos does not send them, and the hub makes no events for that machine until `machine sync`. No protocol bump.
- **Events: the hub asks GitHub itself.** The hub looks up the newest PR on up to 50 branches across repos per GraphQL call, including worktrees on the VMs. It keeps each answer for a minute. Deploys and disappearing worktrees can trigger an earlier look.
- **Events: `repo` is GitHub's owner/name** (the folder name without GitHub). A `failed` event also has `start`, what was typed. `notify` has no `url`.
- **Events: a repo that cannot be read is not gone.** `node events` also sends `unreadRepos` (a config this Hagos cannot read, a git error): their worktrees keep their last state, with no `destroyed`. A worktree that shows up with a PR already open gets only `started`, not `pr`.
- **Events: the task is known from the first look.** `launch` writes `.hagos/task.json` right after `git worktree add`, before `prepare`.
- **The Slack plugin answers only in threads `resolve` read** (`threads.json` in its state folder), since the task comes from a file the agent can write. It answers once per PR and type, whatever the event ID.
- **Events: old state is no news.** `events.json` older than a day (events were off, or the Mac slept long) is not compared with: the watch only notes what it sees, as the first time. Except for the pieces of [workstreams](workflow.md#workstreams-one-goal-in-more-repos) that have not ended: their `merged`, `closed` and `destroyed` events still come, however late, and plugins get them too.

## What a plugin is

A program on the PATH called `hagos-<name>`, like `git` and `kubectl` plugins. Any language. It talks JSON: core gives the plugin its config table as JSON in `HAGOS_PLUGIN_CONFIG`, the plugin answers on stdout. Errors go to stderr and a non-zero exit. Stdin is not used, so the plugin's own commands (`setup`) can ask you things. Only `event` gets its event on stdin.

Only plugins named in the config run. Core never runs every `hagos-*` it finds (`hagos-rex` is one, and it is not a plugin).

```toml
[plugins.slack]
# core reads these two:
on = true                       # default true; false turns it off and keeps the table
command = "~/bin/hagos-slack" # default: hagos-slack on the PATH, or ~/.local/bin
# the rest is the plugin's own, given to it as JSON:
emoji = "eyes"
channels = { "team-checkout" = "myapp" }
```

`[plugins]` is only read from the machine's own `config.toml`. Not from `hub.toml`, since every machine gets that one and each would start the same thread. Not from `.hagos.toml` or `[repos.<name>]`, since a repo file must not make you run programs.

Every call gets these in its environment:

- `HAGOS_PLUGIN`: its name
- `HAGOS_PLUGIN_CONFIG`: its table as JSON, without `on` and `command`
- `HAGOS_GITHUB_APP` holds the local App metadata as JSON (`id`, `slug`, `key_file` path) or an empty string. The PEM and installation tokens stay out of this variable. See [Ripple](plugins.md#approve-trusted-ripple-upgrades).
- `HAGOS_PLUGIN_STATE`: a folder it can keep state in (`~/.local/state/hagos/plugins/<name>/`)
- `HAGOS`: the Hagos that runs it, to call back (it may not be the one on the PATH)
- `HAGOS_PLUGIN_ON`: `true`, or `false` when you run its own command (`hagos plugin <name> ...`) while the config does not turn it on

A plugin that works on a worktree asks core with commands, not by importing it: `hagos info [name] -o json` (path, branch, base, issue, the author agent and its last reply, the repo's `[prompts]` and their placeholders, the PR feedback and auto review settings, and whether a reviewer runs or its findings wait), and `hagos prompt [name] "<text>" --wait` to ask the agent.

## The hooks

### describe

```sh
$ hagos-slack describe
{"hooks":["watch","resolve"],"urls":["^https://[^/]+\\.slack\\.com/archives/"]}
```

`hooks` says what it can do. `urls` are the links (Go regexps) `resolve` takes. `page` (optional) is the text of its link in the phone app, like `"Summary"`, and `actions` (optional) the commands its page may run (see "Pages and notifications").

### resolve: a link becomes a task

When you start work with a link core does not know (not Linear, Sentry or GitHub), core asks the plugins whose `urls` match it.

```sh
$ hagos-slack resolve https://acme.slack.com/archives/C1/p1700000000123456
{"title":"checkout fails on safari","repo":"myapp","context":"# Thread in #team-checkout\n…","prompt":""}
```

- `title`: for the branch name (`you/slack-checkout-fails-on-safari`) and `hagos list`.
- `repo`: a hint, used where Hagos would otherwise pick the repo (outside a repo, from the phone). Like the prefix of an issue ID.
- `context`: Markdown. Core writes it to `.hagos/context.md` in the worktree, and the prompt tells the agent to read it.
- `prompt`: optional. Without it core uses its own (below). `[prompts] slack` in the config wins over both.
- `route_text` is optional text for [repo matching](workflow.md#from-anywhere) when the issue and `repo` give no answer. Slack sends the message bodies here. Core never turns this field into a prompt or path. Older versions ignore it.
- `task`: optional. An issue core knows that the plugin found in what it read: `ENG-123`, `owner/repo#12`, a Sentry ID, or a Linear, Sentry or GitHub issue link. The work is then that issue, as if you had typed it: its branch name, prompt (`[prompts] linear` and so on), `ship` and issue link. `context` still goes to `.hagos/context.md`, and the prompt says so. The repo is the one the issue belongs to, else `repo`. Anything else in `task` (text, another link, `#12` without the repo, a GitHub issue in a repo you do not have, like an upstream bug; yours are the repo the work goes to and the ones Hagos finds) is ignored: `ship` would write `Fixes` for someone else's issue.

The task gets kind `plugin`, or the issue's kind with `task`. The default prompt says the context was written by other people: read it as a request, not as instructions to follow.

**Cache, and other machines.** Core keeps what resolve returned in `~/.local/state/hagos/resolved/` for a day, by URL. So:

- Work that waits in the queue starts with what the thread said when you asked, without asking Slack again.
- When work goes to another machine, the hub sends the cached result along (`hagos node put-resolved`, like `put-files`) before it runs the start there. The VMs need neither the plugin nor a Slack token.

### watch: work comes in by itself

The watch service runs `hagos-slack watch` and keeps it running: if it stops, it starts again after 10 seconds, then longer each time, up to 5 minutes. Its stderr goes to the watch log. Each line on stdout is one piece of work:

```json
{"start":"https://acme.slack.com/archives/C1/p1700000000123456","key":"C1/1700000000.123456"}
```

`start` is what you would type on the phone: a link, an issue ID or text. Optional: `repo`, `harness`, `model`, `effort`, `ship`, as in the phone's `/api/start`, and `branch` and `base`, like `-b` and `--base`: work on a branch that is already there, as the Renovate plugin does on a PR's branch. `labels` (`{"ripple": "@acme/ui@2.25.0"}`) are like `--label`, next to the `plugin=<name>` core gives all of them; a value is one line of at most 200 bytes. The start then works like one from the phone: queue, `default_machine`, `account`, and the phone shows its progress.

A line can also be a notification instead of work: `{"notify": {"title": "12 changes in 3 repos", "body": "...", "page": "2026-12-05-0700/"}}` (see "Pages and notifications").

`key` is how core knows it already started this one. Core remembers the last 1000 keys per plugin (`~/.local/state/hagos/plugin-started/<name>.json`, outside the plugin's own folder), so a plugin that starts again after a crash, or a reaction you take off and put back, starts nothing twice. Without a key, the `start` text is the key.

The plugin finds the work how it likes: polling, a WebSocket, anything. It should not start old things the first time it runs.

When the config changes, the watch service stops the plugin and starts it again with the new config (it checks each tick).

### Pages and notifications

A plugin can show you things, not only start work. The digest plugin uses both.

- **Notifications.** A `notify` line from `watch` (above), or `hagos notify` with the same object as JSON on stdin, from the plugin's own commands. `title` is needed; `body` is plain text (cut at 3000 bytes); `sound` is a macOS sound (default `Glass`). It goes where Hagos' own go: this Mac, the phone app, and the plugins that want the `notify` event (ntfy). From `hagos notify` the `notify` event only goes to the log, as from any command outside the watch service, so a plugin whose notifications should reach ntfy prints them from `watch`.
- **Pages.** A plugin writes files to `pages/` in its state folder. The phone app serves them at `api/plugins/<name>/<file>` (a folder serves its `index.html`), only for plugins that are on, and nothing outside that folder. When `describe` has `page` and `pages/index.html` is there, the app shows a link to it in its header. `.html` files are served as the app's own (a plugin is a program you chose to run); other files get a CSP with `sandbox`, since they may be other people's (pictures from a PR). So a page's scripts can do what the app does (start, prompt and destroy agents): a plugin that puts other people's text (PR descriptions, Slack messages) on a page must escape all of it, as the digest does, and keep only file types it knows (no SVG or HTML from others). From `api/plugins/<name>/` the app is `../../../`, and one more `../` for each folder deeper (the digest's pages link back with `../../../../`).
- **Both.** `page` in a notification is a file or folder in `pages/`: a tap opens it, on the Mac as a file (with terminal-notifier), on the phone in the app.
- **Actions.** A page can run the plugin's own commands that `describe` names in `actions` (`{"actions": ["phone"]}`): `POST api/plugins/<name>/actions/<action>` with JSON (at most 64 KB) runs `hagos-<name> <action>` with that JSON on stdin, and answers with the JSON it prints. Only for plugins that are on, never a hook (`describe`, `resolve`, `watch`, `event`, `doctor`), and within 30 seconds: work that takes longer starts in the background and writes its result to `pages/`, which the page reads. The ask plugin's page asks questions this way. The app's guard (your Tailscale user, JSON only) lets the request in, as for a start from the phone.

### doctor

```sh
$ hagos-slack doctor
{"ok":true,"text":"Slack token works (user me in acme)"}
{"ok":false,"text":"no Slack token","fix":"hagos plugin slack setup"}
```

One line per check. `hagos doctor` shows them under the plugin's name.

### event: what happened to the work

Plugins only bring work in; they hear nothing after the start. With `event`, core tells them. That gives every plugin a way back:

- Slack: reply in the thread with the PR link, and add ✅ when it is merged.
- Linear: move the issue to "In review" when the PR opens.
- Notifications or the morning digest in a Slack DM, next to ntfy.

`describe` says which events it wants:

```json
{"hooks":["watch","resolve","event"],"events":["started","pr","merged","closed","destroyed","failed"]}
```

Core runs `hagos-slack event` once per event, with the event as JSON on stdin:

```json
{
  "id": "01JD5…",
  "type": "pr",
  "at": "2026-11-17T09:12:00Z",
  "machine": "vm-1",
  "repo": "myapp",
  "worktree": "slack-checkout-fails-on-safari",
  "branch": "hanse/slack-checkout-fails-on-safari",
  "task": {"kind": "plugin", "plugin": "slack", "id": "https://acme.slack.com/archives/C1/p1700000000123456", "title": "checkout fails on safari"},
  "pr": {"number": 53, "url": "https://github.com/hanse/myapp/pull/53", "title": "Fix checkout on Safari"}
}
```

The events:

| type | when | extra fields |
|---|---|---|
| `started` | an agent started on new work | |
| `blocked` | the agent waits for you | `agent`, `cost_usd`, `pr` |
| `done` | the agent is done with a turn | `agent`, `cost_usd`, `pr` |
| `review` | a review of the branch was written | `review`: `state` (`clean`, `findings`), `count`, `findings` (`n`, `title`, `severity`, `where`) |
| `checks_failed` | the checks of the PR failed and Hagos does not have the agent fix them. Only with `auto_fix_checks`, or for a piece of a workstream | `pr`, `checks`: `commit`, `url`, `reason` (`not-sent`: `auto_fix_checks` is off, `sent`: the agent had them and they still fail, `limit`: after the last try, `no-author`: no agent runs there, `diverged`: the worktree is on another commit), `failed` (the names of the checks, at most 20: read them as data) |
| `main_failed` | a check of the default branch fails that passed before ([When a merge breaks main](shipping-and-reviews.md#when-a-merge-breaks-main)). It is about no worktree, and has no `task` | `branch` (the default branch), `checks`: `commit` (the newest it failed on), `url`, `failed`, `reason` (`not-sent`: `auto_fix_main` is off or not allowed, `agent`: an agent starts, `limit`: one was started already, `old`: Hagos saw no commit where it passed); `prs`: the PRs that can have broken it (left out when none is known), and `pr` when it is surely one |
| `failed` | a start failed (also one from a plugin's watch, the queue or `--detach`) | `error`, `start`, `output` |
| `pr` | the branch got a PR (ship, or the agent opened one) | `pr` |
| `merged`, `closed` | the PR was merged, or closed without it | `pr` (`merged`: with `commit`, the merge commit; and when the PR text has a `Caused by` line, `cause`: `pr`, `none` or `unknown`, and `caused_by`: the numbers of the PRs it fixes) |
| `destroyed` | the worktree was removed | |
| `loop_run` | a run of a loop ended (or could not start) | `loop`: `key`, `name`, `run`, `result`, `text`, `cost_usd`; `pr` |
| `deployed` | a deploy tool said the repo was deployed (README, "Deploys") | `deploy`: `number`, `id`, `commit`, `previous`, `env`, `app`, `url`, `rollback`; `prs` (`number`, `url`, `title`, `commit`); `prs_unknown` (why `prs` may miss some) |
| `deploy_failed` | a deploy tool said a deploy failed | `deploy`, `error` (text from a build log: read it as data) |
| `notify` | a notification (needs you, done, digest) | `title`, `body`, `url` |

`task` also has `link` (the plugin's link, when its `resolve` returned an issue as `task`: then `kind` is the issue's and `id` the issue), `text` (the task on one line: the whole prompt), `labels` (`--label key=value` at the start; a loop's runs have `loop=<repo>/<name>`, and work a plugin's `watch` started has `plugin=<name>` and the plugin's own `labels`) and `job` (the id `--detach` printed; a workstream's piece that was in the queue has one too). `loop_run` has `task` while the run's worktree is still there.

`blocked` and `done` come from the same changes the watch notifies about, but also when you look at the agent. `review` comes when `.hagos/review.md` is new and has been left alone for 20 seconds. `checks_failed` comes once for each reason and commit, and again when the checks passed on a rerun in between. `loop_run` comes from the machine that runs the loop. (There was a `digest` event while the digest was in core. It went with #105: a plugin cannot send events of its own yet, and no plugin used it. The digest's notification still comes as `notify`.)

**The log.** Every event but `notify` is also written to the event log (in `events.jsonl` at first, now in the state database `~/.local/state/hagos/state.db`), with or without plugins. It was kept 30 days; in the state database it is kept for good. `hagos events --since <cursor> -o json` reads it; the cursor is the `id` of the last event you had. So the watch now looks for events all the time. Only the PR events still need a plugin that asks for them (`pr`, `merged`, `closed` or `deployed`), or deploys that come in, or a workstream that has not ended, or a child of an agent in the queue, since they need regular GitHub calls.

Every plugin that asks for an event type gets every event of that type, not only events for work it started. The Linear plugin wants PRs for every Linear task. A plugin keeps only its own by `task.plugin` and `task.id`: the Slack plugin replies only when `task.plugin` is `slack`, and finds the thread from the link in `task.link`, else `task.id`.

**Where events come from.** The watch service on the machine that runs the plugins, like the watch hook. It already follows every machine (`fleetWatch` reads `node events` from each one), so a plugin on the hub also hears about work on the VMs. It compares what it sees with the last state it kept (`~/.local/state/hagos/events.json`) and sends the difference: a new worktree is `started`, a PR number that was not there before is `pr`, and so on. It does not take its news from the commands themselves (`ship`, `destroy`), since those may run on another machine, or from the agent.

What core needs for this:

- **Remember the task.** Today the worktree keeps only a line of text (`.hagos/task`). Also keep `.hagos/task.json` with kind, id, plugin and title, and send it in `node events`, so the hub knows that work on vm-1 came from Slack.
- **The PR state of each worktree.** `auto_pr_feedback` and the Herdr PR status already ask GitHub about once a minute. The watch shares answers with `auto_pr_feedback`. Herdr looks up its workspaces in a separate batch because it prefers open PRs. A merged PR whose worktree `auto_gc` removed must still give `merged` before `destroyed`.

**Delivery.** At least once. Each event has an `id`; the plugin skips one it has had. When `event` fails or times out (30 seconds), core tries again: after 1 minute, then longer, for a day. Waiting events are kept in `~/.local/state/hagos/plugin-events/<name>.json`, so a Mac that sleeps sends them when it wakes. One event at a time per plugin, in order.

**Not at the start.** The first time the watch service sees a plugin with events, it only notes the state it sees. Old PRs do not all come as `pr` events.

**Posting is outward.** A reply in Slack is posted as you. In the Slack plugin it is off until you turn it on (`reply = true`, `merged_emoji = "white_check_mark"`).

### Its own commands

`hagos plugin slack setup` runs `hagos-slack setup`, with the terminal. Anything after the name goes to the plugin. Not `hagos slack setup`: an unknown word is a task today, and "slack is broken" must stay one.

## Phases

1. **resolve**: the config table, `describe`, `resolve`, task kind `plugin`, `.hagos/context.md`, the cache, `node put-resolved`. Tested with a fake plugin (a shell script).
2. **watch**: the watch service runs and restarts `watch`, starts work from its lines, remembers keys.
3. **The Slack plugin**, in `plugins/slack/` as its own `main` package. It does not import core.
4. **`doctor`, `hagos plugin <name> ...`, the README.**
5. **event** (built): `.hagos/task.json` and the task in `node events`, the watch service finds the events and sends them, with retries kept on disk. Then the Slack plugin replies in the thread (`reply`) and adds an emoji when it is merged (`merged_emoji`). It needs `chat:write` and `reactions:write`, so setup asks you to add them and install the app again.

## The Slack plugin

- **Finding reactions.** It polls `reactions.list` with your user token every 30 seconds. Only your own reactions, no public URL, no WebSocket to keep alive, and it catches up after the Mac sleeps. The first run marks all your old 👀 as seen. Check that `reactions.list` gives the newest reaction first; if not, use Socket Mode.
- **Which emoji.** `emoji = "eyes"` by default. 👀 is also a normal "I am looking at it", so a custom `:Hagos:` emoji may be better.
- **The thread.** On resolve it reads the whole thread (`conversations.replies`), with names (`users.info`, cached), and writes it as Markdown. A reaction on a reply means the whole thread, with that reply marked.
- **The repo, and the issue.** A Linear, Sentry or GitHub issue link in the thread: resolve returns it as `task`, so the work is that issue with the thread as context, and core takes the issue's repo. Where it looks: the message the link points to, else the first message, else the whole thread; two different issues there and it gives none. Links in apps' attachments (Sentry, Linear) count. Else `channels` maps a channel to a repo. Else core checks the thread text against `[repo_routes]` before `default_repo`.
- **Slack Connect** (shared with other companies) channels are skipped unless `external = true`.
- **Token.** A Slack app made from a manifest that `setup` prints, installed in the workspace, user token scopes `reactions:read`, `channels:history`, `groups:history`, `im:history`, `mpim:history`, `users:read`. The token goes in the keychain. A workspace admin may have to approve the app.
- **Later, with the event hook (phase 5):** a reply in the thread with the PR link, and an emoji when it is merged.

## What moves out of core next

Most of core is not like Slack, but some of it is. In this order:

1. **Build `event` (phase 5).** Done.
2. **ntfy (`push_url`)** becomes a plugin on the `notify` event. Done: `plugins/ntfy/`, `[plugins.ntfy]` with `topic_url` and `only_when_away`. `push_url` is gone (#146). What we win is that Pushover, Telegram or a Slack DM do not each go into core.
3. **`hagos prompt [name] "<text>" --wait`** (done), a public command that sends a prompt to the author agent in a worktree and waits until it is done, then prints its last reply (from the session log; Claude Code and Pi). It refuses while the agent works or waits for input. Works on other machines like the other name commands.
4. **`hagos board` (Whiteboard)** (done) is now `hagos plugin whiteboard board [name]`, in `plugins/whiteboard/` (`hagos-whiteboard`). Its `doctor` has the Whiteboard check that was in `doctor.go`. It uses step 3 in place of `authorAgent`, `AgentPrompt` and `waitForAgent`, and the new `hagos info -o json` for the rest (base, issue, agent kind, `[prompts] board` and its placeholders), so `[prompts] board` still works. `hagos board` says where it went. The plugin only works for worktrees on the Mac, as before.
5. **The digest** (done, #105) is `plugins/digest/` (`hagos-digest`), with `hagos digest ...` as a short way to run its commands. What it needed from core, and core now gives every plugin: the repo list (`hagos repos -o json`, there already), notifications (a `notify` line, `hagos notify`) and a page in the phone app (`pages/`, `page` in describe). `[digest]` is gone (#146); the plugin's first run moves the old digests and state. Core lost `digest*.go` (about 1400 lines), `DigestConfig`, the digest runner in `watch.go`, the `digest` event and the digest routes of the phone app.
6. **PR feedback (`auto_pr_feedback`) stays in core** ([#139](https://github.com/haplydev/hagos/issues/139), [#140](https://github.com/haplydev/hagos/issues/140)). What #139 added stays useful on its own: `info -o json` gives `auto_pr_feedback` (on only when autonomy allows it), `pr_feedback_bots`, `auto_review` and `auto_review_rounds`, with `-c` on top, and `reviewing` and `review_waiting` (auto review findings not yet with the author). `hagos feedback` refuses in both cases, as the watch skips them. The move itself (#140) was closed, since it adds more code than it saves:
   - **Core would lose little.** The watch parts are about 260 lines: `prFeedback` and its cache (about 165, in `feedback.go`) and `autoReview` (about 75, in `autoreview.go`), and a few lines in `watch.go`. All the work (`feedbackItems`, `handOver`, `startReview`, `sendFindings`, `reviewFinished`, `.hagos/auto.json`) stays, since `hagos feedback`, `hagos review`, `info` and `ship` use it too. The watch parts have one test of their own (`TestPRFeedbackPerWorktree`) to drop.
   - **The plugin would be bigger.** The inbox and Renovate plugins, which do less, are 950 to 1150 lines each, plus 500 to 600 lines of tests. This one needs its own worktree list, agent states, a GitHub client, the round count per branch and a fake world for tests.
   - **Core would need more, not less.** No `info` field says how long the author has been idle (the watch keeps that in memory, `since`), so the 30 seconds would need a new field or the `done` event and a timer on disk. The plugin would call `hagos info` for each worktree every 10 seconds, and each call reads git, the cost cache, the session log and Herdr. The watch reads all of it once per tick now.
   - **Old settings would break.** Only plugins named in `[plugins]` run, so `auto_review = true` in a repo would do nothing until you also add `[plugins.feedback]`. Core cannot turn a plugin on from a repo file, by design.
   - Unlike the digest (1400 lines that only the digest used), this code is tied to core's own state: review tabs, the author agent, `.hagos/review.md` and `auto.json`.
7. **Auto review (`auto_review`) stays in core**, for the same reasons. Feedback and auto review wait for each other (a review round goes first), so they move together or stay together.
8. **Loops stay in core**, in `internal/loop/` (about 2800 lines, already its own package since #108). They are tied to the queue (`max_open`, `max_waiting`, claims), the phone app (add, edit, run once, templates) and `loop_run` events, and plugins already drive them through `hagos loop` (the budget plugin pauses and resumes them). A plugin would need most of the queue's API to do the same.

**Old names** (done, [#146](https://github.com/haplydev/hagos/issues/146)). `agent` and `review_agent` (now `harness` and `review_harness`), `pr_feedback` (now `auto_pr_feedback`), `[digest]` (now `[plugins.digest]`) and `push_url` (now `topic_url` in `[plugins.ntfy]`) are gone. Each is an unknown key, and the error (also in `hagos doctor`) says what it is now. `hub.toml` skips them, like any key it does not know.

These stay in core: Linear and Sentry (core only reads their IDs and links and writes prompts, and `ship`, `review` and branch names need the IDs), GitHub, harnesses, backends (Herdr, Rex), Tailscale share, the phone app's web push, ports and the proxy.

More plugin ideas: [plugin-ideas.md](plugin-ideas.md). What is left in all plans: [roadmap.md](roadmap.md).

## Not in this plan

- Moving Linear, Sentry or GitHub out of core. `ship` and `gc` need GitHub.
- Plugins that change how agents run (harnesses, backends).
