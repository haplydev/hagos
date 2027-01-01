# Configuration, ports and setup

Config files, per-worktree options, port allocation, shell completion, `hagos doctor`, `hagos logs`, and migrating from `agentctl`.

## Config

`hagos config init` sets up a new repo. Claude studies the repo read-only: dependencies, dev server, ports, database, and the settings a second copy needs. It drafts a `[repos.<name>]` section with a comment on each choice. Hagos checks that it loads, shows it, and asks before it writes it to the home config. When the repo's home config changed while it ran (say the phone's loop editor saved a loop), it writes nothing and asks you to run it again. It takes a minute or two. Without Claude Code, or when the repo's harness is `agy`, Antigravity does it.

- `--local` writes `<repo>/hagos.toml` instead, to share with the team. `--yes` skips the question.
- The old file is kept as `.bak`.
- If the repo has config already, init asks first: improve it (the agent starts from it and keeps what you wrote), or start over.
- If the home config has `[repos.<name>]` and you run `config init --local`, Hagos offers to copy that section to `<repo>/hagos.toml` as it is, without an agent. The other way works too: `config init` without `--local` offers to copy `<repo>/hagos.toml` to the home config. The file you copy from is not changed. `merge_checks` and `merge_command` stay in the home config.

`hagos config` prints the config in use for the current repo (`--repo NAME` for another), merged from all files, and lists the files it came from. `hagos config edit` opens `~/.config/hagos/config.toml` in `$VISUAL` or `$EDITOR`.

Config lives in `~/.config/hagos/config.toml` (top level for all repos, `[repos.<name>]` sections per repo) and `<repo>/hagos.toml`, which wins. The repo file can also be called `.hagos.toml`, if you want it hidden. When a repo has both, only `hagos.toml` is read, and `hagos doctor` tells you. `config init --local` writes to the one the repo has, and to `hagos.toml` when it has none. A Hagos older than v0.1.0 only reads `.hagos.toml`. On a machine that runs one, `autonomy` and `plan_gate` in a `hagos.toml` do nothing, so agents there get more freedom than the repo wants. Update every machine (`hagos machine sync --all`) before you use `hagos.toml`, or keep `.hagos.toml`. One worktree can have its own options on top (`-c`, below). See [`examples/config.toml`](../examples/config.toml) for all keys and an example repo setup. Keep your own repo setups in the home folder config, not in this repo.

A repo's home config can also have a file of its own: `~/.config/hagos/repos/<name>.toml`, with the keys of `[repos.<name>]` at its top level (`[ports]` in place of `[repos.<name>.ports]`), as in `hagos.toml`. It is the same as the section in `config.toml`, so a repo has one or the other, not both. Plugins, pools, [`github_app`](plugins.md#approve-trusted-ripple-upgrades) and [`voice`](local-names-and-phone.md#call-hagos) stay at the top level of `config.toml`. Once the `repos` folder is there, `hagos config init`, `hagos loop add` and the web app write a new repo to its own file. Machine sync sends the files along as `[repos.<name>]` sections.

### Edit settings in the web app

Open **⋯ → Config** on the dashboard, then choose **Hub defaults**, **Plugins** or a repo. For hub defaults and repos, the file and section appear under the picker. Repos with the same directory name share their home settings, even under different owners.

- **New work** lets you pick the harness, when a plan needs approval, the child agent limit and the [autonomy level](shipping-and-reviews.md#autonomy). Under **Hub defaults** you can also choose a default repo with a unique name. The harness you pick for a start in **New work** still takes priority.
- **Pull requests** covers opening a PR, writing its text, self-review, automatic reviews, the reviewer and round limit, sending comments and failed checks to the agent, an agent that fixes a broken main, auto-merge, pulling after a merge and automatic cleanup.

Choose **Default** or clear a number to remove an override. For example, if the hub has auto-review on and the checkout leaves it unset, **Off** turns it off for this repo and **Default (On)** follows the hub again. The form shows when the checkout sets a value too. The usual limits on `autonomy` and `plan_gate` still apply.

**Save changes** updates only the edited keys in the home config on this hub. If someone changed the settings since you opened them, **Reload** gets the new values after you confirm discarding your edits. To copy hub defaults and repo settings to other machines, [sync the config](machines.md) after saving.

**[Plugins](plugins.md#manage-plugins-in-the-web-app)** lists the hub’s plugins. Start with **Ready to set up** to enable an installed plugin for the first time. You can choose Renovate’s repos and actions, change the Digest schedule, adjust Budget thresholds and turn configured plugins on or off. Plugin settings stay on this hub when you sync. Edit other keys, including shell commands, in the files on the hub.

### Options for one worktree (`-c`)

`-c key=value` sets a config option for the new worktree only, like `git -c`. Repeat it for more:

```sh
hagos -c auto_pr_feedback=false -c auto_review=false -b renovate/foo "Review this branch."
```

The value is TOML: `false`, `2`, `["coderabbitai"]`. A single word needs no quotes (`-c auto_ship=draft`), and `-c env.TENANT=acme` sets one key of a table. Hagos saves them, and they win over the config files, so the watch service (`auto_pr_feedback`, `auto_review`, `auto_merge`, ...) and every command for that worktree follow them. `--ship` and `--no-ship` are saved too, as `auto_ship`. They go when Hagos removes the worktree, and a new worktree Hagos makes starts without old ones. After a `git worktree remove` by hand they stay, and a worktree you make by hand at the same path gets them. To change them, start in the same branch again with another `-c`, or edit the file: it is in `~/.local/state/hagos/worktrees`, and `hagos config` in the worktree lists it. It is not in the worktree itself, as some options are commands that run outside an agent's sandbox, and neither the agent nor the branch may set those. New work you start from inside the worktree does not take them over. They also follow work in the queue (`--detach`) and on another machine (`--on`). `-c` does not go with `--here`, which makes no worktree.

These keys are for the machine or the whole repo, so `-c` refuses them: `plugins`, `github_app`, `voice`, `pools`, `machines`, `repos_dirs`, [`repo_routes`](workflow.md#from-anywhere), `default_repo`, `new_repos_dir`, `worktree_dir`, `loops`, `proxy_port`, `https_port`, `account`, `default_machine`, `backend`, `env_file`, and `repos` and `path`. It also refuses [`merge_checks` and `merge_command`](shipping-and-reviews.md#merge-without-required-checks), which say what an agent's PR must pass.

### Template placeholders

Templates in `prepare`, `setup`, `teardown`, `dev`, `[env]`, `[files]` and `[prompts]`: `{n}`, `{host}` (`eng-123.myapp.local`), `{url}` (`https://eng-123.myapp.local`, or `http://` without `https = true`, or the tailnet address while shared), `{branch}`, `{slug}`, `{repo}`, `{primary}`, `{worktree}`, each port name (`{PORT}`), `{env.NAME}` from the primary checkout's `env_file` and `copy` files, and in prompts `{id}` and `{notes}`. Which ones a prompt has depends on the prompt: see `[prompts]` in [`examples/config.toml`](../examples/config.toml).

`{ws.<repo>.url:<address>}` is the address of the piece in that repo while the pieces of a [workstream](workflow.md#workstreams-one-goal-in-more-repos) run together (`hagos ws dev`), else the address after the colon. That one is needed, and can have a placeholder in it: `{ws.api.url:{env.API_URL}}`. `prepare` and `setup` run before the pieces run together, so there it is the address after the colon.

## Ports

Without config, Hagos reads `PORT` and `*_PORT` from the env files in the primary checkout (the `copy` files, `env_file`, `.env.example`, `.env.sample`, `.env.development`) and uses them as base ports. The main checkout keeps the base ports. Each worktree gets the lowest free slot N, starting at 1, and its ports are base + `N * port_stride` (default 10).

Ports for shared services (one Postgres, one Redis, ...) are not moved. Hagos knows them by name only: a key that contains `PG`, `POSTGRES`, `DB`, `DATABASE`, `REDIS`, `MYSQL`, `MONGO`, `RABBIT`, `AMQP`, `KAFKA`, `SMTP`, `SFTP`, `SSH`, `ELASTIC` or `MEMCACHE` (any case, anywhere in the name) is left alone. Set `[ports]` to control it exactly.

## Tools

A repo lists the tools it needs (Go, Node, Python...) for [mise](https://mise.jdx.dev), in `mise.toml` or another file mise reads (`.mise.toml`, `.config/mise.toml`, `.config/mise/config.toml`, `mise/config.toml`, `.tool-versions`):

```toml
[tools]
go = "1.27"
node = "24"
```

Then each new worktree runs `mise install` before `prepare`. It puts the tools' folders (`mise bin-paths`) first in PATH for `prepare` and the agent's tabs, also when the watch service starts the work. When `mise install` fails, the start fails. It is quick when the tools are there already. `mise = false` in the repo's config skips it, for a repo whose `.tool-versions` is for asdf.

Without mise, a machine outside a fleet (like your Mac) gives a warning and the start goes on. `hagos doctor` tells you too. A fleet's Linux machine instead gets mise (in `~/.local/bin`, from mise's own installer) the first time a worktree there needs it. Its shims go in PATH in `~/.bashrc`, so you get the tools over ssh too: a shim runs the version that the repo of the folder lists. There, a repo with a `package.json` also gets Node (`mise use --global node@lts`) when the machine has none, even if the repo lists no tools or only pnpm. A new pool machine has no Node, while your Mac may have it from elsewhere.

## Completion

zsh completion comes with Homebrew and `make install` (`~/.local/share/zsh/site-functions/_hagos`); elsewhere run `hagos completion zsh > <dir in $fpath>/_hagos`. Worktree names complete with their repo, status and description, e.g. after `hagos review <Tab>`.

## Doctor

`hagos doctor` checks the setup and prints a fix for each problem. It changes nothing. Handy on a new machine. It checks:

- the tools and their versions: Herdr and its server, the agents (also that macOS does not block them), gh and its login, fzf, terminal-notifier, hunk
- that the config loads and its repos exist
- the watch service (running, starts at login, runs this build), the proxy and name lookups, HTTPS trust (keychain, Firefox, command line tools), and Chrome for the element picker's screenshots
- the usage proxy when Claude Code uses it, and Antigravity's `statusLine` hook when installed
- that the newest session logs of each harness still parse (cost and replies; a harness update can change them)
- your plugins, the agent skill, iOS notifications, Tailscale and the phone app, other machines, and shell completion
- inside a repo: its origin, autonomy, ports, dev command, and the commands `prepare` and `setup` use

`hagos doctor --all` runs it on every machine.

## Logs

`hagos logs` prints the last 50 lines of the watch service's log. `hagos logs usage` shows the usage proxy's and `hagos logs destroy` the log of destroys that ran in the background. `-f` prints new lines as they come (Ctrl-C stops), `--all` the whole log, and `--on <machine>` shows another machine's. On macOS the logs are in `~/Library/Logs/hagos-<name>.log`, on Linux in `~/.local/state/hagos/`. When systemd runs the watch service (Linux, after `hagos watch --install`), `hagos logs` reads its log with `journalctl`. It needs no Herdr or config, so it works when those are broken.

## Migrating from agentctl

Hagos was called `agentctl`. `make install` moves what the old name left behind, and what it cannot move is still read:

- `agentctl` stays as a link to `hagos`, so running agents, scripts and Herdr's config keep working. The old `agentctl-*` plugins, the skill, the Claude Code mods and the zsh completion are replaced.
- `~/.config/agentctl` and `~/.local/state/agentctl` move to `hagos` on the first run of any `hagos` command, with a link at the old place. When both are there, nothing moves and `hagos` says so.
- The LaunchAgents `dev.agentctl.watch` and `dev.agentctl.usage` become `dev.hagos.*` (on Linux, `agentctl-watch.service` becomes `hagos-watch.service`).
- Each worktree's `.agentctl/` becomes `.hagos/`, with a link at `.agentctl`, so an agent with the old path in its prompt still finds its files. `make install` does it for the repos Hagos finds, and keeps the link out of git where an early build did not; any `hagos` command does it for the checkout it runs in.
- On a fleet's machines, `node setup` (run by `machine sync`) and `node join` do the same, and make the old `agentctl` binary a link to `hagos`.
- Still read: `AGENTCTL_*` env vars (agents started before), a repo's `.agentctl.toml` when it has no `hagos.toml` or `.hagos.toml` (`hagos doctor` reminds you to `git mv` it to `hagos.toml`), `AGENTCTL_SLOT` in a worktree's env file, tokens in the keychain under the old names, PR replies marked `<!-- agentctl:reply -->`, work saved in `refs/agentctl/destroyed/` (pruned as before), wip refs in `refs/agentctl/wip/` (`hagos resume` lists them), and your own plugins called `agentctl-<name>` (they also get the `AGENTCTL_PLUGIN_*` names).
