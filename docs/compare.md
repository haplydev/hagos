# Hagos next to Devin, Orca, Conductor and T3 Code

What the four have that Hagos does not, and what we should take. Written 2026-12-14 from each one's own docs, changelog and README. We did not try them by hand, so a few details may be off. The earlier Devin pass (2026-12-07) gave the [knowledge plan](knowledge-plan.md) and the [roadmap](roadmap.md); this one looks wider.

## The four in short

- **[Devin](https://docs.devin.ai)** (Cognition): agents in cloud VMs, a team web app, paid per ACU. Much more than coding now: Bots that own a goal, Oncall, Code Scans, Devin Review, Devin Desktop (former Windsurf).
- **[Orca](https://github.com/stablyai/orca)** (stablyai, orca.dev): free, MIT desktop app for macOS, Windows and Linux. 30+ CLI agents in worktrees, with editor, browser, diff review, PR tab and mobile app in one window. Ships almost every day. Has a "migrate from Conductor" guide.
- **[Conductor](https://www.conductor.build/docs)** (Melty Labs): Mac app (now Electron) for Claude Code, Codex and a few more in worktrees. Free local app; Cloud, API and team sharing are paid. Said in November it would shut down and join Meta, then took it back a week later.
- **[T3 Code](https://github.com/pingdotgg/t3code)** (pingdotgg): free, MIT. A server where the code is, with desktop, web, iOS and Android as clients. Many providers, any ACP agent.

Orca, Conductor and T3 Code are the same kind of tool as Hagos: local agents, one worktree each. Their big difference is a GUI around the agent. Devin is a cloud service for teams.

## What Hagos has that they mostly do not

- **Own ports, env, DB copy and `https://<task>.<app>.local` per worktree.** None of the three local tools has ports or env per worktree in its config. Conductor works around it with Spotlight (sync the changes into the main checkout).
- **Work that runs without you:** loops with `check` and backoff, the queue with `max_agents`, `autonomy` levels, `plan_gate`, smoke checks after deploy, ripple, digest. Conductor and T3 have cron or webhook triggers (Conductor only in its cloud), but no autonomy ceiling.
- **Learning from your corrections** (lessons, learned.md). Only Devin has memory like it.
- **Second-agent review with the findings sent back to the author.** Devin Review does this too; the three local tools have nothing like it.
- **Your own machines and pools** (Hetzner, Fly, Modal) behind one hub, on your tailnet. Orca has experimental VMs per worktree, T3 has linked machines.
- **The terminal stays the UI.** Herdr tabs, `hagos next`, all commands with JSON. A plus for us, but it is also why we lack the GUI things below.

## What they have that we do not

The most common first. ✓ = has it, empty = not found in its docs.

| Feature | Devin | Orca | Conductor | T3 | Hagos today |
|---|---|---|---|---|---|
| Pick an element in the app, send it with its HTML, CSS and source to the agent ("Design Mode") | ✓ | ✓ | ✓ | ✓ | no |
| Built-in browser per task | ✓ | ✓ | ✓ | ✓ | smoke plugin drives Chrome, nothing for you |
| Stacked PRs (merge a stack, rebase when the bottom one merges) | ✓ | ✓ | ✓ | ✓ | `--base` only |
| Comment on diff lines, send all comments to the agent | | ✓ | ✓ | ✓ | `hunk` tab, no comments |
| Checkpoint before each turn, rewind chat and files | | ✓ | ✓ | ✓ | no |
| Side chat or fork without stopping the main turn | ✓ | ✓ | | ✓ | no |
| Outside agents start and steer work over MCP or an API | ✓ | | ✓ | ✓ | CLI and JSON, no MCP |
| HTML replies and MCP Apps shown in the chat | | ✓ | ✓ | ✓ | Whiteboard plugin |
| Scripted multi-agent workflows that can resume | ✓ | ✓ | | ✓ (labs) | parent agents + `hagos wait` |
| Share a live session with others (guest link, multiplayer) | ✓ | | ✓ | ✓ | no (one fleet per person on purpose) |
| Agent drives iOS Simulator or Android emulator | ✓ | ✓ | | ✓ | no (and we won't: the Simulator crashes the Mac) |
| Go on by itself when a usage limit resets | | ✓ | ✓ | snooze only | budget plugin pauses and resumes loops; a stopped agent is not told to go on |
| One task across several repos (a worktree in each, one branch) | | ✓ | ✓ (beta) | | no |
| Secrets the agent asks for, kept out of the history (1Password, TOTP) | ✓ | | | ✓ | no |
| Saved browser logins for the agent | ✓ | ✓ | | ✓ | no |
| Windows and Linux desktop | | ✓ | | ✓ | macOS (Linux only as a machine) |
| Many harnesses (30+, or any ACP agent) | | ✓ | | ✓ | 4 |
| Several accounts, switch when one hits its limit | | ✓ | | | no |
| Todos that block merge, one "ready to merge" view | | | ✓ | | PR status in the Herdr tab bar |
| Switch model or provider in the middle of a task | | | | ✓ | no |

Only Devin: Bots that own a goal (with their own memory and triggers), Oncall that triages alerts and writes incident reports, a preflight filter (LLM or script) before a trigger starts work, Code Scans, an autoapprover for PRs, Session Insights, hosted internal apps, VPC and on-prem.

## What we should take, best first

Each one fits what Hagos already has, needs no GUI app, and none was parked before.

1. **Go on after a usage limit.** The `budget` plugin already reads the limits (`hagos usage -o json`), pauses the loops near a limit and resumes them when it resets. What is missing: send "go on" to an agent that stopped on a limit, and hold queue starts until the reset. Build it in `budget` (check if holding the queue needs a change in core), not as a second limit watcher in the watch service.
2. **Pick an element, send it to the agent.** The `.local` proxy already sits in front of every worktree's app. It can add a small script in dev: click an element, write a note, and Hagos sends the agent its HTML, CSS, a screenshot and the URL (`hagos prompt`). Works in any browser and on the phone, through `hagos share`.
3. **Comment on diff lines.** A diff page in the phone and web app, with comments that go to the agent as one prompt, like the PR comments `hagos feedback` already sends. First check if `hunk` can take comments; then it lives in the Herdr tab.
4. **Checkpoints and rewind.** Before each turn, save the worktree to a private ref (`refs/hagos/checkpoints/<slug>/<turn>`, its own prefix, away from `refs/hagos/wip/` and `refs/hagos/destroyed/`). `hagos rewind <slug> [turn]` puts the files back; the chat stays, the agent is told. The watch service sees an agent go from idle to working, but by polling, so the first edits of a turn can come before it; a Claude Code `UserPromptSubmit` hook would save the ref at the exact moment.
5. **MCP server.** `hagos mcp` wraps start, list, prompt, wait and ship, so Claude, ChatGPT or another agent can run work on the hub. It is the CLI with JSON we have, behind a new door.
6. **Stacked PRs.** `hagos ship --stack`: a child branch from the parent's branch, and `gc` rebases the next one when the bottom PR merges.
7. **One task in several repos.** A worktree in each repo on one branch, one agent, one PR per repo linked to each other. Ripple does the same in steps today; this is for changes that must land together.

Not worth it for us now: a GUI desktop app, Windows, live sharing and multiplayer (see one fleet per person), emulators, Devin's enterprise and incident features. Best-of-N (T3 sends one prompt to several models) stays parked: too many tokens.
