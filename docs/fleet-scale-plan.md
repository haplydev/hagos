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
| `agentctl machine add` per machine, in a terminal, with questions | N times by hand | nobody is there to run it |
| A `[machines.<label>]` section and a Herdr machine per machine | N sections in each hub's config | config that changes every hour |
| `machine sync` pushes binary, config and tokens, one machine after the other | slow, and one failure stops the rest for that machine | the machine is gone before the next sync |
| `list`, name lookups and placement ask every machine each time | every command waits for the slowest one | most of them are just gone |
| Placement reads the count, then starts | two starts at once pick the same machine | same |
| A machine is removed by hand (`machine remove`) | N times | never happens: dead rows stay |
| Work lives on the machine until `ship` | fine | lost when the machine is deleted |
| Nothing creates or deletes machines | by hand in a console | this is the whole point |
| Needs Herdr and a systemd user service | fine | many containers have neither |

Also: the phase 0 spikes in fleet-plan.md never ran. The fleet has only been tested as a fake fleet on one Mac. Step 0 below is still open.

## New rules

1. **Machines join, the hub does not add them.** One command on the machine, with an invite. Safe to run on every boot.
2. **Nothing per machine in the config.** Group, account and limits come from the invite. The hub keeps one small file per member, and can lose it: the machine joins again.
3. **Members are forgotten.** A machine that has been away longer than its invite allows is dropped. No dead rows.
4. **The machine fetches, the hub does not push.** Binary, config and tokens are pulled at join and when the hub's version changes.
5. **Commands read what the hub already knows.** The watch service follows every machine anyway. `list` and placement read from it instead of asking around.
6. **The machine says yes or no to work.** The hub picks from what it knows; the machine takes the work or says it is full. Then two hubs cannot overfill it.
7. **Work never lives only on a short-lived machine.** It is pushed to a ref on origin as it goes.
8. **agentctl creates no machines itself.** A pool has a `create` and a `destroy` command you write (hcloud, fly, docker). agentctl stays generic.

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
          agentctl, phone app                     origin (GitHub)
```

Tailscale stays the network and says who is who (`tailscale whois`). A short-lived machine joins the tailnet with an ephemeral, tagged auth key. That keeps TLS, NAT and logins out of agentctl.

## Steps

Each step ships alone and is useful alone.

**0. Run the fleet on a real VM.** The spikes from fleet-plan.md, plus one for step 1: a VM from `examples/cloud-init.yaml` that joins with `agentctl node join`. Needs a VM and your accounts, so an agent cannot do it alone.

**1. Join. Built (this PR).**
- `agentctl machine invite [--group G] [--account A] [--max-agents N] [--uses N|any] [--ttl 1h] [--forget 10m]` prints a token once. Only its hash is kept.
- `agentctl node join <hub> <token>` on the machine: the hub's watch service lets it in (`POST /v1/join`, any tailnet node with a valid invite), gives it a free name, and from then on it is a machine like the others: `--on`, groups, `list`, the watch stream, local names.
- Join again changes nothing and uses up nothing, so it can run on every boot. Two machines that want the same name get `box` and `box-2`.
- `agentctl node leave`, and `machine remove` on the hub. With `--forget`, the hub drops a member it has seen offline that long. It counts only time it was looking, so a laptop hub that slept does not forget its machines.
- What it does not do yet: the machine must already have agentctl and its tokens (an image, or a VM set up once with `machine add` and then copied).

**2. Join brings the setup.** The hub serves its Linux builds, the machine's `hub.toml` and (when the invite says so) the tokens of its account to a machine with a valid invite. A bare VM then needs one line: fetch agentctl from the hub, join. A member fetches a new binary and config when the hub's build changes, so `machine sync` for N machines goes away. Tokens over the wire need a look first: who may make an invite that carries them, and for how long.

**3. The hub answers from what it knows. Built.**
- A machine's event stream also carries its `list -o json --all` rows (made again when something changed, at most every 3 seconds, else every 30) and its room (agents, working, load, CPUs, repos). The watch keeps them, and writes the rows to the cache `list` shows for an offline machine.
- The watch serves what it knows on a Unix socket in the state dir (`fleet/watch.sock`, only for you). `list`, `next`, name lookups and `Place` read it. A machine it does not know yet, or every machine when the watch does not run, is asked as before.
- Ask-then-confirm: before work starts on a machine with `max_agents` or `max_working`, the hub asks it for room (`POST /v1/claim`, or `agentctl node claim` over ssh) with the limits the hub has for it. Under its start lock the machine counts its agents and the claims it gave, and gives a claim or says it is full; the hub then asks the next one. The start names the claim (`--claim`), which counts until that start ends. The hub gives back a claim when its start fails before it runs there; one nobody gives back runs out after 5 minutes. `--now` and `-n` ask for no room.

**4. Work outlives the machine.** On a member with `--forget`, the watch pushes each worktree to `refs/agentctl/wip/<machine>/<branch>` on origin every few minutes (commits, and uncommitted work as a `git stash create` commit) and at `node leave`. The hub keeps the task and the events of a forgotten machine. `agentctl resume <name>` starts the work again on another machine from that ref.

**5. Pools.**

```toml
[pools.hetzner]
create  = "hcloud server create --name $AGENTCTL_NAME --image agent-vm --user-data-from-file join.yaml"
destroy = "hcloud server delete $AGENTCTL_NAME"
max     = 20
idle    = "15m"
account = "personal"
```

When work waits in the queue and no machine has room, the queue runs `create` with a one-use invite in the environment (`AGENTCTL_HUB`, `AGENTCTL_JOIN_TOKEN`). The machine boots, joins, and the queue starts the work there. A pool machine with no agents for `idle` and nothing unpushed gets `destroy`. Examples for Hetzner, Fly and Docker go in `examples/`.

**6. Machines the hub cannot reach.** A sandbox with no inbound connections, or no tailnet at all: the machine keeps one connection open to the hub, sends its events up it, and gets its commands down it. Only when a real environment needs it. With Tailscale's ephemeral keys most do not.

**7. Machines without Herdr.** A container that runs one agent needs no terminal multiplexer. Run the agent as a plain process behind the `mux` interface. Only when step 5 shows that installing Herdr in the image is a real cost.

## What limits the scale then

- **The hub:** one small file and one stream per member, and nothing per command. A thousand members is a thousand idle HTTP streams.
- **You:** nothing per machine. One invite, one pool section.
- **The real limit is the accounts**, not the machines: how much one Claude login may run at once. Pools are per account for that reason, and `max` should follow the account, not the cloud budget.

## Not verified yet

- Anything on a real VM (step 0).
- Tailscale in a container without a network device (userspace mode): the node API listens on the tailnet address, which is then not an address of the machine. Step 6 may be the answer there.
- ssh to a member goes to `user@<tailnet address>`. When a new machine gets the address an old one had, its host key is new and ssh refuses it (the error says how to clear it). Tailscale gives new nodes new addresses as a rule; check that it holds for machines that come and go fast.
- The Tailscale ACL in `examples/cloud-init.yaml` stops VMs from opening connections to your Macs. Joining needs one hole: `tag:agent-vm` to the hub's `tcp:8401`. The join endpoints are the only ones open to a machine that is not a hub, and they need a valid invite.

## Not doing

- A central server or database. The hub's notes of its members can be lost at any time.
- Provider SDKs in agentctl. Pools run your commands.
- Moving a running agent between machines. Step 4 starts the work again from what was pushed; it does not move a live session.
- Sharing a fleet between several people.
