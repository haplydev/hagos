# Roadmap: what is not built yet

The plans in this folder are mostly built. This is what is left, with one issue each. Updated 2026-12-08.

## Later (from the Devin comparison, 2026-12-07)

- **Warm worktree pool**: ready worktrees with deps installed, so starts take seconds ([#142](https://github.com/haplydev/hagos/issues/142)).

## From the comparison with Devin, Orca, Conductor, T3 Code and Amp (2026-12-14)

[compare.md](compare.md) lists what they have and we do not, and eight things to take, best first: go on after a usage limit, pick an element in the app and send it to the agent ([#274](https://github.com/haplydev/hagos/issues/274)), comment on diff lines (built), checkpoints and rewind, an MCP server, stacked PRs, one task in several repos, pool machines that sleep. [next-ideas.md](next-ideas.md) has six ideas from how Hagos is used, best first: track what each PR broke, variants to pick from in the browser, the element picker, questions without worktrees, the same change in many repos, repeated prompts as loops.

## Workstreams

One goal in more repos, with a lead agent ([#360](https://github.com/haplydev/hagos/issues/360)). Built: the lead, the plan and your go, pieces, limits, a piece that starts after another one is merged or deployed, the watch service that tells the lead what happened to them (also failed checks), starts a new lead when none runs and closes one after a quiet day, no `done` notification to you for a piece (you get its question when the lead does not answer), a list that suggests the repos, a start from work that runs already, and in the phone app a card, a page, a sheet to start one and one to change its repos ([Workstreams](workflow.md#workstreams-one-goal-in-more-repos)). Left, in this order: the rest of the repo list: the order and what earlier leads learned ([#363](https://github.com/haplydev/hagos/issues/363)), the rest of waking the lead: one that stopped at a usage limit ([#364](https://github.com/haplydev/hagos/issues/364)), the rest of the order between pieces: a PR that waits with its merge (`--merge-after`), `released`, to change the order later, and ripple that leaves such a repo alone ([#365](https://github.com/haplydev/hagos/issues/365)), the rest of the phone app (the chat with the lead on the page itself) and the Mac app ([#366](https://github.com/haplydev/hagos/issues/366)), and running the pieces' apps together ([#367](https://github.com/haplydev/hagos/issues/367)).

## iOS app

The [iOS plan](ios-app-plan.md) (2026-12-12): a native switcher for two hubs, including an older hub, where each hub serves its own web screens. The first version is built (`ios/`: add hubs, switch, read and reply, the bridge and `GET /api/hub`); it still needs the test on a real phone. Encrypted APNs notifications and a combined badge follow separately. Only the push build needs a paid Apple Developer team. No issue yet.

## GitHub bot

From [bot-plan.md](bot-plan.md) (2026-12-12). Steps 1 to 3 are built: assigning an issue to a GitHub user of your own, or mentioning it on an issue or a PR, starts work ([Bot](plugins.md#bot)). Reviews (step 4) are not planned. Left: the bot opening the PRs itself (step 7). Later also a GitHub App you make yourself (no paid seat), with webhooks as an option. No issue yet.

## Fleet that scales

From [fleet-scale-plan.md](fleet-scale-plan.md): machines join the hub by themselves, so any number can come and go. Steps 1 (join with an invite), 2 (join brings the setup, [#165](https://github.com/haplydev/hagos/issues/165)), 3 (the hub answers from what it knows, [#166](https://github.com/haplydev/hagos/issues/166)) and 4 (work outlives the machine, [#167](https://github.com/haplydev/hagos/issues/167)) are built. Step 0 ran on real VMs ([#164](https://github.com/haplydev/hagos/issues/164)); what broke is fixed in [#183](https://github.com/haplydev/hagos/pull/183), except the items below.

- **Does a `setup-token` login on a VM bill the subscription or the API?** ([#185](https://github.com/haplydev/hagos/issues/185)). Answer before pools.
- **Step 5: pools** (`create` and `destroy` commands, started by the queue) ([#168](https://github.com/haplydev/hagos/issues/168)). Built; the Hetzner pool ran on a real VM 2026-12-09 (fleet-scale-plan.md, Pools on a real VM). Fly and Docker not run yet.
- **Step 6 and 7: machines the hub cannot reach, machines without Herdr** ([#169](https://github.com/haplydev/hagos/issues/169)). Only when needed. Also solves Tailscale in userspace mode ([#177](https://github.com/haplydev/hagos/issues/177)).

## No issue, on purpose

- **PR feedback and auto review as a plugin**: it adds more code than it takes out of core. See step 6 and 7 in [plugins-plan.md](plugins-plan.md) ([#140](https://github.com/haplydev/hagos/issues/140), closed).
- **Fleet**: a Mac as a remote node, Herdr Cloud. See [fleet-plan.md](fleet-plan.md). No other machines in use yet. (`machine create/delete` became pools, above.)
- **Best-of-N across harnesses**: too many tokens for now.
- **Before/after video in PRs**: the screenshots are enough.
