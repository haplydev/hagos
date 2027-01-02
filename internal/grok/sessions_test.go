package grok

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSessionFolders(t *testing.T) {
	t.Setenv("GROK_HOME", t.TempDir())
	long := "/dev/" + strings.Repeat("worktree/", 36) + "app"
	root := filepath.Join(os.Getenv("GROK_HOME"), "sessions", "app-f00d")
	session := filepath.Join(root, "one")
	if err := os.MkdirAll(session, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".cwd"), []byte(long+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if Exists(long, "one", nil) {
		t.Fatal("a folder without a summary is not resumable")
	}
	if err := os.WriteFile(filepath.Join(session, "summary.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !Exists(long, "one", nil) || Exists(long+"2", "one", nil) || Exists(long, "one", map[string]string{"GROK_HOME": t.TempDir()}) {
		t.Fatal("matched the wrong session")
	}
	if got := Files(long, "updates.jsonl"); !slices.Equal(got, []string{filepath.Join(session, "updates.jsonl")}) {
		t.Fatalf("files: %q", got)
	}
}
