package config

import (
	"os"
	"path/filepath"
	"testing"
)

// A share is found by the worktree's path through a symlink too, also once
// the worktree is gone (a destroy that failed on Tailscale, tried again).
func TestShareRecordSymlinkedPath(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	wtReal, wtLink := filepath.Join(real, "feat"), filepath.Join(link, "feat")
	if err := os.Mkdir(wtReal, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := SaveShare(ShareState{Path: wtLink, URL: "https://mac.tail1.ts.net:8443", Port: 8443, Backend: 3001}); err != nil {
		t.Fatal(err)
	}
	if _, ok := LoadShare(wtReal); !ok {
		t.Error("not found by the real path")
	}
	os.Remove(wtReal)
	if _, ok := LoadShare(wtLink); !ok {
		t.Error("not found once the worktree is gone")
	}
	if err := ForgetShare(wtReal); err != nil {
		t.Fatal(err)
	}
	if _, ok := LoadShare(wtLink); ok {
		t.Error("still there after ForgetShare")
	}
	if _, ok := LoadShare(filepath.Join(real, "other")); ok {
		t.Error("another worktree has a share")
	}
}
