# agentctl-photos

A Claude Code mod. When a prompt names a picture in `.agentctl/uploads/` (a photo from the phone app, or a file from `--attach`), the transcript shows the picture under the prompt. The terminal must know the Kitty graphics protocol (Ghostty, Kitty; Herdr passes it on); in other terminals the row shows the file name. The terminal only reads PNG, so the mod makes a PNG copy with `sips` in `~/.cache/agentctl/shown/` first; it only reads real files in the uploads folder, not links out of the worktree (checked before and after the read; best effort against an agent that swaps the file in between). macOS only.

`make install` (or `make plugin`) installs it for your user, so every Claude Code session has it. Run its tests with `claude plugin test claude-plugin/agentctl-photos`.
