# Plan: knowledge across sessions, and a plan gate

Goal: what one agent learns, and what you tell it, reaches the next agents. At once where it matters, and as rules in CLAUDE.md when it keeps coming back. Unattended work shows a plan before it changes code, so bad work stops early.

## Today

- **lessons** keeps review findings and the bots' comments on merged PRs. Once a week an agent per repo adds rules to CLAUDE.md. It only knows mistakes, only from reviewers, and never sees if a rule helped.
- **autopilot** answers "want me to open a PR?" for loop and plugin work, with haiku.
- Work from a loop, inbox or sentry starts coding at once. Nobody sees the approach until the PR.

## The loop

```
 start ──► plan.md ──► gate (autopilot + notes from lessons) ──► work ──► ship ──► removed
             ▲            │ go: "Go on" + the notes that fit           │ self review   │
             │            │ ask: you answer (that is a correction)     │ + learned.md  │
             │                                                                        ▼
        CLAUDE.md ◄── weekly agent (rules, checks, effect) ◄── lessons store ◄── archive:
                                                                                learned.md,
                                                                                your messages,
                                                                                review, PR comments
```

Knowledge goes two ways: fast (the gate hands the notes that fit to the next agent, the same week) and slow (the weekly PR makes the ones that keep coming back into rules or checks).

## 1. Sources (lessons gets more input)

**Your corrections.** What you type to an agent after its first prompt: "no, use X", "don't touch the migrations", and your answers to a plan the gate asked you about. These are the best rules, since they come from you.

- Core: when it archives a worktree, it also saves `your_messages` in the record: the user messages in the session logs after the first prompt, without the ones core sent itself. Core already reads these logs (`logReply`, `isPrompt`). To tell its own prompts apart, core writes each prompt it sends (self review, review findings, PR feedback, `agentctl prompt`, the phone's Actions) to `.agentctl/sent.jsonl` (time and a hash). Free text you type on the phone is not written there, so it counts as yours.
- lessons: wants `destroyed`. Reads `agentctl archive show <name>@<machine> -o json`. With no `your_messages` it does nothing, and that is the most common case. Otherwise haiku decides per message: is it a correction that holds beyond this task? It keeps the ones that do, as `from: "(you)"`.

**What the agent had to find out.** One more line in the self-review prompt: "write in `.agentctl/learned.md` what you had to find out about this repo that the next agent should know (one line each, or nothing)". The agent has the context already, so it costs almost nothing. It is in the archive (`files/learned.md`), and lessons reads it on `destroyed`.

**Human PR comments.** Comments from people (not bots), only the ones that start a thread. Agents reply as you through `agentctl feedback`, and those replies are in threads, so they are left out.

The store gets a `kind`: `mistake` (reviews, bots, people on the PR) or `fact` (learned.md). A correction from you can be either; haiku says which.

## 2. Notes (the fast way)

`agentctl plugin lessons notes <owner/name> [-o json]`: the facts and corrections of a repo that are not yet in a weekly PR, newest first, at most 30. Rules already in CLAUDE.md are not repeated here.

## 3. The plan gate

**Core.** A new setting `plan_gate` (top level, `[repos.<name>]`, `.agentctl.toml`):

- `off` (default)
- `unattended`: work a loop or plugin started (the labels `loop=` and `plugin=`)
- `all`: your own work too

When it is on for the work, the task prompt ends with: "Before you change code, write your plan to `.agentctl/plan.md`: what you will change and where, how you will test it, what you are not sure of, and a last line `confidence: N/5`. Then stop and wait for a go-ahead." `agentctl info -o json` gets `plan` (`text`, `at`, `confidence`) when `plan.md` is there. The `done` notification says "Plan ready" instead of "Done" when the plan is newer than the last commit and has not been answered.

**autopilot is the gate.** On `done`, when `info` has a plan that it has not judged:

1. It reads the notes of the repo (`$AGENTCTL plugin lessons notes <repo> -o json`; when lessons is off it has no notes, and the gate works without them).
2. haiku gets the task, the plan and the notes, and answers JSON: `{"go": true|false, "why": "...", "notes": ["id", ...]}`. Go only when: confidence is at least `min_confidence` (default 4), the plan does what the task asks and no more, no note says not to do what the plan does, and nothing risky (migrations, deleting data, new dependencies when the task does not ask for them). When in doubt: ask.
3. **Go:** it sends "Plan approved. Go on." and, below that, the notes that fit: "Notes from earlier work in this repo: …". This is how fresh knowledge reaches an agent before it is in CLAUDE.md.
4. **Ask:** a notification "Plan for <worktree> needs you: <why>". You answer the agent on the phone or at the desk. What you write is a correction, and lessons picks it up when the worktree is removed.

The plan answer does not count against `max` (that is for the "want me to ship?" stops). One plan answer per start of a worktree; a new plan after you changed it is judged again.

New autopilot config: `plan = true` (default, when `plan_gate` is on in the repo) and `min_confidence = 4`.

## 4. The weekly agent (the slow way)

- It gets three sections: mistakes (as now, at least `min` branches), facts (at least `min` agents found it), and your corrections (one is enough: you said it).
- **A check before a rule.** The prompt says: if a lint rule, a test or a step in the repo's check command can stop this kind, add that, and no CLAUDE.md line. A check always works; a line only works when the agent reads it.
- Facts go to CLAUDE.md as short notes under a heading of their own, where they fit.

## 5. Did the rule work?

- The grouping prompt gets the names of the kinds that earlier weekly PRs made rules for, and reuses a name when a finding fits it. So a kind has the same name from week to week.
- lessons hears `merged` for its own weekly PRs (`task.plugin` is `lessons`) and keeps, per kind, when its rule landed.
- The next weekly PR text has a table: kind, findings in the 4 weeks before the rule, findings since. A kind that still comes up goes to the agent again: "this rule did not stop it; make it clearer or turn it into a check". `agentctl plugin lessons show` has the same table.

## Cost

- learned.md: a few lines in a turn the agent already has.
- Corrections: one haiku call per removed worktree where you wrote something after the first prompt.
- Gate: one haiku call per plan, only for work with `plan_gate` on.
- Effect: no model calls; it counts what is in the store.

## Order

1. **Done.** Core: `sent.jsonl`, `your_messages` in the archive, `learned.md` in the self-review prompt. Also in `sent.jsonl`: the task prompt an agent starts with, the PR text prompt and the phone's Ship it. `your_messages` reads Claude Code, Pi and Antigravity logs (not Codex).
2. **Done.** lessons: `destroyed` (corrections, learned.md), human comments, `kind`, `notes`. The hook keeps learned.md at once; your messages wait for the watch, which asks haiku, since the event hook has 30 seconds and a failed event holds the plugin's next ones. Core: `archive show <name>@<machine>`, `learned` in its `-o json`, and `agentctl plugin <name>` passes on all that follows (also `-o json`).
3. **Done.** Core: `plan_gate`, the prompt, `plan` in `info`, the notification. `.agentctl.toml` and `-c` can only make `plan_gate` stricter. `info` also has `plan_gate`, and `plan.ready` (newer than the last commit, no prompt since), which is what the notification uses.
4. **Done.** autopilot: the gate, with notes. A plan below `min_confidence`, or one cut at 64 KB, goes to you without a model call. A start gets one go-ahead; a plan after that is for you. When it asks, you get the notification, and the watch's "has a plan ready" too. Only work autopilot answers anyway: loop and plugin work (or `own = true`), not at `autonomy = "local"`.
5. **Done.** lessons: the weekly sections, check before rule, effect. Facts are grouped by Haiku in a second call, only when facts came from `min` branches. Your corrections are their own section, no longer grouped with the mistakes. All kinds of a merged weekly PR count as having a rule. A kind with a rule goes again when it came up on `min` branches after the rule; only those findings go. `check` shows it too.

Each step is its own PR, and each is useful without the next.

## Not in this plan

- Best-of-N across harnesses (too many tokens for now).
- Rules for all repos are not written by lessons. When the same kind has a rule in 3 repos, a notification suggests the line for your agents' global instructions (any harness), and you add it ([#145](https://github.com/hanse/agentctl/issues/145), built).
