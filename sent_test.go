package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanse/agentctl/internal/sent"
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

// Each prompt agentctl sends goes in sent.jsonl first, so the archive
// does not count it as yours.
func TestPromptsAreRecorded(t *testing.T) {
	tg, _ := selfReviewSetup(t)
	wt := tg.path

	// agentctl prompt (and plugins through it).
	h := newPromptMux("idle")
	if err := (&app{h: h}).promptAgent(tg, "add a test for the empty cart", false); err != nil {
		t.Fatal(err)
	}
	if !sentPrompt(t, wt, sent.FromPrompt, "add a test for the empty cart") {
		t.Errorf("agentctl prompt is not recorded: %+v", sentEntries(t, wt))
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
	tg.cfg.Prompts = map[string]string{"fix": "Fix the findings in .agentctl/review.md."}
	h = newPromptMux("idle")
	if err := (&app{h: h}).sendFindings(tg, &h.author); err != nil {
		t.Fatal(err)
	}
	if !sentPrompt(t, wt, sent.FromReview, "Fix the findings in .agentctl/review.md.") {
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
	// The agent ran agentctl feedback itself: printed, not typed, so not
	// a message in its log either.
	n := len(sentEntries(t, wt))
	h = newPromptMux("idle")
	h.here = "w1:p1"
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
	os.RemoveAll(filepath.Join(tg.path, ".agentctl"))
	os.WriteFile(filepath.Join(tg.path, ".agentctl"), []byte("a file"), 0o644)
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
