# agentctl-destroy

A Claude Code mod. In a session agentctl started (it sets `AGENTCTL_WORKTREE`), `/destroy` runs `agentctl destroy` in the worktree and prints what it says, without asking the model, so it costs no tokens. `/destroy --force`, `--keep-branch` and `--dry-run` pass on; other words are refused, so it never destroys another worktree. When there is work that would be lost, it says so and how to destroy anyway. Typed while the agent works, it runs at once. About 8 seconds later agentctl closes the Herdr workspace, and this session with it.

`make install` (or `make plugin`) installs it for your user. Run its tests with `claude plugin test claude-plugin/agentctl-destroy`.
