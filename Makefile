# Commit time first, so machine sync can tell which build is newer.
VERSION := $(shell git log -1 --format=%cd --date=format:%Y%m%d.%H%M 2>/dev/null)-$(shell git describe --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X main.version=$(VERSION)
DIST := $(HOME)/.local/share/hagos/dist
PLUGINS := slack ntfy whiteboard renovate autopilot ripple lessons budget digest inbox sentry ask smoke

install: dist plugin
	@# Build next to the target and move it into place: overwriting a binary in
	@# place makes macOS kill the new one (OS_REASON_CODESIGNING).
	@mkdir -p $(HOME)/.local/bin
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.hagos.new .
	@# Unload the watcher first: macOS kills a running process whose binary is
	@# swapped out, and a crashed or stopped service restarts only after 30s.
	@# dev.agentctl.*: the services from before the rename.
	@launchctl bootout gui/$$(id -u)/dev.hagos.watch 2>/dev/null || true
	@launchctl bootout gui/$$(id -u)/dev.agentctl.watch 2>/dev/null || true
	@# The usage proxy too, and start it again at once: Claude Code reaches
	@# the API through it (hagos usage --install). bootout returns before
	@# the old one is gone, and bootstrap fails (error 5) while it is there,
	@# so wait for it (5s at most).
	@launchctl bootout gui/$$(id -u)/dev.hagos.usage 2>/dev/null || true
	@launchctl bootout gui/$$(id -u)/dev.agentctl.usage 2>/dev/null || true
	@i=0; while [ $$i -lt 50 ] && { launchctl print gui/$$(id -u)/dev.hagos.usage || launchctl print gui/$$(id -u)/dev.agentctl.usage; } >/dev/null 2>&1; do sleep 0.1; i=$$((i+1)); done
	@mv -f $(HOME)/.local/bin/.hagos.new $(HOME)/.local/bin/hagos
	@# Hagos was agentctl: the old command still works (running agents, scripts,
	@# Herdr's config call it), and the services and worktrees get the new names.
	@ln -sfn hagos $(HOME)/.local/bin/agentctl
	@$(HOME)/.local/bin/hagos __migrate || echo "Some of agentctl's things were not moved; hagos doctor says more"
	@if [ -f $(HOME)/Library/LaunchAgents/dev.hagos.usage.plist ]; then launchctl bootstrap gui/$$(id -u) $(HOME)/Library/LaunchAgents/dev.hagos.usage.plist || echo "the usage proxy did not start again: hagos usage --install"; fi
	@# Plugins (docs/plugins-plan.md). They only run when the config names them.
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.hagos-slack.new ./plugins/slack
	@mv -f $(HOME)/.local/bin/.hagos-slack.new $(HOME)/.local/bin/hagos-slack
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.hagos-ntfy.new ./plugins/ntfy
	@mv -f $(HOME)/.local/bin/.hagos-ntfy.new $(HOME)/.local/bin/hagos-ntfy
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.hagos-whiteboard.new ./plugins/whiteboard
	@mv -f $(HOME)/.local/bin/.hagos-whiteboard.new $(HOME)/.local/bin/hagos-whiteboard
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.hagos-renovate.new ./plugins/renovate
	@mv -f $(HOME)/.local/bin/.hagos-renovate.new $(HOME)/.local/bin/hagos-renovate
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.hagos-autopilot.new ./plugins/autopilot
	@mv -f $(HOME)/.local/bin/.hagos-autopilot.new $(HOME)/.local/bin/hagos-autopilot
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.hagos-ripple.new ./plugins/ripple
	@mv -f $(HOME)/.local/bin/.hagos-ripple.new $(HOME)/.local/bin/hagos-ripple
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.hagos-lessons.new ./plugins/lessons
	@mv -f $(HOME)/.local/bin/.hagos-lessons.new $(HOME)/.local/bin/hagos-lessons
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.hagos-budget.new ./plugins/budget
	@mv -f $(HOME)/.local/bin/.hagos-budget.new $(HOME)/.local/bin/hagos-budget
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.hagos-digest.new ./plugins/digest
	@mv -f $(HOME)/.local/bin/.hagos-digest.new $(HOME)/.local/bin/hagos-digest
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.hagos-inbox.new ./plugins/inbox
	@mv -f $(HOME)/.local/bin/.hagos-inbox.new $(HOME)/.local/bin/hagos-inbox
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.hagos-sentry.new ./plugins/sentry
	@mv -f $(HOME)/.local/bin/.hagos-sentry.new $(HOME)/.local/bin/hagos-sentry
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.hagos-ask.new ./plugins/ask
	@mv -f $(HOME)/.local/bin/.hagos-ask.new $(HOME)/.local/bin/hagos-ask
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.hagos-smoke.new ./plugins/smoke
	@mv -f $(HOME)/.local/bin/.hagos-smoke.new $(HOME)/.local/bin/hagos-smoke
	@# hagos-rex: the same hagos with Rex as the backend (proof of concept).
	@printf '#!/bin/sh\nHAGOS_BACKEND=rex exec "$$(dirname "$$0")/hagos" "$$@"\n' > $(HOME)/.local/bin/hagos-rex && chmod 755 $(HOME)/.local/bin/hagos-rex
	@# What agentctl installed under its own name: plugins, wrapper, completion.
	@rm -f $(addprefix $(HOME)/.local/bin/agentctl-,$(PLUGINS) rex) $(HOME)/.local/share/zsh/site-functions/_agentctl
	@# Its builds (dist, the Claude Code mods' copy): made again under ~/.local/share/hagos.
	@if [ -d $(HOME)/.local/share/agentctl ] && [ ! -L $(HOME)/.local/share/agentctl ]; then rm -rf $(HOME)/.local/share/agentctl; fi
	@mkdir -p $(HOME)/.local/share/zsh/site-functions
	@$(HOME)/.local/bin/hagos completion zsh > $(HOME)/.local/share/zsh/site-functions/_hagos
	@# The Hagos skill, for Claude Code and (when set up) Codex, Pi and Antigravity.
	@# The agentctl skill goes, or agents would see both.
	@rm -rf $(HOME)/.claude/skills/agentctl $(HOME)/.codex/skills/agentctl $(HOME)/.pi/agent/skills/agentctl $(HOME)/.gemini/config/skills/agentctl $(HOME)/.pi/agent/extensions/agentctl.ts
	@mkdir -p $(HOME)/.claude/skills/hagos && cp skill/SKILL.md $(HOME)/.claude/skills/hagos/SKILL.md
	@if [ -d $(HOME)/.codex ]; then mkdir -p $(HOME)/.codex/skills/hagos && cp skill/SKILL.md $(HOME)/.codex/skills/hagos/SKILL.md; fi
	@if [ -d $(HOME)/.pi/agent ]; then mkdir -p $(HOME)/.pi/agent/skills/hagos && cp skill/SKILL.md $(HOME)/.pi/agent/skills/hagos/SKILL.md; fi
	@# pi's /destroy, which runs hagos destroy without the model.
	@if [ -d $(HOME)/.pi/agent ]; then mkdir -p $(HOME)/.pi/agent/extensions && cp pi-extension/hagos.ts $(HOME)/.pi/agent/extensions/hagos.ts; fi
	@if [ -d $(HOME)/.gemini ]; then mkdir -p $(HOME)/.gemini/config/skills/hagos && cp skill/SKILL.md $(HOME)/.gemini/config/skills/hagos/SKILL.md; fi
	@# The PR status script for Herdr's tab bar and sidebar, and the destroy
	@# popup. The Herdr config is the user's, so we only say how to turn it on.
	@mkdir -p $(HOME)/.config/herdr && install -m 755 herdr/hagos-pr-status.sh $(HOME)/.config/herdr/hagos-pr-status.sh && install -m 755 herdr/hagos-destroy.sh $(HOME)/.config/herdr/hagos-destroy.sh
	@# A Herdr config from before the rename names the old scripts: keep them as links.
	@for f in pr-status destroy; do if [ -f $(HOME)/.config/herdr/agentctl-$$f.sh ]; then ln -sfn hagos-$$f.sh $(HOME)/.config/herdr/agentctl-$$f.sh; fi; done
	@grep -qs agentctl- $(HOME)/.config/herdr/config.toml && echo "Your Herdr config names agentctl-*.sh: they still work, but rename them to hagos-*.sh" || true
	@grep -qs hagos-pr-status.sh $(HOME)/.config/herdr/config.toml || echo "PR status in Herdr: add herdr/config.toml to ~/.config/herdr/config.toml"
	@grep -qs hagos-destroy.sh $(HOME)/.config/herdr/config.toml || echo "Destroy key in Herdr: add the [[keys.command]] for hagos-destroy.sh from herdr/config.toml"
	@# Load the watcher again (starts at once) if it is installed. The old
	@# one may still finish running work (10s), and bootstrap fails while it
	@# is there, so wait for it (20s at most).
	@i=0; while [ $$i -lt 200 ] && launchctl print gui/$$(id -u)/dev.hagos.watch >/dev/null 2>&1; do sleep 0.1; i=$$((i+1)); done
	@if [ -f $(HOME)/Library/LaunchAgents/dev.hagos.watch.plist ]; then launchctl bootstrap gui/$$(id -u) $(HOME)/Library/LaunchAgents/dev.hagos.watch.plist 2>/dev/null || true; fi
	@# hagos usage for every agent CLI installed (the usage proxy for Claude
	@# Code); after hagos usage --uninstall it stays off.
	@$(HOME)/.local/bin/hagos __install-usage || true
	@if [ -n "$$(herdr machine list --json 2>/dev/null | grep '"id"')" ]; then echo "Other machines still run the old hagos: make sync (or hagos machine sync)"; fi

# The Claude Code mods, for the user: every session draws reviews as a card (hagos-review)
# and uploaded photos under the prompt that names them (hagos-photos), and in a worktree
# /hagos destroy runs hagos destroy without the model (hagos-destroy).
# The marketplace is a folder, so Claude reads the copy here; /reload-plugins picks up a change.
PLUGIN := $(HOME)/.local/share/hagos/claude-plugin
plugin:
	@if command -v claude >/dev/null; then \
		mkdir -p $(PLUGIN) && rsync -a --delete --exclude .claude-plugin/types --exclude tests claude-plugin/ $(PLUGIN)/ && \
		for m in review photos destroy; do \
			claude plugin list 2>/dev/null | grep -q "agentctl-$$m@agentctl" && { claude plugin uninstall agentctl-$$m@agentctl --scope user >/dev/null || true; }; \
		done; \
		{ claude plugin marketplace list 2>/dev/null | grep -q '❯ agentctl$$' && { claude plugin marketplace remove agentctl >/dev/null || true; }; } ; \
		{ claude plugin marketplace list 2>/dev/null | grep -q '❯ hagos$$' || claude plugin marketplace add $(PLUGIN) >/dev/null; } && \
		{ claude plugin marketplace update hagos >/dev/null 2>&1 || true; } && \
		for m in hagos-review hagos-photos hagos-destroy; do \
			claude plugin list 2>/dev/null | grep -q "$$m@hagos" || claude plugin install $$m@hagos --scope user >/dev/null || exit 1; \
		done && \
		echo "Claude Code mods hagos-review, hagos-photos and hagos-destroy installed (run /reload-plugins in open sessions)"; \
	fi

# hagos for other machines, which hagos machine add/sync copies there.
dist:
	@mkdir -p $(DIST)
	@for p in linux/amd64 linux/arm64 darwin/arm64 darwin/amd64; do \
		GOOS=$${p%/*} GOARCH=$${p#*/} CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(DIST)/hagos-$${p%/*}-$${p#*/} . || exit 1; \
	done

# Push this hagos, the config and the tokens to every other machine.
sync:
	$(HOME)/.local/bin/hagos machine sync --all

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

# The Mac app (mac/): a menu bar app for new work, replies and status. It
# goes to ~/Applications/Hagos.app. Needs Swift with the macOS 26 SDK or newer
# (Xcode or the Command Line Tools; mac/sdk.sh picks the SDK).
mac:
	mac/build.sh "$(VERSION)"

mac-test:
	cd mac && sdk=$$(./sdk.sh) && SDKROOT="$$sdk" swift test

# Every icon file (site/, phone/ and the Mac app), drawn from assets/icon.svg.
icons:
	CHROME="$(CHROME)" assets/icons.sh

.PHONY: install plugin dist sync test check fmt og-image icons mac mac-test
