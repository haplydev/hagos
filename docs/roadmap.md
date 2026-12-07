# Roadmap: what is not built yet

The plans in this folder are mostly built. This is what is left, with one issue each. Updated 2026-12-07.

## Next

- **budget: notify when one worktree costs too much** ([#138](https://github.com/hanse/agentctl/issues/138)). Small, nothing blocks it.
- **smoke: check the app after the merge** ([#83](https://github.com/hanse/agentctl/issues/83)). See [plugin-ideas.md](plugin-ideas.md).

## Out of core

From "What moves out of core next" in [plugins-plan.md](plugins-plan.md):

- **PR feedback and auto review, step 1: what a plugin needs from core** ([#139](https://github.com/hanse/agentctl/issues/139)).
- **Step 2: move them to a plugin** ([#140](https://github.com/hanse/agentctl/issues/140)). Needs #139.
- **Remove old config names** ([#146](https://github.com/hanse/agentctl/issues/146)). Not before 2027-03-01.

## Plugins

- **Slack: hand Linear, Sentry and GitHub links in a thread to core** ([#141](https://github.com/hanse/agentctl/issues/141)). The plugin has also never run against a real Slack workspace.
- **lessons: suggest global rules when a kind comes up in 3+ repos** ([#145](https://github.com/hanse/agentctl/issues/145)). From [knowledge-plan.md](knowledge-plan.md).

## Later (from the Devin comparison, 2026-12-07)

- **Warm worktree pool**: ready worktrees with deps installed, so starts take seconds ([#142](https://github.com/hanse/agentctl/issues/142)).
- **`agentctl ask`**: questions across all repos, with a short wiki per repo kept fresh on `merged` ([#143](https://github.com/hanse/agentctl/issues/143)).
- **Parent agents**: a parent starts children with `--label parent=<id>`, waits for their events, and joins the work ([#144](https://github.com/hanse/agentctl/issues/144)).

## No issue, on purpose

- **Fleet**: phase 0 spikes on a real VM, `machine create/delete` for Hetzner, a Mac as a remote node, Herdr Cloud. See [fleet-plan.md](fleet-plan.md). No other machines in use yet.
- **Best-of-N across harnesses**: too many tokens for now.
- **Before/after video in PRs**: the screenshots are enough.
