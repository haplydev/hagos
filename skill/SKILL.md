---
name: agentctl
description: Manage the agentctl worktree you are running in — destroy it ("destroy yourself", "remove this worktree", "clean up, we're done"), ship it as a pull request, start a code review, start the dev server, list agents. Use only inside an agentctl worktree (the environment has AGENTCTL_WORKTREE set, or the path contains /.worktrees/), and only when the user asks.
---

# agentctl

You are running in a git worktree that agentctl made for one task. It has its own branch, ports and Herdr workspace. The user can ask you to manage it. Run these from the worktree; they need no name. Only run them when the user asks.

These commands work outside the worktree too: they use git's data in the main checkout and talk to Herdr. If a sandbox blocks them, ask to run the command outside the sandbox.

## Destroy this worktree

`agentctl destroy`

- It first checks for uncommitted changes and for commits that exist only on this branch. If any would be lost, it refuses and lists them. Tell the user what would be lost and ask before you run `agentctl destroy --force`.
- When it succeeds, about 8 seconds later it closes this Herdr workspace, which ends your session, runs teardown (for example drops the worktree's database), and removes the worktree and its branch. So reply to the user in one short line right away and do not start other work.
- `--keep-branch` keeps the git branch.

## Other commands

- `agentctl ship` pushes the branch and opens a draft pull request (`--ready` for a normal one). Commit your work first. `agentctl ship -n` shows the PR title and text without pushing.
- `agentctl review` starts a second agent that reviews this branch in another tab. `agentctl review --show` prints its findings.
- `agentctl dev --no-open` starts the dev server in a "dev" tab and prints the URL.
- `agentctl list` shows all agents and worktrees, with status, review state, ports and cost.
