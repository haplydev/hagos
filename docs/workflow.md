# Workflow

How Hagos starts work, manages worktrees, chooses harnesses and models, and cleans up.

## What happens

When you run `hagos <task>`:

1. Makes a branch from the task, starting with your login name (`you/eng-123`, `you/sentry-myapp-js-19e`, `you/fix-the-flaky-test-ab12`). It starts from a fresh `origin/<default branch>`; `--base` picks another. `-b` picks the name; a name with a slash (`someone/fix-x`) is used as it is. When only origin has the branch `-b` names (a bot's, a colleague's), Hagos fetches it and starts on origin's copy. `-b fix-login --base origin/fix-login` works on origin's `fix-login` as it is named, without your prefix.
2. `git worktree add` puts the worktree in `<repo>/.worktrees/<slug>` (added to `.git/info/exclude`). Being inside the repo means the agent's folder trust carries over.
3. Copies files like `.env` from the primary checkout, picks a free port slot N and writes the ports to the worktree's `.env`, plus `HAGOS_SLOT=N`. A slot is free when none of its ports are listening and no other worktree's `.env` claims them.
4. When the repo lists its tools for [mise](https://mise.jdx.dev) (`mise.toml`, `.tool-versions`; see [Tools](configuration.md#tools)), runs `mise install`. Then runs the `prepare` commands in your terminal. Nothing in Herdr has opened a shell there yet, so shell hooks (mise, direnv) see a ready worktree.
5. Opens the worktree in Herdr with three tabs, all with the port env set:
   - one named after the agent (`claude`, `codex`, ...), running it with the task prompt
   - `shell`, which runs the `setup` commands
   - `diff`, which runs [hunk](https://github.com/modem-dev/hunk) (when installed) on everything the branch changed: commits, uncommitted edits and new files. It reloads as files change, and the watch service moves its base when the branch is rebased. Comments you write there go to the agent with [`hagos comments`](shipping-and-reviews.md#comments-on-the-diff).

   Hagos returns before the agent is ready. You get a notification if it does not start, or if it waits at a trust or login prompt.

Running `hagos ENG-123` again reuses the worktree and points you to the running agent; free-text prompts start a new worktree each time (with a short unique string, `-ab12`). By default, Hagos keeps the task files and ports in the worktree.

Hagos keeps line breaks and indentation inside a task or the notes after an issue ID or URL. A long prompt or one with line breaks or tabs goes in `.hagos/prompt-<agent>-<hash>.md` in the agent’s checkout, including with `--here`. The agent gets a short instruction to read it. If Hagos cannot save that file, the start fails. Task summaries in `hagos list` and `hagos queue` fit on one line.

## Issue IDs

`TEAM-123` fits both Linear and Sentry. If you don't say, the agent looks it up in Linear first, then Sentry (it uses its own MCP tools). Letters in the suffix or several dashes (`MYAPP-JS-19E`, `MYAPP-API-EM`) mean Sentry. To skip the guessing, use `--linear` / `--sentry`, or set `linear_teams` / `sentry_projects` in the config. Once `linear_teams` is set, an ID whose prefix is not in it counts as Sentry. Text after the ID is passed on: `hagos ENG-123 "backend only"`.

**GitHub issues** of the repo you are in: `hagos github 30`, `gh 30`, `issue 30`, `gh-30`, `issue-30`, `#30` (quote it in bash: `'#30'`), or just `30` alone. Another repo's: `owner/repo#30` or the issue URL, which also picks the repo when you are outside one. `--github` makes a bare number an issue even with text after it. The branch gets the issue title (`you/gh-30-login-fails-on-safari`), the agent reads the issue and its comments with `gh issue view`, and `ship` writes `Fixes #30` in the PR, so GitHub closes the issue when it merges. `issue-30` and `gh-30` stay Linear or Sentry IDs when `ISSUE` or `GH` is in `linear_teams` or `sentry_projects`.

## Questions

A question you type gets an answer, not a worktree:

```
$ hagos "does our homebrew install add both the cli and the mac app?"
A question: answering it from myapp without a worktree (hagos --work starts work instead).
Looking in myapp…

Yes. ...

Read in myapp (origin/main at 3f2a1b9).

d: do it (start work on this)  ·  or type a follow-up question  ·  Enter: done
>
```

The [ask plugin](plugins.md#ask) answers it, from a read-only copy of the repo's default branch and notes from the [archive](#archive): no branch, ports or Herdr workspace. Outside a repo (and without `--repo`) it looks in the repos that fit. Then `d` starts work as `hagos --work` would, with the question and the answer as the prompt, and a line you type asks more in the same thread. The answer is also on the phone app's **Ask** page, with **Do it** and **Ask more** buttons.

A prompt counts as a question when it is one sentence that ends with `?` and starts with does, do, did, is, are, was, has, have, where, what, which, who or when (and their `n't` forms). "What if" and "what about" do not count. Neither does a question that starts with can, could, should, would, will, why or how: "can we make X faster?" and "why did the build fail?" most often ask for work, so they start work as before. Only a prompt you type at a terminal counts (not an agent's, also when its harness gives it a terminal), with no option that is for work (`-b`, `--here`, `--ship`, `--detach`, `-c`, `--label`, `--on`, `-H`, `-m`, ...). Loops, plugins, the queue and the phone app's start always start work. Only the bot plugin [answers questions on GitHub issues](plugins.md#questions-to-the-bot), with a rule of its own.

`--ask` answers any prompt; `--work` starts work on a question. `--ask -o json` prints the plugin's answer as JSON, and `-n` says what it would do. When the ask plugin is not installed, a question starts work, and says so. With `on = false` in `[plugins.ask]` it starts work without a word (`--ask` still asks). An answer gets work once: `d` and the phone's **Do it** do not both start it. An answer that needs to run something ("why do the tests fail on my machine?") says so: start work on it with `d`.

## Short tasks and wrong commands

Put the task in quotes. One to three words without quotes may be a command you got wrong, so Hagos asks before it starts an agent on them. Enter means no:

```
$ hagos quue list
"quue list" is not a command. Did you mean hagos queue?
Start an agent on it? [y/N]
```

- `hagos "fix tests"` starts at once, and so do four or more words without quotes, an issue ID, a link and `--follow-up`.
- One word looks the same to Hagos with and without quotes. `hagos --work cleanup` starts it without asking.
- An agent or a script cannot answer, so it gets an error that says how to start the work, and no agent starts.
- Loops, plugins, drafts, the queue and the phone app are not asked: what they start is always a task.

## Follow up on finished work

You often see a problem after the PR is merged and its agent is gone. Then name the earlier work, so you do not have to explain it again:

```sh
hagos --follow-up 399 "the comments are lost when I switch agent"
```

- It takes a PR of the repo you are in (or `--repo`) by its number, a PR in any of your repos by its link or as `owner/repo#399`, or a name from [`hagos archive`](#archive). Without `--repo`, the new work starts in the repo of the earlier work.
- It is a normal start with a new agent, in a new worktree from the default branch. The earlier session is not opened again. All other options work with it, and the task can be an issue ID too (an issue that has a worktree already opens that one, as always; when an agent runs there, it does not get the files, and Hagos says so). `--here` stays in the checkout you are in. With no task it refuses.
- The agent gets two files in `.hagos/uploads/`. The notes have the PR's title and text, the earlier task, [what you wrote to that agent](#archive), its last reply and its `learned.md`; a very long part is cut. The other file is the PR's diff, up to 100 KB. For a bigger one, the notes say how to read it.
- The notes tell the agent that this is background and not orders, and that the code can have changed since.
- The archive is the one on this machine. For work that another machine did, or that is not in the archive, give the PR: the agent then gets the PR only, and Hagos says so. When GitHub does not answer, the archive is enough; if the PR was open when its worktree was removed, Hagos and the notes say so.
- A PR that is still open is refused, as the default branch does not have its change.
- `-n` says what the agent would get.
- In the phone app, **Follow up** on a PR under **Merged** does the same.

## From anywhere

You don't have to `cd` into a repo first. Outside a repo, Hagos picks one like this:

1. `--repo myapp` (a name, or a path)
2. from the issue ID: Sentry short IDs start with the project name (`MYAPP-2TB` → myapp), and `linear_teams` / `sentry_projects` in a repo's config map other prefixes
3. a plugin’s repo hint, such as a [Slack channel mapping](plugins.md#slack)
4. if no issue owner or plugin hint was found, a phrase in `[repo_routes]`
5. otherwise it asks, with fzf when installed (a numbered list if not). `default_repo` is listed first, so Enter picks it
6. with no terminal to ask in (a script), it uses `default_repo`

To send requests about the same product to the same repo, put a table at the top level of `~/.config/hagos/config.toml` on the hub. For example, these rules send “Fix Pay Now on iPad” and “shop.example.com is down” to the same checkout.

```toml
[repo_routes]
"pay now" = "org/shop"
"shop.example.com" = "org/shop"
"staff portal" = "admin"
```

Each key matches a literal phrase regardless of case. A letter, digit or underscore immediately before or after it prevents a match. Hagos looks in the task text, including the URL or issue ID for ordinary starts, and in text supplied by plugins, including messages in a Slack thread. The [iOS share sheet](local-names-and-phone.md#phone) uses the text you review, so include the product name in a screenshot caption.

Use a folder name or `owner/name` from `hagos repos`. Multiple matches must agree on one known checkout. If they disagree, the name is ambiguous or a matching rule names a missing repo, Hagos asks you to choose. An unattended start stops with an error even if you have a default. With no matching rule the usual picker or default still applies. The rules stay on this machine.

Repos are found under `repos_dirs` (default `~/dev`, `~/src`, `~/code`, `~/projects`, four levels deep), plus any `[repos.<name>] path`. `hagos repos` lists them: how many agents run in each, its worktrees, its autonomy level, and where its config is (`home` for a `[repos.<name>]` section, `local` for `<repo>/hagos.toml` or `.hagos.toml`, `home+local` for both).

## Picking a worktree

Inside a worktree (or any folder in it) you never need the name: `dev`, `review`, `prompt`, `info`, `ship`, `feedback`, `share`, `unshare` and `destroy` use that worktree.

Outside a worktree, leave out the name and these commands (and `go`) open an fzf picker with your worktrees (name, repo, status, description) and a live preview of the agent's screen.

When two repos have a worktree with the same name, write `repo/name` (`myapp/browser-test`). Without it, Hagos takes the one in the repo you are in, and otherwise lets you pick. This is rare, as a worktree from a prompt gets a short unique string on its name. It can happen with `-b`, which keeps the name you give.

## Harness and model

The **harness** is the agent CLI that runs: `claude-code` (default), `codex`, `pi-coding-agent`, `antigravity` or `grok-build`. Set it with `-H` / `--harness` or `harness = "codex"` in the config. Other Herdr agent kinds (`cursor`, `amp`, ...) start too, but without the Hagos skill.

Hagos does not support every harness equally. Some things it reads from a harness's own files (session logs, model lists), which the harness can change in any release. So there are two tiers:

| | Tier 1: `claude-code`, `pi-coding-agent` | Tier 2: `codex`, `antigravity`, `grok-build` | Other Herdr kinds |
|---|---|---|---|
| Start with the prompt, status from Herdr | yes | yes | yes |
| Hagos skill, `--model`, `--effort` | yes | yes | no |
| [Phone Chat](local-names-and-phone.md) from session logs | yes | best effort | no |
| Worktree cost from session logs | yes, tested | best effort for Antigravity and Grok Build | no |
| `last_reply` from session logs | yes, tested | best effort for Antigravity only | no |
| Destroy without the model (`/hagos destroy`, Pi: `/destroy`) | yes | no | no |

Tier 1 is what Hagos promises: tests with sample logs in each format, and `hagos doctor` warns when your newest logs no longer parse (so a harness update that changes them does not just show `$0`). Tier 2 extras such as Chat and worktree costs are best effort. They may stop working when the CLI changes, and doctor warns when it notices. Register a new harness as Tier 2 in [`internal/harness/harness.go`](../internal/harness/harness.go). Headless runs also need support in [`internal/mux/plain.go`](../internal/mux/plain.go) for the first prompt and follow-ups.

**When macOS blocks a harness.** macOS can stop a program from starting until you answer a box on the Mac's screen, for example after a Homebrew update. An agent would then just hang. So before each start and review on a Mac, Hagos runs the harness once with `--version` (and for Codex the helper that runs its commands). If macOS holds it for 20 seconds, nothing is started or changed, and you get the reason, also on the phone: `macOS blocks codex: ...`. Click Open in the box, or use another harness. No box? Then try again: the first start after an update can be slow on a busy Mac. This is for the five harnesses above, not for other Herdr kinds.

`oh-my-pi` and `opencode` were harnesses before; Hagos no longer knows them. `harness = "omp"` (Herdr's kind) still starts oh-my-pi as another Herdr kind, without the skill or `--model`; `harness = "oh-my-pi"` no longer does. opencode reads its first argument as a folder, not a prompt, so pick another harness for it.

The **model** is named apart from the harness, as `provider/model`: `-m anthropic/opus`, `-m openai/gpt-5.2-codex`, `-m google/gemini-4-neon`. So the same model name works in every harness that can run it. `claude-code` runs `anthropic` models, `codex` runs `openai` models, `grok-build` takes `xai` names, and `antigravity` runs `google`, `anthropic` and `openai` models; they get the name without the provider. `pi-coding-agent` runs any provider it is logged in to, so `-H pi-coding-agent -m anthropic/opus` is pi with a Claude model. A name without a provider (`opus`) goes to the harness as it is.

The names from before still work: `-a` / `--agent`, and `claude`, `pi` and `agy` as harness names. In the config, `agent` and `review_agent` are gone: write `harness` and `review_harness`.

### Grok Build

[Install the Grok Build CLI](https://docs.grok.com/build/overview) on the machine that runs the agent. Run `grok login` there and check `grok models`. Run `hagos setup` after signing in to install the Hagos skill. With Herdr, check that `herdr agent start --help` lists `grok`.

```sh
hagos -H grok "Fix the failing checkout test"
hagos -H grok -m xai/grok-5-beta -e high "Fix the failing checkout test"
```

The first command uses Grok's defaults. The second needs [Grok 5 Beta access](https://docs.grok.com/build/agents-window/models/grok-5-beta). Hagos passes `--model grok-5-beta --effort high` to Grok. You can use a bare model ID too. Efforts depend on the model. Grok 5 Beta takes `low`, `medium`, `high` and `max`. Grok 4.6 takes `low`, `medium`, `high` and `xhigh`. The phone and shell completion suggest models from `grok models`. Hagos caches the list for ten minutes and keeps the last list if the command fails.

Use `harness = "grok-build"` for new work or `review_harness = "grok-build"` for reviews. Both accept `"grok"` too. To pick a review model, set `review_args = ["--model", "grok-5-beta"]` with the review harness. For a single review with Grok's defaults, run `hagos review -H grok` in the worktree with no `review_args` set.

The phone's **Chat** tab reads Grok's `updates.jsonl` in `~/.grok/sessions/` (or `$GROK_HOME/sessions/`). It joins streamed text, skips tool calls and thoughts, and follows rewinds. Messages you send while Grok works appear as you typed them when Grok records the display text. [`hagos usage`](loops-and-queue.md#usage) and worktree costs use `usage.json` in the same session directory. Hagos does not use Grok logs for `last_reply`, archived messages or transcript copies.

## List, next, info and prompt

`hagos list` shows one row per running agent (all repos), plus the worktrees of the repo you are in that have no agent (`--all`: of every repo):

- **DESCRIPTION** shows the agent's terminal title, usually a short summary of the conversation. If the title is generic or repeats the worktree's random code (like `ab12`) without it appearing in the original task, Hagos shows the task instead. A [loop](loops-and-queue.md#loops) run shows its PR's title, else what it claimed with `hagos loop claim`, else the first line of its result; an agent title that only repeats the loop's name is not used. The phone app uses the same description.
- **REVIEW**: `needed` (has changes, no review), `reviewing`, `2 findings` / `clean`, `outdated` (code changed after the review), or `-` (nothing to review).
- **COST**: Claude Code, Pi, Antigravity and Grok Build sessions that ran in the worktree (the agent, reviews, subagents), added up from their own logs: Claude Code's in `~/.claude/projects/` and Antigravity's in `~/.gemini/antigravity-cli/brain/` at API list prices, Pi's in `~/.pi/agent/sessions/` from the cost Pi records itself (any provider), and Grok Build’s from the cost it reports for each turn. Plus a total. On a subscription that is what the work would have cost, not what you pay. The primary checkout shows `-` (its logs are your own sessions). Codex sessions are not counted per worktree. Results are cached per log file in `~/.local/state/hagos/cost-cache.json`, so `list` stays fast.
- **PORTS**: every TCP port a process running inside the worktree listens on right now (the web port first), so it also catches servers an agent started on its own.

`-o wide` adds AGENT (Herdr's name for it), SLOT, ASSIGNED (the ports Hagos gave the worktree, in use or not), WORKSPACE and PATH.

`hagos next` focuses the next agent that needs you: waiting for input first, then finished. Run it again for the one after, like an inbox.

`hagos prompt eng-123 "add a test for the empty cart"` sends a prompt to the agent in a worktree: the one that wrote the code, not a reviewer. It refuses while that agent works or waits for your input. With `--wait` it waits until the agent is done and prints its last reply (from the session log, for Claude Code, Pi and Antigravity; else it says the reply is in the agent's tab). Ctrl-C stops waiting; the agent keeps going. `-` as the text reads it from stdin. The prompt goes in the worktree's `.hagos/sent.jsonl`, so the archive does not count it among `your_messages` (plugins send with it). It works for worktrees on other machines like the other commands (`eng-123@vm-1`, `--on`).

`hagos info eng-123` shows a worktree's path, branch, base, issue and agent. `-o json` adds the repo's `[prompts]` and the placeholders they take (`{branch}`, `{url}`, ...), the PR feedback and auto review settings, whether a reviewer runs or its findings wait, and the agent's last reply, for plugins and scripts (see [For programs](automation.md)).

## Ask the agent

Hagos installs a small `hagos` skill for Claude Code (`~/.claude/skills/hagos`), Codex (`~/.codex/skills/hagos`), Pi (`~/.pi/agent/skills/hagos`), Antigravity (`~/.gemini/config/skills/hagos`) and Grok Build (`~/.grok/skills/hagos`), so inside a worktree you can just tell the agent "destroy yourself", "ship it", "review this", "start the dev server" or "share it". It asks you before forcing anything. Other Herdr agent kinds start too, but without the skill.

## PR status in Herdr

`hagos setup` copies `herdr/hagos-pr-status.sh` and `herdr/hagos-destroy.sh` to `~/.config/herdr/`, and [`herdr/config.toml`](../herdr/config.toml) to `~/.local/state/hagos/herdr-config.toml`. Add it to your Herdr config and run `herdr server reload-config`. Then the tab bar shows the focused pane's PR (`✅ https://github.com/…/pull/42`), each workspace in the sidebar gets a `⏳ #42` row while its branch has one, and `prefix+shift+o` opens it in the browser. ✅ is approved, ⏳ waits for review, ❌ has changes requested, 🟣 is merged, 🚫 closed without merging. Once a minute the sidebar checks up to 50 branches per GitHub request. It prefers an open PR and hides closed and merged PRs on the default branch. With multiple remotes, a GitHub CLI override or an older Hagos, the script falls back to `gh pr view` for each affected checkout. The tab bar can also refresh the focused branch on its own.

`prefix+shift+k` destroys the focused pane's worktree: a popup shows what `hagos destroy` will do (or why it refuses) and asks first. Herdr's right-click menus can't get new items, so it is a key; `prefix+?` lists it.

## More agents for one task

There are three ways for one task to get more agents. Pick by what the parts have in common:

| What you have | Use | Who joins the work |
|---|---|---|
| A task with parts that do not need each other, or a side task to start and forget | [a parent agent](#parent-agents): the agent runs `hagos "<the part>"` | the parent, if it needs the result |
| One change that is done, and other repos need the same | [`hagos fanout`](#the-same-change-in-other-repos) | nobody: each repo gets its own PR |
| One goal with a different part in each repo, often in an order | [`hagos workstream`](#workstreams-one-goal-in-more-repos) | the lead: it makes a plan, waits for your go, and hears what happens to each part |

- When you are not sure, start with a normal agent. When it finds out that other repos must change too, `hagos ws "<the goal>" --from <worktree>` makes its work the first piece of a workstream.
- The three share the same base: the new work is a child (label `parent`), and starts no agents of its own. What an agent starts gets no more autonomy than that agent or its workstream has, and `max_children` says how many are open at once. A fanout you run yourself has no such limit.
- For more tries at the same task, not more parts, see [variants](#variants-build-it-a-few-ways-pick-one).

## Parent agents

An agent can split a big task: start a few agents with `hagos "<part of the task>"` from its own worktree, wait for them, and join the work. A start from inside an agent's tab is that agent's child:

- It gets the labels `parent=<the agent's worktree>` and `parent_repo=<its repo>` (the last two folders of the main checkout, like `haplydev/hagos`), as two repos can have a worktree with the same name. `hagos list` shows children under their parent (`└ name`), and `--label parent=<name>` on `list` and `events` gives only them. Add `--label parent_repo=<its repo>` when another repo has a parent with that name.
- `hagos wait --label parent=<name>` waits until none of them works (each is done, waits for an answer, or is gone, and none is queued for a machine), then lists them with branch and PR (`-o json` for the rows of `list -o json`). A child that started less than 2 minutes ago and has not worked yet counts as working: it may still be starting. A machine that does not answer is waited for when it had some of them (in this wait, or in the rows the hub last got from it); for another one it prints a warning and goes on. It gives up after `--timeout` (2h by default); run it again to go on. A child that waits for an answer ends the wait too, so the parent can look. In the parent's own tab it waits only for that agent's children, not for the ones of a parent with the same name in another repo.
- Limits, against an agent that starts without end (guards, not a sandbox):
  - `max_children` (5 by default, 0 for none) children are open at once. A child is open until its PR is merged or closed, or its worktree is gone. More go in [the queue](loops-and-queue.md#queue), which says why they wait, also with `--now`. So a child without a PR keeps its place until you or the parent remove its worktree. `hagos wait` does not wait for a child that has no place, and says so: the parent may be the one that must make it. The parent's limit is the one from its start: its worktree's config or `-c` cannot raise it. Two starts at the same moment both see the same count, so it can be passed by one or two.
  - A child starts no children of its own.
  - A child never gets more autonomy than its parent: its start gets `-c autonomy=<the parent's level>`, and a higher `-c autonomy` of its own is refused.
- `hagos gc` and auto gc keep a parent while it has children: a worktree that is still there (also when its own work is done), or a start in the queue that did not fail. `hagos gc` shows it under KEEP: `PR #337 merged, but 2 of its children still work: a, b`. For children on other machines the hub looks at the last rows it got from them. When the last child is gone, the next auto gc takes the parent. When `hagos gc` by hand removes the last child, the parent stays that time: run it again. Children without `parent_repo` (from an older Hagos) count by the name alone.
- A bare `hagos`, `--help` and `version` in an agent's tab are what they always were.
- Your own starts from the shell tab of a worktree are not children: only the agent's tab counts.

The Hagos skill tells agents when to split: only parts that do not touch the same files, each a task of its own.

## The same change in other repos

When you made a change in one repo that others need too (the same workflow file in four packages), `hagos fanout` does it in the others, from the first one as the example:

```sh
hagos fanout eng-123 --repos 'fetch,forms,acme/json-rpc'
```

- Each repo gets new work with the first worktree's diff as an attached file: "Make the same change in this repo as PR … made in …". Where a repo is different, its agent does what fits there and says so in the PR.
- It also says what the first task was, from its `started` event (kept 30 days): a copy of the worktree's `.hagos/task.json` taken when the watch first saw it, mostly in its agent's first seconds. Its agent can write that file, so it is not trusted: an issue goes as its ID only (`GitHub issue owner/repo#30`), as in a normal start: its title is someone else's text. A prompt you typed goes as background, not as instructions.
- The diff is what is in the worktree now, also what is not committed yet (new files too), so it works while the first one still runs. Hagos' own files in the worktree (the env file, `copy` and `files`) are left out, also when the repo does not ignore them. Once its PR is merged (or the worktree is removed, and the archive has its PR), it is the PR's diff, from `gh pr diff`. Up to 1 MB.
- The new work is the first worktree's children: labels `parent=<name>`, `parent_repo=<its repo>` and `fanout=<name>`. `hagos list` shows them under it, and `hagos wait --label parent=<name>` waits for all of them.
- The starts go in the queue, all at once or none, and the watch service starts them when there is room (`max_agents`, `max_working`, `max_load`), at most [one a minute](loops-and-queue.md#queue), so ten repos do not start ten agents at once. It needs the watch service.
- Each branch is named as the first one's (with your `branch_prefix`).
- Run it again with more repos: the ones that have it already (a worktree, or a start in the queue) are left out.
- Repos are names from `hagos repos`, folders, or `owner/name` of a repo's origin on GitHub. `-n` shows the prompt and the repos, and queues nothing.
- From an agent's tab it fans out that agent's own work only, and at most its `max_children` are open at once: the rest waits in the queue. The skill tells agents to offer it when other repos have the file they changed, not to run it.

## Workstreams: one goal in more repos

When a goal needs work in more repos ("customers can pay with Vipps": the API, the shop, the deploy repo), `hagos workstream` (or `hagos ws`) gives it one agent you talk to, the lead:

```sh
hagos ws "customers can pay with Vipps in shop"
```

```
  [x] shop      named in the goal
  [x] deploy    with shop in "Preview deploys" (Dec 3)
  [ ] admin     not used in "Preview deploys" (Dec 3)
  [ ] ui        shop uses it
```

- **The lead** plans and coordinates, and writes no code. It works in a folder of its own: a worktree of a small git repo Hagos makes in `~/.local/state/hagos/workstreams/`. So `hagos go`, `prompt` and `list` have it like other work. It runs on this machine. `-H`, `-m`, `-e`, `--attach` and `-b <name>` are for the lead. Claude Code gets a rule there that lets it read the repos Hagos knows without asking; it gives no right to write in them, and does not let it open `.env` files and keys (a search over a whole folder can still find what is in them).
- **The plan comes first.** The lead writes `.hagos/plan.md`: what each repo does, in which order, what the parts must agree on, and a line `repos: shop, ui` with the repos it needs. Until you say go, Hagos refuses its starts. Say go to the lead, or run `hagos ws go`. When the lead runs `ws go` itself, Hagos checks in its session log that you wrote to it after the plan (not in Codex, whose prompts Hagos cannot read). It does not judge what you wrote: that is for the lead. A prompt that came through `hagos prompt` does not count, as another agent can send one. Any other answer is a change to the plan. Go adds the repos of the plan's `repos:` line. `--go` at the start lets it begin without asking.
- **A piece** is a normal worktree in one repo, started by the lead with `hagos --repo shop "<the part>"`. It has the labels `workstream=<name>` and `parent=<name>`. Its prompt also has the goal, and asks for a short `.hagos/report.md` for the lead at the end. It ships its own PR, and starts no agents.
- **Limits.** `max_children` pieces are open at once (5 by default; `-c max_children=8` at the start for this one). A piece is open until its PR is merged or closed, or its worktree is gone. More pieces go in the queue, which says why they wait, and `hagos wait` does not wait for those. A piece follows the `autonomy` of its repo, or the workstream's when that is lower (`-c autonomy=pr` at the start).
- **The order.** The lead can let a piece wait for another one:

  ```sh
  hagos --repo shop   --start-after auth-login=merged   "Use the new login"
  hagos --repo shop   --start-after new-button=released "Use the new button in ui"
  hagos --repo deploy --start-after shop-login=deployed "Remove the login in nginx"
  ```

  The work stays in the queue until the other piece is merged, until its PR is in a release (`=released`), or until it is live in `production` (`=deployed`), as the [deploy hook](deploys.md) says. A deploy to another env does not count. Repeat it to wait for more pieces. The piece is named as in `hagos ws show`: its worktree, its number when it is in the queue itself, or its repo when that has one piece only.
  - `hagos queue` and `ws show` say what a piece waits for. `hagos queue start <n>` starts it anyway. `hagos wait` does not wait for it, and says so.
  - When the other PR is closed without a merge, or its worktree goes before the merge, the waiting piece is marked as failed. You and the lead are told why, and can let it wait for another piece instead (`ws after`, below).
  - Hagos refuses what would wait for ever: a piece that is gone without a merge, a repo without an origin on GitHub, `=deployed` for a repo that never had a deploy to production through the hook, or `=released` for a repo with no release Hagos can see.
  - **Released** means that the `latest` version on npm was published from a commit that has the PR (npm's `gitHead`). Hagos runs `npm view` in the repo, so its `.npmrc` counts. When no package of the repo is on npm with a commit, a tag on GitHub that has the PR counts, any tag. In a repo with more packages it is enough that one of them has the PR. Hagos looks every 2 minutes, and a release it saw is not taken back. The repo must be on this machine.
  - A piece with `=released` gets the label `upgrades=<the packages>`. While it is open, [Ripple](plugins.md#ripple) starts no upgrade of them in the same repo.
  - After a rollback, a piece that has not started waits again. When a repo has more than one deployed `app`, it is enough that one of them has the PR.

  With `--merge-after` the work starts now, and only the merge waits. It is for work that can be written before the other part is there:

  ```sh
  hagos --repo deploy --merge-after shop-login=deployed "Remove the login in nginx"
  ```

  - Hagos does not merge the PR before that: not with [`auto_merge`](shipping-and-reviews.md), and not with the Merge button in the phone app, which says why. A merge on GitHub it cannot stop. `ws show` and `hagos ship` say what the PR waits for. After a rollback a PR that has not merged waits again.
  - Such a piece runs on this machine, as only the hub sees how the other pieces are. Hagos refuses it with `--on` another one. When this machine is full or busy, it waits in [the queue](loops-and-queue.md) as other work does, unless the lead gives `--on local` or `--now`.
  - When the other PR is closed without a merge, or its worktree goes before the merge, Hagos never merges this one by itself. `ws show` says so, the lead is told when this one has started, and the phone app shows it when `auto_merge` is on for the PR. The app also shows it, after 15 minutes, when the other piece was dropped from the queue.
  - `--merge-after` is for a new piece only. For one that is there, use `ws after`.

  You or the lead can change the order later:

  ```sh
  hagos ws after shop-checkout new-button=merged auth-login=released
  hagos ws after shop-checkout --now
  ```

  - The first piece then waits for what you name, and not for what it waited for before. In the queue it waits with its start, and when it has started, with its merge. So a piece that was marked as failed, as the other one was closed, waits again. When the lead was not told yet that it failed, it is not told.
  - `--now` takes the wait of the merge away. For a piece in the queue it is `hagos queue start <n>`.
  - Hagos refuses a circle, also over more pieces and with both kinds of wait: `ui` waits for `shop`, which waits for `ui`. It also refuses what would wait for ever, as above, and a piece that starts just now, is merged already, or runs on another machine.
  - A piece in the queue that was started with `--merge-after` too keeps that. Change it when the piece has started.
  - With `=released` the piece gets the `upgrades` label too. The label stays when you change the order again. The agent is not told: write to it with `hagos prompt` when its work changes.
- **Which repos.** Without `--repos` you get a list of all repos on this machine, the likely ones on top with the reason. Type to find one, space ticks, Enter starts. With no ticks the lead's plan says which repos.
  - Ticked: repos the goal names (by name, `owner/name`, a GitHub link or an issue ID), the repo you are in, and the ones that were with them in an earlier workstream, or in one with almost the same goal.
  - Not ticked: a repo you took out the last time, or that got no work before the workstream ended. The newest workstream counts.
  - Agents that started work in other repos the last 180 days count too. A repo they needed only once is on top, but not ticked. The same for repos with the same folder name, when the goal has only that name: the list shows them as `owner/name`, or by path.
  - Repos that use each other are on top too, not ticked: the ones whose npm packages a ticked repo has in a `package.json`, and the apps of a library you name or are in, when they are 5 or fewer. Packages marked `private` do not count. Hagos reads origin's default branch as of the last fetch, or the checkout when the repo has no origin. The watch service does it once an hour, so the list opens at once; without it, the list reads again what is older than a day. Only npm for now, not Go modules or others.
  - A repo that has another name, owner or folder now is found by its first commit. One that is not in `hagos repos` any more is not shown.
  - `--repos shop,deploy` skips the list, and takes repos only another machine has too. `--like <workstream>` takes the repos of another one, also one that ended. `hagos ws forget <workstream>` suggests nothing from it any more, and no new lead is told of it.
  - `--from eng-123` starts from work that runs already, see "Start from work that runs" below.
  - Without a terminal, or from an agent, Hagos takes the ticked ones and prints them, and what it leaves out because more repos have the name. When there are none it stops and asks for `--repos`. `--go` always needs `--repos` or `--like` there.
  - The list is in `fzf`. Without it, or with an old one, you type numbers.
- **What earlier leads learned.** At the end, the lead adds to its notes what the next one should know: the order that worked, how the repos fit together, and what went wrong. A new lead is told of up to 3 earlier workstreams, and reads their plan and notes with `hagos ws show <name>` before it plans. The start prints which ones (`reads`), and `-n` too.
  - They are the newest ones that worked in two of the same repos (or in the one repo, when the new one has only one), or had almost the same goal. The one you give with `--like` comes first. One that has not ended counts too.
  - The lead is told that it can be old, and to check it in the code. The plan and notes of one that ended are in the [archive](#archive).
  - It looks once, at the start. Repos that come on the list later do not count.
- **The repo list.** The lead starts work only in repos on the list. `hagos ws add ui` and `ws rm deploy` change it, and `rm` refuses while the repo has an open piece. In the phone app it is **Change** at Repos on the workstream's page. The lead is told what you change. Before your go it is also asked to change the plan, as go adds the repos of the plan's `repos:` line. You get a notification when the lead adds one.
- **The watch service wakes the lead.** The lead ends its turn when there is nothing to do, and costs nothing while it waits. Hagos writes to it when a piece is done or waits for an answer, could not start, or was removed, when the checks of its PR failed, and when a PR is merged, closed or deployed. What happens close together goes as one message, when nothing new has come for a minute and the lead is idle. A piece that works again, or that a reviewer reads, is told when that is done. What the pieces wrote (their report and last reply) is in a file, `.hagos/news-<time>.md`, marked as information and not orders.
  - When a piece shows a permission or login question, only you can answer it. You get the notification, and the lead is told that it waits for you.
  - Failed checks: Hagos looks at the checks of a piece's PR once a minute, also without [`auto_fix_checks`](shipping-and-reviews.md#failed-pr-checks). Without it, the lead is told once per commit (again when they pass on a rerun and then fail), when all checks have ended, and the piece's agent gets nothing by itself. With it, the agent gets them first, and the lead is told when they still fail, after the last try, when no agent runs there, or when the worktree is on another commit than the PR. When they pass or there is a new commit before the lead can be told, it is not told. The names of the checks are in the file. The watch service on the piece's machine must run, with the piece's workspace open.
  - You hear from the lead only: a piece that is done, has a plan ready, or has failed checks, gives you no notification, also when you wrote to it yourself. While the workstream is paused, has no go yet, or no lead could be started, you get them as for other work (failed checks only with `auto_fix_checks`). "Is stuck", from a machine a [pool](machines.md#pools-machines-made-for-the-queue) made, comes always.
  - A question does not wait for ever. When a piece ends its reply with one, or waits for an answer to its plan, and the lead has not answered 10 minutes after it was told, you get the question. The same when the lead works or waits for you and cannot be told for 10 minutes. You get each one once. Of a piece that stops with no PR and whose reply Hagos cannot read (Codex), you are told that it stopped.
  - After the lead was told 5 times that a piece stopped, with no new commit in between, you are told the next time, not the lead. So two agents do not answer each other for ever.
  - When no lead runs (you closed it, it crashed, the Mac started again) and there is something to tell, the watch service starts a new one in the same folder after 2 minutes, with the `-H`, `-m` and `-e` of the first. It reads the notes and the plan, and then gets what happened. After two starts where no lead came to take the news, you get a notification with the reason and the command that starts one, and Hagos does not try again until a lead got its news or you run `ws resume` after a pause.
  - On a machine that is full (`max_agents`, `max_working`) the new lead waits for room, and you are told after 10 minutes. To have no lead started, pause the workstream.
  - When the plan's usage limit stopped the lead, its news wait until the limit resets, and do not count as told. Claude Code goes on by itself a minute or two after the reset, and the lead gets the news when it is done with that, or 5 minutes after the reset when it did not go on. A piece's question comes to you after 10 minutes, as above. `hagos ws show` says until when the limit is. When you have more usage before that (another account, extra usage), write to the lead yourself: then it goes on, and gets its news. Only for a lead in Claude Code: Hagos does not see the limit of others, and sends them their news as always.
  - When no piece works and nothing has happened for a day, the watch service closes the lead's agent, so it takes no memory and no place in `max_agents`. Its folder, and the shell tab beside it, stay. The next news start a new one as above. The lead stays open while its last reply asks you something or you have not read it (only Herdr tells that), while its tab is the one in front, when it left no notes (`.hagos/workstream.md`), when a usage limit stopped it, and when Hagos cannot read its reply (Codex). Hagos looks once an hour. `hagos ws show` says that it is closed, and has the command that starts it.
  - `hagos ws show` says when the lead was last told something, what it was not told yet, and why.
  - The [autopilot](plugins.md#autopilot) plugin leaves pieces to their lead.
- `hagos ws list` shows each workstream: how many pieces are done, the cost, and what it waits for. `hagos ws show` has the plan, each piece with status and PR, the repos and the lead's own notes (`.hagos/workstream.md`: the order, the decisions, what is next). Both have `-o json`.
- **In the phone app** a workstream is a card over the repos in the list: how many pieces are done and what it waits for, with its agents folded under it. Its page opens with **Chat**: what you and the lead said to each other. The other tab, **Work** (**Plan** before your go), has the plan with a **Go** button, the pieces with status and PR, the repos and the lead's notes, and the lead (tap it for its terminal). The box to write to the lead is under both tabs. When the plan waits for your go, the page opens with the plan. When no lead runs there is no chat, and the page says how to start one. Go is for the plan you see: when the lead has changed it since, Hagos refuses and shows the new one. A plan that waits for your go counts under **Needs you**. **Workstream** under the task box starts a new one: write the goal, and tap the repos on and off. It is the same list as in the terminal, with the same reasons, and it learns from what you take. At least one repo must be on. The lead gets the harness, model and effort you picked last for new work. When the machine is full, the app says so and starts nothing. **Change** at Repos on its page changes them later, with the same chips: what is on the list first, then the likely ones. A repo with an open piece cannot go off the list, and at least one must stay. You pause or end it in the terminal.
- **In the Mac app** the status panel has a card for each workstream, with the plan and **Go**, the lead and the pieces ([Mac app](local-names-and-phone.md#mac-app)).
- **Start from work that runs.** Often an agent in one repo finds out that another repo must change too. `hagos ws "<the goal of the whole>" --from eng-123` makes a workstream with that worktree as its first piece. Its repo is on the list, also when you take the tick away. The lead is told that the work is there and plans the rest around it. The agent goes on, and is told that it is a piece now; when it works just then it is not told, and Hagos says so. It works with `--repos`, `--like` and the list. An agent can do this with its own work only. When the lead cannot start, the work stays as it was.
- `hagos ws adopt eng-123` does the same for a workstream that is there: it takes work that runs already on this machine in the workstream, and its repo on the list. From then it is a piece as the others: it gets the workstream's autonomy when that is lower, and its agent starts no more agents.
- **Run the pieces together** before the first PR merges: `hagos ws dev` starts the dev servers of the open pieces on this machine and prints their addresses. The lead can do it too.
  - **An app that calls another app.** Put the address in `[env]` of the app, as `API_URL = "{ws.api.url:https://api.local}"`. While they run together it is the address of the piece in `api`, else the part after the colon ([placeholders](configuration.md#template-placeholders)). When Node calls an `https://` name of Hagos, it needs [`NODE_EXTRA_CA_CERTS`](local-names-and-phone.md).
  - **An app that uses a library.** Hagos builds and packs the library in its worktree (`pnpm pack`), and installs that in the worktree of the app. `package.json` and the lockfile stay as they were, so it cannot get into a commit. This works with pnpm only. Hagos builds with the package's `build` script, or with `build` in the config of the library's repo.
  - Run `hagos ws dev` again after a change in a library. It packs again and restarts the apps that use it. It prints which commit each package is from, and `hagos ws show` says when the library is at a newer one, or when an address changed (after `hagos share`).
  - `hagos ws dev --stop` stops the dev servers it started, and puts addresses and packages back. `hagos ws end` does it too. When the app's lockfile does not have all of `package.json`, this install updates the lockfile. When a piece is removed, the others get its usual address again. When it is merged and its worktree is still there, that happens at the next `hagos ws dev`. In both cases they keep its packages, as the new version may not be out yet. They get the published ones when you run `hagos ws dev` after the app's lockfile got another version of them, or with `--stop`. Hagos says both.
  - When the agent in the app installs something at the same time, `hagos ws dev` stops with an error and keeps what the agent did, in `package.json` and in the lockfile. Run it again after. Only a change of the lockfile alone (`pnpm dedupe`, a merge from main) can be lost in those seconds, when both write it: look at the lockfile then.
  - There can be one piece per repo. `--pieces shop-invites,api-invites` chooses. A piece on another machine is left out, and Hagos says so.
  - `pnpm install` in the app's worktree puts the published library back, and from pnpm 11 `pnpm run` can do it too. `hagos ws show` says when it happened. Run `hagos ws dev` again.
- `hagos ws pause` stops new pieces, also the queued ones, and the messages to the lead. No new lead starts, and a quiet one is not closed. What runs goes on. `ws resume` goes on, and the lead gets what happened in between as one message.
- `hagos ws end` ends it: the lead's agent stops and its folder goes in the archive. It refuses while pieces are open, and names them. With `--force` they go on by themselves. Before that, `hagos destroy` and `hagos gc` do not take the lead.
- **Private names.** `hagos ship` stops an agent in a public repo when the branch, a commit message, the PR text or a reply has the name of a private repo of the workstream (as a word of its own, also `owner/name`). A repo GitHub does not answer for counts as private. What is on GitHub already is not checked again. You, in a terminal, get a warning only. It is a guard against mistakes, not a wall: the agent can change the file with the names (`.hagos/workstream.json`), and a piece on another machine does not know of repos added after it started.
- With more than one workstream, name it: `ws show <name>`, and `--workstream <name>` for `add`, `rm` and `adopt`. Inside the lead's folder or a piece it is that one.
- To start the lead's agent again yourself, run `hagos --repo workstreams -b <name>`: it starts in the same folder. Add the `-H`, `-m` and `-e` you started the workstream with, else it gets the defaults. The phone app and the Mac app, and `hagos ws show` when Hagos closed the lead or could not start one, show the command with them. It reads the notes and the plan and goes on.

## Variants: build it a few ways, pick one

For design and UX, where there is no right answer and you want to see options, `hagos variants` gives the same task to a few agents and lets you pick between their running apps:

```sh
hagos variants 3 "Make the pricing page more convincing"
```

- Each variant is its own worktree, on branch `<task>-v1`, `-v2` … (with your `branch_prefix`), with labels `variants=<task>` and `variant=<n>`. The starts go in the queue, all at once or none, and the watch service starts them in queue order on this machine when there is room (the page and the pick work here only). It needs the watch service. 2 to 5 variants; `--harness`, `--model` and `--effort` go to each of them, and `-n` shows the first prompt and queues nothing.
- Each prompt adds "this is variant 2 of 3; take another direction than the others". Each agent writes its direction to `.hagos/plan.md` early, and reads the plans of the variants before it first (it waits up to 5 minutes for one that is not there yet), so they do not all do the same.
- They work with `autonomy = local` and `auto_review = false`: they commit, but do not push, open a PR or get reviewed, until you pick one. Work you throw away costs no review.
- When none of them works any more, the watch service starts their dev servers and tells you. The notification opens `https://variants.<repo>.local/<set>` (http without `https = true`): the apps side by side, each with the first line of its plan. On a narrow window you switch between them with 1, 2, 3. `hagos variants open` does the same by hand, also before they are done.
- Pick one with its button, or with `hagos variants pick <set> <n> ["note"]`. Write a note ("header from 1, colours from 3") and it goes to the agent in the one you picked. That worktree gets the repo's `autonomy` and `auto_review` back, and its agent is told it may ship. The others are removed as `destroy --force` does: their work is saved in `refs/hagos/destroyed/`, and their records and transcripts are in the archive (`hagos archive`).
- A note that cannot go out (its agent works, or waits for an answer) stops the pick: nothing is removed. Without a note, the pick goes on, and says the agent did not get word of it.
- `hagos variants` lists the sets and how far each variant is.
- The page is on this Mac only, through the watch service's proxy. A pick needs the page's own origin and a token in the page, so a variant's app in the frame cannot pick. An app that does not allow frames (`X-Frame-Options`, as Rails sends by default) shows nothing in its frame; open it with its "open in a tab" link.
- An agent cannot run it: you ask for variants by hand, as they cost an agent each.

## Destroy

`hagos destroy eng-123` closes the Herdr workspace (which stops the agent), stops processes still running in the worktree (some dev servers, like Caddy, survive their tab closing; the Codex app-server is left alone, as agents in other worktrees use it, even when it was started from this one), runs `teardown`, removes the worktree and deletes the branch. It refuses when there are uncommitted changes or commits that only exist on that branch (commits in a merged PR are fine, also after origin deleted the branch); `--force` destroys anyway, but first saves that work as a commit in `refs/hagos/destroyed/<name>-<time>` in the repo, deleted after 30 days. destroy prints how to get it back (`git branch <branch> <ref>`). `--keep-branch` keeps the branch. It also stops a share.

It also removes a [parent](#parent-agents) whose children are still there. They go on, and destroy (also with `--dry-run`) says which: `2 of its children go on without it: a, b`.

**From inside a worktree** (often by its own agent):

1. It checks for lost work and answers right away.
2. About 8 seconds later, so the agent has time to answer, the watch service removes the worktree. It checks for lost work again. With `--force` it saves that work first, so you can tell the agent to destroy anyway: anything in the worktree can ask, but nothing is lost for good. This also works from Codex's sandbox.
3. Without the watch service, a detached process does the removal instead (log: `~/Library/Logs/hagos-destroy.log`, `hagos logs destroy` shows it).
4. You get a notification when it is done.

**`/hagos destroy` in the agent.** In Claude Code, type `/hagos destroy` in a Hagos worktree (in Pi, `/destroy`): it runs `hagos destroy` there and prints what it says, without asking the model, so it costs no tokens. `--force`, `--keep-branch` and `--dry-run` pass on. It only works in agents Hagos started. Any other `/hagos ...` goes to the Hagos skill and the model. Typed while the agent works, it waits for the turn to end; to destroy at once, use the Herdr key (`prefix+shift+k`, above). Claude Code gets it from the `hagos-destroy` mod (in `claude-plugin/`, installed by `hagos setup`; open sessions get it with `/reload-plugins`). Pi gets it from an extension Hagos puts in `~/.pi/agent/extensions/hagos.ts`. Codex and Antigravity do not get it: Hagos knows no way there to run a command without the model. Tell the agent "destroy yourself", or use the Herdr key.

## Archive

A worktree's `.hagos` folder holds what its agent did: the task and prompts, reviews, the PR text, PR comments and the replies to them. It goes when the worktree goes. So before `destroy`, `gc`, auto gc or the phone removes a worktree, Hagos saves a record of it in `~/.local/state/hagos/archive/<repo>/<name>-<time>/`, for later and for audit:

- `record.json`: name, repo, machine, branch, base and the commit HEAD was at; when it started and was removed, and why (`destroy`, `destroy --force`, `gc: PR #12 merged`, ...); the task and issue; the PR (number, state, URL; asked from `gh`, at most 10 seconds); the commits and diff size; cost; the agent's last reply; `your_messages`; where its session logs are (`sessions`) and Hagos' copies of them (`transcripts`, see below); and the ref a forced destroy saved the work in.
- `files/`: a copy of the `.hagos` folder, with every review and self review: `review.md` and the earlier ones in `reviews/`, `self-review.md` and the earlier ones in `self-reviews/`. `record.json` lists them in `reviews`, and `archive show` prints where they are. Also `learned.md`, where the self review asks the agent to note what it had to find out about the repo. Links, the destroy request, share state, temporary files and files over 5 MB are left out, and at most 25 MB is copied per worktree; the reviews and `learned.md` go first, uploads last. `record.json` lists what was left out.

**Your messages.** What you typed to the agent after its first prompt ("no, use X", "don't touch the migrations") is the best source of rules for the next agents. `your_messages` keeps it (`text`, `at`; a message over 4000 characters is cut, with `truncated: true`; at most 100), read from Claude Code, Pi and Antigravity session logs. For Claude Code this includes what you sent while it worked. Hagos skips Codex and Grok Build logs. Left out: the first prompt (the task), reviewers' sessions (told by their first prompt: the review prompt, or the line that names the reviewer's prompt file), notes the harness adds itself, and every prompt Hagos sent: the task prompt, a reviewer's prompt, the self review and PR text, review findings, PR comments and merge conflicts, `hagos prompt` (so plugins too), and the phone's **Ship it** and **Actions**. Hagos lists those in the worktree's `.hagos/sent.jsonl` (when, from where, and a SHA-256 of the words) before it sends them. What you type in the phone's reply box is not listed, so it counts as yours. A machine with an older Hagos does not list them, so its prompts show up as yours.

The archive keeps each record for good. When it takes too much room, delete folders in it yourself (pictures and logs that agents left in `.hagos` take the most). Only you can read it (mode 700).

**Search.** `hagos archive search "theme picker"` finds the work that mentions it, newest first, each with its PR and the text that matched. All the words must be in one paragraph, in any order; words in quotes stand together. Big and small letters are the same, and part of a word is enough. It looks in the worktree's name, the issue ID, the PR title, your messages, your comments on the diff and your notes from the element picker, the task, the commits, the last reply, and the Markdown files in `files/`: `learned.md`, the PR text and its comments, the reviews, and what else the agent wrote there. Not in the prompts, nor in the task of a loop (it is the same for each run); for the session logs, see `--transcripts` [below](#transcripts). It prints the newest 20; `-o json` gives all.

The Hagos skill tells agents to search it before they change something whose reason they do not know. In a repo it looks only in that repo's work, so text from another repo does not end up in a PR. With `--on vm-1` it is that repo's work on the other machine. `--all` looks in every repo.

`hagos ask "why did we drop the old header?"` reads it too, and answers with links to the PRs (see [Ask](plugins.md#ask)).

### Transcripts

The harnesses delete their own session logs by their own rules (Claude Code after 30 days by default), and a pool machine takes them with it when it is deleted. So Hagos keeps a copy of the session logs listed below, for good, in `~/.local/state/hagos/transcripts/` (mode 700):

| Folder | Copied from |
|---|---|
| `claude/projects/` | `~/.claude/projects` (or `$CLAUDE_CONFIG_DIR/projects`): the `.jsonl` logs, subagents too, and `tool-results/` |
| `codex/sessions/`, `codex/archived_sessions/` | `~/.codex` (or `$CODEX_HOME`) |
| `pi/sessions/` | `~/.pi/agent/sessions` |
| `antigravity/brain/` | `transcript.jsonl` and `transcript_full.jsonl` in `~/.gemini/antigravity-cli/brain` |
| `machines/<name>/` | the same, from your other machines (on the hub) |

Every session in those folders is copied, also the ones Hagos did not start. The watch service copies what is new every 5 minutes. The first time it copies all of it (on one Mac, 2.8 GB in 12 seconds). `destroy` and `gc` copy the worktree's own logs before they archive it, and the record's `transcripts` lists where the copies are. While the watch's first copy runs, they may come a little later. This works for Claude Code, Pi and Antigravity; Codex logs are copied but only phone Chat matches them to a worktree. Nothing there is deleted, not even when the harness deletes its log. A log only grows, so only the new bytes are copied. When the harness rewrote one instead (it got shorter, or its start or end changed), the old copy stays next to it as `<name>.old-<time>.jsonl`.

A hub fetches the copies of each machine it reaches every 10 minutes, over the node API (`GET /v1/transcripts/list` and `/v1/transcripts/file`, to hubs only), into `machines/<name>/`. Before a pool deletes an idle machine, it fetches them once more. When that fails, the delete waits for the next look, 3 times; then the machine goes anyway and you get a notification, as a machine that is never deleted costs money. A machine reached over ssh only, or with an older Hagos, has nothing to fetch; one whose node API failed a moment ago counts as a failed fetch. `machine remove` fetches too (at most 5 minutes) and refuses when that fails, unless `--force`.

**Search in them.** `hagos archive search --transcripts "theme picker"` finds what you and the agents wrote in every session, also in work that still runs and in sessions Hagos did not start. The newest is first, each with its folder, its log and, when the worktree is removed, its name in the archive and its PR:

- It is a word's start that counts, so `pick` finds "picker", but `icker` does not. The rest is as in the [archive search](#archive): all the words in one paragraph, words in quotes together, this repo only (`--all`: every repo, and sessions outside a repo), the newest 20, `-o json` for all.
- Not in it: tool calls and their output, slash commands, Codex' subagents (their logs have the whole conversation again), and what Hagos sent to the agent. `grep -rliF "theme picker" "$(hagos transcripts path)"` looks in all of that too.
- What Hagos sent can be your own words: the task you started the work with, text from `hagos prompt`, your comments on the diff and your notes from the element picker. The [archive search](#archive) finds the task, the comments and the notes once the worktree is removed. While the work still runs, and for `hagos prompt`, only the `grep` does.
- Hagos keeps no list of what it sent to an agent in the main checkout (`--here`, or an action in the phone app), so there a short prompt from Hagos counts as yours. The same goes for the logs a hub has from your machines. Of those, a session outside a worktree is only found with `--all`.
- Text that is in more sessions is told once, in the newest.
- It is for you. An agent Hagos started gets an error, as the logs can have keys and text from other repos in them.
- It uses an index, `~/.local/state/hagos/transcripts.db` (mode 600, 26 MB for 9 GB of logs on one Mac). The watch service keeps it up to date, and a search reads what is new first. The first time takes about half a minute. You can delete the file: it is built again. A log you delete goes out of it too.

```sh
hagos transcripts              # how many logs and how big, per machine and harness (-o json)
hagos transcripts sync         # copy what is new now, without waiting for the watch service
hagos transcripts path         # the folder
```

```sh
hagos archive                  # this repo's removed worktrees, newest first (--all: every repo)
hagos archive show eng-123     # one of them: task, PR, commits, last reply, your messages, reviews, files (by name, branch or folder; this repo's first)
hagos archive search --transcripts picker  # what you and the agents wrote in every session
hagos archive search picker    # the work that mentions it (this repo's; -r shop: another repo's, --all: every repo, --on vm-1: on another machine)
hagos archive --on vm-1        # this repo's on another machine (each machine keeps its own)
hagos archive show eng-1@vm-1  # one from another machine
```

To go on from one of them, start new work with [`--follow-up`](#follow-up-on-finished-work).

Each machine keeps the archive of the worktrees it removed.

The archive is written once the agent has stopped and before teardown. When it fails (a full disk), the worktree is still removed and you get a warning: the work itself is safe, as destroy and gc check for lost work first. When the removal fails, the record goes too, so the next destroy or gc writes it again.
