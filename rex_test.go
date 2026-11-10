package main

import (
	"encoding/json"
	"testing"
)

func TestRexPlainVT(t *testing.T) {
	got := string(rexPlainVT([]byte("\x1b[2CYour\x1b[1Cmessage\x1b[Cx\x1b[0m\r\nnext\n")))
	if want := "  Your message x\x1b[0m\nnext\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestRexPath(t *testing.T) {
	if got := rexPath("file://mac.local/Users/me/my%20repo"); got != "/Users/me/my repo" {
		t.Errorf("got %q", got)
	}
	if got := rexPath("/plain"); got != "/plain" {
		t.Errorf("got %q", got)
	}
}

func TestRexAgent(t *testing.T) {
	// An empty Lua list arrives as {} and must read as no items.
	if got := rexList[rexBlock](json.RawMessage(`{}`)); len(got) != 0 {
		t.Errorf("empty list: got %v", got)
	}
	tests := []struct {
		name   string
		b      rexBlock
		ok     bool
		kind   string
		agent  string
		status string
	}{
		{"claude working", rexBlock{ID: "block:1", Label: "fix-login", Fg: "claude", App: "claude-code", State: "working"}, true, "claude", "fix-login", "working"},
		{"codex without a label", rexBlock{Label: "shell", Fg: "codex", App: "codex", State: "blocked"}, true, "codex", "codex", "blocked"},
		{"startup dialog: no record yet", rexBlock{Label: "a", Fg: "claude"}, true, "claude", "a", "unknown"},
		{"error needs a look", rexBlock{Label: "a", Fg: "claude", State: "error"}, true, "claude", "a", "blocked"},
		{"a done record left after the agent ended", rexBlock{Label: "a", Fg: "zsh", App: "claude-code", State: "done"}, false, "", "", ""},
		{"plain shell", rexBlock{Label: "shell", Fg: "zsh"}, false, "", "", ""},
	}
	for _, tt := range tests {
		ag, ok := tt.b.agent("session:1", "window:1")
		if ok != tt.ok || ag.Kind != tt.kind || ag.Name != tt.agent || ag.AgentStatus != tt.status {
			t.Errorf("%s: got ok=%v kind=%q name=%q status=%q", tt.name, ok, ag.Kind, ag.Name, ag.AgentStatus)
		}
	}
}

func TestNewMux(t *testing.T) {
	t.Setenv(backendEnv, "")
	if got := newMux("", "s").Name(); got != "herdr" {
		t.Errorf("default: got %q", got)
	}
	if got := newMux("rex", "").Name(); got != "rex" {
		t.Errorf("config: got %q", got)
	}
	t.Setenv(backendEnv, "rex")
	if got := newMux("herdr", "").Name(); got != "rex" {
		t.Errorf("env wins: got %q", got)
	}
}
