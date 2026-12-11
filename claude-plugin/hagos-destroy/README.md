# hagos-destroy

A Claude Code mod. In a session Hagos started (it sets `HAGOS_WORKTREE`), `/hagos destroy` runs `hagos destroy` in the worktree and prints what it says, without asking the model, so it costs no tokens. `/hagos destroy --force`, `--keep-branch` and `--dry-run` pass on; other words are refused, so it never destroys another worktree. When there is work that would be lost, it says so and how to destroy anyway. About 8 seconds later Hagos closes the Herdr workspace, and this session with it.

`/hagos` is the Hagos skill. The mod only takes the lines that start with `destroy`; any other `/hagos ...`, and `/hagos destroy` outside a Hagos worktree, go to the skill and the model. It registers no command of its own, as the skill holds the name. So, like the skill, a `/hagos destroy` typed while the agent works waits for the turn to end.

`hagos setup` (which `make install` runs) installs it for your user. Run its tests with `claude plugin test claude-plugin/hagos-destroy`.
