package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/sent"
)

// Run a real watch round against a linked worktree, with gh and the agents
// replaced. Emptying the cache simulates the next minute (or a restart).
func TestWatchFailedChecks(t *testing.T) {
	_, wt, _ := worktreeConfigEnv(t)
	const enabled = "auto_pr_feedback = false\nauto_fix_checks = true\n"
	bin := gitOnlyPath(t)
	const gh = `#!/bin/sh
head=$(git rev-parse HEAD)
case "$1 $2" in
  "pr list") echo '[{"url":"https://github.com/o/r/pull/7","state":"'"$PR_STATE"'","headRefOid":"'"$head"'","author":{"login":"me"}}]' ;;
  "api graphql")
    case "$*" in *statusCheckRollup*comments=false*checks=true*--paginate*) ;; *) exit 1 ;; esac
    echo '{"data":{"repository":{"pullRequest":{
    "state":"OPEN","headRefName":"you/feat","headRefOid":"'"$head"'","author":{"login":"me"},
    "commits":{"nodes":[{"commit":{"oid":"'"$head"'","statusCheckRollup":{"contexts":{"nodes":[
      {"name":"Linux","status":"COMPLETED","conclusion":"FAILURE","url":"https://github.com/o/r/runs/42"},
      {"name":"macOS","status":"COMPLETED","conclusion":"SUCCESS"},
      {"name":"old","status":"COMPLETED","conclusion":"CANCELLED"},
      {"context":"external","state":"ERROR","targetUrl":"https://ci.example/test"}
    ]}}}}]}
  }}}}' ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755); err != nil {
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
	tg := &target{path: wt}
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
	tg := &target{path: wt}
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
	newHead()
	if out := captureStdout(t, round); out != "" || len(h.prompts) != maxCheckFixes {
		t.Errorf("limit did not hold across pushes: %s, %d prompts", out, len(h.prompts))
	}
	c.url = "https://github.com/o/r/pull/2"
	round()
	if len(h.prompts) != maxCheckFixes+1 {
		t.Error("another PR should get its own attempts")
	}
}
