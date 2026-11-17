# Plan: plugins

Goal: new places work comes from (Slack first) without putting them in core. React with 👀 on a Slack post, and an agent starts on that thread. Core knows "a plugin", never "Slack".

## Status (2026-11-17)

All four phases are built (README, "Plugins"). Code: `plugin.go`, `pluginwatch.go`, `plugins/slack/`. Tests use a fake plugin (`plugin_test.go`) and a fake Slack API (`plugins/slack/main_test.go`). Not yet tried against a real Slack workspace.

Where the build differs from the plan below:

- **The config comes in `AGENTCTL_PLUGIN_CONFIG`, not on stdin**, so `agentctl plugin slack setup` can read the token from the terminal.
- **`agentctl plugin <name> ...` works before the plugin is in the config**, since setup comes first.
- **A failed start from a plugin's watch gives a notification.** One that works shows on the phone, like any start from there.
- **The Slack plugin does not hand Linear, Sentry or GitHub links in a thread to core yet.** The repo comes from `channels`, else `default_repo`.

## What a plugin is

A program on the PATH called `agentctl-<name>`, like `git` and `kubectl` plugins. Any language. It talks JSON: core gives the plugin its config table as JSON in `AGENTCTL_PLUGIN_CONFIG`, the plugin answers on stdout. Errors go to stderr and a non-zero exit. Stdin is not used, so the plugin's own commands (`setup`) can ask you things.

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

`start` is what you would type on the phone: a link, an issue ID or text. Optional: `repo`, `harness`, `model`, `effort`, `ship`, as in the phone's `/api/start`. The start then works like one from the phone: queue, `default_machine`, `account`, and the phone shows its progress.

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

### Its own commands

`agentctl plugin slack setup` runs `agentctl-slack setup`, with the terminal. Anything after the name goes to the plugin. Not `agentctl slack setup`: an unknown word is a task today, and "slack is broken" must stay one.

## Phases

1. **resolve**: the config table, `describe`, `resolve`, task kind `plugin`, `.agentctl/context.md`, the cache, `node put-resolved`. Tested with a fake plugin (a shell script).
2. **watch**: the watch service runs and restarts `watch`, starts work from its lines, remembers keys.
3. **The Slack plugin**, in `plugins/slack/` as its own `main` package. It does not import core.
4. **`doctor`, `agentctl plugin <name> ...`, the README.**

## The Slack plugin

- **Finding reactions.** It polls `reactions.list` with your user token every 30 seconds. Only your own reactions, no public URL, no WebSocket to keep alive, and it catches up after the Mac sleeps. The first run marks all your old 👀 as seen. Check that `reactions.list` gives the newest reaction first; if not, use Socket Mode.
- **Which emoji.** `emoji = "eyes"` by default. 👀 is also a normal "I am looking at it", so a custom `:agentctl:` emoji may be better.
- **The thread.** On resolve it reads the whole thread (`conversations.replies`), with names (`users.info`, cached), and writes it as Markdown. A reaction on a reply means the whole thread, with that reply marked.
- **The repo.** A Linear, Sentry or GitHub link in the thread: leave `repo` empty, and core picks it from the issue (later: let resolve return a core task like `ENG-123` with the thread as context). Else `channels` maps a channel to a repo. Else nothing, and core uses `default_repo`.
- **Slack Connect** (shared with other companies) channels are skipped unless `external = true`.
- **Token.** A Slack app made from a manifest that `setup` prints, installed in the workspace, user token scopes `reactions:read`, `channels:history`, `groups:history`, `im:history`, `mpim:history`, `users:read`. The token goes in the keychain. A workspace admin may have to approve the app.
- **Not now:** a reaction to say it started, a reply in the thread with the PR.

## Not in this plan

- Moving Linear, Sentry or GitHub out of core. `ship` and `gc` need GitHub.
- Plugins that change how agents run (harnesses, backends).
