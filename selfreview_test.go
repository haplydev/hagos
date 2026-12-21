package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
)

// selfReviewSetup is a worktree with one commit, for an author agent in
// workspace w1.
func selfReviewSetup(t *testing.T) (*target, func(dir string, args ...string)) {
	t.Helper()
	_, wt, run := gitRepoWithOrigin(t)
	os.WriteFile(filepath.Join(wt, "b.txt"), []byte("b\n"), 0o644)
	run(wt, "add", ".")
	run(wt, "commit", "-qm", "Add b")
	r, err := git.Find(wt)
	if err != nil {
		t.Fatal(err)
	}
	return &target{repo: r, cfg: config.Default(), path: r.Checkout, branch: r.Branch, ws: "w1"}, run
}

// ship asks the author to review its own change and waits for the file.
func TestSelfReviewAsksTheAuthor(t *testing.T) {
	tg, _ := selfReviewSetup(t)
	h := newPromptMux("idle")
	h.waits = []string{"working", "idle"}
	h.writeLog = func() {
		os.WriteFile(filepath.Join(tg.path, selfReviewFile), []byte("- Callers: checked ship and loop runs\n"), 0o644)
	}
	a := &app{h: h}
	captureStdout(t, func() {
		if err := a.selfReview(tg, reviewBase(tg)); err != nil {
			t.Fatal(err)
		}
	})
	if len(h.prompts) != 1 || !strings.HasPrefix(h.prompts[0], "w1:p1: ") {
		t.Fatalf("prompts = %v", h.prompts)
	}

	for _, want := range []string{
		"git diff ", "...HEAD", reviewChecklist,
		"for simplicity", "leftovers from earlier attempts",
		selfReviewFile, `"- Simpler:"`,
	} {
		if !strings.Contains(h.prompts[0], want) {
			t.Errorf("prompt misses %q:\n%s", want, h.prompts[0])
		}
	}

	// Done for this commit: not asked again.
	h.prompts = nil
	if err := a.selfReview(tg, reviewBase(tg)); err != nil || len(h.prompts) > 0 {
		t.Errorf("asked again for the same commit: err = %v, prompts = %v", err, h.prompts)
	}
	// Written before the last commit: about older code, so asked again.
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(tg.path, selfReviewFile), old, old)
	h.waits = []string{"working", "idle"}
	captureStdout(t, func() {
		if err := a.selfReview(tg, reviewBase(tg)); err != nil || len(h.prompts) != 1 {
			t.Errorf("an old self review counts: err = %v, prompts = %v", err, h.prompts)
		}
	})
	// The old one is kept, for the archive.
	kept, _ := filepath.Glob(filepath.Join(tg.path, selfReviewsDir, old.Format("2006-01-02-1504")+".md"))
	if len(kept) != 1 {
		t.Fatalf("the old self review is not in %s: %v", selfReviewsDir, kept)
	}
	if data, _ := os.ReadFile(kept[0]); !strings.Contains(string(data), "checked ship and loop runs") {
		t.Errorf("kept %q", data)
	}
}

// The agent that runs ship itself is busy: ship tells it what to do. A
// blocked agent, one that writes nothing, or fixes it leaves uncommitted
// stop ship too. With no agent there is no one to ask, and ship goes on.
func TestSelfReviewRefuses(t *testing.T) {
	tg, _ := selfReviewSetup(t)
	for _, c := range []struct {
		status string
		write  string // what the agent leaves: "" nothing, "file", "dirty"
		want   string
	}{
		{"working", "", "If you are that agent, do this, then run hagos ship again"},
		{"blocked", "", "self_review = false"},
		{"idle", "", "wrote no self review to " + selfReviewFile},
		{"idle", "dirty", "the self review left uncommitted changes"},
	} {
		os.Remove(filepath.Join(tg.path, selfReviewFile))
		h := newPromptMux(c.status)
		h.waits = []string{"working", "idle"}
		h.writeLog = func() {
			if c.write == "dirty" {
				os.WriteFile(filepath.Join(tg.path, selfReviewFile), []byte("- Tests: added one\n"), 0o644)
				os.WriteFile(filepath.Join(tg.path, "b.txt"), []byte("fixed\n"), 0o644)
			}
		}
		var err error
		captureStdout(t, func() { err = (&app{h: h}).selfReview(tg, reviewBase(tg)) })
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s/%s: err = %v, want %q", c.status, c.write, err, c.want)
		}
		if c.status == "working" && !strings.Contains(err.Error(), "- Edge values:") {
			t.Errorf("the busy agent is not told the checklist:\n%v", err)
		}
		os.WriteFile(filepath.Join(tg.path, "b.txt"), []byte("b\n"), 0o644)
	}
	h := &promptMux{}
	if err := (&app{h: h}).selfReview(tg, reviewBase(tg)); err != nil || len(h.prompts) > 0 {
		t.Errorf("no agent: err = %v, prompts = %v", err, h.prompts)
	}
}

// The task prompt and the reviewer get the same list; self_review = false
// turns it off and shows in hagos config.
func TestSelfReviewConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	repo := t.TempDir()
	load := func() config.Config {
		t.Helper()
		cfg, err := config.Load(&git.Repo{Primary: repo, Name: "myrepo"})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	cfg := load()
	if !cfg.SelfReview {
		t.Fatal("self review is off by default")
	}

	task := parseTask([]string{"ENG-1"}, "linear", cfg)
	if p := task.Prompt(cfg, nil, nil); !strings.Contains(p, reviewChecklist) {
		t.Errorf("task prompt has no checklist:\n%s", p)
	}

	reviewer := config.Expand(defaultReviewPrompt, map[string]string{"checklist": reviewChecklist})
	if !strings.Contains(reviewer, reviewChecklist) {
		t.Error("the reviewer does not get the checklist")
	}
	if !strings.Contains(defaultReviewPrompt, "Flag dense code") || !strings.Contains(defaultReviewPrompt, "explicit style rules") {
		t.Error("the reviewer should flag dense code while respecting the repo's style rules")
	}

	for _, want := range []string{
		"- Failure paths:", "- Twice and at once:", "- Docs:",
		"- Readability:", "blank line", "setup, action and assertions", "explicit style rules",
	} {
		if !strings.Contains(reviewChecklist, want) {
			t.Errorf("checklist misses %q", want)
		}
	}

	os.WriteFile(filepath.Join(repo, ".hagos.toml"), []byte("self_review = false\n"), 0o644)
	cfg = load()
	if cfg.SelfReview {
		t.Error("self_review = false is still on")
	}
	if p := task.Prompt(cfg, nil, nil); strings.Contains(p, "- Callers:") || strings.Contains(p, "- Readability:") {
		t.Errorf("self_review = false still has the checklist:\n%s", p)
	}
	if out := config.Format(cfg); !strings.Contains(out, "self_review = false\n") {
		t.Errorf("formatConfig:\n%s", out)
	}
}
