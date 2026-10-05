install:
	@# Build next to the target and move it into place: overwriting a binary in
	@# place makes macOS kill the new one (OS_REASON_CODESIGNING).
	@mkdir -p $(HOME)/.local/bin
	go build -o $(HOME)/.local/bin/.agentctl.new .
	@# Unload the watcher first: macOS kills a running process whose binary is
	@# swapped out, and a crashed or stopped service restarts only after 30s.
	@launchctl bootout gui/$$(id -u)/dev.agentctl.watch 2>/dev/null || true
	@mv -f $(HOME)/.local/bin/.agentctl.new $(HOME)/.local/bin/agentctl
	@mkdir -p $(HOME)/.local/share/zsh/site-functions
	@$(HOME)/.local/bin/agentctl completion zsh > $(HOME)/.local/share/zsh/site-functions/_agentctl
	@# The agentctl skill, for Claude Code and (when set up) Codex, Pi and Antigravity.
	@mkdir -p $(HOME)/.claude/skills/agentctl && cp skill/SKILL.md $(HOME)/.claude/skills/agentctl/SKILL.md
	@if [ -d $(HOME)/.codex ]; then mkdir -p $(HOME)/.codex/skills/agentctl && cp skill/SKILL.md $(HOME)/.codex/skills/agentctl/SKILL.md; fi
	@if [ -d $(HOME)/.pi/agent ]; then mkdir -p $(HOME)/.pi/agent/skills/agentctl && cp skill/SKILL.md $(HOME)/.pi/agent/skills/agentctl/SKILL.md; fi
	@if [ -d $(HOME)/.gemini ]; then mkdir -p $(HOME)/.gemini/config/skills/agentctl && cp skill/SKILL.md $(HOME)/.gemini/config/skills/agentctl/SKILL.md; fi
	@# Load the watcher again (starts at once) if it is installed.
	@if [ -f $(HOME)/Library/LaunchAgents/dev.agentctl.watch.plist ]; then launchctl bootstrap gui/$$(id -u) $(HOME)/Library/LaunchAgents/dev.agentctl.watch.plist 2>/dev/null || true; fi

test:
	go test ./...

# Format all Go files in place and list the ones that changed.
fmt:
	gofmt -l -w .

.PHONY: install test fmt
