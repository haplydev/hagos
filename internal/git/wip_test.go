package git

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// The work of one clone, committed or not, comes back in another from the
// wip ref on origin (#167).
func TestWipRoundTrip(t *testing.T) {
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
	a, b := filepath.Join(root, "a"), filepath.Join(root, "b")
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
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run(root, "init", "--quiet", "--bare", "-b", "main", origin)
	run(root, "clone", "--quiet", origin, a)
	write(filepath.Join(a, "keep.txt"), "keep\n")
	write(filepath.Join(a, "gone.txt"), "gone\n")
	run(a, "add", ".")
	run(a, "commit", "--quiet", "-m", "base")
	run(a, "push", "--quiet", "origin", "main")
	run(a, "switch", "--quiet", "-c", "you/eng-1")
	write(filepath.Join(a, "keep.txt"), "keep, committed\n")
	run(a, "commit", "--quiet", "-am", "on the branch")

	// Work not committed: a change, a new file, a removed file, an
	// ignored task file, and something staged.
	write(filepath.Join(a, "keep.txt"), "keep, committed, and more\n")
	write(filepath.Join(a, "new.txt"), "new\n")
	write(filepath.Join(a, ".hagos", "task"), "the task\n")
	write(filepath.Join(a, ".git", "info", "exclude"), ".hagos/\n")
	if err := os.Remove(filepath.Join(a, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(a, "staged.txt"), "staged\n")
	run(a, "add", "staged.txt")
	status := run(a, "status", "--porcelain")

	wip, err := WipCommit(a, "wip", []string{".hagos/task"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := run(a, "status", "--porcelain"); got != status {
		t.Fatalf("WipCommit changed the worktree or index:\n%s\nwas\n%s", got, status)
	}
	if again, _ := WipCommit(a, "wip", []string{".hagos/task"}, nil); again.Tree != wip.Tree {
		t.Fatal("the same work gave another tree")
	}
	ref := WipRef("box", "you/eng-1")
	if err := PushWip(a, wip.Commit, ref); err != nil {
		t.Fatal(err)
	}
	list, err := ListWip(a)
	if err != nil || len(list) != 1 || list[0].Machine != "box" || list[0].Branch != "you/eng-1" || list[0].Commit != wip.Commit {
		t.Fatalf("ListWip = %+v, %v", list, err)
	}

	// Another machine: the branch from the commits, the rest as changes.
	run(root, "clone", "--quiet", origin, b)
	commit, when, err := FetchWip(b, ref)
	if err != nil || commit != wip.Commit || when.IsZero() {
		t.Fatalf("FetchWip = %s %v %v", commit, when, err)
	}
	run(b, "switch", "--quiet", "-c", "you/eng-1", commit+"^")
	if err := ApplyWip(b, commit); err != nil {
		t.Fatal(err)
	}
	for f, want := range map[string]string{"keep.txt": "keep, committed, and more\n", "new.txt": "new\n", "staged.txt": "staged\n", ".hagos/task": "the task\n"} {
		if data, _ := os.ReadFile(filepath.Join(b, f)); string(data) != want {
			t.Errorf("%s = %q, want %q", f, data, want)
		}
	}
	if _, err := os.Stat(filepath.Join(b, "gone.txt")); !os.IsNotExist(err) {
		t.Error("gone.txt came back")
	}
	if got := run(b, "log", "-1", "--format=%s"); got != "on the branch" {
		t.Errorf("HEAD is %q, want the branch's last commit", got)
	}

	if err := DeleteWip(a, ref); err != nil {
		t.Fatal(err)
	}
	if err := DeleteWip(a, ref); err != nil {
		t.Fatalf("deleting a ref that is gone: %v", err)
	}
	if list, _ := ListWip(a); len(list) != 0 {
		t.Fatalf("after delete: %+v", list)
	}

	// Work pushed before the rename, by a machine that may be gone: still
	// listed, and it can be deleted.
	old := OldWipPrefix + "vm-1/you/eng-1"
	if err := PushWip(a, wip.Commit, old); err != nil {
		t.Fatal(err)
	}
	list, err = ListWip(a)
	if err != nil || len(list) != 1 || list[0].Ref != old || list[0].Machine != "vm-1" || list[0].Branch != "you/eng-1" {
		t.Fatalf("old ref: ListWip = %+v, %v", list, err)
	}
	if err := DeleteWip(a, old); err != nil {
		t.Fatal(err)
	}
	if list, _ := ListWip(a); len(list) != 0 {
		t.Fatalf("after deleting the old ref: %+v", list)
	}
}

// PushURLs are where git push goes, not where fetch reads: the pushurls,
// with pushInsteadOf applied, or the url when there is no pushurl.
// With a newer time, git would miss an edit from the same second as the index.
func TestCopyIndexKeepsTime(t *testing.T) {
	dir, dst := t.TempDir(), filepath.Join(t.TempDir(), "index")
	if err := CopyIndex(dir, dst); err == nil {
		t.Error("copied an index from a folder with no repo")
	}
	for _, args := range [][]string{{"init", "--quiet"}, {"add", "-A"}} {
		if err := os.WriteFile(filepath.Join(dir, "a"), []byte("a"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Run(dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	src := filepath.Join(dir, ".git", "index")
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(src, old, old); err != nil {
		t.Fatal(err)
	}

	if err := CopyIndex(dir, dst); err != nil {
		t.Fatal(err)
	}

	want, _ := os.ReadFile(src)
	got, _ := os.ReadFile(dst)
	info, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) || info.ModTime().Unix() != old.Unix() {
		t.Errorf("copy of %v: %d bytes from %v, want %d", old, len(got), info.ModTime(), len(want))
	}
}

func TestPushURLs(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if _, err := Run(dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	run("init", "-q")
	if _, err := PushURLs(dir, "origin"); err == nil {
		t.Error("no origin: no error")
	}
	run("remote", "add", "origin", "git@github.com:acme/a.git")
	check := func(want ...string) {
		t.Helper()
		got, err := PushURLs(dir, "origin")
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("PushURLs = %q, %v; want %q", got, err, want)
		}
	}
	check("git@github.com:acme/a.git")
	run("config", "url.git@github.com:acme/b.git.pushInsteadOf", "git@github.com:acme/a.git")
	check("git@github.com:acme/b.git")
	run("config", "remote.origin.pushurl", "git@github.com:acme/c.git")
	run("config", "--add", "remote.origin.pushurl", "git@github.com:acme/d.git")
	check("git@github.com:acme/c.git", "git@github.com:acme/d.git")
}
