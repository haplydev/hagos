package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

const (
	oneHigh  = "# Review of x\n\nNot done.\n\n## 1. It leaks\n\n**Severity:** high · **Where:** `a.go:1`\n\nClose it.\n"
	oneLow   = "# Review of x\n\nFine.\n\n## 1. A name\n\n**Severity:** low · **Where:** `a.go:1`\n\nRename it.\n"
	allFixed = "# Review of x\n\nAll is fixed.\n\nNo findings.\n"
)

// reviewMux also opens review tabs and starts reviewers.
type reviewMux struct {
	*promptMux
	starts int
	fail   error // what AgentStart answers
}

func (m *reviewMux) TabClose(string) error { return nil }

func (m *reviewMux) TabCreate(ws, _, label string, _ map[string]string) (*mux.Opened, error) {
	o := &mux.Opened{}
	o.Tab.TabID, o.Tab.WorkspaceID, o.Tab.Label = "t2", ws, label
	o.RootPane.PaneID = "w1:p2"
	return o, nil
}

func (m *reviewMux) AgentStart(string, string, string, []string) (bool, error) {
	if m.fail != nil {
		return false, m.fail
	}
	m.starts++
	return false, nil
}

// reviewRounds is a worktree with auto review, at most one round, and the
// watch's steps to run by hand.
type reviewRounds struct {
	t   *testing.T
	a   *app
	h   *reviewMux
	wt  string
	run func(string, ...string)
	w   mux.Workspace
}

func newReviewRounds(t *testing.T, settings string) *reviewRounds {
	t.Helper()
	a, _, _, wt, run := autoGCEnv(t, "herdr")
	holdHarness(t, "") // no real codex is asked
	writeSettings(t, wt, "auto_review = true\nauto_review_rounds = 1\nreview_harness = \"codex\"\n"+settings)

	h := &reviewMux{promptMux: newPromptMux("idle")}
	a.h = h
	w := mux.Workspace{WorkspaceID: "w1", Label: "eng-1", Worktree: &mux.WorkspaceWorktree{CheckoutPath: wt, IsLinked: true}}
	return &reviewRounds{t: t, a: a, h: h, wt: wt, run: run, w: w}
}

func (r *reviewRounds) target() *target {
	r.t.Helper()
	tg, err := targetFor(r.w)
	if err != nil {
		r.t.Fatal(err)
	}
	return tg
}

// tick is one look of the watch, and tells what it printed.
func (r *reviewRounds) tick() string {
	r.t.Helper()
	return captureStdout(r.t, func() {
		r.a.autoReview([]mux.Workspace{r.w}, []mux.Agent{r.h.author}, nil, map[string]time.Time{})
	})
}

// answer ends the reviewer's turn with text in the review file, "" for none.
func (r *reviewRounds) answer(text string) string {
	r.t.Helper()
	if text != "" {
		if err := git.WriteIn(r.wt, reviewFile, []byte(text), 0o644); err != nil {
			r.t.Fatal(err)
		}
	}
	return captureStdout(r.t, func() { r.a.reviewFinished(r.w, "eng-1", "w1:p2") })
}

// commit is the author's next commit, made after the last review.
func (r *reviewRounds) commit(msg string) {
	r.t.Helper()
	old := time.Now().Add(-time.Minute)
	_ = os.Chtimes(filepath.Join(r.wt, reviewFile), old, old)
	r.run(r.wt, "commit", "-q", "--allow-empty", "-m", msg)
}

// waits is why auto merge waits for the worktree, "" when it does not.
func (r *reviewRounds) waits() string {
	r.t.Helper()
	head := gitLine(r.t, r.wt, "rev-parse", "HEAD")
	f := mergeFacts{pull: cleanPull(head)}
	f.readWorktree(r.target(), true)
	return f.blocker().reason
}

// reviewerPrompt is the prompt file of a reviewer with has in it.
func (r *reviewRounds) reviewerPrompt(has string) string {
	r.t.Helper()
	files, _ := filepath.Glob(filepath.Join(r.wt, ".hagos", "prompt-review-*.md"))
	for _, f := range files {
		if data, err := os.ReadFile(f); err == nil && strings.Contains(string(data), has) {
			return string(data)
		}
	}
	r.t.Fatalf("no reviewer got a prompt with %q (%d prompts)", has, len(files))
	return ""
}

// After the last round the fixes are checked once, and auto merge waits for it.
func TestAutoReviewChecksLastFixes(t *testing.T) {
	r := newReviewRounds(t, "")

	r.tick()
	reviewed := gitLine(t, r.wt, "rev-parse", "HEAD")
	if r.h.starts != 1 {
		t.Fatalf("%d reviewers started, want the first round", r.h.starts)
	}

	r.answer(oneHigh)
	if len(r.h.prompts) != 1 || !strings.Contains(r.h.prompts[0], skippedFile) || strings.Contains(r.h.prompts[0], "gets reviewed again") {
		t.Fatalf("the author got %q", r.h.prompts)
	}

	r.commit("Fix the leak")
	if got := r.waits(); got != "a review is running or due" {
		t.Errorf("before the check, auto merge waits for %q", got)
	}

	if out := r.tick(); r.h.starts != 2 || !strings.Contains(out, "check of the last fixes started") {
		t.Fatalf("%d reviewers started, said %q", r.h.starts, out)
	}
	prompt := r.reviewerPrompt(fixCheckMark)
	if strings.Contains(prompt, "{") || !strings.Contains(prompt, "git diff "+reviewed) {
		t.Errorf("the check's prompt:\n%s", prompt)
	}
	_, rest, _ := strings.Cut(prompt, "The findings are in ")
	file, _, _ := strings.Cut(rest, ". The author")
	if n, err := countFindingsIn(filepath.Join(r.wt, file)); err != nil || n != 1 {
		t.Errorf("the findings file %q has %d findings: %v", file, n, err)
	}
	if got := r.waits(); got != "a review is running or due" {
		t.Errorf("during the check, auto merge waits for %q", got)
	}

	if out := r.answer(allFixed); !strings.Contains(out, "they hold") {
		t.Errorf("said %q", out)
	}
	if got := r.waits(); got != "" {
		t.Errorf("all is fixed, but auto merge waits for %q", got)
	}

	// It runs once: a later commit, for a PR comment, starts no more.
	r.commit("Answer a PR comment")
	if out := r.tick(); r.h.starts != 2 || !strings.Contains(out, "auto review paused") {
		t.Errorf("%d reviewers started, said %q", r.h.starts, out)
	}
	if got := r.waits(); got != "" {
		t.Errorf("auto merge waits for %q", got)
	}
}

// What the check finds goes to the author once. Then the PR waits for you,
// until you ask for a new review.
func TestAutoReviewFixesDoNotHold(t *testing.T) {
	r := newReviewRounds(t, "")
	r.tick()
	r.answer(oneHigh)
	r.commit("Fix the leak")
	r.tick()

	if out := r.answer(oneHigh); !strings.Contains(out, "once more") || len(r.h.prompts) != 2 {
		t.Fatalf("%d prompts, said %q", len(r.h.prompts), out)
	}
	if strings.Contains(r.h.prompts[1], "checks each finding") || strings.Contains(r.h.prompts[1], "reviewed again") {
		t.Errorf("the author is promised one more check: %q", r.h.prompts[1])
	}
	if got := r.waits(); !strings.Contains(got, "found 1 finding") {
		t.Errorf("auto merge waits for %q", got)
	}

	r.commit("Fix it again")
	out := r.tick()
	if r.h.starts != 2 || !strings.Contains(out, "the last fixes are not checked") || !strings.Contains(out, "hagos review "+filepath.Base(r.wt)) {
		t.Errorf("%d reviewers started, said %q", r.h.starts, out)
	}
	if out := r.tick(); out != "" {
		t.Errorf("told twice: %q", out)
	}
	if got := r.waits(); !strings.Contains(got, "not checked") {
		t.Errorf("auto merge waits for %q", got)
	}

	// One more word with the reviewer in its tab does not let it go.
	r.answer("")
	if got := r.waits(); !strings.Contains(got, "not checked") {
		t.Errorf("after a turn of the reviewer, auto merge waits for %q", got)
	}

	captureStdout(t, func() {
		if _, err := r.a.startReview(r.target(), "", ""); err != nil {
			t.Error(err)
		}
	})
	r.answer(allFixed)
	if got := r.waits(); got != "" {
		t.Errorf("after a new, clean review, auto merge waits for %q", got)
	}
}

// A check that gives no answer, or does not start, says nothing of the fixes.
func TestAutoReviewCheckFails(t *testing.T) {
	r := newReviewRounds(t, "")
	r.tick()
	r.answer(oneHigh)
	r.commit("Fix the leak")
	r.tick()
	r.answer("")
	if got := r.waits(); !strings.Contains(got, "not checked") {
		t.Errorf("no review file: auto merge waits for %q", got)
	}

	r = newReviewRounds(t, "")
	r.tick()
	r.answer(oneHigh)
	r.commit("Fix the leak")
	r.h.fail = errors.New("the pane is gone")
	if out := r.tick(); !strings.Contains(out, "the last fixes are not checked (the pane is gone.") {
		t.Errorf("said %q", out)
	}
	if out := r.tick(); out != "" {
		t.Errorf("tried or told again: %q", out)
	}
	if got := r.waits(); !strings.Contains(got, "not checked") {
		t.Errorf("no start: auto merge waits for %q", got)
	}
}

// No check for low findings only, when it is off, or when you were told
// already that no more reviews come.
func TestAutoReviewNoCheck(t *testing.T) {
	for _, c := range []struct {
		name, settings, review string
		told                   bool
	}{
		{name: "low", review: oneLow},
		{name: "clean", review: allFixed},
		{name: "off", settings: "auto_review_fixes = false\n", review: oneHigh},
		{name: "told", review: oneHigh, told: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newReviewRounds(t, c.settings)
			r.tick()
			r.answer(c.review)
			r.commit("More")
			if c.told {
				st := loadAuto(r.wt)
				st.LimitNotified = true
				saveAuto(r.wt, st)
			}

			if got := r.waits(); got != "" {
				t.Errorf("auto merge waits for %q", got)
			}
			if out := r.tick(); r.h.starts != 1 || strings.Contains(out, "auto review paused") == c.told {
				t.Errorf("%d reviewers started, said %q", r.h.starts, out)
			}
		})
	}
}

// The PR text says what the last look was.
func TestPRTextAfterFixCheck(t *testing.T) {
	r := newReviewRounds(t, "")
	r.tick()
	r.answer(oneHigh)
	r.commit("Fix the leak")
	r.tick()
	r.answer(allFixed)

	tg := r.target()
	if _, body := r.a.prText(tg, reviewBase(tg)); !strings.Contains(body, "a check of the fixes found none left") || strings.Contains(body, "found no issues") {
		t.Errorf("body:\n%s", body)
	}
}
