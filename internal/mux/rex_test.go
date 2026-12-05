package mux

import (
	"encoding/json"
	"os"
	"path/filepath"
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
		{"antigravity binary name", rexBlock{Label: "agy", Fg: "antigravity", App: "antigravity", State: "working"}, true, "agy", "agy", "working"},
		{"startup dialog: no record yet", rexBlock{Label: "a", Fg: "claude"}, true, "claude", "a", "unknown"},
		{"error needs a look", rexBlock{Label: "a", Fg: "claude", State: "error"}, true, "claude", "a", "blocked"},
		{"a done record left after the agent ended", rexBlock{Label: "a", Fg: "zsh", App: "claude-code", State: "done"}, false, "", "", ""},
		{"plain shell", rexBlock{Label: "shell", Fg: "zsh"}, false, "", "", ""},
	}
	for _, tt := range tests {
		ag, ok := tt.b.agent("window:1", "")
		if ok != tt.ok || ag.Kind != tt.kind || ag.Name != tt.agent || ag.AgentStatus != tt.status {
			t.Errorf("%s: got ok=%v kind=%q name=%q status=%q", tt.name, ok, ag.Kind, ag.Name, ag.AgentStatus)
		}
	}
	// The name the agent was started with wins over the terminal's label, and
	// the terminal is both the tab and the pane of its window.
	ag, _ := rexBlock{ID: "block:1", Label: "claude", Fg: "claude"}.agent("window:1", "fix-login")
	if ag.Name != "fix-login" || ag.WorkspaceID != "window:1" || ag.TabID != "block:1" || ag.PaneID != "block:1" {
		t.Errorf("named agent: got %+v", ag)
	}
}

func TestNewMux(t *testing.T) {
	t.Setenv(BackendEnv, "")
	if got := New("", "s").Name(); got != "herdr" {
		t.Errorf("default: got %q", got)
	}
	if got := New("rex", "").Name(); got != "rex" {
		t.Errorf("config: got %q", got)
	}
	t.Setenv(BackendEnv, "rex")
	if got := New("herdr", "").Name(); got != "rex" {
		t.Errorf("env wins: got %q", got)
	}
}

// Each backend asks for its own program.
func TestInstalled(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", dir)
	if (Herdr{}).Installed() == nil || (Rex{}).Installed() == nil {
		t.Fatal("nothing on PATH, yet a backend is installed")
	}
	for _, name := range []string{"herdr", "rex"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := (Herdr{}).Installed(); err != nil {
		t.Error(err)
	}
	if err := (Rex{}).Installed(); err != nil {
		t.Error(err)
	}
}
