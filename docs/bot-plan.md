# Plan: a GitHub user that starts work (hagos-bot)

Written 2026-12-12. Steps 1 and 2 (2026-12-22) and step 3 (2026-12-23) are built: `plugins/bot/`, see [Bot](plugins.md#bot). Where the build differs from the plan below:

- **Manual approvals.** The [phone app](shipping-and-reviews.md#approve-from-the-phone) can post an approval as the bot when you confirm a commit on your own PR. Step 4 below concerns automatic code reviews.
- **No pasted token.** The bot is logged in to `gh` next to you, and the plugin asks `gh auth token --user <login>`, as Ripple does for a bare login in `approve_as`. [Ripple](plugins.md#approve-trusted-ripple-upgrades) also supports GitHub App approvals independently of this plugin. The notifications API also takes that OAuth token, with the scope `repo`. So `setup` only checks and explains, and writes no config.
- **`ETag`, not `Last-Modified`.** GitHub answered 200 to `If-Modified-Since` (tested 2026-12-22), and 304 to `If-None-Match`.
- **Nothing is marked as read.** A mention that comes between reading a thread and marking it would be lost. The plugin asks for all notifications since the last look, read or not, and keeps when each was updated.
- **The reason is not used.** `participating=true` gives assignments too (tested), and the plugin reads the issue to see what is new.
- **One GraphQL call per thread** reads the issue, its last 100 comments and its assignments.
- **`split` must be alone on its line.** "split the parser in two files" is a request.
- **A closed issue is refused**, with a comment.
- **On a PR with a worktree, there is no 🚀.** `hagos feedback` gives the comment to the agent, which answers in the PR itself. 🚀 comes only from an agent the bot started.
- **A worktree with no agent** gets a new one on the PR's branch, when it is on this machine.
- **A resolved review thread** is refused: `hagos feedback` leaves those out.
- **`review` alone on a PR** is refused, and so is `split`. Step 4 is not planned.
- **A question on an issue gets an answer** (2027-01-01), from the ask plugin and with no worktree: [Questions to the bot](plugins.md#questions-to-the-bot).
- **`hagos feedback name@machine` works already** (step 3 says it does not): `route.go` sends it on.

Goal: talk to Hagos on GitHub through a GitHub user of its own, [hagos-bot](https://github.com/hagos-bot). Assign an issue to it, or write `@hagos-bot fix the empty list case` in a comment, and the hub starts an agent, as if you typed it on the phone. The bot answers on GitHub with reactions, and with a comment when it can't do what you ask.

## Today

- The [inbox plugin](plugins.md#inbox) starts work on an issue that gets the label `agent` or is assigned to *you*. It reads with your `gh`, once a minute, in one GraphQL search.
- With `auto_pr_feedback`, comments on an agent's own PR go to that agent. Nothing reacts to a comment on any other PR or issue.
- Everything Hagos posts on GitHub (PRs, replies, approvals) is posted as you. Replies end with `<!-- hagos:reply -->`, so `hagos feedback` can tell them from your own comments.
- hagos-bot exists (made 2026-12-11) and is a plain user account. It has no access to `haplydev/hagos` yet (private repo, Free org plan, so a collaborator costs nothing).

## A user, an App, or both

reviewplease is a GitHub App. Hagos can be either; the plugin takes both, one per hub: `login = "hagos-bot"` (a user) or `app = true` (the App in `[github_app]`). The user comes first, since hagos-bot exists. The App is step 5, for orgs where a seat costs money.

| | User (hagos-bot) | App (you make it) |
|---|---|---|
| Seat on a paid org plan | Yes | No |
| Assign an issue to it | Yes | No (Copilot's agent is GitHub's own exception) |
| @-mention | Linked, with autocomplete | Plain text `@<slug>` works. In an org, an empty team named after it gives the link and review requests, as in reviewplease. Not in personal repos. |
| Ask it for a review | Yes | Through that team, in orgs |
| How it finds work | Its notifications: one call a round, 304 is free | Per repo: new comments and events, with `If-None-Match` (a 304 is free too). Slow with hundreds of repos, as reviewplease found. Or webhooks (below). |
| Secret | A classic token | A private key, which makes 1-hour tokens |
| Gets in by | Collaborator on each repo, also a client's repo where you can't install apps | An org owner installs it and picks the repos |
| Its own PRs (step 7) | Core counts them as another person's: `someoneElses` must learn the bot | Core counts a `[bot]` as a bot already, so agents may push to them |
| Its comments in `hagos feedback` | A person's: needs write, else held | A bot's: they count, unless `pr_feedback_bots` names other bots |

**The user.** GitHub's terms allow one free machine account per person, made and owned by a human who answers for what it does. That fits "one hub per person": each person has their own bot, like their own hub. A shared team bot would need claims like reviewplease's check runs. Not planned.

**Whose App.** Each person can make their own, as `reviewplease setup` does: `hagos connect --own-app` opens GitHub's manifest flow with the App filled in (permissions, events), you click Create, and GitHub sends back the App ID and key. The key goes to `~/.config/hagos/github-apps/<slug>.pem`, where Ripple reads it already. The App belongs to your account and may be installed on any account, so it goes on haplydev and on a client's org (their owner approves). No server, no shared key, no seat. Permissions: the same three as the official App, Issues and Pull requests read and write, and Metadata read ([connect-plan.md](connect-plan.md#permissions-of-hagos-bot)). More only when it is used: Contents write for step 7, and the org's Members read for a team trigger, as GitHub hides team review requests from apps without it.

**One Hagos App for everyone** has its own plan since 2026-12-31: [connect-plan.md](connect-plan.md). Its key can't go to every hub, since the key acts on every org that installed it. So a small server of ours holds the key, gets the webhooks and passes each event to the right hub. It reacts and comments for the hub, and gives out no tokens.

## Webhooks

Polling finds a mention within a minute, before an agent that works for minutes. Webhooks make that a few seconds. What it takes:

1. **The App.** An App gets webhooks for every repo it is installed on; the manifest sets the URL and secret. A user gets no webhooks for its notifications, and repo or org webhooks need admin on each one.
2. **A URL the internet reaches.** The hub is a Mac on the tailnet. Tailscale Funnel puts one port on the internet: only 443, 8443 or 10000, and never the port Serve uses. It is in beta, needs MagicDNS, HTTPS and the `funnel` attribute in the tailnet policy. So `tailscale funnel --bg --https=10000 --set-path /hooks/github` to a listener of the plugin on localhost. Not 8443: `hagos share` takes 8443 to 8542, and unshare may turn those ports off (`legacyRevocable`). With its own path, the port can also hold a funneled deploy hook ([Deploys](deploys.md)). The phone app stays on Serve (8400), on the tailnet only.
3. **Only GitHub gets in.** Check `X-Hub-Signature-256` (HMAC-SHA256 of the body with the secret, in constant time) before reading the event, take at most 1 MB, answer 202 at once and work after.
4. **Polling stays.** GitHub does not redeliver a failed delivery by itself, and a Mac that sleeps or a funnel that is down misses them. So the plugin polls on wake and every 10 minutes, and the keys stop a second start.
5. **Off by default** (`webhook = true`): an open port on the Mac for a few seconds less wait. Step 6, after the App.

Not usable: `gh webhook forward` is for testing only, one person per repo or org, and only repo and org webhooks. `gh event listen` (gh 2.107) has only PR events (reviews, state, pushes, conflicts, checks), not comments or issues, and its subscriptions end after 24 hours.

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

The bot's token reads notifications and posts reactions and replies. The agent's work (push, PR) is still yours, with your `gh`, so `ship`, `feedback` and autonomy work as they do now. The bot doing the work itself is step 7.

## What starts what

| On GitHub | What happens |
|---|---|
| Assign an issue to the bot | Work on the issue with `--ship`, as `hagos owner/name#12`. Branch, prompt and `Fixes #12` as for any GitHub issue. |
| `@hagos-bot <text>` in an issue comment, or in the body of a new issue | The same, and the comment goes to the agent as the request (`.hagos/context.md`). |
| `@hagos-bot split` on an issue | The split agent inbox has (`agent:split`): smaller issues, no code. Needs autonomy `pr`. |
| `@hagos-bot <text>` on a PR that has a worktree on the hub | The comment goes to that agent now (`hagos feedback <worktree>`), also with `auto_pr_feedback` off. |
| `@hagos-bot <text>` on your PR, or a bot's (Renovate), with no worktree | A new worktree on the PR's branch, with the comment as the task. `ship` pushes to the PR. |
| `@hagos-bot <text>` on another person's PR | Refused with a reply: agents don't push to other people's PRs. |
| Ask the bot for a review, or `@hagos-bot review` | Not planned (step 4). `review` alone is refused with a comment. |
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

This is for the user. The App polls per repo instead (step 5), or gets webhooks.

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
- **Inbox and the bot on one issue.** Both check `hagos list -o json` for work on the issue, but work still in the queue isn't there. So both also read `hagos queue list -o json`. (Built.) Don't turn on inbox's `assigned` for issues you assign to the bot; it means assigned to you.
- **Two hubs with one bot token** would both start each request. One hub per bot; `doctor` can't see the other hub, so the README says it.
- **One issue, several triggers** in one round (assigned and mentioned in the body): one start. The body's key is `owner/name#12 body`.
- **A flood** (50 mentions, a script gone wrong): at most `max_per_hour` starts (default 10). The rest waits in the state file for the next hour, with one notification on the hub. The queue limits what runs at once, as for all work.

## Answers on GitHub

The bot answers with reactions, like reviewplease, and comments only when it has something to say:

- 👀 on the comment (or the issue, for an assignment) when the plugin takes it: it printed the start line, or handed the comment to an agent. Work that waits in the queue shows 👀 at once.
- 🚀 when it has a PR (`pr` event), or for a PR mention when the agent is done with its turn (`done` event). For an issue, GitHub already links the PR from the issue (`Fixes #12`).
- 😕 and a short comment when it refuses (another person's PR, a fork, a repo not on the hub, autonomy too low) or the start failed (`failed`). The comment is fixed text that says what to do, never the requester's words, and not the error: the error has paths of the hub, and goes to the hub as a notification.

The bot's reactions and comments (above) end with `<!-- hagos:reply -->`, so `hagos feedback` leaves them out (today bots' comments get through). Its review findings (step 4) do not: they must reach the author agent through `hagos feedback`, like any reviewer's. A user bot needs write access for that, else `onlyWriters` holds them; an App's are a bot's and count. The bot tells its own posts by its login, not by the mark.

**Autonomy.** The work follows the repo's `autonomy`, as for every plugin (`--ship` opens a draft under `draft`, no PR under `local`). Reactions are always allowed: they only say "seen". Comments from the bot need `draft` or more, like renovate's comments.

## Setup

By hand, once, logged in as the bot (a private window):

1. Settings → Notifications: email off (the bot gets one per mention otherwise), and "Automatically watch repositories" off.
2. A classic token with `repo` and `notifications`. The notifications API takes only classic tokens. `repo` reaches only the repos the bot is a collaborator on, so the bot's access is the limit: give it only those repos.
3. As you: add the bot to each repo. To be assigned, an outside collaborator needs write; an org member needs read. Write is needed for steps 4 and 7 anyway.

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
4. **Reviews.** Not planned ([#374](https://github.com/haplydev/hagos/issues/374), 2026-12-23): reviewplease does this already. The idea was: a review request to the bot, or `@hagos-bot review`: a worktree on the PR's branch, as renovate's `review_requests` makes, where `hagos review` runs (core's reviewer, which writes `.hagos/review.md`). Find out in this step if that worktree needs an author agent at all. On the `review` event the plugin reads `hagos review <name> --show -o json` and posts the findings as one review from the bot, `COMMENT` only (never approve or request changes), each finding on its line when `where` is in the diff, else in the summary. Without the reply mark, so an author agent on the PR gets them (see Answers on GitHub).
5. **An App of your own.** `hagos connect --own-app` ([connect-plan.md](connect-plan.md#an-app-of-your-own---own-app)) with the manifest flow, the key in a 0600 file, 1-hour tokens, polling per repo with `If-None-Match`. Triggers: `@<slug>` in a comment, and the label `hagos` on an issue. No assignments. Later maybe a team in orgs (mention and review request). The rest as for the user.
6. **Webhooks**, for the App, off by default (see Webhooks).
7. **Later, its own plan: the bot does the work.** The agent pushes and opens PRs as hagos-bot. Then you can approve its PRs (GitHub won't let you approve your own), and "your PRs" and "the agent's PRs" are two things. Needs: for the user, `someoneElses` in `ship.go` (the one place that decides whose PR it is) counts the bot as you (an App is a bot there already); the agent's `gh` and `git push` use the bot's token (`GH_TOKEN`); the bot needs write on the repo; `auto_merge` and branch protection read again. Also answers to questions: post the agent's `last_reply` as the bot.

## From reviewplease

Taken: polling, nothing open to the internet; for the App, the manifest flow and the empty team; reactions as the state people see (👀 started, 🚀 done); only people with write access; forks ignored; the mention regex; other people's text as data; catch up after sleep.

Left out for now: one App for everyone and its server (now in [connect-plan.md](connect-plan.md)); claims with check runs (one hub per bot, so nobody to share with); "via alice" footers; the sandbox and self-test (the agents here are your own, in your worktrees, as for all Hagos work); the agent deciding between a reply and a fix (step 7).

## Open questions

- ~~**Answers without code.**~~ Built, with a rule for what is a question and no command. Was: `@hagos-bot why is this lock needed?` starts a whole worktree in steps 2 and 3. Should a question go to the [ask plugin](plugins.md#ask) instead (read-only, cheap), with the answer posted by the bot? That needs a way to tell a question from a task; a command (`@hagos-bot ask ...`) is simplest.
- **Stop.** `@hagos-bot stop` to destroy the work? It can't be undone, so probably not from GitHub.
- ~~**Is the App worth it now?**~~ Yes, for a setup without a bot account: see [connect-plan.md](connect-plan.md) (2026-12-31).
- **One plugin or two.** The bot does what inbox does for assignments, and more. Fold inbox's labels into the bot later, or keep both?

## Sources

- [REST API endpoints for notifications](https://docs.github.com/en/rest/activity/notifications): classic tokens only, `notifications` or `repo` scope, `Last-Modified` and 304, `X-Poll-Interval`, `participating`, the reasons and how they stick.
- [GitHub Terms of Service, B.3](https://docs.github.com/en/site-policy/github-terms/github-terms-of-service): machine accounts.
- [Assigning issues and pull requests](https://docs.github.com/en/issues/tracking-your-work-with-issues/using-issues/assigning-issues-and-pull-requests-to-other-github-users): who can be assigned.
- [Handling failed webhook deliveries](https://docs.github.com/en/webhooks/using-webhooks/handling-failed-webhook-deliveries): GitHub does not redeliver by itself.
- [Tailscale Funnel](https://tailscale.com/kb/1223/funnel): ports 443, 8443 and 10000, beta, MagicDNS and HTTPS.
- [Forwarding webhooks with the GitHub CLI](https://docs.github.com/en/webhooks/testing-and-troubleshooting-webhooks/using-the-github-cli-to-forward-webhooks-for-testing): testing only.
- [Requesting a pull request review](https://docs.github.com/en/pull-requests/collaborating-with-pull-requests/proposing-changes-to-your-work-with-pull-requests/requesting-a-pull-request-review): reviewers need read access.
- reviewplease: `README.md` (Talking to it, How it works), `internal/bot/mention.go`, `docs/search-polling.md`.
