# agentctl

Start coding agents in [Herdr](https://herdr.dev), one git worktree per task.

```sh
agentctl                          # new worktree + claude
agentctl ENG-123                  # Linear or Sentry issue
agentctl MYAPP-JS-19E            # Sentry short ID
agentctl https://linear.app/...   # issue URL (Linear or Sentry)
agentctl "fix the flaky test"     # free text
agentctl --here ENG-123           # current checkout and branch, no worktree

agentctl list                     # running agents (all repos) + this repo's worktrees
agentctl go eng-123               # focus it in Herdr (agent name or branch)
agentctl destroy eng-123          # stop agent, teardown, remove worktree + branch

agentctl watch --install          # notifications, runs at login
```

`agentctl watch` sends a macOS notification when an agent needs your input or finishes a turn. Clicking it jumps to that agent in Herdr. It stays quiet for the agent you're already looking at. `--install` adds a LaunchAgent (`dev.agentctl.watch`) that runs it now and at every login, `--uninstall` removes it. Log: `~/Library/Logs/agentctl-watch.log`.

`destroy` works from anywhere. It refuses when there are uncommitted changes or commits that only exist on that branch; `--force` skips the check, `--keep-branch` keeps the branch.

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

`~/.config/agentctl/config.toml` (with `[repos.<name>]` sections) and `<repo>/.agentctl.toml`. See [examples/config.toml](examples/config.toml), which has a setup for myapp.

Templates in `prepare`, `setup`, `teardown`, `[env]` and `[prompts]`: `{n}`, `{branch}`, `{slug}`, `{repo}`, `{primary}`, `{worktree}`, each port name (`{DJANGO_PORT}`), `{env.NAME}` from the primary checkout's env files, and in prompts `{id}` and `{notes}`.

## Install

```sh
make install   # builds to ~/.local/bin/agentctl and restarts the watcher
```
