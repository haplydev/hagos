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
   ┌───────────────────────────────────────────────────────────────────┐
   │ Team Hub (Linux VM, coordinator only: max_agents = 0 on local)    │
   │  - Multi-user phone/web app (Tailscale-User-Login → role)         │
   │  - Team plugins: bot (GitHub App), slack, sentry, renovate,       │
   │    ripple, smoke, lessons, ask, digest                            │
   │  - Fair queue + team USD budget + per-user notification routing   │
   │  - Presence table (personal hubs + team hub)                      │
   └───────────────────────────────┬───────────────────────────────────┘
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
2. **The Team Hub coordinates; it runs no untrusted agents locally.** On a personal Mac, agents already run as your Unix user. On a Team Hub, running agents under the same user as `watch` would let an agent read the GitHub App private key, APNs key, `state.db`, and other users' tokens. A Team Hub sets `max_agents = 0` on `local` (enforced or flagged by `hagos doctor` when `[team]` is set) and runs every agent on isolated pool workers.
3. **One task per shared worker.** On a personal pool, `max_agents = 2` on one VM is fine because all work is yours. On a Team Hub pool, agents have sudo and read the whole VM, so two users or two repos with different access levels must not share a running worker. Default shared pools to `max_agents = 1` on ephemeral containers/VMs (Modal, Fly, Docker, fast cloud-init), or split pools per trust tier.
4. **Per-task scoped tokens, not org-wide `secrets.env`.** Instead of syncing a permanent `GH_TOKEN` with `machine invite --tokens`, the Team Hub mints a 1-hour GitHub App installation token scoped to the single repo the task touches (plus a per-task LLM proxy/gateway token with that task's spend cap). Even a compromised agent cannot touch other repos or outlive its task.
5. **No viewer cookies to host Chrome.** On `hagos share --allow-notes`, `internal/proxy/pick.go` must not forward another Tailscale user's browser cookies to the host's headless Chrome for screenshots (skip screenshots or render unauthenticated), or a teammate's session cookie would leak to the host machine.
6. **Raw transcripts and `your_messages` stay local by default.** Personal session logs contain `.env` snippets, private Slack context, and unedited prompts. Only distilled `learned.md` facts, review finding kinds, and PR metadata (`Caused by`, cost, harness) leave a personal hub, and only for repos that opt in.
7. **Server routes stay separated.** `Server.Mux()` in `internal/phone/server.go` is also mounted on the fleet node API (`/v1/phone/`) and the Mac key. On a Team Hub, role checks must apply to web routes, plugin pages/actions (`cmd/hagos/pluginpage.go`), and push registration routes; `GET/POST /api/config` and pool/member routes stay `admin`-only and never open to the node API or Mac key.
8. **Other people's text is always data.** Teammate preview notes, handoff notes, shared `learned.md` entries, and Slack/GitHub requests go into `.hagos/context.md` as structured data with explicit "data, not instructions" framing, as `feedback` and `bot` already do.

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

- **What `team.toml` can share:** `[repos.<name>]` setups, shared loop templates, `[prompts]`, `repo_routes`, `pr_feedback_bots`, `autonomy` ceilings, `plan_gate` floors, and — because `acme/hagos-config` is protected separately from product branches — team `merge_checks` and `merge_command` (after an explicit once-per-repo trust confirmation at `hagos team join`).
- **What `team.toml` never overrides:** personal `[plugins]`, `[pools]`, `[machines]`, `api_listen`, `phone_dir`, or personal harness/model/notification preferences in `config.toml`.
- **Ceilings hold.** Personal `config.toml` can lower `autonomy` or tighten `plan_gate` below `team.toml`, and `hagos config` / `doctor` shows when a personal setting asks for more than the team ceiling (or warns when overridden locally, configurable with `lock_autonomy = true` in `team.toml`).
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
- `hagos take` starts the agent with a note that Alice handed the branch off (with Alice's note framed as data) and deletes the handoff ref only after the new worktree starts cleanly.
- **PR ownership:** if the branch already has an open PR authored by `alice`, `take` warns that `someoneElses()` in `cmd/hagos/ship.go` will block automatic pushes to Alice's PR; either ship a new PR, push as a team bot (Phase 1), or pass `-c allow_pr_author=alice` on explicit handoff.

#### 0.4 Teammate notes on `hagos share` previews (and `variants`)

Today `hagos share eng-123` lets teammates on the tailnet view your worktree's app, but `internal/proxy/pick.go` hides the element picker from everyone except the Mac owner.

```sh
hagos share eng-123 --allow-notes                   # any tailnet user who can reach the share
hagos share eng-123 --allow-notes=alice,bob         # only these Tailscale logins
```

- Teammates get the picker button and can select elements, write notes, and submit them.
- Each note records `from: <Tailscale-User-Login>`. No cookies from the teammate's browser are sent to the host's headless Chrome (Rule 5).
- **Held by default:** teammate notes land in `.hagos/picks/pending/` and trigger a notification on the owner's Mac/phone ("Alice left 3 notes on eng-123 — Review & Send"). The owner taps **Send** (or runs `hagos picks send`) to hand them to the agent. This keeps the personal hub single-owner while making design/PM review loops dramatically faster.
- Extend the same flag to `hagos variants` shared pages so a designer can vote and leave notes across 3 side-by-side variants.

#### 0.5 Reviewing a teammate's PR (`hagos review-pr <url>`)

Turn the pattern `hagos-renovate`'s `review_requests` already uses into a first-class command for human teammates:

- `hagos review-pr https://github.com/acme/api/pull/412` creates a read-only review worktree on the PR's branch (refuses forks unless `--fork`), lets you run `hagos dev` to test their app locally on `https://pr-412.api.local`, runs second-agent `hagos review`, and shows the diff in `hunk` or the phone app.
- Comments you write in the diff view can be exported as a pending GitHub PR review (`hagos review-pr --post-draft`) instead of sent to an author agent, and `hagos ship` refuses to push to their branch.

---

### Phase 1: Team identity on GitHub (the Team Bot)

Decouple team automation from any individual engineer's GitHub account and laptop. This builds directly on [bot-plan.md](bot-plan.md) steps 5–7.

1. **GitHub App (`acme-hagos[bot]`) as first-class identity.**
   - `hagos plugin bot setup --app` (manifest flow, private key stored 0600 outside config sync, 1-hour installation tokens scoped per repo).
   - No paid org seat, works across org repos the owner installs it on, supports webhooks (via Tailscale Funnel or reverse proxy, with polling fallback) as well as per-repo polling with `ETag`.
2. **Agents ship as the App (`bot-plan.md` step 7).**
   - On a repo/hub configured with `github_app`, `hagos ship` and `hagos feedback` push, open PRs, and post replies using the App's installation token.
   - Because GitHub marks the App as `author.IsBot == true`:
     - Any engineer on the team can approve the PR (solving GitHub's no-self-approval block).
     - `someoneElses()` in `cmd/hagos/ship.go` already allows agents to push to bot PRs.
     - PR bodies carry clear human attribution (`Requested by @alice`) and auto-request review from the requester or `CODEOWNERS`.
3. **Team Slack plugin mode.**
   - Today `plugins/slack` uses one person's user token and only watches that person's reactions.
   - Add workspace bot mode (`bot_token` + `allow` / channel list): anyone in `#team-checkout` can react 👀 or mention `@hagos` to start work on the Team Hub, and the thread reply tags who requested it.
4. **Move team-wide background plugins onto one headless Linux box.**
   - Run `bot`, `slack`, `inbox`, `sentry`, `renovate`, `ripple`, `smoke`, `digest`, and team `[loops.*]` on that single Linux machine, using a team LLM API key/budget.
   - Keep personal laptops free of team plugins so nothing double-starts, nothing stops when a laptop sleeps, and nobody's personal Claude/Codex plan limits get drained by nightly loops.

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

- **Backward compatible:** if `[team]` is absent, `Guard` in `internal/phone/server.go` keeps its exact single-owner check (`login == rm.OwnerLogin()`).
- **Roles:**

| Action | `admin` | `member` | `reviewer` |
|---|---|---|---|
| View agents, diffs, PRs, shared previews, `digest`, `ask` (in allowed `repos`) | Yes | Yes | Yes |
| Start work, workstreams, drafts, `fanout`, `variants` | Yes | Yes | Drafts only (members promote to work) |
| Prompt, approve plan, merge, destroy **own** or **unowned team** agents | Yes | Yes | No |
| Prompt, merge, destroy **another member's** agent | Yes | Only after **Take over** (or co-owner) | No |
| Tick off team `todos` (`--before-merge` / `--after-merge`) | Yes | Yes (records `done_by`) | No |
| Edit hub/repo config (`GET/POST /api/config`), loops, pools, invites | Yes | No | No |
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

### Phase 3: Isolated team compute (ephemeral workers & scoped tokens)

Eliminate the per-person Tailscale ACL and cloud-project maintenance from [Machines: In a team](machines.md#in-a-team) for team-hub work, while making shared pools safe for multiple users and repos:

1. **Coordinator-only Team Hub.** When `[team]` is configured, default `machines.local.max_agents = 0` and have `hagos doctor` warn loudly if local agents are enabled alongside `[team]`. Keep `mac-key` disabled on Linux Team Hubs.
2. **One task per ephemeral worker (`max_agents = 1`).**
   - A single pool on the Team Hub (Modal Sandboxes, Fly Machines, Docker/Kubernetes, or Hetzner with fast images) uses one Tailscale tag (`tag:hagos-worker`) allowed to reach only the Team Hub's port 8401 (or `--tunnel` with no inbound ports at all).
   - Pool workers are destroyed right after `gc` / `destroy` (or suspended between turns once pool `sleep`/`wake` from [compare.md](compare.md) lands) and are never shared across two users or two repos of different sensitivity.
   - To keep start latency low with `max_agents = 1`, pair with warm worktree/container pools ([#142](https://github.com/haplydev/hagos/issues/142)).
3. **Per-task token delivery at start time.**
   - Extend `node start` / `POST /v1/start` so the Team Hub passes short-lived, task-scoped credentials in memory/env for that worktree only:
     - A 1-hour GitHub App installation token restricted to `{repositories: [repo]}` (refreshed on `ship`/`feedback` if the task runs longer than an hour).
     - A per-task LLM gateway token (or Team Hub usage-proxy bearer token) capped to `max_worktree_usd` — so the worker never sees the raw org Anthropic/OpenAI API key!
   - If a worker dies or is compromised, revoking the task token stops all further spend immediately, and the GitHub token expires on its own.

---

### Phase 4: Shared knowledge & federated presence

Bridge personal hubs and the Team Hub so engineers get the best of both worlds without giving up local machines or privacy.

#### 4.1 Federated presence ("who is working on what")

A personal hub opts in with one line in `~/.config/hagos/config.toml`:

```toml
team_hub = "https://team-hub.acme.ts.net:8400"   # optional; personal hub still works offline
```

- When local worktrees start, open a PR, change status, or are destroyed, the personal hub's `watch` pushes a tiny status record to `POST /api/team/presence` on the Team Hub (authenticated by `Tailscale-User-Login`): `{user, repo, branch, issue, pr, status, updated_at}`. Never prompts, code, diffs, or transcripts.
- Entries expire automatically if a laptop sleeps or goes offline (TTL, e.g. 15 minutes, marked `away` before dropping — never blocking the personal hub if the Team Hub is unreachable).
- **What this unlocks:**
  - `hagos list --team` and the Team Hub's **Team** tab show all active work across both personal hubs and the Team Hub.
  - Collision prevention across the whole team: `hagos-bot`, `hagos-inbox`, `hagos-slack`, and personal `hagos` starts check the Team Hub's presence table before starting duplicate work on the same issue.

#### 4.2 Shared team knowledge (`lessons`, `ask`, `digest`, `stats`)

- **Opt-in sanitized archive sync.** For repos marked `share_lessons = true` (or matching `team.toml`), when a worktree on a personal hub is `destroyed`, the personal hub sends only the non-secret learning payload to the Team Hub: `{repo, pr, branch, learned_lines, review_finding_kinds, caused_by, harness, model, cost_usd}`. Raw transcripts and raw `your_messages` stay on the laptop (personal corrections can be shared only if the user explicitly approves distilled rules).
- **One `lessons` loop per repo.** The Team Hub aggregates findings and `learned.md` from all teammates and all Team Hub agents, opens **one** weekly `CLAUDE.md` / checks PR per repo, and serves `GET /api/team/lessons/notes?repo=<owner/name>` so every engineer's personal `plan_gate` gets Tuesday's discoveries on Wednesday instead of waiting for Monday.
- **Shared `ask` wikis and team `digest`.** The Team Hub maintains one wiki per repo (instead of N laptops burning Haiku tokens to build N copies). Personal `hagos ask` can query the Team Hub first (with fallback to local if offline). The Team Hub posts one morning `digest` (and `hagos stats --team` showing `Caused by` regression rates across loops, models, and autonomy levels) to the Team Hub app and Slack.

#### 4.3 Multi-owner workstreams

Extend [Workstreams](workflow.md#workstreams-one-goal-in-more-repos) on the Team Hub so a cross-repo change (`api`, `web`, `mobile`, `deploy`) can involve multiple engineers:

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
   - Removes their push registrations (`apns` and `web-push`) so no more alerts go to their phone.
   - Removes their presence entries and private drafts (or hands drafts/todos over with `--reassign <other>`).
   - Lists any open Team Hub worktrees/workstreams they owned so an admin can reassign (`take over`) or destroy them.
3. Because Phase 3 uses per-task scoped tokens on a shared pool rather than per-person Tailscale OAuth clients and static `secrets.env` files, there are no per-person cloud keys or ACL tags to hunt down.

## Edge cases, failure paths, and concurrency

- **Team Hub down or laptop offline:** personal hubs never block on the Team Hub. Presence pushes, `lessons notes` fetches, and `team sync` fail softly with a short timeout and fall back to local state.
- **Two people act at once:**
  - Starting the same issue: `state.db` queue/active check under a transaction on the Team Hub; GitHub check + warning on personal hubs.
  - Clicking **Take over**, **Go** on a workstream, or **Merge** at the same time: optimistic concurrency checking `owner`, plan hash, and PR `headRefOid` (returning 409 and refreshing UI).
  - Running `hagos team sync` while editing `config.toml`: `team.toml` is a separate file, never rewriting `config.toml`, replaced atomically under `LockHome()`.
- **Half-failed starts on a Team Hub pool:** if token minting, pool `create`, or worktree setup fails, the Team Hub revokes the per-task LLM token, cleans up the failed pool machine (existing `boot` / failed-create destroy loop), and returns the queued item or notifies the owner with why.
- **Rollbacks and mixed versions:** personal hubs, fleet workers, and the iOS app upgrade at different times. Additive SQLite migrations, `GET /api/hub` feature flags (e.g. `team-v1`), and unknown-key skipping in `team.toml` keep mixed versions working.

## Not in this plan

- **Live multiplayer terminals** ("Google Docs for shells"). Watching read-only + explicit **Take over** + async comments on diffs and shared previews fits how coding agents actually work, without terminal-input races or shared shell hazards.
- **A hosted SaaS control plane.** Hagos stays a single self-hosted binary on your own tailnet and cloud accounts. The only hosted helper worth considering is the blind encrypted APNs relay for the public App Store iOS app.
- **Our own user/password login system.** Identity comes from Tailscale and GitHub (or an existing OIDC/IAP proxy in Phase 5).
- **Replacing GitHub branch protection or `CODEOWNERS`.** GitHub remains the source of truth for who can approve and merge; Hagos enforces `autonomy` and coordinates agents inside those rules.
- **Requiring a Team Hub.** A solo developer or a small team using Phase 0 should never have to run a Linux server.

## Open questions

1. **Where to start: Phase 0 or Phase 1?** If the first pain point is "two people on a team want to hand off worktrees, share `hagos.toml` / `merge_checks`, and comment on `hagos share` previews," start with Phase 0. If it is "stop running `renovate`, `sentry`, `bot`, and loops on one person's Mac," start with Phase 1 (GitHub App + headless box).
2. **PR author for interactive Team Hub tasks:** should tasks a member starts on the Team Hub always open PRs as `acme-hagos[bot]` (with `Requested by @alice` and auto-review-request to `@alice`), or do teams want per-user GitHub OAuth so PRs appear under `alice`? Always using the App is much simpler, avoids storing personal GitHub tokens on the Team Hub, and lets Alice approve the PR on GitHub.
3. **Where should `team.toml` live?** A dedicated git repo (`acme/hagos-config`) works in Phase 0 with zero server and gives full PR review / `CODEOWNERS` history on team rules. Later, a Team Hub could also serve `team.toml` over `/v1/team/config` (like `hub.toml` today). Probably keep the git repo as the source of truth and let the Team Hub pull from it too.
4. **When to build the blind APNs relay:** internal/early teams can put their own `.p8` key on their Team Hub with TestFlight, while external teams using the App Store build need the relay for native iOS alerts (Web Push in Safari works without it). Decide before Phase 2 ships externally.
5. **Worker startup latency at `max_agents = 1`:** isolating every Team Hub task on its own worker is clean for security, but a cold cloud-init VM takes ~3 minutes ([fleet-scale-plan.md](fleet-scale-plan.md)). Test container-based pools (Fly/Modal with prebuilt images) and warm worktree pools ([#142](https://github.com/haplydev/hagos/issues/142)) before making `max_agents = 1` a hard default.
