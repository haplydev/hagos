package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/usage"
	"github.com/haplydev/hagos/internal/workstream"
)

// replies makes text the last reply of the agent in wt.
func (nt *newsTest) replies(wt worktreeState, text string) {
	nt.t.Helper()
	nt.said(wt.Path, text, time.Now())
}

// said makes text the last reply of the agent in the folder path.
func (nt *newsTest) said(path, text string, at time.Time) {
	nt.t.Helper()
	said, _ := json.Marshal(text)
	log := `{"type":"user","message":{"role":"user","content":"go"}}` + "\n" +
		`{"type":"assistant","timestamp":"` + at.UTC().Format(time.RFC3339) + `","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":` + string(said) + `}]}}` + "\n"

	dir := usage.ClaudeLogDir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		nt.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "s1.jsonl"), []byte(log), 0o644); err != nil {
		nt.t.Fatal(err)
	}
}

// later lets d go by since the lead was told of its pieces.
func (nt *newsTest) later(d time.Duration) {
	nt.update(func(w *workstream.Workstream) {
		for key, r := range w.Rounds {
			r.At = r.At.Add(-d)
			w.Rounds[key] = r
		}
	})
}

// leadBusyFor lets d go by since the lead could not be told of the stops.
func (nt *newsTest) leadBusyFor(d time.Duration) {
	for id, since := range nt.n.busy["vipps"] {
		nt.n.busy["vipps"][id] = since.Add(-d)
	}
}

func (nt *newsTest) wantTold(when string, want ...string) {
	nt.t.Helper()
	if len(nt.told) != len(want) {
		nt.t.Fatalf("%s: you were told %q, want %d", when, nt.told, len(want))
	}
	for i, part := range want {
		if !strings.Contains(nt.told[i], part) {
			nt.t.Errorf("%s: you were told %q, want %q in it", when, nt.told[i], part)
		}
	}
	nt.told = nil
}

func TestLeadHears(t *testing.T) {
	nt := newNewsTest(t)
	piece := nt.piece("shop", "button", "idle").Task

	if !leadHears(piece) {
		t.Error("a piece that is done is told to the lead, and you get it too")
	}
	if leadHears(readTaskJSON(nt.get("vipps").Lead)) || leadHears(nil) || leadHears(&fleet.EventTask{}) {
		t.Error("the lead itself, or other work, is quiet")
	}

	read := nt.get("vipps").Read
	nt.update(func(w *workstream.Workstream) { w.Read = 0 })
	if leadHears(piece) {
		t.Error("the watch has not looked at it yet: nobody is told")
	}
	nt.update(func(w *workstream.Workstream) { w.Read = read })

	nt.must("pause", "vipps")
	if leadHears(piece) {
		t.Error("paused: nobody is told")
	}
	nt.must("resume", "vipps")
	nt.update(func(w *workstream.Workstream) { w.Ended = time.Now() })
	if leadHears(piece) {
		t.Error("ended: nobody is told")
	}
	if leadHears(&fleet.EventTask{Labels: map[string]string{workstreamLabel: "none"}}) {
		t.Error("a workstream that is not here")
	}
}

// The lead is told by the event, so a worktree that gives none, or one
// without the label, is not quiet.
func TestLocalAgentEventTask(t *testing.T) {
	nt := newNewsTest(t)
	shop := nt.piece("shop", "button", "idle")
	fresh := func() {
		worktreeCache.Lock()
		defer worktreeCache.Unlock()
		worktreeCache.at = time.Time{}
	}
	fresh()
	t.Cleanup(fresh)

	var task *fleet.EventTask
	captureStdout(t, func() { task = nt.app().localAgentEvent("done", shop.Path, "claude") })
	if !leadHears(task) {
		t.Errorf("the piece's event has the task %+v", task)
	}
	evs, err := readEventLog(0)
	if err != nil || len(evs) == 0 || evs[len(evs)-1].Type != "done" {
		t.Errorf("the log: %+v, %v", evs, err)
	}

	if task := nt.app().localAgentEvent("done", t.TempDir(), "claude"); task != nil {
		t.Errorf("a folder that is no worktree gave the task %+v", task)
	}

	db, err := eventLogDB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER full_log BEFORE INSERT ON events BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	captureStdout(t, func() { task = nt.app().localAgentEvent("done", shop.Path, "claude") })
	if task != nil {
		t.Errorf("an event that is not in the log gave the task %+v", task)
	}
}

func TestQuestion(t *testing.T) {
	pr := pluginEvent{PR: &eventPR{Number: 1}}
	for _, c := range []struct {
		name string
		it   newsItem
		saw  pieceNow
		want string
	}{
		{"at the end", newsItem{ev: pr}, pieceNow{reply: "Done.\n\nWhich color\ndo you want?"}, "Which color do you want?"},
		{"before the choices", newsItem{ev: pr}, pieceNow{reply: "Which **one?**\n\n1. red\n\n2. blue\n"}, "Which **one?**"},
		{"long ago", newsItem{ev: pr}, pieceNow{reply: "Why was it red? See below.\n\nA\n\nB\n\nC"}, ""},
		{"a link", newsItem{ev: pr}, pieceNow{reply: "It is on https://x.test/?a=1 now."}, ""},
		{"no question", newsItem{ev: pr}, pieceNow{reply: "All is done."}, ""},
		{"done with a PR, not readable", newsItem{ev: pr}, pieceNow{}, ""},
		{"no PR, not readable", newsItem{}, pieceNow{}, "it stopped with no PR, and Hagos cannot read its last reply"},
		{"a plan", newsItem{plan: true}, pieceNow{reply: "x"}, "it wrote a plan, and waits for an answer to it"},
		{"a plan on another machine", newsItem{}, pieceNow{plan: true, reply: "x"}, "it wrote a plan, and waits for an answer to it"},
		{"its machine is away", newsItem{ev: pr}, pieceNow{away: true}, "it stopped, and Hagos could not ask its machine what it said"},
		{"a dialog", newsItem{yours: true}, pieceNow{reply: "Ok?"}, ""},
		{"codes for the terminal", newsItem{}, pieceNow{reply: "Red\x1b[31m?"}, "Red[31m?"},
	} {
		if got := question(c.it, c.saw); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}

	got := question(newsItem{}, pieceNow{reply: strings.Repeat("ø", 5000) + " Red or blue? I wait."})
	if len([]rune(got)) != questionLen || !strings.HasPrefix(got, "…") || !strings.HasSuffix(got, "Red or blue?") {
		t.Errorf("a long one: %d characters, %q", len([]rune(got)), got)
	}
}

func TestUnanswered(t *testing.T) {
	nt := newNewsTest(t)
	shop, ui := nt.piece("shop", "button", "idle"), nt.piece("ui", "icon", "idle")
	nt.replies(shop, "Red or blue?")
	nt.replies(ui, "The icon is there.")
	nt.happened("done", shop, 2*time.Minute)
	nt.happened("done", ui, 2*time.Minute)
	nt.one("both are done")

	nt.later(answerWait - time.Minute)
	nt.quiet("too early")
	nt.wantTold("too early")

	nt.later(time.Minute)
	nt.restart()
	nt.quiet("10 minutes")
	nt.wantTold("10 minutes", "vipps: a piece waits for an answer: button (shop): Red or blue? (the lead has not answered in 10 minutes)")

	nt.later(time.Hour)
	nt.restart()
	nt.quiet("an hour")
	nt.wantTold("an hour: once is enough")
}

// Failed checks are no answer.
func TestUnansweredChecksFail(t *testing.T) {
	nt := newNewsTest(t)
	shop := nt.piece("shop", "button", "idle")
	nt.replies(shop, "Red or blue?")
	nt.happened("done", shop, 2*time.Minute)
	nt.one("done")

	nt.update(func(w *workstream.Workstream) { w.Read = time.Now().Add(-time.Minute).UnixNano() })
	nt.checksFail(shop, checksNotSent, 10*time.Second)
	nt.later(answerWait)
	nt.quiet("the checks are too new to tell")
	nt.wantTold("10 minutes", "Red or blue?")
}

// Each of these ends the question, so you do not get it.
func TestAnswered(t *testing.T) {
	for name, answer := range map[string]func(nt *newsTest, wt worktreeState){
		"it works again":           func(nt *newsTest, _ worktreeState) { nt.status("button", "working") },
		"it stopped again":         func(nt *newsTest, wt worktreeState) { nt.happened("done", wt, 10*time.Second) },
		"its PR was merged":        func(nt *newsTest, wt worktreeState) { nt.happened("merged", wt, 10*time.Second, withPR(4)) },
		"it waits in a dialog now": func(nt *newsTest, _ worktreeState) { nt.status("button", "blocked") },
	} {
		t.Run(name, func(t *testing.T) {
			nt := newNewsTest(t)
			shop := nt.piece("shop", "button", "idle")
			nt.replies(shop, "Red or blue?")
			nt.happened("done", shop, 2*time.Minute)
			nt.one("done")

			// The next event comes after what the lead has read.
			nt.update(func(w *workstream.Workstream) { w.Read = time.Now().Add(-time.Minute).UnixNano() })
			answer(nt, shop)
			nt.later(answerWait)
			nt.quiet("answered")
			nt.wantTold("answered")

			nt.status("button", "idle")
			nt.tick()
			nt.wantTold("and later")
		})
	}
}

// A review of the piece goes first, and so does a pause of the lead's news:
// it was told of the question before that.
func TestUnansweredReviewAndPause(t *testing.T) {
	nt := newNewsTest(t)
	shop := nt.piece("shop", "button", "idle")
	nt.replies(shop, "Red or blue?")
	nt.happened("done", shop, 2*time.Minute)
	nt.one("done")

	nt.later(answerWait)
	saveAuto(shop.Path, autoState{Pending: true})
	nt.quiet("in review")
	nt.wantTold("in review")

	saveAuto(shop.Path, autoState{})
	nt.must("pause", "vipps")
	nt.quiet("paused")
	nt.wantTold("paused", "Red or blue?")
}

// The piece is on another branch now, so the watch does not find it by what
// it was. The question is not lost.
func TestUnansweredOtherBranch(t *testing.T) {
	nt := newNewsTest(t)
	shop := nt.piece("shop", "button", "idle")
	nt.replies(shop, "Red or blue?")
	nt.happened("done", shop, 2*time.Minute)
	nt.one("done")

	shop.Branch = "you/other"
	nt.trees[shop.key()] = shop
	nt.later(answerWait)
	nt.quiet("on another branch")
	nt.wantTold("on another branch", "button (shop): Red or blue?")
}

// A plan is answered as a question is.
func TestUnansweredPlan(t *testing.T) {
	nt := newNewsTest(t)
	shop := nt.piece("shop", "button", "idle")
	if err := git.WriteIn(shop.Path, planFile, []byte("Make it red.\nconfidence: 4/5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(time.Minute) // after its last commit
	if err := os.Chtimes(filepath.Join(shop.Path, planFile), at, at); err != nil {
		t.Fatal(err)
	}

	nt.happened("done", shop, 2*time.Minute)
	nt.one("done")
	nt.later(answerWait)
	nt.quiet("no answer")
	nt.wantTold("no answer", "button (shop): it wrote a plan")
}

// The lead works for long, so it does not know of the question yet.
func TestLeadBusy(t *testing.T) {
	nt := newNewsTest(t)
	shop, ui := nt.piece("shop", "button", "idle"), nt.piece("ui", "icon", "idle")
	nt.replies(shop, "Red or blue?")
	nt.replies(ui, "Round or square?")
	nt.status("vipps", "working")

	nt.happened("done", ui, 2*time.Minute)
	nt.quiet("the first look")
	nt.leadBusyFor(answerWait - time.Minute)
	nt.quiet("too early")
	nt.wantTold("too early")

	nt.happened("done", shop, 90*time.Second)
	nt.quiet("one more")
	nt.leadBusyFor(time.Minute)
	nt.quiet("the lead works")
	nt.wantTold("the lead works", "icon (ui): Round or square? (the lead still works on something else)")
	nt.restart()
	nt.quiet("again")
	nt.wantTold("again")

	// The lead gets both as before. You get only the one you did not have.
	nt.status("vipps", "idle")
	if got := nt.one("the lead is idle"); !strings.Contains(got, "icon (ui): done") || !strings.Contains(got, "button (shop): done") {
		t.Errorf("the message:\n%s", got)
	}
	nt.later(answerWait)
	nt.quiet("no answer")
	nt.wantTold("no answer", "button (shop): Red or blue?")
}

func TestLeadWaitsForYou(t *testing.T) {
	nt := newNewsTest(t)
	shop, ui := nt.piece("shop", "button", "idle"), nt.piece("ui", "icon", "idle")
	nt.replies(shop, "Red or blue?")
	nt.replies(ui, "The icon is there.")
	nt.happened("done", shop, 2*time.Minute)
	nt.happened("done", ui, 2*time.Minute)

	nt.status("vipps", "blocked")
	nt.quiet("the first look")
	nt.leadBusyFor(answerWait)
	nt.quiet("the lead waits")
	nt.wantTold("the lead waits", "button (shop): Red or blue? (the lead waits for you too)")
}

// The time a review took is not time the lead was busy.
func TestLeadBusyAfterReview(t *testing.T) {
	nt := newNewsTest(t)
	shop := nt.piece("shop", "button", "idle")
	nt.replies(shop, "Red or blue?")
	nt.status("vipps", "working")
	nt.happened("done", shop, 20*time.Minute)
	nt.quiet("before the review")
	nt.leadBusyFor(answerWait)

	saveAuto(shop.Path, autoState{Pending: true})
	nt.quiet("in review")
	saveAuto(shop.Path, autoState{})
	nt.quiet("just after the review")
	nt.wantTold("just after the review")

	nt.leadBusyFor(answerWait)
	nt.quiet("10 minutes after it")
	nt.wantTold("10 minutes after it", "Red or blue?")
}

// A machine that does not answer has not said that the piece asks nothing.
func TestLeadBusyMachineAway(t *testing.T) {
	nt := newNewsTest(t)
	wt := worktreeState{Machine: "vm-1", Name: "button", Path: "/w/button", Repo: "shop", GitHub: "acme/shop",
		Branch: "you/button", PR: 7, Task: &fleet.EventTask{Labels: map[string]string{workstreamLabel: "vipps"}}}
	nt.trees[wt.key()] = wt

	asked, fails := 0, true
	old := remoteInfo
	t.Cleanup(func() { remoteInfo = old })
	remoteInfo = func(*app, string, string) (*worktreeInfo, error) {
		asked++
		if fails {
			return nil, errors.New("ssh: timeout")
		}
		return &worktreeInfo{LastReply: &infoReply{Text: "Red or blue?"}}, nil
	}

	nt.status("vipps", "working")
	nt.happened("done", wt, 2*time.Minute)
	nt.quiet("the first look")
	nt.leadBusyFor(answerWait)
	nt.quiet("it is away")
	nt.quiet("the next look")
	if asked != 1 {
		t.Errorf("asked %d times in two looks, want once", asked)
	}
	nt.wantTold("it is away")

	fails = false
	nt.leadBusyFor(answerWait)
	nt.quiet("it is back")
	nt.wantTold("it is back", "button@vm-1 (shop): Red or blue?")
}

// Two starts of a lead failed, and you were told so. A piece that stops after
// that is not quiet, as no lead hears of it. With a lead that got the news it is.
func TestNotQuietWithoutLead(t *testing.T) {
	lt := newLeadTest(t)
	lt.failing = errors.New("no login")
	second := lt.piece("ui", "icon", "idle").Task
	if !leadHears(second) {
		t.Error("a lead may still start")
	}

	for range leadStartsMax + 1 {
		lt.waited("a start fails", noLeadAfter)
	}
	if w := lt.get("vipps"); w.LeadSaid != leadFailed {
		t.Fatalf("you were told %q, for the reason %q", lt.told, w.LeadSaid)
	}
	if leadHears(second) {
		t.Error("no lead can start, and the second piece is quiet")
	}

	lt.launch([]string{"--repo", config.LeadsRepo(), "--on", "local", "-b", "vipps", "--", "go on"})
	lt.status("vipps", "idle")
	lt.one("you started one")
	if !leadHears(second) {
		t.Error("a lead got the news, and the second piece is not quiet")
	}
}

// When it cannot save that you got a question, you get it once all the same.
func TestUnansweredNotSaved(t *testing.T) {
	nt := newNewsTest(t)
	shop := nt.piece("shop", "button", "idle")
	nt.replies(shop, "Red or blue?")
	nt.happened("done", shop, 2*time.Minute)
	nt.one("done")
	nt.later(answerWait)

	db, err := workstream.DB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER full BEFORE UPDATE ON workstreams BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	nt.quiet("the save fails")
	nt.quiet("it still fails")
	nt.wantTold("the save fails", "Red or blue?")

	if _, err := db.Exec(`DROP TRIGGER full`); err != nil {
		t.Fatal(err)
	}
	nt.quiet("it is saved")
	nt.quiet("after it")
	nt.wantTold("after it")
}
