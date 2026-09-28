install:
	go build -o $(HOME)/.local/bin/agentctl .
	@# Restart the background watcher so it runs the new build.
	@launchctl kickstart -k gui/$$(id -u)/dev.agentctl.watch 2>/dev/null || true

test:
	go test ./...
