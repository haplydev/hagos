# Queue, drafts, loops, watch and usage

Limiting concurrency with the queue, keeping ideas for later as drafts, running scheduled loops, running the background watch service, and tracking token usage and plan limits.

## Queue

Start as many ideas as you like; the machine only runs a few at a time. Give it a limit:

```toml
[machines.local]     # this machine (or [machines.<its short host name>])
max_working = 3      # agents working at the same time; idle and done agents leave room
max_agents = 10      # agents in all, also idle ones
max_load = 2         # load per CPU; 2 is the default, 0 turns it off
```

`max_agents` and `max_working` are upper limits. Hagos also looks at how busy the machine is now: while its load (the 1-minute average, as `uptime` shows it) is over `max_load` times the number of CPUs, no new work starts, however few agents there are. With 8 CPUs and the default, that is a load over 16. This also goes for a machine with no limits set.

When the machine is full or busy, new work goes in a queue instead of starting:

```sh
$ hagos "add dark mode"
No room for new work:
  my-mac (7 agents, 3/3 working, load 2.1) is full
Queued as #4 (3 ahead of it). The watch service starts it when there is room.
```

The watch service tries queued work in order, including work from the phone app. If one task has to wait, another can start on a machine that has room. After a start, the watch service waits a minute before the next one, so the new agent counts as working and its load shows. Only a machine without `max_agents` and `max_working` and with `max_load = 0` starts all of them at once. You get a notification when work starts. When a busy machine is why work waits, `hagos queue` and the phone app say so on each item:

```
waits: my-mac is busy: its load is over max_load (2 per CPU, 8 CPUs)
```

- `hagos queue` lists the number, status, wait time, repo and task. For Lessons and Smoke runs, the phone app and `hagos queue` show the plugin's title in place of its internal link. `hagos list` says how many wait.
- `hagos queue start 4` starts #4 now, in your terminal, also when the machine is full or busy. `--now` does the same when you start work: `hagos --now "add dark mode"`.
- `hagos queue rm 4` drops it (`rm --all`: all of them).
- Work that cannot start (its repo is gone, prepare failed) stays in the queue as `failed`, with why, so no idea is lost. `queue start` tries it again. When the machines that may take it do not answer (asleep, offline), or the config does not load, it keeps waiting, and `hagos queue` says why.

**On the phone**, the home page shows **Queue** when there’s work in it. Each row shows the task, repo, queue number, status, age, any machine you chose and why the work waits or failed. Tap **⋯** on a waiting or failed item. Reordering the queue won’t interrupt a prompt edit or removal.

- **Move to front** puts a waiting task first in line. **Move up** and **Move down** move it past one other waiting task. Queue numbers stay the same. The watch service still checks for room and respects dependencies. To start immediately, use `hagos queue start <n>` in a terminal.
- **Edit prompt** changes the text of a waiting plain prompt and keeps its options and attachments. You can save even if another piece starts or stops waiting for this one. Links, issue references and generated tasks such as loop runs, plugin runs, variants and fanouts have no prompt editor. The task can start while you edit. If it starts or another edit wins, the app keeps your text in the editor and tells you why it couldn’t save.
- **Remove from queue** asks before dropping a waiting or failed item. If the warning about other pieces waiting for this one changes, the app asks you to check the item again. Removing a loop skips its pending runs, including any remaining runs requested by count. Its schedule stays the same. Once an item is starting, the app leaves it alone.

A piece of a [workstream](workflow.md#workstreams-one-goal-in-more-repos) can also wait in the queue for another piece, not for room (`--start-after`). A piece, and a [child of an agent](workflow.md#parent-agents), waits there too when `max_children` of them are open already.

Naming a machine with `--on vm-1` or `--on local` skips all three limits, also with `--detach`. With [a group, a pool or `--on any`](machines.md#where-work-goes), Hagos still checks for room. A [pool](machines.md#pools-machines-made-for-the-queue) can make a machine for waiting work.

Work that has a worktree on this machine already (`hagos eng-123` again, without `--detach`) opens there also when the machine is busy. When its agent is still there, it opens when the machine is full too. With another `default_machine` (`any`, a group), machines with room go first.

**Loops wait in the same queue.** When a loop run is due, it goes in the queue as `loop <name>` and waits for room on its machine. Its prompt is written when it starts, from the newest results. `queue rm` skips the pending runs (the next scheduled run comes at its time), `queue start` starts it now. `loop list` shows `in the queue`. On a machine without `max_agents` and `max_working` and with `max_load = 0`, runs wait for nothing: they all start together, about 10 seconds after they are due.

The queue lives in Hagos' state database, `~/.local/state/hagos/state.db` (SQLite), on the machine you started the work from, and needs its watch service. Every change to it is one transaction, so the CLI, the watch service and the phone app can change it at the same time. An older Hagos kept it in `queue.json`; the first new Hagos that uses the queue takes that in and keeps the file as `queue.json.imported`.

## Drafts

A draft is an idea you write down to start later: in the shower, in bed, on the way to work. It starts no agent, does not go in the queue, and needs no repo. Write it down, and pick the repo, harness and model when you start it.

```sh
$ hagos draft "the login page should remember the last email"
Saved draft #3. hagos drafts start 3 starts it.
$ pbpaste | hagos draft        # or pipe it in
$ hagos drafts
#  ADDED  REPO  DRAFT
3  1m ago  -    the login page should remember the last email
1  2d ago  -    try sqlite for the cache …
```

- `hagos draft <text>` saves one. It has no repo, also when you are in one; `--repo myapp` gives it one.
- `hagos drafts` lists them, newest first (`-o json` for programs). A draft of more than one line shows its first line and `…`; `hagos drafts show 1` prints all of it.
- `hagos drafts start 3` starts it like `hagos --work "<text>"` would (a question too: you start it to work on it), with the options you give: `hagos drafts start 3 --repo myapp -H codex --ship`. Without `--repo` it uses the draft's repo, else Hagos picks one as usual. The draft is gone once the work starts (or goes in the queue). When the start fails, it is put back with its number, so no idea is lost. Two starts of the same draft at once start it once.
- `hagos drafts rm 3` removes it (`rm --all`: all of them).
- On the **phone**, tap **Save draft** to keep the text of a new idea for later. Tap a draft at the top of the list to edit it in New work. The phone saves any text already in the box as a draft first. Tap **Save draft** again to keep your edits with the original draft’s repo, even if another device removed the draft. Or pick the repo and tap **Build**. × removes a draft. The iOS app shows the same page.
- **Mac app:** in the prompter, `⌘S` (or **Draft**) saves the text as a draft and closes it.

Drafts live in Hagos' state database, `~/.local/state/hagos/state.db`, on the machine with the watch service (the hub), so the CLI, the phone and the Mac app see the same ones.

## Loops

A loop is a prompt the watch service runs on a timer, like "upgrade the deps" or "fix the top Sentry issue". Each run is a new worktree, the same as `hagos "<prompt>"`. Put loops in your home config, under the repo:

```toml
[repos.myapp.loops.sentry]
every = "2h"                # or at = ["07:00", "14:00"]
prompt = "Fix the most common unresolved Sentry issue in MYAPP."
backoff = true              # each run in a row that finds nothing doubles the wait (up to 8x); with at, it skips times
check = "gh issue list --label sentry --limit 1 --json number --jq length | grep -qv '^0$'"   # before each run: not exit 0 skips it

[repos.myapp.loops.deps]
at = ["01:15"]
days = ["sat"]                  # once a week; without days: every day
prompt_file = "loops/deps.md"   # relative to ~/.config/hagos
max_waiting = 1                 # never a second deps PR while one is open
```

**A better model for a hard job.** `model` and `effort` are the run's `--model` and `--effort`, and `harness` its `--harness`: `model = "anthropic/fable"` for a security audit, `model = "anthropic/haiku"` for a cheap check. Without them the run uses the repo's harness and its default model.

**Skip runs with nothing to do.** `check` is a shell command that runs when the timer fires, before the run: in the repo's primary checkout (not pulled), through your login shell, so it finds `gh`, on the loop's machine. Exit 0 starts the run. Any other exit, or a check that takes over a minute, skips it: no worktree, no agent, no tokens. A skip counts as `nothing` for `backoff`, and `loop list` and the phone show why, like `skipped 14:05: check failed (exit 1)`, until a check passes. `loop run` does not check: you asked for the run. For example, only when there is a bug issue: `check = "gh issue list --label bug --limit 1 --json number --jq length | grep -qv '^0$'"`. A template and the repo's `hagos.toml` can set it too, like `prepare`.

**Work done by morning.** Use `at`, and `days` for a job once a week. The times are in the time zone of the machine that runs the loop. A Mac that sleeps runs a missed loop when it wakes, so put night loops on a machine that stays awake (`machine = "vm-1"`). A loop that is full at its time (see below) starts as soon as there is room, which can be during the day.

**Templates.** A prompt file can start with the loop's settings, as TOML between `+++` lines. Then one file is a loop for many repos, and the agent only gets the prompt:

```markdown
+++
every = "72h"
max_waiting = 1
backoff = true
+++
Find and make small UX improvements in this product...
```

`hagos loop add ux` in a repo (or `myapp/ux` from anywhere) adds `[repos.myapp.loops.ux]` with `prompt_file = "loops/ux.md"` to your config (`[loops.ux]` in `~/.config/hagos/repos/myapp.toml` when the repo has [a file of its own](configuration.md)), from `~/.config/hagos/loops/ux.md`. A key in the config, or in the repo's `hagos.toml`, wins over the template, so one repo can run it `every = "24h"`, and `every` and `at` replace each other. `hagos loop remove ux` takes it out again. When there is no loop or template called `ux` yet, `loop add` asks what it should do, and Claude writes the template from your answer; you see it before it is written.

**Runs never pile up.** A run is busy until it reaches `free_at`: `pr` (default) when its PR is out or it found nothing, `idle` when its first turn ended, `gone` when its worktree is removed. While `max_open` (default 1) runs are busy, or `max_waiting` (default 3) of the loop's PRs are open, the next run waits. There is never more than one waiting run, so a Mac that slept all night runs the loop once.

**Each run knows what the runs before it found.** It writes its result to `.hagos/loop-result.md` (`Result: pr`, `report` or `nothing`, then a few lines). The watch service keeps the last 20 per loop in `~/.local/state/hagos/loops/`, and the next run gets the last 5, plus the loop's open PRs, so it does not do the same work again. It also gets how earlier PRs ended: the last 10 merged ones (build on them), and the ones closed without merge in the last 90 days, with the last comment from someone with write access (do not do them again). The watch service reads this with `gh pr view` once its run is gone (a closed PR once more a day later, in case it was reopened), and keeps closed PRs in the history for 90 days. By default (`ship = true`) the agent opens a ready PR with `hagos ship` (`ship = "draft"`: a draft); when there is nothing to do it destroys its worktree. `ship = false` makes a report instead: no code, no PR, and `free_at` is `idle`.

```sh
hagos loop list           # schedule, next run, busy runs, open PRs, cost today and in 7 days, last result
hagos loop show sentry    # the last result (--all: every one)
hagos loop run sentry     # run now (when there is room)
hagos loop run sentry 3   # 3 runs at the same time, also when the loop is full
hagos loop pause sentry   # and resume
hagos loop run myapp/ux   # one run of a template (or a loop that is off), without turning it on
hagos loop run myapp/ux -m anthropic/fable   # the same, with another model
```

**What a run is about.** All runs of a loop have the same prompt, so the prompt asks each one to say what it works on as soon as it knows: `hagos loop claim "Issue #12: fix the login"`. `hagos list` and the phone app show that line, then the PR's title when the run has written its PR text. The line is in `.hagos/loop-claim` in the worktree.

**More runs at once.** `loop run sentry 3` starts 3 runs, one after another through the queue (each when the one before has made its worktree, and at most one a minute, unless the machine has no `max_agents` and `max_working` and has `max_load = 0`), without waiting for `max_open` and `max_waiting`. Runs in the same minute get `-2`, `-3` on the branch. Every run has the label `loop=<repo>/<name>` (`task.labels` in `list -o json` and the events), so a program can tell it from your own work, also from a manual `-b loop-x`. Work a plugin's `watch` starts has `plugin=<name>` the same way, and the labels the plugin gives it (`ripple=`). When runs can work at the same time (a count, `max_open` over 1, or one is still busy), `hagos loop claim` also prints what the other runs took before, and the prompt tells each run to pick something else than them. The first claim wins, so two runs do not take the same issue. If one run cannot start, the rest of the count is dropped.

**Try a loop first.** `loop run` on a loop that is not on for the repo, or on a template the repo has no loop for, starts one run now, like `hagos "<prompt>"` with the template's prompt, harness, model and `ship`. `-H`, `-m` and `-e` pick another harness, model and effort for that run; a harness replaces the loop's model and effort too. A one-off run leaves your config alone. It gets no results of earlier runs and leaves none, and its `hagos loop claim` does not know what other runs took. One-off branches have a random suffix so two starts in the same minute get separate worktrees.

A loop in `<repo>/hagos.toml` is shared with the team, so it only runs for you once you turn it on in your home config: `[repos.myapp.loops.sentry]` `on = true`. `hagos loop add sentry` writes that for you, and `hagos loop remove sentry` takes the table out again (it asks first when you set more keys there). The other keys come from the repo file, and the ones you set win. A loop runs on the machine `machine` names, else on the repo's `default_machine`, else on the machine whose own home config (`config.toml` or a repo's own file) has it (loops in the config `machine sync` sends, `hub.toml`, do not run by themselves). For a group it is one of its machines, the same one every time, so the loop's history stays in one place. Each run costs tokens, also when it finds nothing (a `check` skips those): `loop list` adds up what the runs cost, like the COST column of `list`.

**On the phone**, tap **Loops** and find a template under **Templates**. Tap **Run once** and choose any repo. The sheet that opens can pick a harness, model and effort for this run, like new work; by default the run uses the loop's own. The list comes from `~/.config/hagos/loops/*.md`, so even a repo with no loops can use it. If the repo’s loop of that name uses the same file, its settings still apply. If it uses another prompt, **Run once** under **Templates** uses the shared file. Neither changes the schedule. One-off runs stay out of the loop’s history, but `hagos stats` and the digest’s draft PR hints count merged PRs together for the same repo and loop name.

Tap **Prompt** under **Templates** to read the shared prompt. To read the prompt configured for a repo, expand the repo under **By repo** and tap **Prompt** next to the loop. The two can differ even when the names match. You see the prompt before Hagos adds run history and instructions for finishing the run. Opening it leaves reports unread.

**By repo** shows the number of loops next to each repo name. Tap a repo to see its loops, their last results and any harness and model the loops set for themselves. Tap a loop for the full result. You can also pause, resume, edit or remove it.

**Run now** in **Agents** or **By repo** queues a run of an enabled loop with its usual history and limits. The command `hagos loop run` uses the enabled loop’s own settings. On the phone you can keep them or choose a harness, model and effort for just this run. Picking a harness replaces the loop’s model and effort too. If a run is already waiting with different settings, Hagos keeps that request and asks you to try again after it starts.

**Add loop** lets you turn a loop on for a repo or create a template. Plan and what is left: [docs/loops-plan.md](loops-plan.md).

**Edit** changes a loop's settings: how often, harness, model and effort, machine, how a run ends (`ship`, `free_at`), `max_open`, `max_waiting`, `backoff` and `check`. Under **By repo** it writes the loop's table in your home config, the one `loop add` writes (`[repos.<repo>.loops.<name>]` in `config.toml`, or `[loops.<name>]` in the repo's own file), and leaves the rest of the file as it was. An empty field takes your key out, so the loop gets it from the template or the repo's `hagos.toml` again; the field shows that value as Default. A new schedule replaces all of the old one: when `hagos.toml` or the template would still bring in `every`, `at` or `days`, the editor writes them empty (`at = []`). Times of your own with no days run on the days the template or `hagos.toml` sets, and the sheet shows those days picked. When you pick a harness of your own, it also replaces the model and effort the loop would get from elsewhere, as with `-H` for one run: a model or effort you leave empty is written empty (`model = ""`), so a template changed later does not give it one either, and goes again when you pick the loop's old harness. A save that leaves the harness alone leaves the model and effort alone too. A loop of `hagos.toml` that is off gets `on = false` too, so it stays off. A loop that only `hub.toml` has cannot be changed on that machine: a table there would run it there too, so change it on the Mac that runs `machine sync`. A loop's own prompt (`prompt`) can be changed there; a prompt from a template is changed in the template. When the config does not load after a change, or the model does not go with the harness, the file goes back as it was and the phone says why. One change of the home config runs at a time, also with `hagos loop add`, `hagos config init` and `hagos machine` in a terminal. For a loop on another machine, run `hagos machine sync` after.

Under **Templates**, **Edit** changes the settings and the prompt in `~/.config/hagos/loops/<name>.md`, for every repo that uses it. An empty field takes the key out, so the default applies. The template must still have `every` or `at`, and a prompt, and a loop that uses it must not break: when a loop sets its own `days` and the template gets `every`, or its own harness has no model the template names, the file goes back as it was and the phone names that loop. A template no loop uses can be removed there; one in use names the loops to remove first.

### A prompt you type again becomes a loop

When you start the same prompt (or almost the same: small words like "the" and "this" do not count, and 80% of the other words must match) in a repo for the third time in 7 days, the watch service asks: "You started this 3 times this week. Make it a loop?". Only prompts you typed count: not issues, loop runs, a plugin's work, variants, fanouts or work an agent started. It asks once per prompt in 30 days (`~/.local/state/hagos/loop-offers.json`, only for you to read), and only on the machine where the work started. On the phone, a tap opens New loop with the prompt and asks how often. On the Mac, the notification names the command:

```sh
hagos loop suggest              # the prompts you started twice or more in the last 7 days (-o json for scripts)
hagos loop suggest <id> [name]  # make one a loop: asks how often, Claude writes the template, you see it first
```

How often is every day or every week (at the hour of the last start, and on its weekday), or after each merge. After each merge is `every = "1h"` with a `check` that fetches the default branch and passes when it has another commit than at the last look (kept in `.git/hagos-loop-<name>-seen` of the repo). So a run starts within the hour after a merge, merges in the same hour start one run, merges while the Mac slept start one run when it wakes, and an hour with no merge costs nothing. The first look only notes the commit, so turning the loop on starts no run; `loop add` and `loop remove` delete the file. Hagos writes these keys itself, over what Claude wrote. The loop then gets what a prompt you type does not: `check`, `backoff`, and the budget plugin's pause near the limits.

## Watch

`hagos watch` sends a macOS notification when an agent needs your input or finishes a turn. With `terminal-notifier`, clicking it jumps to that agent in Herdr. It stays quiet for the agent you're already looking at. It also serves the [local names](local-names-and-phone.md#local-names), runs auto reviews and handles destroy requests. When a pushed branch gets commits that are not on origin yet, the agent's tab shows it (`claude ⇡2`), so you do not merge the PR without them.

Each of its parts (the local names, auto review, PR comments, loops, digests, plugins, auto gc, pull on merge) runs on its own: one that hangs or fails is logged and runs again later, and notifications and the local names go on. Herdr is asked once every 2 seconds (`herdr api snapshot`, or one call each on an older Herdr). On Ctrl-C or a stop it waits up to 10 seconds for work that runs, then stops its plugins, mDNS names and ssh connections. `--install` adds a LaunchAgent (`dev.hagos.watch`) that runs it now and at every login, `--uninstall` removes it. Log: `~/Library/Logs/hagos-watch.log` (`hagos logs` shows it).

## Usage

`hagos usage` shows the tokens and cost of Claude Code, Codex, Pi, Antigravity and Grok Build on this machine (today, 7 days, 30 days, per day of the last 7 days, and per model), and how much of your plan limits is used. It reads the agents' own session logs, so it counts every session, also the ones Hagos did not start (headless runs, scripts). A reply that a resumed session copies into a new log counts once. `-o wide` shows each day of the last 30 days, `-o json` gives every day, tool and model for scripts. Cost is the API list price: on a subscription it is what the work would have cost, not what you pay. Logs you delete are gone from the count.

Grok Build needs no hook. Hagos reads `usage.json` under `~/.grok/sessions/` or `$GROK_HOME/sessions/`. Each completed turn contributes its model calls, tokens and reported cost. Grok includes subagent usage in the parent’s totals, so Hagos skips separate subagent logs. A fork can inherit turns from its parent. Those turns count once. When only a session total is available, it goes on the day of the last update. A missing or partial price leaves the tokens in the report and only the reported amounts in the totals. Grok's usage files have no subscription limits.

`make install` sets it up for the agent CLIs on your PATH and tells you which it counts (`hagos usage --install` does the same by hand). Codex and Pi need nothing: their logs have the tokens, and Codex's also its plan limits (5 hours, week). Claude Code's logs have no plan limits, but the API sends them as headers on every reply, so Claude Code gets a small proxy on `127.0.0.1:8401` (LaunchAgent `dev.hagos.usage`, log `~/Library/Logs/hagos-usage.log`, `hagos logs usage` shows it) and `ANTHROPIC_BASE_URL` in `~/.claude/settings.json`, so new sessions go through it. It passes every request on to `api.anthropic.com` as it is and saves the limits of each reply. It sees your sign-in token, as it must to pass it on, but never stores or logs it. While it is down, Claude Code cannot reach the API: launchd restarts it, `make install` restarts it at once, and `hagos doctor` checks it. When `ANTHROPIC_BASE_URL` already points somewhere else, it is left alone. Antigravity's logs have no plan limits either, but its `statusLine` receives the live quota buckets (Gemini and 3P, 5 hours and week) as JSON, so Antigravity gets a silent `statusLine` command in `~/.gemini/antigravity-cli/settings.json` with `stack_with_default: true` (leaving the built-in status line as it is, and leaving any existing `statusLine` alone). `hagos usage --uninstall` points Claude Code back at the API, removes the proxy and Antigravity's `statusLine` hook, and keeps them off at the next `make install`.
