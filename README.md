# agentctl

Start coding agents in [Herdr](https://herdr.dev), one git worktree per task.

```sh
agentctl                          # prints help
agentctl -b my-idea               # new worktree + agent without a task
agentctl ENG-123                  # Linear or Sentry issue
agentctl MYAPP-JS-19E            # Sentry short ID
agentctl https://linear.app/...   # issue URL (Linear or Sentry)
agentctl "fix the flaky test"     # free text
agentctl --here ENG-123           # current checkout and branch, no worktree

agentctl list                     # running agents (all repos) + this repo's worktrees, -o wide for more
agentctl go eng-123               # focus it in Herdr (agent name or branch)
agentctl next                     # focus the next agent that needs you
agentctl ship eng-123             # push and open a draft PR
agentctl gc                       # remove worktrees whose PR merged or closed
agentctl destroy eng-123          # stop agent, teardown, remove worktree + branch

agentctl dev eng-123              # start the dev server, open http://eng-123.myapp.local
agentctl review eng-123 --fix     # second agent reviews, author fixes the findings
agentctl share eng-123            # open its app to your tailnet (tailscale serve)
agentctl watch --install          # notifications + local names, runs at login
```

## Ship, next, gc

- `agentctl next` focuses the next agent that needs you: waiting for input first, then finished. Run it again for the one after, like an inbox.
- `agentctl ship eng-123` pushes the branch and opens a draft PR (`--ready` for a normal one) against origin's default branch. The title and body come from the commits and the issue (`Fixes ENG-123`, so Linear and Sentry link it); no agent is asked. It refuses with uncommitted changes, and warns when the last review had findings or is out of date. With a PR already open it just pushes. `-n` shows the PR text.
- `agentctl gc` removes worktrees whose PR was merged or closed, whose branch is gone on origin, or that have no agent and no work. It keeps anything with uncommitted changes or a busy agent, shows the list and asks first (`--yes` skips, `-n` only shows). Inside a repo it looks at that repo; outside, or with `--all`, at all repos.

## Review

`agentctl review eng-123` opens a `review` tab where a second agent reviews the branch: the commits since it left origin's default branch plus uncommitted changes, checked against the issue when there is one. It uses Codex when installed (a different model gives a real second opinion), else Claude; set `review_agent` to choose. It changes no code and writes its findings to `.agentctl/review.md` (kept out of git).

- `--fix` waits for the review, then asks the agent that wrote the code to fix the findings.
- `--send` hands an existing review to that agent.
- `--show` prints the review. The file is `<worktree>/.agentctl/review.md`: a hidden folder, kept out of git.
- Re-reviews keep the earlier ones: before a new review starts, the old one moves to `.agentctl/reviews/<date>-<commit>.md`, `--show` lists them, and the new reviewer is told to check which earlier findings are fixed instead of repeating them.

`agentctl list` shows the PORTS each worktree uses right now: every TCP port a process running inside the worktree listens on (the web port first), so it also catches servers an agent started on its own. `-o wide` adds ASSIGNED, the ports agentctl gave the worktree, whether or not they are in use.

`agentctl list` shows a COST per worktree: every Claude and Pi session that ran in it (the agent, reviews, subagents), added up from their own logs: Claude Code's in `~/.claude/projects/` at API list prices, Pi's in `~/.pi/agent/sessions/` from the cost Pi records itself (any provider). Plus a total. On a Claude subscription that is what the work would have cost, not what you pay. The primary checkout shows `-` (its logs are your own sessions). Codex sessions are not counted (its logs have no cost). Results are cached per log file in `~/.local/state/agentctl/cost-cache.json`, so `list` stays fast.

`agentctl list` shows what each agent works on in the DESCRIPTION column: the agent's own terminal title (Claude and Codex set it to a short summary of the conversation), or else the task it was started with. It also shows the review state per worktree in the REVIEW column: `needed` (has changes, no review), `reviewing`, `2 findings` / `clean`, `outdated` (code changed after the review), or `-` (nothing to review).

## Whiteboard

`agentctl board eng-123` asks the agent that wrote the code to explain its change on [Whiteboard](https://github.com/devdotfast/whiteboard): what changed and why, the important flows as diagrams, and the decisions it made on its own. When it is done, the review opens in Whiteboard. The author does this rather than a reviewer, because it has the context. It starts the Whiteboard app if needed. The agent needs the Whiteboard plugin (`whiteboard connect claude`), loaded when the agent started. Set `[prompts] board` to change what it is asked.

## Picking a worktree

Leave out the name and `go`, `dev`, `review`, `board`, `ship` and `destroy` open an fzf picker with your worktrees (name, repo, status, description) and a live preview of the agent's screen. Inside a worktree (or any folder in it), `dev`, `review`, `board` and `ship` use that worktree.

## Completion

zsh completion comes with `make install` (`~/.local/share/zsh/site-functions/_agentctl`); elsewhere run `agentctl completion zsh > <dir in $fpath>/_agentctl`. Worktree names complete with their repo, status and description, e.g. after `agentctl review <Tab>`.

## Local names

`agentctl dev <agent>` runs the repo's `dev` command in a `dev` tab (with the worktree's ports) and opens `http://<agent>.<repo>.local`. `http://<repo>.local` lists all worktrees of that repo with branch, agent status and whether the app runs.

`http://main.<repo>.local` is the repo's main checkout, for every repo with a `web_port`, on the port the main checkout uses (its env file, else the base port from `[ports]`). You start its dev server yourself, as usual. Apps with relative URLs work there as they are. Apps that load their scripts from an absolute `http://localhost:<port>` (like a `JS_DEVSERVER_URL`) need that setting pointed at the name first, and then `localhost:<port>` stops loading them; agentctl never changes the main checkout for you.

The watch service makes this work:
- It publishes each name with `dns-sd -lo`: mDNS on the local-only interface, so macOS resolves it to 127.0.0.1/::1 without `/etc/hosts` or sudo, and nothing is announced on the network.
- It runs a proxy on port 80 that sends each name to the worktree's `web_port` and keeps the `Host` header, so the app sees its own name. macOS only lets normal users listen on port 80 on all interfaces, so the proxy refuses requests that don't come from this machine.

**HTTPS.** The proxy also serves every name on port 443 with certificates from agentctl's own local CA (in `~/.local/state/agentctl/ca`, made on first use). The CA is name-constrained to `.local`: browsers reject anything it signs for another domain, so trusting it cannot be abused for real sites. Trust it once with `agentctl watch --trust` (macOS asks for your password; Firefox has its own store, import `ca.pem` there); `--untrust` removes it. Set `https = true` (globally or per repo) and plain http requests are redirected to https (307, so browsers do not remember it), `agentctl dev` opens `https://…`, and `{url}` in `[env]`/`[files]` becomes `https://<name>`. Apps that load scripts by absolute URL must use `{url}`, since an https page cannot load `http://` scripts. Behind the proxy the app sees `X-Forwarded-Proto: https` (Django: `SECURE_PROXY_SSL_HEADER`). curl, Python and Node do not use the keychain; pass `--cacert ~/.local/state/agentctl/ca/ca.pem` or similar.

**Tailscale.** `agentctl share eng-123` opens a worktree's app to the devices on your tailnet (never the public internet) with `tailscale serve`: its own HTTPS port on this Mac's tailnet name, e.g. `https://my-mac.tail1234.ts.net:8443`, with a real certificate from Tailscale, so other devices need no setup. The worktree's `{url}` becomes that address (so `[env]`/`[files]` follow) and its dev server restarts; while shared, use that address on this Mac too. `agentctl unshare eng-123` (and `destroy`) turns it off and puts the local name back. Needs Tailscale running with HTTPS certificates on for the tailnet (admin console, DNS page).

Set `dev` and `web_port` per repo. Use `[files]` to write per-worktree config files, e.g. a local settings file that points the app's base URL at the name.

`agentctl watch` sends a macOS notification when an agent needs your input or finishes a turn. Clicking it jumps to that agent in Herdr. It stays quiet for the agent you're already looking at. `--install` adds a LaunchAgent (`dev.agentctl.watch`) that runs it now and at every login, `--uninstall` removes it. Log: `~/Library/Logs/agentctl-watch.log`.

**Ask the agent.** agentctl installs a small `agentctl` skill for Claude Code (`~/.claude/skills/agentctl`), Codex (`~/.codex/skills/agentctl`), Pi (`~/.pi/agent/skills/agentctl`) and Antigravity (`~/.gemini/config/skills/agentctl`, agent kind `agy`), so inside a worktree you can just tell the agent "destroy yourself", "ship it", "review this" or "start the dev server". `agentctl destroy` run inside a worktree (no name needed) checks for lost work, answers right away, and a detached process closes the workspace, runs teardown and removes the worktree about 8 seconds later; you get a notification when it is done (log: `~/Library/Logs/agentctl-destroy.log`). Codex may ask to run it outside its sandbox.

`destroy` works from anywhere. It also stops processes still running in the worktree (some dev servers, like Caddy, survive their tab closing). It refuses when there are uncommitted changes or commits that only exist on that branch; `--force` skips the check, `--keep-branch` keeps the branch.

## From anywhere

You don't have to `cd` into a repo first. Outside a repo, agentctl picks one like this:

1. `--repo myapp` (a name, or a path)
2. from the issue ID: Sentry short IDs start with the project name (`MYAPP-2TB` → myapp), and `linear_teams` / `sentry_projects` in a repo's config map other prefixes
3. otherwise it asks, with fzf when installed (a numbered list if not). `default_repo` is listed first, so Enter picks it
4. with no terminal to ask in (a script), it uses `default_repo`

Repos are found under `repos_dirs` (default `~/dev`, `~/src`, `~/code`, `~/projects`, four levels deep), plus any `[repos.<name>] path`.

## What happens

1. Makes a branch from the task, starting with your login name (`you/eng-123`, `you/sentry-myapp-js-19e`, `you/fix-the-flaky-test`), based on a fresh `origin/<default branch>`.
2. `git worktree add` puts the worktree in `<repo>/.worktrees/<slug>` (added to `.git/info/exclude`). Being inside the repo means Claude's folder trust carries over.
3. Picks a free port slot N and writes the ports to the worktree's `.env`, plus `AGENTCTL_SLOT=N`. A slot is free when none of its ports are listening and no other worktree's `.env` claims them.
4. Runs the `prepare` commands in your terminal. Nothing in Herdr has opened a shell there yet, so shell hooks (mise, direnv) see a ready worktree.
5. Opens the worktree in Herdr with two tabs with the port env set: `claude` (the agent, with the task prompt) and `shell` (runs the `setup` commands).

Running `agentctl ENG-123` again reuses the worktree and points you to the running agent.

## Issue IDs

`TEAM-123` fits both Linear and Sentry. If you don't say, the agent looks it up in Linear first, then Sentry (it uses its own MCP tools). Letters in the suffix or several dashes (`MYAPP-JS-19E`) mean Sentry. To skip the guessing, use `--linear` / `--sentry`, or set `linear_teams` / `sentry_projects` in the config. Text after the ID is passed on: `agentctl ENG-123 "backend only"`.

## Ports

Without config, agentctl reads `PORT` and `*_PORT` from `.env`, `.env.local`, `.env.example` in the primary checkout and moves them by `N * 10`. Ports for shared services (Postgres, Redis, RabbitMQ, ...) are left alone. Set `[ports]` to control it exactly.

## Config

`agentctl config init` sets up a new repo: Claude studies it read-only (dependencies, dev server, ports, database, settings a second copy needs), drafts a `[repos.<name>]` section with a comment on each choice, agentctl checks that it loads, shows it and asks before writing it to the home config (`--local` writes `<repo>/.agentctl.toml` instead, to share with the team; `--yes` skips the question). It takes a few minutes. The old file is kept as `.bak`.

`agentctl config` prints the config in use for the current repo (`--repo NAME` for another), merged from all files, and lists the files it came from. `agentctl config edit` opens the home config in `$EDITOR`.

`~/.config/agentctl/config.toml` (with `[repos.<name>]` sections) and `<repo>/.agentctl.toml`. See [examples/config.toml](examples/config.toml) for all keys and an example repo setup. Keep your own repo setups in the home folder config, not in this repo.

Templates in `prepare`, `setup`, `teardown`, `dev`, `[env]`, `[files]` and `[prompts]`: `{n}`, `{host}` (`eng-123.myapp.local`), `{url}` (`https://eng-123.myapp.local`, or `http://` without `https = true`), `{branch}`, `{slug}`, `{repo}`, `{primary}`, `{worktree}`, each port name (`{PORT}`), `{env.NAME}` from the primary checkout's env files, and in prompts `{id}` and `{notes}`.

## Doctor

`agentctl doctor` checks the setup and prints a fix for each problem: the tools and their versions (Herdr and its server, the agents, gh and its login, fzf, terminal-notifier, Whiteboard), that the config loads and its repos exist, the watch service (running, starts at login, runs this build), the proxy and name lookups, shell completion, and inside a repo its origin, ports, dev command and the commands `prepare`/`setup` use. It changes nothing. Handy on a new machine.

## Install

```sh
make install   # builds to ~/.local/bin/agentctl, installs zsh completion, restarts the watcher
```
