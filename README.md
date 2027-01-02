<p align="center">
  <img src="assets/banner.svg" alt="Hagos. You decide what ships. Start a task and check on your coding agents." width="100%">
</p>

<p align="center">
  <img alt="macOS" src="https://img.shields.io/badge/macOS-000000?style=flat-square&logo=apple&logoColor=white">
  <img alt="Go" src="https://img.shields.io/badge/Go-00ADD8?style=flat-square&logo=go&logoColor=white">
  <img alt="agents" src="https://img.shields.io/badge/agents-claude_·_codex_·_pi_·_agy_·_grok-f0883e?style=flat-square">
</p>

<p align="center">
  <a href="#install">Install</a> ·
  <a href="#how-it-works">How it works</a> ·
  <a href="#documentation">Docs</a> ·
  <a href="docs/plugins.md">Plugins</a> ·
  <a href="docs/machines.md">Machines</a> ·
  <a href="docs/configuration.md">Config</a>
</p>

Give Hagos an issue or describe what you want to build. It coordinates your coding agents and lets you answer their questions from your Mac or phone. You choose how far they go on their own, from drafting a plan to merging a pull request.

[Watch the Mac and iPhone demo (24 seconds)](https://github.com/user-attachments/assets/c039fe6c-2ecf-41a2-b8b5-1f70b76ff7ac)

<table>
  <tr>
    <td width="33%">🌳 <b>Separate Git worktrees</b><br>from an issue ID, URL or plain text</td>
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
hagos -H codex ENG-123         # another harness: claude-code (default), codex, pi-coding-agent, antigravity, grok-build
hagos -m anthropic/opus -e high ENG-123  # pick the model (provider/model) and effort
hagos -H pi-coding-agent -m anthropic/opus ENG-123  # pi with a Claude model
hagos -H grok -m xai/grok-5-beta -e high ENG-123  # Grok Build with beta access
hagos --ship ENG-123           # the agent opens a PR when it is done (auto_ship = true for always)
hagos --attach shot.png "fix this layout"  # give the agent a file with the task
hagos --follow-up 399 "the comments are lost"  # go on from finished work: the agent gets what PR #399 did

hagos list                     # running agents (all repos) + this repo's worktrees, -o wide for more
hagos usage                    # local tokens and cost by agent and model, including Grok Build
hagos repos                    # the repos Hagos finds, with agents, worktrees and config of each
hagos go eng-123               # focus it in Herdr (agent name or branch)
hagos next                     # focus the next agent that needs you
hagos ship eng-123             # push and open a PR
hagos gc                       # remove worktrees whose PR merged or closed
hagos destroy eng-123          # stop agent, teardown, remove worktree + branch
hagos archive                  # what removed worktrees did: task, commits, PR, reviews, last reply, your messages
hagos archive search "theme picker"  # find the work that mentions it, with the PR and what was said
hagos archive search --transcripts "theme picker"  # the same in what you and the agents wrote in every session
hagos transcripts              # session logs from Claude, Codex, Pi and Antigravity, kept for good, also from your machines

hagos dev eng-123              # start the dev server, open http://eng-123.myapp.local
hagos review eng-123 --fix     # second agent reviews, author fixes the findings
hagos feedback eng-123         # the agent acts on PR comments and merge conflicts
hagos comments eng-123         # send the agent what you wrote on lines in the diff tab
hagos prompt eng-123 "..." --wait  # send the agent a prompt, wait, print its reply
hagos upload shot.png          # put a screenshot on GitHub, print Markdown for the PR
hagos loop list                # prompts that run on a timer, each run in a new worktree
hagos queue                    # work that waits until the machine has room (max_agents, max_working, max_load)
hagos draft "an idea for later"  # write it down; no agent, no queue, no repo needed
hagos drafts start 3           # start draft #3 when you want (drafts: the list)
hagos todo                     # the steps only you can do, which agents left for you; todo done 3 ticks one off
hagos digest                   # the morning summary of what changed in your repos ([plugins.digest])
hagos ask "where is auth?"     # answer a question across all your repos, from the code and earlier work ([plugins.ask])
hagos "is this still needed?"  # a question: answered without a worktree; d starts work on it
hagos share eng-123            # open its app to your tailnet, with a QR code
hagos phone                    # the phone app: see agents, reply, start new work
hagos phone apns --help        # set up native alerts for iPhone and iPad
hagos phone voice key          # talk with Hagos in a call, from a page of the phone app
hagos https://x.slack.com/archives/...  # a Slack thread, with the Slack plugin (👀 on a post does the same)
hagos plugin whiteboard board eng-123  # the agent explains its change on Whiteboard
hagos watch --install          # notifications + local names, runs at login

hagos machine add dev@vm-1     # set up another machine (a Linux VM)
hagos machine invite           # or let machines join by themselves: hagos node join <hub> <token>
hagos --on vm-1 ENG-123        # start work there; list, go, ship ... work as usual
```

**Inside a worktree, leave out the name.** `hagos ship`, `hagos dev`, `hagos destroy` and the others work on the worktree you are in (see [Picking a worktree](docs/workflow.md#picking-a-worktree)).

## Install

With Homebrew:

```sh
brew install haplydev/tap/hagos   # or hagos-app: the Mac app too (macOS 26), with hagos
hagos setup             # skill, Claude Code mods and Herdr scripts; again after each brew upgrade
hagos watch --install   # once: notifications and local names, at every login
hagos doctor            # checks the rest
```

From the source:

```sh
make install            # builds ~/.local/bin/hagos + plugins and completion, then runs hagos setup
make mac                # optional: the Mac app, in ~/Applications/Hagos.app (needs macOS 26 and Swift: Xcode or the Command Line Tools)
hagos watch --install   # once: notifications and local names, at every login
hagos doctor            # checks the rest
```

Needs macOS, git, [Herdr](https://herdr.dev) and an agent CLI (Claude Code by default); from the source also Go. Optional: `gh` (PRs and GitHub issues), `fzf` (pickers), `hunk` (diff tab), `terminal-notifier` (click a notification to jump to the agent), Codex (reviews), Tailscale (share, phone, fleet), Whiteboard (the whiteboard plugin).

Before `brew uninstall hagos`, run `hagos usage --uninstall && hagos watch --uninstall`: Claude Code reaches the API through the usage proxy. How a release is made: [docs/releasing.md](docs/releasing.md).

**Upgrading from `agentctl`?** `make install` moves its binaries, config, state, LaunchAgents and worktree folders. The old names keep working. See [Migrating from agentctl](docs/configuration.md#migrating-from-agentctl).

## How it works

1. Creates a branch from the task (e.g. `you/eng-123`), based on a fresh `origin/<default branch>` (`--base` for another, `-b` to pick the name).
2. Adds a git worktree in `<repo>/.worktrees/<slug>`, copying files like `.env` from the primary checkout and allocating a free port slot (`HAGOS_SLOT=N`).
3. Runs your `prepare` commands before any shell opens there, then opens the worktree in Herdr with `claude` (or another harness), `shell` (`setup` commands) and `diff` (`hunk`) tabs.
4. You don't have to `cd` into a repo: Hagos resolves the repo from `--repo`, the issue ID, or an interactive picker.

To set up a repo, run `hagos config init` — Claude studies the repo read-only and drafts its config for you. In the web, iPhone or iPad app, open [**⋯ → Config**](docs/configuration.md#edit-settings-in-the-web-app) to change hub defaults or settings for one repo. Under [**Plugins**](docs/plugins.md#manage-plugins-in-the-web-app) you can enable installed plugins such as Renovate and choose which repos it watches.

## Documentation

| Guide | What it covers |
|---|---|
| [Workflow](docs/workflow.md) | Starting work, issue IDs (Linear/Sentry/GitHub), harnesses & models, `list`/`next`/`prompt`/`info`, Herdr integration, parent agents, `fanout`, workstreams, `destroy`, `archive`, `transcripts` |
| [Reviews, PRs and shipping](docs/shipping-and-reviews.md) | Second-agent `review`, self review, auto review, `ship`, `upload`, PR comments & merge conflicts (`feedback`), [failed PR checks](docs/shipping-and-reviews.md#failed-pr-checks) (`auto_fix_checks`), [when a merge breaks main](docs/shipping-and-reviews.md#when-a-merge-breaks-main) (`auto_fix_main`), `auto_merge`, [approve from the phone](docs/shipping-and-reviews.md#approve-from-the-phone), [merge button](docs/shipping-and-reviews.md#merge-button), [steps for you](docs/shipping-and-reviews.md#steps-for-you) (`todo`), `autonomy`, `plan_gate`, `gc` & `auto_gc`, `pull_on_merge` |
| [Local names, HTTPS, sharing & phone](docs/local-names-and-phone.md) | `hagos dev` & `*.local` proxy, trusted local HTTPS CA, notes on the app for the agent, Tailscale `share`, the mobile `phone` app, iOS share sheet & Siri Shortcuts, the Mac app (menu bar and window) |
| [Queue, drafts, loops, watch & usage](docs/loops-and-queue.md) | Concurrency and managing the `queue` from the phone, `drafts` (ideas kept for later), scheduled `loops`, background `watch` service, token/cost/limit `usage` |
| [Plugins](docs/plugins.md) | Plugin architecture and all 14 bundled plugins: `digest`, `ask`, `slack`, `ntfy`, `whiteboard`, `renovate`, `autopilot`, `ripple`, `lessons`, `budget`, `inbox`, `bot`, `sentry`, `smoke` |
| [Deploys](docs/deploys.md) | Deploy webhook (`POST /hooks/deploy`), `hagos hooks token`, `deployed` / `deploy_failed` events |
| [Machines & fleets](docs/machines.md) | Remote Linux VMs (`machine add`), placement, `machine sync`, auto-join (`machine invite`), WIP `resume`, cloud `pools`, Node API, `--tunnel`, `backend = "plain"`, teams |
| [Configuration, ports & setup](docs/configuration.md) | `config init`, config files, per-worktree `-c` options, template placeholders, port auto-detection, tools with mise, zsh completion, `doctor`, `logs`, migrating from `agentctl` |
| [For programs](docs/automation.md) | JSON output (`events`, `list`, `info`, `review`, `archive`, `loop`, `repos`, `plugin`, `queue`) and `--detach` + `--label` |
| [Ladybird in Rex](docs/ladybird.md) | Opening worktree apps inside a Ladybird pane in Rex |
| [Releasing](docs/releasing.md) | Tags, the public release repo and Homebrew tap, signing, `make release-snapshot` |

See [`examples/config.toml`](examples/config.toml) for a full commented configuration reference.

## Development

The `hagos` command is in `cmd/hagos/`, the packages it uses in `internal/`, and the plugins in `plugins/`.

```sh
make test    # run all Go tests
make lint    # the other Go checks: gofmt, build, vet, go fix, gopls
make fmt     # format all Go files
make check   # both, as CI does — run before pushing
```

The [phone app](phone/README.md) uses React and `@devmoods/ui`. Go embeds the built page, so only work on the web UI needs Node and pnpm. A separate CI job rebuilds the page and checks it against the committed file.
