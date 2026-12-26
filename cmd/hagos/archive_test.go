package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/sent"
	"github.com/haplydev/hagos/internal/transcripts"
	"github.com/haplydev/hagos/internal/usage"
)

// archiveEnv is a worktree with a commit and an .hagos folder, and a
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
		".hagos/task.json":         `{"kind":"prompt","text":"add b"}`,
		".hagos/pr.md":             "# Add b\n",
		".hagos/reviews/old.md":    "old review\n",
		".hagos/review.md":         "## 1. a finding\n",
		".hagos/self-review.md":    "- Callers: ok\n",
		".hagos/self-reviews/1.md": "- Callers: first\n",
		".hagos/destroy":           `{"not_before":1}`,
		".hagos/uploads/big.png":   strings.Repeat("x", archiveFileMax+1),
		".hagos/review.md.123.tmp": "half written",
	}
	for name, text := range files {
		if err := git.WriteIn(wt, name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	secret := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secret, []byte("secret"), 0o600)
	if err := os.Symlink(secret, filepath.Join(wt, ".hagos", "link.md")); err != nil {
		t.Fatal(err)
	}
	r, _ := git.Find(wt)
	return &target{repo: r, cfg: config.Default(), path: wt, branch: r.Branch}, wt
}

func TestRemoveWorktreeArchives(t *testing.T) {
	tg, wt := archiveEnv(t)
	tg.savedWork = "refs/hagos/destroyed/feat-1"
	git.WriteIn(wt, learnedFile, []byte("- make check runs the same checks as CI\n"), 0o644)
	sent.Record(wt, sent.FromFeedback, "People left comments on your pull request")
	writeLines(t, filepath.Join(usage.ClaudeLogDir(wt), "s.jsonl"),
		claudeUser("2026-12-01T10:00:00Z", "add b"),
		claudeUser("2026-12-01T10:01:00Z", "People left comments on your pull request"),
		claudeUser("2026-12-01T10:02:00Z", "no, \x1b[31mput b in its own folder"))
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
	if rec.Name != "feat" || rec.Branch != "you/feat" || rec.Why != "destroy --force" || rec.SavedWork != "refs/hagos/destroyed/feat-1" {
		t.Errorf("record: %+v", rec)
	}
	if rec.Work.CommitCount != 1 || len(rec.Work.Commits) != 1 || rec.Work.Commits[0].Subject != "add b" {
		t.Errorf("work: %+v", rec.Work)
	}
	if rec.Task == nil || rec.Task.Text != "add b" {
		t.Errorf("task: %+v", rec.Task)
	}
	want := []string{"learned.md", "pr.md", "review.md", "reviews/old.md", "self-review.md", "self-reviews/1.md", "sent.jsonl", "task.json"}
	if !slices.Equal(rec.Files, want) {
		t.Errorf("files %v, want %v (no destroy request, link, temp file or big file)", rec.Files, want)
	}
	if want := []string{"review.md", "reviews/old.md", "self-review.md", "self-reviews/1.md"}; !slices.Equal(rec.Reviews, want) {
		t.Errorf("reviews %v, want %v", rec.Reviews, want)
	}
	if len(rec.Skipped) != 1 || !strings.HasPrefix(rec.Skipped[0], "uploads/big.png (") {
		t.Errorf("skipped %v, want the big upload", rec.Skipped)
	}
	if data, _ := os.ReadFile(filepath.Join(rec.Dir, archiveFilesDir, "reviews", "old.md")); string(data) != "old review\n" {
		t.Errorf("reviews/old.md is %q", data)
	}
	if len(rec.YourMessages) != 1 || !strings.HasPrefix(rec.YourMessages[0].Text, "no, ") || rec.YourMessages[0].At == nil {
		t.Errorf("your messages: %+v, want only the one you typed", rec.YourMessages)
	}
	// The session log is copied, and the copy outlives the harness's.
	log := filepath.Join(usage.ClaudeLogDir(wt), "s.jsonl")
	if len(rec.Transcripts) != 1 || !strings.HasPrefix(rec.Transcripts[0], transcripts.Dir()) {
		t.Fatalf("transcripts %v, want the copy of %s", rec.Transcripts, log)
	}
	src, _ := os.ReadFile(log)
	if cp, _ := os.ReadFile(rec.Transcripts[0]); len(src) == 0 || string(cp) != string(src) {
		t.Errorf("the copy is %q, want %q", cp, src)
	}
	show := new(strings.Builder)
	printArchived(show, rec)
	if !strings.Contains(show.String(), "your messages:\n  ") || !strings.Contains(show.String(), "no, [31mput b in its own folder") {
		t.Errorf("archive show:\n%s", show)
	}
	if !strings.Contains(show.String(), "session logs (Hagos' copies, kept for good):\n  "+config.Tilde(rec.Transcripts[0])) {
		t.Errorf("archive show does not name the copy:\n%s", show)
	}
	if data, _ := os.ReadFile(filepath.Join(rec.Dir, archiveFilesDir, "learned.md")); !strings.Contains(string(data), "make check") {
		t.Errorf("learned.md is %q", data)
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

// Reviews go in first, so uploads can not push them out of a full archive.
func TestArchiveKeepsReviewsWhenFull(t *testing.T) {
	wt := t.TempDir()
	chunk := strings.Repeat("x", archiveFileMax)
	for i := range archiveTotalMax/archiveFileMax + 1 {
		git.WriteIn(wt, fmt.Sprintf(".hagos/a-upload-%d.png", i), []byte(chunk), 0o644)
	}
	git.WriteIn(wt, ".hagos/self-review.md", []byte("- Callers: ok\n"), 0o644)
	git.WriteIn(wt, ".hagos/reviews/old.md", []byte("old\n"), 0o644)
	copied, skipped := copyHagosFiles(wt, filepath.Join(t.TempDir(), "files"))
	for _, f := range []string{"self-review.md", "reviews/old.md"} {
		if !slices.Contains(copied, f) {
			t.Errorf("%s left out; copied %v", f, copied)
		}
	}
	if len(skipped) == 0 {
		t.Error("nothing left out")
	}
	for _, f := range skipped {
		if !strings.HasPrefix(f, "a-upload-") || !strings.Contains(f, "the archive is full") {
			t.Errorf("left out %s, want only uploads", f)
		}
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

func TestArchiveCheckFixes(t *testing.T) {
	tg, wt := archiveEnv(t)
	bin := gitOnlyPath(t)
	t.Setenv("PATH", bin)
	gitOut(t, wt, "remote", "set-url", "origin", "https://github.com/o/r.git")
	const url = "https://github.com/o/r/pull/7"
	if err := (checkFixes{PR: url, Heads: []string{"old"}}).save(); err != nil {
		t.Fatal(err)
	}
	// Destroy can run before the watch sees the merge. Don't reset the
	// limit if GitHub is unreachable or the PR is still open.
	for _, state := range []string{"", "OPEN", "MERGED"} {
		if state != "" {
			script := fmt.Sprintf("#!/bin/sh\necho '[{\"state\":%q,\"url\":%q}]'\n", state, url)
			if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := archiveWorktree(tg, "claude", Task{}, "destroy"); err != nil {
			t.Fatal(err)
		}
		_, err := os.Stat(checkFixesFile(url))
		if state == "MERGED" && !os.IsNotExist(err) || state != "MERGED" && err != nil {
			t.Errorf("PR state %q: check history stat returned %v", state, err)
		}
	}
}

// Records stay for good; only what a failed archive left goes.
func TestCleanArchive(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	now := time.Now()
	mk := func(name string, age time.Duration) string {
		dir := filepath.Join(archiveRoot(), "repo", name)
		os.MkdirAll(dir, 0o700)
		os.Chtimes(dir, now.Add(-age), now.Add(-age))
		return dir
	}
	old := mk("a-20250101-000000", 3*365*24*time.Hour)
	keep := mk("b-20261201-000000", 24*time.Hour)
	tmpOld := mk(".tmp-1", 2*time.Hour)
	tmpNew := mk(".tmp-2", time.Minute) // another removal writes it right now
	cleanArchive(now)
	for dir, want := range map[string]bool{old: true, keep: true, tmpOld: false, tmpNew: true} {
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
		LastReply: &infoReply{Text: "Done.\x1b]0;evil\x07"}, Files: []string{"pr.md", "review.md"}, Reviews: []string{"review.md"}}
	data, _ := json.Marshal(rec)
	os.WriteFile(filepath.Join(dir, archiveRecord), data, 0o600)

	a := &app{}
	out := captureStdout(t, func() {
		if err := a.archiveCmd([]string{"show", "eng-1"}); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(out, "reviews:\n") || !strings.Contains(out, filepath.Join(dir, archiveFilesDir, "review.md")) {
		t.Errorf("show has no reviews:\n%s", out)
	}
	out = captureStdout(t, func() {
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

	// Another repo has a newer eng-1: in myapp, show takes myapp's.
	other := filepath.Join(archiveRoot(), "other", "eng-1-20261207-120000")
	os.MkdirAll(other, 0o700)
	data, _ = json.Marshal(archived{Name: "eng-1", Repo: "other", Why: "destroy", Removed: rec.Removed.Add(24 * time.Hour)})
	os.WriteFile(filepath.Join(other, archiveRecord), data, 0o600)
	a.r = &git.Repo{Name: "myapp"}
	out = captureStdout(t, func() { _ = a.archiveCmd([]string{"show", "eng-1"}) })
	if !strings.Contains(out, "gc: PR #4 merged") {
		t.Errorf("show eng-1 in myapp took the other repo's:\n%s", out)
	}
	a.r = nil
	out = captureStdout(t, func() { _ = a.archiveCmd([]string{"show", "eng-1"}) })
	if !strings.Contains(out, "repo:     other") {
		t.Errorf("show eng-1 outside a repo, want the newest:\n%s", out)
	}
	os.RemoveAll(filepath.Dir(other))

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

// archive show -o json has the text of learned.md, which lessons reads
// from any machine; at most learnedMax of it.
func TestArchiveShowLearned(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := filepath.Join(archiveRoot(), "myapp", "eng-1-20261206-120000")
	os.MkdirAll(filepath.Join(dir, archiveFilesDir), 0o700)
	write := func(learned string, files ...string) {
		data, _ := json.Marshal(archived{Name: "eng-1", Repo: "myapp", Files: files})
		os.WriteFile(filepath.Join(dir, archiveRecord), data, 0o600)
		os.WriteFile(filepath.Join(dir, archiveFilesDir, "learned.md"), []byte(learned), 0o600)
	}
	show := func() archivedShow {
		t.Helper()
		a := &app{o: options{output: "json"}}
		out := captureStdout(t, func() {
			if err := a.archiveCmd([]string{"show", "eng-1"}); err != nil {
				t.Error(err)
			}
		})
		var got archivedShow
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return got
	}
	write("- make check runs CI's checks\n", "learned.md")
	if got := show(); got.Learned != "- make check runs CI's checks\n" || got.Name != "eng-1" {
		t.Errorf("show -o json = %+v", got)
	}
	// Not in files: it was not archived (it came later, by hand).
	write("- x\n")
	if got := show(); got.Learned != "" {
		t.Errorf("learned = %q, want none", got.Learned)
	}
	long := strings.Repeat("- a line of thirty characters\n", learnedMax/30+10)
	write(long, "learned.md")
	if got := show(); len(got.Learned) > learnedMax || !strings.HasSuffix(got.Learned, "characters\n") {
		t.Errorf("long learned.md: %d bytes, ends %q", len(got.Learned), got.Learned[len(got.Learned)-20:])
	}
}

// archive show eng-1@<this machine> is this machine's archive.
func TestArchiveShowRoute(t *testing.T) {
	t.Setenv("HAGOS_MACHINE", "mac")
	a := &app{o: options{args: []string{"archive", "show", "eng-1@mac"}}, cfg: config.Default()}
	a.cfg.Machines = map[string]config.MachineConfig{"vm-1": {Target: "vm-1"}}
	if routed, err := a.route([]string{"archive", "show", "eng-1@mac"}); routed || err != nil || a.o.args[2] != "eng-1" {
		t.Errorf("route = %v, %v, args %v; want eng-1 here", routed, err, a.o.args)
	}
	a.o.args = []string{"archive", "show", "eng-1@nope"}
	if routed, err := a.route(a.o.args); !routed || err == nil || !strings.Contains(err.Error(), "no machine called") {
		t.Errorf("route = %v, %v; want no such machine", routed, err)
	}
}
