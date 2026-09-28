install:
	go build -o $(HOME)/.local/bin/agentctl .
	@mkdir -p $(HOME)/.local/share/zsh/site-functions
	@$(HOME)/.local/bin/agentctl completion zsh > $(HOME)/.local/share/zsh/site-functions/_agentctl
	@# Restart the background watcher so it runs the new build.
	@launchctl kickstart -k gui/$$(id -u)/dev.agentctl.watch 2>/dev/null || true

test:
	go test ./...

# Format all Go files in place and list the ones that changed.
fmt:
	gofmt -l -w .

.PHONY: install test fmt
