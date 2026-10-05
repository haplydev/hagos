---
name: agentctl
description: Manage the agentctl worktree you are running in — destroy it ("destroy yourself", "remove this worktree", "clean up, we're done"), ship it as a pull request, start a code review or read its findings ("did the review find anything?", "fix the review"), start the dev server, list agents. Use only inside an agentctl worktree (the environment has AGENTCTL_WORKTREE set, or the path contains /.worktrees/), and only when the user asks.
---

# agentctl

You are running in a git worktree that agentctl made for one task. It has its own branch, ports and Herdr workspace. The user can ask you to manage it. Run these from the worktree; they need no name. Only run them when the user asks.

These commands work outside the worktree too: they use git's data in the main checkout and talk to Herdr. If a sandbox blocks them, ask to run the command outside the sandbox.

## Destroy this worktree

`agentctl destroy`

- It first checks for uncommitted changes and for commits that exist only on this branch. If any would be lost, it refuses and lists them. Tell the user what would be lost and ask before you run `agentctl destroy --force`.
- When it succeeds, about 8 seconds later it closes this Herdr workspace, which ends your session, runs teardown (for example drops the worktree's database), and removes the worktree and its branch. So reply to the user in one short line right away and do not start other work.
- `--keep-branch` keeps the git branch.

## The code review

A second agent can review this branch (started by the user, or automatically after a commit). It never changes code; it writes its findings to `.agentctl/review.md` in this worktree, one `## N. Title` section per finding (severity, file:line, what is wrong, a fix), or just "No findings.".

- When the user asks about the review ("did the review find anything?", "what did the reviewer say?"), read `.agentctl/review.md`. If it does not exist, no review has been written yet; `agentctl list` shows whether one is running (REVIEW column: `reviewing`).
- `agentctl review --show` prints it together with its state: `clean`, `N findings`, or `outdated` (the code changed after the review), and lists the earlier reviews.
- Earlier reviews of this branch are kept in `.agentctl/reviews/` (oldest first, named by date and the commit reviewed). Use them when the user asks what changed between review rounds or whether an old finding was fixed.
- When asked to act on it: fix the findings you agree with, say briefly why for any you skip, run the relevant tests. Never commit `.agentctl/review.md`.
- The review may also arrive as a message from agentctl ("A reviewer looked at your changes…"); handle it the same way.

## Other commands

- `agentctl ship` pushes the branch and opens a draft pull request (`--ready` for a normal one). Commit your work first. `agentctl ship -n` shows the PR title and text without pushing.
- `agentctl review` starts a second agent that reviews this branch in another tab.
- `agentctl dev --no-open` starts the dev server in a "dev" tab and prints the URL.
- `agentctl share` makes the app reachable from the user's other devices on their tailnet and prints the address; `agentctl unshare` stops it.
- `agentctl list` shows all agents and worktrees, with status, review state, ports and cost.
