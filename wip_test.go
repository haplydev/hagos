package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hanse/agentctl/internal/git"
)

// Work pushed by a machine that is gone starts again in another clone:
// the branch from its commits, the rest as changes that are not committed,
// and the task it was started with (#167).
func TestResumeFromWip(t *testing.T) {
	_, wt, run := worktreeConfigEnv(t)
	os.WriteFile(filepath.Join(wt, "b.txt"), []byte("b\n"), 0o644)
	run(wt, "add", "b.txt")
	run(wt, "commit", "-qm", "on the branch")
	os.WriteFile(filepath.Join(wt, "a.txt"), []byte("a, changed\n"), 0o644)
	os.WriteFile(filepath.Join(wt, "c.txt"), []byte("c\n"), 0o644)
	os.MkdirAll(filepath.Join(wt, ".agentctl"), 0o755)
	os.WriteFile(filepath.Join(wt, taskJSONFile), []byte(`{"kind":"prompt","text":"fix the login","labels":{"team":"web"}}`+"\n"), 0o644)
	os.WriteFile(filepath.Join(wt, contextFile), []byte("private\n"), 0o600)
	w, err := git.WipCommit(wt, "wip", wipExtra(wt), wipNever)
	if err != nil {
		t.Fatal(err)
	}
	ref := git.WipRef("box", "you/feat")
	if err := git.PushWip(wt, w.Commit, ref); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(wt, "show", w.Commit+":"+contextFile); err == nil {
		t.Error("the private context went to origin")
	}

	// Another machine: a clone of origin.
	origin, _ := git.Run(wt, "remote", "get-url", "origin")
	other := filepath.Join(t.TempDir(), "repo")
	run(filepath.Dir(other), "clone", "-q", origin, other)
	r, err := git.Find(other)
	if err != nil {
		t.Fatal(err)
	}
	commit, _, err := git.FetchWip(r.Primary, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got := wipTaskArgs(r.Primary, commit); !slices.Equal(got, []string{"--label=team=web", "--", "fix the login"}) {
		t.Errorf("task args = %q", got)
	}

	o := startOptions(t, "-b", "you/feat", "--wip", ref)
	cfg, err := o.startConfig(r)
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("stop at herdr")
	a := &app{o: o, r: r, cfg: cfg, h: openMux{err: stop}}
	captureStdout(t, func() { err = a.launch(Task{}) })
	if !errors.Is(err, stop) {
		t.Fatalf("launch: %v", err)
	}
	path := filepath.Join(r.Primary, ".worktrees", "feat")
	for f, want := range map[string]string{"a.txt": "a, changed\n", "b.txt": "b\n", "c.txt": "c\n"} {
		if data, _ := os.ReadFile(filepath.Join(path, f)); string(data) != want {
			t.Errorf("%s = %q, want %q", f, data, want)
		}
	}
	if log, _ := git.Run(path, "log", "-1", "--format=%s"); log != "on the branch" {
		t.Errorf("HEAD = %q", log)
	}
	if status, _ := git.Run(path, "status", "--porcelain"); !strings.Contains(status, "M a.txt") || !strings.Contains(status, "?? c.txt") {
		t.Errorf("status:\n%s", status)
	}
	if note := a.resumeNote(); !strings.Contains(note, "started on box") {
		t.Errorf("note = %q", note)
	}

	// The start failed (at herdr): the work is still on origin.
	if found, err := git.ListWip(r.Primary); err != nil || len(found) != 1 {
		t.Fatalf("after a failed start, on origin: %v %v", found, err)
	}
	// The branch has a worktree here now: --wip is refused, not ignored.
	captureStdout(t, func() { err = a.launch(Task{}) })
	if err == nil || !strings.Contains(err.Error(), "has a worktree here already") {
		t.Errorf("launch into a worktree that is there: %v", err)
	}

	// The branch is there now, at the same commits: it is taken as it is.
	if _, err := wipBranch(r.Primary, "you/feat", ref); err != nil {
		t.Errorf("again: %v", err)
	}
}

// -n only shows what would happen: the work stays on origin.
func TestResumeDryRunKeepsWip(t *testing.T) {
	_, wt, run := worktreeConfigEnv(t)
	run(wt, "checkout", "-q", "-b", "you/dry")
	os.WriteFile(filepath.Join(wt, "d.txt"), []byte("d\n"), 0o644)
	w, err := git.WipCommit(wt, "wip", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ref := git.WipRef("box", "you/dry")
	if err := git.PushWip(wt, w.Commit, ref); err != nil {
		t.Fatal(err)
	}
	r, err := git.Find(wt)
	if err != nil {
		t.Fatal(err)
	}
	o := startOptions(t, "-n", "-b", "you/dry2", "--wip", ref)
	cfg, err := o.startConfig(r)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{o: o, r: r, cfg: cfg, h: openMux{err: errors.New("no herdr")}}
	captureStdout(t, func() { err = a.launch(Task{}) })
	if err != nil {
		t.Fatalf("launch -n: %v", err)
	}
	if found, err := git.ListWip(r.Primary); err != nil || len(found) != 1 {
		t.Fatalf("after -n, on origin: %v %v", found, err)
	}
}

func TestResumeFlags(t *testing.T) {
	got := resumeFlags([]string{"--on", "vm", "resume", "eng-1", "-H", "codex", "--force"}, "eng-1")
	if want := []string{"--on", "vm", "-H", "codex"}; !slices.Equal(got, want) {
		t.Errorf("resumeFlags = %q, want %q", got, want)
	}
}

// A repo not on GitHub is not public, and gh is not asked.
func TestIsPublicNotGitHub(t *testing.T) {
	_, wt, _ := worktreeConfigEnv(t)
	if public, err := isPublic(wt); err != nil || public {
		t.Errorf("isPublic = %v, %v", public, err)
	}
}
