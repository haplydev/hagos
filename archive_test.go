package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/git"
)

// archiveEnv is a worktree with a commit and an .agentctl folder, and a
// target for it.
func archiveEnv(t *testing.T) (*target, string) {
	t.Helper()
	_, wt, run := worktreeConfigEnv(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", gitOnlyPath(t))
	os.WriteFile(filepath.Join(wt, "b.txt"), []byte("b\n"), 0o644)
	run(wt, "add", "b.txt")
	run(wt, "commit", "-qm", "add b")
	files := map[string]string{
		".agentctl/task.json":         `{"kind":"prompt","text":"add b"}`,
		".agentctl/pr.md":             "# Add b\n",
		".agentctl/reviews/old.md":    "old review\n",
		".agentctl/destroy":           `{"not_before":1}`,
		".agentctl/uploads/big.png":   strings.Repeat("x", archiveFileMax+1),
		".agentctl/review.md.123.tmp": "half written",
	}
	for name, text := range files {
		if err := git.WriteIn(wt, name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	secret := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secret, []byte("secret"), 0o600)
	if err := os.Symlink(secret, filepath.Join(wt, ".agentctl", "link.md")); err != nil {
		t.Fatal(err)
	}
	r, _ := git.Find(wt)
	return &target{repo: r, cfg: config.Default(), path: wt, branch: r.Branch}, wt
}

func TestRemoveWorktreeArchives(t *testing.T) {
	tg, wt := archiveEnv(t)
	tg.savedWork = "refs/agentctl/destroyed/feat-1"
	a := &app{h: gcMux{}}
	captureStdout(t, func() {
		if err := a.removeWorktree(tg, false, "destroy --force"); err != nil {
			t.Fatal(err)
		}
	})
	if config.DirExists(wt) {
		t.Fatal("the worktree is still there")
	}
	recs := loadArchive("")
	if len(recs) != 1 {
		t.Fatalf("%d archived, want 1", len(recs))
	}
	rec := recs[0]
	if rec.Name != "feat" || rec.Branch != "you/feat" || rec.Why != "destroy --force" || rec.SavedWork != "refs/agentctl/destroyed/feat-1" {
		t.Errorf("record: %+v", rec)
	}
	if rec.Work.CommitCount != 1 || len(rec.Work.Commits) != 1 || rec.Work.Commits[0].Subject != "add b" {
		t.Errorf("work: %+v", rec.Work)
	}
	if rec.Task == nil || rec.Task.Text != "add b" {
		t.Errorf("task: %+v", rec.Task)
	}
	want := []string{"pr.md", "reviews/old.md", "task.json"}
	if !slices.Equal(rec.Files, want) {
		t.Errorf("files %v, want %v (no destroy request, link, temp file or big file)", rec.Files, want)
	}
	if len(rec.Skipped) != 1 || !strings.HasPrefix(rec.Skipped[0], "uploads/big.png (") {
		t.Errorf("skipped %v, want the big upload", rec.Skipped)
	}
	if data, _ := os.ReadFile(filepath.Join(rec.Dir, archiveFilesDir, "reviews", "old.md")); string(data) != "old review\n" {
		t.Errorf("reviews/old.md is %q", data)
	}
	if info, err := os.Stat(rec.Dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the archive folder: %v %v, want only the user to read it", info.Mode(), err)
	}
	if entries, _ := os.ReadDir(filepath.Dir(rec.Dir)); len(entries) != 1 {
		t.Errorf("left behind: %v", entries)
	}
}

// When the worktree stays, a later destroy archives it again, so no record
// is left of a removal that did not happen.
func TestRemoveWorktreeFailedKeepsNoArchive(t *testing.T) {
	tg, wt := archiveEnv(t)
	broken := *tg.repo
	broken.Primary = t.TempDir() // not a repo: git worktree remove fails
	tg.repo = &broken
	a := &app{h: gcMux{}}
	captureStdout(t, func() {
		if err := a.removeWorktree(tg, false, "gc"); err == nil {
			t.Fatal("no error")
		}
	})
	if !config.DirExists(wt) {
		t.Fatal("the worktree is gone")
	}
	if recs := loadArchive(""); len(recs) != 0 {
		t.Errorf("archived %d, want none", len(recs))
	}
}

// A failed archive (a full disk) does not keep the worktree: its work is
// safe, only the record is missing.
func TestRemoveWorktreeWithoutArchive(t *testing.T) {
	tg, wt := archiveEnv(t)
	file := filepath.Join(t.TempDir(), "file")
	os.WriteFile(file, nil, 0o600)
	t.Setenv("XDG_STATE_HOME", file) // no folder can be made in it
	a := &app{h: gcMux{}}
	captureStdout(t, func() {
		if err := a.removeWorktree(tg, false, "destroy"); err != nil {
			t.Fatal(err)
		}
	})
	if config.DirExists(wt) {
		t.Error("the worktree is still there")
	}
}

// Two removals in the same second get a folder each.
func TestArchiveTwice(t *testing.T) {
	tg, _ := archiveEnv(t)
	one, err := archiveWorktree(tg, "claude", Task{}, "destroy")
	if err != nil {
		t.Fatal(err)
	}
	two, err := archiveWorktree(tg, "claude", Task{}, "destroy")
	if err != nil {
		t.Fatal(err)
	}
	if one == two {
		t.Fatalf("both in %s", one)
	}
	if got := len(loadArchive(tg.repo.Name)); got != 2 {
		t.Errorf("%d archived, want 2", got)
	}
}

func TestPruneArchive(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	now := time.Now()
	mk := func(name string, age time.Duration) string {
		dir := filepath.Join(archiveRoot(), "repo", name)
		os.MkdirAll(dir, 0o700)
		os.Chtimes(dir, now.Add(-age), now.Add(-age))
		return dir
	}
	old := mk("a-20250101-000000", (archiveDays+1)*24*time.Hour)
	keep := mk("b-20261201-000000", 24*time.Hour)
	tmpOld := mk(".tmp-1", 2*time.Hour)
	tmpNew := mk(".tmp-2", time.Minute) // another removal writes it right now
	pruneArchive(now)
	for dir, want := range map[string]bool{old: false, keep: true, tmpOld: false, tmpNew: true} {
		if config.DirExists(dir) != want {
			t.Errorf("%s there: %v, want %v", filepath.Base(dir), !want, want)
		}
	}
}

func TestArchiveCmd(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := filepath.Join(archiveRoot(), "myapp", "eng-1-20261206-120000")
	os.MkdirAll(dir, 0o700)
	rec := archived{Name: "eng-1", Repo: "myapp", Branch: "you/eng-1", Why: "gc: PR #4 merged",
		Removed: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC), PR: &archivedPR{Number: 4, State: "MERGED"},
		LastReply: &infoReply{Text: "Done.\x1b]0;evil\x07"}, Files: []string{"pr.md"}}
	data, _ := json.Marshal(rec)
	os.WriteFile(filepath.Join(dir, archiveRecord), data, 0o600)

	a := &app{}
	out := captureStdout(t, func() {
		if err := a.archiveCmd(nil); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(out, "eng-1-20261206-120000") || !strings.Contains(out, "#4 merged") {
		t.Errorf("list:\n%s", out)
	}
	for _, q := range []string{"eng-1", "you/eng-1", "myapp/eng-1-20261206-120000", "eng-1-20261206-120000"} {
		out = captureStdout(t, func() {
			if err := a.archiveCmd([]string{"show", q}); err != nil {
				t.Error(q, err)
			}
		})
		if !strings.Contains(out, "gc: PR #4 merged") || !strings.Contains(out, "pr.md") {
			t.Errorf("show %s:\n%s", q, out)
		}
		if strings.Contains(out, "\x1b") {
			t.Errorf("show %s printed an escape sequence from the reply", q)
		}
	}
	if err := a.archiveCmd([]string{"show", "nope"}); err == nil {
		t.Error("show nope: no error")
	}

	a.o.output = "json"
	out = captureStdout(t, func() {
		if err := a.archiveCmd([]string{"list"}); err != nil {
			t.Error(err)
		}
	})
	var got struct{ Archive []archived }
	if err := json.Unmarshal([]byte(out), &got); err != nil || len(got.Archive) != 1 || got.Archive[0].ID != "myapp/eng-1-20261206-120000" {
		t.Errorf("list -o json: %v\n%s", err, out)
	}

	// Nothing yet is a list, not null.
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	out = captureStdout(t, func() { _ = a.archiveCmd(nil) })
	if strings.TrimSpace(out) != "{\n  \"archive\": []\n}" {
		t.Errorf("empty list -o json: %s", out)
	}
}
