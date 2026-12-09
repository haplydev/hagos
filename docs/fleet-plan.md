# Plan: agentctl on a fleet of machines

Goal: start, watch and manage agents on many machines from one place, with the same commands as today. It should just work: no central database, no state to get out of sync, and a machine that drops off the network or goes to sleep never breaks the rest.

**2026-12-08:** this plan is for a few machines you add by hand and keep. For many machines, and machines that live for one task, see [fleet-scale-plan.md](fleet-scale-plan.md): machines join the hub by themselves (`agentctl machine invite`, `agentctl node join`). The rules below still hold, except "the list of machines is `herdr machine list`": a machine that joined has no config section. The hub saves it as a Herdr machine too, so Herdr shows it, but agentctl knows it from its own list of members.

## Status (2026-10-13)

Phases 1–5 are built (branch `hanse/fleet`). How to use it: README, "Machines". What is not done yet:

- Phase 0 spikes ran on real VMs on 2026-12-08: see "Step 0 on a real VM" in [fleet-scale-plan.md](fleet-scale-plan.md).
- Everything under Future improvements. No issues for these: no other machines are in use yet (2026-12-07).

Where the build differs from the plan below:

- **No `node do`.** A hub runs the same command on the machine: `agentctl ship eng-123@vm-1` runs `agentctl ship eng-123` there. Less code, and output and questions work as on the Mac. `node` only has what a hub needs that the CLI has not: `info`, `events`, `put-files`, `put-attach`, `claim`, `put-config`, `secrets`, `setup`, `clone`, `lost-work`, `uninstall`. The snapshot is `agentctl list -o json --all`.
- **No request ID.** For issues, links and `-b`, a retried start finds the branch it made and reuses the worktree. Free-text prompts and taskless runs start a fresh `-2`, `-3`, … branch instead, so retrying one after a partial failure leaves the earlier worktree behind.
- **Accounts.** Tokens are stored per account (`agentctl machine tokens personal`), and a machine gets the tokens of its `account`. A repo with `account = "work"` only goes to machines with that account.
- **Tokens reach agents through the shell**, not the command line: `~/.config/agentctl/secrets.env`, loaded from `~/.bashrc`/`~/.zshrc`. Herdr starts agents in a shell, so all of them get the tokens, and so do you over ssh.
- **The node's watch starts the Herdr server** when it is not running (after a reboot nothing else would). The systemd unit uses `KillMode=process`, so restarting the watch never stops the server and its agents.
- **The hub's config goes to machines as `hub.toml`**, read before the machine's own `config.toml`. Repos are cloned to the same place under home as on the hub, so `[repos.<name>] path` fits there too.
- **Plugins from `hub.toml` are ignored** (push is the ntfy plugin now): only a machine's own `config.toml` turns push on, so a laptop's setting does not make every VM push its own agents too.
- **A herdr machine is in the fleet only with a `[machines.<label>]` section** (`machine add` writes it, `machine remove` takes it out). Machines saved for herdr alone are not asked anything.
- **Second review (2026-10-13)** added:
  - `[machines.<label>]` holds the ssh `target`, so herdr failing hides nothing.
  - The watch reads the config again every minute, so a machine added while it runs is followed.
  - Binary pushes are checked before they replace anything, and never go back to an older build (versions start with the commit time).
  - `hub.toml` is stamped and leaves out the repos a machine does not take.
  - Machines get your git identity and CLAUDE.md, and a name file.
  - Linger is set up before the service.
  - Remote commands run in an interactive shell (tools from `.bashrc`).
  - SSH errors say what to do; new host keys are accepted, changed ones are not.
  - `node events` keeps the last state while herdr is down.
  - Agents stuck at startup on another machine notify.
  - Push only when away from a Mac.
- **Round 3** (checked by me; the reviewer agent ran out of usage credits): `list`/`next` ignore a watch status file older than 3 minutes and show why a machine is down; zsh's no-terminal noise is filtered too; `pushBinary` has its own test (broken build kept out, older build refused, same build skipped).
- **The node knows its name** (`AGENTCTL_MACHINE`) and gets your branch prefix (`AGENTCTL_BRANCH_PREFIX`), so branches are `you/eng-123`, not `dev/eng-123`.
- **A node API next to ssh (#104, 2026-12).** The watch service of a machine serves HTTP on its tailnet address (port 8401) to the hubs that set it up: `node setup` stores the hub's tailnet node ID in `hubs.json`, and `tailscale whois` checks each caller against it. `GET /v1/info`, `/v1/list`, `/v1/events` (the `node events` lines as server-sent events), `POST /v1/attach` (files for new work) and `/v1/phone/...` (the phone app's API). A hub uses it for `FetchInfo`, `FetchRows`, the watch's event stream and attachments, and falls back to ssh when a machine has none or it fails (then ssh for 30 seconds when nothing listened there, else 10 minutes). Commands with a terminal still go over ssh. No protocol bump: an older node just has no API.
- **Phase 6, the phone app across machines:** a hub's phone app lists the agents of every machine its watch reaches (from their node API, pane IDs `pane@machine`), sends their screen, replies, keys and destroy there, and starts work on a machine (`--on`). `--attach` files and phone photos go to the machine before the work starts there.

## Accounts

You log in with a personal Claude account on the MacBook Air and a work account on the MacBook Pro. The Hetzner VMs use the personal account.

```toml
[machines.hanse-air]      # this Mac's own section, by short host name ([machines.local] works too)
account = "personal"

[machines.vm-1]
group = "hetzner"
account = "personal"

[repos.camino]            # a work repo: never on a personal machine
account = "work"
```

- On a laptop you log in to Claude as usual. The `account` there only tells placement which work it takes.
- VMs get tokens: `agentctl machine tokens personal` stores `CLAUDE_CODE_OAUTH_TOKEN` (from `claude setup-token`, run while logged in to the personal account), `GH_TOKEN` and others in the keychain of the Mac you run it on. Each hub that adds or syncs a VM needs them. Run it on the Air.
- A work repo started on the Pro with `default_machine = "hetzner"` is not sent to a personal VM: placement skips machines with another account, and with `--on vm-1` it refuses.

## The fleet we build for

- **MacBook Pro and MacBook Air.** Where you sit. Both sleep when the lid is closed.
- **Any number of Hetzner Ubuntu VMs.** Always on. You create and delete them by hand (for now) and add them to the fleet.
- **Tailscale** connects all of them.

| Machine | Role |
|---|---|
| MacBook Pro / Air | hub when in use (notifications, `*.local` names), node for quick local work |
| Hetzner VMs | nodes, the default place for longer work |
| one small VM | always-on hub: phone app, push notifications |

## Design rules

1. **Every machine is self-sufficient.** Each machine runs its own agentctl, Herdr server and watch service. It owns its worktrees, port slots, auto reviews, destroys and gc. It keeps working when your laptop sleeps.
2. **No central state.** Like today, all state comes from git and Herdr on the machine itself. A hub only asks and combines. Nothing to migrate, back up or repair, and several hubs can run at once.
3. **One way in.** A hub only talks to a machine through `ssh <machine> agentctl node ...`, or the node API that the machine's agentctl serves (the same answers). It never runs git, Herdr or files on a machine directly. Only exception: focusing a pane in your Herdr TUI.
4. **Local is just another machine.** The local machine uses the same node code, run without SSH. The fleet code path then gets used every day, not only when VMs are attached.
5. **Fail loud and fast, never half.** Every remote call has a timeout. A machine that is offline or asleep shows as such. Starting new work is safe to retry. Removing a machine never loses work silently.

## Shape

```
        MacBook Pro / Air                 phone
        (hub: notifications,                │
         *.local names; node)               │
               │                   ┌────────▼────────┐
               │                   │ hub VM: phone   │
               │                   │ app, push       │
               │                   │ notifications   │
               │                   └────────┬────────┘
               └──────── ssh over Tailscale ┤
                                            │  one event stream per machine
                ┌──────────────┬────────────┴─┐
          ┌─────▼────┐   ┌─────▼────┐   ┌─────▼────┐
          │ vm-1     │   │ vm-2     │   │ vm-n     │  each: agentctl watch (node),
          │ node     │   │ node     │   │ node     │  Herdr server, repos, worktrees,
          └──────────┘   └──────────┘   └──────────┘  port slots, auto review, destroy, gc
```

Every machine runs the same binary and the same `agentctl watch`. A machine is a **node** always. It is also a **hub** when it has other machines set up. Hubs keep no state, so the two MacBooks and the hub VM can all be hubs at once.

## Machines and names

- The list of machines is `herdr machine list --json`. Adding a machine to Herdr adds it to the fleet. One list, not two.
- **The name is the Herdr machine label.** By default it is the SSH host or Tailscale name (`vm-1`), shown without `user@`. `--label` picks another. A named Herdr session shows as `vm-1/agents`.
- **Unique within one hub, not globally.** Herdr refuses a label that is taken. Two hubs may call the same VM different names; nodes do not store a name, the hub adds it when it shows agents.
- **The local machine** is named by its short hostname (`hanse-mbp`). `local` always works as an alias.
- agentctl settings for a machine go in the config, keyed by label:

  ```toml
  [machines.vm-1]
  group = "hetzner"     # --on hetzner picks among these
  max_agents = 8        # placement stops here
  repos = ["myapp"]     # repos this machine takes (default: all it has)

  [machines.hanse-air]
  sleeps = true         # picked only when nothing else has room; "asleep" in list
  ```

- `herdr machine rename` changes the label, so a `[machines.<old>]` section stops matching. `doctor` warns about a section that matches no machine. (Profile IDs would survive a rename, but they are opaque and bad to write by hand.)
- Agents are `name@machine` (`eng-123@vm-1`). A bare name works when only one machine has it. When more than one has it, the error lists the matches.
- `list` gets a `MACHINE` column. An offline or sleeping machine shows its last known rows, marked `offline` or `asleep`.

## Deciding where work goes

The machine is picked without asking. The choice is always printed, and you change it with a flag or config. An fzf picker on every start would slow down the most common command; a picker only shows up for `agentctl --on` with no value.

```sh
agentctl ENG-123
→ vm-2 (3/8 agents, load 1.2)
```

Order:

1. `--on vm-1` (one machine), `--on hetzner` (least busy in the group), `--on any` (least busy anywhere), `--on local`. Zsh completion lists machines and groups.
2. Run inside a worktree or repo on a machine: that machine.
3. `default_machine` for the repo, else the global one. A machine or a group. For this fleet: `default_machine = "hetzner"`, so longer work does not stop when a lid closes.
4. **Overflow:** when the default is full (`max_agents`) or offline, the least busy machine that has the repo and room, printed as `vm-1 full (8/8) → vm-2`. Machines with `sleeps = true` come last.
5. A repo can be limited with `machines = ["vm-1", "hetzner"]` in its config (a heavy monorepo, a repo that needs Docker).

Other parts:

- `-n` (dry run) shows the choice and why, without starting anything.
- A machine without the repo is skipped. With `--on`, it asks once: `myapp is not on vm-1. Clone it? [Y/n]`.
- If the chosen machine fails before the worktree exists, the next one is tried. After that it is not, since the work has started.
- The phone app's start form has a machine field, default "auto", showing each machine's load.

## Setting up a VM

You create the VM by hand in the Hetzner console. Setup after that needs no manual logins, so it scales to any number of VMs.

### 1. Create the VM with cloud-init

`examples/cloud-init.yaml` (to be written) does the base:

- a user with your SSH key
- `tailscale up --authkey=<key> --ssh --advertise-tags=tag:agent-vm`
- `loginctl enable-linger` for that user, so user services run without a login

In the Tailscale ACL, use `accept` (not `check`) for `tag:agent-vm`. `check` asks you to log in again from time to time, and that breaks the non-interactive SSH calls the hub makes.

### 2. Add it

```sh
agentctl machine add vm-3 --group hetzner
```

```
✓ ssh vm-3 (Ubuntu 24.04, x86_64)
✓ herdr: not installed → install 0.9.3? [y/N] y
✓ herdr machine add vm-3 (shows up in your Herdr TUI)
✓ agentctl 1.4.0 → ~/.local/bin/agentctl
✓ skills for claude, codex
✓ node watch service (systemd user unit)
✓ tokens: claude, gh, codex
✓ repos: clone myapp, api from origin into ~/dev? [Y/n]
✓ doctor: all good
```

- Like Herdr, it asks before installing or replacing anything. Run it again and it only does what is missing; the same command repairs a machine.
- Repos are cloned from the origin URL of the hub's checkouts.
- **Tokens instead of logins.** The hub keeps them in your keychain and writes them to the VM's agent env (mode 600):
  - Claude: `CLAUDE_CODE_OAUTH_TOKEN` (from `claude setup-token`)
  - gh and git push: `GH_TOKEN` (fine-grained), plus `gh auth setup-git`
  - Codex: `OPENAI_API_KEY` or `~/.codex/auth.json`
  - `agentctl machine tokens` sets or rotates them; `machine sync` pushes new ones.
- **Linear and Sentry** are the hard part: the MCP servers log in with OAuth in a browser. On VMs, use API keys for them, or let the agent look up the issue with a tool that takes a token. Without either, issue lookups fail on VMs and `doctor` says so.
- `.env` and other `copy` files are not copied here. The hub sends them when work starts.

### 3. Check

```sh
agentctl doctor --on vm-3     # or --all: one table, one row per machine
```

It checks:

- Herdr and agentctl versions, and that the watch service runs and survives a reboot.
- The agent and gh tokens work.
- Each repo is cloned and `git fetch` works.
- The programs your `prepare`/`setup`/`dev` commands start (mise, npm, docker, ...) are on PATH.
- Mac-only features (`board`, which needs the Whiteboard app) are marked "not on Linux", not as failures.

Each failed check comes with the command that fixes it.

### Later

- `make install` (or `agentctl machine sync`) pushes the new binary and tokens to all machines and restarts their watch service.
- `agentctl machine remove vm-3` takes it out of the fleet. It **refuses** when a worktree on it has uncommitted changes or commits that are not pushed, the same check `destroy` does. `--force` skips the check. `--purge` also stops the agents and removes agentctl. Without `--purge`, running agents keep running, as with Herdr.
- Before deleting a VM in the console, run `machine remove` first so the check runs.

## How it works

### Transport

- `ssh` over Tailscale with `ControlMaster auto`, `ControlPersist 600`, `ConnectTimeout=5`, `ServerAliveInterval=10`, `BatchMode=yes` (never hang on a password prompt; tell the user to run `herdr machine reconnect`).
- Hidden in a small `Machine` interface: `Run(ctx, args, stdin) ([]byte, error)` and `Stream(ctx, args) (io.ReadCloser, error)`. The local machine runs the command directly. Herdr Cloud can later be another transport.

### Node protocol

New hidden commands. All of them print JSON and carry `"protocol": N`:

| Command | Does |
|---|---|
| `agentctl node info` | version, protocol, OS, repos, agent count, `max_agents`, load |
| `agentctl node snapshot` | everything `list -o wide` knows: worktrees, agents, status, ports, review state, cost, unpushed |
| `agentctl node events` | long-lived JSON lines: first a full snapshot, then changes. Heartbeat every 15 s |
| `agentctl node start` | start work. Request (task, repo, agent, branch, copy files) on stdin. Takes a request ID |
| `agentctl node do <cmd> <name> ...` | ship, destroy, review, dev, gc, prompt, keys: the existing code, with JSON output |

Rules that keep it reliable:

- **Snapshot first, then changes.** On every (re)connect the hub gets the full state. It never misses an event and never has to replay anything.
- **Start is idempotent.** The request ID is saved in `<worktree>/.agentctl/request`. A start with the same ID (after a timeout, say) returns the worktree that already exists instead of making a second one.
- **Lock starts per machine with a file lock**, not the in-process `startMu` used today. The CLI, the phone app and hubs can then start work on the same node at once without taking the same port slot. This race exists today even on one Mac (CLI and phone app), so the fix is worth doing first.
- **Version check.** A hub refuses a node with another protocol version and says `agentctl machine sync vm-1`.

### Copy files and secrets

The hub sends the `copy` files (`.env` and similar) from its own primary checkout in the start request, when it has the repo. Otherwise the node uses its own primary checkout. Secrets then live where you edit them, and VMs do not end up with old copies. Use tokens with small scopes: a VM holds them until it is deleted.

### Watch on the hubs

- One `agentctl node events` stream per machine. Reconnect with backoff (1 s → 60 s), as Herdr does.
- Notifications, the "needs you" order for `next`, and the `⇡2` unpushed mark come from the combined state.
- **Laptop hubs** send macOS notifications as today. To avoid the same notification on both MacBooks, a hub stays quiet when nobody has used that Mac for a few minutes (macOS idle time).
- **The hub VM** sends push notifications (ntfy or Pushover) so the phone gets them when both laptops are closed.
- Auto review, destroy requests and gc stay in each node's own watch. They work with every hub gone.

### Focus (`go`, `next`, clicking a notification)

`herdr --machine vm-1 agent focus <pane>`. Not yet verified: does this switch the machine shown in your Herdr TUI? If not, ask Herdr for it. Spike first, see Phase 0.

### Local names and dev servers

`https://eng-123.myapp.local` keeps working for worktrees on VMs, on the laptop you sit at:

- The laptop hub's proxy gets the route (machine, port) from the snapshot.
- It connects with `ssh -W 127.0.0.1:<port> vm-1` through the ControlMaster, wrapped as a `net.Conn`. It works for dev servers that only listen on 127.0.0.1 (most do). It needs no forwarded ports to manage and no firewall changes, and WebSockets/HMR work.
- The CA and mDNS stay on the laptop hubs only. VMs need no TLS setup.
- `share` runs on the node (all VMs are on the tailnet).

### Phone app

It moves to the hub role and uses the combined state, so it runs on the hub VM and works with both laptops closed. Pane IDs in the API become `machine/pane`. "Start new work" uses placement. The tailnet owner check stays as it is (`tailscale serve` works the same on Linux).

### Linux node

All remote nodes are Ubuntu, so this comes first:

- Build tags for macOS-only parts: notifications, `launchctl`, `security`, `dns-sd`, `lsappinfo`, `netstat`/`lsof` flags.
- `watch --install` writes a systemd user unit on Linux.
- Herdr's headless server runs under the same systemd user session.

## Phases

Each phase ships on its own and is useful alone.

**Phase 0: spikes (1–2 days).**
- Does `herdr --machine m agent focus` move the attached TUI to that machine?
- Latency of `ssh vm-1 agentctl node snapshot` with a warm ControlMaster over Tailscale (goal: under 150 ms to a Hetzner VM).
- `ssh -W` through ControlMaster as the proxy dial: many short connections, HMR WebSocket.
- Herdr headless server on Ubuntu under systemd with linger, surviving logout and reboot.
- `CLAUDE_CODE_OAUTH_TOKEN` and `GH_TOKEN` in a Herdr pane env: agents start with no login prompt.

**Phase 1: Linux node.**
- File lock around port slot allocation and start (also fixes today's race).
- Build tags, systemd unit.
- `--json` for `list`, then `node info|snapshot`.
- Result: agentctl runs on a VM the way it runs on the Mac today.

**Phase 2: setting up VMs.**
- `examples/cloud-init.yaml`.
- `machine add` (install, service, skills, tokens, repos), `machine tokens`, `machine sync`, `doctor --on|--all`.

**Phase 3: talking to remote machines.**
- `Machine` interface with local and SSH transports.
- `node start` (idempotent) and `node do`.
- `--on` with machines and groups, `name@machine`, the `MACHINE` column, placement with overflow.
- `go` through `herdr --machine`.
- `machine remove` with the lost-work check.

**Phase 4: hub watch.**
- `node events` with snapshot then changes, plus heartbeat.
- Hub watch with one stream per machine and reconnect, combined notifications and `next`, offline/asleep state, idle-quiet on laptops.
- Push notifications, hub on a VM.

**Phase 5: local names for remote worktrees.**
- Proxy dial over `ssh -W`, routes from the snapshots.

**Phase 6: phone app on the hub VM.**

## Testing

- **A fake fleet on one Mac.** Set `AGENTCTL_SSH` to a script that runs the command locally with another `HOME` and `AGENTCTL_HERDR_SESSION`. Two "machines" are then two Herdr sessions on one laptop, and integration tests can cover start, list, focus, destroy and offline (kill the session) without VMs.
- A throwaway Hetzner VM from the cloud-init file for the Linux and setup paths.
- Protocol tests: golden JSON for `snapshot` and `events`, so hub and node cannot drift without a test failing.
- Retry test: start the same request ID twice, get exactly one worktree.

## Future improvements

- **`agentctl machine create` / `delete` for Hetzner.** Wraps `hcloud`: creates the VM with the cloud-init file, waits for it on the tailnet, runs `machine add`. `delete` runs `machine remove` (with its lost-work check) before deleting the VM. Later: delete VMs that have had no agents for a while, since idle VMs cost money.
- **A Mac as a remote node** (for example the Air driven from the Pro, or a future Mac mini). On macOS, Claude Code and `gh` keep their logins in the keychain, which programs started from an SSH login often cannot read. The likely fix: start the Herdr server and node watch with a LaunchAgent in the logged-in user's session, with auto-login on. Test before relying on it.
- **Herdr Cloud** as a second transport behind `Machine`, when it ships.
- When Herdr's agent CLI can see other machines, `node events` may shrink to Herdr's own events for agent status. Keep the protocol small so this is easy.

## Not doing (for now)

- Creating and deleting VMs from agentctl (see Future improvements).
- Moving a running agent between machines. Herdr lists this as a long-term goal; wait for it.
- A central server or database.
- Cross-machine review (reviewer on another machine than the author). The reviewer runs where the code is.
- Sharing a fleet between several people. That changes the auth story; leave it out until someone needs it. A team runs one fleet per person instead (README: Machines, In a team).
