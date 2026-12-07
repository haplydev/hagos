# Commit time first, so machine sync can tell which build is newer.
VERSION := $(shell git log -1 --format=%cd --date=format:%Y%m%d.%H%M 2>/dev/null)-$(shell git describe --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X main.version=$(VERSION)
DIST := $(HOME)/.local/share/agentctl/dist

install: dist plugin
	@# Build next to the target and move it into place: overwriting a binary in
	@# place makes macOS kill the new one (OS_REASON_CODESIGNING).
	@mkdir -p $(HOME)/.local/bin
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.agentctl.new .
	@# Unload the watcher first: macOS kills a running process whose binary is
	@# swapped out, and a crashed or stopped service restarts only after 30s.
	@launchctl bootout gui/$$(id -u)/dev.agentctl.watch 2>/dev/null || true
	@# The usage proxy too, and start it again at once: Claude Code reaches
	@# the API through it (agentctl usage --install). bootout returns before
	@# the old one is gone, and bootstrap fails (error 5) while it is there,
	@# so wait for it (5s at most).
	@launchctl bootout gui/$$(id -u)/dev.agentctl.usage 2>/dev/null || true
	@i=0; while [ $$i -lt 50 ] && launchctl print gui/$$(id -u)/dev.agentctl.usage >/dev/null 2>&1; do sleep 0.1; i=$$((i+1)); done
	@mv -f $(HOME)/.local/bin/.agentctl.new $(HOME)/.local/bin/agentctl
	@if [ -f $(HOME)/Library/LaunchAgents/dev.agentctl.usage.plist ]; then launchctl bootstrap gui/$$(id -u) $(HOME)/Library/LaunchAgents/dev.agentctl.usage.plist || echo "the usage proxy did not start again: agentctl usage --install"; fi
	@# Plugins (docs/plugins-plan.md). They only run when the config names them.
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.agentctl-slack.new ./plugins/slack
	@mv -f $(HOME)/.local/bin/.agentctl-slack.new $(HOME)/.local/bin/agentctl-slack
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.agentctl-ntfy.new ./plugins/ntfy
	@mv -f $(HOME)/.local/bin/.agentctl-ntfy.new $(HOME)/.local/bin/agentctl-ntfy
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.agentctl-whiteboard.new ./plugins/whiteboard
	@mv -f $(HOME)/.local/bin/.agentctl-whiteboard.new $(HOME)/.local/bin/agentctl-whiteboard
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.agentctl-renovate.new ./plugins/renovate
	@mv -f $(HOME)/.local/bin/.agentctl-renovate.new $(HOME)/.local/bin/agentctl-renovate
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.agentctl-autopilot.new ./plugins/autopilot
	@mv -f $(HOME)/.local/bin/.agentctl-autopilot.new $(HOME)/.local/bin/agentctl-autopilot
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.agentctl-ripple.new ./plugins/ripple
	@mv -f $(HOME)/.local/bin/.agentctl-ripple.new $(HOME)/.local/bin/agentctl-ripple
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.agentctl-lessons.new ./plugins/lessons
	@mv -f $(HOME)/.local/bin/.agentctl-lessons.new $(HOME)/.local/bin/agentctl-lessons
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.agentctl-budget.new ./plugins/budget
	@mv -f $(HOME)/.local/bin/.agentctl-budget.new $(HOME)/.local/bin/agentctl-budget
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.agentctl-digest.new ./plugins/digest
	@mv -f $(HOME)/.local/bin/.agentctl-digest.new $(HOME)/.local/bin/agentctl-digest
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.agentctl-inbox.new ./plugins/inbox
	@mv -f $(HOME)/.local/bin/.agentctl-inbox.new $(HOME)/.local/bin/agentctl-inbox
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.agentctl-sentry.new ./plugins/sentry
	@mv -f $(HOME)/.local/bin/.agentctl-sentry.new $(HOME)/.local/bin/agentctl-sentry
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.agentctl-ask.new ./plugins/ask
	@mv -f $(HOME)/.local/bin/.agentctl-ask.new $(HOME)/.local/bin/agentctl-ask
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.agentctl-smoke.new ./plugins/smoke
	@mv -f $(HOME)/.local/bin/.agentctl-smoke.new $(HOME)/.local/bin/agentctl-smoke
	@# agentctl-rex: the same agentctl with Rex as the backend (proof of concept).
	@printf '#!/bin/sh\nAGENTCTL_BACKEND=rex exec "$$(dirname "$$0")/agentctl" "$$@"\n' > $(HOME)/.local/bin/agentctl-rex && chmod 755 $(HOME)/.local/bin/agentctl-rex
	@mkdir -p $(HOME)/.local/share/zsh/site-functions
	@$(HOME)/.local/bin/agentctl completion zsh > $(HOME)/.local/share/zsh/site-functions/_agentctl
	@# The agentctl skill, for Claude Code and (when set up) Codex, Pi and Antigravity.
	@mkdir -p $(HOME)/.claude/skills/agentctl && cp skill/SKILL.md $(HOME)/.claude/skills/agentctl/SKILL.md
	@if [ -d $(HOME)/.codex ]; then mkdir -p $(HOME)/.codex/skills/agentctl && cp skill/SKILL.md $(HOME)/.codex/skills/agentctl/SKILL.md; fi
	@if [ -d $(HOME)/.pi/agent ]; then mkdir -p $(HOME)/.pi/agent/skills/agentctl && cp skill/SKILL.md $(HOME)/.pi/agent/skills/agentctl/SKILL.md; fi
	@# pi's /destroy, which runs agentctl destroy without the model.
	@if [ -d $(HOME)/.pi/agent ]; then mkdir -p $(HOME)/.pi/agent/extensions && cp pi-extension/agentctl.ts $(HOME)/.pi/agent/extensions/agentctl.ts; fi
	@if [ -d $(HOME)/.gemini ]; then mkdir -p $(HOME)/.gemini/config/skills/agentctl && cp skill/SKILL.md $(HOME)/.gemini/config/skills/agentctl/SKILL.md; fi
	@# The PR status script for Herdr's tab bar and sidebar, and the destroy
	@# popup. The Herdr config is the user's, so we only say how to turn it on.
	@mkdir -p $(HOME)/.config/herdr && install -m 755 herdr/agentctl-pr-status.sh $(HOME)/.config/herdr/agentctl-pr-status.sh && install -m 755 herdr/agentctl-destroy.sh $(HOME)/.config/herdr/agentctl-destroy.sh
	@grep -qs agentctl-pr-status.sh $(HOME)/.config/herdr/config.toml || echo "PR status in Herdr: add herdr/config.toml to ~/.config/herdr/config.toml"
	@grep -qs agentctl-destroy.sh $(HOME)/.config/herdr/config.toml || echo "Destroy key in Herdr: add the [[keys.command]] for agentctl-destroy.sh from herdr/config.toml"
	@# Load the watcher again (starts at once) if it is installed. The old
	@# one may still finish running work (10s), and bootstrap fails while it
	@# is there, so wait for it (20s at most).
	@i=0; while [ $$i -lt 200 ] && launchctl print gui/$$(id -u)/dev.agentctl.watch >/dev/null 2>&1; do sleep 0.1; i=$$((i+1)); done
	@if [ -f $(HOME)/Library/LaunchAgents/dev.agentctl.watch.plist ]; then launchctl bootstrap gui/$$(id -u) $(HOME)/Library/LaunchAgents/dev.agentctl.watch.plist 2>/dev/null || true; fi
	@# agentctl usage for every agent CLI installed (the usage proxy for Claude
	@# Code); after agentctl usage --uninstall it stays off.
	@$(HOME)/.local/bin/agentctl __install-usage || true
	@if [ -n "$$(herdr machine list --json 2>/dev/null | grep '"id"')" ]; then echo "Other machines still run the old agentctl: make sync (or agentctl machine sync)"; fi

# The Claude Code mods, for the user: every session draws reviews as a card (agentctl-review)
# and uploaded photos under the prompt that names them (agentctl-photos), and in a worktree
# /destroy runs agentctl destroy without the model (agentctl-destroy).
# The marketplace is a folder, so Claude reads the copy here; /reload-plugins picks up a change.
PLUGIN := $(HOME)/.local/share/agentctl/claude-plugin
plugin:
	@if command -v claude >/dev/null; then \
		mkdir -p $(PLUGIN) && rsync -a --delete --exclude .claude-plugin/types --exclude tests claude-plugin/ $(PLUGIN)/ && \
		{ claude plugin marketplace list 2>/dev/null | grep -q '❯ agentctl$$' || claude plugin marketplace add $(PLUGIN) >/dev/null; } && \
		{ claude plugin marketplace update agentctl >/dev/null 2>&1 || true; } && \
		for m in agentctl-review agentctl-photos agentctl-destroy; do \
			claude plugin list 2>/dev/null | grep -q "$$m@agentctl" || claude plugin install $$m@agentctl --scope user >/dev/null || exit 1; \
		done && \
		echo "Claude Code mods agentctl-review, agentctl-photos and agentctl-destroy installed (run /reload-plugins in open sessions)"; \
	fi

# agentctl for other machines, which agentctl machine add/sync copies there.
dist:
	@mkdir -p $(DIST)
	@for p in linux/amd64 linux/arm64 darwin/arm64 darwin/amd64; do \
		GOOS=$${p%/*} GOARCH=$${p#*/} CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(DIST)/agentctl-$${p%/*}-$${p#*/} . || exit 1; \
	done

# Push this agentctl, the config and the tokens to every other machine.
sync:
	$(HOME)/.local/bin/agentctl machine sync --all

test:
	go test ./...

# The checks CI runs. Run it before every push.
check:
	@test -z "$$(gofmt -l .)" || { gofmt -l .; exit 1; }
	go build ./...
	go vet ./...
	go fix -diff ./...
	@# New files too (--others), so a file not added yet is checked before it is pushed.
	@out=$$(go run golang.org/x/tools/gopls@v0.23.0 check -severity=hint $$(git ls-files --cached --others --exclude-standard '*.go')); test -z "$$out" || { echo "$$out"; exit 1; }
	go test ./...

# Format all Go files in place and list the ones that changed.
fmt:
	gofmt -l -w .

# The site's share image (og:image), drawn from assets/og-image.html with Chrome.
# It loads its fonts from Google Fonts: without network the PNG gets fallback
# fonts, so look at it before you commit it.
CHROME ?= /Applications/Google Chrome.app/Contents/MacOS/Google Chrome
og-image:
	@test -x "$(CHROME)" || { echo "Chrome not found at $(CHROME); set CHROME to your Chrome binary"; exit 1; }
	"$(CHROME)" --headless=new --disable-gpu --hide-scrollbars --force-device-scale-factor=1 \
		--window-size=1200,630 --virtual-time-budget=5000 \
		--screenshot="$(CURDIR)/site/og-image.png" "file://$(CURDIR)/assets/og-image.html"

.PHONY: install plugin dist sync test check fmt og-image
