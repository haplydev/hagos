package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// After a merge on origin, PullBranch fast-forwards the local branch, and
// never loses or moves what is only local.
func TestPullBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@t")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@t")
	root := t.TempDir()
	origin := filepath.Join(root, "origin.git")
	other := filepath.Join(root, "other") // someone who merges on origin
	run := func(dir string, args ...string) string {
		t.Helper()
		out, err := Run(dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run(root, "init", "--quiet", "--bare", "-b", "main", origin)
	run(root, "clone", "--quiet", origin, other)
	write(filepath.Join(other, "a.txt"), "a\n")
	write(filepath.Join(other, "b.txt"), "b\n")
	run(other, "add", ".")
	run(other, "commit", "--quiet", "-m", "base")
	run(other, "push", "--quiet", "origin", "main")
	merge := func(file, text string) string {
		t.Helper()
		write(filepath.Join(other, file), text)
		run(other, "commit", "--quiet", "-am", "merged "+file)
		run(other, "push", "--quiet", "origin", "main")
		return run(other, "rev-parse", "HEAD")
	}
	clone := func(name string) *Repo {
		t.Helper()
		dir := filepath.Join(root, name)
		run(root, "clone", "--quiet", origin, dir)
		r, err := Find(dir)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	pull := func(r *Repo, branch string) bool {
		t.Helper()
		moved, err := r.PullBranch(branch)
		if err != nil {
			t.Fatalf("%s: %v", filepath.Base(r.Primary), err)
		}
		return moved
	}
	at := func(r *Repo) string { return run(r.Primary, "rev-parse", "refs/heads/main") }

	// Checked out in the main checkout, with a change of its own in
	// another file: it moves, the change stays. The empty branch is
	// origin's default one.
	co := clone("checked-out")
	write(filepath.Join(co.Primary, "b.txt"), "mine\n")
	want := merge("a.txt", "a, merged\n")
	if !pull(co, "") || at(co) != want {
		t.Fatalf("main at %s, want %s", at(co), want)
	}
	if data, _ := os.ReadFile(filepath.Join(co.Primary, "a.txt")); string(data) != "a, merged\n" {
		t.Errorf("a.txt is %q, the merge is not in the checkout", data)
	}
	if data, _ := os.ReadFile(filepath.Join(co.Primary, "b.txt")); string(data) != "mine\n" {
		t.Errorf("b.txt is %q, the uncommitted change is lost", data)
	}
	// Twice: nothing new.
	if pull(co, "main") {
		t.Error("moved again with nothing new")
	}

	// A change of its own in the file the merge changed: git refuses, and
	// main and the change stay.
	before := at(co)
	write(filepath.Join(co.Primary, "a.txt"), "mine too\n")
	merge("a.txt", "a, merged again\n")
	if moved, err := co.PullBranch("main"); err == nil || moved || at(co) != before {
		t.Errorf("moved=%v err=%v, main at %s: want an error and main at %s", moved, err, at(co), before)
	}
	if data, _ := os.ReadFile(filepath.Join(co.Primary, "a.txt")); string(data) != "mine too\n" {
		t.Errorf("a.txt is %q, the uncommitted change is lost", data)
	}

	// Commits only main here has: not moved, and the error says so.
	dv := clone("diverged")
	run(dv.Primary, "commit", "--quiet", "--allow-empty", "-m", "local only")
	before = at(dv)
	merge("b.txt", "b, merged\n")
	if moved, err := dv.PullBranch("main"); err == nil || moved || !strings.Contains(err.Error(), "commits origin does not have") || at(dv) != before {
		t.Errorf("moved=%v err=%v: want the diverged error and main kept", moved, err)
	}
	// Only commits of its own, origin has nothing new: no error.
	run(dv.Primary, "reset", "--quiet", "--hard", "origin/main")
	run(dv.Primary, "commit", "--quiet", "--allow-empty", "-m", "local only")
	if pull(dv, "main") {
		t.Error("moved a branch that is ahead of origin")
	}

	// The main checkout is on another branch: main moves all the same,
	// and the checkout stays where it is.
	ob := clone("other-branch")
	run(ob.Primary, "switch", "--quiet", "-c", "you/feature")
	head := run(ob.Primary, "rev-parse", "HEAD")
	want = merge("a.txt", "a, from the other branch case\n")
	if !pull(ob, "main") || at(ob) != want {
		t.Errorf("main at %s, want %s", at(ob), want)
	}
	if run(ob.Primary, "rev-parse", "HEAD") != head || run(ob.Primary, "symbolic-ref", "--short", "HEAD") != "you/feature" {
		t.Error("the checkout moved")
	}

	// main checked out in a linked worktree is that worktree's: left alone.
	lw := clone("linked")
	run(lw.Primary, "switch", "--quiet", "-c", "you/x")
	run(lw.Primary, "worktree", "add", "--quiet", filepath.Join(root, "linked-main"), "main")
	before = at(lw)
	merge("b.txt", "b, linked case\n")
	if pull(lw, "main") || at(lw) != before {
		t.Error("moved main that a linked worktree has checked out")
	}

	// No such local branch, and no origin: nothing to do.
	if pull(lw, "develop") {
		t.Error("moved a branch that does not exist")
	}
	run(lw.Primary, "remote", "remove", "origin")
	if pull(lw, "main") {
		t.Error("moved without an origin")
	}
}
