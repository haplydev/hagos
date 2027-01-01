# Plugins

A plugin brings in work from somewhere Hagos does not know, or tells another place what happened to it. It is a program called `hagos-<name>`, and it runs only when your home config names it in `[plugins.<name>]`. Not from `hagos.toml` (a repo must not make you run programs), and not from the config a hub sends to its machines (each machine would start the same work).

`hagos plugin` lists them: the ones that come with Hagos (`plugins/`, in the Homebrew cask, or built by `make install`), installed or not, and the ones in your config, each with its state (`on`, `off`, `broken`, `not installed` when the config names it but its program is missing, `installed` when it is not in the config, `available` when it is neither). Only the ones the config turns on are run, to ask what they do. `-o json` gives `plugins`: `name`, `state`, `in_config`, `bundled`, `program`, `hooks` (only for the ones that are on), `about` and `error`. `hagos plugin <name> ...` runs the plugin's own commands (all that follows the name goes to the plugin, `-o json` too), and `hagos doctor` checks them. How to write one: [docs/plugins-plan.md](plugins-plan.md).

Without a plugin for it, a link goes to the agent as it is (`Work on what this link is about: <link>`), and the agent opens it with its own tools: a Slack link with Claude's Slack connector, for example. `[prompts] link` changes that prompt.

A plugin can do four things:

- **Links.** `hagos <link>`, for a link that is not Linear, Sentry or GitHub, asks the plugin that takes it. What the plugin finds goes into `.hagos/context.md` in the worktree (when it finds an issue there, the work is that issue), and the agent is told to read it as a request from other people, not as orders. `[prompts] <name>` changes the prompt. The answer is kept for a day, so work that waits in the queue, or starts on another machine, does not ask again: the hub sends it along, so the other machine needs neither the plugin nor its token.
- **Work by itself.** The watch service keeps the plugin's `watch` running, and starts what it prints, as if you typed it on the phone (the phone shows it, and it goes in the queue when there is no room). Each piece of work starts once. It follows the repo's `autonomy`, like your own work: a plugin's `ship = true` opens a draft under `draft`, and no PR under `local`.
- **Show you things.** A plugin sends a notification with a `notify` line from its `watch`, or with `hagos notify` (JSON on stdin), and can give the phone app a page: it writes the files to `pages/` in its state folder, and the app links to them. The digest plugin does both. A page can also run the plugin's own commands that its `describe` names as `actions`, as the ask plugin's page does to ask a question.
- **Hear what happened.** The watch service tells the plugin what happened to the work, on every machine: it started, waits for you, is done with a turn, got a review, got a PR, was merged or closed, the worktree was removed, a start failed, a loop run ended, the repo was deployed (see [Deploys](deploys.md)), and each notification. The plugin says which of these it wants. An event that cannot be sent is tried again for a day, also after the Mac wakes. `hagos events` shows the same events as a log (see [For programs](automation.md)).

## Manage plugins in the web app

Open **⋯ → Config → Plugins** in a browser, on the Home Screen or in the iPhone or iPad app. **Installed** means the hub has the program and still needs its settings.

- **Ready to set up** includes installed copies of Ask, Autopilot, Budget, Digest, Inbox, Lessons, Renovate and Whiteboard. Pick one, turn on **Enabled on this hub** and choose **Save changes**. Saving settings with the switch off keeps the plugin off.
- **Configured on this hub** lets you turn plugins on or off without losing their settings. For a plugin with a custom `command`, only this switch is available.
- **Other bundled plugins** need installation or setup on the hub first. Use `hagos config edit` to add the plugin’s section and its required settings. Include `on = false` to keep it off during setup.

Three plugins have more settings in the app.

- **[Renovate](#renovate)** needs at least one repo. Use **Add a repo…** for each repo it should watch. You can also turn on approvals, release note comments and agents for review requests individually.
- **Digest** lets you set one or more times in the hub’s time zone and pick days of the week. Clear the times to use 07:00 and leave all days unselected for every day.
- **Budget** lets you set the plan usage percentage that pauses loops and the cost in US dollars that triggers a worktree alert. Clear the fields to use 80% and no cost alert. If you turn off Budget, run `hagos plugin budget resume` on the hub to resume any loops it paused.

**Save changes** updates this hub only. The watch service picks up the settings on its next plugin check. If the settings changed while you were editing, reload and try again. Set credentials and edit other keys on the hub. **Broken** can reflect the last check by the watch service. Run `hagos plugin` on the hub for the latest result and `hagos doctor` for setup checks.

## Bundled plugins

- [Digest](#digest) — morning summary of what changed in your repos
- [Ask](#ask) — ask questions about your code across all repos
- [Slack](#slack) — start work from a Slack thread or 👀 reaction
- [ntfy](#ntfy) — send notifications to an ntfy topic
- [Whiteboard](#whiteboard) — explain a branch's change on Whiteboard
- [Renovate](#renovate) — fix, approve and review Renovate PRs
- [Autopilot](#autopilot) — answer routine stops and judge `plan_gate` plans
- [Ripple](#ripple) — upgrade apps and optionally approve trusted npm updates
- [Lessons](#lessons) — turn recurring review findings and corrections into checks and rules
- [Budget](#budget) — pause loops near plan limits and alert on expensive worktrees
- [Inbox](#inbox) — start work on GitHub issues by label or assignment
- [Bot](#bot) — start work by assigning or mentioning a GitHub user of your own
- [Sentry](#sentry) — start work on new or regressed Sentry issues
- [Smoke](#smoke) — check deployed pages in headless Chrome and fix breakages

## Digest

Each morning the watch service sends you a summary of what changed in your repos since the last one. It is a plugin (`hagos-digest`, which comes with Hagos). Turn it on in your home config:

```toml
[plugins.digest]
at = ["07:00"]               # the default; days = ["mon", "tue", "wed", "thu", "fri"] for weekdays only
# repos = ["myapp", "api"]   # default: every repo Hagos finds that has commits by you
# model = "sonnet"           # the Claude model that writes it
```

At that time it fetches each repo and reads the new commits on origin's default branch, since the commit the last digest went up to. A merged PR counts as one change. Claude writes the summary from them, in Markdown: a bold line on top, a heading for each repo, and bullets that say what exactly changed or was added, with the PR numbers. It has no tools, so it only sees what Hagos gives it: the commit messages, the files each commit changed, and the descriptions of the merged PRs. The summary goes out like any notification (as plain text there): on the Mac, to the phone app, and to plugins such as [ntfy](#ntfy). Without `claude` you get the list of commits. Repos you only cloned to read are left out, unless you list them in `repos`. When nothing changed, it sends nothing. A Mac that was asleep at that time sends it when it wakes.

**Pictures from the PRs.** The digest finds the merged PRs from the commits (`Fix login (#41)`, `Merge pull request #41`) and asks GitHub, with `gh`, for their descriptions. The screenshots and videos people attached there are downloaded right away, since GitHub's links to them only work for a few minutes. They go on a page next to the summary, which shows it with its headings and bold, and links the PR numbers. Tapping the notification opens that page: on the Mac in the browser (with `terminal-notifier`), on the phone in the phone app, which also has **Summary** under **⋯** for the last one.

**Work that needed fixing.** Under the summary, the digest lists each loop or plugin whose merged PRs often needed a fix later, from `hagos stats` (5 or more merged in the last 30 days, and a quarter or more of them named in a later fix's `Caused by` line): maybe those should open draft PRs only. With none, there is no such list.

```sh
hagos digest                  # the last one, and when the next comes
hagos digest send             # make and send one now (--dry-run: only print it)
hagos digest open             # the last one's page, with the pictures from the PRs
```

`hagos digest ...` is short for `hagos plugin digest ...`. The last 30 are in `~/.local/state/hagos/plugins/digest/pages/`, each with its page and pictures. Like every plugin, `[plugins.digest]` only counts in a machine's own `config.toml`, so it is sent from one machine, not from every machine `machine sync` sends the config to. It used to be `[digest]` in core: that is an unknown key now, so rename it to `[plugins.digest]`. The first run of the plugin moves the old digests from `~/.local/state/hagos/digests/`, so the next one goes on from the last.

## Ask

`hagos ask "where do we check the session token?"` answers a question about your code, from all your repos, without a worktree:

```sh
hagos ask "where do we check the session token?"
hagos ask --repo api,web "how does the web app call the payments API?"
hagos ask --repo api "why did we drop the old header?"
hagos ask -o json "..."          # for programs: the answer, the repos and the links
```

The [bot](#questions-to-the-bot) uses it to answer questions on GitHub issues.

A cheap model (Claude Haiku) picks the repos that fit, from a short wiki of each repo (what it is, its main parts, how to run and test it, where to find things). Then a read-only Claude (Sonnet) looks in them, and the answer comes with links to the files on GitHub, at the commit it read (a repo not on GitHub gets the file in its checkout). Only places that are real files get a link. `--repo` skips the picking; so do `max_repos` repos or fewer.

The agents read a copy of each repo's default branch (`origin/HEAD`, made with `git archive` in the plugin's state folder), not your checkout, which may be on another branch or behind. They have only Read, Grep and Glob, in those copies and the notes below (`claude --restricted`): they cannot change or run anything. Links in a repo that lead out of its copy are left out. The copy a wiki is made from is removed right after; the copies questions read are kept, and removed when no one has read one for a day.

**Why is it like this?** The agent also gets notes about the finished work in those repos, from the [archive](workflow.md#archive): a file per removed worktree with the task, what you said to the agent, the commits, the PR, its comments and the reviews. So it can say why something is as it is, in which PR it changed, and what you said no to. The PRs it names get a link when they are in the notes. The task of a loop is left out, as in the archive search. The notes are made for each question and removed after the answer. They come from this machine's archive only. When the archive cannot be read, it says so and answers from the code. **Do it** tells the new agent not to copy your words from the notes to a commit or a PR.

It is a plugin (`hagos-ask`, which comes with Hagos); `hagos ask ...` is short for `hagos plugin ask ask ...`. Asking works without config, from the READMEs. For the wikis, turn it on in your home config:

```toml
[plugins.ask]
# model = "sonnet"       # the model that answers
# wiki_model = "haiku"   # the model that writes the wikis and picks the repos
# repos = ["api", "web"] # default: every repo Hagos finds
# max_repos = 3          # repos one question looks in
# every_hours = 24       # a wiki is made again at most this often after a merge
```

The watch service then makes a wiki for each repo, one at a time (about half a minute each with Haiku). When a PR is merged in a repo (the `merged` event), it fetches the repo and makes its wiki again, from the old one and the commits since, at most once in `every_hours`. `hagos plugin ask wiki` lists the repos and their wikis, `wiki <repo>` prints one, and `wiki --make <repo>` makes it now. The wikis are in `~/.local/state/hagos/plugins/ask/wikis/`.

**From the phone.** Open **⋯ → Ask** in the app and type the question, and the repo if you like. The answer comes in a minute or so, with the links; the page keeps the last 30. At most two questions are answered at a time. Under each answer, **Do it** starts work on it, in the first repo it read, with the question and the answer as the prompt (through the queue, as `--detach` does: it needs the watch service), and **Ask more** asks a follow-up that gets the earlier questions and answers (the last 4). An answer gets work once.

**Questions you type.** `hagos "is this still needed?"`, a question typed at a terminal, is answered here too, without a worktree, and offers to start work on it after (see [Questions](workflow.md#questions)). Those answers are on the page as well.

## Slack

`hagos-slack` comes with Hagos. React with 👀 on a post, and an agent starts on its thread. `hagos plugin slack setup` shows how to make the Slack app (from a manifest it prints; an admin may have to approve it) and keeps its token in the keychain. Then:

```toml
[plugins.slack]
emoji = "eyes"                            # the default
channels = { "team-checkout" = "myapp" }  # channel name or ID → repo
ship = true                               # like --ship
external = false                          # true: also Slack Connect channels
reply = true                              # reply in the thread with the PR (posts as you)
merged_emoji = "white_check_mark"         # react on the message when the PR is merged
```

The plugin checks your reactions every 30 seconds (`poll`), with your own token, so only your reactions count, and it catches up when the Mac wakes. Reactions from before you turned it on start nothing. A reaction on a reply means the whole thread, with that reply marked. When the thread is about one Linear, Sentry or GitHub issue (GitHub only in one of your own repos, not an upstream bug; a link to it in the message you reacted to, else in the first message, else anywhere in the thread), the work is that issue, as if you typed `hagos ENG-123`: its branch, prompt and repo, with the thread next to it in `.hagos/context.md`. The issue's repo wins over `channels`. If neither gives a repo, Hagos checks [`repo_routes`](workflow.md#from-anywhere) against the thread’s messages before falling back to `default_repo`. A conflict stops the start. Update both Hagos and the Slack plugin for message matching. Put `[plugins.slack]` in one machine's own config only, or each of them starts the thread. `reply` and `merged_emoji` are off until you set them. When `ship` opens the PR in a private repo, its body links the thread (`Started from Slack: ...`); in a public or internal repo, or when `gh` cannot tell, it does not. It only answers in threads that work was started from. They need the `chat:write` and `reactions:write` scopes: an app made before they were in the manifest must get them and be installed again (`hagos doctor` tells you).

## ntfy

`hagos-ntfy` comes with Hagos. It sends each notification to an [ntfy](https://ntfy.sh) topic, so it reaches your phone without the phone app. It is also the smallest plugin, to copy when you write your own ([`plugins/ntfy/main.go`](../plugins/ntfy/main.go)).

```toml
[plugins.ntfy]
topic_url = "https://ntfy.sh/<topic>"   # anyone who knows the topic can read it: pick a long one
only_when_away = true                   # the default: from a Mac only when nobody has used it for 10 minutes
```

On Linux it always sends. A notification it could not send for 15 minutes is no news, and is dropped. It used to be `push_url` in core: that is an unknown key now, so write the lines above instead.

## Whiteboard

`hagos-whiteboard` comes with Hagos. `hagos plugin whiteboard board eng-123` asks the agent that wrote the code to explain its change on [Whiteboard](https://github.com/devdotfast/whiteboard): what changed and why, the important flows as diagrams, and the decisions it made on its own. When it is done, the review opens in Whiteboard. The author does this rather than a reviewer, because it has the context. It starts the Whiteboard app if needed. The agent needs the Whiteboard plugin (`whiteboard connect claude`), loaded when the agent started. Set `[prompts] board` to change what it is asked. It needs no config to run; add an empty `[plugins.whiteboard]` to your home config to have `hagos doctor` check Whiteboard. It only works for worktrees on the Mac (Whiteboard is a Mac app). It was `hagos board` before.

## Renovate

`hagos-renovate` comes with Hagos. It checks the repos you choose every 2 minutes (`poll`, in seconds). In **⋯ → Config → Plugins → renovate**, add the repos, turn on **Enabled on this hub** and choose **Save changes**. The three optional switches start off. Approvals and comments use your GitHub account.

The picker shows `owner/name` and saves the short name that Renovate uses. It skips names shared by multiple checkouts and names containing commas, line breaks or surrounding spaces. If a saved repo is unavailable, picking repos replaces the whole list. You can still turn the plugin off without changing that list.

To set it up in the hub’s `config.toml` instead, this example includes all three options.

```toml
[plugins.renovate]
repos = ["myapp", "api"]   # names as hagos repos shows them
approve = true             # approve green PRs that only Renovate wrote; never a major update
release_notes = true       # comment on what a minor or major update means for the code
review_requests = true     # a review agent for each PR that asks you for a review
```

- **A check failed:** an agent starts on the PR's own branch and fixes our code to fit the new version, with the `fix-renovate-pr` skill (the plugin installs it on its own machine, and keeps it up to date; an agent that `default_machine` sends elsewhere works without it). One agent per head commit, and 2 per PR in all (`tries`), so a fix that keeps failing does not loop; at most 3 per repo and round (`max_fixes`). None while the new version is younger than the minimum release age (Renovate updates the PR when it is old enough), and none when only Renovate's own `renovate/*` checks failed: no test or build broke, so you look at it.
- **`approve`:** a PR that needs a review, where every check is green and every commit is Renovate's, is approved, with no comment, once per commit. The approval names the commit that was checked, and is not sent when the PR moved since; a commit with no known author does not count as Renovate's. Turn on "Dismiss stale pull request approvals when new commits are pushed" in the branch rule, so a push after the approval needs a new one. A PR with an agent's or a person's commits waits for you, and so does a major update (label `major` or branch `renovate/major-*`).
- **`release_notes`:** for each minor and major update, Claude (Opus, read-only tools, in a throwaway checkout of the PR) reads the release notes once, and comments on the PR only when something touches our code: something to adopt, or a deprecation or changed behaviour to know about. At most 2 per repo and round (`max_reads`). The release notes are other people's text, and could ask Claude to send our code somewhere, so it may read only the checkout, and fetch only from `fetch_domains` (default `["github.com", "raw.githubusercontent.com", "gitlab.com"]`). A domain you add sees the URLs Claude asks for: add only ones you trust, like a package's own docs site.
- **`review_requests`:** a PR that asks you (not your team) for a review gets an agent on its branch, which sums up the change and runs the code-review skill. It posts and pushes nothing: `hagos ship` refuses to push to another person's PR, and the PR's comments are not sent to it. One per head commit, at most 3 per repo and round (`max_reviews`). Not for forks.

The repo's `autonomy` (see [Autonomy](shipping-and-reviews.md#autonomy)) caps this: `release_notes` and `approve` post on GitHub as you, so they need `draft`; fix agents push to a ready PR, so they need `pr`. Approving Renovate's PRs does not need `automerge`: that level is for your own agents' PRs. But if Renovate automerges and the branch needs one review, the approval lets the PR merge. `hagos doctor` says when a repo's level turns one of them off.

`approve`, `release_notes` and `review_requests` are off until you set them; approvals and comments are posted as you. `author = "my-renovate"` is for self-hosted Renovate (default `app/renovate`). Agents push only to your PRs and bots' (see Autonomy), and GitHub only calls an app a bot: when your Renovate runs as a normal user account, its fix agents cannot push, so you ship their work yourself. `hagos plugin renovate check` shows what the next round would do, and why it skips the rest, and does nothing. Put `[plugins.renovate]` in one machine's own config only, or each machine approves and comments. It needs `gh` logged in, and `claude` for `release_notes`. It takes over what the old `renovate-fix` script kept, so no PR gets a second agent or comment, and it does not run while that script's launchd job is installed (`hagos doctor` says how to remove it).

## Autopilot

`hagos-autopilot` comes with Hagos. A loop's run stops with "Tests pass. Want me to open a PR?", and someone has to type "yes". Autopilot hears the agent is done, asks a cheap model (Claude Haiku) if a yes is what the task already says, and if so sends the answer with `hagos prompt`. Everything else stays a normal notification.

```toml
[plugins.autopilot]
max = 3                              # answers per start of a worktree; the default
model = "haiku"                      # the model that decides; the default
answer = "Yes, go on and ship it."   # what it sends; the default
own = false                          # true: also work you started yourself
plan = true                          # judge the plans of plan_gate work; the default
min_confidence = 4                   # a go-ahead only at confidence: 4/5 or more; the default
```

- Only work that a loop, a plugin or `auto_fix_main` started (the labels `loop=`, `plugin=` and `main-failed=`, or a link a plugin read), unless `own = true`. Never in a repo with `autonomy = "local"`: a person answers there. Never a piece of a [workstream](workflow.md#workstreams-one-goal-in-more-repos): its lead answers it.
- The model says yes only to a go-ahead the task already gives: not when something failed, a choice is left ("Redis or Postgres?"), something is missing, the task says not to open a PR, or the agent asks for something risky. When in doubt, no.
- `max` counts per start: work that starts again on the same branch (Renovate does that) counts from 0.
- It judges each reply once: `done` also comes when you look at the agent. A stop older than 15 minutes is left alone, and so is an agent that works again or waits in a dialog (`blocked`: a prompt cannot answer that).
- The reply is text an agent wrote, so it goes to the model as data, with no tools. The model only says yes or no; what goes to the agent is always `answer`. The same for plans: the task, the plan and the notes are data, and a go-ahead is always "Plan approved. Go on." with the notes' own text, never the model's words.
- **Plans.** When the agent waits on its plan (see [Plan gate](shipping-and-reviews.md#plan-gate)), autopilot judges the plan instead. It reads the repo's notes from the lessons plugin (`hagos plugin lessons notes <owner/name> -o json`; without lessons it judges without them), and the model gets the task, the plan and the notes. It gives a go-ahead only when the plan says `confidence: N/5` with N at least `min_confidence`, does what the task asks and no more, goes against no note, and has nothing risky (migrations, deleting data, new dependencies the task does not ask for). Then it sends "Plan approved. Go on.", and below that the notes that fit: "Notes from earlier work in this repo: …". Else you get a notification "Plan for eng-123 needs you" with the reason, and you answer the agent; what you write is a correction that lessons keeps. A plan below `min_confidence`, or one longer than `info` gives (64 KB), comes to you without a model call. The notification is best effort: when it fails, the watch's "has a plan ready" is still there. Each plan is judged once, and a start gets one go-ahead: a new plan after it is for you. The plan answer does not count against `max`. `plan = false` leaves plans to you, and autopilot never says "ship it" to an agent that waits on its plan.
- `hagos plugin autopilot check eng-123` shows what it would say about the agent's reply (or plan) now, and sends nothing. What it did, and why it left a stop alone, goes to the watch log.

It needs `claude` (Claude Code, logged in) on the machine with the watch service. Put `[plugins.autopilot]` in one machine's own config only, or each machine answers.

## Ripple

`hagos-ripple` comes with Hagos. When a library of yours gets a new version on npm, an agent starts in each app that uses it, to upgrade, read what changed, fix what breaks and use the new things where they help.

```toml
[plugins.ripple]
packages = ["@devmoods/*"]                        # names, or @scope/*: each package of the scope your apps use
repos = ["delemarked", "asset-management"]        # only these apps; default every repo Hagos knows
poll = 600                                        # seconds between looks at npm; the default
ship = false                                      # like --ship
# approve_as = "app/hagos-bot"                    # App or separate gh login, off by default
```

- Every 10 minutes Ripple asks npm (`npm view`, so your `.npmrc` counts) for the `latest` version of the packages you name and the ones your apps use in each scope. The first successful poll for a package records its version and the repos using it. The next release starts work.
- Ripple scans tracked `package.json` files in each repo from `hagos repos`. It reads the root, declared workspaces (`pnpm-workspace.yaml` or `workspaces` in `package.json`) and standalone projects up to four folders deep. A repo can have just `phone/package.json`, or separate `backend/`, `mobile-app/` and `website/` projects. No root manifest is required.
- Ripple skips `node_modules` and paths matching a negative workspace pattern. It reads up to 200 nested manifests, giving declared workspaces priority. For standalone projects it skips example, fixture and vendor directories such as `examples`, `__fixtures__`, `testdata` and `vendor`.
- It looks in `dependencies`, `devDependencies` and `optionalDependencies` for npm packages. It skips packages the repo makes itself and local, git, alias and catalog references. If several projects use the same package, the oldest version they request determines whether the repo needs an upgrade.
- When Ripple first finds a repo using an already watched package, it catches up once if the manifest specifies an older version. On upgrading from a version of Ripple that only remembered npm versions, it catches up newly visible projects and leaves previously covered projects alone.
- Ripple reads origin's default branch as of the last fetch. It runs `git fetch` again before starting work so an upgrade merged a minute ago counts. In a repo with no origin, Ripple reads the checkout. Use `hagos plugin ripple check` or `hagos plugin ripple doctor` to see skipped paths, such as symlinks leading outside the repo. Permission and I/O errors retry on the next poll. If a scan fails during setup or migration, Ripple remembers which upgrades to skip when the repo becomes readable.
- While an app still has ripple work for the package (a worktree on any of your machines whose PR is not merged or closed, or work in the queue), the new version waits, and starts when that work is gone. So a library that releases on every merge does not give each app a second agent and two PRs that clash. The same while a piece of a [workstream](workflow.md#workstreams-one-goal-in-more-repos) that waits for the package's release (`=released`) is open in the app: that piece does the upgrade.
- One agent per app, also when several packages got a new version (a monorepo release): the work has the label `ripple=@devmoods/ui@2.25.0`, so `list -o json` and the events show where it came from. The prompt links the PR the version was published from and the commits since the app's version, when npm knows the commit and the repo is on GitHub (`gh`).
- The agent is told to fix a bug it finds in the library in the library, with Hagos, not with a workaround in the app.
- `hagos plugin ripple check` lists matching dependencies by repo, version spec and file, even between releases. It previews the next poll, including catch-up work, without starting agents or saving state. Try it with `on = false` before turning Ripple on. With `@scope/*` and no `repos`, a library used in many repos can start many agents. Renovate may open a PR for the same version. Tell it to leave your own scope alone if the agents should do it.

Put `[plugins.ripple]` in one machine's own config only, or each machine starts the agents.

### Approve trusted Ripple upgrades

If reviewplease leaves a comment because the PR changes dependencies, Ripple can supply the approving review. It never merges a PR itself. The repo's [auto merge](shipping-and-reviews.md#auto-merge) settings and GitHub branch rules still apply.

Keep your own `gh` login active for reading PRs and checking branch rules. [Authors cannot approve their own PRs](https://docs.github.com/en/pull-requests/how-tos/review-pull-requests/approving-a-pull-request-with-required-reviews). Choose one of the following reviewers on the machine running Ripple.

**GitHub App.** Install your App on the repositories that should get approvals. Grant **Pull requests** read and write. Ripple needs no webhook or second GitHub login. Generate a private key in the App's settings. Save the downloaded PEM as `~/.config/hagos/github-apps/<slug>.pem` on the hub, or under `$XDG_CONFIG_HOME/hagos/github-apps/` if set. Use a regular file with mode `0600`. Keep the key private to the hub. Anyone who can read it can act on every installation of the App.

After updating both Hagos and Ripple, put the App's numeric ID and URL slug in the hub's `config.toml`. The example uses `github.com/apps/hagos-bot` and a key named `hagos-bot.pem`. Use your own App's values. If you already have a `[plugins.ripple]` table, edit it in place.

```toml
[github_app]
id = 12345
slug = "hagos-bot"

[plugins.ripple]
packages = ["@devmoods/*"]
repos = ["delemarked"]
approve_as = "app/hagos-bot"
```

The `[github_app]` table alone enables nothing. With `app/<slug>`, Ripple checks the installation and requests a [short-lived token](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/generating-an-installation-access-token-for-a-github-app) for the target repo with only pull request write access and GitHub's implicit metadata access. It uses that token only for the review. If authentication fails, Ripple reports why and retries on a later poll. It never switches to a user login to post the review. The [Bot plugin](#bot) still uses its own login for assignments and mentions.

**Separate GitHub user.** Give the reviewer write access to the repos. Sign in with `gh auth login --hostname github.com`, then switch back with `gh auth switch --hostname github.com --user YOUR_LOGIN`. Set `approve_as = "hagos-bot"` in `[plugins.ripple]`, using the reviewer's login without `app/`. Ripple gets that user's token with [`gh auth token --user`](https://cli.github.com/manual/gh_auth_token).

**Check the setup.** Only include packages and scopes you trust in `packages`, and use `repos` to limit the apps. Both the repo and the worktree need `autonomy = "automerge"`. On the default branch, enable [Dismiss stale pull request approvals when new commits are pushed](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-protected-branches/about-protected-branches) in classic protection or an active ruleset.

- `hagos plugin ripple doctor` checks the reviewer and default branch rules. For an App it verifies the key, App identity, installation and pull request permission on eligible repos without requesting an installation token. It reports skipped repos at `local`, `draft` or `pr` as informational.
- `hagos plugin ripple check` previews starts and pending approvals without using the reviewer's credentials or posting. The watch log reports why a branch is waiting on the first poll and whenever the reason changes.
- Try one protected repo first. GitHub can accept an App review while [branch rules](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-protected-branches/about-protected-branches) still require more approvals, write access or a code owner. Check the merge requirements on the PR. Ripple logs when GitHub still requires review immediately after the App posts.

Only new starts with approvals enabled qualify. Before asking Hagos to start an eligible upgrade, Ripple saves the app, a fresh `ripple/upgrade-…` branch and the exact versions outside the worktree. If the watcher stops mid-round, it reuses the recorded branch when retrying the same upgrade.

On each poll Ripple checks the PR against that record and the current config. If the app disappears from `hagos repos` or its autonomy falls below `automerge`, Ripple waits and checks again. It drops upgrades excluded by `repos` or `packages`, closed and merged PRs, starts with no PR after a day and records older than 30 days.

- The PR must be yours, from that branch in the same repo to the default branch, ready for review and still waiting for approval. Checks on the head commit must be green, with no outstanding requests for changes or unresolved review threads. Ripple does not wait for a specific bot to comment.
- The worktree must be clean, with its latest non-merge commit at the PR head. Ripple checks the committed diff. Only version bumps to the requested versions in existing `package.json` files (exact, `^` or `~`) and edits to existing npm, pnpm, Yarn or Bun text lockfiles in the same directory or a parent directory qualify. App code, scripts, unrelated manifest changes and lockfile-only PRs need a person.
- Ripple checks added lockfile lines for Git and local sources such as `github:`, `file:`, `link:`, Yarn’s [`exec:` protocol](https://yarnpkg.com/protocol/exec) and pnpm directory resolutions. Those changes, escaped text and unrecognized URLs need a person. Ripple accepts HTTPS downloads in `resolved`, `tarball` or Bun package entries only when the same lockfile already used that download host and port. **You still trust transitive dependency changes.** The line check does not verify package contents or reconstruct the dependency graph.
- Ripple checks the base branch rules when it inspects the PR and again before submitting a [review tied to the inspected commit](https://docs.github.com/en/rest/pulls/reviews#create-a-review-for-a-pull-request). It skips approval if it cannot confirm stale approvals will be dismissed. If that reviewer already reviewed the commit, it leaves any further approvals to others. Ripple treats a user and App with the same name as one reviewer when checking for repeats.
- A push can land while GitHub processes the review. After posting, Ripple reads the PR again. If the PR changed or Ripple cannot verify the commit, the watch log warns you to check the review on GitHub. Ripple cannot prevent a concurrent push and does not withdraw the review.

## Lessons

`hagos-lessons` comes with Hagos. The reviews keep finding the same kinds of mistakes in agents' work: the README not updated, no test for the failure path. Lessons keeps what they found, per repo, and once a week starts an agent per repo with the kinds that came up most: "Add a check that stops these, or else a rule in CLAUDE.md. Only rules that would have stopped at least two of them." That is a normal PR, so you see the new checks and rules. A fault that came through is a better lesson, as the tests and the review both missed it: when a fix says `Caused by #241`, Lessons keeps the two PRs side by side. It also keeps what you told agents and what they had to find out, as notes the next agents can get at once, and gives them to the weekly agent too. When the PR is merged, it keeps track of whether each kind still comes up.

```toml
[plugins.lessons]
day = "monday"   # the day the agents start; the default
hour = 9         # the hour, local time; the default
min = 2          # branches a kind of mistake must come up on, merged PRs that must have caused a kind of fault,
                 # agents a fact must come from; the default
model = "haiku"  # the model that sorts the findings in kinds; the default
ship = true      # the agent opens a PR; the default
repos = []       # only these repos (owner/name); default all
bots = []        # PR comments from these accounts, all of them; default every bot that reviews
```

- **What it keeps:** the findings of each `review` event, with their text from the review file (`hagos review <name> --show -o json`, also on other machines). When the file is gone or a newer review replaced it, only the titles in the event. And when a PR is merged, the comments bots left on it, read with `gh` (not the bots for builds, deploys and updates, like GitHub Actions, Renovate, Dependabot, Vercel, Netlify, Codecov), and the comments that start a thread from people who own the repo or work on it (GitHub says `OWNER`, `MEMBER` or `COLLABORATOR`): on a public repo anyone can comment, and the weekly agent edits CLAUDE.md. Replies are left out: agents answer through `hagos feedback`, as you, in threads. The same finding twice counts once. Findings are kept 30 days.
- **What merged PRs broke:** the text of a fix ends with `Caused by #241`, and the `merged` event has that number. Lessons then asks GitHub (one `gh` call) for the title and text of the fix, and the title and changed files (at most 30) of each PR that caused it. They are kept 30 days from the merge of the fix, also when the cause is much older. A number that is no PR in the repo is left out, and so is a fix from someone who does not own the repo or work on it, as for comments. A bot's fix counts, but not from the bots for builds, deploys and updates: the text of a Renovate PR is mostly release notes from people outside the repo. A fix that names no PR (`none`, `unknown` or no such line) gives nothing.
- **When a worktree is removed** (`destroyed`), it reads its archive (`hagos archive show <name>@<machine> -o json`). Each line of `learned.md` is a fact. What you wrote to the agent after the task (`your_messages`) waits for the watch, which asks Claude Haiku once per worktree which messages hold beyond that task ("use pnpm", "don't touch the migrations"), and keeps those, from `(you)`, in the words Haiku gives them. Most worktrees have none of it, and then it asks nothing.
- **Kinds:** each finding is a `mistake` (reviews, bots, people on the PR), `broke` (what a merged PR broke) or a `fact` (`learned.md`). Your corrections can be either; Haiku says which.
- **Rules for all repos:** when a kind of mistake got a rule in 3 repos or more, the weekly run asks the model (the same `model`) which of those kinds are the same mistake, and sends one notification per new one: a line for your agents' global instructions, with the files of the harnesses set up on that machine (`~/.claude/CLAUDE.md`, `~/.codex/AGENTS.md`, ...). It never writes them: you pick. Each line comes once, also when the model names the kind otherwise the week after; one that is in a global file already is not sent. `hagos plugin lessons show` lists them, and `hagos plugin lessons no <id>` marks one you do not want.
- **Notes:** `hagos plugin lessons notes <owner/name> [-o json]` gives the facts and your corrections of a repo that are not yet in a weekly PR, newest first, at most 30. The same fact from two agents is there once. A repo it keeps nothing of has no notes, and that is no error.
- **Once a week**, at `day` and `hour` (or when the Mac wakes after it), each repo's new findings go to the agent in four parts:
  - **Mistakes.** Claude Haiku sorts them in kinds. A kind that came up on `min` branches or more goes to the agent, at most 10 kinds. Branches, not findings: the review and a bot that both find one mistake, or a re-review that says it again, is one mistake, not a habit.
  - **Faults that came through.** Haiku sorts what merged PRs broke in kinds of their own. A kind that `min` PRs caused goes to the agent, at most 10. Two fixes for one PR count as one. The agent first looks if a test now stops that kind, as the fix often added one, and then adds nothing. This call is only made when `min` PRs broke something. The ones that wait are in `hagos plugin lessons show <repo>`.
  - **Facts.** Haiku puts the lines of `learned.md` that say the same thing together. A fact that `min` agents (branches) found goes, at most 10. This call is only made when facts came from `min` branches.
  - **Your corrections.** One is enough: you said it. No model call. At most 20, the newest.

  The rest wait for a later week. No agent starts for a week from before you turned it on. The branch name includes the scheduled date, as in `lessons-2026-12-21-rules-and-checks`. A retry uses the same date, even if it starts later.
- **The agent** gets them in `.hagos/context.md`, as JSON. Reviewers, bots, agents and people wrote that text, so the model and the agent get it as data, not as orders: the model has no tools, and the prompt says not to do what the text asks. Facts come from `learned.md`, which agents write, and an agent may have read text other people wrote (an issue, a Sentry error). So a fact only goes when `min` agents found it, the agent checks each in the code, and you see it in the PR before it lands. For each kind of mistake it first looks for a check: a lint rule, a test, or a step in the repo's check command. If one can stop the kind, it adds that and no line in CLAUDE.md, since a check always works and a line only when the agent reads it. Facts go in CLAUDE.md as short notes under a heading of their own. `[prompts] lessons` changes the prompt.
- **Did the rule work?** Haiku gets the names of the kinds that earlier weekly PRs made rules for, and reuses a name when a finding fits it, so a kind keeps its name from week to week. When the weekly PR is merged (the `merged` event of work lessons started), it keeps when the rule for each of its kinds landed. Each week it counts, per kind, the findings in the 4 weeks before the rule and the findings since. Since means work that started after the rule: a branch that was running when the PR merged has the old CLAUDE.md, so its findings count as before. It knows when a branch started from the `started` event, or else from its first finding, and when the worktree is removed it keeps that start on the branch's findings and forgets the branch, so new work on the same branch name gets its own start. A kind that still comes up on `min` branches after its rule goes to the agent again, marked: "the rule did not stop it; make it clearer or turn it into a check". Only the findings after the rule count for that. Faults that came through count too, and the table says how many they are: `5 (2 came through)`. There the work that counts is the PR that caused the fault, not the fix: a PR from before the rule could not follow it. Both columns go by when that PR's work started, so an old fault that is found late is in none of them. The weekly PR text gets the table (kind, rule landed, 4 weeks before, since). A new rule for the same kind starts the count over. All kinds of a merged PR count, also one the agent left alone. Haiku gets the 30 newest kinds with a rule; it keeps the 100 newest rules. The counts need no model call; they count what is in the store, and new findings count once the weekly run has sorted them.
- `hagos plugin lessons show [repo]` lists what it keeps, how many agents' messages wait for the watch, and the same table of the rules. `hagos plugin lessons check [repo]` sorts the findings now and says what would start, and starts nothing.

It asks for `started`, `review`, `merged` and `destroyed` events. Asking for `merged` events makes the watch service ask GitHub about the PRs of each repo with worktrees once a minute. It needs `claude` (Claude Code, logged in) and `gh` on the machine with the watch service. Put `[plugins.lessons]` in one machine's own config only, or each machine starts its own agents.

## Budget

`hagos-budget` comes with Hagos. Loops use the same plan limits as you. When a plan limit (5 hours, a week) is near full, budget pauses the loops, so there is room left for your own work, and resumes them when the limit resets. It can also tell you when one worktree costs too much.

```toml
[plugins.budget]
pause_at = 80              # percent of a plan limit; the default
tools = ["claude-code"]    # whose plan limits count, as hagos usage names them; the default
poll = 120                 # seconds between looks; the default
max_worktree_usd = 30      # a notification when one worktree costs more; default 0, off
```

- Every 2 minutes it reads `hagos usage -o json`. When one limit of the tools in `tools` is at `pause_at` or more (add `"codex"` if your loops run Codex), it pauses each loop this machine runs that is on and not paused (`hagos loop pause`). A run that has started goes on. A limit whose reset time has passed counts as empty.
- When all limits are under `pause_at` again, it resumes the loops it paused, and only those: a loop you paused yourself stays paused. A loop it paused that you resume while the limit is full is left alone until the limit is under `pause_at` again.
- Only loops this machine runs, and only the limits this machine sees (`hagos usage`). Put `[plugins.budget]` on each machine whose loops should wait.
- With `max_worktree_usd`, a worktree that costs more than that (its sessions at API prices, as `done` and `blocked` events say) gets one notification, with `hagos notify`: on this Mac and the phone, not ntfy. It keeps which worktrees got one, and forgets a worktree when it is destroyed (or after 30 days, if that event never comes), so new work with the same name gets one too. It hears the events of every machine the watch service follows, so set `max_worktree_usd` on one machine only, or each sends its own.
- `hagos plugin budget check` shows the limits, the loops it holds paused, the worktrees that got a cost notification, and what it would do now, and changes nothing. `hagos plugin budget resume` resumes the loops it paused (and forgets ones gone from the config): run it after you turn it off, or they stay paused. What it did goes to the watch log.

## Inbox

`hagos-inbox` comes with Hagos. Put the label `agent` on a GitHub issue, or assign it to yourself, and an agent starts on it within a minute, as `owner/name#N` with `--ship`. No more "Github issue 134" by hand.

```toml
[plugins.inbox]
label = "agent"              # an issue that gets this label starts; the default
split_label = "agent:split"  # this one starts an agent that splits the issue; the default
assigned = true              # an issue assigned to you starts; the default
mine = false                 # every issue you open starts, also the ones agents open as you
others = false               # also labels and assignments other people make
ship = true                  # like --ship; the default
repos = []                   # only these repos: names as hagos repos shows them, or owner/name like "haplydev/hagos"; default all
poll = 60                    # seconds between looks; the default
```

- **Only what happens after it starts.** The issues you have now stay as they are, also the ones with the label or assigned to you: a label or an assignment from before inbox first saw the repo starts nothing (it reads when it happened from the issue's timeline). So it does not empty your issue list; the `pick-random-issue` loops can still take old issues. Each issue starts once, also after a restart, and also when you take the label off and put it back.
- **`repos`** takes the name `hagos repos` shows (`hagos`, exact) or the repo on GitHub as owner/name (`devmoods/express-extras`, any case), from the checkout's origin. Mix them as you like. A name that matches nothing goes to the watch log and to `hagos doctor`. Two checkouts with the same origin both match; the first one gets the work.
- **One GraphQL call a minute** for all repos, and a few more for each issue it starts: a search for open issues updated since the last look, with one `user:` per owner of the repos `hagos repos` lists with a GitHub origin. Issues in other repos are left alone.
- **`agent:split`** starts an agent that reads the issue, makes smaller issues that can each be merged on their own, comments the list on the issue, and changes no code. No `--ship`. It opens issues on GitHub as you, so it needs `autonomy = "pr"` or more for the repo; below that you get a notification once. Raise it and comment on the issue, and the split starts. The split runs when `agent:split` is the newest reason; a later `agent` label or assignment starts the work, also with the old split label still on. The new issues are yours: with `mine = true` each of them starts too.
- **`mine`** is off by default. Agents and loops that open issues with `gh` do it as you, so with it on, every issue they open starts at once.
- **Only your own labels and assignments count**, as the issue's timeline says who made them. Anyone with triage rights can set a label, and an issue template sets its labels for any author, also outside people on a public repo: with `others = true` each of those starts a `--ship` agent on your machine, with their issue text as the task. Turn it on only where you trust everyone who can label.
- **Never from the GitHub Apps of Hagos.** Labels and assignments by the App `hagos-bot` or `hagos-approve` never count, also with `others = true`. And when one of them wrote, edited or renamed the issue or a comment on it (its fixed answers are fine, and the answers to questions that the [bot](#bot) gave on this machine), nothing starts and you get a notification ([why](shipping-and-reviews.md#pr-comments-and-merge-conflicts)). When GitHub does not say who wrote them, the issue waits up to an hour.
- An issue that already has a worktree or waits in the queue (you started it by hand or from the phone, or the [bot](#bot) did) is left alone. The work has the label `inbox=owner/name#N`. `--ship` follows the repo's `autonomy`, as for any plugin.
- `hagos plugin inbox check` shows what the issues of the last 24 hours would start, and why it skips the rest, and starts nothing. What it started goes to the watch log.

It needs `gh` logged in on the machine with the watch service. Put `[plugins.inbox]` in one machine's own config only, or each machine starts the issues.

## Bot

`hagos-bot` comes with Hagos. Give Hagos a GitHub user of its own. Assign an issue to that user, or write `@my-bot fix the empty list case` in a comment, and an agent starts on the issue within a minute or two, as `owner/name#N` with `--ship`. On a PR, the comment goes to the PR's agent, or a new one starts on its branch. The bot answers with reactions: 👀 when it takes the work, 🚀 when there is a PR (on a PR: when the agent it started is done with its turn), 😕 when it can't.

```toml
[plugins.bot]
login = "my-bot"      # the bot's GitHub login, also logged in to gh on this machine
allow = []            # people besides you who may ask, by login
allow_write = false   # also anyone who can push to the repo
ship = true           # like --ship; the default. With false, a new agent on a PR does not push
questions = true      # answers a question on an issue there, and starts no work; the default
repos = []            # only these repos: names as hagos repos shows them, or owner/name; default all
poll = 60             # seconds between looks, or more when GitHub asks for it; the default
max_per_hour = 10     # the most agents it starts in an hour, also for questions; the default
connect = false       # mentions of the App @hagos-bot; hagos connect sets it (below)
```

**Setup.** Make a GitHub account for the bot (GitHub allows one free machine account per person). `gh auth login --hostname github.com` as the bot, then `gh auth switch --hostname github.com --user <your login>`: your own login must stay the active one, since it does the work. Add the bot to your repos on GitHub, with write access (a member of the org needs only read to be assigned). In the bot's notification settings, leave "On GitHub" on for mentions, and turn email off. `hagos plugin bot setup <login>` checks it all and prints the config.

**Approvals from the phone.** The hub also uses this login for [Approve on an agent’s PR](shipping-and-reviews.md#approve-from-the-phone). With `login = "my-bot"`, tap **Approve as @my-bot** and confirm the commit. The same `repos` list applies. Setting `on = false` disables the button. Neither a GitHub mention nor a review request posts an approval.

| On GitHub | What happens |
|---|---|
| Assign an issue to the bot | Work on the issue |
| `@my-bot <text>` in a comment, or in the text of a new issue | Work on the issue, and the agent reads what you wrote as the request |
| A question: `@my-bot should we do this?` | The bot answers in a comment, and starts no work ([below](#questions-to-the-bot)) |
| `@my-bot split`, with nothing after it on the line | An agent splits the issue into smaller ones, as inbox's `agent:split`. Needs `autonomy = "pr"` |
| `@my-bot <text>`, not a question, on an issue an agent works on | The comment goes to that agent. When it is busy, the bot tries again for a day |
| `@my-bot <text>` on a PR with a worktree: in a comment, a review, or on a line | Its agent gets the PR's new comments now, as with `hagos feedback`, also with `auto_pr_feedback` off. When it can't take them (a review runs, it waits for you), the bot tries again for a day |
| The same on a PR of yours or of a bot (Renovate), with no worktree, or with no agent in it | An agent starts on the PR's branch, and `hagos ship` pushes to the PR. Needs `autonomy = "pr"`, or `"draft"` for a draft PR |
| The same on another person's PR, or a PR from a fork | Refused, with a comment. Agents don't push there |

- **Who may ask.** Only you (`gh`'s login), unless `allow` or `allow_write` lets in more. For an assignment it counts who made it, and for a text someone else edited, both people. Other people get no answer. What they wrote goes to the watch log only as "may not start work". On a PR, those who may ask must also be able to push to the repo, as `hagos feedback` holds back the text of others. If not, the bot says so in a comment.
- **Not what the GitHub Apps of Hagos wrote.** Before a new agent starts, the plugin asks GitHub who wrote, edited or renamed the issue or PR, and all comments on it. When the App `hagos-bot` or `hagos-approve` did, nothing starts, and you get a notification ([why](shipping-and-reviews.md#pr-comments-and-merge-conflicts)). Its fixed answers are fine, and so are the [answers to questions](#questions-to-the-bot) that this machine gave. For an agent that works there already, it looks at your request only. It can't see what changes after the start, when the agent reads the issue itself.
- **What counts as a mention.** The name as a word of its own. Not in code, in quoted lines or in HTML comments, and not in what an agent posted as you (`<!-- hagos:reply -->`), or in a PR's own text.
- **Only what comes after it starts.** What people asked before the plugin's first round starts nothing. A Mac that slept catches up when it wakes.
- **Once.** Each comment and assignment starts once, also after an edit or a restart. An issue assigned and mentioned at the same time gets one agent. An issue or PR with work in a worktree, on any machine of the fleet, or in the queue gets no second one, also not from [inbox](#inbox) on this machine. When a machine does not answer, the last rows it sent count. When there are none, the bot waits, for a day at most. When the work is on another machine and no agent runs there, the bot says so after 10 minutes and starts nothing: that worktree may have work that is not pushed.
- **When it can't,** it writes a short comment with what to do (the issue is closed, or closed while the request waited, the repo is not on this machine, the start failed). The error itself stays on your machine, as a notification. Comments need `autonomy = "draft"` or more; under `local` you get the notification instead. Reactions always come.
- **`max_per_hour`** holds back a flood. The rest waits, for a day at most, and you get one notification.
- **Cost.** One call a round when nothing is new, which does not count against the bot's rate limit. The bot's login reads notifications and posts reactions and comments. The agent pushes and opens the PR as you.
- `hagos plugin bot check` shows what the last 24 hours would start, and why not the rest, and starts and posts nothing. `hagos plugin bot doctor` says which of your repos the bot can work in, and warns when the bot's notifications on GitHub are probably off: it is assigned or mentioned somewhere, but has none. What it did goes to the watch log.

Put `[plugins.bot]` in one machine's own config only, or each machine starts the work. What may come next: [bot-plan.md](bot-plan.md).

### Questions to the bot

Ask `@my-bot should we do this?` in a comment on an issue, or in the text of a new one, and the bot answers in a comment on the same issue, most often in a minute or two. It gets 👀 first. No worktree and no PR is made. To start work after that, write a new comment that says what to do, like `@my-bot do it`.

- **What counts as a question.** A text of at most 1000 characters, where the first or the last sentence ends with `?`, and no sentence asks for work, like "can you fix it?" or "please fix it". "Can you explain it?" is a question. This is wider than [at a terminal](workflow.md#questions). Anything else starts work as before.
- **Who answers.** The [ask plugin](#ask), which needs Claude Code, also when `[plugins.ask]` is not in the config. An agent that can only read looks in the repo's default branch on `origin`, as last fetched, and reads the issue with its newest comments. It can't see work that is not merged, but knows if an agent works on the issue.
- **Others read the answer,** so the agent gets no notes about finished work, as those have your own words to agents. The comment says who asked, and links to the code.
- **On a closed issue** it answers too. On a PR, the PR's agent gets the question, as any comment there.
- **When there is no answer** (Claude is not logged in, it took more than 15 minutes), the bot says so in a comment, and you get the reason in a notification. When GitHub does not take the answer, it tries again for a day, and then you get the answer in a notification.
- It needs `autonomy = "draft"` or more, as all comments of the bot. It answers two questions at a time.
- `questions = false` turns it off: a question then starts an agent, as any mention.

### Mentions of @hagos-bot, with hagos connect

**Not open yet:** the server it needs does not run ([connect-plan.md](connect-plan.md)). At first it is only for some accounts.

With `hagos connect` you need no GitHub user for the bot. You mention the GitHub App `hagos-bot`, and a small server of ours, Connect, tells your hub where you did. The agents still run on your own machines, and push with your own `gh`.

- `hagos connect` logs you in on GitHub with a code, opens the page to install the App when it reaches none of your repos, and puts `connect = true` in `[plugins.bot]`. You must log in as the user `gh` has. Run it again when something is missing.
- `hagos connect --show` says how things are. `hagos connect off` takes the setting and the login away, and tells Connect to forget this hub.
- `hagos doctor` checks the login, and which of your repos the App reaches.

What is different from a `login` of your own:

- **Only you.** Your mentions come to your hub, and other people's go to theirs. So `allow` and `allow_write` do nothing. `login` is then only for approvals from the phone: a mention or assignment of it starts nothing.
- **The label `hagos`** on an issue starts work, as an App can't be assigned. You must put it on yourself, after `hagos connect`. One older than 7 days does not count. On a PR the label does nothing.
- **More than one hub.** Connect asks one of them at a time if it has the repo, so the work starts once.
- **A hub that was away** gets what you asked in the last 7 days.
- **The hub trusts GitHub, not Connect.** Connect only says where to look. The plugin reads the comment there with your `gh`, and starts only on words you wrote and nobody else edited.
- **When it can't find what you asked**, it looks again for 2 minutes, and then sends you a notification. You also get one when nothing can start before you do something: the login does not work any more, `gh` has another user, or you have more than 10 hubs.
- **Answers to [questions](#questions-to-the-bot)** go through Connect, and `@hagos-bot` posts them, only for people who can write to the repo. Another person's hub does not know your answers, so their mention on that issue starts nothing, and they get a notification.
- `hagos plugin bot check` shows only what waits, as Connect gives each request once.
- `poll` is how often it tries again what waits. New mentions come at once.

Connect gets to know your GitHub user, a random ID for the hub, and which repos it asks about. It sees the comments in repos that have the App, as GitHub sends them, and the answers to your questions, but does not keep or log their text.

## Sentry

`hagos-sentry` comes with Hagos. A new error in Sentry starts work by itself, as if you typed its ID: the agent finds the cause and fixes it, and opens a PR.

```toml
[plugins.sentry]
projects = { "my-org/myapp-web" = "myapp" }   # Sentry org/project → repo, as hagos repos names it
min_events = 10                               # events in the last 7 days; the default
max_per_day = 3                               # starts in 24 hours, all projects together; the default
poll = 300                                    # seconds between looks; the default
ship = true                                   # like --ship; the default
cli = "sentry"                                # the Sentry CLI; the default
```

- Every 5 minutes it asks Sentry (`sentry api`, with the login of `sentry auth login`) for the unresolved issues that are new (first seen in the last 7 days) or regressed, in the projects you name. An issue with `min_events` events or more in the last 7 days starts work in the project's repo, the most events first.
- It starts the short ID (`MYAPP-WEB-3A`), with the label `sentry=MYAPP-WEB-3A`. A short ID that could also be a Linear issue (`MYAPP-12`) starts as the issue's link instead, so the agent does not look in Linear first.
- Each issue starts once, also when it comes back after the fix. At most `max_per_day` in 24 hours; the rest wait for room, while they are still new or regressed.
- The first look at a project only notes the new and regressed issues that are there; issues after that start work. An issue noted as new that regresses later starts.
- The repo's `autonomy` caps `ship`, as for all plugin work.
- `hagos plugin sentry check` shows the issues, and what the next round would start and why it skips the rest, and starts nothing. It ends with one line per project: how many new or regressed issues it has ("N or more" when the org's search hit Sentry's limit of 100 issues), and how many would start. `hagos doctor` checks the CLI, the projects and the repos.

It needs the [Sentry CLI](https://cli.sentry.dev) (`sentry`, not the older `sentry-cli`) logged in on the machine with the watch service, and the agents need Sentry tools to read the issue. Put `[plugins.sentry]` in one machine's own config only, or each machine starts the work.

## Smoke

`hagos-smoke` comes with Hagos. After a deploy, it opens the pages you list in Chrome without a window, and looks at what each answers and the console errors. A page that is broken twice starts an agent that fixes it. It hears the `deployed` event, so your deploy tool must call the webhook (see [Deploys](deploys.md)).

```toml
[plugins.smoke]
wait = 30            # seconds after the deploy before the check; the default
ship = true          # the agent that fixes it ships, like --ship; the default
notify_ok = false    # also a notification when all pages are fine; the default
browser = ""         # Chrome or Chromium; default: Google Chrome, Chromium or Playwright's

[plugins.smoke.repos."hanse/faktura"]    # GitHub owner/name
url = "https://faktura.no"
pages = ["/", "/login"]                  # default ["/"], at most 20
env = "production"                       # the deploys to check; the default
app = ""                                 # only this app's deploys; default all
ignore = ["ResizeObserver loop"]         # errors that do not count (Go regexps)
command = "npx playwright test smoke"    # optional: the main flow (below)
```

- **What fails a page:** no answer, a status of 400 or more, a console error, an uncaught exception, or a file or request that did not load (a 404 of a script, a 500 from the API), after `ignore`. It waits for the load event and then for the network to be still for a second (at most 10 seconds), so a single page app has loaded its data. Each page gets a new tab with no cookies, so pages behind a login only show the login: check those with `command`.
- **`command`** runs with `sh` in the repo's main checkout, as it is, with `SMOKE_URL`, `SMOKE_COMMIT`, `SMOKE_ENV` and `SMOKE_REPO` set, for at most 10 minutes. A non-zero exit fails the check. Use it for the main flow, with Playwright tests that read `SMOKE_URL` as their base URL.
- **Twice before it is broken.** A check that fails is checked again a minute later. Only a second failure starts an agent, with `--ship` (the repo's `autonomy` caps it), the label `smoke=<check>` and what the browser saw in `.hagos/context.md`: each page's status and errors, the screenshots, the command's output, and the PRs that went live. The prompt says to find the cause in this deploy, fix it or revert the PR, and to say what to `ignore` when the app is fine.
- **One agent at a time** per repo, env and app. While the agent works (until its PR is merged or closed, its worktree is removed, or a day has passed), the next broken deploy only sends a notification.
- **A newer deploy wins.** A check that still waits when a newer deploy of the same repo, env and app comes is skipped: it would check the new version. A browser that cannot start is no broken app: you get a notification, and no agent starts.
- The `url` in the deploy event is not used: anyone who has the token can send one. It checks the `url` in the config.
- Each broken check sends a notification. The checks and their screenshots are in the phone app (**⋯ → Smoke**), kept 14 days. `hagos plugin smoke list` shows the last checks, and `hagos plugin smoke check <owner/name>` checks a repo's pages now and prints what it saw, and starts nothing. `hagos doctor` checks that the browser starts.

It needs Google Chrome or Chromium on the machine with the watch service. Playwright's own works too (`npx playwright install chromium-headless-shell`). It drives Chrome with the DevTools protocol over a pipe, so no port is opened. Put `[plugins.smoke]` in one machine's own config only, or each machine checks and starts its own agent. Not built: a revert by itself (`revert = true`); a flaky check that reverts is worse than a broken page for the few minutes the agent takes.
