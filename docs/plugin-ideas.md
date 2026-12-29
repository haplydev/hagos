# Plugin ideas

Plugins we could make, best first. Each one uses the hooks we have (`watch`, `resolve`, `event`, see [plugins-plan.md](plugins-plan.md)), and says what core must add, if anything.

## What the numbers say (2026-11-23 to 2026-11-30)

From `~/.local/state/hagos/events.jsonl`:

- 146 worktrees started, 127 PRs, 125 merged. With `auto_merge`, almost nothing is stopped by a person.
- 124 of 146 starts were prompts, most of them loops (`pick-random-issue`, `ux`, `security`, `feature-hunt`). 4 loop runs found nothing to do: "No open issues".
- About 5 agent turns per worktree, up to 19. 20 times an agent waited for you.
- About $780 at list prices.
- Several hand-typed tasks were the same kind: "Github issue 134", "Split up github issue 135", "I'm now using this library in delemarked, but I got an error", "Make the library require React 19.3".

So the work is not slow to start. What costs you time is what happens after the merge, the work between your own repos, and agents that make the same mistakes again.

## 1. ripple: a library change reaches the apps that use it ([#82](https://github.com/haplydev/hagos/issues/82))

Built: `plugins/ripple/`, see the README. It hears a new npm version, not `merged`: the apps can only upgrade to a version that is published, and a merge in a library is often not a release. The label is `ripple=<package>@<version>`, as one version can hold many PRs; the prompt links the PR and the commits. Core: a watch line has `labels`. The line in the skill is there too.

The devmoods libraries (`ui`, `fetch`, `express-extras`, `forms`) are used by your apps (`delemarked`, `asset-management`, `control-plane`, ...). Today you carry each change over by hand, and find breakage later ("call to Function() blocked by CSP").

- **Hears** `merged` in a library repo (and, better, a new npm version).
- **Finds** the repos that depend on the package (their `package.json`).
- **Starts** one agent per app: "Upgrade `@devmoods/ui` to 2.4.0. Read the PR. Fix what breaks, use the new things where they help." `--label ripple=devmoods/ui#88`, so the chain shows in `list` and the feed.
- The other way: an agent in an app that finds a bug in a library starts work in the library, not a local workaround. That is a line in the skill, not a plugin.

Core: nothing required. `hagos repos -o json` (from #81) gives the path per repo, so the plugin does not scan `~/dev` itself. It has no GitHub name yet: the plugin reads `origin` per path, or core adds a `github` field.

## 2. smoke: check the app after the merge ([#83](https://github.com/haplydev/hagos/issues/83))

Built: `plugins/smoke/`, see the README. Where it went another way than below:

- **It hears `deployed`, not `merged`**, so it does not guess when the deploy is done. It waits `wait` seconds (30) after it, for a CDN or a slow start.
- **Chrome, not Playwright or Ladybird.** The plugin drives Chrome or Chromium itself with the DevTools protocol over a pipe (`--remote-debugging-pipe`), so it needs no Node, no Go module for a WebSocket and no open port. Playwright's own Chromium works as the browser. The main flow is `command`, which can run your Playwright tests with `SMOKE_URL`.
- **Twice before it is broken**, a minute apart, and **one agent at a time** per repo, env and app: a fix that is not deployed yet does not start a second agent on the next deploy.
- **No `revert`.** A flaky check that reverts is worse than a broken page for the few minutes the agent takes.
- **Screenshots go to the phone app** (a page per check), and a broken check sends a notification.

125 PRs merged in a week with nobody looking at the app. A broken page is found when you use it.

- **Hears** `merged`.
- **Waits** for the deploy (a GitHub deployment status, or a URL per repo that shows the new commit).
- **Checks** the pages in a short list per repo: answers 200, no console errors, the main flow works (Playwright, or Ladybird). Screenshots go to the feed.
- **On failure** starts an agent with `--ship`: "The deploy of #88 broke /login: <what it saw>". Or reverts, when `revert = true`.

Core has it: the merge commit on `merged`, and the `deployed` event, from [deploy-plan.md](deploy-plan.md). Config per repo: `url`, `pages`.

## 3. lessons: review findings become rules ([#84](https://github.com/haplydev/hagos/issues/84))

Built: `plugins/lessons/`, see the README. The findings are sorted in kinds once a week, by Claude Haiku, not as they come: it sees them all at once, and it costs one call per repo and week (one more when facts from several agents came in, and one more when several merged PRs broke something). The agent gets them through the plugin's own `resolve`, so they land in `.hagos/context.md` as JSON, not in the prompt.

You said it yourself: the review bots find too much that the agent should have got right. The checklist at the top of each prompt is the start. This makes it grow by itself, per repo.

- **Hears** `review` (findings), and reads the PR comments the bots left before `merged`.
- **Keeps** them per repo, grouped ("forgot to update the README", "no test for the failure path").
- **Once a week** starts an agent per repo with the most common ones: "Add rules to CLAUDE.md so these do not happen again. Only rules that would have stopped at least two of them." That is a normal PR, so you see the new rules.

Core: nothing. The `review` event has the finding titles (at most 20); the full text is in the worktree's review file. Read it when the event comes: the next review replaces it, and gc removes the worktree after the merge. The file is text an agent wrote, so the weekly prompt treats it as data, not as orders. The bot comments on the PR come from `gh`, not from an event.

## 4. inbox: issues start themselves ([#85](https://github.com/haplydev/hagos/issues/85))

Built: `plugins/inbox/`, see the README. Only what happens after it first sees a repo counts (the issue's timeline says when a label or assignment came), so it does not empty the issue list. "One you open yourself" is off by default (`mine`): agents open issues as you too, and each of those would start at once. A split needs `autonomy = "pr"`, since it opens issues. Only labels and assignments you make count (`others` for the rest): anyone with triage rights, or an issue template, can set a label.

`pick-random-issue` runs on a timer, and runs dry. You also type "Github issue 134" by hand.

- **Watches** GitHub issues in all your repos (one GraphQL call a minute): a new issue with label `agent`, or one you open yourself, or one assigned to you.
- **Starts** `owner/repo#N` with `ship = true`. A label `agent:split` starts "split this issue into smaller ones" instead.
- Then the `pick-random-issue` loops can go, or run only for old issues.

Core: nothing. GitHub issue starts are core already.

## 5. autopilot: answer the easy stops ([#86](https://github.com/haplydev/hagos/issues/86))

Built: `plugins/autopilot/`, see the README. It hears only `done`: an agent that is `blocked` waits in a dialog (a permission, a question with choices), and `hagos prompt` refuses to type into that. It is also the plan gate (`plan_gate`, [docs/knowledge-plan.md](knowledge-plan.md)): it judges a plan with the repo's notes from lessons, and sends a go-ahead with the notes that fit, or asks you.

An agent stops for things like "Should I go on?", "Want me to open a PR?" or "Tests pass, done". You read it and type "yes".

- **Hears** `done` and `blocked` for work started by a loop or a plugin (not your own prompts, unless you turn that on).
- **Reads** the last reply (`hagos prompt` has it from the session log) and asks a cheap model: is this a yes/no that the task already answers?
- **Answers** with `hagos prompt <name> "Yes, go on and ship it."`, at most 3 times per worktree. Everything else is a normal notification.

Core: every loop run has the label `loop=<repo>/<name>` in `task.labels` ([#89](https://github.com/haplydev/hagos/issues/89)), so an event tells it from your own work, also from a manual `-b loop-x`. Work a plugin's `watch` starts has `plugin=<name>`. And `hagos info -o json` carries the last reply in `last_reply` ([#90](https://github.com/haplydev/hagos/issues/90)), so the plugin does not need its own log reader. `done` also comes when you look at the agent, so the plugin must skip replies it has already seen.

## 6. budget: keep room for your own work ([#87](https://github.com/haplydev/hagos/issues/87))

Loops and plugins use the same plan limits as you.

- **Hears** `done` (it has `cost_usd`) and reads plan limits.
- **Pauses** the loops (`hagos loop pause`) when the 5 hour or the week limit is near 80%, and resumes them when it resets. A worktree over a set cost (say $30) gets a notification.

Core: nothing. `hagos usage -o json` already has the plan limits.

Built: `plugins/budget/`, see the README. It looks at the limits every 2 minutes (a `watch` that prints no work), not on `done`: while the loops are paused, no `done` may come to say the limit reset. It pauses only the loops this machine runs; a hub's `loop list -o json` does not say if a loop on another machine is paused. The notification when a worktree costs more than `max_worktree_usd` comes on `done` and `blocked`, once per worktree, with `hagos notify` ([#138](https://github.com/haplydev/hagos/issues/138)).

## 7. sentry: new errors start work ([#88](https://github.com/haplydev/hagos/issues/88))

Sentry issue IDs work already, but only when you type them.

- **Watches** new Sentry issues (first seen, or a regression) in the projects you name, above a set count of events.
- **Starts** the issue ID with `ship = true`, at most N a day.

Core: nothing. If `control-plane` already gets the errors, it could start the work there instead (`--detach`), and this plugin is not needed.

Built: `plugins/sentry/`, see the README. control-plane does read the errors (its `errors` collector), but only to post them in the feed; it starts agents only from notes you write. So both ways needed new code, and the plugin does not need control-plane to run. It asks for `is:new` and `is:regressed`, counts the events of the last 7 days (the time Sentry keeps an issue new or regressed), and starts the short ID, or the issue's link when the ID could be a Linear one.

## Not worth it now

- More places for notifications (Telegram, Pushover). ntfy and the phone app cover it.
- A Linear plugin to move issues. You use GitHub issues.
- Calendar or focus plugins. Loops already run at night.

## Order

1 and 2 first: they catch what the auto-merge lets through. 4 is small and removes the dry loop runs. 6 needs nothing from core. 1, 3, 4, 5, 6 and 7 are built (6 without the cost notification). Left: 2, and the rest of 6. What is left in all plans: [roadmap.md](roadmap.md).
