package main

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/mux"
)

func TestOnlyApprovals(t *testing.T) {
	approval := feedbackItem{Kind: "review", ID: 1, State: "approved", Bot: true}
	dismissed := feedbackItem{Kind: "review", ID: 2, State: "dismissed", Bot: true}
	st := feedbackState{Approvals: []int64{2}}

	for name, c := range map[string]struct {
		items    []feedbackItem
		conflict string
		want     bool
	}{
		"nothing new":         {nil, "", false},
		"an approval":         {[]feedbackItem{approval}, "", true},
		"two approvals":       {[]feedbackItem{approval, approval}, "", true},
		"with a conflict":     {[]feedbackItem{approval}, "main", false},
		"with a line comment": {[]feedbackItem{{Kind: "thread", ID: 3, Bot: true}, approval}, "", false},
		"with a PR comment":   {[]feedbackItem{approval, {Kind: "comment", ID: 3, Bot: true}}, "", false},
		"a person's":          {[]feedbackItem{{Kind: "review", ID: 3, State: "approved"}}, "", false},
		"changes requested":   {[]feedbackItem{{Kind: "review", ID: 3, State: "changes requested", Bot: true}}, "", false},
		"only a comment":      {[]feedbackItem{{Kind: "review", ID: 3, State: "commented", Bot: true}}, "", false},
		"left, now dismissed": {[]feedbackItem{dismissed}, "", true},
		"another dismissed":   {[]feedbackItem{{Kind: "review", ID: 3, State: "dismissed", Bot: true}}, "", false},
	} {
		if got := st.onlyApprovals(c.items, c.conflict); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// ghReview is a review as GitHub gives it.
func ghReview(id int, login, kind, state, body string) map[string]any {
	return map[string]any{"databaseId": id, "author": map[string]any{"login": login, "__typename": kind},
		"authorAssociation": "OWNER", "state": state, "body": body, "url": fmt.Sprintf("u%d", id)}
}

// reviewed sets the PR to have these reviews, with change on top.
func (e *buttonEnv) reviewed(t *testing.T, change map[string]any, reviews ...any) {
	t.Helper()
	pr := map[string]any{"author": map[string]any{"login": "me"}, "reviews": map[string]any{"nodes": reviews},
		"checks": []any{map[string]any{"name": "CI", "status": "COMPLETED", "conclusion": "SUCCESS"}}}
	maps.Copy(pr, change)

	e.pull(t, pr)
}

// watch runs one round of the watch, on a new answer from GitHub, with the
// agent of h in the worktree. It returns the output.
func (e *buttonEnv) watch(t *testing.T, h *promptMux) string {
	t.Helper()
	wss, _ := e.mux.Workspaces()
	delete(feedbackChecks, e.tg.path)
	t.Cleanup(func() { delete(feedbackChecks, e.tg.path) })

	return captureStdout(t, func() {
		(&app{h: h}).prFeedback(wss, func() *watchLook {
			return &watchLook{at: time.Now(), agents: []mux.Agent{h.author}}
		})
		feedbackRunning.Lock() // wait for the watch's goroutine
		defer feedbackRunning.Unlock()
	})
}

// A bot's approval does not wake the agent, also not when a push dismisses
// it later. It goes with the next comment.
func TestWatchLeavesApprovals(t *testing.T) {
	e := newButtonEnv(t)
	writeSettings(t, e.tg.path, "auto_review = false\nauto_pr_feedback = true\n")
	h := newPromptMux("idle")

	e.reviewed(t, nil, ghReview(41, "reviewer", "Bot", "APPROVED", "Looks right."))
	out := e.watch(t, h)
	if len(h.prompts) != 0 || strings.Count(out, "@reviewer approved the PR, the agent is not woken for that: u41") != 1 {
		t.Fatalf("prompts = %q, output:\n%s", h.prompts, out)
	}
	if out := e.watch(t, h); len(h.prompts) != 0 || strings.Contains(out, "u41") {
		t.Errorf("the second time: prompts = %q, output:\n%s", h.prompts, out)
	}

	e.reviewed(t, nil, ghReview(41, "reviewer", "Bot", "DISMISSED", "Looks right."))
	if out := e.watch(t, h); len(h.prompts) != 0 {
		t.Errorf("dismissed by a push: prompts = %q, output:\n%s", h.prompts, out)
	}

	e.reviewed(t, nil, ghReview(41, "reviewer", "Bot", "APPROVED", "Looks right."),
		ghReview(42, "bob", "User", "APPROVED", "But rename this."))
	e.watch(t, h)
	if len(h.prompts) != 1 {
		t.Fatalf("a person's approval with text: prompts = %q", h.prompts)
	}
	if sent := loadFeedback(e.tg.path).Sent; !slices.Contains(sent, 41) || !slices.Contains(sent, 42) {
		t.Errorf("the agent got %v, want both reviews", sent)
	}
}

// hagos feedback saves the same file while it holds the lock.
func TestLeaveApprovalsWaitsForTheLock(t *testing.T) {
	wt := t.TempDir()
	items := []feedbackItem{{Kind: "review", ID: 41, State: "approved", Bot: true}}
	unlock, err := lockFeedback(wt)
	if err != nil {
		t.Fatal(err)
	}

	leaveApprovals(wt, "feat", items)
	if got := loadFeedback(wt).Approvals; len(got) != 0 {
		t.Errorf("saved while another sends: %v", got)
	}

	unlock()
	leaveApprovals(wt, "feat", items)
	if got := loadFeedback(wt).Approvals; !slices.Equal(got, []int64{41}) {
		t.Errorf("after that: %v", got)
	}
}

func TestWatchSendsApprovalWithConflict(t *testing.T) {
	e := newButtonEnv(t)
	writeSettings(t, e.tg.path, "auto_review = false\nauto_pr_feedback = true\n")
	h := newPromptMux("idle")

	e.reviewed(t, map[string]any{"mergeable": "CONFLICTING"}, ghReview(41, "reviewer", "Bot", "APPROVED", "Looks right."))
	e.watch(t, h)

	if len(h.prompts) != 1 || !strings.Contains(h.prompts[0], "merge conflicts with main") {
		t.Fatalf("prompts = %q", h.prompts)
	}
	if sent := loadFeedback(e.tg.path).Sent; !slices.Contains(sent, 41) {
		t.Errorf("the approval did not go with the conflict: %v", sent)
	}
}

// Auto merge does not wait for the agent to read a bot's approval, but does
// for a review that asks for changes.
func TestAutoMergeAfterApproval(t *testing.T) {
	e := newButtonEnv(t)
	writeSettings(t, e.tg.path, "auto_review = false\nauto_pr_feedback = true\nauto_merge = true\n")
	if err := markForMerge(e.tg, buttonURL); err != nil {
		t.Fatal(err)
	}
	h := newPromptMux("idle")
	const waits = "not merged yet: the agent has not had all PR comments"

	e.reviewed(t, nil, ghReview(40, "reviewer", "Bot", "CHANGES_REQUESTED", "This can be nil."))
	if out := e.watch(t, h); !strings.Contains(out, waits) || len(h.prompts) != 1 {
		t.Fatalf("changes requested: prompts = %q, output:\n%s", h.prompts, out)
	}

	e.reviewed(t, nil, ghReview(41, "reviewer", "Bot", "APPROVED", "Looks right."))
	if out := e.watch(t, h); strings.Contains(out, waits) || len(h.prompts) != 1 {
		t.Errorf("approved: prompts = %q, output:\n%s", h.prompts, out)
	}
}

// The watch never sends a lone approval, so the Merge button must not wait
// for that.
func TestMergeButtonAfterApproval(t *testing.T) {
	e := newButtonEnv(t)
	e.tg.cfg.AutoPRFeedback = true

	e.reviewed(t, nil, ghReview(41, "reviewer", "Bot", "APPROVED", "Looks right."))
	if got := reasons(e.look(t)); got != "" {
		t.Errorf("a bot's approval: %q", got)
	}

	e.reviewed(t, nil, ghReview(41, "bob", "User", "APPROVED", "But rename this."))
	if got := reasons(e.look(t)); got != "The agent has not had all PR comments." {
		t.Errorf("a person's approval with text: %q", got)
	}
}

func TestNewCommentsNoteAfterApproval(t *testing.T) {
	e := newButtonEnv(t)
	note := func() string { return captureStdout(t, func() { newCommentsNote(e.tg, buttonURL) }) }

	e.reviewed(t, nil, ghReview(41, "reviewer", "Bot", "APPROVED", "Looks right."))
	if out := note(); out != "" {
		t.Errorf("a bot's approval: %s", out)
	}

	e.reviewed(t, nil, ghReview(41, "reviewer", "Bot", "APPROVED", "Looks right."),
		ghReview(42, "reviewer", "Bot", "COMMENTED", "One more thing."))
	if out := note(); !strings.Contains(out, "The PR has 2 new comments") {
		t.Errorf("with one more review: %q", out)
	}
}
