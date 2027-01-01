package testgit

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	done := Fast("")
	code := m.Run()
	done()
	os.Exit(code)
}

func git(t *testing.T, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// A copy is a repo of its own: its worktree and its origin are in the copy,
// it is clean, and a change in one does not show in the next.
func TestCopy(t *testing.T) {
	builds := 0
	build := func(dir string) {
		builds++
		repo, origin := filepath.Join(dir, "repo"), filepath.Join(dir, "origin.git")
		git(t, "init", "-q", "--bare", origin)
		git(t, "init", "-q", repo)
		if err := os.WriteFile(filepath.Join(repo, "a.sh"), []byte("echo a\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		git(t, "-C", repo, "add", ".")
		git(t, "-C", repo, "commit", "-qm", "first")
		git(t, "-C", repo, "remote", "add", "origin", origin)
		git(t, "-C", repo, "push", "-q", "-u", "origin", "main")
		git(t, "-C", repo, "worktree", "add", "-q", "-b", "feat", filepath.Join(repo, "wt"))
	}
	t.Setenv("GIT_COMMITTER_DATE", "2030-01-01T00:00:00Z")

	for range 2 {
		dst, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		Copy(t, "sample", dst, build)
		repo := filepath.Join(dst, "repo")
		wt := filepath.Join(repo, "wt")

		if got := git(t, "-C", wt, "rev-parse", "--show-toplevel"); got != wt {
			t.Errorf("the worktree is %s, want %s", got, wt)
		}
		if got := git(t, "-C", repo, "remote", "get-url", "origin"); got != filepath.Join(dst, "origin.git") {
			t.Errorf("origin is %s, want it in %s", got, dst)
		}
		if got := git(t, "-C", wt, "status", "--porcelain"); got != "" {
			t.Errorf("not clean: %s", got)
		}
		if got := git(t, "-C", repo, "log", "--format=%s %cs"); got != "first 2026-01-01" {
			t.Errorf("log = %q", got)
		}

		git(t, "-C", wt, "commit", "-q", "--allow-empty", "-m", "second")
		git(t, "-C", wt, "push", "-q", "origin", "HEAD:main")
	}

	if builds != 1 {
		t.Errorf("built %d times, want 1", builds)
	}
	if got := os.Getenv("GIT_COMMITTER_DATE"); got != "2030-01-01T00:00:00Z" {
		t.Errorf("GIT_COMMITTER_DATE is now %q", got)
	}
}

func TestFastGitIsFirst(t *testing.T) {
	for _, path := range []string{os.Getenv("PATH"), Path} {
		t.Setenv("PATH", path)
		if got := git(t, "config", "--system", "gc.auto"); got != "0" {
			t.Errorf("PATH %s: gc.auto = %q", path, got)
		}
	}
}
