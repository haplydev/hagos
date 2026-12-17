package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/phone"
)

// A long wait must be confirmed by the watch. The phone cannot turn
// one stale BLOCKED result, slow CI or a running review into a stall.
func TestMergeWaitAge(t *testing.T) {
	path := t.TempDir()
	t.Cleanup(func() { forgetMerge(path) })
	pull := cleanPull("abc")
	pull.MergeStateStatus = "BLOCKED"
	f := mergeFacts{pull: pull, head: pull.HeadRefOid}
	w := mergeObservation{url: "https://github.com/o/r/pull/7", number: 7, branch: "feat", pane: "p1", head: pull.HeadRefOid, block: f.blocker()}
	start := time.Now().Add(-githubBlockDelay)
	get := func() *phone.PRSummary { return waitingPR(path, "feat", "p1") }
	for at := start; at.Before(start.Add(githubBlockDelay)); at = at.Add(feedbackEvery) {
		w.record(path, at)
		if get() != nil {
			t.Fatal("unexplained block shown too early")
		}
	}
	w.record(path, start.Add(githubBlockDelay))
	pr := get()
	if pr == nil || !pr.Wait.Since.Equal(start) || !strings.Contains(pr.Wait.Reason, "(blocked)") || pr.Wait.Next == "" {
		t.Fatalf("missing delayed block: %+v", pr)
	}
	if waitingPR(path, "other", "p1") != nil || waitingPR(path, "feat", "p2") != nil {
		t.Error("showed another branch's or pane's wait")
	}
	w.head = "def"
	w.record(path, time.Now())
	if get() != nil {
		t.Fatal("new commit inherited the wait")
	}
	w.block = mergeFacts{pull: cleanPull("abc"), head: "abc", replies: true}.blocker()
	now := time.Now()
	w.record(path, now)
	w.record(path, now.Add(time.Second))
	if pr := get(); pr == nil || !pr.Wait.Since.Equal(now) || !strings.Contains(pr.Wait.Next, "hagos ship") {
		t.Fatalf("new reason should appear immediately and keep its start: %+v", pr)
	}
	w.url = "https://github.com/o/r/pull/8"
	w.record(path, now.Add(-time.Hour))
	if get() != nil {
		t.Error("stale watch result")
	}

	pull.Commits.Nodes = make([]checkCommit, 1)
	pull.Commits.Nodes[0].Commit.Rollup.State = "PENDING"
	if b := f.blocker(); b.next != "" || !strings.Contains(b.reason, "running") {
		t.Errorf("slow CI without auto_fix_checks: %+v", b)
	}
	for _, f := range []mergeFacts{
		{pull: cleanPull("abc"), head: "abc", reviewDue: true},
		{pull: cleanPull("abc"), agentBusy: true},
		{pull: cleanPull("abc"), feedback: 1},
	} {
		if b := f.blocker(); b.next != "" {
			t.Errorf("ordinary wait needs the owner: %+v", b)
		}
	}
}

// Run the watch with a real worktree whose PR has a newer commit. A
// phone refresh must not ask GitHub again or wait for the watch lock.
func TestWatchMergeWait(t *testing.T) {
	a, h, _, wt, _ := autoGCEnv(t, "herdr")
	writeSettings(t, wt, "auto_merge = true\nauto_review = false\n")
	stubViewer(t, "me", nil)
	const url = "https://github.com/o/r/pull/319"
	const gh = `#!/bin/sh
case "$1 $2" in
  "pr list") echo '[{"number":319,"url":"https://github.com/o/r/pull/319","state":"'"$PR_STATE"'","headRefOid":"abc123","author":{"login":"me"}}]' ;;
  "api graphql")
    case "$*" in *rollup=true*checks=false*) ;; *) exit 1 ;; esac
    echo '{"data":{"repository":{"pullRequest":{"number":319,"state":"OPEN","headRefName":"you/feat","headRefOid":"abc123","mergeStateStatus":"CLEAN"}}}}' ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(os.Getenv("PATH"), "gh"), []byte(gh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PR_STATE", "OPEN")
	wss, _ := h.Workspaces()
	tg, err := targetFor(wss[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := markForMerge(tg, url); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { forgetMerge(wt); delete(feedbackChecks, wt) })
	var since map[string]time.Time
	look := func(fresh bool) {
		if fresh {
			delete(feedbackChecks, wt)
		}
		agents, _ := h.Agents()
		a.prFeedback(wss, func() *watchLook {
			return &watchLook{at: time.Now(), agents: agents, since: since, reviewTabs: map[string]bool{"t2": true}}
		})
		feedbackRunning.Lock()
		defer feedbackRunning.Unlock()
		if feedbackChecks[wt] == nil {
			t.Fatal("watch skipped the worktree")
		}
	}
	// No phone PR cache yet.
	rm := phone.New(phone.Deps{Cfg: a.cfg, Mux: h, ReviewTabIDs: a.reviewTabIDs, WaitingPR: waitingPR}).Mux()
	row := func() phone.Agent {
		t.Helper()
		rec := httptest.NewRecorder()
		rm.ServeHTTP(rec, httptest.NewRequest("GET", "/api/state", nil))
		var state struct{ Agents []phone.Agent }
		if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil || len(state.Agents) != 1 {
			t.Fatalf("state: %v %s", err, rec.Body.String())
		}
		return state.Agents[0]
	}
	h.status["t1"] = "done"
	look(true)
	ag := row()
	if ag.Status != "done" || ag.PRNumber != 319 || ag.PR != url || ag.MergeWait == nil || !strings.Contains(ag.MergeWait.Next, "pull") {
		t.Fatalf("finished author with newer PR: %+v", ag)
	}
	h.status["t1"] = "idle" // the user read the reply
	since = map[string]time.Time{"p-t1|": time.Now()}
	for _, fresh := range []bool{false, true} {
		look(fresh)
		if read := row(); read.Status != "idle" || read.MergeWait == nil || !read.MergeWait.Since.Equal(ag.MergeWait.Since) {
			t.Fatalf("reading the reply reset the wait (fresh=%v): %+v", fresh, read)
		}
	}
	since = nil
	look(true)
	if again := row().MergeWait; again == nil || !again.Since.Equal(ag.MergeWait.Since) {
		t.Fatalf("lost the wait on refresh: %+v", again)
	}
	for _, tab := range []string{"t1", "t2"} {
		h.status[tab] = "working"
		if row().MergeWait != nil {
			t.Error("visible while author or reviewer is working")
		}
		look(false)
		h.status[tab] = "idle"
		if row().MergeWait != nil {
			t.Error("old wait returned before another observation")
		}
		look(true)
	}
	t.Setenv("PR_STATE", "CLOSED")
	look(true)
	if row().MergeWait != nil {
		t.Fatal("closed PR left a wait")
	}
	t.Setenv("PR_STATE", "OPEN")
	look(true)
	writeSettings(t, wt, "auto_merge = false\n")
	look(false)
	if row().MergeWait != nil {
		t.Fatal("disabled auto-merge left a wait")
	}
}
