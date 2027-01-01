package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/harness"
	"github.com/haplydev/hagos/internal/mux"
)

// holdHarness makes macOS hold one harness, and returns the kinds that were
// asked about.
func holdHarness(t *testing.T, kind string) *[]string {
	t.Helper()
	old := checkHeld
	t.Cleanup(func() { checkHeld = old })

	asked := &[]string{}
	checkHeld = func(k string) error {
		*asked = append(*asked, k)
		if k != kind {
			return nil
		}
		return &harness.HeldError{Harness: k, Program: "/bin/" + k}
	}
	return asked
}

func heldByMacOS(err error) bool {
	var held *harness.HeldError
	return errors.As(err, &held)
}

// A start with a harness macOS holds stops before it makes a worktree.
func TestLaunchHeldHarness(t *testing.T) {
	_, wt, _ := worktreeConfigEnv(t)
	holdHarness(t, "agy")
	r, err := git.Find(wt)
	if err != nil {
		t.Fatal(err)
	}
	launch := func(kind string, dryRun bool) error {
		cfg := config.Default()
		cfg.Harness, cfg.ReposDirs = kind, []string{t.TempDir()}
		a := &app{o: options{branch: "you/new", dryRun: dryRun}, r: r, cfg: cfg, h: openMux{err: errTabMade}}
		var err error
		captureStdout(t, func() { err = a.launch(Task{}) })
		return err
	}

	if err := launch("antigravity", true); err != nil {
		t.Errorf("a dry run starts nothing, so it does not ask: %v", err)
	}
	if err := launch("antigravity", false); !heldByMacOS(err) {
		t.Errorf("launch = %v, want a HeldError", err)
	}
	if r.FindWorktree("you/new") != nil {
		t.Error("the refused start left a worktree")
	}

	if err := launch("claude-code", false); !errors.Is(err, errTabMade) {
		t.Errorf("another harness = %v, want it to start", err)
	}
}

// In a worktree that is there, only a new agent is refused: one that runs
// already is just shown.
func TestReuseHeldHarness(t *testing.T) {
	_, wt, _ := worktreeConfigEnv(t)
	t.Setenv("HOME", t.TempDir())
	holdHarness(t, "claude")
	r, err := git.Find(wt)
	if err != nil {
		t.Fatal(err)
	}
	h := &reuseMux{promptMux: newPromptMux("idle"), path: wt}
	a := &app{r: r, cfg: config.Default(), h: h}

	captureStdout(t, func() { err = a.reuse(Task{}, r.Branch, "x", wt) })
	if err != nil {
		t.Errorf("with an agent there: %v", err)
	}

	h.author = mux.Agent{}
	captureStdout(t, func() { err = a.reuse(Task{}, r.Branch, "x", wt) })
	if !heldByMacOS(err) || h.tabs != 0 {
		t.Errorf("without one: %v, %d tabs; want a HeldError and no tab", err, h.tabs)
	}
}

func TestLaunchHereHeldHarness(t *testing.T) {
	holdHarness(t, "claude")
	dir := t.TempDir()
	r := &git.Repo{Checkout: dir, Primary: dir, Name: "app", Branch: "main"}
	a := &app{o: options{here: true}, r: r, cfg: config.Default(), h: hereMux{}} // no TabCreate: a tab would panic

	if err := a.launchHere(Task{Kind: "prompt", Notes: "one"}); !heldByMacOS(err) {
		t.Errorf("launchHere = %v, want a HeldError", err)
	}
	if config.DirExists(filepath.Join(dir, ".hagos")) {
		t.Error("the refused start wrote its prompt")
	}
}

// heldReviewEnv is a worktree with a commit to review, an older review, and
// auto review by Codex, which macOS holds.
func heldReviewEnv(t *testing.T) (wt string, asked *[]string) {
	t.Helper()
	_, wt, run := worktreeConfigEnv(t)
	writeSettings(t, wt, "auto_review = true\nreview_harness = \"codex\"\n")
	run(wt, "commit", "-q", "--allow-empty", "-m", "work")
	if err := git.WriteIn(wt, reviewFile, []byte("# Review of x\n\nNo findings.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return wt, holdHarness(t, "codex")
}

// A review that cannot start leaves the last one, and its tab, as they are.
func TestReviewHeldHarness(t *testing.T) {
	wt, asked := heldReviewEnv(t)
	tg, err := targetFor(mux.Workspace{WorkspaceID: "w1", Worktree: &mux.WorkspaceWorktree{CheckoutPath: wt, IsLinked: true}})
	if err != nil {
		t.Fatal(err)
	}
	a := &app{h: newPromptMux("idle")} // no TabClose: closing the old tab would panic

	if _, err := a.startReview(tg, "", ""); !heldByMacOS(err) {
		t.Errorf("startReview = %v, want a HeldError", err)
	}
	if !slices.Equal(*asked, []string{"codex"}) {
		t.Errorf("asked about %v, want the reviewer's harness", *asked)
	}
	if _, err := os.Stat(filepath.Join(wt, reviewFile)); err != nil {
		t.Errorf("the last review is gone: %v", err)
	}
}

// You hear that a commit got no auto review, once: the watch does not try
// that commit again.
func TestAutoReviewHeldHarness(t *testing.T) {
	wt, asked := heldReviewEnv(t)
	bin := t.TempDir() // no real notification on the Mac that runs the tests
	if err := os.WriteFile(filepath.Join(bin, "terminal-notifier"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	h := newPromptMux("idle")
	h.reviewer = mux.Agent{}
	a := &app{h: h}
	wss := []mux.Workspace{{WorkspaceID: "w1", Label: "eng-1", Worktree: &mux.WorkspaceWorktree{CheckoutPath: wt, IsLinked: true}}}
	tick := func() string {
		return captureStdout(t, func() { a.autoReview(wss, []mux.Agent{h.author}, nil, map[string]time.Time{}) })
	}

	out := tick()
	for _, want := range []string{"eng-1 was not reviewed", "macOS blocks codex", "hagos review " + filepath.Base(wt)} {
		if !strings.Contains(out, want) {
			t.Errorf("the notice does not say %q:\n%s", want, out)
		}
	}
	if st := loadAuto(wt); st.Pending || st.Rounds != 0 {
		t.Errorf("state = %+v, want no review counted", st)
	}

	if out := tick(); out != "" || len(*asked) != 1 {
		t.Errorf("a second look: asked %d times, said %q; want nothing new", len(*asked), out)
	}
}

// doctor says that macOS holds a tool, not only that it does not run.
func TestDoctorHeldHarness(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\necho codex 1.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	holdHarness(t, "codex")
	d := &doctorReport{}

	var ok bool
	out := captureStdout(t, func() { ok = d.tool("codex", []string{"--version"}, true, "install the codex CLI", "") })
	if ok || d.fails != 1 || !strings.Contains(out, "macOS blocks codex") {
		t.Errorf("ok = %v, %d failures, said %q", ok, d.fails, out)
	}
	if strings.Contains(out, "install") {
		t.Errorf("it is installed, but the fix is to install it: %q", out)
	}
}
