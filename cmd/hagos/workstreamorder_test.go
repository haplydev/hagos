package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/workstream"
)

// orderTest is a workstream with the repos shop and ui, and a queue whose
// starts are only written down.
type orderTest struct {
	*newsTest
	qr  *queueRunner
	log string // the starts
}

func newOrderTest(t *testing.T) *orderTest {
	t.Helper()
	nt := newNewsTest(t)
	state, home := os.Getenv("XDG_STATE_HOME"), os.Getenv("XDG_CONFIG_HOME")
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	ot := &orderTest{newsTest: nt, log: fakeStarts(t)}
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("XDG_CONFIG_HOME", home)
	if err := os.Symlink(gitPath, filepath.Join(os.Getenv("PATH"), "git")); err != nil {
		t.Fatal(err)
	}
	ot.newRunner()
	return ot
}

// newRunner is the queue of a watch service that just started.
func (ot *orderTest) newRunner() { ot.qr = &queueRunner{a: &app{h: agentsMux{}}} }

// after starts a piece in ui as the lead, and it must wait.
func (ot *orderTest) after(refs ...string) *queueItem {
	ot.t.Helper()
	args := []string{"--repo", "ui"}
	for _, ref := range refs {
		args = append(args, "--start-after", ref)
	}
	ot.asLead(func() {
		if _, queued, err := ot.start(append(args, "use the button")...); err != nil || !queued {
			ot.t.Fatalf("--start-after %v: queued %v, %v", refs, queued, err)
		}
	})
	items := testQueue(ot.t).Items
	return items[len(items)-1]
}

// refusedAfter is a --start-after the lead may not give.
func (ot *orderTest) refusedAfter(want, ref string) {
	ot.t.Helper()
	ot.asLead(func() {
		if _, _, err := ot.start("--repo", "ui", "--start-after", ref, "use the button"); err == nil || !strings.Contains(err.Error(), want) {
			ot.t.Errorf("--start-after %s: %v, want an error with %q", ref, err, want)
		}
	})
}

// pass is one look of the queue. It gives what it started since the last one.
func (ot *orderTest) pass() string {
	ot.t.Helper()
	_ = os.Remove(ot.log)
	ot.qr.lastStart = time.Time{} // a minute later: the queue starts one a minute
	captureStdout(ot.t, func() { ot.qr.startNext() })
	data, _ := os.ReadFile(ot.log)
	return string(data)
}

func (ot *orderTest) waits(when, want string) {
	ot.t.Helper()
	started := ot.pass()
	items := testQueue(ot.t).Items
	if started != "" || len(items) == 0 {
		ot.t.Fatalf("%s: it did not wait: started %q, queue %+v", when, started, items)
	}
	if last := items[len(items)-1]; last.Failed != "" || !strings.Contains(last.Waits, want) {
		ot.t.Fatalf("%s: waits %q, failed %q, want %q", when, last.Waits, last.Failed, want)
	}
}

func (ot *orderTest) starts(when string) {
	ot.t.Helper()
	if started := ot.pass(); !strings.Contains(started, "use the button") || strings.Contains(started, "start-after") {
		for _, it := range testQueue(ot.t).Items {
			ot.t.Logf("in the queue: %+v", *it)
		}
		ot.t.Fatalf("%s: started %q", when, started)
	}
}

func (ot *orderTest) commit(repo string) string {
	ot.t.Helper()
	dir := filepath.Join(ot.repos, repo)
	if _, err := git.Run(dir, "commit", "-q", "--allow-empty", "-m", "work"); err != nil {
		ot.t.Fatal(err)
	}
	sha, err := git.Run(dir, "rev-parse", "HEAD")
	if err != nil {
		ot.t.Fatal(err)
	}
	return sha
}

func (ot *orderTest) deployed(env, app, sha, status string) {
	ot.t.Helper()
	db, err := workstream.DB()
	if err != nil {
		ot.t.Fatal(err)
	}
	d := deployRow{Repo: "acme/shop", Path: filepath.Join(ot.repos, "shop"), Env: env, App: app, Commit: sha, Status: status}
	if _, _, err := insertDeploy(db, d, time.Now()); err != nil {
		ot.t.Fatal(err)
	}
}

func mergedAs(n int, sha string) func(*pluginEvent) {
	return func(ev *pluginEvent) {
		withPR(n)(ev)
		ev.PR.Commit = sha
	}
}

// row makes the piece show in hagos list too.
func (ot *orderTest) row(repo, name, status string) worktreeState {
	wt := ot.piece(repo, name, status)
	r := piece("vipps", repo, name, status)
	r.Path = wt.Path
	ot.rows = append(ot.rows, r)
	return wt
}

func TestStartAfterMerged(t *testing.T) {
	ot := newOrderTest(t)
	button := ot.row("shop", "button", "working")

	it := ot.after("button=merged")
	if it.Waits != "until button (shop) is merged" || it.Job == "" || slices.Contains(it.Args, "--start-after") {
		t.Fatalf("queued: %+v", it)
	}
	ot.waits("nothing happened", "until button (shop) is merged")

	// The PR of another piece with the same name in another repo is not it.
	other := button
	other.GitHub, other.Repo = "acme/ui", "ui"
	ot.happened("merged", other, 10*time.Second, withPR(1))
	ot.happened("done", button, 10*time.Second)
	ot.waits("something else happened", "until button (shop) is merged")

	// One that is too fresh is read the next time, not missed.
	ot.happened("merged", button, 0, withPR(4))
	ot.waits("just now", "until button (shop) is merged")
	ot.happened("merged", button, 6*time.Second, withPR(4))
	ot.newRunner()
	ot.starts("merged")
}

// The merged event is saved in the queue, and auto gc then removes the
// worktree: that is not the end of the wait.
func TestStartAfterTwo(t *testing.T) {
	ot := newOrderTest(t)
	button, keys := ot.row("shop", "button", "working"), ot.row("shop", "keys", "working")
	ot.after("button=merged", "shop/keys=merged")

	ot.happened("merged", button, 20*time.Second, withPR(4))
	ot.happened("destroyed", button, 19*time.Second)
	ot.rows = ot.rows[1:]
	ot.waits("one of two", "until keys (shop) is merged")

	ot.newRunner() // it goes on from what is saved
	ot.waits("after a restart", "until keys (shop) is merged")
	ot.happened("merged", keys, 6*time.Second, withPR(5))
	ot.starts("both")
}

func TestStartAfterNever(t *testing.T) {
	for typ, want := range map[string]string{"closed": "its PR was closed without a merge", "destroyed": "its worktree was removed"} {
		t.Run(typ, func(t *testing.T) {
			ot := newOrderTest(t)
			button := ot.row("shop", "button", "working")
			ot.after("button=merged")

			ot.happened(typ, button, 10*time.Second)
			started := ot.pass()
			it := testQueue(t).Items[0]
			if started != "" || !strings.Contains(it.Failed, want) || it.Waits != "" {
				t.Fatalf("started %q, failed %q, waits %q", started, it.Failed, it.Waits)
			}

			// The lead hears of it, as of any start that failed.
			evs, err := readEventLog(0)
			if err != nil {
				t.Fatal(err)
			}
			last := evs[len(evs)-1]
			if last.Type != "failed" || last.Task.Labels[workstreamLabel] != "vipps" ||
				!strings.Contains(last.Error, want) || !strings.Contains(last.Error, "hagos queue start 1 starts it anyway") {
				t.Errorf("the last event: %+v", last)
			}

			if ot.pass(); len(testQueue(t).Items) != 1 {
				t.Error("it was started, or told again")
			}
		})
	}
}

func TestStartAfterDeployed(t *testing.T) {
	ot := newOrderTest(t)
	button := ot.row("shop", "button", "working")
	first := ot.commit("shop")

	ot.refusedAfter("never told of a deploy of shop to production", "button=deployed")
	ot.deployed("staging", "", first, "succeeded")
	ot.deployed("production", "", first, "failed")
	ot.refusedAfter("never told of a deploy of shop to production", "button=deployed")
	ot.deployed("production", "", first, "succeeded")

	ot.after("button=deployed")
	ot.waits("not merged", "until button (shop) is deployed to production")
	merge := ot.commit("shop")
	ot.happened("merged", button, 10*time.Second, mergedAs(4, merge))
	ot.waits("merged, not deployed", "is deployed to production (merged)")

	// Not staging, and not a deploy that failed.
	ot.deployed("staging", "", merge, "succeeded")
	ot.deployed("production", "", merge, "failed")
	ot.waits("not live", "is deployed to production (merged)")

	// Live, and then rolled back while the workstream is paused.
	ot.must("pause")
	ot.deployed("production", "", ot.commit("shop"), "succeeded")
	ot.waits("live and paused", "vipps is paused")
	ot.deployed("production", "", first, "succeeded")
	ot.must("resume")
	ot.waits("rolled back", "is deployed to production (merged)")

	ot.deployed("production", "", merge, "succeeded")
	ot.starts("live")
}

// A deploy Hagos cannot read is no reason to start, nor to give up.
func TestStartAfterDeployedNotKnown(t *testing.T) {
	ot := newOrderTest(t)
	button := ot.row("shop", "button", "working")
	merge := ot.commit("shop")
	ot.deployed("production", "", strings.Repeat("a", 40), "succeeded")
	ot.after("button=deployed")

	ot.happened("merged", button, 10*time.Second, mergedAs(4, merge))
	ot.waits("a commit that is nowhere", "Hagos cannot tell now")

	// Another app of the same repo has it.
	ot.deployed("production", "admin", merge, "succeeded")
	ot.starts("live in one app")
}

// A piece can wait for one that is in the queue itself.
func TestStartAfterQueued(t *testing.T) {
	ot := newOrderTest(t)
	button := ot.row("shop", "button", "working")
	first := ot.after("button=merged")
	second := ot.after("1=merged")
	if first.ID != 1 || second.Waits != "until queued #1 (ui) is merged" {
		t.Fatalf("queued: %+v, then %+v", first, second)
	}
	ot.waits("the first waits", "until queued #1 (ui) is merged")

	ot.happened("merged", button, 20*time.Second, withPR(4))
	if got := ot.pass(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "--job "+first.Job) {
		t.Fatalf("started %q, want the first only", got)
	}
	ot.waits("the first left the queue", "Hagos has not seen its worktree yet")

	use := ot.piece("ui", "use-button", "working")
	use.Task = &fleet.EventTask{Job: first.Job, Labels: use.Task.Labels}
	ot.happened("started", use, 10*time.Second)
	ot.waits("the first runs", "until use-button (ui) is merged")

	use.Task = &fleet.EventTask{Labels: use.Task.Labels} // its agent was started again
	ot.happened("merged", use, 6*time.Second, withPR(5))
	ot.starts("the first is merged")
}

// One that comes in the queue during a pass has not been looked at, so it does
// not start in that pass.
func TestStartAfterDuringAPass(t *testing.T) {
	ot := newOrderTest(t)
	ot.row("shop", "button", "working")
	ot.qr.a.h = midPassMux{agents: func() {
		if len(testQueue(t).Items) == 1 {
			ot.after("button=merged")
		}
	}}
	if err := updateQueue(func(st *queueState) {
		st.Last = 1
		st.Items = []*queueItem{{ID: 1, Repo: "shop", Task: "other", Args: []string{"--", "other"}}}
	}); err != nil {
		t.Fatal(err)
	}

	if got := ot.pass(); !strings.Contains(got, "other") || strings.Contains(got, "use the button") {
		t.Errorf("started %q, want only the other work", got)
	}
}

// midPassMux runs agents when the queue asks how many agents there are.
type midPassMux struct {
	agentsMux
	agents func()
}

func (m midPassMux) Agents() ([]mux.Agent, error) {
	m.agents()
	return nil, nil
}

func TestQueueRemoveWaitedFor(t *testing.T) {
	ot := newOrderTest(t)
	ot.row("shop", "button", "working")
	ot.after("button=merged")
	ot.after("1=merged")

	var err error
	out := captureStdout(t, func() { err = (&app{h: ot.h}).queueCmd([]string{"rm", "1"}) })
	if err != nil || !strings.Contains(out, "#2 waits for #1, which is gone now") {
		t.Errorf("rm: %v\n%s", err, out)
	}
	ot.waits("the first is gone", "it left the queue")
}

func TestStartAfterRefused(t *testing.T) {
	ot := newOrderTest(t)
	ot.row("shop", "button", "working")
	ot.row("ui", "one", "working")
	ot.row("ui", "two", "working")

	ot.refusedAfter("takes <piece>=merged", "button")
	ot.refusedAfter("takes <piece>=merged", "=merged")
	ot.refusedAfter("takes <piece>=merged, <piece>=released or <piece>=deployed", "button=live")
	ot.refusedAfter("has no piece login. It has: button (shop)", "login=merged")
	ot.refusedAfter("more than one piece ui", "ui=merged")

	ot.rows[0].Status, ot.rows[0].PR = "idle", &fleet.ListPR{State: "closed"}
	ot.refusedAfter("closed without a merge", "button=merged")
	ot.update(func(w *workstream.Workstream) { w.Repos[0].GitHub = "" })
	ot.refusedAfter("no origin on GitHub", "button=merged")

	if q := testQueue(t); len(q.Items) != 0 {
		t.Errorf("a refused start is in the queue: %+v", q.Items)
	}
}

// What is so already is no reason to wait. The repo names its only piece.
func TestStartAfterSoAlready(t *testing.T) {
	ot := newOrderTest(t)
	ot.row("shop", "button", "idle")
	ot.rows[0].PR = &fleet.ListPR{State: "merged", URL: "https://github.com/acme/shop/pull/4"}

	ot.asLead(func() {
		if _, queued, err := ot.start("--repo", "ui", "--start-after", "shop=merged", "use the button"); err != nil || queued {
			t.Errorf("queued %v, %v", queued, err)
		}
	})
}

func TestStartAfterFlag(t *testing.T) {
	newStreamTest(t)
	for want, argv := range map[string][]string{
		"for the lead of a workstream": {"--start-after", "a=merged", "do it"},
		"not for hagos queue":          {"queue", "--start-after", "a=merged"},
		"not for hagos ws":             {"ws", "a new goal", "--start-after=a=merged"},
	} {
		if err := startOptions(t, argv...).checkOrder(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want an error with %q", argv, err, want)
		}
	}

	argv := []string{"--start-after", "a=merged", "--repo", "ui", "--start-after=b=merged", "--", "--start-after", "x"}
	want := []string{"--repo", "ui", "--", "--start-after", "x"}
	if got := withoutOrder(argv); !slices.Equal(got, want) {
		t.Errorf("withoutOrder = %q, want %q", got, want)
	}
	if got := queueArgs(argv); !slices.Equal(got, want[2:]) {
		t.Errorf("queueArgs = %q, want %q", got, want[2:])
	}
}

// After ws end --force the queued piece still waits, so the watch goes on to
// follow the PRs.
func TestStartAfterEnded(t *testing.T) {
	ot := newOrderTest(t)
	ot.row("shop", "button", "working")
	ot.after("button=merged")

	if out := ot.must("show"); !strings.Contains(out, "until button (shop) is merged") || !strings.Contains(out, "the turn of queued #1 (ui)") {
		t.Errorf("ws show:\n%s", out)
	}
	out := captureStdout(t, func() { _ = (&app{h: ot.h}).queueList() })
	if !strings.Contains(out, "waits: until button (shop) is merged") || strings.Contains(out, "starts these right away") {
		t.Errorf("hagos queue:\n%s", out)
	}

	ot.update(func(w *workstream.Workstream) { w.Ended = time.Now() })
	if !streamsRun() {
		t.Error("a piece waits for a merge, and nothing follows the PRs")
	}

	if err := updateQueue(func(st *queueState) { st.Items = nil }); err != nil {
		t.Fatal(err)
	}
	if streamsRun() {
		t.Error("nothing waits, and the PRs are still followed")
	}
}

// The lead starts a queued piece by hand at the limit, so it goes back in the
// queue. It keeps its id, as another piece waits for it.
func TestQueuedAgainKeepsItsJob(t *testing.T) {
	ot := newOrderTest(t)
	ot.row("shop", "button", "working")
	ot.row("shop", "keys", "working")
	first := ot.after("button=merged")
	ot.after("1=merged")

	ot.asLead(func() {
		args := append([]string{"--now", "--repo", "ui", "--job", first.Job}, first.Args...)
		if _, queued, err := ot.start(args...); err != nil || !queued {
			t.Fatalf("at the limit: queued %v, %v", queued, err)
		}
	})

	items := testQueue(t).Items
	if len(items) != 3 || items[2].Job != first.Job {
		t.Fatalf("queued again: %+v, want the job %s", *items[len(items)-1], first.Job)
	}

	// queue start then takes the old one out. The other names the new one.
	if err := updateQueue(func(st *queueState) { st.remove(1) }); err != nil {
		t.Fatal(err)
	}
	ot.pass()
	if it := testQueue(t).find(2); it == nil || it.Waits != "until queued #3 (ui) is merged" {
		t.Errorf("the piece behind it: %+v", it)
	}
}

// One you start by hand waits for nothing any more, so hagos wait counts it.
func TestQueueStartByHandClearsTheWait(t *testing.T) {
	ot := newOrderTest(t)
	ot.row("shop", "button", "working")
	ot.after("button=merged")

	// The start runs this test binary, which does not know --now and fails.
	captureStdout(t, func() { _ = (&app{h: ot.h}).queueStartNow(1) })
	if it := testQueue(t).Items[0]; it.Waits != "" || it.Failed == "" {
		t.Errorf("waits %q, failed %q", it.Waits, it.Failed)
	}
}

// The queue looks at a copy, so a piece can be started by hand before it writes
// down why it waits, or gives it up.
func TestQueueWaitAfterAStartByHand(t *testing.T) {
	ot := newOrderTest(t)
	ot.row("shop", "button", "working")
	seen := ot.after("button=merged")

	if err := updateQueue(func(st *queueState) {
		found := st.find(1)
		found.Starting, found.Waits = time.Now(), ""
	}); err != nil {
		t.Fatal(err)
	}
	ot.qr.wait(seen, "until something else")
	captureStdout(t, func() { ot.qr.fail(seen, "the other PR was closed", "") })

	if it := testQueue(t).Items[0]; it.Waits != "" || it.Failed != "" || it.Starting.IsZero() {
		t.Errorf("it starts: %+v", it)
	}

	evs, err := readEventLog(0)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(evs, func(ev pluginEvent) bool { return ev.Type == "failed" }) {
		t.Error("the lead is told that it could not start")
	}
}

// hagos wait does not wait for a piece that waits for a merge: that can take
// days.
func TestWaitLeavesOrderedPieces(t *testing.T) {
	ot := newOrderTest(t)
	ot.row("shop", "button", "done")
	ot.after("button=merged")

	wait := func() (string, error) {
		var err error
		o := startOptions(t, "wait", "--label", "workstream=vipps", "--timeout", "1ms")
		out := captureStdout(t, func() { err = (&app{o: o, h: ot.h}).waitCmd(nil) })
		return out, err
	}
	if out, err := wait(); err != nil || !strings.Contains(out, "button") {
		t.Errorf("the other piece is done: %v\n%s", err, out)
	}

	ot.rows = nil
	if _, err := wait(); err != nil {
		t.Errorf("only the waiting piece is left: %v", err)
	}
}
