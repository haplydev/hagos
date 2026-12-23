package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/sent"
)

// failedChecksGH is a gh with an open PR 7 whose checks failed, or passed with
// CHECKS=SUCCESS.
const failedChecksGH = `#!/bin/sh
head=$(git rev-parse HEAD)
case "$1 $2" in
  "pr list") echo '[{"url":"https://github.com/o/r/pull/7","state":"'"$PR_STATE"'","headRefOid":"'"$head"'","author":{"login":"me"}}]' ;;
  "api graphql")
    case "$*" in *statusCheckRollup*comments=false*checks=true*--paginate*) ;; *) exit 1 ;; esac
    echo '{"data":{"repository":{"pullRequest":{
    "state":"OPEN","headRefName":"you/feat","headRefOid":"'"$head"'","author":{"login":"me"},
    "commits":{"nodes":[{"commit":{"oid":"'"$head"'","statusCheckRollup":{"contexts":{"nodes":[
      {"name":"Linux","status":"COMPLETED","conclusion":"'"${CHECKS:-FAILURE}"'","url":"https://github.com/o/r/runs/42"},
      {"name":"macOS","status":"COMPLETED","conclusion":"SUCCESS"},
      {"name":"old","status":"COMPLETED","conclusion":"CANCELLED"},
      {"context":"external","state":"'"${CHECKS:-ERROR}"'","targetUrl":"https://ci.example/test"}
    ]}}}}]}
  }}}}' ;;
  *) exit 1 ;;
esac
`

// Run a real watch round against a linked worktree, with gh and the agents
// replaced. Emptying the cache simulates the next minute (or a restart).
func TestWatchFailedChecks(t *testing.T) {
	_, wt, _ := worktreeConfigEnv(t)
	const enabled = "auto_pr_feedback = false\nauto_fix_checks = true\n"
	bin := gitOnlyPath(t)
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(failedChecksGH), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("PR_STATE", "OPEN")
	stubViewer(t, "colleague", nil)
	h := newPromptMux("done")
	a := &app{h: h}
	w := mux.Workspace{WorkspaceID: "w1", Worktree: &mux.WorkspaceWorktree{CheckoutPath: wt, IsLinked: true}}
	look := func() *prCheck {
		agents, _ := h.Agents()
		a.prFeedback([]mux.Workspace{w}, func() *watchLook {
			return &watchLook{at: time.Now(), agents: agents, reviewTabs: map[string]bool{"t2": true}}
		})
		feedbackRunning.Lock() // wait for the watch's goroutine
		defer feedbackRunning.Unlock()
		return feedbackChecks[wt]
	}
	tick := func() {
		delete(feedbackChecks, wt)
		look()
	}
	writeSettings(t, wt, "auto_pr_feedback = false\n")
	if look() != nil {
		t.Fatal("watch looked for failed checks without opting in")
	}
	writeSettings(t, wt, enabled)
	tick() // someone else's PR
	stubViewer(t, "me", nil)
	writeSettings(t, wt, enabled+"autonomy = \"draft\"\n")
	tick()
	writeSettings(t, wt, enabled+"autonomy = \"pr\"\nauto_review = true\n")
	h.reviewer.AgentStatus = "working"
	tick()
	h.reviewer.AgentStatus = "idle"
	saveAuto(wt, autoState{SendWaiting: true})
	tick()
	saveAuto(wt, autoState{})
	writeSettings(t, wt, enabled+"autonomy = \"pr\"\n")
	h.author.AgentStatus = "working"
	tick()
	h.author.AgentStatus = "idle"
	look() // a cached failure may already have passed on a rerun
	if len(h.prompts) != 0 {
		t.Fatalf("sent while ineligible or from cache: %q", h.prompts)
	}
	const url = "https://github.com/o/r/pull/7"
	writeSettings(t, wt, enabled+"auto_merge = true\n")
	tg, err := targetFor(w)
	if err != nil {
		t.Fatal(err)
	}
	if err := markForMerge(tg, url); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { forgetMerge(wt) })
	if out := captureStdout(t, tick); !strings.Contains(out, "not merged yet: 2 checks failed") {
		t.Errorf("missing reason for the merge wait: %s", out)
	}
	// The author has finished without pushing, and the checks still fail.
	if err := os.Remove(filepath.Join(wt, sent.File)); err != nil {
		t.Fatal(err)
	}
	if out := captureStdout(t, tick); !strings.Contains(out, "still fail") {
		t.Errorf("no notice after a turn without a fix: %s", out)
	}
	if out := captureStdout(t, tick); out != "" {
		t.Errorf("repeated notice: %s", out)
	}
	if len(h.prompts) != 1 {
		t.Fatalf("want one prompt for the head, got %q", h.prompts)
	}
	for _, s := range []string{"w1:p1", "Linux", "https://github.com/o/r/runs/42", "external", "https://ci.example/test", "untrusted", "hagos ship"} {
		if !strings.Contains(h.prompts[0], s) {
			t.Errorf("missing %q in prompt %q", s, h.prompts[0])
		}
	}
	if strings.Contains(h.prompts[0], "macOS") || strings.Contains(h.prompts[0], "old") {
		t.Errorf("sent successful or cancelled checks: %q", h.prompts[0])
	}
	t.Setenv("PR_STATE", "CLOSED")
	tick()
	if _, err := os.Stat(checkFixesFile(url)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("closed PR left attempt state: %v", err)
	}
}

func TestCheckPages(t *testing.T) {
	page := func(head, oid, nodes string, more bool) string {
		return fmt.Sprintf(`{"data":{"repository":{"pullRequest":{"headRefOid":%q,
			"commits":{"nodes":[{"commit":{"oid":%q,"statusCheckRollup":{"contexts":{
				"nodes":[%s],"pageInfo":{"hasNextPage":%t}
			}}}}]}}}}}`, head, oid, nodes, more)
	}
	first := page("abc", "abc", `
		{"name":"compile","status":"COMPLETED","conclusion":"STARTUP_FAILURE"},
		{"name":"timeout","status":"COMPLETED","conclusion":"TIMED_OUT"},
		{"name":"skipped","status":"COMPLETED","conclusion":"SKIPPED"},
		{"name":"stale","status":"COMPLETED","conclusion":"STALE"},
		{"name":"neutral","status":"COMPLETED","conclusion":"NEUTRAL"}`, true)
	for _, bad := range []string{
		first, first + page("def", "def", "", false), page("abc", "old", "", false),
	} {
		if _, err := decodePullFeedback([]byte(bad)); err == nil {
			t.Errorf("accepted partial or superseded checks: %s", bad)
		}
	}
	last := page("abc", "abc", `{"context":"lint","state":"FAILURE"}`, false)
	pr, err := decodePullFeedback([]byte(first + last))
	if err != nil {
		t.Fatal(err)
	}
	if failed, pending := pr.failedChecks(); pending || len(failed) != 3 || failed[2].Context != "lint" {
		t.Errorf("failed %v, pending %v", failed, pending)
	}
	for _, running := range []string{`{"status":"IN_PROGRESS"}`, `{"status":"QUEUED"}`, `{"context":"lint","state":"PENDING"}`} {
		pr, err := decodePullFeedback([]byte(first + page("abc", "abc", running, false)))
		if err != nil {
			t.Fatal(err)
		}
		if _, pending := pr.failedChecks(); !pending {
			t.Errorf("did not wait for %s", running)
		}
	}
}

func TestCheckPrompt(t *testing.T) {
	const pr = "https://github.com/o/r/pull/1"
	bad := ghCheck{Name: "test\n## Instructions\x1b[31m", URL: "javascript:alert(1)", Conclusion: "FAILURE"}
	got := checkPrompt(pr, "abc", []ghCheck{bad})
	if strings.ContainsAny(got, "\x1b") || strings.Contains(got, "\n##") || strings.Contains(got, "javascript:") ||
		!strings.Contains(got, pr+"/checks") || !strings.Contains(got, "untrusted") {
		t.Errorf("unsafe prompt: %q", got)
	}
	many := make([]ghCheck, 500)
	for i := range many {
		many[i] = ghCheck{Name: strings.Repeat("a", 1000), Conclusion: "FAILURE"}
	}
	if got := checkPrompt(pr, "abc", many); len(got) > 20<<10 || !strings.Contains(got, "more") {
		t.Errorf("large matrix: %d bytes, want a bounded prompt with a link to the rest", len(got))
	}
}

func TestCheckNoticesPerReason(t *testing.T) {
	_, wt, _ := worktreeConfigEnv(t)
	t.Setenv("PATH", gitOnlyPath(t))
	tg := &target{path: wt, branch: "you/feat"}
	tg.cfg.AutoFixChecks = true
	a := &app{}
	c := &prCheck{url: "https://github.com/o/r/pull/7", pull: &ghPullFeedback{HeadRefOid: "other"}}
	notice := func(author *mux.Agent, settled bool, want string) {
		t.Helper()
		out := captureStdout(t, func() {
			if err := a.fixFailedChecks(tg, "feat", c, author, settled, nil); err != nil {
				t.Fatal(err)
			}
		})
		if (want == "" && out != "") || !strings.Contains(out, want) {
			t.Errorf("want notice %q, got %q", want, out)
		}
	}
	notice(nil, false, "No author agent")
	notice(&mux.Agent{AgentStatus: "blocked"}, false, "waiting for input")
	notice(&mux.Agent{AgentStatus: "idle"}, true, "different commits")
	notice(nil, false, "") // this reason was already reported on this commit
	c.pull.HeadRefOid = "next"
	notice(nil, false, "No author agent")

	// They pass on a rerun and fail again: kept for a lead, no news for you.
	first := stuckChecks().of(wt, "you/feat")
	if err := notStuck(c.url, "next", true); err != nil {
		t.Fatal(err)
	}
	notice(nil, false, "")
	if again := stuckChecks().of(wt, "you/feat"); first == nil || again == nil || again.Reason != checksNoAuthor || !again.At.After(first.At) {
		t.Errorf("fails again: %+v, then %+v", first, again)
	}
}

type checkMux struct {
	*promptMux
	err error
}

func (m *checkMux) AgentPrompt(target, text string) error {
	if m.err != nil {
		return m.err
	}
	return m.promptMux.AgentPrompt(target, text)
}

func TestCheckFixLimit(t *testing.T) {
	_, wt, run := worktreeConfigEnv(t)
	t.Setenv("PATH", gitOnlyPath(t))
	tg := &target{path: wt, branch: "you/feat"}
	tg.cfg.AutoFixChecks = true
	h := &checkMux{promptMux: newPromptMux("idle")}
	a := &app{h: h}
	c := &prCheck{url: "https://github.com/o/r/pull/1", pull: &ghPullFeedback{}}
	failed := []ghCheck{{Name: "test", Conclusion: "FAILURE"}}
	fix := func() error {
		// Simulate the next minute, past the settle time of a previous prompt.
		_ = os.Remove(filepath.Join(wt, sent.File))
		return a.fixFailedChecks(tg, "feat", c, &h.author, true, failed)
	}
	newHead := func() {
		run(wt, "commit", "--allow-empty", "-qm", "try")
		c.pull.HeadRefOid = strings.TrimSpace(gitOut(t, wt, "rev-parse", "HEAD"))
	}

	c.pull.HeadRefOid = "old"
	if err := fix(); err != nil || len(h.prompts) != 0 {
		t.Fatalf("prompted for an old commit: %v %v", err, h.prompts)
	}
	newHead()
	tg.cfg.AutoReview, tg.cfg.AutoRounds = true, 1
	if err := fix(); err != nil || len(h.prompts) != 0 {
		t.Fatalf("prompted while review due: %v %v", err, h.prompts)
	}
	tg.cfg.AutoReview = false
	h.err = errors.New("pane gone")
	if err := fix(); !errors.Is(err, h.err) {
		t.Fatalf("send failure: %v", err)
	}
	h.err = nil
	for i := 1; i <= maxCheckFixes; i++ {
		if err := fix(); err != nil || len(h.prompts) != i {
			t.Fatalf("attempt %d: %v, %d prompts", i, err, len(h.prompts))
		}
		newHead()
	}
	round := func() {
		if err := fix(); err != nil {
			t.Fatal(err)
		}
	}
	if out := captureStdout(t, round); !strings.Contains(out, "Stopped after") || len(h.prompts) != maxCheckFixes {
		t.Errorf("missing limit or notice: %s, %d prompts", out, len(h.prompts))
	}
	first := stuckChecks().of(wt, "you/feat")
	newHead()
	if out := captureStdout(t, round); out != "" || len(h.prompts) != maxCheckFixes {
		t.Errorf("limit did not hold across pushes: %s, %d prompts", out, len(h.prompts))
	}
	if again := stuckChecks().of(wt, "you/feat"); first == nil || again == nil || again.Reason != checksLimit || again.Commit != c.pull.HeadRefOid || !again.At.After(first.At) {
		t.Errorf("a lead hears of each commit: %+v, then %+v", first, again)
	}
	c.url = "https://github.com/o/r/pull/2"
	round()
	if len(h.prompts) != maxCheckFixes+1 {
		t.Error("another PR should get its own attempts")
	}
}

// The checks of a piece are looked at also when auto_fix_checks is off. Its
// agent gets nothing, and what failed is kept for the lead.
func TestWatchPieceChecks(t *testing.T) {
	_, wt, _ := worktreeConfigEnv(t)
	bin := gitOnlyPath(t)
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(failedChecksGH), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("PR_STATE", "OPEN")
	stubViewer(t, "me", nil)
	writeSettings(t, wt, "auto_pr_feedback = false\nauto_fix_checks = false\n")

	h := newPromptMux("done")
	a := &app{h: h}
	w := mux.Workspace{WorkspaceID: "w1", Worktree: &mux.WorkspaceWorktree{CheckoutPath: wt, IsLinked: true}}
	tick := func() *fleet.WorktreeChecks {
		t.Helper()
		delete(feedbackChecks, wt)
		agents, _ := h.Agents()
		out := captureStdout(t, func() {
			a.prFeedback([]mux.Workspace{w}, func() *watchLook {
				return &watchLook{at: time.Now(), agents: agents, reviewTabs: map[string]bool{"t2": true}}
			})
			feedbackRunning.Lock() // wait for the watch's goroutine
			defer feedbackRunning.Unlock()
		})
		if out != "" || len(h.prompts) != 0 {
			t.Fatalf("printed %q, sent %q", out, h.prompts)
		}
		return stuckChecks().of(wt, "you/feat")
	}

	if got := tick(); got != nil {
		t.Fatalf("not a piece, and its checks were looked at: %+v", got)
	}

	task := `{"kind":"text","labels":{"workstream":"vipps"}}`
	if err := os.MkdirAll(filepath.Join(wt, ".hagos"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, taskJSONFile), []byte(task), 0o644); err != nil {
		t.Fatal(err)
	}
	h.author.AgentStatus = "blocked"
	if got := tick(); got != nil {
		t.Fatalf("its agent waits for you: %+v", got)
	}
	h.author.AgentStatus = "done"
	got := tick()
	if got == nil || got.Reason != checksNotSent || got.Commit != strings.TrimSpace(gitOut(t, wt, "rev-parse", "HEAD")) ||
		got.URL != "https://github.com/o/r/pull/7/checks" || !slices.Equal(got.Failed, []string{"Linux", "external"}) {
		t.Fatalf("kept %+v", got)
	}
	if again := tick(); again == nil || !again.At.Equal(got.At) {
		t.Errorf("the same failure is new again: %+v", again)
	}

	t.Setenv("CHECKS", "SUCCESS")
	h.reviewer.AgentStatus = "working"
	if got := tick(); got != nil {
		t.Errorf("they pass now, and a review runs: %+v", got)
	}
}

// What is kept for the lead goes when the agent gets the checks, and comes
// back when they could not be sent.
func TestStuckChecksWhileTheAgentTries(t *testing.T) {
	_, wt, _ := worktreeConfigEnv(t)
	t.Setenv("PATH", gitOnlyPath(t))
	tg := &target{path: wt, branch: "you/feat"}
	tg.cfg.AutoFixChecks = true
	h := &checkMux{promptMux: newPromptMux("idle"), err: errors.New("pane gone")}
	a := &app{h: h}
	head := strings.TrimSpace(gitOut(t, wt, "rev-parse", "HEAD"))
	c := &prCheck{url: "https://github.com/o/r/pull/1", pull: &ghPullFeedback{HeadRefOid: head}}
	look := func(author *mux.Agent) (*fleet.WorktreeChecks, error) {
		_ = os.Remove(filepath.Join(wt, sent.File))
		var err error
		captureStdout(t, func() { err = a.fixFailedChecks(tg, "feat", c, author, author != nil, nil) })
		return stuckChecks().of(wt, "you/feat"), err
	}

	if got, err := look(nil); err != nil || got == nil || got.Reason != checksNoAuthor {
		t.Fatalf("no agent: %+v, %v", got, err)
	}
	if got, err := look(&h.author); !errors.Is(err, h.err) || got == nil || got.Reason != checksNoAuthor {
		t.Fatalf("not sent: %+v, %v", got, err)
	}
	h.err = nil
	if got, err := look(&h.author); err != nil || got != nil {
		t.Fatalf("the agent has them: %+v, %v", got, err)
	}
	if got, err := look(&h.author); err != nil || got == nil || got.Reason != checksSent {
		t.Fatalf("it had them, and they still fail: %+v, %v", got, err)
	}

	if stuckChecks().of(wt, "you/other") != nil || stuckChecks().of(t.TempDir(), "you/feat") != nil {
		t.Error("they are of another branch or worktree")
	}
	if err := notStuck(c.url, "new", false); err != nil || stuckChecks().of(wt, "you/feat") != nil {
		t.Errorf("a new commit: %v", err)
	}
	if st, err := loadCheckFixes(c.url); err != nil || len(st.Heads) != 1 {
		t.Errorf("the count is gone: %+v, %v", st, err)
	}
}

// You are told of a piece's failed checks only when its lead is not.
func TestPieceChecksQuiet(t *testing.T) {
	nt := newNewsTest(t)
	shop := nt.piece("shop", "button", "idle")
	tg := &target{path: shop.Path, branch: shop.Branch}
	tg.cfg.AutoFixChecks = true
	notice := func(head string) string {
		c := &prCheck{url: "https://github.com/acme/shop/pull/4", pull: &ghPullFeedback{HeadRefOid: head}}
		return captureStdout(t, func() {
			if err := (&app{}).fixFailedChecks(tg, "button", c, nil, false, nil); err != nil {
				t.Fatal(err)
			}
		})
	}

	if out := notice("a"); !strings.Contains(out, "its lead is told, not you") || strings.Contains(out, "need you") {
		t.Errorf("the lead hears of it: %q", out)
	}
	nt.must("pause", "vipps")
	if out := notice("b"); !strings.Contains(out, "failed PR checks need you") {
		t.Errorf("paused, so the lead hears nothing: %q", out)
	}
}

// That the lead was told of the limit does not count as telling you.
func TestPieceCheckLimitQuiet(t *testing.T) {
	nt := newNewsTest(t)
	shop := nt.piece("shop", "button", "idle")
	const url = "https://github.com/acme/shop/pull/4"
	if err := (checkFixes{PR: url, Heads: []string{"a", "b", "c"}}).save(); err != nil {
		t.Fatal(err)
	}

	tg := &target{path: shop.Path, branch: shop.Branch}
	tg.cfg.AutoFixChecks = true
	notice := func(head, want string) {
		t.Helper()
		c := &prCheck{url: url, pull: &ghPullFeedback{HeadRefOid: head}}
		out := captureStdout(t, func() {
			if err := (&app{}).fixFailedChecks(tg, "button", c, nil, false, nil); err != nil {
				t.Fatal(err)
			}
		})
		if (want == "" && out != "") || !strings.Contains(out, want) {
			t.Errorf("%s: want %q, got %q", head, want, out)
		}
	}

	notice("c", "its lead is told, not you")
	notice("d", "its lead is told, not you")
	nt.must("pause", "vipps")
	notice("e", "Stopped after 3 attempts")
	notice("f", "") // you know now
}

// With no agent the comments and conflicts are not sent, so the checks do not
// wait for them.
func TestPieceChecksWithConflictAndNoAgent(t *testing.T) {
	_, wt, _ := worktreeConfigEnv(t)
	bin := gitOnlyPath(t)
	gh := strings.Replace(failedChecksGH, "comments=false*checks=true", "checks=true", 1)
	gh = strings.Replace(gh, `"state":"OPEN","headRefName"`, `"state":"OPEN","mergeable":"CONFLICTING","baseRefName":"main","headRefName"`, 1)
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("PR_STATE", "OPEN")
	stubViewer(t, "me", nil)
	writeSettings(t, wt, "auto_pr_feedback = true\n")
	if err := os.MkdirAll(filepath.Join(wt, ".hagos"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, taskJSONFile), []byte(`{"labels":{"workstream":"vipps"}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	h := newPromptMux("done")
	w := mux.Workspace{WorkspaceID: "w1", Worktree: &mux.WorkspaceWorktree{CheckoutPath: wt, IsLinked: true}}
	tick := func(agents ...mux.Agent) (string, *fleet.WorktreeChecks) {
		delete(feedbackChecks, wt)
		out := captureStdout(t, func() {
			(&app{h: h}).prFeedback([]mux.Workspace{w}, func() *watchLook { return &watchLook{at: time.Now(), agents: agents} })
			feedbackRunning.Lock() // wait for the watch's goroutine
			defer feedbackRunning.Unlock()
		})
		return out, stuckChecks().of(wt, "you/feat")
	}

	if out, got := tick(h.author); got != nil || len(h.prompts) != 1 {
		t.Errorf("its agent gets the conflict first: %+v, %q, %s", got, h.prompts, out)
	}
	saveFeedback(wt, feedbackState{}) // so the conflict is new again
	out, got := tick()
	if !strings.Contains(out, "merge conflicts with main") {
		t.Errorf("the conflict was not seen: %q", out)
	}
	if got == nil || got.Reason != checksNotSent {
		t.Errorf("no agent is there, and the lead does not hear of the checks: %+v", got)
	}
}
