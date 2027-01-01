package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/sent"
)

// sentEntries are the lines of wt's sent.jsonl.
func sentEntries(t *testing.T, wt string) []sent.Entry {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(wt, sent.File))
	if err != nil {
		return nil
	}
	var out []sent.Entry
	for l := range strings.Lines(string(data)) {
		var e sent.Entry
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Fatalf("%q: %v", l, err)
		}
		out = append(out, e)
	}
	return out
}

// sentPrompt says whether wt's sent.jsonl has prompt, from from.
func sentPrompt(t *testing.T, wt, from, prompt string) bool {
	t.Helper()
	for _, e := range sentEntries(t, wt) {
		if e.From == from && e.SHA256 == sent.Hash(prompt) {
			return true
		}
	}
	return false
}

// Each prompt Hagos sends goes in sent.jsonl first, so the archive
// does not count it as yours.
func TestPromptsAreRecorded(t *testing.T) {
	tg, _ := selfReviewSetup(t)
	wt := tg.path

	// hagos prompt (and plugins through it).
	h := newPromptMux("idle")
	if err := (&app{h: h}).promptAgent(tg, "add a test for the empty cart", false); err != nil {
		t.Fatal(err)
	}
	if !sentPrompt(t, wt, sent.FromPrompt, "add a test for the empty cart") {
		t.Errorf("hagos prompt is not recorded: %+v", sentEntries(t, wt))
	}

	// The self review, which also asks for learned.md.
	h = newPromptMux("idle")
	h.waits = []string{"working", "idle"}
	h.writeLog = func() { os.WriteFile(filepath.Join(wt, selfReviewFile), []byte("- Callers: ok\n"), 0o644) }
	captureStdout(t, func() {
		if err := (&app{h: h}).selfReview(tg, reviewBase(tg)); err != nil {
			t.Fatal(err)
		}
	})
	if len(h.prompts) != 1 {
		t.Fatalf("prompts = %v", h.prompts)
	}
	prompt := strings.TrimPrefix(h.prompts[0], "w1:p1: ")
	if !sentPrompt(t, wt, sent.FromSelfReview, prompt) {
		t.Errorf("the self review is not recorded")
	}
	if !strings.Contains(prompt, learnedFile) || !strings.Contains(prompt, "the next agent should know") {
		t.Errorf("the self review does not ask for %s:\n%s", learnedFile, prompt)
	}

	// Review findings.
	tg.cfg.Prompts = map[string]string{"fix": "Fix the findings in .hagos/review.md."}
	h = newPromptMux("idle")
	if err := (&app{h: h}).sendFindings(tg, &h.author); err != nil {
		t.Fatal(err)
	}
	if !sentPrompt(t, wt, sent.FromReview, "Fix the findings in .hagos/review.md.") {
		t.Errorf("review findings are not recorded")
	}

	// Merge conflicts and PR comments, typed into the agent's pane.
	h = newPromptMux("idle")
	pull := &ghPullFeedback{Mergeable: "CONFLICTING", BaseRefName: "main", HeadRefOid: "abc"}
	if err := (&app{h: h}).handOver(tg, &h.author, pull, "https://github.com/o/r/pull/7", nil, "main"); err != nil {
		t.Fatal(err)
	}
	if len(h.prompts) != 1 || !sentPrompt(t, wt, sent.FromFeedback, strings.TrimPrefix(h.prompts[0], "w1:p1: ")) {
		t.Errorf("PR feedback is not recorded: %v", h.prompts)
	}
	// The agent ran hagos feedback itself: printed, not typed, so not
	// a message in its log either.
	n := len(sentEntries(t, wt))
	h = newPromptMux("idle")
	h.here = "w1:p1"
	pull.HeadRefOid = "def" // the same conflict goes to the agent once
	captureStdout(t, func() {
		if err := (&app{h: h}).handOver(tg, &h.author, pull, "https://github.com/o/r/pull/7", nil, "main"); err != nil {
			t.Fatal(err)
		}
	})
	if len(sentEntries(t, wt)) != n {
		t.Error("a hand-over printed to the agent is recorded")
	}

	// Refused: nothing sent, nothing recorded.
	n = len(sentEntries(t, wt))
	if err := (&app{h: newPromptMux("working")}).promptAgent(tg, "later", false); err == nil {
		t.Fatal("no error for a working agent")
	}
	if len(sentEntries(t, wt)) != n {
		t.Error("a refused prompt is recorded")
	}
}

// A sent.jsonl that can not be written does not stop the prompt.
func TestPromptSentWithoutRecord(t *testing.T) {
	tg, _ := selfReviewSetup(t)
	os.RemoveAll(filepath.Join(tg.path, ".hagos"))
	os.WriteFile(filepath.Join(tg.path, ".hagos"), []byte("a file"), 0o644)
	h := newPromptMux("idle")
	if err := (&app{h: h}).promptAgent(tg, "go on", false); err != nil {
		t.Fatal(err)
	}
	if len(h.prompts) != 1 {
		t.Errorf("prompts = %v, want it sent", h.prompts)
	}
}

// A custom self review prompt can name the file with {learned_file}.
func TestSelfReviewLearnedFileVar(t *testing.T) {
	tg, _ := selfReviewSetup(t)
	tg.cfg.Prompts = map[string]string{"self_review": "Review it. Notes go in {learned_file}."}
	h := newPromptMux("idle")
	h.waits = []string{"working", "idle"}
	h.writeLog = func() { os.WriteFile(filepath.Join(tg.path, selfReviewFile), []byte("ok\n"), 0o644) }
	captureStdout(t, func() {
		if err := (&app{h: h}).selfReview(tg, reviewBase(tg)); err != nil {
			t.Fatal(err)
		}
	})
	if len(h.prompts) != 1 || !strings.HasSuffix(h.prompts[0], "Notes go in "+learnedFile+".") {
		t.Errorf("prompts = %v", h.prompts)
	}
}

// startMux starts agents and keeps their arguments.
type startMux struct {
	*promptMux
	args []string
}

func (m *startMux) AgentStart(name, kind, pane string, args []string) (bool, error) {
	m.args = args
	return false, nil
}

// A reviewer's prompt is longer than a line, so it gets the short line that
// names its prompt file. That line goes in sent.jsonl, and its session is
// a reviewer's.
func TestReviewerStartIsRecorded(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	wt := filepath.Join(home, "build-step-1-of-the-attached")
	os.MkdirAll(wt, 0o755)
	h := &startMux{promptMux: newPromptMux("idle")}
	a := &app{h: h}
	prompt := "Review the changes on branch you/x like a careful senior engineer.\n\n" + strings.Repeat("Check the callers. ", 60)
	if _, _, err := a.startAgentKind(wt, "claude", nil, "w1:p2", reviewerBase(wt), prompt); err != nil {
		t.Fatal(err)
	}
	typed := h.args[len(h.args)-1]
	if !strings.HasPrefix(typed, "Your task is in .hagos/prompt-review-") {
		t.Fatalf("typed %q, want the short line", typed)
	}
	if !sentPrompt(t, wt, sent.FromReviewer, typed) {
		t.Errorf("the reviewer's start is not recorded: %+v", sentEntries(t, wt))
	}
	if !isReviewerSession(typed, reviewMark(config.Default()), wt) {
		t.Errorf("%q is not taken for a reviewer's session", typed)
	}
}

// The reviewer is told by its name, also when the worktree's name starts
// with review- or the name is cut to fit.
func TestIsReviewerSession(t *testing.T) {
	review := reviewMark(config.Default())
	for _, c := range []struct {
		worktree, first string
		want            bool
	}{
		{"/wt/eng-1", "Review the changes on branch you/eng-1 like a careful senior engineer.", true},
		{"/wt/eng-1", "Your task is in .hagos/prompt-review-eng-1-0a1b2c3d.md. Read it and do what it says.", true},
		{"/wt/eng-1", "Your task is in .hagos/prompt-review-eng-1-2-0a1b2c3d.md. Read it and do what it says.", true}, // the name was taken
		{"/wt/eng-1", "Your task is in .hagos/prompt-eng-1-0a1b2c3d.md. Read it and do what it says.", false},
		{"/wt/review-login", "Your task is in .hagos/prompt-review-login-0a1b2c3d.md. Read it and do what it says.", false},
		{"/wt/review-login", "Your task is in .hagos/prompt-review-review-login-0a1b2c3d.md. Read it and do what it says.", true},
		{"/wt/build-step-1-of-the-attached", "Your task is in .hagos/prompt-build-step-1-of-the-attached-0a1b2c3d.md. Read it and do what it says.", false},
		{"/wt/build-step-1-of-the-attached", "Your task is in .hagos/prompt-" + agentBaseName("review-build-step-1-of-the-attached") + "-0a1b2c3d.md. Read it and do what it says.", true},
		{"/wt/eng-1", "Check the fixes for the last review of branch you/eng-1. This is not a new review.", true},
		{"/wt/eng-1", "fix the login", false},
	} {
		if got := isReviewerSession(c.first, review, c.worktree); got != c.want {
			t.Errorf("%s: %q = %v, want %v", c.worktree, c.first, got, c.want)
		}
	}
	if isReviewerSession("Review the changes on branch x", "", "/wt/eng-1") {
		t.Error("no review mark: the review text alone does not tell")
	}
}
