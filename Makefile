install:
	go build -o $(HOME)/.local/bin/agentctl .

test:
	go test ./...
