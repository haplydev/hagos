# Plan: one GitHub App for everyone (`hagos connect`)

Written 2026-12-31. Built so far: the [rules for text from the App](#text-from-the-app), in `internal/ourapp/`. They hold for the bot plugin, Inbox, Lessons and `hagos feedback`. [The service](#the-service), in `cmd/hagos-connect/` ([how to run it](connect-server.md)). And since 2027-01-01 the hub's side of step 1: `hagos connect`, `off` and `--show`, and `connect = true` in the [bot plugin](plugins.md#mentions-of-hagos-bot-with-hagos-connect). The service runs since 2027-01-01, for some accounts only, and its two Apps, hagos-bot and the login App, are ready. A mention on a real issue started an agent. What is left to try is in [Before it opens](connect-server.md#before-it-opens).

Goal: a new user writes `@hagos-bot fix this` on GitHub a few minutes after `brew install`, with no bot account, no private key and no webhook to set up. Hagos still runs on the user's own machines.

## Verdict

Run one small service, **Connect**, on `connect.hagos.dev`. It holds the key of the official [hagos-bot](https://github.com/apps/hagos-bot) App and gets its webhooks. Each hub connects *out* to it, gets the events meant for it, and asks it to react or comment as `hagos-bot[bot]`.

- **Why a server.** The key acts on every org that installed the App, so it can't be on users' machines. A login with the App on the user's machine needs no key, but then GitHub shows the user as the author, not the bot, and nobody can approve their own PR.
- **Keep:** the hub does the work. Agents push and open PRs with your own `gh`, as today. When Connect is down, only mentions, the bot's answers and its approvals wait.
- **Optional.** Without `hagos connect`, Hagos talks to no server of ours. A bot user of your own (`login`) and an App of your own (`--own-app`) work without it.

## Today

| What | What the user must do |
|---|---|
| Mentions and assignments ([Bot](plugins.md#bot)) | Make a GitHub account, log it in to `gh`, switch back, add it to each repo, change its notification settings |
| Ripple approvals ([Ripple](plugins.md#approve-trusted-ripple-upgrades)) | The same bot account, or make an App by hand, make a key, move the file, set `[github_app]` |
| Native iPhone alerts | Only for the team that signs the app: the hub needs its APNs key |

## What the user does

```sh
brew install haplydev/tap/hagos
hagos setup
hagos watch --install
hagos connect           # new
```

`hagos connect`:

1. Shows a code and opens GitHub ([device flow](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-a-user-access-token-for-a-github-app#using-the-device-flow-to-generate-a-user-access-token)). The login is with a small App of ours that has no permissions ([Safety](#safety)). It must be the same user as `gh`'s, else it stops and says so.
2. Opens the App's install page when the user has no installation yet, and waits for it. A member who is not an owner can only [ask the owner](https://docs.github.com/en/apps/using-github-apps/requesting-a-github-app-from-your-organization-owner): then it says that, and ends. Nothing more is needed when the owner says yes.
3. Writes `connect = true` in `[plugins.bot]`. This is the last step, so one that stops halfway leaves the config as it was.
4. Prints which of the hub's repos the App reaches, and an example comment to try. Connect answers only for repos the user can read.

Run again, it only does what is missing. `hagos connect --show` tells the state, and `hagos connect off` tells Connect to forget the hub, and removes the setting and the login file. When Connect can't be reached, it still removes both here, and says that Connect forgets the hub by itself after 30 days. It is not a part of `hagos setup`, which runs at each upgrade and asks nothing. `hagos doctor` checks it when it is on. Once it is open for all, doctor also mentions it when no bot is set up, as a hint and not as a problem.

## How it works

```
GitHub ── webhook ──▶ Connect ◀── long poll ── your hub ──▶ agent in a worktree
   ▲                  │ App key                  │              │
   │◀─ 👀 🚀 😕 ───────┘◀── "react to event X" ───┘              │
   │◀───────────── push, PR: your own gh ───────────────────────┘
```

1. A webhook comes in. Connect checks the signature, and looks for a mention or the label. Everything else is dropped.
2. It keeps an event with IDs only: installation, repo, issue or PR, comment, who did it, the kind and the time. Users are kept by GitHub's number, since logins can change.
3. **It goes to the hub of the person who did it.** Alice's mention goes to Alice's hub, never Bob's. So nobody hears about a repo they can't see.
4. The hub reads the comment itself with your `gh`, and goes on as the bot plugin does today: who may ask, what counts as a mention, one start per comment, `max_per_hour`, work that exists already.
5. The hub asks Connect for the reaction, for one of the fixed refusals, or to post an agent's answer to a question.

**Several hubs.** Connect knows each hub by a random ID, its user and when it was last there, and forgets one that has been away for 30 days. It offers the event to one of the person's hubs at a time, and the hub answers "mine" or "not mine" (no checkout of the repo). When a hub got the offer and did not answer, the event waits for that hub, as it may have started the work. This way two hubs never start the same thing, and Connect needs no list of your repos. When all have said "not mine", the bot says that the repo is not on a hub of theirs, as today.

**A hub that sleeps.** Events wait 7 days. Today's bot plugin catches up after a weekend, so this must too. After that the bot answers 😕 and says that no hub took it, so nobody waits for nothing.

**Connect was down.** GitHub does not send a failed webhook again by itself, but lets us ask for the [last 3 days](https://docs.github.com/en/webhooks/testing-and-troubleshooting-webhooks/redelivering-webhooks). Connect does that when it starts and then every few minutes.

**Someone with no hub** (none that Connect knows). If they can write to the repo, the bot answers once per person and repo, with a link to the setup. Strangers get no answer, as today, also when they have a hub: the bot comments only for people who can write to the repo.

**No assignments.** An App can't be assigned to an issue ([bot-plan.md](bot-plan.md#a-user-an-app-or-both)). The label `hagos` on an issue does the same job, and the person who put it on counts as the one who asked. On a PR the label does nothing: there it takes a mention, which says what to do. [Inbox](plugins.md#inbox) with its label `agent` works as before, but with the [rules for text from the App](#text-from-the-app).

## Config

```toml
[plugins.bot]
connect = true        # mentions and labels come from Connect
# login = "my-bot"    # as today; with connect = true only for Approve on the phone

[plugins.ripple]
approve_as = "connect/hagos-approve"   # step 4
```

- With `connect = true` the plugin does not poll `login`'s notifications, or one comment could start two agents. `repos`, `allow`, `ship`, `max_per_hour` and `on = false` work as today.
- `allow` and `allow_write` let other people start work on *your* hub. Connect sends their events to their own hubs, so in step 1 these two do nothing for events from Connect, and `doctor` must say so. See the open questions.
- The login is in `~/.config/hagos/connect.json` (0600). It is never in `hub.toml`, and never sent to fleet machines: only the hub connects.

## Safety

An attack on Connect must not start work on people's machines, and should reach as little as possible on GitHub.

| If | Then |
|---|---|
| Someone takes over Connect | They can do on GitHub what the App may: post as the bot, and read and change issues and PRs, also in private repos. They can't start work with a false event, as the hub reads GitHub itself. But they can write text that agents read, so step 1 needs the [rules below](#text-from-the-app). The login tokens that hubs send only show who the user is |
| An agent on your machine reads `connect.json` | It can do what the hub can: react, or post a fixed refusal or one answer, on events that came to you. It can't act on GitHub as you with it |
| Someone sends a false webhook | Refused: the signature is checked before the body is read as JSON |
| Someone installs the App on a thousand repos | A limit per installation, and only mentions and labels are kept |

- **No tokens for hubs.** Connect does the action itself. The hub gets a signed ticket with each event, which names the repo, the issue and the comment, and works for 30 days. Connect needs to store nothing to know what the hub may answer.
- **Free text only as an answer to a question.** For a refusal the hub sends a code, like `closed-issue` or `fork`, and Connect writes the comment. An answer to a [question](plugins.md#questions-to-the-bot) is text from the hub (since 2027-01-01). Connect posts one for each event, at most 20 000 bytes, only for people who can write to the repo, and puts a line on top that says who asked and that an agent wrote it. So nobody can make `hagos-bot` say something without their name on it.
- **No code or comment text is stored or logged.** Webhook bodies have the text, so they are read in memory and dropped. Tokens are never written.
- **Login with an App of its own**, with no permissions and installed nowhere. A user token can do what both the App and the user may do. With a token from `hagos-bot`, whoever took over Connect could write `@hagos-bot ...` *as the user*, and the hub would start the work.
- **How it logs in.** The hub sends its GitHub user token, as `reviewplease login` does. Connect asks GitHub whose it is and that our login App made it. What the user can see or write to, Connect asks with hagos-bot's own key. No passwords, and no user data besides the hub list above. The user can revoke it in GitHub's settings. The token is made new with a refresh token that works once, so the watch service and the command need a lock (reviewplease has one in `internal/login/lock.go`).
- **Uninstalled:** when GitHub says an installation is deleted, its waiting events are deleted too.

### Text from the App

The App can write and edit comments, and change the title and text of issues. With today's code some of that reaches an agent: with `auto_pr_feedback` on and `pr_feedback_bots` empty, an idle agent gets PR comments from any bot. So the hub never takes the App's words as a request:

- **PR comments.** `hagos feedback` never gives an agent a comment that hagos-bot or hagos-approve wrote, or edited last, whatever `pr_feedback_bots` says.
- **Issues and PRs.** A new agent reads the whole issue or PR, with all its comments. So the hub starts nothing when the App wrote, edited or renamed the issue or PR, or edited any comment there. It looks at all edits, not only the last one.
- **The App's own comments there.** Its fixed texts, like a refusal, are fine. So are the answers to questions that this hub gave: it keeps a hash of each before Connect gets it. Another person's hub has no hash of them, so it starts nothing on that issue. Any other comment by the App stops the start. The hub compares the whole text with its own list, not only the mark `<!-- hagos:reply -->`, which anyone can write. So a new fixed text must be in a Hagos release before Connect uses it.
- **Inbox** reads the same issues, so it has the same rules, and never counts a label or an assignment made by the App, also with `others = true`.
- **Labels.** The hub reads from GitHub's timeline who put the label on, and when. It refuses one from before `hagos connect`, or older than 7 days.
- **Which hagos-bot.** The user and the App have the same login, so the check needs the type (`Bot`) too.

When the hub refuses for one of these, it tells you with a notification on the hub. One gap is left: what the App writes or edits after the check, as the agent reads the issue itself.

### Permissions of `hagos-bot`

| Permission | Why |
|---|---|
| Metadata: read | Always there. Also tells who can write to a repo |
| Issues: read and write | Mentions and labels on issues, reactions, comments |
| Pull requests: read and write | Mentions, reactions and comments on PRs |

No access to the repo's files, but the diff of a PR can be read with Pull requests read. Say so on the site. Events: Issues (labels, and mentions in a new issue), Issue comment (also on PRs), Pull request review, Pull request review comment. A permission added later must be [approved by each account](https://docs.github.com/en/apps/maintaining-github-apps/modifying-a-github-app-registration#changing-the-permissions-of-a-github-app) that has the App, so keep this list short and right from the start. Since 2027-01-01 the App has these permissions and events.

## Approvals are an App of their own

Ripple can approve its own upgrades with a bot user or your own App. The official one should be a second App, **hagos-approve**, as Renovate has [renovate-approve](https://github.com/apps/renovate-approve):

- **It needs much more.** GitHub counts approvals from reviewers [with write permissions](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-protected-branches/about-protected-branches), and renovate-approve has Contents write. If that is what it takes (step 0 tests it), most users should not have to give it only to mention a bot.
- **Installing it is the org's yes.** Nobody gets approvals by accident.
- **A stolen key does more harm.** With Contents write it can push code to each repo that has the App. So this App's key is in a process of its own, which takes only approval requests and gets no webhooks. If Contents write is needed, decide again before step 4 if we want to hold such a key.

**The risk:** anyone who can push could ask Connect to approve their own PR, and so get around the review rule. An agent on their machine could too. So what Ripple checks on the hub is not enough, and Connect checks again, with what it reads from GitHub itself:

1. The one who asks made the PR, and can write to the repo. The PR is from the same repo, to the default branch.
2. `.github/hagos-approve.toml` on the **default branch** names the packages, and the people who may ask. No file, no approvals. A PR that changes the file can't be approved this way, as only the files in the next line can change.
3. The diff has only version bumps of those packages in `package.json`, by Ripple's rules (`plugins/ripple/diff.go`), and text lockfiles. More files than GitHub lists means no.
4. Each changed entry in the lockfile belongs to the bump. Ripple's own check (`lockfile.go`) is not enough here: it looks at the download hosts, not at which packages changed. So a PR could bump an allowed package and also put in `evil@1.0.0` from npm. How to check it is open question 5.
5. Checks on the commit are green, nobody asked for changes, and new commits dismiss old approvals.
6. The approval is tied to the commit that was checked.

Connect reads `package.json` and lockfiles for this (Contents read), in memory only. On the hub, Ripple first checks that the PR is its own work (`checkWork`). Connect can't know that, so its checks must hold also against the one who asks.

**Approve from the phone** stays with `login`. It approves any code, so checks 3 and 4 can't protect it.

## An App of your own (`--own-app`)

For those who want no contact with our server. `hagos connect --own-app` is step 5 in [bot-plan.md](bot-plan.md#steps), with this as its command:

1. **When `[github_app]` is set already,** as for Ripple, it uses that App and makes no new one: another ID and slug there would break `approve_as = "app/<slug>"`. It checks that the App has the permissions of [`hagos-bot`](#permissions-of-hagos-bot): an App of your own needs the same three, and no more. If one is missing, it says which, links to the App's settings, and changes nothing. If all are there, it goes to step 4.
2. Else GitHub's [manifest flow](https://docs.github.com/en/apps/sharing-github-apps/registering-a-github-app-from-a-manifest) opens with the App filled in. You click Create, and GitHub sends back the ID and the key. The code is in reviewplease (`cmd/reviewplease/setup.go`).
3. The key goes to `~/.config/hagos/github-apps/<slug>.pem` (0600), and the ID and slug to `[github_app]`, which Ripple reads already.
4. `app = true` in `[plugins.bot]` makes the bot use that App. Together with `connect = true` it is an error.
5. The hub polls each repo for new comments, as it has no address GitHub can reach.

When the key can't be saved, the command must say that the App exists on GitHub, with a link to delete it or make a new key.

## The service

- One Go binary, `cmd/hagos-connect` in this repo, so it shares the mention rules and Ripple's diff check with the plugins. It is not in the Homebrew package. Move the shared code to `internal/` first.
- Login, webhook signature and long poll are taken from reviewplease. Its server and its App key are not shared: one that breaks must not break the other.
- SQLite for the hubs, the waiting events and who got the setup link. If it is lost, hubs come back when they connect, and the mentions that waited are gone.
- One instance. Deploys start by hand, as releases do.
- Limits per user, installation and address. An alert when webhooks fail or events pile up.
- The address is a setting, for tests and a local run.

## iPhone alerts

The App Store app needs a relay with our APNs key ([team-plan.md](team-plan.md), 2.3). It can be the same service and the same login. The hub encrypts each alert for the phone as today, and Connect only passes it on to Apple. It sees the device token and the size, not the text.

## Steps

0. **Test on a repo of our own**, before any code:
   - Does an approval from an App with only Pull requests write count for a rule with one required review? With Contents write?
   - Can an App read if a branch dismisses old approvals, for classic protection and for rulesets? By REST, classic protection needs Administration read, which is too much to ask for. If GraphQL doesn't give it either, only rulesets count.
   - Does `@hagos-bot` work when a user *and* an App have that name? Both exist today, and GitHub links the user.
1. **Mentions.** The service with login, webhooks, events, reactions and refusals. `hagos connect`, `off`, `--show`, `doctor`, and `connect = true` in the bot plugin. Mentions on issues and PRs, and the label on issues. The [rules for text from the App](#text-from-the-app), with a test for each. Make the login App, with device flow on, and set hagos-bot's permissions and webhook. First only for a list of allowed accounts in the service, then for all.
2. **Tell people.** README, [plugins.md](plugins.md) and the site. `site/privacy.html` tells about Connect already. Left: the README, and `site/index.html`, which still says that Hagos sends nothing to us. That is not true for those who connect. This must be out before step 1 opens for all.
3. **`--own-app`.** No server needed, so it can also come first.
4. **Ripple approvals** with hagos-approve. Not before open question 5 has an answer.
5. **iPhone alerts.** The privacy page again: it says the app talks to no server of ours.

Mentions come before approvals: they remove the hardest part of the setup, and a mistake there does less harm.

## Not in this plan

- **A cloud where we run the hub and the agents.** Maybe later. Such a hub would connect like any other, so nothing here must change for it.
- **The bot opens the PRs itself** (step 7 in [bot-plan.md](bot-plan.md#steps)). hagos-bot would need Contents write, and Connect would have to give out tokens.
- **Your own Connect server.** `--own-app` covers that need with less to run.
- **GitHub Enterprise Server.** Hagos talks only to github.com today.

## Open questions

1. **People without a hub.** How does Bob let Alice start work on *his* hub (`allow`)? Bob's hub could tell Connect which repos and people it takes, but with two such hubs on one repo someone must choose. Decide it with the Team Hub in [team-plan.md](team-plan.md).
2. **The name.** The user `hagos-bot` and the App `hagos-bot` both exist. The user is needed today for phone approvals. If step 0 shows trouble, rename the user.
3. **Who runs it?** Someone must get the alert when Connect is down, and guard the keys.
4. **Is it free?** It costs little to run without a cloud. If it is to cost something, decide before it opens for all.
5. **How does Connect check a lockfile?**
   - *Follow the dependencies (recommended):* ask the npm registry. Each changed entry must be a bumped package or something it needs, in a version the range allows, with the registry's own address and hash. Runs nothing from the repo, but needs code for each lockfile format, so start with one.
   - *Make the lockfile again* and compare. The package manager reads config from the repo, which can run code, and gives another answer when a new version came out in between.
   - *A person approves lockfile changes.* Safe, but almost every upgrade changes the lockfile, so little is left to approve.
