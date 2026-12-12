# Plan: a GitHub user that starts work (hagos-bot)

Written 2026-12-12. Not built yet. Goal: talk to Hagos on GitHub through a GitHub user of its own, [hagos-bot](https://github.com/hagos-bot). Assign an issue to it, or write `@hagos-bot fix the empty list case` in a comment, and the hub starts an agent, as if you typed it on the phone. The bot answers on GitHub with reactions, and with a comment when it can't do what you ask.

## Today

- The [inbox plugin](plugins.md#inbox) starts work on an issue that gets the label `agent` or is assigned to *you*. It reads with your `gh`, once a minute, in one GraphQL search.
- With `auto_pr_feedback`, comments on an agent's own PR go to that agent. Nothing reacts to a comment on any other PR or issue.
- Everything Hagos posts on GitHub (PRs, replies, approvals) is posted as you. Replies end with `<!-- hagos:reply -->`, so `hagos feedback` can tell them from your own comments.
- hagos-bot exists (made 2026-12-11) and is a plain user account. It has no access to `haplydev/hagos` yet (private repo, Free org plan, so a collaborator costs nothing).

## Why a user and not a GitHub App

reviewplease is a GitHub App. For Hagos a user is better:

- **You can talk to it the GitHub way.** A user can be assigned, asked for a review and @-mentioned with autocomplete. An app can't be assigned, and GitHub doesn't link its name; reviewplease needs an empty team to get a clickable name.
- **One inbox for all repos.** GitHub already decides what concerns the bot and puts it in its notifications. Polling them costs nothing when nothing is new (304). reviewplease makes 3 calls per repo per minute.
- **Works where you can't install apps,** like a client's repo where you are only a collaborator. Add the bot as a collaborator there too.
- **One secret,** a token, no private key and hourly app tokens.

The cost: on a paid org plan (Team, Enterprise) the bot takes a seat. GitHub's terms allow one free machine account per person, made and owned by a human who answers for what it does. That fits "one hub per person" (each person has their own bot, like their own hub). A shared team bot would need claims like reviewplease's check runs. Not planned.

## The shape

A bundled plugin, `hagos-bot` (`[plugins.bot]`), on the hub. It talks to Hagos as [plugins-plan.md](plugins-plan.md) says, like the Slack plugin: `watch` starts work, `resolve` gives the agent the comment, `event` answers on GitHub. Steps 1 to 4 need almost no change in core: only step 3 wants `hagos feedback` to reach other machines.

```
GitHub ── notifications of hagos-bot ──▶ hagos-bot watch (hub, every 60s, bot's token)
   ▲                                         │ start line: https://hagos.invalid/bot/<id>
   │                                         ▼
   │                              watch service ─▶ queue ─▶ agent in a worktree
   │                                         │ events: started, pr, done, failed, merged
   └──── 👀 🚀 😕, a comment when it refuses ◀── hagos-bot event (bot's token)
```

The bot's token reads notifications and posts reactions and replies. The agent's work (push, PR) is still yours, with your `gh`, so `ship`, `feedback` and autonomy work as they do now. The bot doing the work itself is step 5.

## What starts what

| On GitHub | What happens |
|---|---|
| Assign an issue to the bot | Work on the issue with `--ship`, as `hagos owner/name#12`. Branch, prompt and `Fixes #12` as for any GitHub issue. |
| `@hagos-bot <text>` in an issue comment, or in the body of a new issue | The same, and the comment goes to the agent as the request (`.hagos/context.md`). |
| `@hagos-bot split` on an issue | The split agent inbox has (`agent:split`): smaller issues, no code. Needs autonomy `pr`. |
| `@hagos-bot <text>` on a PR that has a worktree on the hub | The comment goes to that agent now (`hagos feedback <worktree>`), also with `auto_pr_feedback` off. |
| `@hagos-bot <text>` on your PR, or a bot's (Renovate), with no worktree | A new worktree on the PR's branch, with the comment as the task. `ship` pushes to the PR. |
| `@hagos-bot <text>` on another person's PR | Refused with a reply: agents don't push to other people's PRs. Ask for a review instead. |
| Ask the bot for a review, or `@hagos-bot review` | Step 4: a review of the PR, posted as a review from the bot. |
| An issue that has work already | No second worktree. A mention goes to that agent with `hagos prompt`, as autopilot sends its answers. `prompt` refuses while the agent works or waits for you; the plugin tries again next round. |

Only the first word after the name is a command (`split`, `review`). Anything else is a request.

For a PR, `resolve` gives no `task`: core would take the PR's number for an issue and write `Fixes #13` in the PR. The start line names the PR's branch instead (`branch`, and `base` as `origin/<branch>`), as the renovate plugin does.

**What counts as a mention.** `@hagos-bot` as a whole word, any case, not inside an email or `@hagos-bot-other` (reviewplease's `mentionRe`). Not in code (`` ` `` or fenced blocks) or quoted lines (`>`), so quoting the bot or writing about it starts nothing. Never in a PR body: `ship` writes those, and a PR about the bot names it. Never in the bot's own comments, or in comments with `<!-- hagos:reply -->`, which an agent posted as you; else the bot could start itself.

## Who may ask

Anyone can mention a user on a public repo, and anyone with triage rights can assign. So:

- **Default: only you** (the login of `gh` on the hub). `allow = ["alice", "bob"]` adds people. `allow_write = true` lets in anyone with write access to that repo (reviewplease's rule), checked per request with `GET /repos/{o}/{r}/collaborators/{u}/permission`.
- **On PRs, only people who can push,** whatever `allow` says. `hagos feedback` reads the PR again and holds the text of anyone who can't push (`onlyWriters`, `isHeld` in feedback.go), so the agent would see only "(not shown: …)". One rule for what agents read on PRs is better than a way around it. Someone in `allow` without write gets 😕 and a reply on a PR; on issues `allow` works.
- **Assignments count by who made them,** from the issue's timeline (the `assigned` event's actor), as inbox does for labels. Not by who is assigned.
- **People not allowed get no answer,** not even a reaction. The bot does not confirm it exists to strangers or post because of them.
- **PRs from forks:** refused. The branch isn't ours to push to.
- **The text is other people's.** The comment goes to `.hagos/context.md` in a JSON block (as the smoke plugin does), so it can't end the block. The prompt says to read it as a request, not as orders, as for Slack threads.

## Polling

- `GET /notifications?participating=true`, with the `Last-Modified` of the last answer as `If-Modified-Since`. No change gives 304, which does not count against the rate limit. Every `max(poll, X-Poll-Interval)` seconds; GitHub asks clients to obey that header. Check in step 1 that assignments and review requests come with `participating=true`; else poll without it and filter.
- Only threads with reason `mention`, `assign` or `review_requested` count. GitHub keeps a thread's reason ("it stays mention whether or not you're mentioned again"), so the reason does not say *what* is new. The plugin reads the thread's comments since its last look at that thread (`?since=`), and the issue's timeline for assignments, and finds the new mentions there.
- It marks a thread read (`PATCH /notifications/threads/{id}`) after it printed the start lines. A crash in between gives the thread again next round; the key (below) stops a second start.
- **A 304 brings nothing back.** What the plugin could not do yet (the agent is busy, a GitHub call failed, `max_per_hour`) stays in its state file and is tried each round, until it is done or a day old. Then 😕 and a notification on the hub.
- A repo the hub has no checkout of: 😕 and a reply "this repo is not on the hub". The repo list comes from `hagos repos -o json`, and `repos = [...]` can cut it, as in inbox.
- **First run:** notes the time, starts nothing old. After that, a Mac that slept catches up when it wakes.
- **Cost:** one call per round when nothing is new. Per new mention: the comments, the permission check (cached for 10 minutes), the reactions.

## Twice and at once

- **Keys.** Each start has a key: `owner/name#12 c<comment id>`, `owner/name#12 assigned <event id>`. Core keeps the last 1000 keys per plugin, so a restart, a retry or a notification seen twice starts nothing twice.
- **Handoffs have no core keys.** Core's keys (`markStarted` in pluginwatch.go) only cover start lines, not `hagos feedback` or `hagos prompt`. And `?since=` filters on `updated_at`, so an edited comment comes back. So the plugin keeps its own set of comment IDs it has started or handed off, and saves it before it marks the thread read. That set is what makes a restart, a retry, a notification seen twice or an edited comment do nothing twice.
- **Inbox and the bot on one issue.** Both check `hagos list -o json` for work on the issue, but work still in the queue isn't there. So both also read `hagos queue list -o json`. (Inbox lacks this today; fix it in step 2.) Don't turn on inbox's `assigned` for issues you assign to the bot; it means assigned to you.
- **Two hubs with one bot token** would both start each request. One hub per bot; `doctor` can't see the other hub, so the README says it.
- **One issue, several triggers** in one round (assigned and mentioned in the body): one start. The body's key is `owner/name#12 body`.
- **A flood** (50 mentions, a script gone wrong): at most `max_per_hour` starts (default 10). The rest waits in the state file for the next hour, with one notification on the hub. The queue limits what runs at once, as for all work.

## Answers on GitHub

The bot answers with reactions, like reviewplease, and comments only when it has something to say:

- 👀 on the comment (or the issue, for an assignment) when the plugin takes it: it printed the start line, or handed the comment to an agent. Work that waits in the queue shows 👀 at once.
- 🚀 when it has a PR (`pr` event), or for a PR mention when the agent is done with its turn (`done` event). For an issue, GitHub already links the PR from the issue (`Fixes #12`).
- 😕 and a short comment when it refuses (another person's PR, a fork, a repo not on the hub, autonomy too low) or the start failed (`failed`). The comment is fixed text that says what to do, never the requester's words, and not the error: the error has paths of the hub, and goes to the hub as a notification.

The bot's reactions and comments (above) end with `<!-- hagos:reply -->`, so `hagos feedback` leaves them out (today bots' comments get through). Its review findings (step 4) do not: they must reach the author agent through `hagos feedback`, like any reviewer's. That needs write access for the bot, else `onlyWriters` holds them. The bot tells its own posts by its login, not by the mark.

**Autonomy.** The work follows the repo's `autonomy`, as for every plugin (`--ship` opens a draft under `draft`, no PR under `local`). Reactions are always allowed: they only say "seen". Comments from the bot need `draft` or more, like renovate's comments.

## Setup

By hand, once, logged in as the bot (a private window):

1. Settings → Notifications: email off (the bot gets one per mention otherwise), and "Automatically watch repositories" off.
2. A classic token with `repo` and `notifications`. The notifications API takes only classic tokens. `repo` reaches only the repos the bot is a collaborator on, so the bot's access is the limit: give it only those repos.
3. As you: add the bot to each repo. To be assigned, an outside collaborator needs write; an org member needs read. Write is needed for steps 4 and 5 anyway.

Then `hagos plugin bot setup`: paste the token. It checks the login and scopes (`X-OAuth-Scopes`), keeps the token in the Keychain (a 0600 file on Linux), as the Slack plugin does, and writes `login` to `[plugins.bot]`.

```toml
[plugins.bot]
login = "hagos-bot"      # setup writes it
allow = []               # people besides you, by login
allow_write = false      # true: also anyone with write access to the repo
ship = true              # like --ship; the default
repos = []               # only these repos (names or owner/name, as in inbox); default all
poll = 60                # seconds; never under GitHub's X-Poll-Interval
max_per_hour = 10        # starts; the default
```

`hagos doctor` (the plugin's `doctor`): the token works and is the bot's, the scopes, the bot is not you, which repos the bot can reach and with what role, and repos where it can't be assigned. Also when the token runs out, if GitHub says (check what a real token gives).

## Steps

1. **Setup, doctor, check.** `setup`, `doctor`, and `hagos plugin bot check`: what the notifications of the last 24 hours would start, and why it skips the rest. Starts and posts nothing. Tests with a fake GitHub (an `httptest` server), as the other plugins test.
2. **Issues.** Assign and mention on issues, `split`, the reactions and refusals, `allow`, `max_per_hour`. The queue check in inbox too. README and plugins.md.
3. **PRs.** Mention on a PR: `hagos feedback` to the worktree, or a new worktree on the PR's branch. `hagos feedback` works on this machine only; work on a fleet machine needs `feedback name@machine` first, or the bot refuses that case with a reply.
4. **Reviews.** A review request to the bot, or `@hagos-bot review`: a worktree on the PR's branch, as renovate's `review_requests` makes, where `hagos review` runs (core's reviewer, which writes `.hagos/review.md`). Find out in this step if that worktree needs an author agent at all. On the `review` event the plugin reads `hagos review <name> --show -o json` and posts the findings as one review from the bot, `COMMENT` only (never approve or request changes), each finding on its line when `where` is in the diff, else in the summary. Without the reply mark, so an author agent on the PR gets them (see Answers on GitHub).
5. **Later, its own plan: the bot does the work.** The agent pushes and opens PRs as hagos-bot. Then you can approve its PRs (GitHub won't let you approve your own), and "your PRs" and "the agent's PRs" are two things. Needs: `someoneElses` in `ship.go` (the one place that decides whose PR it is) counts the bot as you; the agent's `gh` and `git push` use the bot's token (`GH_TOKEN`); the bot needs write on the repo; `auto_merge` and branch protection read again. Also answers to questions: post the agent's `last_reply` as the bot.

## From reviewplease

Taken: polling, nothing open to the internet; reactions as the state people see (👀 started, 🚀 done); only people with write access; forks ignored; the mention regex; other people's text as data; catch up after sleep.

Left out: the GitHub App and its key; claims with check runs (one hub per bot, so nobody to share with); "via alice" footers; the sandbox and self-test (the agents here are your own, in your worktrees, as for all Hagos work); the agent deciding between a reply and a fix (step 5).

## Open questions

- **Answers without code.** `@hagos-bot why is this lock needed?` starts a whole worktree in steps 2 and 3. Should a question go to the [ask plugin](plugins.md#ask) instead (read-only, cheap), with the answer posted by the bot? That needs a way to tell a question from a task; a command (`@hagos-bot ask ...`) is simplest.
- **Stop.** `@hagos-bot stop` to destroy the work? It can't be undone, so probably not from GitHub.
- **One plugin or two.** The bot does what inbox does for assignments, and more. Fold inbox's labels into the bot later, or keep both?

## Sources

- [REST API endpoints for notifications](https://docs.github.com/en/rest/activity/notifications): classic tokens only, `notifications` or `repo` scope, `Last-Modified` and 304, `X-Poll-Interval`, `participating`, the reasons and how they stick.
- [GitHub Terms of Service, B.3](https://docs.github.com/en/site-policy/github-terms/github-terms-of-service): machine accounts.
- [Assigning issues and pull requests](https://docs.github.com/en/issues/tracking-your-work-with-issues/using-issues/assigning-issues-and-pull-requests-to-other-github-users): who can be assigned.
- [Requesting a pull request review](https://docs.github.com/en/pull-requests/collaborating-with-pull-requests/proposing-changes-to-your-work-with-pull-requests/requesting-a-pull-request-review): reviewers need read access.
- reviewplease: `README.md` (Talking to it, How it works), `internal/bot/mention.go`, `docs/search-polling.md`.
