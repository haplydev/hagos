# Roadmap: what is not built yet

The plans in this folder are mostly built. This is what is left, with one issue each. Updated 2026-12-08.

## Out of core

From "What moves out of core next" in [plugins-plan.md](plugins-plan.md):

- **Remove old config names** ([#146](https://github.com/hanse/agentctl/issues/146)). Not before 2027-03-01.

## Plugins

- **lessons: suggest global rules when a kind comes up in 3+ repos** ([#145](https://github.com/hanse/agentctl/issues/145)). From [knowledge-plan.md](knowledge-plan.md).

## Later (from the Devin comparison, 2026-12-07)

- **Warm worktree pool**: ready worktrees with deps installed, so starts take seconds ([#142](https://github.com/hanse/agentctl/issues/142)).
- **Parent agents**: a parent starts children with `--label parent=<id>`, waits for their events, and joins the work ([#144](https://github.com/hanse/agentctl/issues/144)).

## Fleet that scales

From [fleet-scale-plan.md](fleet-scale-plan.md): machines join the hub by themselves, so any number can come and go. Step 1 (join with an invite) is built.

- **Step 0: run the fleet on a real VM** ([#164](https://github.com/hanse/agentctl/issues/164)). Needs a VM and your accounts.
- **Step 2: join brings the setup** (binary, config, tokens fetched from the hub) ([#165](https://github.com/hanse/agentctl/issues/165)).
- **Step 3: the hub answers from what it knows** (`list` and placement ask no machine) ([#166](https://github.com/hanse/agentctl/issues/166)).
- **Step 4: work outlives the machine** (wip refs on origin, `resume`) ([#167](https://github.com/hanse/agentctl/issues/167)).
- **Step 5: pools** (`create` and `destroy` commands, started by the queue) ([#168](https://github.com/hanse/agentctl/issues/168)).
- **Step 6 and 7: machines the hub cannot reach, machines without Herdr** ([#169](https://github.com/hanse/agentctl/issues/169)). Only when needed.

## No issue, on purpose

- **PR feedback and auto review as a plugin**: it adds more code than it takes out of core. See step 6 and 7 in [plugins-plan.md](plugins-plan.md) ([#140](https://github.com/hanse/agentctl/issues/140), closed).
- **Fleet**: a Mac as a remote node, Herdr Cloud. See [fleet-plan.md](fleet-plan.md). No other machines in use yet. (`machine create/delete` became pools, above.)
- **Best-of-N across harnesses**: too many tokens for now.
- **Before/after video in PRs**: the screenshots are enough.
