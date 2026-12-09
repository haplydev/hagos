<p align="center">
  <img src="assets/banner.svg" alt="hagos: herd your coding agents, one worktree each" width="100%">
</p>

<p align="center">
  <img alt="macOS" src="https://img.shields.io/badge/macOS-000000?style=flat-square&logo=apple&logoColor=white">
  <img alt="Go" src="https://img.shields.io/badge/Go-00ADD8?style=flat-square&logo=go&logoColor=white">
  <img alt="runs on Herdr" src="https://img.shields.io/badge/runs_on-Herdr-a78bfa?style=flat-square">
  <img alt="agents" src="https://img.shields.io/badge/agents-claude_·_codex_·_pi_·_agy-f0883e?style=flat-square">
</p>

<p align="center">
  <a href="#install">Install</a> ·
  <a href="#what-happens">How it works</a> ·
  <a href="#queue">Queue</a> ·
  <a href="#review">Review</a> ·
  <a href="#local-names">Local names</a> ·
  <a href="#config">Config</a>
</p>

Start coding agents in [Herdr](https://herdr.dev), one git worktree per task. Each worktree gets its own ports, env and local name, so many agents can run the same app side by side.

<table>
  <tr>
    <td width="33%">🌳 <b>One worktree per task</b><br>from an issue ID, URL or plain text</td>
    <td width="33%">🔌 <b>Own ports and env</b><br>even its own copy of the database</td>
    <td width="33%">🌐 <b><code>https://eng-123.myapp.local</code></b><br>real names, trusted HTTPS</td>
  </tr>
  <tr>
    <td width="33%">🔍 <b>Second-agent review</b><br>findings go back to the author</td>
    <td width="33%">🔔 <b>Notifications</b><br>when an agent needs you</td>
    <td width="33%">📱 <b>Phone app</b><br>start work, reply to agents, from anywhere</td>
  </tr>
</table>

```sh
hagos                          # prints help
hagos -b my-idea               # new worktree + agent without a task
hagos ENG-123                  # Linear or Sentry issue
hagos MYAPP-JS-19E             # Sentry short ID
hagos github 30                # GitHub issue (also #30, gh-30, issue-30, owner/repo#30)
hagos https://linear.app/...   # issue URL (Linear, Sentry or GitHub)
hagos "fix the flaky test"     # free text
hagos --here ENG-123           # current checkout and branch, no worktree
hagos -H codex ENG-123         # another harness: claude-code (default), codex, pi-coding-agent, antigravity
hagos -m anthropic/opus -e high ENG-123  # pick the model (provider/model) and effort
hagos -H pi-coding-agent -m anthropic/opus ENG-123  # pi with a Claude model
hagos --ship ENG-123           # the agent opens a PR when it is done (auto_ship = true for always)
hagos --attach shot.png "fix this layout"  # give the agent a file with the task

hagos list                     # running agents (all repos) + this repo's worktrees, -o wide for more
hagos repos                    # the repos Hagos finds, with agents, worktrees and config of each
hagos go eng-123               # focus it in Herdr (agent name or branch)
hagos next                     # focus the next agent that needs you
hagos ship eng-123             # push and open a PR
hagos gc                       # remove worktrees whose PR merged or closed
hagos destroy eng-123          # stop agent, teardown, remove worktree + branch
hagos archive                  # what removed worktrees did: task, commits, PR, reviews, last reply, your messages

hagos dev eng-123              # start the dev server, open http://eng-123.myapp.local
hagos review eng-123 --fix     # second agent reviews, author fixes the findings
hagos feedback eng-123         # the agent acts on PR comments and merge conflicts
hagos prompt eng-123 "..." --wait  # send the agent a prompt, wait, print its reply
hagos upload shot.png          # put a screenshot on GitHub, print Markdown for the PR
hagos loop list                # prompts that run on a timer, each run in a new worktree
hagos queue                    # work that waits until the machine has room (max_working)
hagos digest                   # the morning summary of what changed in your repos ([plugins.digest])
hagos share eng-123            # open its app to your tailnet, with a QR code
hagos phone                    # the phone app: see agents, reply, start new work
hagos https://x.slack.com/archives/...  # a Slack thread, with the Slack plugin (👀 on a post does the same)
hagos plugin whiteboard board eng-123  # the agent explains its change on Whiteboard
hagos watch --install          # notifications + local names, runs at login

hagos machine add dev@vm-1     # set up another machine (a Linux VM)
hagos machine invite           # or let machines join by themselves: hagos node join <hub> <token>
hagos --on vm-1 ENG-123        # start work there; list, go, ship ... work as usual
```

**Inside a worktree, leave out the name.** `hagos ship`, `hagos dev`, `hagos destroy` and the others work on the worktree you are in (see [Picking a worktree](#picking-a-worktree)).

## Install

```sh
make install   # builds ~/.local/bin/hagos, installs zsh completion, the agent skill, the Claude Code review mod and the Herdr PR status script, restarts the watcher
hagos watch --install   # once: notifications and local names, at every login
hagos doctor            # checks the rest
```

**From agentctl.** Hagos was called agentctl. `make install` moves what the old name left behind, and what it cannot move is still read:

- `agentctl` stays as a link to `hagos`, so running agents, scripts and Herdr's config keep working. The old `agentctl-*` plugins, the skill, the Claude Code mods and the zsh completion are replaced.
- `~/.config/agentctl` and `~/.local/state/agentctl` move to `hagos` on the first run of any `hagos` command, with a link at the old place. When both are there, nothing moves and `hagos` says so.
- The LaunchAgents `dev.agentctl.watch` and `dev.agentctl.usage` become `dev.hagos.*` (on Linux, `agentctl-watch.service` becomes `hagos-watch.service`).
- Each worktree's `.agentctl/` becomes `.hagos/`, with a link at `.agentctl`, so an agent with the old path in its prompt still finds its files. `make install` does it for the repos Hagos finds; any `hagos` command does it for the checkout it runs in.
- On a fleet's machines, `node setup` (run by `machine sync`) and `node join` do the same, and make the old `agentctl` binary a link to `hagos`.
- Still read: `AGENTCTL_*` env vars (agents started before), a repo's `.agentctl.toml` until you `git mv` it to `.hagos.toml` (`hagos doctor` reminds you), `AGENTCTL_SLOT` in a worktree's env file, tokens in the keychain under the old names, PR replies marked `<!-- agentctl:reply -->`, work saved in `refs/agentctl/destroyed/` (pruned as before), wip refs in `refs/agentctl/wip/` (`hagos resume` lists them), and your own plugins called `agentctl-<name>` (they also get the `AGENTCTL_PLUGIN_*` names).

Needs macOS, Go, git, [Herdr](https://herdr.dev) and an agent CLI (Claude Code by default). Optional: `gh` (ship, gc), `fzf` (pickers), `hunk` (diff tab), `terminal-notifier` (click a notification to jump to the agent), Codex (reviews), Tailscale (share), Whiteboard (the whiteboard plugin). `make test` runs the tests, `make fmt` formats the code. `make check` runs all the CI checks; run it before you push.

## What happens

1. Makes a branch from the task, starting with your login name (`you/eng-123`, `you/sentry-myapp-js-19e`, `you/fix-the-flaky-test`), based on a fresh `origin/<default branch>` (`--base` for another). `-b` picks the name. A branch `-b` names that only origin has (a bot's, a colleague's) is fetched first, and the worktree starts on origin's copy of it. `-b fix-login --base origin/fix-login` works on origin's `fix-login` as it is named, without your prefix.
2. `git worktree add` puts the worktree in `<repo>/.worktrees/<slug>` (added to `.git/info/exclude`). Being inside the repo means the agent's folder trust carries over.
3. Copies files like `.env` from the primary checkout, picks a free port slot N and writes the ports to the worktree's `.env`, plus `HAGOS_SLOT=N`. A slot is free when none of its ports are listening and no other worktree's `.env` claims them.
4. Runs the `prepare` commands in your terminal. Nothing in Herdr has opened a shell there yet, so shell hooks (mise, direnv) see a ready worktree.
5. Opens the worktree in Herdr with tabs that have the port env set: one named after the agent (`claude`, `codex`, ...) running it with the task prompt, `shell`, which runs the `setup` commands, and `diff`, which runs [hunk](https://github.com/modem-dev/hunk) (when installed) on everything the branch changed: commits, uncommitted edits and new files. It reloads as files change, and the watch service moves its base when the branch is rebased. Hagos returns before the agent is ready; you get a notification if it does not start or waits at a trust or login prompt.

Running `hagos ENG-123` again reuses the worktree and points you to the running agent; free-text prompts start a new worktree each time (`-2`, `-3`, ...). Hagos never writes files or ports into your main checkout.

## Harness and model

The **harness** is the agent CLI that runs: `claude-code` (default), `codex`, `pi-coding-agent` or `antigravity`. Set it with `-H` / `--harness` or `harness = "codex"` in the config. Other Herdr agent kinds (`cursor`, `amp`, ...) start too, but without the Hagos skill.

hagos does not support every harness equally. Some things it reads from a harness's own files (session logs, model lists), which the harness can change in any release. So there are two tiers:

| | Tier 1: `claude-code`, `pi-coding-agent` | Tier 2: `codex`, `antigravity` | Other Herdr kinds |
|---|---|---|---|
| Start with the prompt, status from Herdr | yes | yes | yes |
| Hagos skill, `--model`, `--effort` | yes | yes | no |
| Cost and `last_reply` from session logs | yes, tested | best effort (Antigravity; not Codex) | no |
| Destroy without the model (`/hagos destroy`, Pi: `/destroy`) | yes | no | no |

Tier 1 is what Hagos promises: tests with sample logs in each format, and `hagos doctor` warns when your newest logs no longer parse (so a harness update that changes them does not just show `$0`). Tier 2 extras (Codex models and plan limits, Antigravity cost, replies, folder trust and limits) are best effort: they may stop working when the CLI changes, and doctor warns when it notices. To add a harness, add an entry to `harnesses` in `internal/harness/harness.go`: a new one is tier 2, and needs no code of its own.

`oh-my-pi` and `opencode` were harnesses before; Hagos no longer knows them. `harness = "omp"` (Herdr's kind) still starts oh-my-pi as another Herdr kind, without the skill or `--model`; `harness = "oh-my-pi"` no longer does. opencode reads its first argument as a folder, not a prompt, so pick another harness for it.

The **model** is named apart from the harness, as `provider/model`: `-m anthropic/opus`, `-m openai/gpt-5.2-codex`, `-m google/gemini-4-neon`. So the same model name works in every harness that can run it. `claude-code` runs `anthropic` models, `codex` runs `openai` models, and `antigravity` runs `google`, `anthropic` and `openai` models; they get the name without the provider. `pi-coding-agent` runs any provider it is logged in to, so `-H pi-coding-agent -m anthropic/opus` is pi with a Claude model. A name without a provider (`opus`) goes to the harness as it is.

The names from before still work: `-a` / `--agent`, and `claude`, `pi` and `agy` as harness names. In the config, `agent` and `review_agent` are gone: write `harness` and `review_harness`.

## Issue IDs

`TEAM-123` fits both Linear and Sentry. If you don't say, the agent looks it up in Linear first, then Sentry (it uses its own MCP tools). Letters in the suffix or several dashes (`MYAPP-JS-19E`, `MYAPP-API-EM`) mean Sentry. To skip the guessing, use `--linear` / `--sentry`, or set `linear_teams` / `sentry_projects` in the config. Text after the ID is passed on: `hagos ENG-123 "backend only"`.

**GitHub issues** of the repo you are in: `hagos github 30`, `gh 30`, `issue 30`, `gh-30`, `issue-30`, `#30` (quote it in bash: `'#30'`), or just `30` alone. Another repo's: `owner/repo#30` or the issue URL, which also picks the repo when you are outside one. `--github` makes a bare number an issue even with text after it. The branch gets the issue title (`you/gh-30-login-fails-on-safari`), the agent reads the issue with `gh issue view 30 --comments`, and `ship` writes `Fixes #30` in the PR, so GitHub closes the issue when it merges. `issue-30` and `gh-30` stay Linear or Sentry IDs when `ISSUE` or `GH` is in `linear_teams` or `sentry_projects`.

## From anywhere

You don't have to `cd` into a repo first. Outside a repo, Hagos picks one like this:

1. `--repo myapp` (a name, or a path)
2. from the issue ID: Sentry short IDs start with the project name (`MYAPP-2TB` → myapp), and `linear_teams` / `sentry_projects` in a repo's config map other prefixes
3. otherwise it asks, with fzf when installed (a numbered list if not). `default_repo` is listed first, so Enter picks it
4. with no terminal to ask in (a script), it uses `default_repo`

Repos are found under `repos_dirs` (default `~/dev`, `~/src`, `~/code`, `~/projects`, four levels deep), plus any `[repos.<name>] path`. `hagos repos` lists them: how many agents run in each, its worktrees, its autonomy level, and where its config is (`home` for a `[repos.<name>]` section, `local` for `<repo>/.hagos.toml`).

## Picking a worktree

Inside a worktree (or any folder in it) you never need the name: `dev`, `review`, `prompt`, `info`, `ship`, `share`, `unshare` and `destroy` use that worktree.

Outside a worktree, leave out the name and these commands (and `go`) open an fzf picker with your worktrees (name, repo, status, description) and a live preview of the agent's screen.

A new worktree gets `-2`, `-3` and so on when its name is taken in any repo, so this rarely happens. It still can with `-b`, which keeps the name you give. When two repos have a worktree with the same name, write `repo/name` (`myapp/browser-test`). Without it, Hagos takes the one in the repo you are in, and otherwise lets you pick.

## List

`hagos list` shows one row per running agent (all repos), plus the worktrees of the repo you are in that have no agent (`--all`: of every repo):

- **DESCRIPTION**: the agent's own terminal title (Claude and Codex set it to a short summary of the conversation), or else the task it was started with.
- **REVIEW**: `needed` (has changes, no review), `reviewing`, `2 findings` / `clean`, `outdated` (code changed after the review), or `-` (nothing to review).
- **COST**: every Claude, Pi and Antigravity session that ran in the worktree (the agent, reviews, subagents), added up from their own logs: Claude Code's in `~/.claude/projects/` and Antigravity's in `~/.gemini/antigravity-cli/brain/` at API list prices, Pi's in `~/.pi/agent/sessions/` from the cost Pi records itself (any provider). Plus a total. On a subscription that is what the work would have cost, not what you pay. The primary checkout shows `-` (its logs are your own sessions). Codex sessions are not counted per worktree. Results are cached per log file in `~/.local/state/hagos/cost-cache.json`, so `list` stays fast.
- **PORTS**: every TCP port a process running inside the worktree listens on right now (the web port first), so it also catches servers an agent started on its own.

`-o wide` adds AGENT (Herdr's name for it), SLOT, ASSIGNED (the ports Hagos gave the worktree, in use or not), WORKSPACE and PATH.

## For programs

A program that follows the agents (a feed, a dashboard) needs no state of its own and reads no files in the worktrees. It asks for JSON:

- **`hagos events --since <cursor> -o json`**: what happened, oldest first: `{"events": [...], "cursor": "..."}`. Without `--since`, the last 30 days. Give the cursor back as `--since` next time. `--since` also takes a time (`2026-11-21T07:00:00Z`) or how long ago (`90m`, `24h`, `7d`). The watch service writes the events to Hagos' state database, `~/.local/state/hagos/state.db` (SQLite), as it finds them, for every machine it follows, and keeps them for good. An older Hagos kept them 30 days in `events.jsonl`; the first new Hagos that uses the log takes that in and keeps the file as `events.jsonl.imported`. The events are the ones a plugin's event hook gets (see Plugins), without `notify`. A plugin gets them at once; the log is for catching up. The PR events (`pr`, `merged`, `closed`) are found only while a plugin asks for one of them or for `deployed`, or the [deploy hook](#deploys) got a deploy in the last 30 days, since they cost GitHub calls.
- **`hagos list -o json --all`**: next to the text of the columns, each row has `review_state` (`none`, `needed`, `reviewing`, `outdated`, `clean`, `findings`) and `review_findings`, `cost_usd`, `is_worktree`, `github` (owner/name), `started_at`, `title` (short), `task` (kind, id, the whole prompt in `text`, `labels`, `job`) and `pr` (number, url, state, title; as the watch service last saw it, at most a minute old, and only while it follows the PRs: see `hagos events`).
- **`hagos info <name> -o json`**: also `work`: `base_branch`, the commits since the base (newest first, without merges), `commit_count`, `files`, `insertions`, `deletions` and `uncommitted`. And `github`, `started_at`, `cost_usd`, `task`, `autonomy` (the worktree's level, see Autonomy), `plan_gate` and `plan` (see Plan gate). The settings for PR feedback and auto review, from the config files and the worktree's `-c`: `auto_pr_feedback` (true only when the watch runs it: it also needs autonomy `pr` or more), `pr_feedback_bots` (`[]`: all bots), `auto_review` and `auto_review_rounds`. And `reviewing`: true while a reviewer works in the worktree or waits for input in its review tab, and `review_waiting`: true while an auto review's findings wait to go to the author (with `auto_review` on). And `last_reply`: what the agent answered its last prompt (`text`, `at`), from its session log. A long reply is cut to its last 4000 characters, the end where the agent asks its question, with `truncated: true`. It is left out when the agent has not answered the last prompt yet, for the main checkout, and for harnesses whose logs Hagos does not read (Codex, and other Herdr kinds). While the agent works, it is what it has said so far, so look at `agent.status` too.
- **`hagos review <name> --show -o json`**: `state`, `title`, `verdict`, and `findings` with `n`, `title`, `severity`, `where` and `body`. No review yet is `findings: []`, not an error.
- **`hagos digest list -o json`** and **`digest show [id] -o json`** (the digest plugin): `id`, `at`, `since`, `changes`, `repos`, `title`, `summary`, and with show the Markdown in `text`.
- **`hagos loop show <loop> -o json`**: every run that ended, newest first: `id`, `result` (`pr`, `report`, `nothing`, `none`), `body` (the text without its `Result:` line), `cost_usd`, `pr`, `started`, and once the PR is looked at `pr_state` (`OPEN`, `MERGED`, `CLOSED`), `pr_title` and `pr_why` (a closed PR's last comment). `loop list -o json` has the last run the same way, and `today_usd` and `week_usd`. `-o json` marks no report as read.
- **`hagos archive -o json`** (`--all`: every repo): `{"archive": [...]}`, the removed worktrees, newest first, each as its `record.json` (`reviews` lists the review files, under `dir`/`files/`; `your_messages` what you typed to the agent, see Archive) with `id` (`<repo>/<folder>`, what `archive show` takes) and `dir`. `archive show <name> -o json` gives one, and `learned`: the text of its `learned.md` (at most 32 KB), since a program on another machine cannot read `dir`. `archive show <name>@<machine>` asks that machine.
- **`hagos repos -o json`**: `{"repos": [{"name", "path", "default", "autonomy"}]}`, the repos Hagos finds, and the autonomy level of each (`local` when its config does not load). It asks neither Herdr nor git, only reads config files, so it is cheap.
- **`hagos plugin list -o json`**: `{"plugins": [...]}`, the plugins that come with Hagos and the ones in the config (see [Plugins](#plugins)).
- **`hagos queue list -o json`**: what waits, with `status` and, for work that could not start, `failed`.

`info`, `review` and `loop show` take `name@machine` as always, so this also works for agents on other machines.

**Start without waiting.** `hagos -r myapp --detach -o json --label note=42 -- "fix the login"` prints `{"id": "j…", "queue": 1, "status": "queued", ...}` and returns. The work goes in the queue, and the watch service starts it within about 10 seconds when there is room (on a machine with `max_agents` or `max_working`, at most one start a minute; with other machines, it looks for room every 30 seconds). Then comes a `started` event with `task.job` set to that id, or a `failed` event with `error` and `output`, the last lines the start printed. `--label key=value` (repeat it) is a mark of your own: it comes back as `task.labels` in `list -o json`, `info -o json` and every event about the work.

## Ship, next, gc

- `hagos next` focuses the next agent that needs you: waiting for input first, then finished. Run it again for the one after, like an inbox.
- `hagos ship eng-123` pushes the branch and opens a PR (`--draft` for a draft) against origin's default branch. First the agent that wrote the code writes the title and body into `.hagos/pr.md`: a Summary with the smallest picture that makes the change clear (pseudocode, a call or file tree, a diagram or a diff), Evidence (before and after, like the test that now passes) and Merge Danger (one-way or two-way door, blast radius), in the style of [Matt Pocock's pr skill](https://github.com/mattpocock/skills). ship waits for it; when the agent runs ship itself ("ship it"), ship tells it to write the text first. Before the text, the agent reviews its own change (see Self review below). Hagos adds the issue (`Fixes ENG-123`, so Linear and Sentry link it). With `pr_description = "commits"` for a repo, or no agent in the worktree, the text is the list of commits instead, which costs nothing (with `pr_description = "commits"` the self review below still runs; `self_review = false` turns it off). Set `[prompts] pr` to change what the agent is asked. ship refuses with uncommitted changes, and warns when the last review had findings or is out of date. With a PR already open it pushes, and when the agent changed `.hagos/pr.md` since ship last used it, it puts the new text in the PR's title and body (`gh pr edit`), with the issue link, so the squash commit says what the PR does now. The prompts for review fixes and PR comments ask the agent to update `.hagos/pr.md` when its fixes make the text wrong. On an open PR the file counts also when it was written before the newest commit: the PR shows the older text, so a changed file is newer. ship keeps a hash of what it wrote in `.hagos/pr-sent.json`, so it sends the same text once, and it leaves a title or body that someone edited on GitHub since (or that ship did not write), and says so; `--force` replaces it. `-n` shows the PR text, or the update.
- **Ship when done.** `hagos --ship ENG-123` (`--ship --draft` for a draft) tells the agent to run `hagos ship` itself when it is done, and again after later fixes (review findings). `auto_ship = true` (or `"draft"`) does it for every task of a repo; `--no-ship` turns it off for one. After PR comments and merge conflicts the agent always ships, also without this: a PR is open then (`[prompts] feedback` and `conflict` overrides change that). It is a line in the agent's first prompt, so an agent started without a task (`-b`) does not get it. A later start in the same worktree follows the flag you gave first. Loops have their own `ship` key.
- `hagos gc` removes worktrees whose PR was merged or closed, whose branch is gone on origin, or that have no agent and no work. It keeps anything with uncommitted changes or a busy agent, shows the list and asks first (`--yes` skips, `-n` only shows). Inside a repo it looks at that repo; outside, or with `--all`, at all repos.
- **Auto merge.** With `auto_merge = true` for a repo, ship marks a PR it opens, and the watch service merges it once it is settled: GitHub can merge it (the checks pass, review threads are resolved, no conflicts), the agent has had every PR comment (with `auto_pr_feedback`) and is done with them, everything is committed and pushed, its replies are posted, and no review is running, due (`auto_review`) or has findings on this code. It looks once a minute, and merges only the commit it checked. It does not turn on GitHub's auto-merge: that merged as soon as the checks passed, often while a reviewer's comments were on their way, and the agent then pushed its fixes to a merged PR. It squashes when the repo allows that, else it rebases; it never makes a merge commit. The base branch needs required status checks (branch protection or a ruleset): without them Hagos cannot tell that CI ran, and merges nothing. Not for drafts, and not when the last review had findings and the code has not changed since. The watch service must run, and the worktree's workspace be open. While a marked PR waits, the watch output (`hagos watch`) says why, each time the reason changes. When a merge fails, it tells you why, once; when GitHub refused, it tries again after the next push, and when GitHub did not answer, hit a rate limit or a timeout, or said to try again, at the next look. The PR stays open. With `auto_ship` too, the agent opens the PR and Hagos merges it without anyone looking at it, unless branch protection requires an approving review.
- **Autonomy.** `autonomy` is the most unattended work may do in a repo: an agent that ships by itself, a loop, a plugin, the watch service. It is a ceiling over the other settings, which still say whether a thing runs:
  - `local`: the agent works in its worktree, and never pushes, opens a PR or comments on GitHub. `auto_ship` and a loop's `ship` do nothing (a loop run makes a report), and autopilot leaves the agent alone.
  - `draft`: it may push and open draft PRs. `auto_ship = true` opens a draft. The renovate plugin may comment (`release_notes`) and approve (`approve`), both as you. Note: when Renovate automerges its PRs and the branch needs one approving review, that approval is the last gate, so the PR merges without you looking at it. Leave `approve` off if merges must wait for you.
  - `pr`: it may open ready PRs and answer PR comments (`auto_pr_feedback`); the renovate plugin may start fix agents.
  - `automerge`: Hagos may also merge its PRs (`auto_merge`).

  Not set is `automerge`, so a config from before it works as it did. Set it at the top level for all repos, and in `[repos.<name>]` for one; there it can go up or down. The repo's own `.hagos.toml` and `-c` can only lower it: the repo and the agent can write those, and must not give themselves more. It is a limit for agents that follow Hagos, not a sandbox: an agent with a shell can still call `git push` or `gh` itself. When an agent runs `hagos ship` (no terminal, or the agent's own tab), it keeps to the level: under `local` it refuses, under `draft` it opens a draft and only pushes to a draft PR. At any level, an agent pushes only to your own PRs and bots' (Renovate's), never to a PR another person opened, such as one a review agent sits on. You, in a terminal, can still ship past it. `hagos config` shows the level on one line, where it comes from, and the settings it cuts down; `hagos repos` has it in the AUTONOMY column, and `repos -o json` and `info -o json` give it as `autonomy`, so plugins can follow it. `hagos doctor` warns about settings that ask for more than the level allows, and when `auto_merge` is on but the default branch has no required checks. On a fleet, an older Hagos skips `autonomy` in the synced config, and so has no limit: the hub gives such a machine no work until `hagos machine sync`, but its own watch service (`auto_pr_feedback`) still runs, so update every machine before you set it.
- **Plan gate.** `plan_gate` makes an agent write its plan before it changes code, so bad work stops early: `off` (the default), `unattended` (work a loop or plugin started: the labels `loop=` and `plugin=`) or `all` (your own work too, but not `--here` in the main checkout). The task prompt then ends with: write your plan to `.hagos/plan.md` (what you will change and where, how you will test it, what you are not sure of, and a last line `confidence: N/5`), then stop and wait for a go-ahead. You answer in the agent's tab or on the phone, or the autopilot plugin judges it (see Autopilot). `info -o json` gives the plan as `plan`: `text` (the first 64 KB, `truncated: true` when longer), `at` (when it was written), `confidence` (1 to 5, 0 when the last line is not `confidence: N/5`) and `ready` (the agent waits for an answer). The watch notifies "has a plan ready" instead of "is done" when the plan is newer than the last commit and no prompt came after it (one Hagos sent, or one in the session log; for Codex only the ones Hagos sent). Set it like `autonomy`: at the top level or in `[repos.<name>]`, where it can go up or down; the repo's own `.hagos.toml` and `-c` can only make it stricter, so an agent cannot take the gate off its own work. `hagos config` and `doctor` show it, and `info -o json` gives it as `plan_gate`. On a fleet, an older Hagos skips `plan_gate` in the synced config, so its work starts without a plan.
- **Auto gc.** With `auto_gc = true` (top level for all repos, or for one repo), the watch service runs gc without asking, and notifies you what it removed. A worktree whose PR is merged or closed goes within about a minute: the watch service already asks GitHub about the PRs of each repo once a minute (one call per repo), and acts on that. Once an hour it also runs all of gc, for the rest (a branch gone on origin, a worktree with no work). It keeps more than `gc` does: anything `destroy` would refuse (commits that exist nowhere else), a worktree with no work until it is a day old, as it may just be starting, and a worktree whose agent's last reply you have not seen yet (Herdr shows the agent as done until you look at it, then idle), so with `auto_merge` the work does not go before you have read it. Not for loop runs and work a plugin started (`loop=` or `plugin=` label): nobody looks at those agents. Look at the agent, and the worktree goes about a minute later. `gc` by hand removes such a worktree, but says you have not seen it. With `backend = "rex"` there is no such rule: Rex keeps an agent done until its next prompt, so it would keep the worktree forever. There auto gc runs once an hour only, as before.

## Queue

Start as many ideas as you like; the machine only runs a few at a time. Give it a limit:

```toml
[machines.local]     # this machine (or [machines.<its short host name>])
max_working = 3      # agents working at the same time; idle and done agents leave room
max_agents = 10      # agents in all, also idle ones
```

When the machine is full, new work goes in a queue instead of starting:

```sh
$ hagos "add dark mode"
No room for new work:
  my-mac (7 agents, 3/3 working, load 2.1) is full
Queued as #4 (3 ahead of it). The watch service starts it when there is room.
```

The watch service starts the oldest queued work as soon as an agent is done (or gone, for `max_agents`), one at a time, at most one a minute (a new agent needs a moment before it counts as working). You get a notification when it starts. The same goes for work from the phone app, and with other machines: work only waits when every machine that may take it is full, and then it goes to the first one with room.

- `hagos queue` lists it: number, status, how long it has waited, repo and task. `hagos list` says how many wait.
- `hagos queue start 4` starts #4 now, in your terminal, also when the machine is full. `--now` does the same when you start work: `hagos --now "add dark mode"`.
- `hagos queue rm 4` drops it (`rm --all`: all of them).
- Work that cannot start (its repo is gone, prepare failed) stays in the queue as `failed`, with why, so no idea is lost. `queue start` tries it again. When the machines that may take it do not answer (asleep, offline), or the config does not load, it keeps waiting, and `hagos queue` says why.
- On the phone, work that went in the queue shows `in queue`, not `started`.

**Loops wait in the same queue.** When a loop run is due, it goes in the queue as `loop <name>` and takes its turn with the other work, so a full machine starts nothing more, whatever started it. Its prompt is written when it starts, from the newest results. `queue rm` skips that run (the next comes at its time), `queue start` starts it now. `loop list` shows `in the queue`. On a machine without `max_agents` or `max_working`, due runs all start together, about 10 seconds after they are due.

`--on vm-1` names the machine, so it starts there right away, like before. With a [pool](#machines) in the config, work that waits gets a machine made for it. The queue lives in Hagos' state database, `~/.local/state/hagos/state.db` (SQLite), on the machine you started the work from, and needs its watch service. Every change to it is one transaction, so the CLI, the watch service and the phone app can change it at the same time. An older Hagos kept it in `queue.json`; the first new Hagos that uses the queue takes that in and keeps the file as `queue.json.imported`.

## Destroy

`hagos destroy eng-123` closes the Herdr workspace (which stops the agent), runs `teardown`, stops processes still running in the worktree (some dev servers, like Caddy, survive their tab closing), removes the worktree and deletes the branch. It refuses when there are uncommitted changes or commits that only exist on that branch (commits in a merged PR are fine, also after origin deleted the branch); `--force` destroys anyway, but first saves that work as a commit in `refs/hagos/destroyed/<name>-<time>` in the repo, deleted after 30 days. destroy prints how to get it back (`git branch <branch> <ref>`). `--keep-branch` keeps the branch. It also stops a share.

**From inside a worktree** (often by its own agent):

1. It checks for lost work and answers right away.
2. About 8 seconds later, so the agent has time to answer, the watch service removes the worktree. It checks for lost work again. With `--force` it saves that work first, so you can tell the agent to destroy anyway: anything in the worktree can ask, but nothing is lost for good. This also works from Codex's sandbox.
3. Without the watch service, a detached process does the removal instead (log: `~/Library/Logs/hagos-destroy.log`).
4. You get a notification when it is done.

**`/hagos destroy` in the agent.** In Claude Code, type `/hagos destroy` in a Hagos worktree (in Pi, `/destroy`): it runs `hagos destroy` there and prints what it says, without asking the model, so it costs no tokens. `--force`, `--keep-branch` and `--dry-run` pass on. It only works in agents Hagos started. Any other `/hagos ...` goes to the Hagos skill and the model as before. Claude Code gets it from the `hagos-destroy` mod (in `claude-plugin/`, installed by `make install`; open sessions get it with `/reload-plugins`). Typed while the agent works, it waits for the turn to end, as other `/hagos` lines do; to destroy at once, use the Herdr key (`prefix+shift+k`, below). Pi gets it from an extension Hagos puts in `~/.pi/agent/extensions/hagos.ts`. Codex and Antigravity do not get it, as Hagos knows no way there to run a command without the model (their own commands are prompts for it): tell the agent "destroy yourself", or use the Herdr key (`prefix+shift+k`, below).

## Archive

A worktree's `.hagos` folder holds what its agent did: the task and prompts, reviews, the PR text, PR comments and the replies to them. It goes when the worktree goes. So before `destroy`, `gc`, auto gc or the phone removes a worktree, Hagos saves a record of it in `~/.local/state/hagos/archive/<repo>/<name>-<time>/`, for later and for audit:

- `record.json`: name, repo, machine, branch, base and the commit HEAD was at; when it started and was removed, and why (`destroy`, `destroy --force`, `gc: PR #12 merged`, ...); the task and issue; the PR (number, state, URL; asked from `gh`, at most 10 seconds); the commits and diff size; cost; the agent's last reply; `your_messages`; where its session logs are; and the ref a forced destroy saved the work in.
- `files/`: a copy of the `.hagos` folder, with every review and self review: `review.md` and the earlier ones in `reviews/`, `self-review.md` and the earlier ones in `self-reviews/`. `record.json` lists them in `reviews`, and `archive show` prints where they are. Also `learned.md`, where the self review asks the agent to note what it had to find out about the repo. Links, the destroy request, share state, temporary files and files over 5 MB are left out, and at most 25 MB is copied per worktree; the reviews and `learned.md` go first, uploads last. `record.json` lists what was left out.

**Your messages.** What you typed to the agent after its first prompt ("no, use X", "don't touch the migrations") is the best source of rules for the next agents. `your_messages` keeps it (`text`, `at`; a message over 4000 characters is cut, with `truncated: true`; at most 100), read from the agent's session logs (Claude Code, Pi, Antigravity; not Codex). Left out: the first prompt (the task), reviewers' sessions (told by their first prompt: the review prompt, or the line that names the reviewer's prompt file), notes the harness adds itself, and every prompt Hagos sent: the task prompt, a reviewer's prompt, the self review and PR text, review findings, PR comments and merge conflicts, `hagos prompt` (so plugins too), and the phone's **Ship it** and **Actions**. Hagos lists those in the worktree's `.hagos/sent.jsonl` (when, from where, and a SHA-256 of the words) before it sends them. What you type in the phone's reply box is not listed, so it counts as yours. A machine with an older Hagos does not list them, so its prompts show up as yours.

The session logs themselves are not copied, only named: they can be large, and the harness deletes them by its own rules (Claude Code after 30 days by default). The archive keeps each record 365 days. Only you can read it (mode 700).

```sh
hagos archive                  # this repo's removed worktrees, newest first (--all: every repo)
hagos archive show eng-123     # one of them: task, PR, commits, last reply, your messages, reviews, files (by name, branch or folder; this repo's first)
hagos archive --on vm-1        # the archive of another machine (each machine keeps its own)
hagos archive show eng-1@vm-1  # one from another machine
```

Each machine keeps the archive of the worktrees it removed.

The archive is written once the agent has stopped and before teardown. When it fails (a full disk), the worktree is still removed and you get a warning: the work itself is safe, as destroy and gc check for lost work first. When the removal fails, the record goes too, so the next destroy or gc writes it again.

## Ask the agent

hagos installs a small `hagos` skill for Claude Code (`~/.claude/skills/hagos`), Codex (`~/.codex/skills/hagos`), Pi (`~/.pi/agent/skills/hagos`) and Antigravity (`~/.gemini/config/skills/hagos`), so inside a worktree you can just tell the agent "destroy yourself", "ship it", "review this", "start the dev server" or "share it". It asks you before forcing anything. Other Herdr agent kinds start too, but without the skill.

## Review

`hagos review eng-123` opens a `review` tab where a second agent reviews the branch: the commits since it left origin's default branch plus uncommitted changes, checked against the issue when there is one. It uses Codex when installed (a different model gives a real second opinion), else Claude; set `review_harness` to choose. It changes no code and writes its findings to `<worktree>/.hagos/review.md` (a hidden folder, kept out of git).

- `--fix` waits for the review, then asks the agent that wrote the code to fix the findings.
- `--send` hands an existing review to that agent.
- `--show` prints the review, rendered with [Glow](https://github.com/charmbracelet/glow) when installed (`GLAMOUR_STYLE=light` for a light terminal). Each finding is its own `## N.` section with severity, location and fix, so it also reads well in `glow` directly.
- In Claude Code the review shows as a card where Hagos hands it to the agent, and when the agent reads `review.md`: the `hagos-review` mod (in `claude-plugin/`) draws it in its own colour with a `REVIEWER` header, so it does not look like the agent's own text. It also shows a task Hagos handed over in a file (`.hagos/prompt-<agent>-<hash>.md`, one file per prompt) in place of the short "Your task is in …" prompt. `make install` installs it for your user, so every session has it; open sessions get it with `/reload-plugins`.
- Re-reviews keep the earlier ones: before a new review starts, the old one moves to `.hagos/reviews/<date>-<commit>.md`, `--show` lists them, and the new reviewer is told to check which earlier findings are fixed instead of repeating them.

**Self review.** Review bots kept finding the same kinds of problems in agents' PRs, problems the author could have found. So before `hagos ship` opens a new PR, it asks the agent that wrote the code to read its whole diff again as a strict reviewer, against a short list of what reviewers find most often: other callers of what changed, failure paths that leave things half done, running twice or at once, edge values, text from other people, guesses about other tools, slow work in loops, docs that no longer match, and tests that only cover the happy path. Then it goes over the whole change once more for simplicity: code that made sense halfway through may not anymore, so it makes it simpler, shares code, and removes dead code, leftovers from earlier attempts and shortcuts. The agent fixes what it finds, commits, and writes one line per point into `.hagos/self-review.md`, plus one with what it simplified or removed; ship waits for it, like for the PR text. The same list is in the agent's first prompt, so it works to it from the start, and in the reviewer's prompt (`{checklist}` in `[prompts] review`). It is done once per commit, only for a new PR, and only when an agent runs in the worktree. When ship asks again after new commits, the old `self-review.md` moves to `.hagos/self-reviews/<date>.md`, so the archive has them all. The agent also adds to `.hagos/learned.md` what it had to find out about the repo that the next agent should know, one line each, or nothing. It is not committed; the archive keeps it, for the next agents. `self_review = false` turns it off; `[prompts] self_review` changes what the agent is asked (`{base}`, `{checklist}`, `{self_review_file}`, `{learned_file}`).

**Auto review.** With `auto_review = true` for a repo, the watch service reviews every new commit on a branch: once the author has been idle for 30 seconds a reviewer starts, and its findings go straight to the author, who fixes and commits, which starts the next round. At most `auto_review_rounds` (default 2) rounds per branch, so they cannot loop forever; a manual `hagos review` starts the count again. The agent is told to commit when a piece of work is done. Each review costs tokens.

## PR comments

`hagos feedback eng-123` hands what is written on the branch's pull request to the agent that wrote the code: unresolved review threads (with file and line), review summaries and PR comments, the ones it has not had yet. Your own comments count too, so you can review on GitHub (also from the phone) and the agent picks it up; only the replies agentctl posts for the agent are left out (they end with a hidden `<!-- hagos:reply -->`). Bots get through; to only take some, name them in `pr_feedback_bots` (logins, like `pr_feedback_bots = ["coderabbitai", "copilot-pull-request-reviewer"]`), and the other bots are left out. They go into `.hagos/pr-feedback.md`, and the agent fixes what is right, says why for what it skips, and commits. It posts nothing on GitHub itself; it writes one reply per thread or comment into `.hagos/pr-replies.json` and then runs `hagos ship`, which pushes and posts those replies (in the review threads, and one PR comment for the rest), so reviewers only read "fixed" once the fix is on GitHub. `--show` only prints the comments, `--all` sends every unresolved one again. While a reviewer works in the worktree (or waits for input in its review tab), `feedback` refuses, so the author does not change the code under it: run it again when the review is done. It also refuses while an auto review's findings wait for the author, since a review round goes first: `hagos review <name> --send` hands them over now. `--show` still works then. The prompt names a copy of that file, `.hagos/pr-feedback-<hash>.md`, so each round's prompt keeps its own comments. `[prompts] feedback` changes what the agent is told (`{pr_url}`, `{file}`: the copy).

**Merge conflicts.** `feedback` also sees when the PR has merge conflicts with its base branch. Then the agent is asked to merge the base in (`git merge origin/main`, no rebase, since the branch is pushed), resolve the conflicts, run the tests, commit and run `hagos ship`. It is asked once for each pushed commit, so not again between its merge and the push. GitHub needs a little time after a push to see conflicts, so they show on the next look. `[prompts] conflict` changes what the agent is told (`{pr_url}`, `{base}`).

`hagos upload <file>...` (inside a worktree) puts screenshots and videos where a PR can show them: in GitHub's own store for attachments, the same one a file dropped in a comment box goes to (and `gh pr create --attach`). It prints a Markdown line per file, with a link like `github.com/user-attachments/assets/<id>`. The files belong to the repo: those who can see the repo see them, in a browser and in the GitHub app, also when the repo is private. Nothing is added to the repo. It takes png, jpg, gif, webp, svg, mp4, mov and webm, and write access to the repo; a file that is up cannot be taken down again. The agents know the command, so "add before and after screenshots to the PR" works.

**The agents look by themselves.** The Hagos skill tells an agent to run `hagos feedback` each time it comes back to work on a branch with a PR, and the first prompt says the same when the agent ships by itself. Run by the agent, `feedback` prints the comments and merge conflicts, and what to do with them. `ship` to an open PR also says when the PR has comments the agent has not had, or merge conflicts. An agent that sits idle sees nothing, so:

With `auto_pr_feedback = true` for a repo, the watch service does this by itself: every minute it checks the open PRs of that repo's worktrees and hands new comments and merge conflicts to the agent as soon as it has been idle for 30 seconds (after a running review round). It skips PRs another person opened (a review agent on a colleague's branch): their comments are for the author. `hagos feedback` from an agent refuses them too; you, in a terminal, can still send them, and `--show` lists them. With no agent in the worktree it notifies you once. The old name, `pr_feedback`, is gone: an unknown key now. On a fleet, a Hagos from before 2026-12 stops at a key it does not know in the synced config, so update Hagos on every machine before you write `auto_pr_feedback` there.

## Loops

A loop is a prompt the watch service runs on a timer, like "upgrade the deps" or "fix the top Sentry issue". Each run is a new worktree, the same as `hagos "<prompt>"`. Put loops in your home config, under the repo:

```toml
[repos.myapp.loops.sentry]
every = "2h"                # or at = ["07:00", "14:00"]
prompt = "Fix the most common unresolved Sentry issue in MYAPP."
backoff = true              # each run in a row that finds nothing doubles the wait (up to 8x); with at, it skips times
check = "gh issue list --label sentry --limit 1 --json number --jq length | grep -qv '^0$'"   # before each run: not exit 0 skips it

[repos.myapp.loops.deps]
at = ["01:15"]
days = ["sat"]                  # once a week; without days: every day
prompt_file = "loops/deps.md"   # relative to ~/.config/hagos
max_waiting = 1                 # never a second deps PR while one is open
```

**A better model for a hard job.** `model` and `effort` are the run's `--model` and `--effort`, and `harness` its `--harness`: `model = "anthropic/fable"` for a security audit, `model = "anthropic/haiku"` for a cheap check. Without them the run uses the repo's harness and its default model.

**Skip runs with nothing to do.** `check` is a shell command that runs when the timer fires, before the run: in the repo's primary checkout (not pulled), through your login shell, so it finds `gh`, on the loop's machine. Exit 0 starts the run. Any other exit, or a check that takes over a minute, skips it: no worktree, no agent, no tokens. A skip counts as `nothing` for `backoff`, and `loop list` and the phone show why, like `skipped 14:05: check failed (exit 1)`, until a check passes. `loop run` does not check: you asked for the run. For example, only when there is a bug issue: `check = "gh issue list --label bug --limit 1 --json number --jq length | grep -qv '^0$'"`. A template and the repo's `.hagos.toml` can set it too, like `prepare`.

**Work done by morning.** Use `at`, and `days` for a job once a week. The times are in the time zone of the machine that runs the loop. A Mac that sleeps runs a missed loop when it wakes, so put night loops on a machine that stays awake (`machine = "vm-1"`). A loop that is full at its time (see below) starts as soon as there is room, which can be during the day.

**Templates.** A prompt file can start with the loop's settings, as TOML between `+++` lines. Then one file is a loop for many repos, and the agent only gets the prompt:

```markdown
+++
every = "72h"
max_waiting = 1
backoff = true
+++
Find and make small UX improvements in this product...
```

`hagos loop add ux` in a repo (or `myapp/ux` from anywhere) adds `[repos.myapp.loops.ux]` with `prompt_file = "loops/ux.md"` to your config, from `~/.config/hagos/loops/ux.md`. A key in the config, or in the repo's `.hagos.toml`, wins over the template, so one repo can run it `every = "24h"`, and `every` and `at` replace each other. `hagos loop remove ux` takes it out again. When there is no loop or template called `ux` yet, `loop add` asks what it should do, and Claude writes the template from your answer; you see it before it is written.

**Runs never pile up.** A run is busy until it reaches `free_at`: `pr` (default) when its PR is out or it found nothing, `idle` when its first turn ended, `gone` when its worktree is removed. While `max_open` (default 1) runs are busy, or `max_waiting` (default 3) of the loop's PRs are open, the next run waits. There is never more than one waiting run, so a Mac that slept all night runs the loop once.

**Each run knows what the runs before it found.** It writes its result to `.hagos/loop-result.md` (`Result: pr`, `report` or `nothing`, then a few lines). The watch service keeps the last 20 per loop in `~/.local/state/hagos/loops/`, and the next run gets the last 5, plus the loop's open PRs, so it does not do the same work again. It also gets how earlier PRs ended: the last 10 merged ones (build on them), and the ones closed without merge in the last 90 days, with the last comment from someone with write access (do not do them again). The watch service reads this with `gh pr view` once its run is gone (a closed PR once more a day later, in case it was reopened), and keeps closed PRs in the history for 90 days. By default (`ship = true`) the agent opens a ready PR with `hagos ship` (`ship = "draft"`: a draft); when there is nothing to do it destroys its worktree. `ship = false` makes a report instead: no code, no PR, and `free_at` is `idle`.

```sh
hagos loop list           # schedule, next run, busy runs, open PRs, cost today and in 7 days, last result
hagos loop show sentry    # the last result (--all: every one)
hagos loop run sentry     # run now (when there is room)
hagos loop run sentry 3   # 3 runs at the same time, also when the loop is full
hagos loop pause sentry   # and resume
hagos loop run myapp/ux   # one run of a template (or a loop that is off), without turning it on
```

**More runs at once.** `loop run sentry 3` starts 3 runs, one after another through the queue (each when the one before has made its worktree), without waiting for `max_open` and `max_waiting`. Runs in the same minute get `-2`, `-3` on the branch. Every run has the label `loop=<repo>/<name>` (`task.labels` in `list -o json` and the events), so a program can tell it from your own work, also from a manual `-b loop-x`. Work a plugin's `watch` starts has `plugin=<name>` the same way, and the labels the plugin gives it (`ripple=`). When runs can work at the same time (a count, `max_open` over 1, or one is still busy), the prompt tells each run to claim its work first: `hagos loop claim "Issue #12: fix the login"` saves it and prints what the other runs took before. The first claim wins, so two runs do not take the same issue. If one run cannot start, the rest of the count is dropped.

**Try a loop first.** `loop run` on a loop that is not on for the repo, or on a template the repo has no loop for, starts one run now, like `hagos "<prompt>"` with the template's prompt, harness, model and `ship`. Nothing is added to your config, and the run is not part of the loop: it gets no results of earlier runs and leaves none.

A loop in `<repo>/.hagos.toml` is shared with the team, so it only runs for you once you turn it on in your home config: `[repos.myapp.loops.sentry]` `on = true`. `hagos loop add sentry` writes that for you, and `hagos loop remove sentry` takes the table out again (it asks first when you set more keys there). The other keys come from the repo file, and the ones you set win. A loop runs on the machine `machine` names, else on the repo's `default_machine`, else on the machine whose own `config.toml` has it (loops in the config `machine sync` sends, `hub.toml`, do not run by themselves). For a group it is one of its machines, the same one every time, so the loop's history stays in one place. Each run costs tokens, also when it finds nothing (a `check` skips those): `loop list` adds up what the runs cost, like the COST column of `list`. The phone app lists the loops under their repo, next to its agents, with their last result (tap one for all of it), Run now, Pause and Remove, and Add loop turns one on for a repo, or runs it once (so does Run once on a loop that is off). Plan and what is left: [docs/loops-plan.md](docs/loops-plan.md).

## Digest

Each morning the watch service sends you a summary of what changed in your repos since the last one. It is a plugin (`hagos-digest`, which `make install` builds). Turn it on in your home config:

```toml
[plugins.digest]
at = ["07:00"]               # the default; days = ["mon", "tue", "wed", "thu", "fri"] for weekdays only
# repos = ["myapp", "api"]   # default: every repo Hagos finds that has commits by you
# model = "sonnet"           # the Claude model that writes it
```

At that time it fetches each repo and reads the new commits on origin's default branch, since the commit the last digest went up to. A merged PR counts as one change. Claude writes the summary from them, in Markdown: a bold line on top, a heading for each repo, and bullets that say what exactly changed or was added, with the PR numbers. It has no tools, so it only sees what Hagos gives it: the commit messages, the files each commit changed, and the descriptions of the merged PRs. The summary goes out like any notification (as plain text there): on the Mac, to the phone app, and to plugins such as [ntfy](#plugins). Without `claude` you get the list of commits. Repos you only cloned to read are left out, unless you list them in `repos`. When nothing changed, it sends nothing. A Mac that was asleep at that time sends it when it wakes.

**Pictures from the PRs.** The digest finds the merged PRs from the commits (`Fix login (#41)`, `Merge pull request #41`) and asks GitHub, with `gh`, for their descriptions. The screenshots and videos people attached there are downloaded right away, since GitHub's links to them only work for a few minutes. They go on a page next to the summary, which shows it with its headings and bold, and links the PR numbers. Tapping the notification opens that page: on the Mac in the browser (with `terminal-notifier`), on the phone in the phone app, which also has a **Summary** button for the last one (a plugin's page, see Plugins).

```sh
hagos digest                  # the last one, and when the next comes
hagos digest send             # make and send one now (--dry-run: only print it)
hagos digest open             # the last one's page, with the pictures from the PRs
```

`hagos digest ...` is short for `hagos plugin digest ...`. The last 30 are in `~/.local/state/hagos/plugins/digest/pages/`, each with its page and pictures. Like every plugin, `[plugins.digest]` only counts in a machine's own `config.toml`, so it is sent from one machine, not from every machine `machine sync` sends the config to. It used to be `[digest]` in core: that is an unknown key now, so rename it to `[plugins.digest]`. The first run of the plugin moves the old digests from `~/.local/state/hagos/digests/`, so the next one goes on from the last.

## Ask

`hagos ask "where do we check the session token?"` answers a question about your code, from all your repos, without a worktree:

```sh
hagos ask "where do we check the session token?"
hagos ask --repo api,web "how does the web app call the payments API?"
hagos ask -o json "..."          # for programs: the answer, the repos and the links
```

A cheap model (Claude Haiku) picks the repos that fit, from a short wiki of each repo (what it is, its main parts, how to run and test it, where to find things). Then a read-only Claude (Sonnet) looks in them, and the answer comes with links to the files on GitHub, at the commit it read (a repo not on GitHub gets the file in its checkout). Only places that are real files get a link. `--repo` skips the picking; so do `max_repos` repos or fewer.

The agents read a copy of each repo's default branch (`origin/HEAD`, made with `git archive` in the plugin's state folder), not your checkout, which may be on another branch or behind. They have only Read, Grep and Glob, in those copies (`claude --restricted`): they cannot change or run anything. Links in a repo that lead out of its copy are left out. The copy a wiki is made from is removed right after; the copies questions read are kept, and removed when no one has read one for a day.

It is a plugin (`hagos-ask`, which `make install` builds); `hagos ask ...` is short for `hagos plugin ask ask ...`. Asking works without config, from the READMEs. For the wikis, turn it on in your home config:

```toml
[plugins.ask]
# model = "sonnet"       # the model that answers
# wiki_model = "haiku"   # the model that writes the wikis and picks the repos
# repos = ["api", "web"] # default: every repo Hagos finds
# max_repos = 3          # repos one question looks in
# every_hours = 24       # a wiki is made again at most this often after a merge
```

The watch service then makes a wiki for each repo, one at a time (about half a minute each with Haiku). When a PR is merged in a repo (the `merged` event), it fetches the repo and makes its wiki again, from the old one and the commits since, at most once in `every_hours`. `hagos plugin ask wiki` lists the repos and their wikis, `wiki <repo>` prints one, and `wiki --make <repo>` makes it now. The wikis are in `~/.local/state/hagos/plugins/ask/wikis/`.

**From the phone.** The app gets an **Ask** button (a plugin page): type the question, and the repo if you like. The answer comes in a minute or so, with the links; the page keeps the last 30. At most two questions are answered at a time.

## Prompt an agent

`hagos prompt eng-123 "add a test for the empty cart"` sends a prompt to the agent in a worktree: the one that wrote the code, not a reviewer. It refuses while that agent works or waits for your input. With `--wait` it waits until the agent is done and prints its last reply (from the session log, for Claude Code, Pi and Antigravity; else it says the reply is in the agent's tab). Ctrl-C stops waiting; the agent keeps going. `-` as the text reads it from stdin. The prompt goes in the worktree's `.hagos/sent.jsonl`, so the archive does not count it among `your_messages` (plugins send with it). It works for worktrees on other machines like the other commands (`eng-123@vm-1`, `--on`).

`hagos info eng-123` shows a worktree's path, branch, base, issue and agent. `-o json` adds the repo's `[prompts]` and the placeholders they take (`{branch}`, `{url}`, ...), the PR feedback and auto review settings, whether a reviewer runs or its findings wait, and the agent's last reply, for plugins and scripts.

## Parent agents

An agent can split a big task: start a few agents with `hagos "<part of the task>"` from its own worktree, wait for them, and join the work. A start from inside an agent's tab is that agent's child:

- It gets the label `parent=<the agent's worktree>`. `hagos list` shows children under their parent (`└ name`), and `--label parent=<name>` on `list` and `events` gives only them.
- `hagos wait --label parent=<name>` waits until none of them works (each is done, waits for an answer, or is gone, and none is queued), then lists them with branch and PR (`-o json` for the rows of `list -o json`). A child that started less than 2 minutes ago and has not worked yet counts as working: it may still be starting. A machine that does not answer is waited for when it had some of them (in this wait, or in the rows the hub last got from it); for another one it prints a warning and goes on. It gives up after `--timeout` (2h by default); run it again to go on. A child that waits for an answer ends the wait too, so the parent can look.
- Limits, against an agent that starts without end (guards, not a sandbox):
  - `max_children` (5 by default, 0 for none) children at once, live worktrees and queued starts. Remove the ones that are done to start more. The parent's limit is the one from its start: its worktree's config or `-c` cannot raise it. Two starts at the same moment both see the same count, so it can be passed by one or two.
  - A child starts no children of its own.
  - A child never gets more autonomy than its parent: its start gets `-c autonomy=<the parent's level>`, and a higher `-c autonomy` of its own is refused.
- A bare `hagos`, `--help` and `version` in an agent's tab are what they always were.
- Your own starts from the shell tab of a worktree are not children: only the agent's tab counts.

The Hagos skill tells agents when to split: only parts that do not touch the same files, each a task of its own.

## Watch

`hagos watch` sends a macOS notification when an agent needs your input or finishes a turn. With `terminal-notifier`, clicking it jumps to that agent in Herdr. It stays quiet for the agent you're already looking at. It also serves the local names below, runs auto reviews and handles destroy requests. When a pushed branch gets commits that are not on origin yet, the agent's tab shows it (`claude ⇡2`), so you do not merge the PR without them. Each of its parts (the local names, auto review, PR comments, loops, digests, plugins, auto gc) runs on its own: one that hangs or fails is logged and runs again later, and notifications and the local names go on. Herdr is asked once every 2 seconds (`herdr api snapshot`, or one call each on an older Herdr). On Ctrl-C or a stop it waits up to 10 seconds for work that runs, then stops its plugins, mDNS names and ssh connections. `--install` adds a LaunchAgent (`dev.hagos.watch`) that runs it now and at every login, `--uninstall` removes it. Log: `~/Library/Logs/hagos-watch.log`.

## Usage

`hagos usage` shows the tokens and cost of Claude Code, Codex, Pi and Antigravity on this machine (today, 7 days, 30 days, per day of the last 7 days, and per model), and how much of your plan limits is used. It reads the agents' own session logs, so it counts every session, also the ones Hagos did not start (headless runs, scripts). A reply that a resumed session copies into a new log counts once. `-o wide` shows each day of the last 30 days, `-o json` gives every day, tool and model for scripts. Cost is the API list price: on a subscription it is what the work would have cost, not what you pay. Logs you delete are gone from the count.

`make install` sets it up for every agent CLI on your PATH and prints how each is counted (`hagos usage --install` does the same by hand). Codex and Pi need nothing: their logs have the tokens, and Codex's also its plan limits (5 hours, week). Claude Code's logs have no plan limits, but the API sends them as headers on every reply, so Claude Code gets a small proxy on `127.0.0.1:8401` (LaunchAgent `dev.hagos.usage`, log `~/Library/Logs/hagos-usage.log`) and `ANTHROPIC_BASE_URL` in `~/.claude/settings.json`, so new sessions go through it. It passes every request on to `api.anthropic.com` as it is and saves the limits of each reply. It sees your sign-in token, as it must to pass it on, but never stores or logs it. While it is down, Claude Code cannot reach the API: launchd restarts it, `make install` restarts it at once, and `hagos doctor` checks it. When `ANTHROPIC_BASE_URL` already points somewhere else, it is left alone. Antigravity's logs have no plan limits either, but its `statusLine` receives the live quota buckets (Gemini and 3P, 5 hours and week) as JSON, so Antigravity gets a silent `statusLine` command in `~/.gemini/antigravity-cli/settings.json` with `stack_with_default: true` (leaving the built-in status line as it is, and leaving any existing `statusLine` alone). `hagos usage --uninstall` points Claude Code back at the API, removes the proxy and Antigravity's `statusLine` hook, and keeps them off at the next `make install`.

## PR status in Herdr

`make install` copies `herdr/hagos-pr-status.sh` and `herdr/hagos-destroy.sh` to `~/.config/herdr/`. Add [`herdr/config.toml`](herdr/config.toml) to your Herdr config and run `herdr server reload-config`. Then the tab bar shows the focused pane's PR (`✅ https://github.com/…/pull/42`), each workspace in the sidebar gets a `⏳ #42` row while its branch has one, and `prefix+shift+o` opens it in the browser. ✅ is approved, ⏳ waits for review, ❌ has changes requested, 🟣 is merged, 🚫 closed without merging. It asks GitHub with `gh` about once a minute per branch.

`prefix+shift+k` destroys the focused pane's worktree: a popup shows what `hagos destroy` will do (or why it refuses) and asks first. Herdr's right-click menus can't get new items, so it is a key; `prefix+?` lists it.

## Local names

`hagos dev <worktree>` runs the repo's `dev` command in a `dev` tab (with the worktree's ports) and opens `http://<worktree>.<repo>.local` (`--no-open` to skip, or `browser = "none"` in the config to always skip). The name is the worktree's folder name and the repo name, e.g. `eng-123.myapp.local`. It is `http://` unless you set `https = true`, see **HTTPS** below. `http://<repo>.local` lists all worktrees of that repo with branch, agent status and whether the app runs. Set `dev` and `web_port` per repo. Use `[files]` to write per-worktree config files, e.g. a local settings file that points the app's base URL at the name.

`http://main.<repo>.local` is the repo's main checkout, for every repo with a `web_port`, on the port the main checkout uses (its env file, else the base port from `[ports]`). Start its dev server as usual, or with `hagos dev` in the main checkout: that runs `dev` with main's own env file as it is (no worktree ports, no `[files]`) and opens `main.<repo>.local`. Apps with relative URLs work there as they are. Apps that load their scripts from an absolute `http://localhost:<port>` (like a `JS_DEVSERVER_URL`) need that setting pointed at the name first, and then `localhost:<port>` stops loading them; Hagos never changes the main checkout for you.

**In the terminal.** With `browser = "ladybird"`, `hagos dev` opens the app in [Ladybird](https://ladybird.org) in a [Rex](https://www.superlogical.com/rex) pane, not in the Mac's browser. Get Ladybird from [ladybird.org/download](https://ladybird.org/download/). See [docs/ladybird.md](docs/ladybird.md), which also has Rex palette actions for opening any page in Ladybird.

**Not at all.** With `browser = "none"` (globally, in `[repos.<name>]` or in the repo's `.hagos.toml`), `hagos dev` starts the dev server and prints the URL, but does not wait for the app or open it, as with `--no-open`. When the hub runs `hagos dev` on another machine, the hub's config for the repo decides, with the repo's `.hagos.toml` when the hub has a clone of it.

The watch service makes this work:
- It publishes each name with `dns-sd -lo`: mDNS on the local-only interface, so macOS resolves it to 127.0.0.1/::1 without `/etc/hosts` or sudo, and nothing is announced on the network.
- It runs a proxy on port 80 that sends each name to the worktree's `web_port` and keeps the `Host` header, so the app sees its own name (`proxy_localhost = true` sends `localhost:<port>` instead, for apps like Storybook that only accept that). Vite 6 and newer answer 403 to names they do not know: add `server: { allowedHosts: [".hagos.local"] }` to `vite.config`, or use `proxy_localhost`. The proxy shows how when it sees that answer. macOS only lets normal users listen on port 80 on all interfaces, so the proxy refuses requests that don't come from this machine.

**HTTPS.** The proxy also serves every name on port 443 with certificates from Hagos' own local CA (in `~/.local/state/hagos/ca`, made on first use). The CA is name-constrained to `.local`: browsers reject anything it signs for another domain, so trusting it cannot be abused for real sites. Trust it once with `hagos watch --trust`: macOS asks for your password, and Firefox is set to trust the keychain (restart Firefox fully after). `--untrust` removes it. Set `https = true` (globally or per repo) and plain http requests are redirected to https (307, so browsers do not remember it), `hagos dev` opens `https://…`, and `{url}` in `[env]`/`[files]` becomes `https://<name>`. Apps that load scripts by absolute URL must use `{url}`, since an https page cannot load `http://` scripts. Behind the proxy the app sees `X-Forwarded-Proto: https` (Django: `SECURE_PROXY_SSL_HEADER`).

macOS curl uses the keychain. Node, Python and HTTPie do not; `--trust` prints the lines to add to your shell profile:

```sh
export NODE_EXTRA_CA_CERTS=~/.local/state/hagos/ca/ca.pem
export REQUESTS_CA_BUNDLE=~/.local/state/hagos/ca/bundle.pem   # the CA plus the normal ones
export SSL_CERT_FILE=~/.local/state/hagos/ca/bundle.pem
```

**Tailscale.** `hagos share eng-123` opens a worktree's app to the devices on your tailnet (never the public internet) with `tailscale serve`: its own HTTPS port (from 8443) on this Mac's tailnet name, e.g. `https://my-mac.tail1234.ts.net:8443`, with a real certificate from Tailscale, so other devices need no setup. It prints a QR code to open it on your phone. The worktree's `{url}` becomes that address (so `[env]`/`[files]` follow, and logins work there) and its dev server restarts; while shared, use that address on this Mac too. `hagos unshare eng-123` (and `destroy`) turns it off and puts the local name back. Needs Tailscale running with HTTPS certificates on for the tailnet (admin console, DNS page). The machine name is part of the address, so a short one helps (`tailscale set --hostname=mac`). `hagos share` in the main checkout (on any branch) works too, but Hagos leaves its env and files alone and does not restart its dev server; it only serves its port. If the app checks the host name, allow the tailnet name there, or set `proxy_localhost = true`: then the share goes through the watch service's proxy, and the app sees `Host: localhost:<port>`.

## Phone

`hagos phone` puts a small web app on your tailnet at `https://<mac>.<tailnet>.ts.net:8400` and prints a QR code. Open it on your phone with Tailscale on, then Share → Add to Home Screen, and it works like an app:

- **New work:** type or dictate an issue ID, a Linear or Sentry link, or what to do, pick the repo (Auto picks it from the issue ID, else `default_repo`), the harness, and if you like the model and effort (like `-m` and `-e`; codex's models come from its own list, `~/.codex/models_cache.json`, pi's from `pi --list-models`), and Start. The phone keeps the last model and effort for each harness. **Open a PR when done** starts it like `--ship`; off, the repo's `auto_ship` decides. **Reuse** lists the tasks you started from this phone (the last 30); pick one to put it back in the box, with its repo, harness, model and effort. The Mac runs it like `hagos` in a terminal (through your login shell, so `prepare` finds your tools) and the app shows the progress.
- **Issues:** the **Issues** button (next to **Reuse**) shows every repo with how many open GitHub issues it has, the repos with any first, so you see at once where there is work to pick. The counts come from `gh repo view` in each repo's checkout, a few at a time, and are kept 5 minutes; they show up as they come in. Tap a repo, or **Issues** in the box that the **+** next to a repo opens, for its open issues, newest first (the first 100, from `gh issue list` in the repo's checkout), with labels, who made it or has it, and when it changed. **Start** opens the box with `#42` in it, so you can add notes, pick the harness and model, and start, like `hagos --repo <repo> '#42'`. An issue an agent works on (started from an issue ID, here or on the Mac) has **Agent ›** in place of Start, and one that is starting says so. Tap an issue to open it on GitHub. Needs `gh`.
- **Photos:** the picture button next to Start, and next to the reply box of an agent, adds photos from the phone's library or camera: a screenshot of the bug, a sketch on paper. Up to 6 at a time; pasting a picture in the text box works too. The phone makes them smaller first (2000 px on the long side, JPEG). The Mac puts them in the worktree, in `.hagos/uploads/` (kept out of git), and tells the agent where they are, so it can look at them without asking for permission. The agent's screen in the app shows the picture under the line that names it; a tap makes it big. At the desk, Claude Code shows the photo under the prompt that names it (the `hagos-photos` mod in `claude-plugin/`, installed by `make install`; needs a terminal with Kitty graphics), and for every harness the photos of a reply are drawn in a `photos` tab of the agent's workspace (`hagos show <picture>` draws any picture: the real one in a terminal with Kitty graphics, such as Ghostty, and colored blocks in others or with `--blocks`). A reply can be only photos. For new work it is the same as `hagos --attach <file>`, which takes any file. Work that starts on another machine (`--on`, `default_machine`, the machine picker) gets them too: the Mac sends them there first.
- **New repo:** give a name, pick the folder, and the Mac makes the repo there: `git init`, a `README.md` and a first commit. The folders are the ones your repos are in, the one with the most repos first; set `new_repos_dir = "~/dev/github.com/me"` in the home config to put that one first. Say what the agent should make, and it starts in the new repo. **Private GitHub repo too** also makes the repo on GitHub with `gh` and pushes to it (as `owner/name` when the folder is `.../github.com/<owner>`); then the agent works in a worktree and opens PRs as usual. If `gh` fails, the repo stays on the Mac; make it again with the same name and GitHub on, and only the GitHub step runs. Without it, the agent works in the main checkout, as there is nowhere to push.
- **Agents:** one list by repo: first its running agents by name, with branch, what they work on, the branch's PR (`✅ #42`, with the same states as [in Herdr](#pr-status-in-herdr)) and the review state, then its loops, with their schedule, next run, cost and last result, and buttons to run one now, pause it or remove it. The heading counts the agents (not the ones in a main checkout) and how many need you. Next to each repo name its agents are counted by status, in the status colors (needs you, working, done, idle). Tap a repo to collapse it; the phone remembers it, and a collapsed repo also shows its unread reports. The **+** next to a repo opens a box to start new work in that repo. **Add loop** turns on a loop for a repo, from a template or the repo's `.hagos.toml` (like `loop add`), or runs it once without turning it on (like `loop run`). Its **New loop…** asks for a name and what the loop should do, and Claude writes the template on the Mac, like `loop add` does for a loop that is not there. The draft shows up as a card; save it, and turn it on or run it once from there, or throw it away with ×. Opening an unread report reads it. **Clean up** runs `gc` for all repos: it shows what it would remove and what it keeps, and asks first.
- **One agent:** its terminal (lines joined so they fit the phone), with what came before: Herdr only reads an agent's history while it is idle, so watch reads the screen of working agents every 2 seconds and keeps the last 1000 lines. A `⋯` line marks output that came and went between two reads. Also a reply box, and keys for its questions and permission prompts (Enter, Esc, 1-3, arrows, y/n). A **/** button lists its slash commands (for Claude Code and pi: the project's and your own commands and skills, the plugins' and a few built in ones) and puts the one you pick in the reply box, so you can add to it before you send; **Type one…** is there for the rest. An **Actions** button with a sheet that asks it to ship, rebase, share or merge, or destroys it. An **App** button when it is shared. A **PR** button when the branch has a PR: it shows the PR's title, state and text as GitHub draws it, with its images. Tap an image to see it on the full screen; pinch or double tap to zoom, swipe down to close. Images that are files in the repo come through the Mac, which fetches them with `gh`, so they show also when the repo is private. **GitHub ↗** opens it there.
- **Merged:** under the agents, your 5 newest merged PRs in the repos this Mac knows (as `hagos repos` lists them, by their origin on GitHub), so a work Mac shows work and a home Mac home, with the repo, when, and lines added and removed. With `auto_merge`, Hagos merges an agent's PR by itself and the agent goes away; here you find the PR again. **All** opens the whole archive, by day, newest first, with **Show more** at the end. Tap a PR to open it on GitHub. The Mac asks GitHub with `gh` (your PRs with `is:merged author:@me repo:…`) and keeps the newest for a minute.
- **Other machines:** with [other machines](#machines), the list also has the agents of the ones the watch service reaches, marked `on vm-1`. Their screen, replies (with photos), keys and destroy go to that machine, through its node API. A machine with an older Hagos has none; its agents show up after `hagos machine sync`. Behind the cog, a machine picker puts new work on one machine, like `--on`; **Any machine** lets the Mac place it.
- **Notifications:** tap **Notify me** (in the app on the home screen) and the phone gets the notifications watch sends: an agent needs you or is done. They come right away, also while you use the Mac. They go through Apple's (or the browser's) push service, encrypted for the phone. Then the button is a bell: tap it to pause them on this phone for an hour, until 08:00, or until you turn them on again. The Mac sends nothing to a paused phone.

The watch service runs the app on `127.0.0.1:8399`; `tailscale serve` puts it on the tailnet, never the public internet. Only your own Tailscale user gets in (tailscale serve tells the app who calls), and it can only do these things, never run a shell. `hagos phone off` takes it off the tailnet. The Mac must be awake.

**Share sheet and Siri.** A Shortcut can start work from the Linear or Sentry app: "Receive text and URLs from Share Sheet", then "Get Contents of URL" with `https://<mac>.<tailnet>.ts.net:8400/api/start`, method POST, request body JSON with `text` = Shortcut Input (and `repo` to pick one, `harness`, `model`, `effort`, `ship` = true to open a PR when done), then "Show Result".

## Deploys

hagos knows no deploy tool. Your deploy tool (a CI job, a script, your own tool) tells the watch service when a deploy ends, and Hagos sends a `deployed` event with the PRs that are live now. Plugins act on it: Slack can say "live" in the thread, and [smoke](#plugins) checks the app when the PR is live, not a guess after the merge.

```sh
curl -X POST http://127.0.0.1:8399/hooks/deploy \
  -H "Authorization: Bearer $HAGOS_HOOK_TOKEN" -H "Content-Type: application/json" \
  -d '{"repo":"hanse/faktura","commit":"3f2a…","env":"production","url":"https://faktura.no"}'
```

`hagos hooks token` prints the token, and makes one the first time (32 random bytes in `~/.local/state/hagos/hook-token`, mode 0600). `hagos hooks token --new` makes a new one; the old one stops working. The token is always needed, also on localhost.

| field | | |
|---|---|---|
| `repo` | needed | GitHub owner/name. Must be a repo Hagos finds here (`hagos repos`). |
| `commit` | needed | The full SHA that is live now. |
| `env` | | Default `production`. |
| `app` | | When one repo is more than one deployed app. Default empty. |
| `url` | | Where it runs. Must be `https://`. Nothing checks it. |
| `previous` | | The commit that was live before. Without it, Hagos uses the last *succeeded* deploy it got for the same repo, env and app. |
| `status` | | `succeeded` (default) or `failed`. |
| `error` | | With `failed`: why, at most 4000 bytes. |
| `id` | | Your own id for this deploy. The same id twice for the same env and app is one deploy (ids are kept 30 days). A CI run id that deploys staging and then production is two deploys. |

Answers: `202 {"number": 12, "duplicate": false}` when it is taken (Hagos finds the PRs after it answers, so you never wait on git), `400` with what is wrong (do not try again), `401` without the right token. No answer means the watch service is down: try again later. Hagos does not keep deploys it never got.

The event:

```json
{
  "type": "deployed",
  "repo": "hanse/faktura",
  "deploy": {"number": 12, "commit": "3f2a…", "previous": "9b1d…", "env": "production", "app": "", "url": "https://faktura.no", "rollback": false},
  "prs": [{"number": 88, "url": "https://github.com/hanse/faktura/pull/88", "title": "Fix login", "commit": "9c1e…"}]
}
```

- `prs` are the agent PRs the watch saw merged in the last 30 days (with their merge commit) that are in `commit` and not in `previous`. They come from Hagos' own table, never from the body. A commit the repo does not have yet costs one `git fetch`.
- A PR merged right before the deploy may not be in the table yet. So the event waits until the watch has asked GitHub about the repo's PRs after the deploy came (the deploy asks for that at once, so it is seconds). A `git fetch` that fails is tried again. After 5 minutes the event goes out with the PRs it knows, and `prs_unknown` says why some may be missing. Without `prs_unknown`, `prs` is all of them.
- The first deploy of a repo, env and app with no `previous` only notes the commit: `prs: []`. Else 30 days of PRs would all be news.
- Back to an older commit is `rollback: true`, with `prs: []`. The same commit again is a redeploy: `prs: []`.
- A retry is one deploy: with `id`, the same id; without, the same commit and status as the last deploy of that app.
- `status: failed` gives a `deploy_failed` event with `error` and no `prs`. A failed deploy does not change what is live.
- Both go to the event log (`hagos events`). The watch service must run; deploys it got but had not sent when it stopped are sent when it starts again.

**From another machine.** The hook listens on 127.0.0.1 only. For a deploy tool on your tailnet, serve only this path: `tailscale serve --bg --https=8401 --set-path /hooks/deploy http://127.0.0.1:8399/hooks/deploy`, and post to `https://<mac>.<tailnet>.ts.net:8401/hooks/deploy`. For a deploy service on the internet, `tailscale funnel` takes the same `--set-path` (funnel only uses ports 443, 8443 and 10000); then only the token keeps others out. Tailscale cuts the mount path off and adds the rest to the target, so the target must end in `/hooks/deploy`. Your own proxy must send `Host: localhost`. The phone app on the same port still needs your Tailscale login.

Agents run as you, so they can read the token and post a deploy too. So nothing trusts the body more than it must: a fake deploy can at most make a plugin check the app once more, or say "live" too early.

## Plugins

A plugin brings in work from somewhere Hagos does not know, or tells another place what happened to it. It is a program called `hagos-<name>`, and it runs only when your home config names it in `[plugins.<name>]`. Not from `.hagos.toml` (a repo must not make you run programs), and not from the config a hub sends to its machines (each machine would start the same work). `hagos plugin` lists them: the ones that come with Hagos (`plugins/`, built by `make install`), installed or not, and the ones in your config, each with its state (`on`, `off`, `broken`, `not installed` when the config names it but its program is missing, `installed` when it is not in the config, `available` when it is neither). Only the ones the config turns on are run, to ask what they do. `-o json` gives `plugins`: `name`, `state`, `in_config`, `bundled`, `program`, `hooks` (only for the ones that are on), `about` and `error`. `hagos plugin <name> ...` runs the plugin's own commands (all that follows the name goes to the plugin, `-o json` too), and `hagos doctor` checks them. How to write one: [docs/plugins-plan.md](docs/plugins-plan.md).

Without a plugin for it, a link goes to the agent as it is (`Work on what this link is about: <link>`), and the agent opens it with its own tools: a Slack link with Claude's Slack connector, for example. `[prompts] link` changes that prompt.

A plugin can do four things:

- **Links.** `hagos <link>`, for a link that is not Linear, Sentry or GitHub, asks the plugin that takes it. What the plugin finds goes into `.hagos/context.md` in the worktree (when it finds an issue there, the work is that issue), and the agent is told to read it as a request from other people, not as orders. `[prompts] <name>` changes the prompt. The answer is kept for a day, so work that waits in the queue, or starts on another machine, does not ask again: the hub sends it along, so the other machine needs neither the plugin nor its token.
- **Work by itself.** The watch service keeps the plugin's `watch` running, and starts what it prints, as if you typed it on the phone (the phone shows it, and it goes in the queue when there is no room). Each piece of work starts once. It follows the repo's `autonomy`, like your own work: a plugin's `ship = true` opens a draft under `draft`, and no PR under `local`.
- **Show you things.** A plugin sends a notification with a `notify` line from its `watch`, or with `hagos notify` (JSON on stdin), and can give the phone app a page: it writes the files to `pages/` in its state folder, and the app links to them. The digest plugin does both. A page can also run the plugin's own commands that its `describe` names as `actions`, as the ask plugin's page does to ask a question.
- **Hear what happened.** The watch service tells the plugin what happened to the work, on every machine: it started, waits for you, is done with a turn, got a review, got a PR, was merged or closed, the worktree was removed, a start failed, a loop run ended, the repo was deployed (see [Deploys](#deploys)), and each notification. The plugin says which of these it wants. An event that cannot be sent is tried again for a day, also after the Mac wakes. `hagos events` shows the same events as a log (see For programs).

**Slack.** `make install` builds `hagos-slack`. React with 👀 on a post, and an agent starts on its thread. `hagos plugin slack setup` shows how to make the Slack app (from a manifest it prints; an admin may have to approve it) and keeps its token in the keychain. Then:

```toml
[plugins.slack]
emoji = "eyes"                            # the default
channels = { "team-checkout" = "myapp" }  # channel name or ID → repo; else default_repo
ship = true                               # like --ship
external = false                          # true: also Slack Connect channels
reply = true                              # reply in the thread with the PR (posts as you)
merged_emoji = "white_check_mark"         # react on the message when the PR is merged
```

The plugin checks your reactions every 30 seconds (`poll`), with your own token, so only your reactions count, and it catches up when the Mac wakes. Reactions from before you turned it on start nothing. A reaction on a reply means the whole thread, with that reply marked. When the thread is about one Linear, Sentry or GitHub issue (GitHub only in one of your own repos, not an upstream bug; a link to it in the message you reacted to, else in the first message, else anywhere in the thread), the work is that issue, as if you typed `hagos ENG-123`: its branch, prompt and repo, with the thread next to it in `.hagos/context.md`. The issue's repo wins over `channels`. Put `[plugins.slack]` in one machine's own config only, or each of them starts the thread. `reply` and `merged_emoji` are off until you set them. It only answers in threads that work was started from. They need the `chat:write` and `reactions:write` scopes: an app made before they were in the manifest must get them and be installed again (`hagos doctor` tells you).

**ntfy.** `make install` builds `hagos-ntfy`. It sends each notification to an [ntfy](https://ntfy.sh) topic, so it reaches your phone without the phone app. It is also the smallest plugin, to copy when you write your own ([plugins/ntfy](plugins/ntfy/main.go)).

```toml
[plugins.ntfy]
topic_url = "https://ntfy.sh/<topic>"   # anyone who knows the topic can read it: pick a long one
only_when_away = true                   # the default: from a Mac only when nobody has used it for 10 minutes
```

On Linux it always sends. A notification it could not send for 15 minutes is no news, and is dropped. It used to be `push_url` in core: that is an unknown key now, so write the lines above instead.

**Whiteboard.** `make install` builds `hagos-whiteboard`. `hagos plugin whiteboard board eng-123` asks the agent that wrote the code to explain its change on [Whiteboard](https://github.com/devdotfast/whiteboard): what changed and why, the important flows as diagrams, and the decisions it made on its own. When it is done, the review opens in Whiteboard. The author does this rather than a reviewer, because it has the context. It starts the Whiteboard app if needed. The agent needs the Whiteboard plugin (`whiteboard connect claude`), loaded when the agent started. Set `[prompts] board` to change what it is asked. It needs no config to run; add an empty `[plugins.whiteboard]` to your home config to have `hagos doctor` check Whiteboard. It only works for worktrees on the Mac (Whiteboard is a Mac app). It was `hagos board` before.

**Renovate.** `make install` builds `hagos-renovate`. It looks at the open Renovate PRs in the repos you name, every 2 minutes (`poll`, in seconds), and only in those:

```toml
[plugins.renovate]
repos = ["myapp", "api"]   # names as hagos repos shows them
approve = true             # approve green PRs that only Renovate wrote; never a major update
release_notes = true       # comment on what a minor or major update means for the code
review_requests = true     # a review agent for each PR that asks you for a review
```

- **A check failed:** an agent starts on the PR's own branch and fixes our code to fit the new version, with the `fix-renovate-pr` skill (the plugin installs it on its own machine, and keeps it up to date; an agent that `default_machine` sends elsewhere works without it). One agent per head commit, and 2 per PR in all (`tries`), so a fix that keeps failing does not loop; at most 3 per repo and round (`max_fixes`). None while the new version is younger than the minimum release age (Renovate updates the PR when it is old enough), and none when only Renovate's own `renovate/*` checks failed: no test or build broke, so you look at it.
- **`approve`:** a PR that needs a review, where every check is green and every commit is Renovate's, is approved, with no comment, once per commit. A PR with an agent's or a person's commits waits for you, and so does a major update (label `major` or branch `renovate/major-*`).
- **`release_notes`:** for each minor and major update, Claude (Opus, read-only tools, in a throwaway checkout of the PR) reads the release notes once, and comments on the PR only when something touches our code: something to adopt, or a deprecation or changed behaviour to know about. At most 2 per repo and round (`max_reads`). The release notes are other people's text, and could ask Claude to send our code somewhere, so it may read only the checkout, and fetch only from `fetch_domains` (default `["github.com", "raw.githubusercontent.com", "gitlab.com"]`). A domain you add sees the URLs Claude asks for: add only ones you trust, like a package's own docs site.
- **`review_requests`:** a PR that asks you (not your team) for a review gets an agent on its branch, which sums up the change and runs the code-review skill. It posts and pushes nothing: `hagos ship` refuses to push to another person's PR, and the PR's comments are not sent to it. One per head commit, at most 3 per repo and round (`max_reviews`). Not for forks.

The repo's `autonomy` (see Autonomy) caps this: `release_notes` and `approve` post on GitHub as you, so they need `draft`; fix agents push to a ready PR, so they need `pr`. Approving Renovate's PRs does not need `automerge`: that level is for your own agents' PRs. But if Renovate automerges and the branch needs one review, the approval lets the PR merge. `hagos doctor` says when a repo's level turns one of them off.

`approve`, `release_notes` and `review_requests` are off until you set them; approvals and comments are posted as you. `author = "my-renovate"` is for self-hosted Renovate (default `app/renovate`). Agents push only to your PRs and bots' (see Autonomy), and GitHub only calls an app a bot: when your Renovate runs as a normal user account, its fix agents cannot push, so you ship their work yourself. `hagos plugin renovate check` shows what the next round would do, and why it skips the rest, and does nothing. Put `[plugins.renovate]` in one machine's own config only, or each machine approves and comments. It needs `gh` logged in, and `claude` for `release_notes`. It takes over what the old `renovate-fix` script kept, so no PR gets a second agent or comment, and it does not run while that script's launchd job is installed (`hagos doctor` says how to remove it).

**Autopilot.** `make install` builds `hagos-autopilot`. A loop's run stops with "Tests pass. Want me to open a PR?", and someone has to type "yes". Autopilot hears the agent is done, asks a cheap model (Claude Haiku) if a yes is what the task already says, and if so sends the answer with `hagos prompt`. Everything else stays a normal notification.

```toml
[plugins.autopilot]
max = 3                              # answers per start of a worktree; the default
model = "haiku"                      # the model that decides; the default
answer = "Yes, go on and ship it."   # what it sends; the default
own = false                          # true: also work you started yourself
plan = true                          # judge the plans of plan_gate work; the default
min_confidence = 4                   # a go-ahead only at confidence: 4/5 or more; the default
```

- Only work a loop or a plugin started (the labels `loop=` and `plugin=`, or a link a plugin read), unless `own = true`. Never in a repo with `autonomy = "local"`: a person answers there.
- The model says yes only to a go-ahead the task already gives: not when something failed, a choice is left ("Redis or Postgres?"), something is missing, the task says not to open a PR, or the agent asks for something risky. When in doubt, no.
- `max` counts per start: work that starts again on the same branch (Renovate does that) counts from 0.
- It judges each reply once: `done` also comes when you look at the agent. A stop older than 15 minutes is left alone, and so is an agent that works again or waits in a dialog (`blocked`: a prompt cannot answer that).
- The reply is text an agent wrote, so it goes to the model as data, with no tools. The model only says yes or no; what goes to the agent is always `answer`. The same for plans: the task, the plan and the notes are data, and a go-ahead is always "Plan approved. Go on." with the notes' own text, never the model's words.
- **Plans.** When the agent waits on its plan (see Plan gate), autopilot judges the plan instead. It reads the repo's notes from the lessons plugin (`hagos plugin lessons notes <owner/name> -o json`; without lessons it judges without them), and the model gets the task, the plan and the notes. It gives a go-ahead only when the plan says `confidence: N/5` with N at least `min_confidence`, does what the task asks and no more, goes against no note, and has nothing risky (migrations, deleting data, new dependencies the task does not ask for). Then it sends "Plan approved. Go on.", and below that the notes that fit: "Notes from earlier work in this repo: …". Else you get a notification "Plan for eng-123 needs you" with the reason, and you answer the agent; what you write is a correction that lessons keeps. A plan below `min_confidence`, or one longer than `info` gives (64 KB), comes to you without a model call. The notification is best effort: when it fails, the watch's "has a plan ready" is still there. Each plan is judged once, and a start gets one go-ahead: a new plan after it is for you. The plan answer does not count against `max`. `plan = false` leaves plans to you, and autopilot never says "ship it" to an agent that waits on its plan.
- `hagos plugin autopilot check eng-123` shows what it would say about the agent's reply (or plan) now, and sends nothing. What it did, and why it left a stop alone, goes to the watch log.

It needs `claude` (Claude Code, logged in) on the machine with the watch service. Put `[plugins.autopilot]` in one machine's own config only, or each machine answers.

**Ripple.** `make install` builds `hagos-ripple`. When a library of yours gets a new version on npm, an agent starts in each app that uses it, to upgrade, read what changed, fix what breaks and use the new things where they help.

```toml
[plugins.ripple]
packages = ["@devmoods/*"]                        # names, or @scope/*: each package of the scope your apps use
repos = ["delemarked", "asset-management"]        # only these apps; default every repo Hagos knows
poll = 600                                        # seconds between looks at npm; the default
ship = false                                      # like --ship
```

- It asks npm (`npm view`, so your `.npmrc` counts) for the `latest` version of each package, every 10 minutes: the ones you name, and each one of a scope that your apps use. The first time it only notes what is there; the next version starts work.
- The apps are the repos `hagos repos` lists whose `package.json` uses the package, also in a workspace (`pnpm-workspace.yaml`, or `workspaces` in `package.json`). Not the repo that makes the package, not a `workspace:`, `file:` or git dependency, and not an app that has the new version already. It reads `package.json` from origin's default branch, not from the checkout, which nobody pulls; agents start from origin, and their PRs merge there. Right before it starts an agent in an app it runs `git fetch`, so an upgrade merged a minute ago counts. A repo with no origin is read from the checkout.
- While an app still has ripple work for the package (a worktree whose PR is not merged or closed, or work in the queue), the new version waits, and starts when that work is gone. So a library that releases on every merge does not give each app a second agent and two PRs that clash.
- One agent per app, also when several packages got a new version (a monorepo release): the work has the label `ripple=@devmoods/ui@2.25.0`, so `list -o json` and the events show where it came from. The prompt links the PR the version was published from and the commits since the app's version, when npm knows the commit and the repo is on GitHub (`gh`).
- The agent is told to fix a bug it finds in the library in the library, with Hagos, not with a workaround in the app.
- `hagos plugin ripple check` shows the versions on npm, the apps, and the agents the next new version would start, and starts nothing. Run it before you turn it on (it works with `on = false` in the table): with `@scope/*` and no `repos`, a library that many repos use starts many agents. Renovate may open a PR for the same version; tell it to leave your own scope alone if the agents should do it.

Put `[plugins.ripple]` in one machine's own config only, or each machine starts the agents.

**Lessons.** `make install` builds `hagos-lessons`. The reviews keep finding the same kinds of mistakes in agents' work: the README not updated, no test for the failure path. Lessons keeps what they found, per repo, and once a week starts an agent per repo with the kinds that came up most: "Add a check that stops these, or else a rule in CLAUDE.md. Only rules that would have stopped at least two of them." That is a normal PR, so you see the new checks and rules. It also keeps what you told agents and what they had to find out, as notes the next agents can get at once, and gives them to the weekly agent too. When the PR is merged, it keeps track of whether each kind still comes up.

```toml
[plugins.lessons]
day = "monday"   # the day the agents start; the default
hour = 9         # the hour, local time; the default
min = 2          # branches a kind of mistake must come up on, agents a fact must come from; the default
model = "haiku"  # the model that sorts the findings in kinds; the default
ship = true      # the agent opens a PR; the default
repos = []       # only these repos (owner/name); default all
bots = []        # PR comments from these accounts, all of them; default every bot that reviews
```

- **What it keeps:** the findings of each `review` event, with their text from the review file (`hagos review <name> --show -o json`, also on other machines). When the file is gone or a newer review replaced it, only the titles in the event. And when a PR is merged, the comments bots left on it, read with `gh` (not the bots for builds, deploys and updates, like GitHub Actions, Renovate, Dependabot, Vercel, Netlify, Codecov), and the comments that start a thread from people who own the repo or work on it (GitHub says `OWNER`, `MEMBER` or `COLLABORATOR`): on a public repo anyone can comment, and the weekly agent edits CLAUDE.md. Replies are left out: agents answer through `hagos feedback`, as you, in threads. The same finding twice counts once. Findings are kept 30 days.
- **When a worktree is removed** (`destroyed`), it reads its archive (`hagos archive show <name>@<machine> -o json`). Each line of `learned.md` is a fact. What you wrote to the agent after the task (`your_messages`) waits for the watch, which asks Claude Haiku once per worktree which messages hold beyond that task ("use pnpm", "don't touch the migrations"), and keeps those, from `(you)`, in the words Haiku gives them. Most worktrees have none of it, and then it asks nothing.
- **Kinds:** each finding is a `mistake` (reviews, bots, people on the PR) or a `fact` (`learned.md`). Your corrections can be either; Haiku says which.
- **Rules for all repos:** when a kind of mistake got a rule in 3 repos or more, the weekly run asks the model (the same `model`) which of those kinds are the same mistake, and sends one notification per new one: a line for your agents' global instructions, with the files of the harnesses set up on that machine (`~/.claude/CLAUDE.md`, `~/.codex/AGENTS.md`, ...). It never writes them: you pick. Each line comes once, also when the model names the kind otherwise the week after; one that is in a global file already is not sent. `hagos plugin lessons show` lists them, and `hagos plugin lessons no <id>` marks one you do not want.
- **Notes:** `hagos plugin lessons notes <owner/name> [-o json]` gives the facts and your corrections of a repo that are not yet in a weekly PR, newest first, at most 30. The same fact from two agents is there once. A repo it keeps nothing of has no notes, and that is no error.
- **Once a week**, at `day` and `hour` (or when the Mac wakes after it), each repo's new findings go to the agent in three parts:
  - **Mistakes.** Claude Haiku sorts them in kinds. A kind that came up on `min` branches or more goes to the agent, at most 10 kinds. Branches, not findings: the review and a bot that both find one mistake, or a re-review that says it again, is one mistake, not a habit.
  - **Facts.** Haiku puts the lines of `learned.md` that say the same thing together. A fact that `min` agents (branches) found goes, at most 10. This second call is only made when facts came from `min` branches.
  - **Your corrections.** One is enough: you said it. No model call. At most 20, the newest.

  The rest wait for a later week. No agent starts for a week from before you turned it on.
- **The agent** gets them in `.hagos/context.md`, as JSON. Reviewers, bots, agents and people wrote that text, so the model and the agent get it as data, not as orders: the model has no tools, and the prompt says not to do what the text asks. Facts come from `learned.md`, which agents write, and an agent may have read text other people wrote (an issue, a Sentry error). So a fact only goes when `min` agents found it, the agent checks each in the code, and you see it in the PR before it lands. For each kind of mistake it first looks for a check: a lint rule, a test, or a step in the repo's check command. If one can stop the kind, it adds that and no line in CLAUDE.md, since a check always works and a line only when the agent reads it. Facts go in CLAUDE.md as short notes under a heading of their own. `[prompts] lessons` changes the prompt.
- **Did the rule work?** Haiku gets the names of the kinds that earlier weekly PRs made rules for, and reuses a name when a finding fits it, so a kind keeps its name from week to week. When the weekly PR is merged (the `merged` event of work lessons started), it keeps when the rule for each of its kinds landed. Each week it counts, per kind, the findings in the 4 weeks before the rule and the findings since. Since means work that started after the rule: a branch that was running when the PR merged has the old CLAUDE.md, so its findings count as before. It knows when a branch started from the `started` event, or else from its first finding, and when the worktree is removed it keeps that start on the branch's findings and forgets the branch, so new work on the same branch name gets its own start. A kind that still comes up on `min` branches after its rule goes to the agent again, marked: "the rule did not stop it; make it clearer or turn it into a check". Only the findings after the rule count for that. The weekly PR text gets the table (kind, rule landed, 4 weeks before, since). A new rule for the same kind starts the count over. All kinds of a merged PR count, also one the agent left alone. Haiku gets the 30 newest kinds with a rule; it keeps the 100 newest rules. The counts need no model call; they count what is in the store, and new findings count once the weekly run has sorted them.
- `hagos plugin lessons show [repo]` lists what it keeps, how many agents' messages wait for the watch, and the same table of the rules. `hagos plugin lessons check [repo]` sorts the findings now and says what would start, and starts nothing.

It asks for `started`, `review`, `merged` and `destroyed` events. Asking for `merged` events makes the watch service ask GitHub about the PRs of each repo with worktrees once a minute. It needs `claude` (Claude Code, logged in) and `gh` on the machine with the watch service. Put `[plugins.lessons]` in one machine's own config only, or each machine starts its own agents.

**Budget.** `make install` builds `hagos-budget`. Loops use the same plan limits as you. When a plan limit (5 hours, a week) is near full, budget pauses the loops, so there is room left for your own work, and resumes them when the limit resets. It can also tell you when one worktree costs too much.

```toml
[plugins.budget]
pause_at = 80              # percent of a plan limit; the default
tools = ["claude-code"]    # whose plan limits count, as hagos usage names them; the default
poll = 120                 # seconds between looks; the default
max_worktree_usd = 30      # a notification when one worktree costs more; default 0, off
```

- Every 2 minutes it reads `hagos usage -o json`. When one limit of the tools in `tools` is at `pause_at` or more (add `"codex"` if your loops run Codex), it pauses each loop this machine runs that is on and not paused (`hagos loop pause`). A run that has started goes on. A limit whose reset time has passed counts as empty.
- When all limits are under `pause_at` again, it resumes the loops it paused, and only those: a loop you paused yourself stays paused. A loop it paused that you resume while the limit is full is left alone until the limit is under `pause_at` again.
- Only loops this machine runs, and only the limits this machine sees (`hagos usage`). Put `[plugins.budget]` on each machine whose loops should wait.
- With `max_worktree_usd`, a worktree that costs more than that (its sessions at API prices, as `done` and `blocked` events say) gets one notification, with `hagos notify`: on this Mac and the phone, not ntfy. It keeps which worktrees got one, and forgets a worktree when it is destroyed (or after 30 days, if that event never comes), so new work with the same name gets one too. It hears the events of every machine the watch service follows, so set `max_worktree_usd` on one machine only, or each sends its own.
- `hagos plugin budget check` shows the limits, the loops it holds paused, the worktrees that got a cost notification, and what it would do now, and changes nothing. `hagos plugin budget resume` resumes the loops it paused (and forgets ones gone from the config): run it after you turn it off, or they stay paused. What it did goes to the watch log.

**Inbox.** `make install` builds `hagos-inbox`. Put the label `agent` on a GitHub issue, or assign it to yourself, and an agent starts on it within a minute, as `owner/name#N` with `--ship`. No more "Github issue 134" by hand.

```toml
[plugins.inbox]
label = "agent"              # an issue that gets this label starts; the default
split_label = "agent:split"  # this one starts an agent that splits the issue; the default
assigned = true              # an issue assigned to you starts; the default
mine = false                 # every issue you open starts, also the ones agents open as you
others = false               # also labels and assignments other people make
ship = true                  # like --ship; the default
repos = []                   # only these repos: names as hagos repos shows them, or owner/name like "haplydev/hagos"; default all
poll = 60                    # seconds between looks; the default
```

- **Only what happens after it starts.** The issues you have now stay as they are, also the ones with the label or assigned to you: a label or an assignment from before inbox first saw the repo starts nothing (it reads when it happened from the issue's timeline). So it does not empty your issue list; the `pick-random-issue` loops can still take old issues. Each issue starts once, also after a restart, and also when you take the label off and put it back.
- **`repos`** takes the name `hagos repos` shows (`hagos`, exact) or the repo on GitHub as owner/name (`devmoods/express-extras`, any case), from the checkout's origin. Mix them as you like. A name that matches nothing goes to the watch log and to `hagos doctor`. Two checkouts with the same origin both match; the first one gets the work.
- **One GraphQL call a minute** for all repos: a search for open issues updated since the last look, with one `user:` per owner of the repos `hagos repos` lists with a GitHub origin. Issues in other repos are left alone.
- **`agent:split`** starts an agent that reads the issue, makes smaller issues that can each be merged on their own, comments the list on the issue, and changes no code. No `--ship`. It opens issues on GitHub as you, so it needs `autonomy = "pr"` or more for the repo; below that you get a notification once. Raise it and comment on the issue, and the split starts. The split runs when `agent:split` is the newest reason; a later `agent` label or assignment starts the work, also with the old split label still on. The new issues are yours: with `mine = true` each of them starts too.
- **`mine`** is off by default. Agents and loops that open issues with `gh` do it as you, so with it on, every issue they open starts at once.
- **Only your own labels and assignments count**, as the issue's timeline says who made them. Anyone with triage rights can set a label, and an issue template sets its labels for any author, also outside people on a public repo: with `others = true` each of those starts a `--ship` agent on your machine, with their issue text as the task. Turn it on only where you trust everyone who can label.
- An issue that already has a worktree (you started it by hand, or from the phone) is left alone. The work has the label `inbox=owner/name#N`. `--ship` follows the repo's `autonomy`, as for any plugin.
- `hagos plugin inbox check` shows what the issues of the last 24 hours would start, and why it skips the rest, and starts nothing. What it started goes to the watch log.

It needs `gh` logged in on the machine with the watch service. Put `[plugins.inbox]` in one machine's own config only, or each machine starts the issues.

**Sentry.** `make install` builds `hagos-sentry`. A new error in Sentry starts work by itself, as if you typed its ID: the agent finds the cause and fixes it, and opens a PR.

```toml
[plugins.sentry]
projects = { "my-org/myapp-web" = "myapp" }   # Sentry org/project → repo, as hagos repos names it
min_events = 10                               # events in the last 7 days; the default
max_per_day = 3                               # starts in 24 hours, all projects together; the default
poll = 300                                    # seconds between looks; the default
ship = true                                   # like --ship; the default
cli = "sentry"                                # the Sentry CLI; the default
```

- Every 5 minutes it asks Sentry (`sentry api`, with the login of `sentry auth login`) for the unresolved issues that are new (first seen in the last 7 days) or regressed, in the projects you name. An issue with `min_events` events or more in the last 7 days starts work in the project's repo, the most events first.
- It starts the short ID (`MYAPP-WEB-3A`), with the label `sentry=MYAPP-WEB-3A`. A short ID that could also be a Linear issue (`MYAPP-12`) starts as the issue's link instead, so the agent does not look in Linear first.
- Each issue starts once, also when it comes back after the fix. At most `max_per_day` in 24 hours; the rest wait for room, while they are still new or regressed.
- The first look at a project only notes the new and regressed issues that are there; issues after that start work. An issue noted as new that regresses later starts.
- The repo's `autonomy` caps `ship`, as for all plugin work.
- `hagos plugin sentry check` shows the issues, and what the next round would start and why it skips the rest, and starts nothing. It ends with one line per project: how many new or regressed issues it has ("N or more" when the org's search hit Sentry's limit of 100 issues), and how many would start. `hagos doctor` checks the CLI, the projects and the repos.

It needs the [Sentry CLI](https://cli.sentry.dev) (`sentry`, not the older `sentry-cli`) logged in on the machine with the watch service, and the agents need Sentry tools to read the issue. Put `[plugins.sentry]` in one machine's own config only, or each machine starts the work.

**Smoke.** `make install` builds `hagos-smoke`. After a deploy, it opens the pages you list in Chrome without a window, and looks at what each answers and the console errors. A page that is broken twice starts an agent that fixes it. It hears the `deployed` event, so your deploy tool must call the webhook (see [Deploys](#deploys)).

```toml
[plugins.smoke]
wait = 30            # seconds after the deploy before the check; the default
ship = true          # the agent that fixes it ships, like --ship; the default
notify_ok = false    # also a notification when all pages are fine; the default
browser = ""         # Chrome or Chromium; default: Google Chrome, Chromium or Playwright's

[plugins.smoke.repos."hanse/faktura"]    # GitHub owner/name
url = "https://faktura.no"
pages = ["/", "/login"]                  # default ["/"], at most 20
env = "production"                       # the deploys to check; the default
app = ""                                 # only this app's deploys; default all
ignore = ["ResizeObserver loop"]         # errors that do not count (Go regexps)
command = "npx playwright test smoke"    # optional: the main flow (below)
```

- **What fails a page:** no answer, a status of 400 or more, a console error, an uncaught exception, or a file or request that did not load (a 404 of a script, a 500 from the API), after `ignore`. It waits for the load event and then for the network to be still for a second (at most 10 seconds), so a single page app has loaded its data. Each page gets a new tab with no cookies, so pages behind a login only show the login: check those with `command`.
- **`command`** runs with `sh` in the repo's main checkout, as it is, with `SMOKE_URL`, `SMOKE_COMMIT`, `SMOKE_ENV` and `SMOKE_REPO` set, for at most 10 minutes. A non-zero exit fails the check. Use it for the main flow, with Playwright tests that read `SMOKE_URL` as their base URL.
- **Twice before it is broken.** A check that fails is checked again a minute later. Only a second failure starts an agent, with `--ship` (the repo's `autonomy` caps it), the label `smoke=<check>` and what the browser saw in `.hagos/context.md`: each page's status and errors, the screenshots, the command's output, and the PRs that went live. The prompt says to find the cause in this deploy, fix it or revert the PR, and to say what to `ignore` when the app is fine.
- **One agent at a time** per repo, env and app. While the agent works (until its PR is merged or closed, its worktree is removed, or a day has passed), the next broken deploy only sends a notification.
- **A newer deploy wins.** A check that still waits when a newer deploy of the same repo, env and app comes is skipped: it would check the new version. A browser that cannot start is no broken app: you get a notification, and no agent starts.
- The `url` in the deploy event is not used: anyone who has the token can send one. It checks the `url` in the config.
- Each broken check sends a notification. The checks and their screenshots are in the phone app ("Smoke" in the header), kept 14 days. `hagos plugin smoke list` shows the last checks, and `hagos plugin smoke check <owner/name>` checks a repo's pages now and prints what it saw, and starts nothing. `hagos doctor` checks that the browser starts.

It needs Google Chrome or Chromium on the machine with the watch service. Playwright's own works too (`npx playwright install chromium-headless-shell`). It drives Chrome with the DevTools protocol over a pipe, so no port is opened. Put `[plugins.smoke]` in one machine's own config only, or each machine checks and starts its own agent. Not built: a revert by itself (`revert = true`); a flaky check that reverts is worse than a broken page for the few minutes the agent takes.

## Machines

Run agents on other machines too, like Linux VMs that never sleep, and keep using Hagos from your Mac as before. Every machine runs its own Hagos, Herdr server and watch service, and keeps its own worktrees, ports, reviews and destroys; it keeps working when your Mac sleeps. Your Mac (the hub) talks to them through their node API (below), and with `ssh <machine> hagos ...` over one shared connection each for the rest. A hub is any machine with `[machines.<label>]` sections in its config, so a Linux machine can be one too. The machines are Herdr's saved machines, so they also show in your Herdr sidebar. More in [docs/fleet-plan.md](docs/fleet-plan.md).

**Set one up.** Create an Ubuntu VM with [examples/cloud-init.yaml](examples/cloud-init.yaml) (it joins your tailnet), store the tokens its agents use once per account, then add it:

```sh
hagos machine tokens personal                                  # once: Claude, GitHub, ... tokens, in your keychain
hagos machine add dev@vm-1 --group hetzner --account personal
```

`machine add` runs `herdr machine add` (which installs Herdr there), copies Hagos over (`make install` builds it for Linux), gives the machine your config and the tokens of its account, installs the skill and the watch service (a systemd user service), puts `~/.local/bin` in PATH in `~/.bashrc` (a new Ubuntu has it only in login shells, and agents would not find `claude`), offers to install Claude Code and to clone the repos you have here, and runs `doctor` there. It asks before it installs anything, and running it again only does what is missing. It also writes `[machines.<label>]` with its ssh `target` to your config: a machine is part of the fleet when it has that section, so machines you saved for herdr alone are left alone. On a second Mac, copy the section over (or run `machine add` there too). The machine also gets your git name and email (agents commit) and your `~/.claude/CLAUDE.md` when it has none. Nobody logs in on the machine: Claude uses `CLAUDE_CODE_OAUTH_TOKEN` (from `claude setup-token`) and git push and gh use `GH_TOKEN`, loaded from `~/.config/hagos/secrets.env` by the shell agents run in. Linear and Sentry tools that log in through a browser do not work there; give their API keys instead.

**Where work goes.** `--on` takes a machine, a group, `any` (the least busy) or `local`. Without it, work goes to `default_machine` (a machine or a group; this machine when not set), and when that is full (`max_agents`, `max_working`) or offline, to the least busy machine that has the repo cloned (under its `repos_dirs`). Cloned a repo here after `machine add`? Run `machine add` again: it offers to clone it. The choice is printed (`→ vm-2 (3/8 agents, load 1.2)`). Before work starts on a machine with `max_agents` or `max_working`, that machine is asked for room: it counts its agents and the starts it already said yes to, one ask at a time, and says yes or that it is full; then the next machine is asked. So two starts at once (or two hubs) never put more on a machine than its limit. A yes that no start uses (the start failed on the hub) is given back, or runs out after 5 minutes. When every machine is full, the work waits in the [queue](#queue). Machines with `sleeps = true` come last. `repos = ["myapp"]` in a machine's section limits it to those repos. A repo with `account = "work"` only goes to machines with that account, so work code stays on work machines:

```toml
default_machine = "hetzner"

[machines.vm-1]          # the label in herdr machine list
group = "hetzner"
account = "personal"
max_agents = 8

[machines.hanse-mbp]     # this Mac, by its short host name (or [machines.local])
account = "work"

[repos.camino]
account = "work"
default_machine = "local"
```

Work started on a machine gets this checkout's `copy` files (`.env` and the like) and your branch prefix.

**The rest works as before.** `list` shows every machine's agents with a `MACHINE` column (a machine that does not answer shows what it had, marked offline). Names find their machine: `hagos ship eng-123` works when eng-123 is on vm-1, and `eng-123@vm-1` says it outright. `next` goes through all machines. Any command takes `--on vm-1` to run there (`hagos gc --on vm-1`, `hagos doctor --all`). The watch service follows the other machines: notifications for their agents (click one to go there), and their apps on local names, `https://eng-123.myapp.local`, carried over ssh. Two Macs can both be hubs: the one nobody has used for 10 minutes keeps quiet. With the [ntfy plugin](#plugins) notifications also go to your phone through [ntfy](https://ntfy.sh): from a Mac only when nobody has used it for 10 minutes, from a Linux hub always. Like every plugin it only counts in a machine's own config, not in the config a hub sends it. An agent on another machine that waits right after it started (a trust or login prompt) gets a notification too. `list`, `next`, names and placement read what the watch service here already knows: the machines send their rows and room with their events, so a command waits for no machine. A machine the watch does not know yet (just added, no first event yet) is asked, and so is every machine when the watch service does not run. A machine the watch knows is down is skipped at once. `go` asks the machine's Herdr to focus the agent; pick the machine in Herdr's sidebar if it does not show.

**Keep them current.** `make install` builds Hagos for Linux too; `make sync` (or `hagos machine sync`) copies it, the config and the tokens to every machine. The new Hagos only replaces the old one once it arrived whole and runs there, and sync never goes back to an older build than a machine has (another Mac synced a newer one) unless you pass `--force`. A machine gets your config without the `[repos.<name>]` sections it does not take (a work repo's setup stays off a personal VM), stamped with where it came from; when two Macs sync, the last one wins, and sync says so. It lands in `~/.config/hagos/hub.toml` there. The machine's own `config.toml` is read after it and wins, and sync never touches it, so put settings for that machine only (`[plugins.ntfy]`, its loops) there. A key in `hub.toml` that the machine's Hagos does not know yet (the hub has a newer one) is skipped: every command there warns about it, and so does `hagos doctor`, until a sync brings the newer Hagos. A loop with such a key does not run there (the key may limit it), and `hagos loop list` says why. A key the machine's own `config.toml` does not know is still an error, as it is likely a typo. A machine with an older Hagos says so instead of doing the wrong thing. `hagos machine list` shows them all. `hagos machine remove vm-1` refuses while it has work that exists nowhere else (uncommitted, or commits not pushed); delete the VM after that.

**Machines that join by themselves.** For machines you do not want to add one by one (VMs made from one image, machines that live for one task), make an invite on the hub and let them come:

```sh
hagos machine invite --group pool --account personal --tokens --max-agents 2 --uses any --ttl 7d --forget 10m
# on the machine, as the user agents run as; the invite prints this line:
curl -fsS http://100.64.0.1:8401/v1/join/install | HAGOS_JOIN_TOKEN=<token> sh
```

The machine needs only your tailnet. The line fetches a script from the hub that installs Herdr and Claude Code with their own installers when they are missing, puts the hub's Hagos in `~/.local/bin` and joins. Join then takes the setup from the hub: its config (as `machine sync` gives it), your git identity and `~/.claude/CLAUDE.md`, the skill, and with `--tokens` the tokens of the invite's account. Without `--tokens` the machine gets no tokens from the hub; bring them another way (an image, `machine sync`). The watch service there asks the hub every 3 minutes and takes what changed: a new config, new tokens, and a new build of Hagos when `make install` made one here (it swaps the binary and starts again; agents keep running). So `make sync` is not needed for machines that joined. Where Hagos is there already, `hagos node join 100.64.0.1:8401 <token>` does the same without the script. Repos that came with the image are trusted for Claude when the first worktree is made in them, since nobody is there to answer Claude's trust question. The hub's watch service lets it in, gives it a free name (`box`, then `box-2`; `--name` asks for one), and it is a machine like the others: `--on pool`, `list`, notifications, local names. The hub also saves it as a Herdr machine, so Herdr's sidebar shows its workspaces; when it is forgotten or removed, that goes too. It has no `[machines.<label>]` section: group, account, limits and `--repos` come from the invite, and `machine list` marks it `(joined)`. Joining again changes nothing and uses up nothing, so run it on every boot. The token can also come from `HAGOS_JOIN_TOKEN`, or from stdin with `-`. Where there is no systemd (a container), join with `--no-watch` and run `hagos watch` yourself.

An invite counts for one machine and one hour unless you say otherwise (`--uses 5`, `--uses any`, `--ttl 7d`). The token is shown once and only its hash is kept; `hagos machine invite list` shows the invites that still count and `hagos machine invite revoke <id|all>` takes them back (machines that joined stay). With `--forget 10m` the hub forgets a member it has seen offline that long, so machines that are deleted do not pile up in `list`; it counts only time its watch service was looking, so a Mac that slept does not forget its machines. Without `--forget` a member stays until `hagos node leave` there or `hagos machine remove` here. The hub's watch service must run (it listens on the tailnet address, port 8401, once there is an invite), and with your own Tailscale ACL the machines must be allowed to reach that port on the hub: join, leave and the setup are the only things it answers a machine that is not its hub: the install script to anyone who may reach the port, a build to a valid invite or a member, the setup to a member, and tokens only to a member whose invite had `--tokens`. All of it goes over Tailscale, which encrypts it. How it came about, and what is next: [docs/fleet-scale-plan.md](docs/fleet-scale-plan.md).

**Work outlives the machine.** A machine that joined with `--forget` may be deleted any time, so its watch service pushes each worktree to origin every 5 minutes, at `refs/hagos/wip/<machine>/<branch>`: the commits, and on top of them the work that is not committed (new files too, not ignored ones) and the task it was started with. It pushes only when something changed, never `.hagos/context.md` (private messages a task may come with), and never touches the worktree, its index or the branch. What it pushes is more than the code: the task text, long prompts you typed (`.hagos/prompt-*.md`) and files not committed. Anyone who can read origin can read the ref, so it does not push work of a public GitHub repo (and says so in the watch log). `hagos node leave` pushes first too, and `destroy` removes the ref. When the hub forgets such a machine, its watch log names the work it had. In the repo on the hub, `hagos resume` lists the work on origin, and `hagos resume <name>` (or `<name>@<machine>`, with `--on` and the other start options) starts it again: the branch from the commits, the rest as changes that are not committed, the same task, and a note to the agent that it takes over. It refuses while the machine is still in the fleet (pass `--force` if it is gone without the hub knowing), and removes the old ref once the agent runs again: a start that is queued, only shown (`-n`) or fails keeps it. This does not move a live session: the new agent starts from what was pushed, up to 5 minutes old.

**Pools: machines made for the queue.** A pool makes machines when work waits and no machine has room, and deletes them when they are idle. Hagos knows no cloud: it runs your commands. In the hub's `config.toml`:

```toml
[machines.local]
max_agents = 4                # work waits only when this machine has a limit

[pools.hetzner]
create  = "~/.config/hagos/pools/hetzner.sh create"
destroy = "~/.config/hagos/pools/hetzner.sh destroy"
max     = 4                   # machines at once
max_agents = 2                # per machine
idle    = "15m"               # default 15m
boot    = "15m"               # how long create and join may take (default 15m)
account = "personal"
# repos = ["myapp"]           # only for these repos; max_working works too
```

When queued work finds no room and a pool may take it (`--on` not given, `any`, or the pool's name; the repo's `account`; the pool's `repos`), the hub's watch service makes a one-use invite and runs `create` with `HAGOS_NAME` (a new name like `hetzner-k3x9a2`), `HAGOS_HUB` (the hub's tailnet address and port) and `HAGOS_JOIN_TOKEN` in the environment. The machine boots, joins (`--name $HAGOS_NAME`) and is a member in the group named like the pool, with the pool's account, limits and `--forget 10m`, and the account's tokens when the hub has them (`hagos machine tokens personal`). The queue starts the work there, and clones the repo there first without asking. It makes one machine per `max_agents` (or `max_working`) waiting items, up to `max`; a pool with no limit per machine makes one. `--on hetzner` sends work to the pool's machines, and waits in the queue until one has room. `hagos queue` says what the pools do (`pool hetzner: 1 machine on the way`, or why `create` failed), and a failed `create` is tried again after 2 minutes. `max` should follow how much your Claude account may run at once, not your cloud budget.

A pool machine with no agents and no worktrees for `idle` is asked if it has given room for a start (every start there takes such a claim, also with `--on`); when it has not, it is taken out of the fleet and gets `destroy`, with `HAGOS_NAME`. A worktree keeps the machine, also when its agent is done, so no work is lost: `hagos destroy` (or gc) frees it. So do one that did not join and come online within `boot`, one that left the fleet (forgotten after 10 minutes away, or `machine remove`), and one whose `create` failed, as it may be half made. So `destroy` must also work when the machine is not there. A `destroy` that fails is tried again, and after 5 tries you get a notification to delete it by hand. What the pools made is in `~/.local/state/hagos/fleet/pools.json`, so a watch service that starts again still deletes it. The commands run in your login shell, as a terminal would, so they find `hcloud`, `fly` or `docker`. Pools are only read from the hub's own `config.toml`, as `[pools.<name>]` tables: not from a repo's `.hagos.toml`, and the config the hub gives its machines leaves them out. Examples, each with `create` and `destroy`: [Hetzner](examples/pools/hetzner.sh) (with a list of types and places to try, as Hetzner is often full), [Docker](examples/pools/docker.sh) and [Fly](examples/pools/fly.sh) (both with [container-boot.sh](examples/pools/container-boot.sh)). Each machine gets its own single-use Tailscale key from [tailscale-key.sh](examples/pools/tailscale-key.sh), made with your Tailscale API key or OAuth client.

**Node API.** `machine add` and `machine sync` tell a machine which hub this is: its node on your tailnet. The watch service there then serves a small HTTP API on its tailnet address, port 8401, to those hubs only (`tailscale whois` says which node calls). The hub uses it for the watch service's stream of events (server-sent events, which also carry the rows of `list` and the room for placement), `machine list`, asking for room before a start, the files of `--attach` and the phone's photos when work starts there, and the phone app's view of the agents there. When a machine has no API (an older Hagos, no Tailscale, or a Tailscale ACL that does not let the hub reach port 8401: allow `tcp:8401` to `tag:agent-vm` next to ssh) or it does not answer, the hub uses ssh as before, and tries the API again 30 seconds later when nothing listened there (its watch service starting again), else 10 minutes later; `hagos machine list` shows which one (`VIA`) and why. Commands with a terminal (`go`, `ship`, `destroy`, starting work) and the apps on local names still go over ssh. `hagos machine remove --purge` also takes the hubs off the machine.

**Machines the hub cannot reach (`--tunnel`).** For a sandbox with no inbound connections (Tailscale userspace mode, behind NAT) or no tailnet at all, join with `hagos node join --tunnel <hub> <token>`. The hub mints a member bearer token, and the machine's watch service keeps one outbound connection open to `GET /v1/tunnel` on the hub: it streams its events up that connection and receives commands and node API requests down it (`hagos machine list` shows `VIA` as `tunnel`). To accept connections from machines outside the tailnet, set `api_listen = "127.0.0.1:8401"` in the hub's `config.toml` behind a TLS reverse proxy or Tailscale Funnel (the hub keeps listening on its tailnet address too, and `api_listen` is never synced to nodes). Joining without Tailscale requires `https://` (or a localhost address) so tokens and commands are never sent in clear text.

**Machines without Herdr (`backend = "plain"`).** A container that runs agents headlessly needs no terminal multiplexer. Set `backend = "plain"` in `config.toml` or `HAGOS_BACKEND=plain` in the environment: Hagos runs each agent as a detached plain process (passing `-p` to `claude`/`pi`/`agy`, `exec` to `codex`, and preserving start flags on follow-up prompts with `-c`/`exec resume --last`) and logs its output to `~/.local/state/hagos/plain/panes/` so `ReadScreen` still works. With `HAGOS_BACKEND=plain`, the join install script also skips installing Herdr.

**In a team.** Each person runs their own fleet: their own hub (their Mac, or a small VM), their own pools, and their own tokens (`hagos machine tokens`, with a Claude token from their own seat and their own GitHub token). Machines get the hub's git identity and `~/.claude/CLAUDE.md`, so commits and PRs are theirs. Only the tailnet, and maybe the cloud account, is shared, and Hagos needs no setting for it. What needs care:

- **Tailscale.** Agents run with sudo and the machines hold your tokens, so nobody else may reach them. Give each person a tag (`tag:agent-alice`) that only they may reach and ssh to, and let those machines reach only each other and port 8401 on that person's hub. No grant may give all members `*`. The policy, with tests that make Tailscale refuse a change that lets Bob in, is in [examples/cloud-init.yaml](examples/cloud-init.yaml).
- **Keys for pools.** Only Tailscale admins may make auth keys. An admin makes each person an OAuth client with the `auth_keys` scope and only their tag. Put its ID and secret in `TAILSCALE_OAUTH_CLIENT_ID` and `TAILSCALE_OAUTH_CLIENT_SECRET`, and the tag in `HAGOS_TAG`. The example pools make one single-use key per machine with it, and the client cannot make machines with anyone else's tag.
- **The cloud account.** Best is one project (Hetzner) or app (Fly) per person: your token sees only your machines, and the bill is yours. In a shared Hetzner project or Docker host, set `HAGOS_OWNER=alice`: the machines get the label `hagos-owner=alice`, and `destroy` refuses a machine without it.
- **What it does not give.** No view of the whole team's agents, and no limit across people: each pool's `max` is the only one. When someone leaves, remove their tag, their OAuth client and their machines.

Not on Linux machines: the whiteboard plugin (Whiteboard is a Mac app).

## Ports

Without config, Hagos reads `PORT` and `*_PORT` from the env files in the primary checkout (the `copy` files, `env_file`, `.env.example`, `.env.sample`, `.env.development`) and uses them as base ports. The main checkout keeps the base ports. Each worktree gets the lowest free slot N, starting at 1, and its ports are base + `N * port_stride` (default 10).

Ports for shared services (one Postgres, one Redis, ...) are not moved. Hagos knows them by name only: a key that contains `PG`, `POSTGRES`, `DB`, `DATABASE`, `REDIS`, `MYSQL`, `MONGO`, `RABBIT`, `AMQP`, `KAFKA`, `SMTP`, `SFTP`, `SSH`, `ELASTIC` or `MEMCACHE` (any case, anywhere in the name) is left alone. Set `[ports]` to control it exactly.

## Config

`hagos config init` sets up a new repo: Claude studies it read-only (dependencies, dev server, ports, database, settings a second copy needs), drafts a `[repos.<name>]` section with a comment on each choice, Hagos checks that it loads, shows it and asks before writing it to the home config (`--local` writes `<repo>/.hagos.toml` instead, to share with the team; `--yes` skips the question). It takes a few minutes. The old file is kept as `.bak`. If the repo already has config, init first asks whether to improve it (Claude starts from it and keeps what you wrote) or start over. If the home config has `[repos.<name>]` and you run `config init --local`, Hagos offers to copy that section to `<repo>/.hagos.toml` as it is, without Claude. The other way works too: `config init` without `--local` offers to copy `<repo>/.hagos.toml` into the home config. The file you copy from is not changed.

`hagos config` prints the config in use for the current repo (`--repo NAME` for another), merged from all files, and lists the files it came from. `hagos config edit` opens the home config in `$EDITOR`.

Config lives in `~/.config/hagos/config.toml` (top level for all repos, `[repos.<name>]` sections per repo) and `<repo>/.hagos.toml`, which wins. One worktree can have its own options on top (`-c`, below). See [examples/config.toml](examples/config.toml) for all keys and an example repo setup. Keep your own repo setups in the home folder config, not in this repo.

**Options for one worktree.** `-c key=value` sets a config option for the new worktree only, like `git -c`. Repeat it for more:

```sh
hagos -c auto_pr_feedback=false -c auto_review=false -b renovate/foo "Review this branch."
```

The value is TOML: `false`, `2`, `["coderabbitai"]`. A single word needs no quotes (`-c auto_ship=draft`), and `-c env.TENANT=acme` sets one key of a table. Hagos saves them, and they win over the config files, so the watch service (`auto_pr_feedback`, `auto_review`, `auto_merge`, ...) and every command for that worktree follow them. `--ship` and `--no-ship` are saved too, as `auto_ship`. They go when Hagos removes the worktree, and a new worktree Hagos makes starts without old ones. After a `git worktree remove` by hand they stay, and a worktree you make by hand at the same path gets them. To change them, start in the same branch again with another `-c`, or edit the file: it is in `~/.local/state/hagos/worktrees`, and `hagos config` in the worktree lists it. It is not in the worktree itself, as some options are commands that run outside an agent's sandbox, and neither the agent nor the branch may set those. New work you start from inside the worktree does not take them over. They also follow work in the queue (`--detach`) and on another machine (`--on`). `-c` does not go with `--here`, which makes no worktree.

These keys are for the machine or the whole repo, so `-c` refuses them: `plugins`, `machines`, `repos_dirs`, `default_repo`, `new_repos_dir`, `worktree_dir`, `loops`, `proxy_port`, `https_port`, `account`, `default_machine`, `backend`, `env_file`, and `repos` and `path`.

Templates in `prepare`, `setup`, `teardown`, `dev`, `[env]`, `[files]` and `[prompts]`: `{n}`, `{host}` (`eng-123.myapp.local`), `{url}` (`https://eng-123.myapp.local`, or `http://` without `https = true`, or the tailnet address while shared), `{branch}`, `{slug}`, `{repo}`, `{primary}`, `{worktree}`, each port name (`{PORT}`), `{env.NAME}` from the primary checkout's env files, and in prompts `{id}` and `{notes}`.

## Completion

zsh completion comes with `make install` (`~/.local/share/zsh/site-functions/_hagos`); elsewhere run `hagos completion zsh > <dir in $fpath>/_hagos`. Worktree names complete with their repo, status and description, e.g. after `hagos review <Tab>`.

## Doctor

`hagos doctor` checks the setup and prints a fix for each problem: the tools and their versions (Herdr and its server, the agents, gh and its login, fzf, terminal-notifier), that the config loads and its repos exist, the watch service (running, starts at login, runs this build), the proxy and name lookups, the usage proxy when Claude Code uses it, Antigravity's `statusLine` hook when installed, that the newest session logs of each harness still parse (cost and replies; a harness update can change them), HTTPS trust (keychain, Firefox, command line tools), the agent skill, Tailscale and the phone app, shell completion, and inside a repo its origin, ports, dev command and the commands `prepare`/`setup` use. It changes nothing. Handy on a new machine.
