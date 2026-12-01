# Plan: plugins

Goal: new places work comes from (Slack first) without putting them in core. React with 👀 on a Slack post, and an agent starts on that thread. Core knows "a plugin", never "Slack".

## Status (2026-11-17)

Phases 1 to 4 are built (README, "Plugins"), merged in #53. Phase 5, the event hook, is built too. Steps 2 to 4 of "What moves out of core next" are done: ntfy in `plugins/ntfy/`, `agentctl prompt`, and the Whiteboard plugin. The Renovate plugin (`plugins/renovate/`) took over the renovatefix repo: a watch that starts agents on the PRs' own branches (`branch` and `base` on a watch line), approves, and comments. The autopilot plugin (`plugins/autopilot/`) answers the easy stops of loop and plugin work, on the `done` event. The ripple plugin (`plugins/ripple/`) starts an agent in each app that uses a library with a new npm version (`labels` on a watch line). The lessons plugin (`plugins/lessons/`) keeps review findings and the bots' PR comments per repo, and once a week starts an agent that adds rules to CLAUDE.md. The budget plugin (`plugins/budget/`) pauses the loops when a plan limit is near full, and resumes them when it resets. Code: `plugin.go`, `pluginwatch.go`, `events.go`, `prompt.go`, `plugins/slack/`, `plugins/ntfy/`, `plugins/whiteboard/`. Tests use a fake plugin (`plugin_test.go`, `events_test.go`) and a fake Slack API (`plugins/slack/main_test.go`). Not yet tried against a real Slack workspace.

Where the build differs from the plan below:

- **The config comes in `AGENTCTL_PLUGIN_CONFIG`, not on stdin**, so `agentctl plugin slack setup` can read the token from the terminal.
- **`agentctl plugin <name> ...` works before the plugin is in the config**, since setup comes first.
- **A failed start from a plugin's watch gives a notification.** One that works shows on the phone, like any start from there.
- **The Slack plugin does not hand Linear, Sentry or GitHub links in a thread to core yet.** The repo comes from `channels`, else `default_repo`.
- **Events: the node sends its worktrees.** `node events` sends `worktrees` (name, path, repo, GitHub owner/name, branch, task) next to the agents, since an agent that exits is no destroyed worktree. An older agentctl does not send them, and the hub makes no events for that machine until `machine sync`. No protocol bump.
- **Events: the hub asks GitHub itself.** One GraphQL call per repo with worktrees, at most once a minute, with the newest PR of each branch. It works the same for worktrees on the VMs, and only runs when a plugin wants `pr`, `merged` or `closed`. The PR checks we had (`auto_pr_feedback`, the phone's list) only cover some local worktrees.
- **Events: `repo` is GitHub's owner/name** (the folder name without GitHub). A `failed` event also has `start`, what was typed. `notify` has no `url`.
- **Events: a repo that cannot be read is not gone.** `node events` also sends `unreadRepos` (a config this agentctl cannot read, a git error): their worktrees keep their last state, with no `destroyed`. A worktree that shows up with a PR already open gets only `started`, not `pr`.
- **Events: the task is known from the first look.** `launch` writes `.agentctl/task.json` right after `git worktree add`, before `prepare`.
- **The Slack plugin answers only in threads `resolve` read** (`threads.json` in its state folder), since the task comes from a file the agent can write. It answers once per PR and type, whatever the event ID.
- **Events: old state is no news.** `events.json` older than a day (events were off, or the Mac slept long) is not compared with: the watch only notes what it sees, as the first time.

## What a plugin is

A program on the PATH called `agentctl-<name>`, like `git` and `kubectl` plugins. Any language. It talks JSON: core gives the plugin its config table as JSON in `AGENTCTL_PLUGIN_CONFIG`, the plugin answers on stdout. Errors go to stderr and a non-zero exit. Stdin is not used, so the plugin's own commands (`setup`) can ask you things. Only `event` gets its event on stdin.

Only plugins named in the config run. Core never runs every `agentctl-*` it finds (`agentctl-rex` is one, and it is not a plugin).

```toml
[plugins.slack]
# core reads these two:
on = true                       # default true; false turns it off and keeps the table
command = "~/bin/agentctl-slack" # default: agentctl-slack on the PATH, or ~/.local/bin
# the rest is the plugin's own, given to it as JSON:
emoji = "eyes"
channels = { "team-checkout" = "myapp" }
```

`[plugins]` is only read from the machine's own `config.toml`. Not from `hub.toml`, since every machine gets that one and each would start the same thread. Not from `.agentctl.toml` or `[repos.<name>]`, since a repo file must not make you run programs.

Every call gets these in its environment:

- `AGENTCTL_PLUGIN`: its name
- `AGENTCTL_PLUGIN_CONFIG`: its table as JSON, without `on` and `command`
- `AGENTCTL_PLUGIN_STATE`: a folder it can keep state in (`~/.local/state/agentctl/plugins/<name>/`)
- `AGENTCTL`: the agentctl that runs it, to call back (it may not be the one on the PATH)

A plugin that works on a worktree asks core with commands, not by importing it: `agentctl info [name] -o json` (path, branch, base, issue, the author agent and its last reply, the repo's `[prompts]` and their placeholders), and `agentctl prompt [name] "<text>" --wait` to ask the agent.

## The hooks

### describe

```sh
$ agentctl-slack describe
{"hooks":["watch","resolve"],"urls":["^https://[^/]+\\.slack\\.com/archives/"]}
```

`hooks` says what it can do. `urls` are the links (Go regexps) `resolve` takes.

### resolve: a link becomes a task

When you start work with a link core does not know (not Linear, Sentry or GitHub), core asks the plugins whose `urls` match it.

```sh
$ agentctl-slack resolve https://oda.slack.com/archives/C1/p1700000000123456
{"title":"checkout fails on safari","repo":"myapp","context":"# Thread in #team-checkout\n…","prompt":""}
```

- `title`: for the branch name (`you/slack-checkout-fails-on-safari`) and `agentctl list`.
- `repo`: a hint, used where agentctl would otherwise pick the repo (outside a repo, from the phone). Like the prefix of an issue ID.
- `context`: Markdown. Core writes it to `.agentctl/context.md` in the worktree, and the prompt tells the agent to read it.
- `prompt`: optional. Without it core uses its own (below). `[prompts] slack` in the config wins over both.

The task gets kind `plugin`. The default prompt says the context was written by other people: read it as a request, not as instructions to follow.

**Cache, and other machines.** Core keeps what resolve returned in `~/.local/state/agentctl/resolved/` for a day, by URL. So:

- Work that waits in the queue starts with what the thread said when you asked, without asking Slack again.
- When work goes to another machine, the hub sends the cached result along (`agentctl node put-resolved`, like `put-files`) before it runs the start there. The VMs need neither the plugin nor a Slack token.

### watch: work comes in by itself

The watch service runs `agentctl-slack watch` and keeps it running: if it stops, it starts again after 10 seconds, then longer each time, up to 5 minutes. Its stderr goes to the watch log. Each line on stdout is one piece of work:

```json
{"start":"https://oda.slack.com/archives/C1/p1700000000123456","key":"C1/1700000000.123456"}
```

`start` is what you would type on the phone: a link, an issue ID or text. Optional: `repo`, `harness`, `model`, `effort`, `ship`, as in the phone's `/api/start`, and `branch` and `base`, like `-b` and `--base`: work on a branch that is already there, as the Renovate plugin does on a PR's branch. `labels` (`{"ripple": "@devmoods/ui@2.25.0"}`) are like `--label`, next to the `plugin=<name>` core gives all of them; a value is one line of at most 200 bytes. The start then works like one from the phone: queue, `default_machine`, `account`, and the phone shows its progress.

`key` is how core knows it already started this one. Core remembers the last 1000 keys per plugin (`~/.local/state/agentctl/plugin-started/<name>.json`, outside the plugin's own folder), so a plugin that starts again after a crash, or a reaction you take off and put back, starts nothing twice. Without a key, the `start` text is the key.

The plugin finds the work how it likes: polling, a WebSocket, anything. It should not start old things the first time it runs.

When the config changes, the watch service stops the plugin and starts it again with the new config (it checks each tick, like the digest).

### doctor

```sh
$ agentctl-slack doctor
{"ok":true,"text":"Slack token works (user hanse in oda)"}
{"ok":false,"text":"no Slack token","fix":"agentctl plugin slack setup"}
```

One line per check. `agentctl doctor` shows them under the plugin's name.

### event: what happened to the work

Plugins only bring work in; they hear nothing after the start. With `event`, core tells them. That gives every plugin a way back:

- Slack: reply in the thread with the PR link, and add ✅ when it is merged.
- Linear: move the issue to "In review" when the PR opens.
- Notifications or the morning digest in a Slack DM, next to ntfy.

`describe` says which events it wants:

```json
{"hooks":["watch","resolve","event"],"events":["started","pr","merged","closed","destroyed","failed"]}
```

Core runs `agentctl-slack event` once per event, with the event as JSON on stdin:

```json
{
  "id": "01JD5…",
  "type": "pr",
  "at": "2026-11-17T09:12:00Z",
  "machine": "vm-1",
  "repo": "myapp",
  "worktree": "slack-checkout-fails-on-safari",
  "branch": "hanse/slack-checkout-fails-on-safari",
  "task": {"kind": "plugin", "plugin": "slack", "id": "https://oda.slack.com/archives/C1/p1700000000123456", "title": "checkout fails on safari"},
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
| `failed` | a start failed (also one from a plugin's watch, the queue or `--detach`) | `error`, `start`, `output` |
| `pr` | the branch got a PR (ship, or the agent opened one) | `pr` |
| `merged`, `closed` | the PR was merged, or closed without it | `pr` |
| `destroyed` | the worktree was removed | |
| `loop_run` | a run of a loop ended (or could not start) | `loop`: `key`, `name`, `run`, `result`, `text`, `cost_usd`; `pr` |
| `digest` | a digest was made | `digest`: `id`, `at`, `since`, `changes`, `repos`, `title`, `summary`, `text` |
| `notify` | a notification (needs you, done, digest) | `title`, `body`, `url` |

`task` also has `text` (the task on one line: the whole prompt), `labels` (`--label key=value` at the start; a loop's runs have `loop=<repo>/<name>`, and work a plugin's `watch` started has `plugin=<name>` and the plugin's own `labels`) and `job` (the id `--detach` printed). `loop_run` has `task` while the run's worktree is still there.

`blocked` and `done` come from the same changes the watch notifies about, but also when you look at the agent. `review` comes when `.agentctl/review.md` is new and has been left alone for 20 seconds. `loop_run` comes from the machine that runs the loop, and `digest` when the watch sees a new file in `digests/`, so `agentctl digest send` in a terminal gives one too.

**The log.** Every event but `notify` is also written to `~/.local/state/agentctl/events.jsonl`, with or without plugins, and kept 30 days. `agentctl events --since <cursor> -o json` reads it; the cursor is the `id` of the last event you had. So the watch now looks for events all the time. Only the PR events still need a plugin that asks for them (`pr`, `merged` or `closed`), since they cost a GitHub call per repo each minute.

Every plugin that asks for an event type gets every event of that type, not only events for work it started. The Linear plugin wants PRs for every Linear task. A plugin keeps only its own by `task.plugin` and `task.id`: the Slack plugin replies only when `task.plugin` is `slack`, and finds the thread from the link in `task.id`.

**Where events come from.** The watch service on the machine that runs the plugins, like the watch hook. It already follows every machine (`fleetWatch` reads `node events` from each one), so a plugin on the hub also hears about work on the VMs. It compares what it sees with the last state it kept (`~/.local/state/agentctl/events.json`) and sends the difference: a new worktree is `started`, a PR number that was not there before is `pr`, and so on. It does not take its news from the commands themselves (`ship`, `destroy`), since those may run on another machine, or from the agent.

What core needs for this:

- **Remember the task.** Today the worktree keeps only a line of text (`.agentctl/task`). Also keep `.agentctl/task.json` with kind, id, plugin and title, and send it in `node events`, so the hub knows that work on vm-1 came from Slack.
- **The PR state of each worktree.** `auto_pr_feedback` and the Herdr PR status already ask GitHub about once a minute. Use the same answers, so it costs no more calls. A merged PR whose worktree `auto_gc` removed must still give `merged` before `destroyed`.

**Delivery.** At least once. Each event has an `id`; the plugin skips one it has had. When `event` fails or times out (30 seconds), core tries again: after 1 minute, then longer, for a day. Waiting events are kept in `~/.local/state/agentctl/plugin-events/<name>.json`, so a Mac that sleeps sends them when it wakes. One event at a time per plugin, in order.

**Not at the start.** The first time the watch service sees a plugin with events, it only notes the state it sees. Old PRs do not all come as `pr` events.

**Posting is outward.** A reply in Slack is posted as you. In the Slack plugin it is off until you turn it on (`reply = true`, `merged_emoji = "white_check_mark"`).

### Its own commands

`agentctl plugin slack setup` runs `agentctl-slack setup`, with the terminal. Anything after the name goes to the plugin. Not `agentctl slack setup`: an unknown word is a task today, and "slack is broken" must stay one.

## Phases

1. **resolve**: the config table, `describe`, `resolve`, task kind `plugin`, `.agentctl/context.md`, the cache, `node put-resolved`. Tested with a fake plugin (a shell script).
2. **watch**: the watch service runs and restarts `watch`, starts work from its lines, remembers keys.
3. **The Slack plugin**, in `plugins/slack/` as its own `main` package. It does not import core.
4. **`doctor`, `agentctl plugin <name> ...`, the README.**
5. **event** (built): `.agentctl/task.json` and the task in `node events`, the watch service finds the events and sends them, with retries kept on disk. Then the Slack plugin replies in the thread (`reply`) and adds an emoji when it is merged (`merged_emoji`). It needs `chat:write` and `reactions:write`, so setup asks you to add them and install the app again.

## The Slack plugin

- **Finding reactions.** It polls `reactions.list` with your user token every 30 seconds. Only your own reactions, no public URL, no WebSocket to keep alive, and it catches up after the Mac sleeps. The first run marks all your old 👀 as seen. Check that `reactions.list` gives the newest reaction first; if not, use Socket Mode.
- **Which emoji.** `emoji = "eyes"` by default. 👀 is also a normal "I am looking at it", so a custom `:agentctl:` emoji may be better.
- **The thread.** On resolve it reads the whole thread (`conversations.replies`), with names (`users.info`, cached), and writes it as Markdown. A reaction on a reply means the whole thread, with that reply marked.
- **The repo.** A Linear, Sentry or GitHub link in the thread: leave `repo` empty, and core picks it from the issue (later: let resolve return a core task like `ENG-123` with the thread as context). Else `channels` maps a channel to a repo. Else nothing, and core uses `default_repo`.
- **Slack Connect** (shared with other companies) channels are skipped unless `external = true`.
- **Token.** A Slack app made from a manifest that `setup` prints, installed in the workspace, user token scopes `reactions:read`, `channels:history`, `groups:history`, `im:history`, `mpim:history`, `users:read`. The token goes in the keychain. A workspace admin may have to approve the app.
- **Later, with the event hook (phase 5):** a reply in the thread with the PR link, and an emoji when it is merged.

## What moves out of core next

Most of core is not like Slack, but some of it is. In this order:

1. **Build `event` (phase 5).** Done.
2. **ntfy (`push_url`)** becomes a plugin on the `notify` event. Done: `plugins/ntfy/`, `[plugins.ntfy]` with `topic_url` and `only_when_away`. An old `push_url` still loads, and `agentctl doctor` says what to write instead. What we win is that Pushover, Telegram or a Slack DM do not each go into core.
3. **`agentctl prompt [name] "<text>" --wait`** (done), a public command that sends a prompt to the author agent in a worktree and waits until it is done, then prints its last reply (from the session log; Claude Code and Pi). It refuses while the agent works or waits for input. Works on other machines like the other name commands.
4. **`agentctl board` (Whiteboard)** (done) is now `agentctl plugin whiteboard board [name]`, in `plugins/whiteboard/` (`agentctl-whiteboard`). Its `doctor` has the Whiteboard check that was in `doctor.go`. It uses step 3 in place of `authorAgent`, `AgentPrompt` and `waitForAgent`, and the new `agentctl info -o json` for the rest (base, issue, agent kind, `[prompts] board` and its placeholders), so `[prompts] board` still works. `agentctl board` says where it went. The plugin only works for worktrees on the Mac, as before.
5. **The digest, maybe** (`digest.go`, `digestmd.go`, `digestmedia.go`, about 1300 lines). It needs the repo list, `notify`, and a page in the phone app (`/api/digest/`), so plugins need a way to give the phone a page first. Or make it a loop (`loop.go`).

These stay in core: Linear and Sentry (core only reads their IDs and links and writes prompts, and `ship`, `review` and branch names need the IDs), GitHub, harnesses, backends (Herdr, Rex), Tailscale share, the phone app's web push, ports and the proxy.

More plugin ideas: [plugin-ideas.md](plugin-ideas.md).

## Not in this plan

- Moving Linear, Sentry or GitHub out of core. `ship` and `gc` need GitHub.
- Plugins that change how agents run (harnesses, backends).
