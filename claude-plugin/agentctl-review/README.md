# agentctl-review

A Claude Code mod. When an agent reads the review agentctl's reviewer wrote (`.agentctl/review.md`, or an earlier one in `.agentctl/reviews/`), the transcript shows it as a card in its own colour, so you can tell the reviewer's words from the agent's: a `REVIEWER` header with the number of findings, then each finding with its severity, place and fix. agentctl's "A reviewer looked at your changes" prompt shows the review it hands over (a copy, `.agentctl/review-<hash>.md`, so the row keeps showing that round's review). When agentctl hands a long task over in a file ("Your task is in .agentctl/prompt-<agent>-<hash>.md"), the prompt row shows the task itself in a `TASK` card. ctrl+o shows the plain rows.

`make install` (or `make plugin`) installs it for your user, so every Claude Code session has it. Run its tests with `claude plugin test claude-plugin/agentctl-review`.
