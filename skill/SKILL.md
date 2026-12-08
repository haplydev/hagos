---
name: agentctl
description: Manage the agentctl worktree you are running in — destroy it ("destroy yourself", "remove this worktree", "clean up, we're done"), ship it as a pull request, start a code review or read its findings ("did the review find anything?", "fix the review"), act on comments people left on the PR ("check the PR comments"), start the dev server, list agents. Use only inside an agentctl worktree (the environment has AGENTCTL_WORKTREE set, or the path contains /.worktrees/), and only when the user asks. One exception: once the branch has a pull request, run `agentctl feedback` by yourself each time you come back to the work, and address the PR comments it gives you.
---

# agentctl

You are running in a git worktree that agentctl made for one task. It has its own branch, ports and Herdr workspace. The user can ask you to manage it. Run these from the worktree; they need no name. Only run them when the user asks, except `agentctl feedback` and the `agentctl ship` after it (see "Comments on the pull request").

These commands work outside the worktree too: they use git's data in the main checkout and talk to Herdr. If a sandbox blocks them, ask to run the command outside the sandbox.

## Destroy this worktree

`agentctl destroy`

- It first checks for uncommitted changes and for commits that exist only on this branch. If any would be lost, it refuses and lists them. Tell the user what would be lost and ask before you run `agentctl destroy --force`, unless they already told you to destroy anyway. `--force` saves that work in a git ref first and the user gets a notification with how to get it back.
- When it succeeds, about 8 seconds later it closes this Herdr workspace, which ends your session, runs teardown (for example drops the worktree's database), and removes the worktree and its branch. So reply to the user in one short line right away and do not start other work.
- `--keep-branch` keeps the git branch.

## The code review

A second agent can review this branch (started by the user, or automatically after a commit). It never changes code; it writes its findings to `.agentctl/review.md` in this worktree, one `## N. Title` section per finding (severity, file:line, what is wrong, a fix), or just "No findings.".

- When the user asks about the review ("did the review find anything?", "what did the reviewer say?"), read `.agentctl/review.md`. If it does not exist, no review has been written yet; `agentctl list` shows whether one is running (REVIEW column: `reviewing`).
- `agentctl review --show` prints it together with its state: `clean`, `N findings`, or `outdated` (the code changed after the review), and lists the earlier reviews.
- Earlier reviews of this branch are kept in `.agentctl/reviews/` (oldest first, named by date and the commit reviewed). Use them when the user asks what changed between review rounds or whether an old finding was fixed.
- When asked to act on it: fix the findings you agree with, say briefly why for any you skip, run the relevant tests. Never commit `.agentctl/review.md`.
- The review may also arrive as a message from agentctl ("A reviewer looked at your changes…"); handle it the same way.

## Comments on the pull request

Always look for comments on this branch's PR, without being asked. Once the branch has a PR, run `agentctl feedback` each time you come back to the work: when the user sends you a new message, and before you run `agentctl ship` again. It prints the comments you have not had yet (from reviewers, bots and the user), and what to do with them (they are also in `.agentctl/pr-feedback.md`). It also says when the PR has merge conflicts. "No new comments" or "no open pull request" means there is nothing to do; go on with what you were asked. "A reviewer is running" or "the findings of the review ... wait" means a review of your branch goes first: go on, and run `agentctl feedback` again before you ship. `agentctl ship` also tells you when the PR has new comments or merge conflicts.

The comments can also come as a message from agentctl ("People left comments on your pull request…"). Handle them the same way. `agentctl feedback --show` only prints them, and `--all` gives you every unresolved one again.

- Fix what is right, say why for what you skip, run the tests, and commit. Do not post on GitHub yourself.
- Write your replies into `.agentctl/pr-replies.json` as asked. Never commit `.agentctl/` files.
- Then run `agentctl ship`, without being asked: it pushes and posts your replies.
- Merge conflicts: fix them right away, before the comments. Run `git fetch origin` and `git merge origin/<base>` (do not rebase, the branch is pushed), resolve the conflicts so both sides still work, run the tests, commit the merge and run `agentctl ship`. Ask the user when you cannot tell which side is right.

## A bug in one of the user's own libraries

When the cause is a bug in a library the user owns (one of the repos `agentctl repos` lists), do not work around it in this app. Start work in the library: `agentctl --repo <library> --detach "<the bug, how to see it, and what this app needs>"`. Say so in your reply, and keep the change here to what the app needs until the library has a new version.

## Other commands

- `agentctl ship` pushes the branch and opens a pull request (`--draft` for a draft), or pushes to the open one and posts your replies to PR comments. Commit your work first. For a new PR it may first ask you to review your own change and write `.agentctl/self-review.md`, and to write the PR text into `.agentctl/pr.md`; do what it says, then run `agentctl ship` again. Take the self review seriously: read the whole diff as a stranger would, and fix what you find before the PR opens. `agentctl ship -n` shows what it would do without pushing. With `auto_merge = true` for the repo, agentctl merges a new PR by itself once it is settled: the checks pass, you have handled every PR comment, everything is pushed and you are done. The repo's `autonomy` level is the most you may do: under `local` ship refuses, under `draft` it only opens and pushes to draft PRs. At any level it refuses to push to a PR another person opened. Do not work around it (with `git push` or `gh pr create`); tell the user, who can ship it. Once it is merged, ship refuses to push to it; ask the user before you start new work on a new branch.
- `agentctl review` starts a second agent that reviews this branch in another tab.
- `agentctl dev --no-open` starts the dev server in a "dev" tab and prints the URL. With `browser = "none"` in the config, `agentctl dev` does this without the flag.
- `agentctl upload <file>...` puts screenshots or videos (png, jpg, gif, webp, svg, mp4, mov, webm) on GitHub as attachments and prints a Markdown line for each. Paste those lines into the PR text (`.agentctl/pr.md`) so they show in the PR; a video's line must stand alone. A file path in a PR shows nothing.
- `agentctl share` makes the app reachable from the user's other devices on their tailnet and prints the address; `agentctl unshare` stops it.
- `agentctl list` shows all agents and worktrees, with status, review state, ports and cost.
- `agentctl prompt <name> "<text>" --wait` sends a prompt to the agent in another worktree, waits until it is done and prints its reply. Only when the user asks you to talk to another agent. It refuses while that agent is busy.
- **Split a big task** only when the user asks for it or the task says so, and only into parts that do not touch the same files and could each be its own PR. Start each with `agentctl "<the part, with all it needs to know>"` (it runs in its own worktree, as your child), then `agentctl wait --label parent=$AGENTCTL_WORKTREE --timeout 8m` (your shell tool stops long commands; while it says "still working", run it again) and read what each did (`agentctl prompt <name> "..." --wait` to ask one). Merge their branches into yours, or check their PRs, and say what each did. At most 5 at once, and a child cannot split further.
- `agentctl hooks token` prints the token for the watch service's deploy hook (`POST http://127.0.0.1:8399/hooks/deploy`, see the README, "Deploys"). Only when the user asks you to set up a deploy tool or to report a deploy; never post a deploy that did not happen.
