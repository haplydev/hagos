# Reviews, PRs and shipping

Second-agent reviews, self reviews, opening and updating pull requests, handling PR comments, merge conflicts and failed checks, autonomy levels, plan gates and cleanup.

## Review

`hagos review eng-123` opens a `review` tab where a second agent reviews the branch: the commits since it left origin's default branch, plus uncommitted changes. It also checks that the change does [what you asked for](#what-you-asked-for). It changes no code. It writes its findings to `<worktree>/.hagos/review.md` (a hidden folder, kept out of git).

The reviewer is Codex when it is installed, as a different model gives a real second opinion. When Codex is your harness or is not installed, it is Claude. Without Claude too, it is your own harness. Set `review_harness` to choose, or `--harness` for one review.

- `--fix` waits for the review, then asks the agent that wrote the code to fix the findings.
- `--send` hands an existing review to that agent.
- `--show` prints the review and lists the earlier ones. In a terminal it is rendered with [Glow](https://github.com/charmbracelet/glow) when that is installed (`GLAMOUR_STYLE=light` for a light terminal).

Before a new review starts, the old one moves to `.hagos/reviews/<date>-<commit>.md`. The new reviewer checks which earlier findings are fixed, and does not repeat those.

### What you asked for

The reviewer's prompt has what the author was asked to do, so the reviewer can find a change that does the wrong thing, or only half of it:

- **The issue**, when the work is for one. The reviewer reads it itself.
- **The task** you started the work with. Without one, the first message you typed to the agent. For a loop, its prompt and what the run claimed (`hagos loop claim`).
- **Your later messages** to the agent (also those you sent while it worked), oldest first, and what was sent with `hagos prompt`. A later message wins over an earlier one ("no, keep the old button"). When they are long, the oldest are left out. What you typed comes from Claude Code, Pi and Antigravity session logs. Hagos skips Codex and Grok Build logs.
- **Your comments on the diff and your notes from the element picker**, the plan (`.hagos/plan.md`), and what a plugin fetched for the task: the prompt names the files.

Left out: your answers when the agent asks you to pick between options, and the phone's **Ship it** and **Actions**.

What is missing, or done in another way than you asked, is a normal finding. When the agent did more than you asked, the reviewer only says so in its verdict. It is told to use its own words and not quote yours, as parts of a review can end up on GitHub. Hagos does not put this text in the PR.

In your own `[prompts] review`, this text goes where you write `{task}` (the issue: `{issue}`). Without `{task}`, the reviewer does not get it.

**Cards in Claude Code.** The `hagos-review` mod (in `claude-plugin/`) shows a review as a card with a `REVIEWER` header, so it does not look like the agent's own text. PR comments and long tasks that Hagos hands over in a file get a card too. `hagos setup` installs the mod for your user. Open sessions get it with `/reload-plugins`.

### Self review

Before `hagos ship` opens a new PR, it asks the agent that wrote the code to read its whole diff again as a strict reviewer. The checklist covers:

- other callers of what changed
- failure paths that leave things half done
- running twice or at once
- edge values
- text from other people
- guesses about other tools
- slow work in loops
- readability: blank lines between functions, tests and distinct steps (the repo's own style rules and formatter go first)
- docs that no longer match
- tests that only cover the happy path

Then the agent goes over the change once more to make it simpler: share code where it makes sense, and remove dead code, leftovers and shortcuts.

The agent fixes what it finds, commits, and writes one line per point into `.hagos/self-review.md`. `ship` waits for that file. The agent also adds what the next agent should know about the repo to `.hagos/learned.md`. Neither file is committed. The archive keeps both.

The self review is done only for a new PR, and only when an agent runs in the worktree. When there are new commits since the last one, `ship` asks again, and the old file moves to `.hagos/self-reviews/<date>.md`.

The same checklist is in the agent's first prompt and in the reviewer's prompt (`{checklist}` in `[prompts] review`). `self_review = false` turns the self review off, and takes the list out of the first prompt. `[prompts] self_review` changes what the agent is asked (`{base}`, `{checklist}`, `{self_review_file}`, `{learned_file}`).

### Auto review

With `auto_review = true` for a repo, the watch service reviews new commits by itself:

1. The agent commits. Its first prompt tells it to do that when a piece of work is done.
2. When the agent has been idle for 30 seconds, a reviewer starts.
3. The findings go straight to the agent. It fixes and commits, and that starts the next round.

A branch gets at most `auto_review_rounds` rounds (default 2). A manual `hagos review` starts the count again. Each review costs tokens.

**The last fixes.** When the last round found something that is not only low, the next commit gets one more, short check. The reviewer gets the findings and the changes since that review. It says only what is still open, and what the fixes broke. The agent writes why it skipped a finding into `.hagos/review-skipped.md`, and the reviewer reads that.

- All is fixed, or skipped for a good reason: the review is clean.
- Something is still open: the agent gets it once more. Nobody checks those fixes, so look at them yourself, or run `hagos review`. You get a notification when the agent has committed them, and `auto_merge` waits for you.
- The check could not start, or wrote nothing: you get a notification, and `auto_merge` waits for you.

The check runs once, and starts over with a manual `hagos review`. `auto_review_fixes = false` turns it off, for example in a repo where a bot reviews each push on GitHub. It has its own prompt, without what you asked for, and `[prompts] review` does not change it.

After that, you get a notification if there are more commits, as they get no review.

When macOS blocks the reviewer ([why](workflow.md#harness-and-model)), you get a notification, and that commit gets no review by itself: click Open in the box on the Mac's screen, then run `hagos review`.

## Comments on the diff

Read what an agent changed, write on the lines, and send all of it at once:

- **In the terminal:** the `diff` tab is [hunk](https://github.com/modem-dev/hunk). Press `c` on a line to write a comment. Then `hagos comments eng-123` sends all of them to the agent as one prompt, and takes them out of the tab. `--show` only prints them. You can also ask the agent to run `hagos comments` itself. Then it gets them as the output.
- **On the phone, an iPad or in the browser:** the [Diff page](local-names-and-phone.md#phone) of an agent.

The comments go into `.hagos/comments/<time>.md` in the worktree, each with the file, the line and its code. The prompt names that file.

hunk does not move a comment along when the file changes under it. So when the file is newer than the comment, the code is left out, and the agent is told that the line number may be wrong.

Like `hagos prompt`, it refuses while the agent works or waits for your answer. The comments are not lost: they stay in the tab, or on the phone.

## Ship

`hagos ship eng-123` pushes the branch and opens a PR against origin's default branch (`--draft` for a draft). `-n` only shows what it would do, with the PR text.

It refuses with uncommitted changes. It also refuses when the branch makes `package.json`, `pnpm-workspace.yaml` or a lockfile (pnpm, npm, yarn, bun) install a package from a path outside the repo (`file:../ui.tgz`), as only your machine has it. What the base branch has already is fine. It warns when there is no review, when the last one is out of date, or when it had findings on this code.

**The PR text.** After the [self review](#self-review), the agent that wrote the code writes the title and body into `.hagos/pr.md`, and `ship` waits for it. When the agent runs `ship` itself ("ship it"), `ship` tells it to write the text first. The layout is from [Matt Pocock's pr skill](https://github.com/mattpocock/skills):

- **Summary:** the smallest picture that makes the change clear, like pseudocode, a file tree, a diagram or a diff.
- **Evidence:** before and after, like the test that now passes.
- **Merge Danger:** one-way or two-way door, and blast radius.
- For a fix, a last line that names the PR that brought the bug: `Caused by #241`, `Caused by: none` when it was never right, or `Caused by: unknown`. `hagos stats` uses it to say which work needed a fix later (see [For programs](automation.md)), and the [Lessons](plugins.md#lessons) plugin learns from the two PRs.

Hagos adds to the text:

- the issue (`Fixes ENG-123`), so Linear and Sentry link it. Their ID goes in the title too.
- for work a plugin started, a link to where it came from (`Started from Slack: <thread link>`). Only when GitHub says the repo is private.
- a line that says an automated review found no issues, or that a check of the fixes found none left, when the last review is clean and up to date.

With `pr_description = "commits"` for a repo, or no agent in the worktree, the text is the list of commits instead. The self review still runs with that setting, but `ship` does not change the text of an open PR. `[prompts] pr` changes what the agent is asked.

**When the PR is open.** `ship` pushes. When the agent changed `.hagos/pr.md` since the last `ship`, the new text goes in the PR's title and body, so the squash commit says what the PR does now. The prompts for review fixes and PR comments ask the agent to update the file when its fixes make the text wrong. `ship` does not replace a title or body that someone edited on GitHub, or that `ship` did not write. It says so, and `--force` replaces it.

**No model attribution.** Commit messages and PR text never say a model or tool wrote them. `ship` takes these lines out before it pushes:

- `Co-Authored-By:` and other `-by:` lines from a tool: its own address (`noreply@anthropic.com`), or only a tool's name and no personal address
- lines that are only "Generated with Claude Code" and the like
- lines with only a link to the agent's session

People stay, also one named Claude or with an anthropic.com address, and so do lines that talk about a tool. `ship` changes only commits that are on no remote yet, so the push needs no force. The files, authors and dates stay the same, and a signed commit is signed again. A commit the agent pushed without `ship` keeps what it says.

**Ship when done.** `hagos --ship ENG-123` (`--ship --draft` for a draft) tells the agent to run `hagos ship` itself when it is done, and again after later fixes. `auto_ship = true` (or `"draft"`) does it for every task of a repo, and `--no-ship` turns it off for one. It is a line in the agent's first prompt, so an agent started without a task (`-b`) does not get it. A later start in the same worktree keeps the flag, unless you give another. Loops have their own `ship` key. After PR comments and merge conflicts the agent always ships, also without any of this.

**Screenshots and videos.** `hagos upload <file>...` puts files where a PR can show them: in GitHub's own store for attachments, where a file you drop in a comment box goes too. Run it in a checkout of the repo. It prints one line per file to paste in the PR: a Markdown image, or the bare link for a video. Those who can see the repo can see the files. Nothing is added to the repo. It takes png, jpg, gif, webp, svg, mp4, mov and webm, and needs write access to the repo. You cannot take a file down again. The agents know the command, so "add before and after screenshots to the PR" works.

## PR comments and merge conflicts

`hagos feedback eng-123` hands what is written on the branch's PR to the agent that wrote the code: unresolved review threads, review summaries and PR comments. It sends only what the agent has not had yet. `--all` sends every unresolved one again, and `--show` only prints them.

Your own comments count too, so you can review on GitHub and the agent picks it up. Bots count as well. To take only some bots, name their logins: `pr_feedback_bots = ["coderabbitai", "copilot-pull-request-reviewer"]`.

The agent fixes what is right, says why for what it skips, commits and runs `hagos ship`. It posts nothing on GitHub itself. It writes its replies into `.hagos/pr-replies.json`, and `ship` posts them after the push, so reviewers only read "fixed" once the fix is on GitHub. Replies go in the review threads, and in one PR comment for the rest.

A review goes first, so the code does not change under the reviewer. `feedback` refuses while a reviewer works or waits for input, and while the findings of an auto review wait for the agent (`hagos review <name> --send` hands them over now). `--show` still works then.

`[prompts] feedback` changes what the agent is told (`{pr_url}`, and `{file}` with the comments).

**Only people who may change the repo.** Anyone can comment on a public repo, and an agent should not take orders from strangers. So a person's comment goes to the agent only when they opened the PR, own the repo, or may push to it. Hagos asks GitHub who may push. When GitHub does not say, as on a repo you cannot push to yourself, the comment is held. One from a deleted account is held too.

Some bots answer anyone who calls them, so a bot's comment is held when it may be an answer to a stranger:

- it is a reply in a thread after a held reply
- it was written or edited after a held comment that calls it: one that names it (`@coderabbitai`), gives a `/command`, or was edited (the edit may have taken the call out)
- it names someone (`@mallory`) who is not trusted on the PR
- it was written before someone who may not push deleted a PR comment
- it was held before (kept in `~/.local/state/hagos/pr-relays/`)

A held bot comment can call other bots in the same way. Other bots' comments get through.

**Never from the GitHub Apps of Hagos.** A comment that the App `hagos-bot` or `hagos-approve` wrote, or edited last, never goes to an agent, whatever `pr_feedback_bots` says. One key works for each of these Apps in every repo that has it, so a stolen key must not reach your agents. A *user* called `hagos-bot` is a person like any other. The App's fixed answers are left out without a word, and the rest is listed for you as held.

`hagos feedback` lists who wrote the held comments and their links, not their text. With `auto_pr_feedback`, the watch notifies you once about each. Read them on GitHub, and tell the agent yourself what is right.

One case still gets through: a stranger tells a bot not to name them, then deletes their review comment before Hagos saw it. GitHub keeps no trace of a deleted review comment. Hagos looks once a minute with `auto_pr_feedback`, else only when you run `hagos feedback`.

**Merge conflicts.** `feedback` also sees when the PR has merge conflicts with its base branch. Then it asks the agent to merge the base in (`git merge origin/main`, no rebase, since the branch is pushed), resolve the conflicts, run the tests, commit and run `hagos ship`. It asks once for each pushed commit. GitHub needs a little time after a push to see conflicts, so they may show only on the next look. `[prompts] conflict` changes what the agent is told (`{pr_url}`, `{base}`).

**By itself.** With `auto_pr_feedback = true` for a repo, the watch service does all this for you. It needs [autonomy](#autonomy) `pr` or higher. Every minute it checks the open PRs of that repo's worktrees, and hands over new comments and merge conflicts when the agent has been idle for 30 seconds. With no agent in the worktree it notifies you once.

It skips PRs another person opened (a review agent on a colleague's branch), as those comments are for the author. An agent that runs `hagos feedback` there is refused too. You can still send them from a terminal, and `--show` lists them.

**A bot's approval wakes nobody.** When all that is new is reviews by bots that approve the PR, the watch does not send them, and auto merge does not wait for the agent to read them. It goes by the review's state on GitHub, not by its words. The watch output says it once for each, with a link, so you can read the note yourself. The agent gets the approval together with the next comment or merge conflict, or when you run `hagos feedback`. A line comment that comes with the approval is sent as before, and so is an approval with text from a person.

On a fleet, update Hagos on every machine before you set `auto_pr_feedback`. A version from before 2026-12 stops at a key it does not know in the synced config.

**When the agent looks.** Also without `auto_pr_feedback`, the Hagos skill tells the agent to run `hagos feedback` each time it comes back to work on a branch with a PR. `ship` to an open PR also says when there are new comments or merge conflicts. It says nothing when only a bot's approval is new. An approval that a push dismissed still counts as a new comment there, unless the watch saw it before the push (it looks only with `auto_pr_feedback`). But an agent that sits idle sees nothing.

**GitHub calls.** The watch service asks about up to 50 branches in one call, and uses each answer for a minute. It asks about comments and checks for each open PR it acts on. When GitHub rate limits it, it waits a minute. `hagos feedback` and `hagos ship` always ask GitHub directly.

## Failed PR checks

Set `auto_fix_checks = true` under `[repos.myapp]` in `config.toml` to send failed checks back to the agent that wrote the code. It is off by default, and works without `auto_pr_feedback`. It needs autonomy `pr` or higher, the watch service and an open worktree workspace. It covers your PRs and bots’ PRs.

Once a minute the watch looks at the latest commit on the open PR. When all checks have ended, also the optional ones, it sends the failed ones to the agent in one prompt, with names and links. Cancelled runs, and runs a rerun has replaced, do not count. Before it sends them:

- a review, its findings, PR comments and merge conflicts go first (with no agent in the worktree, comments and conflicts hold nothing up);
- the agent must have been idle for 30 seconds;
- the worktree must be on the same commit as the PR.

The agent checks that the failures still apply, treats logs as untrusted evidence, fixes the cause, runs tests, commits and runs `hagos ship`.

**Limits.** The agent gets at most one prompt per commit and three per PR. A failed [`merge_command`](#merge-without-required-checks) gets a prompt of its own on a commit, and counts in the three. The count stays when the watch restarts or the worktree is made again, until the PR is closed or merged.

**When it needs you.** The watch notifies you, with a link to the checks, when:

- no agent runs there, or it waits for your input;
- the agent had the failures and the same commit still fails;
- the limit is reached (told once per PR);
- the worktree and the PR are on different commits;
- the prompt could not be sent (the watch tries again).

Another reason gives a new notice, also on the same commit.

**In a [workstream](workflow.md#workstreams-one-goal-in-more-repos)** the lead is told instead of you, except when the agent waits for your input or the prompt could not be sent. The lead is told also when `auto_fix_checks` is off. While the workstream is paused, has no go yet or has ended, or no lead could be started, you are told as for other work (only with `auto_fix_checks`). For a piece on another machine, the watch there still notifies you too.

**Checks GitHub did not start.** When a payment failed or the spending limit is reached, GitHub Actions starts no jobs in the account's private repos, and shows each one as a failed check. No agent can fix that, so Hagos does not count these as failed and sends them to no agent. You get one notification for the account with GitHub's own reason. You get a new one only when it happens again after its jobs have started, or the reason is another. `hagos doctor` shows it too. Hagos looks at this for PRs with `auto_fix_checks` or `auto_merge`, and for pieces of a workstream.

**When GitHub starts jobs again**, Hagos runs the lost checks again by itself, and tells you once when all are done: "GitHub starts jobs for acme again". You fix the payment, and that is all.

- **How it knows.** A new push to a PR it looks at shows it. Without one, it runs one lost run again about once an hour. GitHub bills nothing for a job it does not start. After 24 attempts of the same run it waits 6 hours between them, and after 40 it leaves that run alone while the account is stopped, as GitHub runs a run again at most 50 times. A run where some jobs did start, as on your own machine, is not used for these tries. When there is no other run to try with, Hagos waits for a push.
- **What it runs.** The last commit of the default branch in each repo first, then your open PRs and those of bots. Not merged PRs or older commits. One run at a time, and the next when a job of the one before has started. If the limit is reached again, it stops there, tells you, and goes on later.
- **What it does not run.** Workflows that send something out: with `release`, `publish` or `deploy` in the name of the workflow, its file or a job, or that have run on the default branch but, as far as Hagos sees, never for a PR (it looks at the last 100 pushes, and at 5 other branches or tags in them). Start those yourself. Runs of a tag, a release, a schedule or by hand do not run again either. The notification names what was lost on the default branch's last commit and on your open PRs, and the runs that could not run again (GitHub refuses those older than 30 days). It does not name what was lost on older commits, as a tag on one: look in the Actions tab for those.
- **In which repos.** Those where Hagos saw checks that did not start, with `auto_fix_checks` or `auto_merge` on. In a repo with both off it runs nothing again.

## When a merge breaks main

A PR can be green and still break the default branch: some jobs run only there, or two PRs do not fit together. For a day after a merge, the watch service looks at the checks of the last 30 commits there every 5 minutes. When a check fails that passed before, you get one notification, with the PR that did it:

```
main in acme/myapp is red since #325
e2e fails, first 3 commits ago. To fix it: hagos --repo myapp --follow-up 325 'Fix the checks of main'
```

- **In which repos.** Those with `auto_merge`, `auto_fix_checks` or `auto_fix_main` on (and the `autonomy` they need), where the watch saw a PR of a worktree merge. A repo that is red is looked at until it is green, or until two weeks after you were told when nothing merges there.
- **What counts.** Checks from a push to the default branch, and those of other apps on its commits. Not runs of a tag, a schedule or by hand. Cancelled and skipped checks, and [jobs GitHub did not start](#failed-pr-checks), say nothing. When the check has no result on some commits before the first red one, Hagos cannot tell which PR it was, and says that it is one of them. When it still runs on one of those, Hagos waits for it.
- **How often.** Once for each check, until it has passed on that commit or a newer one. A flaky test is told too: Hagos runs nothing again by itself.
- **On a fleet** only the hub looks. It hears of PRs merged from other machines when a plugin asks for PR events, deploys come in, a workstream runs or a child agent waits in the queue.

Plugins get the event `main_failed`, and `hagos events` shows it.

**Let an agent fix it.** With `auto_fix_main = true` under `[repos.myapp]` in `config.toml`, the watch also starts an agent, as a [follow-up](workflow.md#follow-up-on-finished-work) on the PR when it is only one. It checks that main still fails, finds the cause, and opens a PR with the fix, or with a revert. It is off by default, and needs autonomy `pr` or higher. The work is unattended, as that of a loop (label `main-failed=<commit>`), so [`plan_gate`](#plan-gate) and autopilot treat it so.

There is one agent for a repo until the checks it was started for are green again, and at most one in 24 hours. When it could not start, or another check breaks in that time, you are told and must act yourself. A check that is red for another reason does not stop the next agent. When Hagos has not seen the check pass in the last 30 commits, it starts none.

`auto_merge` does not wait while main is red.

## Auto merge

With `auto_merge = true` for a repo, `ship` marks a PR when it opens it, and the watch service merges it once it is settled:

- no check on the last commit failed or still runs, also the ones that are not required;
- GitHub can merge it: no conflicts, and what its rules ask for is there (reviews, resolved threads). An open review thread stops the merge only when GitHub's rules say so;
- the agent is done, and has had every PR comment (with `auto_pr_feedback`), except when only [a bot's approval](#pr-comments-and-merge-conflicts) is new;
- everything is committed and pushed, and the agent's replies are posted;
- no review runs, is due (`auto_review`) or has findings on this code, and the [check of the last fixes](#auto-review) did not leave something open;
- no [step only you can do](#steps-for-you) must come first, and a piece of a workstream does not wait for [another piece](workflow.md#workstreams-one-goal-in-more-repos) (`--merge-after`).

It looks once a minute, and merges only the commit it checked. The watch service must run, and the worktree's workspace be open.

**Required checks.** The base branch needs required status checks (branch protection or a ruleset). Without them Hagos cannot tell that CI ran, and merges nothing. GitHub's free plan has neither for a private repo. There you can [say yourself what must pass](#merge-without-required-checks).

**What it does not merge.** `ship` does not mark a draft, or a PR it opens while the last review has findings on the same code. It marks only when it opens the PR, so merge these yourself, also when the draft is ready or the findings are fixed later.

**How it merges.** It squashes when the repo allows that, else it rebases; it never makes a merge commit. It does not use GitHub's own auto-merge, which merges as soon as the checks pass, often while a reviewer's comments are on their way.

**While it waits,** the watch output (`hagos watch`) says why, each time the reason changes. When a merge fails, you are told why, once, and the PR stays open. If GitHub refused, Hagos tries again after the next push. If GitHub did not answer, hit a rate limit or a timeout, or said to try again, it tries at the next look.

With `auto_ship` too, the agent opens the PR and Hagos merges it without anyone looking at it, unless branch protection requires an approving review. For trusted npm upgrades, [Ripple](plugins.md#approve-trusted-ripple-upgrades) can supply that review using a GitHub App or a separate account.

**On the phone.** The [phone app](local-names-and-phone.md#phone) shows stalled merges under **Needs you**, for example when someone clicked **Update branch** on GitHub and the worktree must pull the new commits. Running checks and reviews stay quiet. When GitHub blocks a merge for a review, an open review thread or no clear reason, it shows after 15 minutes with the same block on the same commit. A restart of the watch starts the 15 minutes again. The notice goes when work resumes or the PR closes.

### Merge without required checks

Two settings say what a PR must pass before `auto_merge` merges it. With one of them set, the base branch needs no required checks. Rules it does have on GitHub still count.

```toml
[repos.myapp]
auto_merge = true
merge_checks = ["reviewplease"]  # these checks on GitHub must pass
merge_command = "make check"     # and this command, on this machine
```

- **`merge_checks`** are names of checks, as GitHub shows them on the PR. Each must be there on the last commit and be green or neutral. Skipped is not enough. When one is not there, the PR waits, and after 15 minutes it is under **Needs you**.
- **`merge_command`** runs in the PR's worktree, on exactly the PR's commit, when all else is settled. It gets the worktree's ports, `[env]` and mise tools, and goes through your login shell. One runs at a time on a machine, and it waits while the load is over `max_load`. When it fails it runs once more, as a test can be flaky. Both tries together may take 30 minutes. The output is in `.hagos/merge-command.log` in the worktree. A new commit, or a restart of the watch, runs it again. It stops when the agent starts to work.

When the command fails, `auto_fix_checks` sends it to the agent like a failed check. Without that, you are told. For a piece of a [workstream](workflow.md#workstreams-one-goal-in-more-repos) without `auto_fix_checks` only the lead is told, and you get no notification. The phone app still shows it on the agent, under **Needs you**.

With `merge_command`, checks GitHub did not start do not stop the merge, unless they are in `merge_checks` or GitHub's own rules want them. A check that ran and failed always stops it.

Set both in your home config, at the top level or for a repo. `hagos.toml` and `-c` refuse them, as an agent could then choose what its own PR has to pass. The PR can still change what the command does, like a `Makefile`, just as it can change a CI workflow. With only `merge_command`, Hagos does not know which checks GitHub should have, so it does not wait for one that has not shown up yet. The [Merge button](#merge-button) does not use these settings.

## Approve from the phone

When GitHub needs an approving review on your PR, open the agent’s **PR** page. Check the **Diff**, tap **Approve as @hagos-bot** and confirm the repo, PR number, commit and target branch. This works while checks run, including when reviewplease leaves a comment about a new dependency. You decide whether to approve. Hagos never treats the wording of a review as permission.

The button uses the [Bot plugin’s GitHub login](plugins.md#bot) on the hub. The label shows the login you configured. Keep your own account active in `gh` and give the bot write access to the repo. You can approve at any autonomy level when these conditions hold.

- The agent’s PR is open, ready for review, from the same repository and authored by the hub’s active GitHub user. GitHub reports `REVIEW_REQUIRED`.
- The hub’s `[plugins.bot]` is enabled and its `repos` list allows the repo. For an agent on another machine, update both machines and keep a checkout on the hub with the same owner and folder name.
- The bot has not already reviewed this commit. If another approval is needed, check the remaining requirements on GitHub.

The hub checks again before posting a [review for that commit](https://docs.github.com/en/rest/pulls/reviews#create-a-review-for-a-pull-request). A new commit can arrive while GitHub processes the review. Hagos checks the PR again and warns you if it changed or the check failed. Check the review on GitHub before retrying if the connection drops.

**Approval can unblock [auto merge](#auto-merge).** Without auto merge, you can use the [Merge button](#merge-button) when the PR is ready. The separate [Ripple rules](plugins.md#approve-trusted-ripple-upgrades) still govern automatic approval of trusted upgrades.

## Merge button

The PR page of an agent in the [phone app](local-names-and-phone.md#phone) has a merge button, so you do not need GitHub's app to merge. It works without `auto_merge` and at any `autonomy` level: you merge, not Hagos. The button is on only when:

- the checks on the PR's last commit are done and green on GitHub, also the ones that are not required. A commit with no checks does not count as green, and one whose checks GitHub did not start does not either, so then you merge on GitHub;
- GitHub can merge the PR: not a draft, no conflicts, not behind its base branch, and with the reviews its rules ask for;
- no agent in the worktree works or waits for your answer, no review runs or is due (`auto_review`), and no review findings wait to go to the agent;
- the worktree has no uncommitted changes and no commits that are not pushed, and the PR has no commits the worktree lacks;
- the agent's replies to PR comments are posted, and with `auto_pr_feedback` the agent has had every comment, except when only [a bot's approval](#pr-comments-and-merge-conflicts) is new (not on a PR another person opened: the agent does not get those);
- no [step only you can do](#steps-for-you) must come first;
- a piece of a workstream does not wait for [another piece](workflow.md#workstreams-one-goal-in-more-repos) (`--merge-after`). `hagos workstream after <piece> --now` takes that wait away, and `hagos workstream after <piece> <other>=merged` lets it wait for another one.

When it is off, the page lists every reason, with the files or checks it is about and what to do. It looks again every 15 seconds while the page is open. Findings of the last review, last fixes that are not checked, a reviewer who asked for changes and open review threads do not turn the button off when GitHub's rules allow the merge. You see them before you merge.

The button asks first. Then the machine the agent runs on checks everything again and runs `gh pr merge` for exactly the commit you saw, so a push in between stops it. It squashes when the repo allows that, else it rebases, and makes a merge commit only when the repo allows nothing else. With a merge queue, GitHub merges the PR later, and the app says so.

## Steps for you

Some steps only you can do: make a key, change a setting, try it on a real phone, run a workflow after the merge. An agent puts them on a list, which stays when the agent and its worktree are gone. The agent runs this in its worktree:

```sh
hagos todo add "Add STRIPE_KEY to the production secrets" --before-merge
hagos todo add "Run Tag on main" --after-merge
```

The agent must say which of the two it is. While a `--before-merge` step is open, [auto merge](#auto-merge) and the [Merge button](#merge-button) wait. A merge on GitHub Hagos cannot stop.

```sh
$ hagos todo
#4  before the merge  acme/myapp  eng-123  https://github.com/acme/myapp/pull/412  2h ago
    Add STRIPE_KEY to the production secrets

#3  acme/myapp  eng-101  https://github.com/acme/myapp/pull/398  3d ago
    Run Tag on main

hagos todo done <n> ticks one off.
```

- `hagos todo` lists the steps of all repos (`-o json` for programs). `--all` also shows the ones you ticked off in the last 30 days.
- `hagos todo done 4` ticks one off, `hagos todo reopen 4` takes that back. In the [phone app](local-names-and-phone.md#phone) they are under **Needs you**.
- The PR is noted on the step when the agent adds it, or when it ships. Adding the same step twice from a worktree gives one step, with the last choice of before or after.
- You can add steps too, also outside a worktree. There they hold no merge, so you say neither before nor after.
- Each step says **before the merge** or **after the merge** while its worktree is there. When the worktree is removed, its steps stay on the list and hold nothing any more.
- When Hagos cannot read the list, it does not merge, and says so.

Hagos does not check if a step is done: you tick it off. The list is in Hagos' state database, `~/.local/state/hagos/state.db`. Each machine has its own: `hagos todo --on vm-1` shows the one of another machine, and `hagos todo done 4 --on vm-1` ticks off there. The phone app shows the list of the hub. A machine's list goes when the machine goes, so an agent there is told to write the step in its last reply too.

## Autonomy

`autonomy` is the most unattended work may do in a repo: an agent that ships by itself, a loop, a plugin, the watch service. It is a ceiling over the other settings, which still say whether a thing runs. Each level may also do what the levels before it may:

- `local`: the agent works in its worktree, and never pushes, opens a PR or comments on GitHub. `auto_ship` and a loop's `ship` do nothing (a loop run makes a report), autopilot leaves the agent alone, and a fleet machine does not push its work in progress to origin ([Machines](machines.md#work-outlives-the-machine)).
- `draft`: it may push and open draft PRs. `auto_ship = true` opens a draft. The renovate plugin may comment (`release_notes`) and approve (`approve`), both as you. Note: when Renovate automerges its PRs and the branch needs one approving review, that approval is the last gate, so the PR merges without you looking at it. Leave `approve` off if merges must wait for you.
- `pr`: it may open ready PRs, answer PR comments (`auto_pr_feedback`) and fix failed checks, of a PR (`auto_fix_checks`) and of the default branch (`auto_fix_main`). The renovate plugin may start fix agents.
- `automerge` (the default): Hagos may also merge its PRs (`auto_merge`). Ripple can approve trusted upgrades through a GitHub App or a separate account (`approve_as`) when the base branch dismisses stale approvals on push.

**Where to set it.** At the top level for all repos, and in `[repos.<name>]` for one; there it can go up or down. The repo's own `hagos.toml` and `-c` can only lower it: the repo and the agent can write those, and must not give themselves more.

It is a limit for agents that follow Hagos, not a sandbox: an agent with a shell can still call `git push` or `gh` itself.

**`hagos ship`.** When an agent runs it (no terminal, or the agent's own tab), it keeps to the level: under `local` it refuses, under `draft` it opens a draft and only pushes to a draft PR. At any level, an agent pushes only to your own PRs and bots' (Renovate's), never to a PR another person opened, such as one a review agent sits on. You, in a terminal, can still ship past it.

**See the level.** `hagos config` shows it, where it comes from, and the settings it cuts down. `hagos repos` has it in the AUTONOMY column, and `repos -o json` and `info -o json` give it as `autonomy`, for plugins. `hagos doctor` warns about settings that ask for more than the level allows. It also warns when `auto_merge` is on but the default branch has no required checks and you have not set `merge_checks` or `merge_command`.

**On a fleet,** update every machine before you set it. A Hagos too old to know `autonomy` has no limit: the hub gives such a machine no work until `hagos machine sync`, but its own watch service (`auto_pr_feedback`) still runs.

## Plan gate

`plan_gate` makes an agent write its plan before it changes code, so bad work stops early:

- `off` (the default): no plan.
- `unattended`: for work that a loop, a plugin or `auto_fix_main` started (the labels `loop=`, `plugin=` and `main-failed=`).
- `all`: for your own work too, but not `--here` in the main checkout.

The task prompt then ends with: write your plan to `.hagos/plan.md` (what you will change and where, how you will test it, what you are not sure of, and a last line `confidence: N/5`), then stop and wait for a go-ahead.

You answer in the agent's tab or on the phone, or the autopilot plugin judges it (see [Autopilot](plugins.md#autopilot)). The watch notifies "has a plan ready" instead of "is done" when the plan is newer than the last commit and you have not answered it. Hagos sees an answer it sent itself, and one you typed to Claude Code, Pi or Antigravity. What you type in the tab of another harness, like Codex, it does not see.

`info -o json` gives the plan as `plan`:

- `text`: the first 64 KB, with `truncated: true` when it is longer
- `at`: when it was written
- `confidence`: 1 to 5, or 0 when the last line is not `confidence: N/5`
- `ready`: the agent waits for an answer

Set it like `autonomy`: at the top level or in `[repos.<name>]`, where it can go up or down. The repo's own `hagos.toml` and `-c` can only make it stricter, so an agent cannot take the gate off its own work. `hagos config` and `doctor` show it, and `info -o json` gives it as `plan_gate`. On a fleet, a Hagos too old to know `plan_gate` starts its work without a plan.

## Garbage collection

`hagos gc` removes worktrees that are finished:

- the PR was merged or closed;
- the branch is gone on origin;
- there is no agent and no work in it;
- it is a [loop](loops-and-queue.md#loops) report you have read. A report run with commits of its own or a PR counts as other work: it stays until the PR is merged or closed, also when its agent is on another branch by then. A loop run with a PR from its own branch and one shipped from another waits for both.

It keeps a worktree with uncommitted changes or a busy agent, the one you are in, a [parent agent](workflow.md#parent-agents) while its children are still there, and the lead of a [workstream](workflow.md#workstreams-one-goal-in-more-repos) that has not ended.

It shows the list and asks first (`--yes` skips, `-n` only shows). It deletes the branch too, and does not check for commits you have not pushed. Push the ones you want to keep first. Inside a repo it looks at that repo; outside, or with `--all`, at all repos.

**Auto gc.** With `auto_gc = true` (top level for all repos, or for one repo), the watch service runs gc without asking, and notifies you what it removed. A worktree whose PR is merged or closed goes within about a minute, or later when GitHub does not answer. Once an hour it also runs all of gc, for the rest (a branch gone on origin, a worktree with no work).

It keeps more than `gc` does:

- anything `destroy` would refuse (commits that exist nowhere else);
- a worktree with no work until it is a day old, as it may just be starting;
- a worktree whose agent's last reply you have not seen, so with `auto_merge` the work does not go before you have read it. Not for loop runs and work that a plugin or `auto_fix_main` started (`loop=`, `plugin=` or `main-failed=` label): nobody looks at those agents.

**A reply you have not seen.** Look at the agent, in Herdr or on its screen in the [phone app](local-names-and-phone.md#phone), and the worktree goes about a minute later. Only its last reply counts: when the agent answers again, that one is unseen. Hagos keeps what you read on the phone in `~/.local/state/hagos/seen-replies.json`, on the agent's own machine. `gc` by hand removes such a worktree, but says you have not seen the reply.

Only Herdr can tell if you have seen a reply. With another `backend` (`rex` or `plain`) this rule does not apply, and auto gc runs only once an hour.

**Pull on merge.** When a PR from this machine merges, the watch service pulls the branch it merged into (most often `main`) in the repo's main checkout, so that checkout has the work. It is on by default; `pull_on_merge = false` (top level, or for one repo) turns it off.

It only fast-forwards:

- Uncommitted changes stay. When the merge touches the same files, git refuses the pull.
- A branch with commits origin does not have stays as it is.
- When the main checkout is on another branch, the local branch moves all the same. A branch a linked worktree has checked out is left alone.

When the pull fails, the watch log (`hagos logs`) says why. It does not try again until the next merge.

It only pulls while the watch follows PRs. The watch does that, in every repo Hagos knows, while one of these is true:

- a plugin wants PR events (`pr`, `merged`, `closed` or `deployed`, like the [ask](plugins.md#ask) plugin)
- deploys come in
- a [workstream](workflow.md#workstreams-one-goal-in-more-repos) has not ended, or one of its pieces still waits for another one
- a [child of an agent](workflow.md#parent-agents) is in the queue
