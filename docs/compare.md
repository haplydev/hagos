# Hagos next to Devin, Orca, Conductor, T3 Code and Amp

What the five have that Hagos does not, and what we should take. What we should build from our own use is in [next-ideas.md](next-ideas.md). Written 2026-12-14 from each one's own docs, changelog and README. We did not try them by hand, so a few details may be off. The earlier Devin pass (2026-12-07) gave the [knowledge plan](knowledge-plan.md) and the [roadmap](roadmap.md); this one looks wider.

## The five in short

- **[Devin](https://docs.devin.ai)** (Cognition): agents in cloud VMs, a team web app, paid per ACU. Much more than coding now: Bots that own a goal, Oncall, Code Scans, Devin Review, Devin Desktop (former Windsurf).
- **[Orca](https://github.com/stablyai/orca)** (stablyai, orca.dev): free, MIT desktop app for macOS, Windows and Linux. 30+ CLI agents in worktrees, with editor, browser, diff review, PR tab and mobile app in one window. Ships almost every day. Has a "migrate from Conductor" guide.
- **[Conductor](https://www.conductor.build/docs)** (Melty Labs): Mac app (now Electron) for Claude Code, Codex and a few more in worktrees. Free local app; Cloud, API and team sharing are paid. Said in November it would shut down and join Meta, then took it back a week later.
- **[T3 Code](https://github.com/pingdotgg/t3code)** (pingdotgg): free, MIT. A server where the code is, with desktop, web, iOS and Android as clients. Many providers, any ACP agent.
- **[Amp](https://ampcode.com/manual)** (former Sourcegraph): agent with its own TUI, web, desktop and phone apps (the editor extension was cut in February). Every web thread runs in an **orb**: a cloud machine per thread that clones the repo, runs the setup script and works while your laptop is closed. A done orb sleeps and costs nothing; the next message wakes it with files and running services intact; after 7 idle days the disk is deleted and restored into a new orb when you come back. You see it through a diff pane, a shared tmux, portals (an authed URL for any port, where you can comment on the page) and a Chrome desktop you can take over. `amp sync` mirrors an orb's work into a local checkout. Orbs cost per minute ($0.08 to $2.13 an hour), or run free on your own E2B or Kubernetes. Runners (`amp --no-tui`) put threads in worktrees on your own machine instead. Free with your own Claude or ChatGPT plan; Amp makes its money on orbs.

Orca, Conductor and T3 Code are the same kind of tool as Hagos: local agents, one worktree each. Their big difference is a GUI around the agent. Devin and Amp are cloud services for teams; Amp also runs on your own machines.

## What Hagos has that they mostly do not

- **Own ports, env, DB copy and `https://<task>.<app>.local` per worktree.** None of the three local tools has ports or env per worktree in its config. Conductor works around it with Spotlight (sync the changes into the main checkout).
- **Work that runs without you:** loops with `check` and backoff, the queue with `max_agents`, `autonomy` levels, `plan_gate`, smoke checks after deploy, ripple, digest. Conductor, T3 and Amp have cron or webhook triggers (Conductor only in its cloud), but no autonomy ceiling.
- **Learning from your corrections** (lessons, learned.md). Only Devin has memory like it.
- **Second-agent review with the findings sent back to the author.** Devin Review does this too; the three local tools and Amp have nothing like it (in Amp, a review request to you starts an orb with your saved steps).
- **Your own machines and pools** (Hetzner, Fly, Modal) behind one hub, on your tailnet. Orca has experimental VMs per worktree, T3 has linked machines, Amp has runners and self-hosted orbs.
- **The terminal stays the UI.** Herdr tabs, `hagos next`, all commands with JSON. A plus for us, but it is also why we lack the GUI things below.

## What they have that we do not

The most common first. ✓ = has it, empty = not found in its docs.

| Feature | Devin | Orca | Conductor | T3 | Amp | Hagos today |
|---|---|---|---|---|---|---|
| Pick an element in the app, send it with its HTML, CSS and source to the agent ("Design Mode") | ✓ | ✓ | ✓ | ✓ | ✓ (also on the live site) | ✓ in dev, through the `.local` proxy and `share` |
| Built-in browser per task | ✓ | ✓ | ✓ | ✓ | ✓ | smoke plugin drives Chrome, nothing for you |
| Stacked PRs (merge a stack, rebase when the bottom one merges) | ✓ | ✓ | ✓ | ✓ | | `--base` only |
| Outside agents start and steer work over MCP or an API | ✓ | | ✓ | ✓ | ✓ | CLI and JSON, no MCP |
| Share a live session with others (guest link, multiplayer) | ✓ | | ✓ | ✓ | ✓ | no (one fleet per person on purpose) |
| Agent drives iOS Simulator or Android emulator | ✓ | ✓ | | ✓ | cloud Mac | no (and we won't: the Simulator crashes the Mac) |
| Saved browser logins for the agent | ✓ | ✓ | | ✓ | ✓ | no |
| Multi-agent work that one agent or script runs | ✓ | ✓ | | ✓ (labs) | agent to agent, Spaces | parent agents + `hagos wait` |
| Cloud machine per task that sleeps when done and wakes with its files | ✓ | experimental | ✓ (Cloud) | | ✓ (orbs) | pool machines stay up while a worktree is there |
| Comment on diff lines, send all comments to the agent | | ✓ | ✓ | ✓ | | ✓ in the phone and web app, and from the `hunk` tab (`hagos comments`) |
| Checkpoint before each turn, rewind chat and files | | ✓ | ✓ | ✓ | | no |
| Side chat or fork without stopping the main turn | ✓ | ✓ | | ✓ | handoff only | no |
| HTML replies and MCP Apps shown in the chat | | ✓ | ✓ | ✓ | | Whiteboard plugin |
| Secrets the agent asks for, kept out of the history (1Password, TOTP) | ✓ | | | ✓ | ✓ | no |
| Windows and Linux desktop | | ✓ | | ✓ | ✓ | macOS (Linux only as a machine) |
| Go on by itself when a usage limit resets | | ✓ | ✓ | snooze only | | budget plugin pauses and resumes loops; Claude Code goes on by itself, other agents are not told to |
| One task across several repos (a worktree in each, one branch) | | ✓ | ✓ (beta) | | | `hagos workstream`: a lead agent, and an agent, worktree and PR in each repo |
| Many harnesses (30+, or any ACP agent) | | ✓ | | ✓ | | 4 |
| Hosted internal apps the agent builds | ✓ | | | | ✓ (Boxes) | `hagos share` while the worktree lives |
| Several accounts, switch when one hits its limit | | ✓ | | | | no |
| Todos that block merge, one "ready to merge" view | | | ✓ | | | PR status in the Herdr tab bar |
| Switch model or provider in the middle of a task | | | | ✓ | | no |

Only Devin: Bots that own a goal (with their own memory and triggers), Oncall that triages alerts and writes incident reports, a preflight filter (LLM or script) before a trigger starts work, Code Scans, an autoapprover for PRs, Session Insights, VPC and on-prem.

Only Amp: a meta-agent you can talk to by voice (Puck), Spaces (one shared chat that starts and tracks many threads, and can run recurring work), a call with screen share in every thread (Huddle), wake-ups that bring CI results, webhooks and schedules into the same thread with its history, a ship button that rebases, tests and pushes to main, and Restack (rewrites messy commits into clean ones before ship).

## What we should take, best first

Each one fits what Hagos already has, needs no GUI app, and none was parked before.

1. **Go on after a usage limit.** The `budget` plugin already reads the limits (`hagos usage -o json`), pauses the loops near a limit and resumes them when it resets. Claude Code goes on by itself after the reset while its tab is open (seen in 2.1.345, "set to continue automatically"). What is missing: send "go on" to other agents that stopped on a limit, and hold queue starts until the reset. Build it in `budget` (check if holding the queue needs a change in core), not as a second limit watcher in the watch service.
2. **Pick an element, send it to the agent** ([#274](https://github.com/haplydev/hagos/issues/274)). Built: the `.local` proxy adds a small script to a worktree's app (see [notes on the app](local-names-and-phone.md#notes-on-the-app)). Next: the same script on the live site, as Amp does with `?amp`: a note there starts new work.
3. **Comment on diff lines.** Built: a Diff page in the phone and web app, and `hagos comments` for the ones you write in the `hunk` tab (see [comments on the diff](shipping-and-reviews.md#comments-on-the-diff)).
4. **Checkpoints and rewind.** Before each turn, save the worktree to a private ref (`refs/hagos/checkpoints/<slug>/<turn>`, its own prefix, away from `refs/hagos/wip/` and `refs/hagos/destroyed/`). `hagos rewind <slug> [turn]` puts the files back; the chat stays, the agent is told. The watch service sees an agent go from idle to working, but by polling, so the first edits of a turn can come before it; a Claude Code `UserPromptSubmit` hook would save the ref at the exact moment.
5. **MCP server.** `hagos mcp` wraps start, list, prompt, wait and ship, so Claude, ChatGPT or another agent can run work on the hub. It is the CLI with JSON we have, behind a new door.
6. **Stacked PRs.** `hagos ship --stack`: a child branch from the parent's branch, and `gc` rebases the next one when the bottom PR merges.
7. **One task in several repos.** A worktree in each repo on one branch, one agent, one PR per repo linked to each other. Ripple does the same in steps today; this is for changes that must land together. Built another way: [workstreams](workflow.md#workstreams-one-goal-in-more-repos) have an agent per repo and a lead.
8. **Pool machines that sleep.** Today a pool machine stays up, and costs, while it has a worktree, also when its agent is done and waits for you. Amp's orbs sleep when done and wake on the next message with files and services intact. A pool could get `sleep` and `wake` commands next to `create` and `destroy`: a machine whose agents are all done for `idle` gets `sleep`, and `hagos prompt`, `go` or the phone wakes it. Fly can stop and suspend machines, so it fits there first; a stopped Hetzner server still costs, and a Modal Sandbox can only be snapshotted and started again from it.

Not worth it for us now: a GUI desktop app, Windows, live sharing and multiplayer (see one fleet per person), emulators, Devin's enterprise and incident features. Best-of-N (T3 sends one prompt to several models) stays parked: too many tokens. Amp's Spaces and Huddle are team features, the same answer as live sharing. A voice you can talk to, like Puck, is started: [call Hagos](local-names-and-phone.md#call-hagos).
