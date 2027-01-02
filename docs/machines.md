# Machines and fleets

Run agents on other machines too, like Linux VMs that never sleep, and keep using Hagos from your Mac as before. Every machine runs its own Hagos, Herdr server and watch service, and keeps its own worktrees, ports, reviews and destroys; it keeps working when your Mac sleeps. Your Mac (the hub) talks to them through their node API (below), and with `ssh <machine> hagos ...` over one shared connection each for the rest. A hub is any machine with `[machines.<label>]` sections in its config, so a Linux machine can be one too. The machines are Herdr's saved machines, so they also show in your Herdr sidebar. More in [docs/fleet-plan.md](fleet-plan.md).

## Set one up

Create an Ubuntu VM with [`examples/cloud-init.yaml`](../examples/cloud-init.yaml) (it joins your tailnet), store the tokens its agents use once per account, then add it:

```sh
hagos machine tokens personal                                  # once: Claude, GitHub, ... tokens, in your keychain
hagos machine add dev@vm-1 --group hetzner --account personal
```

`machine add` runs `herdr machine add` (which installs Herdr there), copies Hagos over (the Homebrew cask has it for Linux, and `make install` builds it), gives the machine your config and the tokens of its account, installs the skill and the watch service (a systemd user service), puts Hagos' Herdr scripts in `~/.config/herdr` with a Herdr config that uses them when the machine has none (Herdr runs the tab bar's PR link on the machine the workspace is on), puts `~/.local/bin` in PATH in `~/.bashrc` (a new Ubuntu has it only in login shells, and agents would not find `claude`), offers to install Claude Code and to clone the repos you have here, and runs `doctor` there. It asks before it installs anything, and running it again only does what is missing.

It also writes `[machines.<label>]` with its ssh `target` to your config: a machine is part of the fleet when it has that section, so machines you saved for herdr alone are left alone. On a second Mac, copy the section over (or run `machine add` there too). The machine also gets your git name and email (agents commit) and your `~/.claude/CLAUDE.md` when it has none. Nobody logs in on the machine: Claude uses `CLAUDE_CODE_OAUTH_TOKEN` (from `claude setup-token`) and git push and gh use `GH_TOKEN`, loaded from `~/.config/hagos/secrets.env` by the shell agents run in. Linear and Sentry tools that log in through a browser do not work there; give their API keys instead.

## Where work goes

Hagos tries `default_machine` first for new work. The default is `local`, this machine. If the default is full, busy, offline or cannot take the repo, Hagos tries the rest of the fleet.

Set `default_machine` globally or per repo. To choose for one task, use `--on`.

- `--on vm-1` or `--on local` picks that machine even when full or busy, also with `--detach`.
- `--on hetzner` stays in that group or pool and respects its limits, even with just one machine.
- `--on any` considers the whole fleet, including this machine.

When comparing machines, Hagos puts those with `sleeps = true` last, then ranks by fewest agents and lowest load per CPU. It prints its choice, for example `→ vm-1 (3/8 agents, load 1.2)`.

`max_agents` counts all agents, `max_working` only those working. Machines reserve room one start at a time across all hubs. Reservations count toward both limits and expire after 5 minutes if unused.

These two are upper limits. A machine whose load per CPU is over `max_load` (default 2) is busy, and gets no new work even when it is under both. The hub uses the load it last heard from the machine, at most about 30 seconds old. `max_load = 0` turns this off.

Work goes in the [queue](loops-and-queue.md#queue) if Hagos finds no room and at least one eligible machine is full or busy. It also queues if `--on` names an empty pool. To skip all three limits while letting Hagos choose, pass `--now` without `--detach`.

Even with `--on` or `--now`, a machine must match the repo's `account` if set. Use `repos = ["myapp"]` to limit a machine to one repo. In this hub's `config.toml`, only the local machine can take `camino`.

```toml
default_machine = "hetzner"

[machines.vm-1]
target = "dev@vm-1"
group = "hetzner"
account = "personal"
max_agents = 8

[machines.local]
account = "work"

[repos.camino]
account = "work"
default_machine = "local"
```

Hagos normally skips remote machines missing the repo. Run `hagos machine add dev@vm-1` again to pick repos to clone. In a terminal, `--on vm-1` offers to clone from the local repo's `origin`. [Pool machines](#pools-machines-made-for-the-queue) clone without asking.

For remote starts, the hub supplies the default branch prefix. It sends the files it can read from the `copy` list (by default `.env` and `.env.local`). These come from the hub's primary checkout and replace the files in the remote primary checkout.

## Day-to-day across machines

`hagos list` shows a `MACHINE` column and marks cached rows from unreachable machines offline. `hagos next` cycles through blocked and done agents across the fleet. `hagos ship eng-123` looks here first, then on other machines. Use `hagos ship eng-123@vm-1` to choose one explicitly.

For commands that run remotely, `--on` takes one machine, as in `hagos gc --on vm-1`. `hagos doctor --all` checks every machine. `hagos queue` stays on the hub.

The watch service follows the other machines: notifications for their agents (click one to go there), and their apps on local names, `https://eng-123.myapp.local`, carried over ssh. A name is the machine's that had it first: another machine with a worktree of the same name and repo is not served there (the watch log says so), also while the first one is offline or reconnects, and after the watch service here starts again, until the first one no longer has it or leaves the fleet. This Mac's own worktrees always win. A machine can only offer the name Hagos gives its worktree (`<worktree>.<repo>.local`). Two Macs can both be hubs: the one nobody has used for 10 minutes keeps quiet. With the [ntfy plugin](plugins.md#ntfy) notifications also go to your phone through [ntfy](https://ntfy.sh): from a Mac only when nobody has used it for 10 minutes, from a Linux hub always. Like every plugin it only counts in a machine's own config, not in the config a hub sends it. An agent on another machine that waits right after it started (a trust or login prompt) gets a notification too.

`list`, `next`, name lookups and automatic placement use the hub's watch service to skip offline machines. They ask machines directly for missing information or when the service is off. Before placing work on a machine with limits, Hagos still checks for room unless you override the limits. If `hagos go` focuses the agent but you cannot see it, pick its machine in Herdr's sidebar.

Not on Linux machines: the whiteboard plugin (Whiteboard is a Mac app).

## Keep them current

The Homebrew cask has Hagos for Linux too, and `make install` builds it; `hagos machine sync --all` (or `make sync`) copies it, the config and the tokens to every machine. The tokens are those of the machine's account now: tokens this Mac gave before and gives no more (the account changed, or it has none) are removed there. Tokens put there another way, or changed there since, stay. The new Hagos only replaces the old one once it arrived whole and runs there, and sync never goes back to an older build than a machine has (another Mac synced a newer one) unless you pass `--force`.

A machine gets your config without the `[repos.<name>]` sections it does not take (a work repo's setup stays off a personal VM), and without the local `[github_app]`, `[voice]`, `[repo_routes]`, `[plugins]` (an ntfy `topic_url` lets anyone read your notifications), `[pools]` (their commands hold cloud tokens) and `api_listen`. A repo whose config does not load is left out too, as nobody can tell whether the machine takes it. The file is made from the parsed config, not cut out of your text, so dotted keys and inline tables carry nothing more along; your comments do not go along either. It is stamped with where it came from; when two Macs sync, the last one wins, and sync says so. It lands in `~/.config/hagos/hub.toml` there, which only you can read. The machine's own `config.toml` is read after it and wins, and sync never touches it, so put settings for that machine only (`[plugins.ntfy]`, its loops) there. A key in `hub.toml` that the machine's Hagos does not know yet (the hub has a newer one) is skipped: every command there warns about it, and so does `hagos doctor`, until a sync brings the newer Hagos. A loop with such a key does not run there (the key may limit it), and `hagos loop list` says why. A key the machine's own `config.toml` does not know is still an error, as it is likely a typo. A machine with an older Hagos says so instead of doing the wrong thing. One thing it can not say: a Hagos from before `hagos.toml` only reads a repo's `.hagos.toml`, so `autonomy` and `plan_gate` in a `hagos.toml` do not hold there. Sync every machine before you use `hagos.toml` (see [configuration](configuration.md)).

`hagos machine list` shows them all. `hagos machine remove vm-1` refuses while it has work that exists nowhere else (uncommitted, or commits not pushed); delete the VM after that.

## Machines that join by themselves

For machines you do not want to add one by one (VMs made from one image, machines that live for one task), make an invite on the hub and let them come:

```sh
hagos machine invite --group pool --account personal --tokens --max-agents 2 --uses any --ttl 7d --forget 10m
# on the machine, as the user agents run as; the invite prints this line:
curl -fsS http://100.64.0.1:8401/v1/join/install | HAGOS_JOIN_TOKEN=<token> sh
```

The machine needs only your tailnet. The line fetches a script from the hub that installs Herdr and Claude Code with their own installers when they are missing, puts the hub's Hagos in `~/.local/bin` and joins. Join then takes the setup from the hub: its config (as `machine sync` gives it), your git identity and `~/.claude/CLAUDE.md`, the skill, the PR status in Herdr (as `machine add` gives it), and with `--tokens` the tokens of the invite's account. Without `--tokens` the machine gets no tokens from the hub; bring them another way (an image, `machine sync`). The watch service there asks the hub every 3 minutes and takes what changed: a new config, new tokens, and a new build of Hagos when `make install` made one here (it swaps the binary and starts again; agents keep running). So `make sync` is not needed for machines that joined. Where Hagos is there already, `hagos node join 100.64.0.1:8401 <token>` does the same without the script. Repos that came with the image are trusted for Claude when the first worktree is made in them, since nobody is there to answer Claude's trust question.

The hub's watch service lets it in, gives it a free name (`box`, then `box-2`; `--name` asks for one), and it is a machine like the others: `--on pool`, `list`, notifications, local names. The hub also saves it as a Herdr machine, so Herdr's sidebar shows its workspaces; when it is forgotten or removed, that goes too. It has no `[machines.<label>]` section: group, account, limits and `--repos` come from the invite, and `machine list` marks it `(joined)`. Joining again with the same invite changes nothing and uses up nothing, so run it on every boot. Joining again with another invite takes that invite's group, account, limits, repos and tokens, and uses it once, as a new machine would; the tokens the hub gave for the invite before are removed there (also when the new one has no `--tokens`), and so are they when the machine leaves. The token can also come from `HAGOS_JOIN_TOKEN`, or from stdin with `-`. Where there is no systemd (a container), join with `--no-watch` and run `hagos watch` yourself.

An invite counts for one machine and one hour unless you say otherwise (`--uses 5`, `--uses any`, `--ttl 7d`). The token is shown once and only its hash is kept; `hagos machine invite list` shows the invites that still count and `hagos machine invite revoke <id|all>` takes them back (machines that joined stay). With `--forget 10m` the hub forgets a member it has seen offline that long, so machines that are deleted do not pile up in `list`; it counts only time its watch service was looking, so a Mac that slept does not forget its machines. Without `--forget` a member stays until `hagos node leave` there or `hagos machine remove` here. The hub's watch service must run (it listens on the tailnet address, port 8401, once there is an invite), and with your own Tailscale ACL the machines must be allowed to reach that port on the hub: join, leave and the setup are the only things it answers a machine that is not its hub: the install script to anyone who may reach the port, a build to a valid invite or a member, the setup to a member, and tokens only to a member whose invite had `--tokens`. All of it goes over Tailscale, which encrypts it. How it came about, and what is next: [docs/fleet-scale-plan.md](fleet-scale-plan.md).

## Work outlives the machine

A machine that joined with `--forget` may be deleted any time, so its watch service pushes each worktree to origin every 5 minutes, at `refs/hagos/wip/<machine>/<branch>`: the commits, and on top of them the work that is not committed (new files too, not ignored ones) and the task it was started with. It pushes only when something changed, never `.hagos/context.md` (private messages a task may come with), and never touches the worktree, its index or the branch. What it pushes is more than the code: the task text, prompt files for long or multiline tasks (`.hagos/prompt-*.md`, not those of reviewers, which have your messages to the agent) and files not committed. Anyone who can read origin can read the ref, so it pushes only when each place `git push origin` sends to (the `pushurl`s, after `insteadOf` and `pushInsteadOf`, not the URL fetch reads) is a GitHub repo that GitHub says is private. It asks GitHub again each round, so a repo made public gets no more. Other hosts, `internal` repos, and repos `gh` cannot answer for get nothing. Nor does a repo with `autonomy = "local"`. The watch log says once why a worktree's work is not pushed, and again when the reason changes. `hagos node leave` pushes first too, and `destroy` removes the ref. When the hub forgets such a machine, its watch log names the work it had.

In the repo on the hub, `hagos resume` lists the work on origin, and `hagos resume <name>` (or `<name>@<machine>`, with `--on` and the other start options) starts it again: the branch from the commits, the rest as changes that are not committed, the same task, and a note to the agent that it takes over. It refuses while the machine is still in the fleet (pass `--force` if it is gone without the hub knowing), and removes the old ref once the agent runs again: a start that is queued, only shown (`-n`) or fails keeps it. This does not move a live session: the new agent starts from what was pushed, up to 5 minutes old.

## Pools: machines made for the queue

A pool makes machines when work waits and no machine has room, and deletes them when they are idle. Hagos knows no cloud: it runs your commands. In the hub's `config.toml`:

```toml
[machines.local]
max_agents = 4                # work waits when this machine is full, or busy (max_load)

[pools.hetzner]
create  = "~/.config/hagos/pools/hetzner.sh create"
destroy = "~/.config/hagos/pools/hetzner.sh destroy"
max     = 4                   # machines at once
max_agents = 2                # per machine
idle    = "15m"               # default 15m
boot    = "15m"               # how long create and join may take (default 15m)
account = "personal"
# repos = ["myapp"]           # only for these repos; max_working and max_load work too
# test = ["06:00"]            # a self-test each day: make, check and delete a machine
```

When queued work finds no room and a pool may take it (`--on` not given, `any`, or the pool's name; the repo's `account`; the pool's `repos`), the hub's watch service makes a one-use invite and runs `create` with `HAGOS_NAME` (a new name like `hetzner-k3x9a2`), `HAGOS_HUB` (the hub's tailnet address and port) and `HAGOS_JOIN_TOKEN` in the environment. The machine boots, joins (`--name $HAGOS_NAME`) and is a member in the group named like the pool, with the pool's account, limits and `--forget 10m`, and the account's tokens when the hub has them (`hagos machine tokens personal`). The queue starts the work there, and clones the repo there first without asking. It makes one machine per `max_agents` (or `max_working`) waiting items, up to `max`; a pool with no `max_agents` or `max_working` makes one. A busy hub (`max_load`) counts as no room too, so it can make a pool start a machine. The load of a pool machine counts only once it has an agent: before that it is its own setup. `--on hetzner` sends work to the pool's machines, and waits in the queue until one has room. `hagos queue` says what the pools do (`pool hetzner: 1 machine on the way`, or why `create` failed), and a failed `create` is tried again after 2 minutes. `max` should follow how much your Claude account may run at once, not your cloud budget.

A pool machine with no agents and no worktrees for `idle` is asked if it has given room for a start (every start there takes such a claim, also with `--on`); when it has not, it is taken out of the fleet and gets `destroy`, with `HAGOS_NAME`. A worktree keeps the machine, also when its agent is done, so no work is lost: `hagos destroy` (or gc) frees it. A start whose setup fails there (`prepare`, say) removes its worktree at once, as it has no work yet and nobody looks at it. So do one that did not join and come online within `boot`, one that left the fleet (forgotten after 10 minutes away, or `machine remove`), and one whose `create` failed, as it may be half made. So `destroy` must also work when the machine is not there. A `destroy` that fails is tried again, and after 5 tries you get a notification to delete it by hand. Before an idle machine is deleted, the hub fetches its agents' session logs (see [Transcripts](workflow.md#transcripts)); while that fails, the delete waits, 3 times at most. What the pools made is in `~/.local/state/hagos/fleet/pools.json`, with the pool's `destroy`, `idle` and `boot`, so a watch service that starts again still deletes it, and so does a pool you take out of the config: its machines go once they are idle. The commands run in your login shell, as a terminal would, so they find `hcloud`, `fly`, `uv` or `docker`. Pools are only read from the hub's own `config.toml`, as `[pools.<name>]` tables: not from a repo's `hagos.toml`, and the config the hub gives its machines leaves them out.

**Self-test.** `hagos machine test hetzner` has the watch service make a machine with the pool, as for work. When it is online, the hub runs `hagos node selftest` there: `doctor`, `gh api user` and a tiny Claude prompt (Haiku), so it finds tokens that stopped working, not only missing ones. You get a notification that it passed, or what failed (an expired Tailscale key, a full cloud, a tool or token the machines miss), and the machine is deleted as soon as it is idle. `machine test` shows the steps and waits for the result. `test = ["06:00"]` in `[pools.<name>]` runs it each day at those times (one that was missed, because the hub slept, runs when it wakes). A test needs room: a pool with all its machines skips it. The last test of each pool is in `~/.local/state/hagos/fleet/pool-tests.json`.

**Nobody sits at a pool's machine.** So the task prompt there tells the agent it may install a tool it misses (with mise, apt or the tool's installer) and go on, instead of stopping to ask. An agent there that was told to ship (`auto_ship`) and still stops before its work is pushed (the branch is not on origin with all its commits, or changes are not committed) gives the notification "is stuck", with the last paragraph of its reply, instead of "is done". Answer it with `hagos go <name>`, or `hagos prompt <name> "..."`. The machine stays up while the worktree is there.

Examples, each with `create` and `destroy`: [Hetzner](../examples/pools/hetzner.sh) (with a list of types and places to try, as Hetzner is often full), [Docker](../examples/pools/docker.sh), [Fly](../examples/pools/fly.sh) and [Modal](../examples/pools/modal-pool.py) (all with [container-boot.sh](../examples/pools/container-boot.sh)). Each `destroy` deletes only a machine with the label (on Fly: the metadata; on Modal: the tags) `hagos-pool=<pool>`, so servers, containers, Fly Machines and Modal Sandboxes that are not the pool's are safe next to them. Modal runs the script with `uv` and your Modal login (`modal setup`). A Sandbox has no TUN device, so it is on the tailnet in userspace mode and joins with `--tunnel` (below). It lives 24 hours at most: Modal stops it then, also with work in it. It runs anywhere, mostly in the US, unless you set `MODAL_REGION` (`eu` keeps it in the EU, at 1.15x the price). It costs about $0.14 per CPU core and $0.024 per GiB of memory each hour (the script's defaults: about $0.19 an hour when idle). Fly needs an app for the machines (`fly apps create`), named in `FLY_APP`, and an org on Pay As You Go: a new org may only get shared CPUs at first (`FLY_VM_SIZE=shared-cpu-4x FLY_VM_MEMORY=4096`). Each machine gets its own single-use Tailscale key from [tailscale-key.sh](../examples/pools/tailscale-key.sh), made with your Tailscale API key or OAuth client.

**Your own copy of the scripts.** The scripts in [examples/pools](../examples/pools/) are examples: Hagos does not run them from the repo. Copy the ones you use, with `tailscale-key.sh` and `container-boot.sh` next to them, to `~/.config/hagos/pools/` on the hub, and point `create` and `destroy` there. A copy does not follow the repo: after an update of Hagos that changed a script you use, copy it again (`diff` tells you). Keep what is yours out of the scripts, so a copy stays the same as the example: settings go in the env of the command in `config.toml`, and tokens in the tools' own logins or your env.

```toml
[pools.hetzner]
create  = "HCLOUD_CONTEXT=hagos-pool ~/.config/hagos/pools/hetzner.sh create"   # hcloud context: the Hetzner project of the pool
destroy = "HCLOUD_CONTEXT=hagos-pool ~/.config/hagos/pools/hetzner.sh destroy"

[pools.modal]
create  = "MODAL_REGION=eu ~/.config/hagos/pools/modal-pool.py create"
destroy = "~/.config/hagos/pools/modal-pool.py destroy"
```

Give the pool a cloud project of its own (a Hetzner project, a Fly app, a Modal workspace or app) when you can: its token then cannot touch your other servers. For Hetzner, make a token in the new project, `hcloud context create <name>` (then `hcloud context use` your old one again), and create the firewall there (`hcloud firewall create --name agent-vm-no-inbound`, no rules).

## Node API, tunnels and headless backends

Hagos does not follow HTTP redirects when joining or leaving a hub, fetching setup or builds, or calling a machine's node API. If you use a reverse proxy, give Hagos the final hub address and have the proxy serve the requests there.

**Node API.** `machine add` and `machine sync` tell a machine which hub this is: its node on your tailnet. The watch service there then serves a small HTTP API on its tailnet address, port 8401, to those hubs only (`tailscale whois` says which node calls). The hub uses it for the watch service's stream of events (server-sent events, which also carry the rows of `list` and the room for placement), `machine list`, asking for room before a start, the files of `--attach` and the phone's photos when work starts there, and the phone app's view of the agents there. When a machine has no API (an older Hagos, no Tailscale, or a Tailscale ACL that does not let the hub reach port 8401: allow `tcp:8401` to `tag:agent-vm` next to ssh) or it does not answer, the hub uses ssh as before, and tries the API again 30 seconds later when nothing listened there (its watch service starting again), else 10 minutes later; `hagos machine list` shows which one (`VIA`) and why. Commands with a terminal (`go`, `ship`, `destroy`, starting work) and the apps on local names still go over ssh. `hagos machine remove --purge` also takes the hubs off the machine.

**Machines the hub cannot reach (`--tunnel`).** For a sandbox with no inbound connections (Tailscale userspace mode, behind NAT) or no tailnet at all, join with `hagos node join --tunnel <hub> <token>`. The hub mints a member bearer token, and the machine's watch service keeps one outbound connection open to `GET /v1/tunnel` on the hub: it streams its events up that connection and receives commands and node API requests down it (`hagos machine list` shows `VIA` as `tunnel`). In Tailscale's userspace mode (a container with no TUN device, like a Modal Sandbox) the machine has no route to the hub's tailnet address: set `HAGOS_TAILNET_PROXY=http://localhost:1055` and run `tailscaled --tun=userspace-networking --outbound-http-proxy-listen=localhost:1055`, and Hagos reaches the hub through that proxy ([container-boot.sh](../examples/pools/container-boot.sh) does both). Such a machine is still on the tailnet, and Tailscale SSH works there, so the hub keeps ssh to it: it is in Herdr's sidebar, and `machine sync` works. A machine off the tailnet has no ssh. To accept connections from machines outside the tailnet, set `api_listen = "127.0.0.1:8401"` in the hub's `config.toml` behind a TLS reverse proxy or Tailscale Funnel (the hub keeps listening on its tailnet address too, and `api_listen` is never synced to nodes). Joining without Tailscale requires `https://` (or a localhost address) so tokens and commands are never sent in clear text.

**Machines without Herdr (`backend = "plain"`).** A container that runs agents headlessly needs no terminal multiplexer. Set `backend = "plain"` in `config.toml` or `HAGOS_BACKEND=plain` in the environment: Hagos runs each agent as a detached plain process (passing `-p` to `claude`/`pi`/`agy`, `exec` to `codex`, and preserving start flags on follow-up prompts with `-c`/`exec resume --last`) and logs its output to `~/.local/state/hagos/plain/panes/` so `ReadScreen` still works. Grok Build runs with `--single` for each prompt. Hagos gives each pane its own Grok session ID so a follow-up resumes the right session even when Grok also reviewed the branch. If a run exits before creating the session, the next prompt starts a new one. In headless mode, Grok cancels requests for interactive approval by default. Configure the permissions you need in Grok or use Herdr to answer requests yourself. With `HAGOS_BACKEND=plain`, the join install script also skips installing Herdr.

## In a team

Each person runs their own fleet: their own hub (their Mac, or a small VM), their own pools, and their own tokens (`hagos machine tokens`, with a Claude token from their own seat and their own GitHub token). Machines get the hub's git identity and `~/.claude/CLAUDE.md`, so commits and PRs are theirs. Only the tailnet, and maybe the cloud account, is shared, and Hagos needs no setting for it. What needs care:

- **Tailscale.** Agents run with sudo and the machines hold your tokens, so nobody else may reach them. Give each person a tag (`tag:agent-alice`) that only they may reach and ssh to, and let those machines reach only each other and port 8401 on that person's hub. No grant may give all members `*`. The policy, with tests that make Tailscale refuse a change that lets Bob in, is in [`examples/cloud-init.yaml`](../examples/cloud-init.yaml).
- **Keys for pools.** Only Tailscale admins may make auth keys. An admin makes each person an OAuth client with the `auth_keys` scope and only their tag. Put its ID and secret in `TAILSCALE_OAUTH_CLIENT_ID` and `TAILSCALE_OAUTH_CLIENT_SECRET`, and the tag in `HAGOS_TAG`. The example pools make one single-use key per machine with it, and the client cannot make machines with anyone else's tag.
- **The cloud account.** Best is one project (Hetzner) or app (Fly) per person: your token sees only your machines, and the bill is yours. In a shared Hetzner project, Modal workspace or Docker host, set `HAGOS_OWNER=alice`: the machines get the label (on Modal: the tag) `hagos-owner=alice`, and `destroy` refuses a machine without it.
- **What it does not give.** No view of the whole team's agents, and no limit across people: each pool's `max` is the only one. When someone leaves, remove their tag, their OAuth client and their machines.

How Hagos could grow beyond one fleet per person: [docs/team-plan.md](team-plan.md).
