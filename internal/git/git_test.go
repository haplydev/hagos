package git

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/testgit"
)

func TestMain(m *testing.M) {
	done := testgit.Fast("")
	code := m.Run()
	done()
	os.Exit(code)
}

func TestGitHubHTTPS(t *testing.T) {
	if got := GitHubHTTPS("git@github.com:o/r.git"); got != "https://github.com/o/r.git" {
		t.Error(got)
	}
	if got := GitHubHTTPS("ssh://git@github.com/o/r.git"); got != "https://github.com/o/r.git" {
		t.Error(got)
	}
	if got := GitHubHTTPS("git@gitlab.com:o/r.git"); got != "git@gitlab.com:o/r.git" {
		t.Error(got)
	}
}

func TestGitHubSlug(t *testing.T) {
	for in, want := range map[string]string{
		"git@github.com:haplydev/hagos.git":            "haplydev/hagos",
		"https://github.com/haplydev/hagos.git":        "haplydev/hagos",
		"https://github.com/haplydev/hagos/":           "haplydev/hagos",
		"ssh://git@github.com/haplydev/hagos":          "haplydev/hagos",
		"git@gitlab.com:haplydev/hagos.git":            "",
		"https://github.com/haplydev/hagos/extra/path": "",
	} {
		if got := GitHubSlug(in); got != want {
			t.Errorf("GitHubSlug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestOwnerName(t *testing.T) {
	if got := OwnerName("/Users/me/dev/github.com/haplydev/hagos"); got != "haplydev/hagos" {
		t.Errorf("OwnerName = %q", got)
	}
}

func TestWorktreeFSBlocksSymlinkEscape(t *testing.T) {
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	wt := t.TempDir()
	if err := os.Symlink(secret, filepath.Join(wt, ".env")); err != nil {
		t.Fatal(err)
	}
	if err := WriteIn(wt, ".env", []byte("overwrite"), 0o644); err == nil {
		t.Fatal("WriteIn followed symlink outside worktree")
	}
	if _, err := ReadIn(wt, ".env"); err == nil {
		t.Fatal("ReadIn followed symlink outside worktree")
	}
	data, _ := os.ReadFile(secret)
	if string(data) != "keep" {
		t.Errorf("outside file changed to %q", data)
	}
}

func TestAgentStarted(t *testing.T) {
	dir := t.TempDir()
	if _, ok := AgentStarted(dir); ok {
		t.Error("empty dir should not have AgentStarted")
	}
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := AgentStarted(dir); ok {
		t.Error("main checkout (.git dir) should not have AgentStarted")
	}
	wt := t.TempDir()
	gitFile := filepath.Join(wt, ".git")
	if err := os.WriteFile(gitFile, []byte("gitdir: /x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t1 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	_ = os.Chtimes(gitFile, t1, t1)
	if got, ok := AgentStarted(wt); !ok || !got.Equal(t1) {
		t.Errorf("from .git: got %v %v, want %v", got, ok, t1)
	}
	if err := WriteIn(wt, TaskFile, []byte("ENG-1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t2 := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	_ = os.Chtimes(filepath.Join(wt, TaskFile), t2, t2)
	if got, ok := AgentStarted(wt); !ok || !got.Equal(t2) {
		t.Errorf("from task file: got %v %v, want %v", got, ok, t2)
	}
}
