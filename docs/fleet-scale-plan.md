# Plan: a fleet that scales to machines that come and go

Written 2026-12-08, after a new look at [fleet-plan.md](fleet-plan.md). Goal: any number of machines, also ones that live for one task (a VM made for it, a container, a cloud sandbox), with no work per machine for you.

## Verdict

Yes, change the outside. Keep the inside.

- **Keep:** every machine owns its work (worktrees, ports, reviews, destroys). No central database. One binary. The hub only asks and combines. This is why a machine that drops off breaks nothing, and it is what makes more machines cheap.
- **Change:** who starts things. Today the hub does everything *to* a machine: you add it by hand, the hub pushes the binary, config and tokens over ssh, and every command asks every machine. That is fine for 3 VMs you keep for months. It does not work for 300 machines that live for an hour.

The new direction: **the machine comes to the hub.** It joins by itself, fetches what it needs, says what it has, and is forgotten when it is gone.

The fleet is not in use yet, so this is the cheap time to turn it around. Nothing has to stay compatible.

## What stops it today

| Today | With N machines | With short-lived machines |
|---|---|---|
| `hagos machine add` per machine, in a terminal, with questions | N times by hand | nobody is there to run it |
| A `[machines.<label>]` section and a Herdr machine per machine | N sections in each hub's config | config that changes every hour |
| `machine sync` pushes binary, config and tokens, one machine after the other | slow, and one failure stops the rest for that machine | the machine is gone before the next sync |
| `list`, name lookups and placement ask every machine each time | every command waits for the slowest one | most of them are just gone |
| Placement reads the count, then starts | two starts at once pick the same machine | same |
| A machine is removed by hand (`machine remove`) | N times | never happens: dead rows stay |
| Work lives on the machine until `ship` | fine | lost when the machine is deleted |
| Nothing creates or deletes machines | by hand in a console | this is the whole point |
| Needs Herdr and a systemd user service | fine | many containers have neither |

Also: the phase 0 spikes in fleet-plan.md ran on real VMs on 2026-12-08. See "Step 0 on a real VM" below.

## New rules

1. **Machines join, the hub does not add them.** One command on the machine, with an invite. Safe to run on every boot.
2. **Nothing per machine in the config.** Group, account and limits come from the invite. The hub keeps one small file per member, and can lose it: the machine joins again.
3. **Members are forgotten.** A machine that has been away longer than its invite allows is dropped. No dead rows.
4. **The machine fetches, the hub does not push.** Binary, config and tokens are pulled at join and when the hub's version changes.
5. **Commands read what the hub already knows.** The watch service follows every machine anyway. `list` and placement read from it instead of asking around.
6. **The machine says yes or no to work.** The hub picks from what it knows; the machine takes the work or says it is full. Then two hubs cannot overfill it.
7. **Work never lives only on a short-lived machine.** It is pushed to a ref on origin as it goes.
8. **Hagos creates no machines itself.** A pool has a `create` and a `destroy` command you write (hcloud, fly, docker). Hagos stays generic.

## Shape

```
   hub (Mac, or a small VM)                       machines
   ┌──────────────────────────┐   join (invite)   ┌──────────┐
   │ watch service            │◄──────────────────│ vm-1     │  made by hand, kept
   │  - lets machines in      │   events          ├──────────┤
   │  - one stream per member │◄──────────────────│ pool-7   │  made by a pool,
   │  - knows rows and room   │   start work      ├──────────┤  gone after 15 min idle
   │  - forgets the gone      │──────────────────►│ pool-8   │
   └────────────┬─────────────┘                   └────┬─────┘
                │ list, place: read here               │ wip refs
          Hagos, phone app                     origin (GitHub)
```

Tailscale stays the network and says who is who (`tailscale whois`). A short-lived machine joins the tailnet with an ephemeral, tagged auth key. That keeps TLS, NAT and logins out of Hagos.

## Steps

Each step ships alone and is useful alone.

**0. Run the fleet on a real VM. Done (#164), see [Step 0 on a real VM](#step-0-on-a-real-vm).** The spikes from fleet-plan.md, plus one for step 1: a VM from `examples/cloud-init.yaml` that joins with `hagos node join`. Needs a VM and your accounts, so an agent cannot do it alone.

**1. Join. Built (#163).**
- `hagos machine invite [--group G] [--account A] [--max-agents N] [--uses N|any] [--ttl 1h] [--forget 10m]` prints a token once. Only its hash is kept.
- `hagos node join <hub> <token>` on the machine: the hub's watch service lets it in (`POST /v1/join`, any tailnet node with a valid invite), gives it a free name, and from then on it is a machine like the others: `--on`, groups, `list`, the watch stream, local names.
- Join again with the same invite changes nothing and uses up nothing, so it can run on every boot. With another invite it is a new grant: it takes a use of that one (#226). Two machines that want the same name get `box` and `box-2`.
- `hagos node leave`, and `machine remove` on the hub. With `--forget`, the hub drops a member it has seen offline that long. It counts only time it was looking, so a laptop hub that slept does not forget its machines.
- What it does not do yet: the machine must already have Hagos and its tokens (an image, or a VM set up once with `machine add` and then copied).

**2. Join brings the setup. Built (#165).** The hub serves its Linux builds, the machine's `hub.toml` and (when the invite says so) the tokens of its account to a machine with a valid invite. A bare VM then needs one line: fetch Hagos from the hub, join. A member fetches a new binary and config when the hub's build changes, so `machine sync` for N machines goes away. Tokens over the wire need a look first: who may make an invite that carries them, and for how long. Decided 2026-12-08: tokens go out only for an invite made with `--tokens` (and `--account`), and a member keeps getting them, new ones too, until it is forgotten or removed. The tokens in a setup are all the hub gives: the member removes the ones the hub gave before and gives no more, as after a join with another account or without `--tokens` (#226). The hub makes each setup anew: a cache by name gave a machine with a name that came free the setup of the one before. Members take a new build by themselves: the watch asks every 3 minutes, compares sha256 (not the version name), swaps the binary and starts itself again; agents keep running under the Herdr server. The one line is `curl -fsS http://<hub>:8401/v1/join/install | HAGOS_JOIN_TOKEN=<token> sh`, which also installs Herdr and Claude Code with their own installers.

**3. The hub answers from what it knows. Built.**
- A machine's event stream also carries its `list -o json --all` rows (made again when something changed, at most every 3 seconds, else every 30) and its room (agents, working, load, CPUs, repos). The watch keeps them, and writes the rows to the cache `list` shows for an offline machine.
- The watch serves what it knows on a Unix socket in the state dir (`fleet/watch.sock`, only for you). `list`, `next`, name lookups and `Place` read it. A machine it does not know yet, or every machine when the watch does not run, is asked as before.
- Ask-then-confirm: before work starts on a machine with `max_agents` or `max_working`, the hub asks it for room (`POST /v1/claim`, or `hagos node claim` over ssh) with the limits the hub has for it. Under its start lock the machine counts its agents and the claims it gave, and gives a claim or says it is full; the hub then asks the next one. The start names the claim (`--claim`), which counts until that start ends. The hub gives back a claim when its start fails before it runs there; one nobody gives back runs out after 5 minutes. `--now` and `-n` ask for no room.

**4. Work outlives the machine. Built (#167).** On a member with `--forget`, the watch pushes each worktree to `refs/hagos/wip/<machine>/<branch>` on origin every few minutes (commits, and uncommitted work as a `git stash create` commit) and at `node leave`. The hub keeps the task and the events of a forgotten machine. `hagos resume <name>` starts the work again on another machine from that ref. As built: the wip commit is HEAD plus the work that is not committed and `.hagos/` task files (never `context.md`), made with a separate index, so the worktree is not touched; it is pushed only when its tree or HEAD changed. The task lives in that commit, and the hub's events log keeps the events. The hub's watch log names the work of a machine it forgets. `resume` refuses while the machine is still in the fleet, and removes the old ref once the work runs again.

**5. Pools. Built (#168).**

```toml
[pools.hetzner]
create  = "hcloud server create --name $HAGOS_NAME --image agent-vm --user-data-from-file join.yaml"
destroy = "hcloud server delete $HAGOS_NAME"
max     = 20
idle    = "15m"
account = "personal"
```

When work waits in the queue and no machine has room, the queue runs `create` with a one-use invite in the environment (`HAGOS_HUB`, `HAGOS_JOIN_TOKEN`). The machine boots, joins, and the queue starts the work there. A pool machine with no agents for `idle` and nothing unpushed gets `destroy`. Examples for Hetzner, Fly and Docker go in `examples/`.

Built (#168), as the README's Pools paragraph says. As built:
- `HAGOS_NAME` is a new name per machine (`hetzner-k3x9a2`), so a machine never meets an old one's host key or wip refs. The invite ties the member to the machine, not the name.
- One machine per `max_agents` (or `max_working`) waiting items, up to `max`. Machines that have not come online yet count as room, so the next pass does not make more.
- "Nothing unpushed" is: no worktrees. A worktree keeps the machine until it is destroyed (by you, gc or auto gc). Simpler than asking the machine what is pushed, and step 4 covers a machine that dies anyway.
- No machine is found idle while the queue starts work, as the start may be for it. Before it is deleted, the machine itself is asked for room (`max_agents` 1): under its start lock it counts its agents and the claims it gave. Every start on a pool machine takes a claim (with no limits when the pool has none, or `--on` names the machine), so a start from anywhere keeps it. Only `-n` takes none, and starts nothing.
- A pool machine has `--forget 10m`, and a member that is forgotten or removed gets `destroy` too. So does a `create` that failed (it may be half made), so `destroy` must work for a machine that is not there.
- A pool machine may take work for a repo it does not have: the start clones it there without asking.
- The Tailscale key is the `create` command's business: `examples/pools/hetzner.sh` makes a single-use, ephemeral key per VM through the Tailscale API, and tries a list of types and places.
- Not tested on real machines yet. The examples for Docker and Fly are not run at all.

**6. Machines the hub cannot reach. Built (#169).** A sandbox with no inbound connections, or no tailnet at all: `hagos node join --tunnel <hub> <token>` mints a member bearer token, and the machine's watch keeps one HTTP/1.1 Upgrade connection open to `GET /v1/tunnel` on the hub, sending its `NodeEvent` stream up it and receiving `hagos` commands and node API requests down it (hub CLI commands reach the open tunnel through `fleet/watch.sock`). Hubs can optionally set `api_listen` in `config.toml` to accept non-tailnet connections (including over `https://`).

**7. Machines without Herdr. Built (#169).** A container that runs agents headlessly needs no terminal multiplexer. `backend = "plain"` (or `HAGOS_BACKEND=plain`) runs agents as detached plain processes behind the `mux.Mux` interface, tracking workspaces/tabs/PIDs in `<stateDir>/plain/state.json` and pane output in `<stateDir>/plain/panes/<pane>.log`, and skips installing Herdr in the join install script.

## Step 0 on a real VM

Done 2026-12-08 with Hagos at #171. Hub: the MacBook Air (Norway). VMs: Hetzner, Ubuntu 26.04, from `examples/cloud-init.yaml`: `fleet-test-1` (cx33, Helsinki) set up with `machine add`, taken out with `machine remove`, then joined with an invite; `fleet-test-2` (cx23, Nuremberg) for the address and userspace tests. Both deleted.

**Works**
- Cloud-init on Ubuntu 26.04 as it is. Tailscale ssh as `dev` with no browser check.
- The ACL hole: from a VM, the hub's port 22 times out and 8401 answers. A `tests` block in the policy checks it on every save. New tailnets use `grants`, not `acls`; the example should show both.
- Invite and join: the hub listens on 8401 about 5 s after the invite. Join takes 0.4 s, and group, account and forget come from the invite. Join again with the same, used-up token works and keeps the name.
- `--on`, `name@machine`, `list` (blocked, done, cost), the watch stream (started, blocked and done reach the hub's events within a second), local names (`https://<agent>.hagos.local` to the VM's port, 90 to 190 ms).
- Reboot: back on ssh in 20 s. The watch service starts by itself (linger) and starts the Herdr server. The hub sees it online at once. No join and no invite needed.
- Delete: the hub drops the member 10 min 39 s after the delete, with `--forget 10m`, and leaves nothing of it behind.
- The Claude token from `claude setup-token` works with no screen at the hub: open its URL on another machine (private window) and paste the code back.

**Spikes from fleet-plan.md, phase 0**
- *Herdr focus to another machine: no.* `herdr --machine m agent focus` focuses in the remote server (it answers `focused: true`), but the attached client does not move. With the VM saved as a Herdr machine on the hub, it shows up in the sidebar with its worktrees and agent status, and you can go there by hand.
- *Latency (hub in Norway, VM in Helsinki, 28 ms ping):* node API `/v1/list` 81 ms, ssh with a warm ControlMaster 99 ms, cold ssh 368 ms. Both are under the 150 ms goal; the gain is not paying for a cold ssh per machine.
- *`ssh -W` as the proxy dial: yes.* 300 requests, 30 at once, a new connection each: all 200, median 160 ms, p95 264 ms, no `ssh -W` left after. A Vite 8 HMR WebSocket through the local name opens in 173 ms, and updates come through at once, also after a minute idle.
- *Herdr server under systemd with linger: yes.* It survives logout, reboot, and a crash of the watch service.
- *Tokens in a pane: yes*, once `claude` is on PATH (below). Claude starts with no login prompt. It shows "Claude API", not the subscription: check which it bills.

**Breaks**
- A fresh Ubuntu has `~/.local/bin` in PATH only in login shells. The Herdr server started by `machine add` gets a PATH without it, and every pane inherits that: `claude: command not found`. `doctor` says ✓, as it checks in a login shell. A reboot hides it. (#172)
- `node join` writes the systemd unit with the PATH of the shell it runs in. From plain ssh or cloud-init's `runcmd`, the watch then crash-loops ("herdr is not installed"), and join still says it worked. (#173)
- A joined member has no Herdr machine on the hub: Herdr there does not show it, and `hagos go x@member` focuses on the member, where nobody looks. The "Jump in with" line after a start leads nowhere. (#174)
- Claude's trust question stops every agent in a repo Hagos did not clone itself (by hand, or in an image). (#175)
- After a boot the node API waits a full minute: the first try comes before Tailscale has an address. With the hub's retry, the hub uses ssh for about 2.5 minutes. (#176)
- Tailscale in userspace mode: the tailnet address is on no interface, so the node API cannot bind to it. The VM reaches the hub only through tailscaled's SOCKS proxy, which Hagos does not use, so join fails. Calls from the hub do arrive, on `127.0.0.1:8401`, but with 127.0.0.1 as the caller, so `tailscale whois` and the guard cannot work. Ways out: `tsnet` in Hagos, or step 6. (#177)
- Old host keys stay in `~/.ssh/known_hosts` when a member is forgotten. The second VM got a new address (one try; addresses are random from about 4 million), so this is rare, but nothing stops it. `HostKeyAlias=<tailscale node ID>` would end it. (#178)
- Vite 6 and newer answer 403 to a local name (`server.allowedHosts`). Not about the fleet: the same happens on the Mac. (#179)

**Small things**
- `machine add` ends with "some checks failed" when codex is missing, also when you only use Claude, and warns about every repo of the hub the VM does not have. (#180)
- `destroy` and a new start with the same name right after: neither shows up as an event. (#181)
- Notifications show on the hub's screen. With the hub a Mac you reach over Rex, you see none; ntfy or the phone app is needed.
- Hetzner had no room in 4 of 6 tries (cx33 in Nuremberg, Falkenstein and later Helsinki, cx23 in Helsinki), and cpx31 can no longer be ordered in Nuremberg. A pool's `create` needs a list of types and places to try.
- Ephemeral, reusable Tailscale keys work with the cloud-init. A reusable key in the cloud's metadata can add tagged machines until it runs out: a pool wants a short expiry, or one single-use key per machine made in `create` through the Tailscale API.

## Pools on a real VM

Done 2026-12-09 with Hagos at #200 and this fix. Hub: the MacBook Air. Pool: `examples/pools/hetzner.sh` as it is, `max = 1`, `max_agents = 1`, `idle = "5m"`, account `personal`, one key per VM from `tailscale-key.sh` with an API key. Work: `hagos --on hetzner` in a small repo, a prompt that only prints `uname -a`. Fly and Docker were not run.

**Found and fixed**
- The queue placed work with the config the watch service started with. A pool put in the config later made `--on <pool>` fail at once with `no machine called "hetzner"`. The queue now reads the config as it is now, as the pools did.
- `node join --name` and `--no-watch` never got past Hagos' own option parser (`unknown option --name`). So no pool machine could join, and no machine could ask for a name. `node` now takes its options raw, like `machine`.
- Ubuntu printed its "how to use sudo" banner in what the hub reads over ssh: in `hagos info` on the machine, and before the JSON of `archive show -o json`, which the lessons plugin then could not read. `node join` and `node setup` now make `~/.sudo_as_admin_successful` on Linux, so every machine that joins or is added gets it.

**Works**
- The queue to a running agent in 3 min 20 s: create 55 s (Hetzner had room in Helsinki, the first place in the list), cloud-init and join 2 min, the start 25 s later. The VM cloned the repo, and Claude ran with the account's token ($0.08).
- A VM that did not join (the bug above) was deleted after `boot` (15 min), and the work that waited got a new VM at once.
- The single-use Tailscale key with `tag:agent-vm`: the VM is on the tailnet with the tag, and the key is gone from the tailnet's key list after the join.
- Idle: with the worktree destroyed, the VM was deleted after `idle` (about 7 min after the destroy: idle counts from when the watch sees it empty), and the member and its invite went with it. Tailscale keeps an ephemeral node a while: 15 min after its delete, the first VM was still listed, offline.

## The Fly pool on a real machine

Done 2026-12-10. Hub: the MacBook Air. Pool: `examples/pools/fly.sh` with `container-boot.sh`, `max = 2`, `max_agents = 1`, account `personal`, a new Fly app of its own in Stockholm (`arn`).

**Found and fixed**
- Tailscale SSH was off in every container: `tailscaled --state=mem:` has no folder for SSH host keys ("no var root for ssh keys"). The machine joined, but the hub could not reach it over ssh. `container-boot.sh` now gives it `--statedir`. Docker had the same bug.
- `fly.sh destroy` deleted any machine of that name in the app. Machines now get the metadata `hagos-pool` (and `hagos-owner`), and destroy checks it, as on Hetzner and Docker.
- A new Fly org gets no performance machines: not on the Free plan, and not at first on Pay As You Go either ("restricted… contact billing@fly.io"). `FLY_VM_SIZE=shared-cpu-4x FLY_VM_MEMORY=4096` works meanwhile.

**Works**
- `hagos machine test fly`: create, boot and join in 3 min (container-boot.sh installs everything on each start), doctor, Claude and gh passed, and the machine was deleted when idle.
- Real work: `hagos --on fly` in this repo. The queue made a machine, the agent fixed `hagos machine test --help`, with a test, and opened #227 in 7 min from its start.

## What limits the scale then

- **The hub:** one small file and one stream per member, and nothing per command. A thousand members is a thousand idle HTTP streams.
- **You:** nothing per machine. One invite, one pool section.
- **The real limit is the accounts**, not the machines: how much one Claude login may run at once. Pools are per account for that reason, and `max` should follow the account, not the cloud budget.

## Not verified yet

Step 0 answered the rest of this list (userspace mode, reused addresses, the ACL hole). Left:

- More than one member at a time, and a hub with many streams. (#168)
- Whether a `claude setup-token` login on a VM bills the subscription or the API. (#185)
- The Docker pool (`examples/pools/docker.sh`): never run. It shares `container-boot.sh` with Fly, which did run.

## Not doing

- A central server or database. The hub's notes of its members can be lost at any time.
- Provider SDKs in Hagos. Pools run your commands.
- Moving a running agent between machines. Step 4 starts the work again from what was pushed; it does not move a live session.
- Sharing a fleet between several people. In a team each person runs their own fleet on a shared tailnet, with their own tag (README: Machines, In a team; 2026-12-09).
