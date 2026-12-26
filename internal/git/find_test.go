package git

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// findRepo makes a repo with one commit on main, and gives its folder and a
// func that runs git in a folder.
func findRepo(t *testing.T) (string, func(dir string, args ...string)) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}

	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	for _, who := range []string{"AUTHOR", "COMMITTER"} {
		t.Setenv("GIT_"+who+"_NAME", "t")
		t.Setenv("GIT_"+who+"_EMAIL", "t@t")
	}
	run := func(dir string, args ...string) {
		t.Helper()
		if _, err := Run(dir, args...); err != nil {
			t.Fatal(err)
		}
	}

	// git gives the real path; on a Mac the temp folder is behind a link.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "app")
	run(root, "init", "--quiet", "-b", "main", repo)
	run(repo, "commit", "--quiet", "--allow-empty", "-m", "base")
	return repo, run
}

func TestFind(t *testing.T) {
	repo, run := findRepo(t)
	root := filepath.Dir(repo)
	path := func(name string) string { return filepath.Join(root, name) }

	run(repo, "worktree", "add", "--quiet", "-b", "you/x", path("linked"))
	if err := os.Mkdir(path("linked/sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	run(repo, "worktree", "add", "--quiet", "--detach", path("detached"))
	run(repo, "worktree", "add", "--quiet", "-b", "same", path("same"))
	run(repo, "tag", "same")
	run(repo, "worktree", "add", "--quiet", "-b", "line", path("two\nlines"))
	run(root, "init", "--quiet", "-b", "main", path("empty"))

	// A branch called HEAD makes the name HEAD mean two things.
	run(root, "init", "--quiet", "-b", "main", path("odd"))
	run(path("odd"), "commit", "--quiet", "--allow-empty", "-m", "base")
	run(path("odd"), "update-ref", "refs/heads/HEAD", "HEAD")

	for _, c := range []struct {
		name, dir string
		want      Repo
	}{
		{"main checkout", repo, Repo{repo, repo, "app", "main"}},
		{"folder in a worktree", path("linked/sub"), Repo{path("linked"), repo, "app", "you/x"}},
		{"detached", path("detached"), Repo{path("detached"), repo, "app", ""}},
		{"a tag with the branch's name", path("same"), Repo{path("same"), repo, "app", "heads/same"}},
		{"a newline in the path", path("two\nlines"), Repo{path("two\nlines"), repo, "app", "line"}},
		{"no commit yet", path("empty"), Repo{path("empty"), path("empty"), "empty", "main"}},
		{"a branch called HEAD", path("odd"), Repo{path("odd"), path("odd"), "odd", "main"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := Find(c.dir)
			if err != nil {
				t.Fatal(err)
			}

			if *got != c.want {
				t.Errorf("got %+v\nwant %+v", *got, c.want)
			}
		})
	}
}

func TestFindNoRepo(t *testing.T) {
	repo, run := findRepo(t)
	root := filepath.Dir(repo)
	run(root, "init", "--quiet", "--bare", filepath.Join(root, "bare.git"))

	for _, dir := range []string{root, filepath.Join(root, "gone"), filepath.Join(root, "bare.git"), filepath.Join(repo, ".git")} {
		if r, err := Find(dir); err == nil || err.Error() != "not inside a git repository" {
			t.Errorf("%s: got %+v, %v", dir, r, err)
		}
	}
}

// The watch service calls Find hundreds of times a minute, so it starts git
// once, not once for each thing it asks.
func TestFindStartsGitOnce(t *testing.T) {
	repo, _ := findRepo(t)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}

	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	script := fmt.Sprintf("#!/bin/sh\necho x >> %s\nexec %s \"$@\"\n", shellQuote(log), shellQuote(git))
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	for _, dir := range []string{repo, filepath.Dir(repo)} {
		_ = os.Remove(log)
		_, _ = Find(dir)

		data, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(data), "x"); n != 1 {
			t.Errorf("%s: git started %d times, want 1", dir, n)
		}
	}
}

func TestHasWorktrees(t *testing.T) {
	repo, run := findRepo(t)
	plain, linked := t.TempDir(), filepath.Join(t.TempDir(), "linked")
	run(plain, "init", "--quiet")
	run(repo, "worktree", "add", "--quiet", "--detach", linked)

	for name, c := range map[string]struct {
		dir  string
		want bool
	}{
		"with a worktree":           {repo, true},
		"without":                   {plain, false},
		"a linked worktree itself":  {linked, true},
		"no repo: not known":        {t.TempDir(), true},
		"folder is gone: not known": {filepath.Join(plain, "gone"), true},
	} {
		if got := HasWorktrees(c.dir); got != c.want {
			t.Errorf("%s: HasWorktrees = %v, want %v", name, got, c.want)
		}
	}

	// Its folder is gone, but git still lists it.
	if err := os.RemoveAll(linked); err != nil {
		t.Fatal(err)
	}
	if !HasWorktrees(repo) {
		t.Error("a worktree whose folder is gone does not count")
	}
}
