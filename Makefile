install:
	@# Build next to the target and move it into place: overwriting a binary in
	@# place makes macOS kill the new one (OS_REASON_CODESIGNING).
	@mkdir -p $(HOME)/.local/bin
	go build -o $(HOME)/.local/bin/.agentctl.new .
	@# Stop the watcher first: macOS also kills a running process whose binary is swapped out.
	@launchctl kill SIGTERM gui/$$(id -u)/dev.agentctl.watch 2>/dev/null || true
	@mv -f $(HOME)/.local/bin/.agentctl.new $(HOME)/.local/bin/agentctl
	@mkdir -p $(HOME)/.local/share/zsh/site-functions
	@$(HOME)/.local/bin/agentctl completion zsh > $(HOME)/.local/share/zsh/site-functions/_agentctl
	@# The agentctl skill, for Claude Code and (when set up) Codex.
	@mkdir -p $(HOME)/.claude/skills/agentctl && cp skill/SKILL.md $(HOME)/.claude/skills/agentctl/SKILL.md
	@if [ -d $(HOME)/.codex ]; then mkdir -p $(HOME)/.codex/skills/agentctl && cp skill/SKILL.md $(HOME)/.codex/skills/agentctl/SKILL.md; fi
	@# Restart the background watcher so it runs the new build.
	@launchctl kickstart -k gui/$$(id -u)/dev.agentctl.watch 2>/dev/null || true

test:
	go test ./...

# Format all Go files in place and list the ones that changed.
fmt:
	gofmt -l -w .

.PHONY: install test fmt
