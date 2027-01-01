# Commit time first, so machine sync can tell which build is newer.
VERSION := $(shell git log -1 --format=%cd --date=format:%Y%m%d.%H%M 2>/dev/null)-$(shell git describe --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X main.version=$(VERSION)
DIST := $(HOME)/.local/share/hagos/dist
PLUGINS := slack ntfy whiteboard renovate autopilot ripple lessons budget digest inbox bot sentry ask smoke

install: dist
	@# Build next to the target and move it into place: overwriting a binary in
	@# place makes macOS kill the new one (OS_REASON_CODESIGNING).
	@mkdir -p $(HOME)/.local/bin
	go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.hagos.new ./cmd/hagos
	@# Plugins (docs/plugins-plan.md). They only run when the config names them.
	@for p in $(PLUGINS); do \
		echo "go build ./plugins/$$p"; \
		go build -ldflags "$(LDFLAGS)" -o $(HOME)/.local/bin/.hagos-$$p.new ./plugins/$$p || exit 1; \
	done
	@# Unload the watcher first: macOS kills a running process whose binary is
	@# swapped out, and a crashed or stopped service restarts only after 30s.
	@# dev.agentctl.*: the services from before the rename.
	@launchctl bootout gui/$$(id -u)/dev.hagos.watch 2>/dev/null || true
	@launchctl bootout gui/$$(id -u)/dev.agentctl.watch 2>/dev/null || true
	@# The usage proxy too; hagos setup starts it again at once: Claude Code
	@# reaches the API through it (hagos usage --install).
	@launchctl bootout gui/$$(id -u)/dev.hagos.usage 2>/dev/null || true
	@launchctl bootout gui/$$(id -u)/dev.agentctl.usage 2>/dev/null || true
	@mv -f $(HOME)/.local/bin/.hagos.new $(HOME)/.local/bin/hagos
	@for p in $(PLUGINS); do mv -f $(HOME)/.local/bin/.hagos-$$p.new $(HOME)/.local/bin/hagos-$$p; done
	@# Hagos was agentctl: the old command still works (running agents, scripts,
	@# Herdr's config call it), and the services and worktrees get the new names.
	@ln -sfn hagos $(HOME)/.local/bin/agentctl
	@$(HOME)/.local/bin/hagos __migrate || echo "Some of agentctl's things were not moved; hagos doctor says more"
	@# The rest, as after brew install: the agent skill, the Herdr scripts, the
	@# Claude Code mods, and the services started again with this build.
	@$(HOME)/.local/bin/hagos setup || true
	@# hagos-rex: the same hagos with Rex as the backend (proof of concept).
	@printf '#!/bin/sh\nHAGOS_BACKEND=rex exec "$$(dirname "$$0")/hagos" "$$@"\n' > $(HOME)/.local/bin/hagos-rex && chmod 755 $(HOME)/.local/bin/hagos-rex
	@# What agentctl installed under its own name: plugins, wrapper, completion.
	@rm -f $(addprefix $(HOME)/.local/bin/agentctl-,$(PLUGINS) rex) $(HOME)/.local/share/zsh/site-functions/_agentctl
	@# Its builds (dist, the Claude Code mods' copy): made again under ~/.local/share/hagos.
	@if [ -d $(HOME)/.local/share/agentctl ] && [ ! -L $(HOME)/.local/share/agentctl ]; then rm -rf $(HOME)/.local/share/agentctl; fi
	@mkdir -p $(HOME)/.local/share/zsh/site-functions
	@$(HOME)/.local/bin/hagos completion zsh > $(HOME)/.local/share/zsh/site-functions/_hagos
	@# The agentctl skill goes, or agents would see both.
	@rm -rf $(HOME)/.claude/skills/agentctl $(HOME)/.codex/skills/agentctl $(HOME)/.pi/agent/skills/agentctl $(HOME)/.gemini/config/skills/agentctl $(HOME)/.pi/agent/extensions/agentctl.ts
	@# A Herdr config from before the rename names the old scripts: keep them as links.
	@for f in pr-status destroy; do if [ -f $(HOME)/.config/herdr/agentctl-$$f.sh ]; then ln -sfn hagos-$$f.sh $(HOME)/.config/herdr/agentctl-$$f.sh; fi; done
	@grep -qs agentctl- $(HOME)/.config/herdr/config.toml && echo "Your Herdr config names agentctl-*.sh: they still work, but rename them to hagos-*.sh" || true

# hagos for other machines, which hagos machine add/sync copies there.
dist:
	@mkdir -p $(DIST)
	@for p in linux/amd64 linux/arm64 darwin/arm64 darwin/amd64; do \
		GOOS=$${p%/*} GOARCH=$${p#*/} CGO_ENABLED=0 go build -ldflags "$(LDFLAGS)" -o $(DIST)/hagos-$${p%/*}-$${p#*/} ./cmd/hagos || exit 1; \
	done

# What a release has besides the Mac builds GoReleaser makes: Hagos for a
# fleet's Linux machines (dist/, as make dist) and the zsh completion.
# GoReleaser runs it (.goreleaser.yaml) with the release's VERSION.
RELEASE_EXTRAS := build/release
release-extras:
	@rm -rf $(RELEASE_EXTRAS) && mkdir -p $(RELEASE_EXTRAS)/dist $(RELEASE_EXTRAS)/completions
	@for a in amd64 arm64; do \
		GOOS=linux GOARCH=$$a CGO_ENABLED=0 go build -trimpath -ldflags "-s -w $(LDFLAGS)" -o $(RELEASE_EXTRAS)/dist/hagos-linux-$$a ./cmd/hagos || exit 1; \
	done
	go run ./cmd/hagos completion zsh > $(RELEASE_EXTRAS)/completions/_hagos

# The Mac app for a release, for both CPUs: build/app/Hagos.zip, which
# GoReleaser adds to the release for the hagos-app cask. release.yml builds it on a Mac
# runner, signed and notarized (mac/release.sh says how). Needs Xcode.
RELEASE_APP := build/app
release-app:
	mac/release.sh "$(VERSION)" $(RELEASE_APP)

# A release built here and not published (in dist/), to try .goreleaser.yaml.
release-snapshot: release-app
	HAGOS_COMMIT_TIME=$$(git log -1 --format=%cd --date=format:%Y%m%d.%H%M) goreleaser release --snapshot --clean

# Push this hagos, the config and the tokens to every other machine.
sync:
	$(HOME)/.local/bin/hagos machine sync --all

# Go gives up after 10 minutes, which can be too short on a busy Mac.
# Go's cache counts only for the same timeout.
TEST_FLAGS = -timeout 30m

test:
	go test $(TEST_FLAGS) ./...

# CI shares the tests over jobs that run side by side: the two largest
# packages, in parts (TEST_SHARD=1/3, see internal/testshard), and the rest.
test-hagos:
	go test $(TEST_FLAGS) ./cmd/hagos

test-phone:
	go test $(TEST_FLAGS) ./internal/phone

test-rest:
	go test $(TEST_FLAGS) $$(go list ./... | grep -vE '/(cmd/hagos|internal/phone)$$')

# All but test-hagos, one after the other: CI has few Macs to share them over.
test-others: test-phone test-rest

# The checks that are not tests. CI runs the two side by side.
lint: vet gopls

vet:
	@test -z "$$(gofmt -l .)" || { gofmt -l .; exit 1; }
	go build ./...
	@# For both systems, as some files are only for one.
	GOOS=linux go vet ./...
	GOOS=darwin go vet ./...
	go fix -diff ./...

GOPLS := golang.org/x/tools/gopls@v0.23.0
gopls:
	@# New files too (--others), so a file not added yet is checked before it is pushed.
	@out=$$(go run $(GOPLS) check -severity=hint $$(git ls-files --cached --others --exclude-standard '*.go')); test -z "$$out" || { echo "$$out"; exit 1; }

# All Go checks CI runs. Run it before every push.
check: lint test

# Format all Go files in place and list the ones that changed.
fmt:
	gofmt -l -w .

# The site's share image (og:image), drawn from assets/og-image.html with Chrome.
# It uses the same local fonts and icons as the homepage.
CHROME ?= /Applications/Google Chrome.app/Contents/MacOS/Google Chrome
og-image:
	@test -x "$(CHROME)" || { echo "Chrome not found at $(CHROME); set CHROME to your Chrome binary"; exit 1; }
	"$(CHROME)" --headless=new --disable-gpu --hide-scrollbars --force-device-scale-factor=1 \
		--window-size=1200,630 --virtual-time-budget=5000 \
		--screenshot="$(CURDIR)/site/og-image.png" "file://$(CURDIR)/assets/og-image.html"

# The site's pictures of the phone app (site/shots), made from phone/index.html
# with a made-up hub (assets/phone-shots). Needs Node 22 or newer and Chrome.
phone-shots:
	@test -x "$(CHROME)" || { echo "Chrome not found at $(CHROME); set CHROME to your Chrome binary"; exit 1; }
	CHROME="$(CHROME)" node assets/phone-shots/shoot.mjs

# The App Store's screenshots (ios/fastlane/screenshots), made the same way,
# with a frame and a caption. The metadata lane uploads them.
store-shots:
	@test -x "$(CHROME)" || { echo "Chrome not found at $(CHROME); set CHROME to your Chrome binary"; exit 1; }
	CHROME="$(CHROME)" node assets/phone-shots/store.mjs

# Pictures and videos for social media, with their texts (assets/social/out),
# made the same way. ONLY="review night" makes only those. Needs ffmpeg too.
social:
	@test -x "$(CHROME)" || { echo "Chrome not found at $(CHROME); set CHROME to your Chrome binary"; exit 1; }
	CHROME="$(CHROME)" node assets/social/render.mjs $(ONLY)

# The homepage film and poster. See assets/site-video/README.md.
site-video:
	@test -x "$(CHROME)" || { echo "Chrome not found at $(CHROME); set CHROME to your Chrome binary"; exit 1; }
	@test -f assets/site-video/node_modules/@xterm/xterm/lib/xterm.js || { echo "Install the terminal emulator with pnpm --dir assets/site-video install --frozen-lockfile"; exit 1; }
	CHROME="$(CHROME)" node assets/site-video/render.mjs

# The Mac app (mac/): new work, replies and status in the menu bar, and a
# hub's phone app in a window. It goes to ~/Applications/Hagos.app. Needs
# Swift with the macOS 26 SDK or newer (Xcode or the Command Line Tools;
# mac/sdk.sh picks the SDK).
mac:
	mac/build.sh "$(VERSION)"

mac-test:
	cd mac && sdk=$$(./sdk.sh) && SDKROOT="$$sdk" swift test

# The iOS app (ios/): hubs, a switcher, and each hub's phone app. Needs
# full Xcode with an iOS 26 Simulator; not part of make check. IOS_SIM picks
# the Simulator the tests run on (xcrun simctl list devices available).
IOS_SIM ?= iPhone 17
IOS_BUILD := xcodebuild -project ios/Hagos.xcodeproj -scheme Hagos -derivedDataPath ios/build -quiet
ios:
	$(IOS_BUILD) -destination 'generic/platform=iOS Simulator' build

ios-test:
	$(IOS_BUILD) -destination 'platform=iOS Simulator,name=$(IOS_SIM)' test

# Every icon file (site/, phone/, the Mac app), drawn from assets/icon.svg.
# The iOS app's icon is ios/Hagos/AppIcon.icon, made by hand.
icons:
	CHROME="$(CHROME)" assets/icons.sh

.PHONY: install dist release-extras release-app release-snapshot sync test test-hagos test-phone test-rest test-others lint vet gopls check fmt og-image phone-shots store-shots social site-video icons mac mac-test ios ios-test
