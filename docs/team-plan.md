# Plan: evolving Hagos for teams

Written 2026-12-29. Goal: let a team of 2 to 30+ people use Hagos together on the same repos without giving up what makes Hagos fast and safe for one person.

## Verdict

Keep personal hubs. Add an optional **Team Hub**, and make personal hubs work better together even without one.

- **Keep:** your Mac (or personal Linux hub) stays single-owner. Your tokens, Keychain, Herdr tabs, `.local` dev servers, personal Claude/Codex seats, and local speed do not change. No hosted SaaS control plane, no password database, and no central server required to start using Hagos.
- **Add:** two layers that teams adopt as they grow:
  1. **Zero-server team workflows** for personal hubs (shared team config, collision warnings, branch handoffs, teammate notes on `hagos share` previews, and reviewing a teammate's PR).
  2. **A Team Hub** — a headless Linux machine on the team's tailnet that runs 24/7 team automation under a GitHub App (`acme-hagos[bot]`), manages shared isolated worker pools and budgets, serves a multi-user web/iOS app via `Tailscale-User-Login`, and aggregates team knowledge (`lessons`, `ask`, `digest`, `stats`) and peer presence.

Why this shape instead of the two extremes:

| Shape | What works | Where it breaks |
|---|---|---|
| **Personal hubs only** (today) | Zero ops, strong isolation (nobody touches anyone else's Mac or tokens), fast local dev | Duplicate plugins/loops, automation stops when a laptop sleeps, PRs open under one engineer's account, knowledge and `todo`s stay trapped on one laptop, per-person Tailscale ACL/OAuth tax for pools |
| **Central multi-tenant server only** | One view, one pool, one budget | Loses Herdr tabs, local `.local` apps with DB copies, offline/laptop speed, and personal subscriptions; forces heavy multi-tenant auth and infra from day one |
| **Personal hubs + optional Team Hub** (this plan) | Keeps everything personal Hagos does well; moves only *team-owned* work, automation, pools, and knowledge to one shared hub; reuses the iOS app's multi-hub switcher, `fleet` pools, `--tunnel`, and `Tailscale-User-Login` | Two places where work can live (mitigated by federated presence, handoff, and the multi-hub switcher) |

## Today

What Hagos already has that a team can use, and where it stops:

- **Shared repo setup.** `<repo>/hagos.toml` can be committed to git: `prepare`, `setup`, `teardown`, `dev`, `[ports]`, `copy`, `[env]`, `[files]`, suggested `[loops.*]`, lower-only `autonomy`, and stricter-only `plan_gate` ([Configuration](configuration.md)). Sensitive keys (`merge_checks`, `merge_command`, `[plugins]`, `[pools]`) are refused in `hagos.toml` because an agent on a branch can edit it.
- **One fleet per person.** [Machines: In a team](machines.md#in-a-team) lets each engineer run their own fleet on a shared tailnet with per-person tags (`tag:agent-alice`), per-person Tailscale OAuth clients, and `HAGOS_OWNER=alice` labels. It gives no team view, no shared pool or spend cap, and requires manual Tailscale policy edits per person.
- **Single-owner hub assumptions in code.**
  - `Guard` in `internal/phone/server.go` allows only `Tailscale-User-Login == rm.OwnerLogin()`.
  - `picks()` in `internal/proxy/pick.go` shows the element picker on a `hagos share` preview only to the hub owner, and forwards the request's cookies to the host's headless Chrome for screenshots.
  - `someoneElses()` in `cmd/hagos/ship.go` lets agents push only to the hub's `gh` login and bots (`author.IsBot`).
  - `state.db` tables (`queue`, `drafts`, `workstreams`, `todos`) and state files (`seen-replies.json`, `apns.json`, `web-push.json`, `archive/`, `transcripts/`) have no `owner` field.
  - Every background plugin (`inbox`, `bot`, `slack`, `renovate`, `ripple`, `lessons`, `sentry`, `smoke`, `digest`) warns to run on one machine only, or each machine starts duplicate work.
  - `hagos phone apns` stores the app's `.p8` Apple signing key on the hub ([iOS plan](ios-app-plan.md)): works for hubs owned by the team that signs the iOS app, not for external teams using the App Store build.
- **Building blocks already in place.**
  - The iOS app (`ios/`) already switches between multiple independent hubs (`GET /api/hub`, separate `WKWebsiteDataStore` per hub).
  - Headless Linux hubs and ephemeral cloud pools already work (`backend = "plain"`, `hagos node join --tunnel`, Hetzner/Fly/Modal pools, `refs/hagos/wip/` + `hagos resume`).
  - Layered config (`hub.toml` under `config.toml`, unknown-key skipping for older builds) already exists in `internal/config/`.
  - `hagos-bot` already plans a GitHub App ([bot-plan.md](bot-plan.md) steps 5–7) that opens PRs as a bot.

## The shape

```
                    Tailscale tailnet (or reverse proxy, later)
   ┌──────────────────────────┐             ┌──────────────────────────┐
   │ Alice's Mac (personal)   │             │ Bob's Mac (personal)     │
   │  Herdr, .local apps      │             │  Herdr, .local apps      │
   │  personal Claude/gh      │             │  personal Claude/gh      │
   │  team.toml (pulled)      │             │  team.toml (pulled)      │
   └────────────┬─────────────┘             └─────────────┬────────────┘
                │ optional: presence + sanitized lessons  │
                │           + hagos handoff (via git)     │
                ▼                                         ▼
   ┌────────────────────────────────────────────────────────────────────────┐
   │ Team Hub (Linux VM, coordinator only: [machines.local] agents = false) │
   │  - Multi-user phone/web app (Tailscale-User-Login + session → role)    │
   │  - Team plugins: bot (GitHub App), slack, sentry, renovate,            │
   │    ripple, smoke, lessons, ask, digest (claude isolated off watch)     │
   │  - Fair queue + team USD budget + per-user notification routing        │
   │  - Presence table (personal hubs + team hub)                           │
   └──────────────────────────────────┬─────────────────────────────────────┘
                                   │ per-task scoped tokens (1h GH App
                                   │ token for one repo + task budget)
                                   ▼
                     ┌───────────────────────────┐
                     │ Isolated pool workers     │
                     │ (1 task per VM/container) │
                     └───────────────────────────┘
```

Every engineer's iOS app (and browser) connects to two hubs: their own Mac (for interactive local work) and the Team Hub (for team automation, shared pools, team workstreams, and the team view). Nothing forces a teammate to run a personal hub: a PM, designer, or engineer on Linux can use the Team Hub alone from a browser or the iOS app.

## Security rules

Multi-user Hagos changes the threat model. These rules hold across every phase below:

1. **Personal hubs stay single-owner.** A teammate never gets prompt, shell, merge, or destroy access to someone else's Mac. The only cross-person interaction on a personal hub is an explicitly opted-in `hagos share --allow-notes` preview, where teammate notes are treated as untrusted text and held for owner approval by default.
2. **The Team Hub coordinates; it runs no untrusted agents or PR code locally.** On a personal Mac, agents already run as your Unix user. On a Team Hub, running agents (or repo shell hooks like `merge_command`, loop `check`, and `smoke`'s optional `command`) under the same user as `watch` would let untrusted code read the GitHub App private key, APNs key, `state.db`, and other users' tokens. Note that `max_agents = 0` means **no limit** (`internal/config/machine.go`), and limits are skipped by `--on local` and `--now`. Add a hard switch `[machines.local] agents = false` — shipped in **Phase 1**, before the GitHub App key is placed on the box, and required whenever `[team]` is set — that **every** start path refuses, including `--on local`, `--now`, `--here`, queue placement, loops, variants, and workstream starts (never just a `doctor` warning). Features that run code locally on the hub today (pool-backed loops and their `check` commands, workstream leads, `--merge-after` pieces, `variants`, `merge_command`, `smoke`'s optional `command`, and plugins that invoke `claude`) must be isolated off the `watch` user or kept disabled on a coordinator-only hub until moved to workers (see Phases 1 and 3).
3. **Device identity is not human approval.** `Tailscale-User-Login` identifies who owns the **device**, not that a person made the request. Agents on Alice's Mac run as Alice's Unix user on her Tailscale node, so any prompt-injected agent can `curl` the Team Hub and `tailscale serve` will add `Tailscale-User-Login: alice@acme.com` (and the path key). On a personal hub that blast radius stays on Alice's Mac; on a Team Hub an admin's agent could prompt or merge other people's work or edit config and pools. Note also that a browser `HttpOnly` cookie only hides the cookie from page JavaScript — a process running as Alice's Unix user can still read browser profiles on disk (e.g. Firefox's `cookies.sqlite`) or drive her browser. Therefore:
   - **All web/iOS routes require a session; sensitive actions require user verification.** Require a short-lived browser session cookie / iOS Keychain token paired with `Tailscale-User-Login` on **every** Team Hub web route — including read endpoints (`GET /api/agents/{pane}/messages`, `/screen`, `/diff`, `/media`) so an agent on a teammate's device cannot silently read other people's chats or diffs. Starting or renewing a session itself requires a passkey (WebAuthn) check with user verification; the hub never issues a session from `Tailscale-User-Login` alone, since an agent could then obtain one with `curl`. On iOS (`ios/Hagos/HubPage.swift`), `WKWebView` passkeys require Associated Domains that an App Store build cannot list for every team's `*.ts.net` host, so run the passkey sign-in through `ASWebAuthenticationSession` (which hands a one-time code back to the app to exchange for its Keychain token) and verify it on a real iPhone before Phase 2 depends on it. The first admin's one-time passkey registration code is generated in a terminal on the hub (`hagos team invite-passkey <login>`); generating codes for other users later requires a fresh admin passkey check, and adding another passkey requires verifying an existing one. High-impact actions (merging a PR, prompting or taking over another member's agent, editing hub/repo config, changing pools or `[team.users]`) require a fresh **passkey check with user verification** (or a very short-lived confirmed session on iOS with Face ID / Touch ID).
   - **Personal-hub federation uses a narrow token:** `watch` and CLI commands on Alice's Mac authenticate with a dedicated scoped bearer token limited to Alice's allowed `repos`: writing Alice's own presence, submitting sanitized lessons, and reading the team presence table, `GET /api/team/lessons/notes`, and team `ask` — never reading agent chats/screens/diffs, prompting agents, merging PRs, editing config, or touching pools.
4. **One task per shared worker.** On a personal pool, `max_agents = 2` on one VM is fine because all work is yours. On a Team Hub pool, agents have sudo and read the whole VM, so two users or two repos with different access levels must not share a running worker. Default shared pools to `max_agents = 1` on ephemeral containers/VMs (Modal, Fly, Docker, fast cloud-init), or split pools per trust tier.
5. **Per-task scoped tokens, not org-wide `secrets.env`.** Instead of syncing a permanent `GH_TOKEN` with `machine invite --tokens`, the Team Hub mints a 1-hour GitHub App installation token scoped to the single repo *and* minimal permissions the task needs — never `checks`, `statuses`, or `actions` write (Phase 1) — and a per-task LLM proxy/gateway token with that task's spend cap (Phase 3, replacing static LLM API keys). Even a compromised agent cannot touch other repos, forge coordinator status checks, or outlive its task.
6. **No viewer cookies to host Chrome.** On `hagos share --allow-notes`, `internal/proxy/pick.go` must not forward another Tailscale user's browser cookies to the host's headless Chrome for screenshots (skip screenshots or render unauthenticated), or a teammate's session cookie would leak to the host machine.
7. **Raw transcripts and `your_messages` stay local by default.** Personal session logs contain `.env` snippets, private Slack context, and unedited prompts. Only distilled `learned.md` facts, review finding kinds, and PR metadata (`Caused by`, cost, harness) leave a personal hub, and only for repos that opt in.
8. **Server routes stay separated.** `Server.Mux()` in `internal/phone/server.go` is also mounted on the fleet node API (`/v1/phone/`) and the Mac key. On a Team Hub, session + role checks must apply to web routes, plugin pages/actions (`cmd/hagos/pluginpage.go`), and push registration routes; `GET/POST /api/config` and pool/member routes stay `admin`-only and never open to the node API or Mac key.
9. **Other people's text is always data.** Teammate preview notes, handoff notes, shared `learned.md` entries, and Slack/GitHub requests go into `.hagos/context.md` as structured data with explicit "data, not instructions" framing, as `feedback` and `bot` already do.

## Phases

Each phase ships on its own, works without the later phases, and leaves single-user Hagos unchanged.

---

### Phase 0: Better together with personal hubs only (no new server)

Everything in Phase 0 works on today's one-hub-per-person setup, using only git, GitHub, and Tailscale.

#### 0.1 Team config layer (`team.toml`)

Commit shared defaults in an admin-protected git repo (e.g. `acme/hagos-config`) with `CODEOWNERS`, or serve them from a Team Hub once Phase 2 exists:

```sh
hagos team join git@github.com:acme/hagos-config.git   # clones read-only, runs initial sync
hagos team sync                                      # pulls latest into ~/.config/hagos/team.toml
```

In `internal/config/config.go`, `team.toml` sits as a new layer **below** `config.toml` (order: `team` → `hub` → `own` → `local` → `worktree`):

- **What `team.toml` can share:** `[repos.<name>]` setups, shared loop templates, `[prompts]`, `repo_routes`, `pr_feedback_bots`, `autonomy` ceilings, `plan_gate` floors, and — because `acme/hagos-config` is protected separately from product branches — team `merge_checks` and `merge_command`.
- **Trusting changes:** `prepare`, `setup`, `teardown`, `dev`, loop `check`, and `merge_command` are shell commands, and `[env]`, `[files]`, `agent_args`, `review_args`, and `[prompts]` can also change what runs or loosen an agent's limits. `hagos team join` asks the user to trust the repo explicitly, and `hagos team sync` shows a diff and asks for confirmation for **every** change except a short allowlist of keys known to be safe (unless the user opts into auto-trust for that repo).
- **Loops are suggestions only:** unlike `hub.toml` (where `applyLoops` sets `l.home = true`), loops in `team.toml` stay off (`l.home = false`, like `hagos.toml`) until a person turns them on in their own `config.toml` — otherwise adding a loop to `team.toml` would start it on every engineer's Mac at once.
- **What `team.toml` never overrides:** personal `[plugins]`, `[pools]`, `[machines]`, `api_listen`, `phone_dir`, or personal harness/model/notification preferences in `config.toml`.
- **Real ceilings, checked after all layers load.** Today `setAutonomy` and `setPlanGate` only restrict the `local` and `worktree` layers (`internal/config/`), so a later `config.toml` would otherwise override `team.toml`. Enforce `team.toml` ceilings after all layers merge: personal `config.toml` can lower `autonomy`, tighten `plan_gate`, or *add* extra `merge_checks`, but cannot raise `autonomy`, loosen `plan_gate`, or drop the team's `merge_checks` / `merge_command`. `hagos config` and `hagos doctor` report any personal setting capped by `team.toml`.
- **Older Hagos versions:** reuse `hub.toml`'s unknown-key skipping so adding a new key to `acme/hagos-config` warns on older installs instead of breaking every engineer's CLI.

#### 0.2 Collision warnings before starting work

Before `hagos` creates a worktree for an issue (`#142`, `ENG-123`, Sentry ID):

- Check GitHub (one fast query, skipped with `--no-check` or offline): is the issue already assigned to someone else, does an open PR already reference it (`Fixes #142`), or is there an active `refs/hagos/handoff/` or `refs/hagos/wip/` ref for it?
- If yes, print who owns it and the link, and ask to confirm (`--force` to skip in non-interactive runs).

#### 0.3 Teammate handoff (`hagos handoff` / `hagos take`)

Generalize `refs/hagos/wip/<machine>/<branch>` ([Work outlives the machine](machines.md#work-outlives-the-machine)) from machine recovery to teammate handoff:

```sh
hagos handoff eng-123 --note "API works, pagination edge case left in list.go"
# pushes refs/hagos/handoff/<github-login>/<branch> (private GitHub repos only by default)

hagos take                          # lists open handoffs on origin for this repo
hagos take alice/eng-123            # creates worktree, restores commits + uncommitted edits + note
```

- Packs commits, uncommitted changes (separate index, worktree untouched), task prompt, `.hagos/plan.md`, `.hagos/review.md`, and the handoff note. Never packs `.hagos/context.md` (private messages) or `.env` files.
- Refuses public repos unless `--public` is passed and confirmed (same safety check as `wip` refs, checking resolved `pushurl`s).
- **Atomic claim on `hagos take`:** fetch the handoff commit locally first, then claim it on origin by deleting `refs/hagos/handoff/<user>/<branch>` with `git push --force-with-lease=refs/hagos/handoff/<user>/<branch>:<expected-oid>` *before* creating the worktree. If two people run `take` at once, only one lease succeeds; if local worktree setup fails after winning the claim, restore the ref (or print the exact recovery command). `take` starts the agent with Alice's note framed as data.
- **Cleanup when nobody takes it:** `hagos handoff cancel <branch>` removes the ref by hand; `hagos gc` removes handoff refs whose PR merged or closed; and `hagos gc` on the sender's machine prunes their own handoff refs older than a configurable expiry (default 14 days), after a notification, so uncommitted files and task text do not stay on origin indefinitely (and when someone leaves, `hagos team offboard` lists and removes or reassigns their remaining handoff refs). A missing branch is not a reason to remove the ref: a branch that was never shipped is not on origin, and destroying the sender's worktree after a handoff is normal.
- **PR ownership:** if the branch already has an open PR authored by `alice`, `take` warns that `someoneElses()` in `cmd/hagos/ship.go` will block automatic pushes to Alice's PR. When run by a person at a terminal (`attended()` in `cmd/hagos/ship.go`, since an agent's Herdr tab also has a TTY), `take` can ask the person to confirm taking over pushes to that single PR and record the approval in Hagos's own state (`state.db`, bound to that worktree and PR number — never a `-c` option or `.hagos/` file). Like `autonomy`, this is a guard against accidental agent pushes rather than a sandbox wall on a personal Mac where agents run as the same Unix user. Alternatively, ship a new PR or push as the team bot (Phase 1).

#### 0.4 Teammate notes on `hagos share` previews (and `variants`)

Today `hagos share eng-123` lets teammates on the tailnet view your worktree's app, but `internal/proxy/pick.go` hides the element picker from everyone except the Mac owner.

```sh
hagos share eng-123 --allow-notes                   # any tailnet user who can reach the share
hagos share eng-123 --allow-notes=alice,bob         # only these Tailscale logins
```

- Teammates get the picker button and can select elements, write notes, and submit them.
- Each note records `from: <Tailscale-User-Login>`. No cookies from the teammate's browser are sent to the host's headless Chrome (Rule 6).
- **Held by default:** teammate notes land in `.hagos/picks/pending/` and trigger a notification on the owner's Mac/phone ("Alice left 3 notes on eng-123 — Review & Send"). The owner taps **Send** (or runs `hagos picks send`) to hand them to the agent. This keeps the personal hub single-owner while making design/PM review loops dramatically faster.
- Extend the same flag to `hagos variants` shared pages so a designer can vote and leave notes across 3 side-by-side variants.

#### 0.5 Reviewing a teammate's PR (`hagos review-pr <url>`)

Turn the pattern `hagos-renovate`'s `review_requests` already uses into a first-class command for human teammates:

- `hagos review-pr https://github.com/acme/api/pull/412` creates a read-only review worktree on the PR's branch (refuses forks unless `--fork`), lets you run `hagos dev` to test their app locally on `https://pr-412.api.local`, runs second-agent `hagos review`, and shows the diff in `hunk` or the phone app.
- Comments you write in the diff view can be exported as a pending GitHub PR review (`hagos review-pr --post-draft`) instead of sent to an author agent, and `hagos ship` refuses to push to their branch.

---

### Phase 1: Team identity on GitHub (the Team Bot on a coordinator box)

Decouple team automation from any individual engineer's GitHub account and laptop, while keeping untrusted agents off the box that holds the GitHub App private key. This builds directly on [bot-plan.md](bot-plan.md) steps 5–7.

1. **Coordinator-only guard + basic worker pool first.**
   - Add `[machines.local] agents = false` (Rule 2): every start path refuses to start agents locally — including `--on local`, `--now`, `--here`, queue placement, loops, variants, and workstream starts — refuse local loop `check` commands (`fire` in `internal/loop/check.go`, which runs before a loop queues a start), local `merge_command`, and `smoke`'s optional repo `command` (`runCommand` in `plugins/smoke/world.go`, which runs `sh` in the main checkout with the `watch` environment; `smoke`'s HTTP/Chrome checks stay allowed), and disable `mac-key` on Linux coordinator hubs.
   - Attach an existing Hagos `[pools.*]` pool (`max_agents = 1`, e.g. Hetzner, Fly, Modal, or Docker with `--tunnel`) so every agent started by team plugins runs on a worker VM/container instead of next to the GitHub App private key and `state.db`.
   - Run plugin `claude` subprocesses (`digest`, `autopilot`, `renovate`'s `release_notes`, and later `ask` / `lessons`) inside an isolated worker or under a dedicated unprivileged Unix user/sandbox that has access *only* to the throwaway `git archive` checkout and sanitized input — never the `watch` user's keys or `state.db`.
2. **GitHub App (`acme-hagos[bot]`) as first-class identity.**
   - `hagos connect --own-app` ([connect-plan.md](connect-plan.md#an-app-of-your-own---own-app); manifest flow, private key stored 0600 outside config sync, 1-hour installation tokens scoped per repo). Beyond the permissions in [bot-plan.md](bot-plan.md) ("Whose App"), the Team Hub App also requests **`Checks: read & write`**, **`Commit statuses: read`**, and **`Actions: read`** so the coordinator can post its required independent-review check and workers can read PR check runs, statuses, and private-repo Actions logs. (Only add **`Actions: write`** on the coordinator later if you also add lost-job reporting from workers or coordinator PR tracking for `cmd/hagos/rerunlost.go` — today `rerunLost` only reads local `jobs-not-started.json` populated from local worktrees, which is empty when `agents = false`; workers never get `actions: write`.)
   - No paid org seat, works across org repos the owner installs it on, supports webhooks (via Tailscale Funnel or reverse proxy, with polling fallback) as well as per-repo polling with `ETag`.
3. **Agents ship as the App (`bot-plan.md` step 7), with on-demand per-task GitHub token delivery.**
   - On a repo/hub configured with `github_app`, pool workers need GitHub not only for `hagos ship` and `hagos feedback`, but also before the start (`cloneOn` in `cmd/hagos/route.go`), throughout the task's lifetime (the worker's `watch` pushing `refs/hagos/wip/` every 5 minutes and polling PRs/checks/auto-merge), and during `destroy` (`dropWip` removing `refs/hagos/wip/` on origin). Add a start call (`POST /v1/start` — starting work goes over ssh or the tunnel today; `internal/fleet/api.go` currently has `info`, `list`, `events`, `attach`, `claim`, `join`, and `leave`) plus an on-demand token endpoint used by a git credential helper and `gh` wrapper on the worker: whenever the worker needs a token, it asks the coordinator using its member identity, and the coordinator looks up the worker's assigned repo from its **own** task record (never trusting a repo name from the request), mints a 1-hour installation token restricted to `{repositories: [repo]}` and minimal `permissions` (`contents`/`pull_requests`/`issues` as `autonomy` requires, plus `checks: read`, `statuses: read`, and `actions: read` for `statusCheckRollup`, check annotations, and private-repo job logs — never `checks: write`, `statuses: write`, or `actions: write`), and refuses once the task has ended. The coordinator creates the task record **before** `cloneOn` runs; on normal `destroy` it closes the record only **after** `dropWip` deletes `refs/hagos/wip/` (or the coordinator deletes the wip ref itself before closing). When a worker is lost (forgotten or removed without a clean `destroy`), the coordinator closes that worker's task record immediately (stopping further tokens for the old member identity) while **keeping** `refs/hagos/wip/` on origin so `hagos resume` can open a new task record on a new worker and delete the old ref once the resumed agent runs ([machines.md](machines.md#work-outlives-the-machine)). For `hagos node selftest` (`startTest` in `cmd/hagos/pooltest.go`, which never gets a real task), the coordinator issues a short-lived read-only token (`metadata: read` / `contents: read`) for one configured repo of the pool, and `selftest` checks an App-compatible endpoint instead of `gh api user` (which does not work with installation tokens). This delivery ships in Phase 1 before agents ship as the App: the App's private key never leaves the coordinator, and pool workers get no fixed `GH_TOKEN` in `secrets.env`.
   - Because GitHub marks the App as `author.IsBot == true`:
     - Any engineer on the team can approve the PR (solving GitHub's no-self-approval block).
     - `someoneElses()` in `cmd/hagos/ship.go` already allows agents to push to bot PRs.
     - PR bodies carry clear human attribution (`Requested by @alice`).
     - **Two-person review tradeoff:** because the App is the GitHub PR author rather than `@alice`, a repo requiring 1 approving review would let `@alice` approve and merge her own requested change with no second person involved — weaker than today's branch protection. Moreover, a worker token with `pull_requests: write` lets an agent (or a prompt-injected task) submit a GitHub approval on another person's PR as `acme-hagos[bot]`, which GitHub's plain "1 approval" rule would accept. Default to requesting review from `CODEOWNERS` or a reviewer *other than* the requester, and add `require_independent_review = true`: a coordinator-posted required check that passes **only** with an undismissed approval on the PR's **current head commit** (`commit_id`) from a person with **write access** to the repo who is **none** of: the PR author, the requester, anyone who has pushed to the PR's branch (tracked from GitHub's push data such as `push`/`synchronize` events and GitHub's repository activity API, not git commit author headers — failing closed if the coordinator cannot verify who pushed every commit on the PR; verify the activity API's pusher field, history length, and App permission before building this check, since `hagos ship` and humans push before opening a PR, making it the main source for pre-PR pushes rather than only a fallback), anyone recorded in the coordinator's own `state.db` (never read from the editable PR body) as having started, owned, taken over, or prompted a task that pushed to that PR (counting prompts through Hagos — web/iOS, CLI, Slack — and `@hagos` mentions, not ordinary GitHub PR review comments handed over by `hagos feedback`, so a reviewer who asks for a fix can still approve once addressed), or `acme-hagos[bot]` itself. (Tracking both GitHub pushers and task contributors per PR in `state.db` closes both the Phase 2 **Take over** loophole and the case where a teammate pushes a commit and a later App push — e.g. a merge-conflict resolution — resets GitHub's last pusher.) Because an agent with `contents: write` can also call GitHub's merge API directly, `require_independent_review` is only a real wall when enforced by GitHub itself: the coordinator posts the check on **every PR** targeting the protected branch (not only Hagos PRs, so other PRs do not wait forever), branch protection enables **"Require approval of the most recent reviewable push"** as a second layer, pins the check's **expected source to the App** (so no other app or Actions job can satisfy the name), and keeps the App **off** the branch-protection bypass list (while worker tokens lack `checks`/`statuses` write and cannot forge it).
4. **Team Slack plugin mode.**
   - Today `plugins/slack` uses one person's user token and only watches that person's reactions.
   - Add workspace bot mode (`bot_token` + `allow` / channel list): anyone in `#team-checkout` can react 👀 or mention `@hagos` to start work on the Team Hub, and the thread reply tags who requested it.
5. **Move event-driven team plugins onto the coordinator box.**
   - Run `bot`, `slack`, `inbox`, `sentry`, `renovate`, `ripple`, `smoke`, and `digest` on that single Linux coordinator, dispatching agent work to its pool and using a team LLM API key/budget.
   - Keep personal laptops free of team plugins so nothing double-starts, nothing stops when a laptop sleeps, and nobody's personal Claude/Codex plan limits get drained by shared automation. (Team `[loops.*]` wait for Phase 3: although `Def.Machine()` in `internal/loop/loop.go` can already route loops to a permanent worker, that worker's own `watch` runs `check` and starts the agent locally without calling the coordinator's `POST /v1/start`, so it would lack per-task GitHub tokens and Rule 4's single-task isolation.)

---

### Phase 2: The Team Hub (multi-user web/iOS app, routing, and fair limits)

Turn the headless Linux machine from Phase 1 into a multi-user **Team Hub** that teammates open in a browser or add in the iOS app (`Hubs → Add`).

#### 2.1 `[team]` config and roles

```toml
[team]
name = "acme"
default_role = ""                   # empty = deny unlisted Tailscale users (fail closed)

[team.users."alice@acme.com"]
github = "alice"
slack  = "U01ALICE"
role   = "admin"

[team.users."bob@acme.com"]
github = "bob"
slack  = "U02BOB"
role   = "member"
repos  = ["api", "web"]             # optional; omitted = all repos on this hub

[team.users."clara@acme.com"]
github = "clara"
role   = "reviewer"
```

- **Session + user verification + role auth:** `[team]` requires `[machines.local] agents = false` (Phase 1). `Tailscale-User-Login` maps to the user's `[team.users]` entry, paired with a passkey-issued short-lived browser/app session on **all** web routes (reads and writes; never issued from `Tailscale-User-Login` alone) and fresh passkey user verification for high-impact actions (Rule 3) so agents on a teammate's Mac cannot read other people's chats or act as an admin.
- **Backward compatible:** if `[team]` is absent, `Guard` in `internal/phone/server.go` keeps its exact single-owner check (`login == rm.OwnerLogin()`).
- **Roles:**

| Action | `admin` | `member` | `reviewer` |
|---|---|---|---|
| View agents, diffs, PRs, shared previews, `digest`, `ask` (in allowed `repos`) | Yes | Yes | Yes |
| Start work, drafts, `fanout` (and loops, workstreams, `variants` once Phase 3 moves them off `local`) | Yes | Yes | Drafts only (members promote to work) |
| Prompt, approve plan, merge, destroy **own** or **unowned team** agents | Yes | Yes | No |
| Prompt, merge, destroy **another member's** agent | Yes | Only after **Take over** (or co-owner) | No |
| Tick off team `todos` (`--before-merge` / `--after-merge`) | Yes | Yes (records `done_by`) | No |
| Edit hub/repo config and plugins (`/api/config`, `/api/config/plugins` and its subpaths), loops, pools, invites | Yes | No | No |
| View team spend/usage across all users | Yes | Own + repo totals | No |

- **Repo scoping:** every `GET /api/state`, `/api/issues`, `/api/merged`, `/api/diff`, `/api/workstreams`, and plugin page action filters by the caller's allowed `repos` (and checks the caller's role before invoking any plugin action).
- **Phone/web UI additions:**
  - Filter tabs at the top of the list: **Mine**, **Team**, **Needs you**, **Loops**.
  - Each row shows an owner chip (`alice`, `bob`, or `bot` for unattended loops/plugins).
  - Opening another member's agent opens in read-only mode with a **Take over** button (which checks the expected previous `owner` to avoid races, notifies the previous owner, and logs the handoff in `events`).

#### 2.2 Ownership in `state.db` and state files

Additive SQLite migrations only (following [storage.md](storage.md) rules so older binaries still open `state.db`):

- Add nullable `owner` (Tailscale login, `""` for team automation) to `queue`, `drafts` (plus `shared` bool; private by default), `workstreams`, and `todos` (plus `assigned_to`, `done_by`, `done_at`).
- Store `owner` in each worktree's metadata (`~/.local/state/hagos/worktrees/*.toml` and `events`).
- **Per-user `seen-replies`:** key `seen-replies.json` by `(terminal, owner)` on a Team Hub, and let `auto_gc` count a reply as seen only when the worktree's `owner` read it (never when a curious teammate clicked in).
- **Multi-user push registrations (`apns.json` / `web-push.json`):** associate each device registration with the `Tailscale-User-Login` that registered it. Users can list, pause, and remove only their own registrations. To preserve the downgrade rule in [storage.md](storage.md) (older binaries skip `apns.json` device entries with unknown fields), store the `id → owner` mapping in a separate file (`apns-owners.json`, 0600) or bump only when `[team]` is active and omit the field when empty.

#### 2.3 Per-user notification routing & blind APNs relay

- `blocked`, `plan ready`, `done`, and `failed` alerts route **only to the task's `owner`** (mapped from the starter's Tailscale login, or via `[team.users]` from the GitHub/Slack requester for `bot`/`slack`/`inbox` starts).
- Unowned automation alerts (`sentry`, `renovate`, `smoke`, stalled `auto_merge`, `budget` warnings) route to the repo's configured `maintainers` list (or a team Slack channel via `plugins/slack` / `ntfy`).
- **Blind APNs relay (for App Store iOS users):** as outlined in [ios-app-plan.md](ios-app-plan.md), the Team Hub keeps encrypting every alert end-to-end with the phone's 32-byte AES-256-GCM key (`hagos:1:<id>`), and forwards the sealed envelope to a minimal stateless relay that holds the App Store `.p8` key and talks to Apple. The relay never sees alert text, repo names, or team membership; companies signing their own TestFlight build can keep using direct `hagos phone apns` without a relay.

#### 2.4 Fair queue and team USD budgets

- **Fair scheduling:** when `queue` has items waiting from multiple users (or a 15-repo `fanout` / loop burst alongside an interactive bug fix), pick interactive user starts before background loops, and round-robin across `owner`s so one person cannot starve the team.
- **Real USD budget caps:** extend `hagos usage` and `plugins/budget` from single-seat plan percentages to team API spend:
  - Attribute token/USD cost on `done` / `destroyed` events to `(owner, repo, source)` (interactive vs `loop=` vs `plugin=`).
  - Enforce configurable caps in `[team.budget]`: `daily_usd`, `monthly_usd`, `per_user_daily_usd`, `per_repo_daily_usd`, `max_worktree_usd`.
  - On hitting a soft threshold (e.g. 80%), pause background loops and alert admins; on hitting a hard cap, hold new non-admin starts in the queue with a clear reason (`team daily budget reached ($200/$200); resets 00:00 UTC`).

---

### Phase 3: Hardened team compute & moving hub-only features to workers

With `[machines.local] agents = false`, a basic worker pool, and on-demand per-task GitHub App token delivery (`POST /v1/start` + coordinator token endpoint) already in place from Phase 1, Phase 3 removes static LLM API keys from workers, eliminates the per-person Tailscale ACL/cloud-project maintenance from [Machines: In a team](machines.md#in-a-team), and moves the remaining hub-only features onto workers:

1. **Move all remaining hub-only features off the `watch` user.** Six paths still execute code locally on the hub or lack pool support, and must stay disabled on a coordinator-only Team Hub until moved:
   - **Pool-backed loops and loop `check` commands (`internal/loop/loop.go`, `cmd/hagos/queue.go`):** `Def.Machine()` can already route a loop to a named permanent worker or group, but that worker's own `watch` runs `check` and starts the agent locally without going through the coordinator's `POST /v1/start` task assignment / on-demand token delivery or ephemeral single-task isolation (and queued loop runs currently start only on `local`: "other machines and pools do not matter"). Therefore team `[loops.*]` (and the weekly `lessons` loop) wait for Phase 3: have the coordinator schedule loop `check` commands and queued loop runs onto ephemeral pool workers via `POST /v1/start`, using the coordinator's on-demand repo-scoped GitHub token endpoint and keeping `check` off the coordinator's `watch` user.
   - **Workstream leads ([workflow.md](workflow.md#workstreams-one-goal-in-more-repos)):** currently run in `~/.local/state/hagos/workstreams/` on this machine with read access to local repos. Move leads onto an isolated pool worker (read-only repo clones + a narrow workstream-scoped hub API token that can only manage that one workstream's pieces). Until this lands, workstreams stay off on coordinator-only Team Hubs (run them on personal hubs).
   - **`--merge-after` pieces and `merge_command` ([workflow.md](workflow.md#workstreams-one-goal-in-more-repos), `cmd/hagos/mergecommand.go`):** `--merge-after` pieces currently run only on the hub because only the hub knows the state of the other pieces, and `runMergeCommand` executes PR code (e.g. `Makefile`) through the login shell as `watch` — which `agents = false` alone does not stop. Decouple execution from merge gating: let pool workers run `--merge-after` pieces, keep the dependency decision and `gh pr merge` call on the Team Hub's `watch` (using the GitHub App token), and never run `merge_command` on the Team Hub — run it on a **clean, fresh worker** checked out at the PR's head commit (never on the author agent's worker, where the agent has sudo and could fake the result), or use `merge_checks` only.
   - **`smoke`'s optional `command` (`plugins/smoke/world.go`):** `runCommand` runs repo code (e.g. `npx playwright test smoke`) with `/bin/sh` in the main checkout under the `watch` environment. Keep it refused when `agents = false` in Phase 1 (the other HTTP/Chrome smoke checks can still run) and run `command` on an isolated worker in Phase 3.
   - **`variants` (`cmd/hagos/variants.go`):** each variant is currently queued with `On: "local"` because the side-by-side comparison page, cross-variant `.hagos/plan.md` paths, and picker only work locally. Keep `variants` disabled on coordinator-only Team Hubs until variant worktrees and a proxied comparison page run on workers (engineers can continue running `variants` on personal hubs with `hagos share --allow-notes`).
   - **Plugins that invoke `claude` (`ask`, `digest`, `lessons`, `autopilot`, `renovate`'s `release_notes`):** already isolated off the `watch` user in Phase 1 (unprivileged sandbox or worker with access only to throwaway `git archive` checkouts and sanitized input); extend the same isolation to `ask` and `lessons` when enabled in Phase 4.
2. **One task per ephemeral worker (`max_agents = 1`).**
   - A single pool on the Team Hub (Modal Sandboxes, Fly Machines, Docker/Kubernetes, or Hetzner with fast images) uses one Tailscale tag (`tag:hagos-worker`) allowed to reach only the Team Hub's port 8401 (or `--tunnel` with no inbound ports at all).
   - Pool workers are destroyed right after `gc` / `destroy` (or suspended between turns once pool `sleep`/`wake` from [compare.md](compare.md) lands) and are never shared across two users or two repos of different sensitivity.
   - To keep start latency low with `max_agents = 1`, pair with warm worktree/container pools ([#142](https://github.com/haplydev/hagos/issues/142)).
3. **Per-task LLM token delivery at start time.**
   - Extend Phase 1's `POST /v1/start` to also pass a per-task LLM gateway token (or Team Hub usage-proxy bearer token) capped to `max_worktree_usd` — so workers no longer receive the raw org Anthropic/OpenAI API key in `secrets.env`.
   - If a worker dies or is compromised, revoking the task LLM token stops all further spend immediately, the coordinator stops minting GitHub tokens for that task once it ends, and any already-minted GitHub token expires within an hour.

---

### Phase 4: Shared knowledge & federated presence

Bridge personal hubs and the Team Hub so engineers get the best of both worlds without giving up local machines or privacy.

#### 4.1 Federated presence ("who is working on what")

A personal hub opts in with one line in `~/.config/hagos/config.toml`:

```toml
team_hub = "https://team-hub.acme.ts.net:8400"   # optional; personal hub still works offline
```

- When local worktrees start, open a PR, change status, or are destroyed, the personal hub's `watch` pushes a tiny status record to `POST /api/team/presence` on the Team Hub using the narrow federation bearer token (scoped to Alice's allowed `repos` for presence, `lessons notes`, and team `ask`, never web/chat/admin routes — see Rule 3): `{user, repo, branch, issue, pr, status, updated_at}`. Never prompts, code, diffs, or transcripts.
- Entries expire automatically if a laptop sleeps or goes offline (TTL, e.g. 15 minutes, marked `away` before dropping — never blocking the personal hub if the Team Hub is unreachable).
- **What this unlocks:**
  - `hagos list --team` and the Team Hub's **Team** tab show all active work across both personal hubs and the Team Hub.
  - Collision prevention across the whole team: `hagos-bot`, `hagos-inbox`, `hagos-slack`, and personal `hagos` starts check the Team Hub's presence table before starting duplicate work on the same issue.

#### 4.2 Shared team knowledge (`lessons`, `ask`, `digest`, `stats`)

- **Opt-in sanitized archive sync.** For repos marked `share_lessons = true` (or matching `team.toml`), when a worktree on a personal hub is `destroyed`, the personal hub sends only the non-secret learning payload to the Team Hub: `{repo, pr, branch, learned_lines, review_finding_kinds, caused_by, harness, model, cost_usd}`. Raw transcripts and raw `your_messages` stay on the laptop (personal corrections can be shared only if the user explicitly approves distilled rules).
- **One `lessons` loop per repo.** The Team Hub aggregates findings and `learned.md` from all teammates and all Team Hub agents, opens **one** weekly `CLAUDE.md` / checks PR per repo, and serves `GET /api/team/lessons/notes?repo=<owner/name>` so every engineer's personal `plan_gate` gets Tuesday's discoveries on Wednesday instead of waiting for Monday.
- **Shared `ask` wikis and team `digest`.** The Team Hub maintains one wiki per repo (instead of N laptops burning Haiku tokens to build N copies). Personal `hagos ask` can query the Team Hub first (with fallback to local if offline). The Team Hub posts one morning `digest` (and `hagos stats --team` showing `Caused by` regression rates across loops, models, and autonomy levels) to the Team Hub app and Slack.

#### 4.3 Multi-owner workstreams

Extend [Workstreams](workflow.md#workstreams-one-goal-in-more-repos) on the Team Hub (building on Phase 3 moving leads and `--merge-after` gating off the local agent path) so a cross-repo change (`api`, `web`, `mobile`, `deploy`) can involve multiple engineers:

- Each piece in the lead's plan can have its own `owner` or required approver (defaulting from `CODEOWNERS` or repo maintainers).
- Pieces run under `acme-hagos[bot]` and wait on `--merge-after` dependencies and shared `--before-merge` todos visible to the whole team on the workstream card.

---

### Phase 5 (Later, only when needed): Non-Tailscale networks & compliance

Do not build these until a real team needs them:

- **External identity proxy (OIDC / Cloudflare Access / Pomerium).** For companies that cannot put Tailscale on every laptop: run the Team Hub behind a trusted reverse proxy on loopback (`api_listen`), verifying a trusted proxy identity header (e.g. `Cf-Access-Authenticated-User-Email` or OIDC JWT verified by Hagos against a configured JWKS URL — never trusting a raw header from untrusted peers). Keep `Tailscale-User-Login` as the default.
- **Audit export.** Stream `state.db`'s `events` table (with `owner`, `autonomy`, PR commit SHA, approver, and merge check results) as JSONL for SOC 2 / compliance archives.
- **Personal billing passthrough on Team Hub.** Let a Team Hub route a member's interactive tasks through their own LLM credential/seat if a company prefers per-seat billing over a shared API pool.

## Offboarding (when someone leaves)

Keep offboarding to one place so no access or running work lingers:

1. Remove the person from Tailscale (and `[team.users]` on the Team Hub). Tailscale immediately cuts off web/iOS access and SSH.
2. Run `hagos team offboard <login>` on the Team Hub:
   - Revokes their browser and iOS sessions, passkeys, and their personal hub's federation token.
   - Removes their push registrations (`apns` and `web-push`) so no more alerts go to their phone.
   - Removes their presence entries and private drafts (or hands drafts/todos over with `--reassign <other>`).
   - Lists any open Team Hub worktrees/workstreams they owned, plus any remaining `refs/hagos/handoff/<github-login>/*` refs across team repos, so an admin can reassign (`take over`) or remove them.
3. Because Phase 3 uses per-task scoped tokens on a shared pool rather than per-person Tailscale OAuth clients and static `secrets.env` files, there are no per-person cloud keys or ACL tags to hunt down.

## Edge cases, failure paths, and concurrency

- **Team Hub down or laptop offline:** personal hubs never block on the Team Hub. Presence pushes, `lessons notes` fetches, and `team sync` fail softly with a short timeout and fall back to local state.
- **Two people act at once:**
  - Two people running `hagos take` on the same handoff ref: atomic delete with `--force-with-lease=<ref>:<expected-oid>` on origin before creating the local worktree (only one succeeds; local failure restores the ref).
  - Starting the same issue: `state.db` queue/active check under a transaction on the Team Hub; GitHub check + warning on personal hubs.
  - Clicking **Take over**, **Go** on a workstream, or **Merge** at the same time: optimistic concurrency checking `owner`, plan hash, and PR `headRefOid` (returning 409 and refreshing UI).
  - Running `hagos team sync` while editing `config.toml`: `team.toml` is a separate file, never rewriting `config.toml`, replaced atomically under `LockHome()`.
- **Half-failed starts on a Team Hub pool:** if token minting, pool `create`, or worktree setup fails, the Team Hub revokes the per-task LLM token, cleans up the failed pool machine (existing `boot` / failed-create destroy loop), and returns the queued item or notifies the owner with why.
- **Rollbacks and mixed versions:** personal hubs, fleet workers, and the iOS app upgrade at different times. Additive SQLite migrations, `GET /api/hub` feature flags (e.g. `team-v1`), and unknown-key skipping in `team.toml` keep mixed versions working.

## Not in this plan

- **Live multiplayer terminals** ("Google Docs for shells"). Watching read-only + explicit **Take over** + async comments on diffs and shared previews fits how coding agents actually work, without terminal-input races or shared shell hazards.
- **A hosted SaaS control plane.** Hagos stays a single self-hosted binary on your own tailnet and cloud accounts. The only hosted helper is Connect ([connect-plan.md](connect-plan.md)): it holds the key of the official GitHub App and passes mentions to your hub, and later is the blind encrypted APNs relay for the public App Store iOS app. It is optional, runs no agents and stores no code.
- **Our own user/password login system.** Identity comes from Tailscale and GitHub (or an existing OIDC/IAP proxy in Phase 5).
- **Replacing GitHub branch protection or `CODEOWNERS`.** GitHub remains the source of truth for who can approve and merge; Hagos enforces `autonomy` and coordinates agents inside those rules.
- **Requiring a Team Hub.** A solo developer or a small team using Phase 0 should never have to run a Linux server.

## Open questions

1. **Where to start: Phase 0 or Phase 1?** If the first pain point is "two people on a team want to hand off worktrees, share `hagos.toml` / `merge_checks`, and comment on `hagos share` previews," start with Phase 0. If it is "stop running `renovate`, `sentry`, `bot`, and `digest` on one person's Mac," start with Phase 1 (coordinator box + worker pool + GitHub App).
2. **PR author for interactive Team Hub tasks:** should tasks a member starts on the Team Hub always open PRs as `acme-hagos[bot]` (with `Requested by @alice` and review requested from `CODEOWNERS` or another teammate), or do teams want per-user GitHub OAuth so PRs appear under `alice`? Always using the App avoids storing personal GitHub tokens on the Team Hub, and lets a solo reviewer approve if allowed — but teams that rely on GitHub's 1-approval rule as a two-person gate will want `require_independent_review = true` so the requester's own approval does not count.
3. **Where should `team.toml` live?** A dedicated git repo (`acme/hagos-config`) works in Phase 0 with zero server and gives full PR review / `CODEOWNERS` history on team rules. Later, a Team Hub could also serve `team.toml` over `/v1/team/config` (like `hub.toml` today). Probably keep the git repo as the source of truth and let the Team Hub pull from it too.
4. **When to build the blind APNs relay:** internal/early teams can put their own `.p8` key on their Team Hub with TestFlight, while external teams using the App Store build need the relay for native iOS alerts (Web Push in Safari works without it). Decide before Phase 2 ships externally.
5. **Worker startup latency at `max_agents = 1`:** isolating every Team Hub task on its own worker is clean for security, but a cold cloud-init VM takes ~3 minutes ([fleet-scale-plan.md](fleet-scale-plan.md)). Test container-based pools (Fly/Modal with prebuilt images) and warm worktree pools ([#142](https://github.com/haplydev/hagos/issues/142)) before making `max_agents = 1` a hard default.
