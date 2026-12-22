package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/mux"
)

// phoneSaw posts the reply the phone app showed, as the app does once a
// done agent's screen is on the phone.
func phoneSaw(t *testing.T, a *app, pane, reply string) int {
	t.Helper()
	rm := newPhoneServer(a, nil, nil)
	w := httptest.NewRecorder()
	rm.Mux().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/agents/"+pane+"/seen", strings.NewReader(`{"reply":"`+reply+`"}`)))
	return w.Code
}

// A reply you read on the phone counts as seen, as if you had looked at
// the agent at the desk: auto gc after the merge removes the worktree,
// although Herdr still shows the agent as done.
func TestAutoGCSeenOnPhone(t *testing.T) {
	a, m, primary, wt, _ := autoGCEnv(t, "herdr")
	m.status = map[string]string{"t1": "done", "t2": "idle"}
	state := "MERGED"
	ew, _, runs := gcWatcher(t, a, &state)

	ew.check(nil, localFeat(primary, wt), nil)
	if *runs != 1 || !config.DirExists(wt) {
		t.Fatalf("gc ran %d times, worktree there %v; want it kept", *runs, config.DirExists(wt))
	}
	if code := phoneSaw(t, a, "p-t1", "term-t1:1"); code != http.StatusNoContent {
		t.Fatalf("seen: %d", code)
	}
	if m.status["t1"] != "done" {
		t.Fatal("the phone changed the agent's state at the desk")
	}
	ew.gcAt = time.Now().Add(-prLookEvery)
	ew.check(nil, localFeat(primary, wt), nil)
	if *runs != 2 || config.DirExists(wt) {
		t.Errorf("gc ran %d times, worktree there %v; want it removed after you read it on the phone", *runs, config.DirExists(wt))
	}
}

// The hourly run counts a reply read on the phone too.
func TestHourlyAutoGCSeenOnPhone(t *testing.T) {
	a, m, primary, wt, run := autoGCEnv(t, "herdr")
	mergedAndDeleted(primary, run)
	m.status = map[string]string{"t1": "done"}
	if code := phoneSaw(t, a, "p-t1", "term-t1:1"); code != http.StatusNoContent {
		t.Fatalf("seen: %d", code)
	}
	a.autoGCLocked(nil)
	if config.DirExists(wt) {
		t.Error("the hourly run kept a worktree whose reply you read on the phone")
	}
}

// Only the reply the phone showed counts: one the agent finished after it
// is unseen again, and the phone cannot note a reply it did not show.
func TestAutoGCSeenOnPhoneNewerReply(t *testing.T) {
	a, m, _, wt, _ := autoGCEnv(t, "herdr")
	m.status = map[string]string{"t1": "done"}
	ended := map[string]endedPR{wt: {ghPR{Number: 12, State: "MERGED"}, "you/feat"}}
	if code := phoneSaw(t, a, "p-t1", "term-t1:1"); code != http.StatusNoContent {
		t.Fatalf("seen: %d", code)
	}
	m.replies = map[string]int64{"t1": 2} // you sent a prompt, it answered
	_, keep := a.gcPlan(gcScope{ended: ended, keepUnseen: true})
	if len(keep) != 1 || keep[0].reason != "PR #12 merged, but "+gcUnseen {
		t.Errorf("keep = %v; want the newer reply unseen", keep)
	}
	// Manual gc still removes it, and says so.
	remove, _ := a.gcPlan(gcScope{ended: ended})
	if len(remove) != 1 || remove[0].reason != "PR #12 merged ("+gcUnseen+")" {
		t.Errorf("gc: remove = %v", remove)
	}
	// A late note for the older reply is refused, and keeps nothing.
	if code := phoneSaw(t, a, "p-t1", "term-t1:1"); code != http.StatusConflict {
		t.Errorf("stale seen: %d, want 409", code)
	}
	if _, keep := a.gcPlan(gcScope{ended: ended, keepUnseen: true}); len(keep) != 1 {
		t.Errorf("keep = %v after a stale note", keep)
	}
	// Reading the newer one counts, and manual gc has no note then.
	if code := phoneSaw(t, a, "p-t1", "term-t1:2"); code != http.StatusNoContent {
		t.Fatalf("seen: %d", code)
	}
	remove, keep = a.gcPlan(gcScope{ended: ended, keepUnseen: true})
	if len(remove) != 1 || remove[0].reason != "PR #12 merged" || len(keep) != 0 {
		t.Errorf("remove %v, keep %v", remove, keep)
	}
}

// A reply noted for another terminal (an agent started again in the
// same pane) does not count, and Rex is not asked at all.
func TestSeenOnPhoneOtherTerminal(t *testing.T) {
	a, m, _, wt, _ := autoGCEnv(t, "herdr")
	m.status = map[string]string{"t1": "done"}
	if err := markSeen(mux.Agent{TerminalID: "term-old", CompletionSeq: 1}, nil); err != nil {
		t.Fatal(err)
	}
	if _, keep := a.gcPlan(gcScope{ended: map[string]endedPR{wt: {ghPR{Number: 12, State: "MERGED"}, "you/feat"}}, keepUnseen: true}); len(keep) != 1 {
		t.Errorf("keep = %v; want it kept", keep)
	}
}

// markSeen keeps one reply per terminal, drops the replies of agents that
// are gone, and drops none when the agents could not be asked.
func TestMarkSeen(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	a := mux.Agent{TerminalID: "term-a", CompletionSeq: 3}
	b := mux.Agent{TerminalID: "term-b", CompletionSeq: 5}
	if err := markSeen(a, nil); err != nil {
		t.Fatal(err)
	}
	if err := markSeen(b, nil); err != nil {
		t.Fatal(err)
	}
	seen := loadSeen()
	if !seenOnPhone(a, seen) || !seenOnPhone(b, seen) {
		t.Fatalf("seen = %v", seen)
	}
	a.CompletionSeq = 4
	if seenOnPhone(a, seen) {
		t.Error("a newer reply counts as seen")
	}
	if err := markSeen(a, []mux.Agent{a}); err != nil {
		t.Fatal(err)
	}
	seen = loadSeen()
	if len(seen) != 1 || !seenOnPhone(a, seen) {
		t.Errorf("seen = %v; want only term-a's newer reply", seen)
	}
	// An agent with no reply (Rex, an older Herdr) is never seen.
	if err := markSeen(mux.Agent{}, nil); err != nil || seenOnPhone(mux.Agent{}, map[string]string{"": ""}) {
		t.Errorf("no reply: %v", err)
	}
}
