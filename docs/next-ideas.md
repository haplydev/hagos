# Ideas: what Hagos should do next

[compare.md](compare.md) says what others have. This says what we should build, from how Hagos is used. Written 2026-12-14.

## What the numbers say (2026-11-30 to 2026-12-14)

From the events in `~/.local/state/hagos/state.db`:

- 511 worktrees started, 398 PRs merged, 8 closed without merge. With `auto_merge`, almost nothing is stopped by a person.
- 232 starts were prompts you typed. 32 of them end with a question mark ("Does our homebrew install add both the cli and the mac app?", "do I need @types/cookie-parser in the lockfile?").
- The same long prompt ("Do a thorough review of this component library") started 7 times in two days, not as a loop. Four prompts in a row did the same change in four packages ("Move @devmoods/fetch from its own Release and Publish workflows to the reusable workflows").
- Much of the work is how things look: themes, shadows, spacing, a menu, a filter panel, four website designs to choose from. Some of it fixes what an agent did before: "The sidebar is no longer theme aware ... fix this regression and say when it was introduced", "The thing we did with the menu does not look that good".

So: the work runs by itself, and is merged without anyone looking. What we do not know is if it holds. And a lot of your own time goes to looking at the app and saying what is wrong with it.

Hagos' edge over the others is work that runs without you, and one running app per worktree. The ideas build on those two.

## 1. Did the work hold? Track what each PR broke

Today a PR is "done" when it merges. We never learn that it broke the sidebar three days later. Nobody else measures this either: all five tools stop at the merge.

**How it works for you.** When an agent fixes a bug, it finds the PR that caused it (git log, blame or bisect, which it already does when you ask "say when it was introduced") and writes it in the PR text, like `Caused by #241`. The skill tells it to do this for every fix. Hagos reads the line when the fix merges and joins the two: PR #241 came from loop `ui/pick-random-issue`, with Codex, under `autonomy = "automerge"`, and needed a fix four days later.

Then the digest and a new `hagos stats` can say things like:

```
devmoods/ui, last 30 days
  ui/pick-random-issue   17 merged   3 fixed later   (18%)
  your own prompts       41 merged   2 fixed later   (5%)
  ux loop                 6 merged   2 fixed later   (33%)  ← maybe draft only?
```

**What it gives.** Autonomy becomes a choice from data, not a feeling. A loop whose work often needs fixing can drop to `draft` (first as a suggestion in the digest; later by itself, if it works). The lessons plugin gets the cause and the fix side by side, which is the best kind of lesson: "you changed X, and it broke Y because Z". And you can say with numbers what the night loops are worth.

**Built on:** the events log, the `merged_prs` table, the lessons plugin, `autonomy`, the digest. New: the `Caused by` line in the skill, and joining it on merge.

**Check first:** how often can the agent find the cause? Try it by hand on the last 10 fix PRs. A fix for something that was never right (no PR caused it) says `Caused by: none`.

## 2. Variants: build it three ways, pick in the browser

You asked for "4 new website designs, let me choose the one I like best". One agent made four designs in one app. With Hagos, each worktree runs its own app on its own name, so the choice could be between real apps, side by side.

**How it works for you.**

```sh
hagos variants 3 "Make the pricing page more convincing"
```

Three worktrees start with the same task. Each prompt adds "this is variant 2 of 3; take another direction than the others", and the agents can read each other's plans (`.hagos/plan.md`), so they do not all do the same. When all three are done, Hagos starts their dev servers and opens a page with the three apps next to each other, on the Mac or the phone (`https://variants.myapp.local` or through `hagos share`). You tap the one you like. Or you write "header from 1, colours from 3", and that goes to the agent in the one you picked. The others are destroyed, and their transcripts are kept.

**Why not best-of-N?** Best-of-N (the same task to Claude and Codex, to find the best answer) was parked for the tokens. This is something else: it is for design and UX, where there is no right answer and you want to see options. You ask for it by hand when you want it, like the four designs. It costs three agents for one task, only then.

**Built on:** worktrees with own ports and names, `hagos dev`, parent agents and `hagos wait` (the variants are children), `hagos share`, the phone app.

**Check first:** do the agents take really different directions, or three times the same? Test with three worktrees by hand and the extra line in the prompt, before writing code.

Built in [#276](https://github.com/haplydev/hagos/issues/276): `hagos variants` and the page on `variants.<repo>.local` (see [workflow.md](workflow.md#variants-build-it-a-few-ways-pick-one)). Not yet: the page through `hagos share` and in the phone app.

## 3. Show the change in the app: pick an element and say what is wrong

Already an issue: [#274](https://github.com/haplydev/hagos/issues/274). You click a thing in the worktree's app, write "too close to the title", and the agent gets the element, its styles, a screenshot and your note.

It belongs in this list as it fits the same pattern as 2: Hagos runs the app for each worktree, so it can be the place where you look at the work, not only the place where the code is. 1, 2 and 3 together make the loop "agent changes, you look, you point, it fixes" fast, without a GUI app.

## 4. Questions get answers, not worktrees

32 of 232 prompts were questions. Each got a worktree, a branch, ports and a Herdr workspace, and many end with no commit. The answer is what you wanted.

**How it works for you.** `hagos "do I need @types/express in the lockfile?"` sees a question (ends with `?`, starts with does, is, why, can, should, how) and answers it without a worktree. It reads the repo like the [ask plugin](plugins.md#ask) does: a copy of the default branch, read-only, but with the whole repo. The answer comes back as a notification and in the phone app, with two buttons:

- **Do it**: starts normal work, with the question and the answer as context. "Should we make it clearer in the copy that the agents know the CLIs?" → "Yes, the hero says X" → **Do it**.
- **Ask more**: a follow-up in the same answer thread.

`hagos -b` or a prompt that is clearly a task still makes a worktree. `--ask` and `--work` choose by hand.

**What it gives.** Fewer worktrees that only answer, and no PR from an agent that read "is this still needed?" as "remove it".

**Built on:** the ask plugin's read-only copies, the phone app's pages and actions, drafts (an answer you want to act on later can become a draft).

**Check first:** some questions need to run things ("I fail to run the tests locally, why?"). Those need a worktree. Let the answering agent say "I need to run this; start work?" and use the **Do it** button.

Built in [#277](https://github.com/haplydev/hagos/issues/277) (see [workflow.md](workflow.md#questions)). Questions that start with can, should, why or how start work, as they most often ask for it. Not yet: a notification when the answer is done, and an answer as a draft.

## 5. The same change in many repos, from one example

Four times you typed "Move @devmoods/X from its own Release and Publish workflows to the reusable workflows", one per package. Each agent found its own way.

**How it works for you.** When the first one is merged (or while it runs), you say:

```sh
hagos fanout eng-123 --repos 'devmoods/fetch,devmoods/forms,devmoods/json-rpc'
```

Each repo gets a worktree with the same task, and the first PR's diff as the example: "Do what this PR did, in this repo. Where this repo is different, say so in the PR." They are children of the first worktree, so `hagos list` shows them together and `hagos wait` waits for all of them. The digest says "fanout of #88: 3 merged, 1 waits for you".

Later the agent can offer it: when it sees in `hagos repos` that other repos have the same file it just changed (`.github/workflows/release.yml`), it ends with "4 other repos have the same file; `hagos fanout` to do them too?".

**Different from ripple and multi-repo tasks.** Ripple carries a library's new version to the apps that use it. A multi-repo task (in compare.md) is one change that must land together. A fanout is the same change, landing in each repo on its own.

**Built on:** parent agents, `hagos repos`, `--repo`, the queue (ten repos do not start ten agents at once).

Built in [#278](https://github.com/haplydev/hagos/issues/278): `hagos fanout` and the skill's offer (see [workflow.md](workflow.md#the-same-change-in-other-repos)). Not yet: the digest line.

## 6. A prompt you type again becomes a loop

You started the component library review 7 times in two days. That is a loop that does not know it is one.

**How it works for you.** When you start the same prompt (or almost the same) in the same repo for the third time, the notification says "You started this 3 times this week. Make it a loop?". Tap it, and Hagos asks how often (every day, every week, after each merge), and runs `hagos loop add` with a template made from the prompt, as `loop add` already does from an answer. The loop then gets what loops have and hand prompts do not: `check` to skip runs with nothing to do, `backoff`, and the budget plugin's pause near the limits.

**Built on:** the events log (the prompt text is there), loop templates, notifications. Small: a few hours.

Built in [#279](https://github.com/haplydev/hagos/issues/279): the notification, `hagos loop suggest` and how often in the phone's New loop (see [loops-and-queue.md](loops-and-queue.md#a-prompt-you-type-again-becomes-a-loop)). Not yet: a tap on the Mac notification that asks how often (it names the command).

## Not on the list

- **A GUI app.** The others will win that race, and the phone app and `.local` names give us the views we need.
- **Teams and live sharing.** One fleet per person stays the plan.
- **Copying the rest of compare.md** without a reason from our own use. Go on after a usage limit, `hagos mcp` and sleeping pool machines are good, but smaller: they make what we have cheaper, not better.
