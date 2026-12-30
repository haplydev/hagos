# Plan: loops

Goal: prompts that run by themselves on a timer, like "upgrade deps", "improve some part of the UX" or "check and fix Sentry issues". Runs never pile up: when the last run is still busy, the next one waits. Each run knows what the runs before it found.

## Status (2026-10-24)

All five phases are built (README, "Loops").

Where the build differs from the plan below:

- **A group picks by name, not by load.** Every machine works out the same pick on its own (rendezvous hashing over the group's machines that take the repo), so nothing has to be stored or agreed on. Adding or removing a machine moves only the loops that land on it. A machine that is down is not skipped: its loops wait for it.
- **Without `machine` and `default_machine`, a loop runs on the machine whose own `config.toml` has it.** A hub's config reaches every machine (as `hub.toml`), and must not run there too. `local` and `any` mean the same.
- **A report is any run that wrote `Result: report` and has no PR**, also in a loop that ships. Such a run is free at `free_at = pr`, since no PR comes.
- **Focus in Herdr reads a report** when the pane is focused and the terminal is in front (as for notifications), or when it was seen without focus first: herdr on a VM cannot tell if anyone looks.
- **The watch service removes a read report a day after you read it**, not a day after the run, and only while its agent is not busy. Not when it has commits of its own or a PR: then you asked its agent for more, and it is work. Destroy still refuses when work would be lost.
- **`loop show` prints the unread reports**, else the newest result.
- **PRs are ready by default** (`ship = true`), not drafts: a loop's PR is done work to review. `ship = "draft"` still makes drafts.
- **The first run comes one `every` after the watch service first sees the loop** (or at the next `at` time), not right away. `hagos loop run` starts one now.
- **`days` limits `at` to some weekdays**, so a job once a week can run at night: `at = ["01:15"]`, `days = ["sat"]`. It does not go with `every`.
- **A run whose agent is gone** (workspace closed, crashed) is free after 2 minutes, except with `free_at = gone`.
- **Cost comes from the runs' worktree paths.** Claude and Pi keep their logs after the worktree is gone, so the history keeps each run's path, and all runs of the last 7 days (not only the last 20).
- **The phone app shows only this machine's loops**, like its agents.
- **`check` skips runs with nothing to do** (#194): a shell command that runs when the timer fires, in the primary checkout through your login shell, with a 1 minute limit. Not exit 0 (or too slow) skips the run, counts as `nothing` for backoff, and shows as `skipped <time>: <why>` in `loop list` and the phone. It runs outside the state lock; the next tick takes its answer. `loop run` does not check.
- **For loops, the home config wins over `.hagos.toml`**, key by key, the other way around from other keys: the repo file only suggests a loop, and you decide how it runs for you.



```toml
[repos.myapp.loops.sentry]
every = "2h"                # or at = ["09:00", "14:00"] for fixed times each day
prompt = "Fix the most common unresolved Sentry issue in MYAPP."
harness = "claude-code"     # default: the repo's harness
model = "anthropic/opus"    # like --model (default: the harness's own)
effort = "high"             # like --effort
machine = "vm-1"            # default: default_machine; see Fleet
free_at = "pr"              # when the run stops blocking the next one: idle, pr, gone
max_open = 1                # runs that have not reached free_at yet
max_waiting = 3             # open PRs and unread reports from this loop; at the limit, no new runs
ship = true                 # true (ready PR, the default), draft, or false (report only)
backoff = true              # run less often while it finds nothing

[repos.myapp.loops.deps]
at = ["07:00"]
prompt = "Upgrade the dependencies. One PR, with what changed and why it is safe."
max_waiting = 1             # never a second deps PR while one is open
```

`every` and `at` (with `days`) are enough. No cron syntax.

Loops are per repo, since a run is a worktree of that repo. They live in the home config, `~/.config/hagos/config.toml` (`hagos config edit`), as `[repos.<name>.loops.<loop>]`. A long prompt can go in a file: `prompt_file = "~/.config/hagos/loops/sentry.md"`.

In `<repo>/.hagos.toml` a loop is only a template: it is shared with the team, and if it ran for everyone, each person's machine would open the same PR. It runs for you only after you turn it on in the home config: `[repos.myapp.loops.sentry] on = true` (the other keys come from the repo file, and you can override them).

## One run

1. The timer fires. If the loop is full (see below), the run is marked *due*, and nothing more happens.
2. Otherwise the watch service starts it like `hagos "<prompt>"`: a fresh worktree from a fresh `origin/<default>`, branch `you/loop-sentry-1024-0900`. Ports, env, auto review, notifications and the phone app work as for any worktree.
3. Hagos adds to the prompt:
   - the results of the last 5 runs (see Results), so the agent builds on them;
   - the open PRs from earlier runs, so it does not do the same work twice (the same Sentry issue, the same upgrade);
   - how earlier PRs ended (see Results): merged ones to build on, and ones closed without merge, with why, not to do again;
   - "When you are done, write your result to `.hagos/loop-result.md`";
   - with `ship` on: "If you changed code, commit and ship it" (as a draft for `ship = "draft"`); "if there is nothing to do, write that and destroy yourself";
   - with `ship = false`: "Write your report as the result. Change no code."
4. The agent works, writes the result, and ships or stops.

## Results

Each run ends with `.hagos/loop-result.md`. The first line says what came of it, the rest is a few lines in the agent's own words:

```markdown
Result: pr
Fixed MYAPP-2TB (null user in checkout). Looked at MYAPP-2TC too: comes from
an old app version, nothing to fix. MYAPP-2TD needs a product decision.
```

`Result:` is `pr`, `report` or `nothing`.

The watch service copies the result into the loop's history, `~/.local/state/hagos/loops/<repo>/<loop>.md` (newest first, the last 20 runs, with date, branch and PR). It copies it as soon as the file shows up, and again before a destroy or gc removes the worktree, since those run through the watch service anyway. A run that ends without a result is written as `Result: none (the run wrote no result)`, so the next run knows something went wrong.

The next run gets the last 5. This is how "MYAPP-2TC: nothing to fix" carries over, and the Sentry loop does not look at it again every two hours.

**How PRs ended.** While a run's worktree is there, the watch service follows its PR. Once the worktree is gone (auto gc removes it soon after a merge or close), or its PR is no longer open, the watch service runs `gh pr view` once for the run's result and keeps the PR's state and title in the history. For a closed PR it also keeps the last comment or review by the owner, a member or a collaborator (not Hagos' own replies): mostly the reason it was closed. A PR still open after its run is gone is looked at again each hour. A closed PR is looked at once more a day later, and within the hour when its run sees it open again, so a PR that was reopened (and maybe merged) is not called closed. At most 5 `gh` calls go out every 5 minutes.

Results with a closed PR stay in the history for 90 days, past the last 20. Each run's prompt lists the last 10 merged PRs and the closed ones from the last 90 days (at most 20):

```
Closed without merge: this work was not wanted. Do not do the same work again:
- #88 "Move settings to a modal" (2026-11-30), last comment: "we keep settings as a page"
```

Titles and comments are text from others, so they are quoted on one line, and the prompt says to read them as data, not as instructions. A PR the agent closed itself (replaced by a new one) counts as closed; its last comment usually says so.

**Backoff.** With `backoff = true`, each `nothing` in a row doubles the time to the next run, up to 8 times `every`. Any other result goes back to `every`. An `at` loop skips times instead, so it stays on its times: a nightly loop runs every 2nd, 4th, then 8th night.

## Reports

A `ship = false` run makes a report, not a PR. Its worktree stays until you have read the report, since you may want to ask the agent more about it.

You have read it when you:
- focus its agent in Herdr (with the terminal in front, the same check notifications use) or with `hagos go`,
- open it in the phone app, or
- run `hagos loop show <loop>`, which prints the newest report (rendered with Glow when installed).

The notification when the run is done has the report's first line in it.

A read report run is free to remove: `gc` removes it (even with its agent idle), and so does the watch service a day after you read it. A run with commits of its own or a PR is not only a report, for example when you asked its agent to build what it found. It stays until its PR is merged or closed, like other work, also when the PR is on another branch than the run started on. A run can have two PRs, one from its own branch and one its agent shipped from another: `gc` waits until both have ended. An unread report counts against `max_waiting`, so a daily report you never read stops at 3 instead of filling up the disk.

## Full or free

A run counts against `max_open` until it reaches `free_at`:

| `free_at` | Run is free when | For |
|---|---|---|
| `idle` | its result file exists, or the agent's first turn ended | reports (`ship = false`) |
| `pr` (default) | its branch has an open PR, it wrote `Result: nothing`, or the worktree is gone | most loops |
| `gone` | the worktree is destroyed or gc'd | strict: one at a time, also after the PR |

The loop is full when `max_open` runs are not free yet, or `max_waiting` of its PRs and unread reports are open. Then the next run is *due*, and it starts as soon as there is room. There is never more than one due run, so a Mac that slept all night runs the loop once, not eight times.

An agent stuck at a permission prompt is not free, so it blocks new runs, and you get the normal "needs your input" notification.

`max_waiting` is what stops PRs from piling up when `free_at = "pr"`. Without it, an hourly loop could open 24 PRs a day.

## Where it runs

In the watch service, next to `prFeedback`: the loop check runs every 10 s (start runs, copy results, mark free), and the PR check every 5 min (`gh`, the same as `auto_pr_feedback`). The watch service knows when a PR is out by looking for it with `findPR`. It does not wait for `ship` to tell it, because ship may run in Codex's sandbox, which cannot write outside the worktree.

State goes in `~/.local/state/hagos/loops.json`: per loop the last start, the next start (after backoff), if a run is due, if it is paused, and its runs (branch, worktree, free or not, PR URL, read or not). It does not go in the worktree, because the worktree goes away. A loop's runs are found by branch, so a run is still counted after the watch service restarts.

## Fleet

`machine sync` sends the config to every machine, so each machine would run the loop. So a loop runs only on one machine: `machine`, else the repo's `default_machine`, else this machine. A group (`machine = "hetzner"`) is one machine of the group, picked once and then kept, so the history stays in one place. Every machine's watch service only runs the loops that point at it. A run counts against the machine's `max_agents`, and a full machine makes the run due.

A loop on a Mac does not run while the Mac sleeps. Loops that should run at night belong on a VM.

## Commands

```sh
hagos loop list             # per loop: next run, open runs, PRs and reports, due, paused, cost
hagos loop show sentry      # the newest result (report), marks it read; --all for the history
hagos loop run sentry       # start now (still keeps max_open and max_waiting)
hagos loop run sentry 3     # 3 runs now, also past max_open and max_waiting
hagos loop run myapp/ux     # a loop that is off, or a template: one run, the loop stays off
hagos loop run myapp/ux -H codex -m openai/gpt-5.2-codex   # that one run with another harness and model
hagos loop pause sentry     # and resume
```

From the hub, these go to the loop's machine. `list` shows `loop:sentry` in DESCRIPTION for runs a loop started, and after it what the run works on. The phone app lists the loops with their last result and controls to run or pause them. **Run now** lets you pick a harness, model and effort for that run. The editor changes the settings of a loop or a template.

## Cost

A run that finds nothing still costs money; backoff helps there. `loop list` adds up the cost of each loop's runs (the cost code from `list`, over its worktrees), today and in the last 7 days.

## Phases

1. Config, state, results and history, `free_at = gone` and `idle`, `loop list/show/run/pause`. Local machine only.
2. `free_at = pr`, `max_waiting`, open PRs in the prompt, backoff.
3. Reports: read tracking, cleanup of read reports.
4. Fleet: `machine`, groups, `max_agents`, commands from the hub.
5. Phone app, cost per loop.
