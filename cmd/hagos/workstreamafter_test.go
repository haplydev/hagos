package main

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
)

// A piece in the queue waits for the new one only, also when the old one is
// done.
func TestAfterInTheQueue(t *testing.T) {
	ot := newOrderTest(t)
	button, keys := ot.row("shop", "button", "working"), ot.row("shop", "keys", "working")
	ot.after("button=merged")

	if out := ot.must("after", "1", "keys=merged"); !strings.Contains(out, "queued #1 (ui) waits until keys (shop) is merged.") {
		t.Errorf("it says:\n%s", out)
	}
	ot.happened("merged", button, 10*time.Second, withPR(4))
	ot.waits("the old one is merged", "until keys (shop) is merged")

	ot.happened("merged", keys, 6*time.Second, withPR(5))
	ot.rows = ot.rows[1:] // max_children is 2
	ot.starts("the new one is merged")
}

// Work that waits for room only can get an order too.
func TestAfterForWorkWithNoOrder(t *testing.T) {
	ot := newOrderTest(t)
	button := ot.row("shop", "button", "working")
	ot.row("shop", "keys", "working") // max_children is 2
	ot.asLead(func() {
		if _, queued, err := ot.start("--repo", "ui", "use the button"); err != nil || !queued {
			t.Fatalf("queued %v, %v", queued, err)
		}
	})

	ot.must("after", "ui", "button=merged")
	ot.rows = ot.rows[:1]
	ot.waits("room, but not its turn", "until button (shop) is merged")
	ot.happened("merged", button, 6*time.Second, withPR(4))
	ot.starts("merged")
}

// The other piece was closed, and a new one does its work.
func TestAfterForAPieceThatGaveUp(t *testing.T) {
	ot := newOrderTest(t)
	button := ot.row("shop", "button", "working")
	ot.after("button=merged")
	ot.happened("closed", button, 10*time.Second)
	ot.pass()
	if it := testQueue(t).Items[0]; !strings.Contains(it.Failed, "hagos workstream after 1 <piece>=merged --workstream vipps") {
		t.Fatalf("failed: %q", it.Failed)
	}

	again := ot.row("shop", "button-2", "working")
	ot.must("after", "1", "button-2=merged", "--workstream", "vipps")
	ot.waits("a new order", "until button-2 (shop) is merged")
	ot.happened("merged", again, 6*time.Second, withPR(5))
	ot.rows = ot.rows[1:] // max_children is 2
	ot.starts("merged")
}

// The lead was busy when a piece could not start. What it is told later goes by
// how the piece is then.
func TestNewsOfAStartThatFailed(t *testing.T) {
	gaveUp := func(t *testing.T) *orderTest {
		ot := newOrderTest(t)
		button := ot.row("shop", "button", "working")
		ot.after("button=merged")
		ot.happened("closed", button, 10*time.Second)
		ot.pass()
		if it := testQueue(t).Items[0]; it.Failed == "" {
			t.Fatalf("it did not give up: %+v", it)
		}
		return ot
	}

	told := func(ot *orderTest, when, want string) {
		ot.t.Helper()
		evs, err := readEventLog(0)
		if err != nil {
			ot.t.Fatal(err)
		}
		w := ot.get("vipps")
		news, err := newsFor(w, evs, nil)
		if err != nil {
			ot.t.Fatal(err)
		}

		var got []string
		for _, it := range digest(w, news, ot.trees, testQueue(ot.t).Items, func(worktreeState) (string, bool) { return "", false }) {
			switch {
			case it.ev.Type == "failed" && it.held != "":
				got = append(got, "later")
			case it.ev.Type == "failed":
				got = append(got, "told")
			}
		}
		if strings.Join(got, " ") != want {
			ot.t.Errorf("%s: %q, want %q", when, got, want)
		}
	}

	change := func(ot *orderTest, f func(st *queueState)) {
		ot.t.Helper()
		if err := updateQueue(f); err != nil {
			ot.t.Fatal(err)
		}
	}

	// madeBy is a worktree the start of job made. The watch then says started.
	madeBy := func(ot *orderTest, job string) worktreeState {
		wt := ot.row("ui", "use-button", "working")
		task := *wt.Task
		task.Job = job
		wt.Task = &task
		ot.trees[wt.key()] = wt
		ot.happened("started", wt, 0)
		return wt
	}

	t.Run("a new order", func(t *testing.T) {
		ot := gaveUp(t)
		told(ot, "it gave up", "told")
		again := ot.row("shop", "button-2", "working")
		ot.must("after", "1", "button-2=merged")
		told(ot, "it waits again", "")

		ot.happened("closed", again, 10*time.Second)
		ot.pass()
		told(ot, "it gave up again", "told")
	})

	t.Run("started since", func(t *testing.T) {
		ot := gaveUp(t)
		job := testQueue(t).Items[0].Job
		change(ot, func(st *queueState) { st.Items = nil })
		told(ot, "dropped", "told")

		wt := madeBy(ot, job)
		told(ot, "it runs", "")
		ot.happened("merged", wt, 0, withPR(5))
		delete(ot.trees, wt.key())
		told(ot, "it ran", "")
	})

	// The watch says started for the worktree of a start that failed too.
	t.Run("failed after its worktree was made", func(t *testing.T) {
		ot := gaveUp(t)
		madeBy(ot, testQueue(t).Items[0].Job)
		told(ot, "no agent runs there", "told")
	})

	// hagos queue start sends no event of its own when it fails.
	t.Run("started by hand", func(t *testing.T) {
		ot := gaveUp(t)
		change(ot, func(st *queueState) { st.Items[0].Starting, st.Items[0].Failed = time.Now(), "" })
		told(ot, "it starts", "later")

		change(ot, func(st *queueState) {
			st.Items[0].Starting, st.Items[0].Failed = time.Time{}, "hagos queue start failed"
		})
		told(ot, "that failed too", "told")
	})
}

// The watch service itself sends nothing of it either, and is done with it.
func TestAfterNewsAreRead(t *testing.T) {
	ot := newOrderTest(t)
	button := ot.row("shop", "button", "working")
	it := ot.after("button=merged")
	ot.row("shop", "button-2", "working")
	ot.must("after", "1", "button-2=merged")
	ot.happened("failed", button, 5*time.Minute, func(ev *pluginEvent) {
		task := *ev.Task
		task.Job = it.Job
		ev.Task, ev.Worktree, ev.Branch = &task, "", ""
	})

	before := ot.get("vipps").Read
	ot.quiet("the piece waits again")
	if ot.get("vipps").Read <= before {
		t.Error("it looks at the same event each time")
	}
}

// A start that failed in itself does not start again because of a new order.
func TestAfterForAStartThatFailed(t *testing.T) {
	ot := newOrderTest(t)
	ot.row("shop", "button", "working")
	ot.after("button=merged")
	if err := updateQueue(func(st *queueState) { st.Items[0].Failed = "npm install failed" }); err != nil {
		t.Fatal(err)
	}

	ot.refused("could not start: npm install failed", "after", "1", "button=merged")
	if it := testQueue(t).Items[0]; it.Failed != "npm install failed" {
		t.Errorf("failed: %q", it.Failed)
	}
}

func TestAfterForAPieceThatRuns(t *testing.T) {
	ot := newOrderTest(t)
	button, keys := ot.row("shop", "button", "working"), ot.row("shop", "keys", "working")
	use := ot.row("ui", "use-button", "idle")

	// It was started with no order at all.
	if out := ot.must("after", "use-button", "button=merged"); !strings.Contains(out, "Hagos does not merge the PR of use-button (ui) until button (shop) is merged.") {
		t.Errorf("it says:\n%s", out)
	}
	ot.block("a first order", use, "until button (shop) is merged")
	if status := gitOut(t, use.Path, "status", "--porcelain"); strings.Contains(status, ".hagos") {
		t.Errorf("git sees the order:\n%s", status)
	}

	ot.must("after", "use-button", "button=merged", "keys=merged")
	ot.happened("merged", button, 10*time.Second, withPR(4))
	ot.block("one of two", use, "until keys (shop) is merged")
	ot.must("after", "use-button", "button=merged")
	ot.block("only what is merged", use, "")

	ot.must("after", "use-button", "keys=merged")
	ot.happened("closed", keys, 6*time.Second, withPR(5))
	ot.block("closed", use, "but its PR was closed without a merge")
	ot.must("after", "use-button", "--now")
	ot.block("let go", use, "")
}

func TestAfterRefused(t *testing.T) {
	ot := newOrderTest(t)
	ot.row("shop", "button", "working")
	ot.row("ui", "use-button", "idle")
	ot.row("ui", "done", "idle")
	ot.rows[2].PR = &fleet.ListPR{State: "merged", URL: "https://github.com/acme/ui/pull/9"}
	ot.row("ui", "away", "working")
	ot.rows[3].Machine = "vm-1"

	for want, args := range map[string][]string{
		"pick one":                           {"use-button", "button=merged", "--now"},
		"has no piece nothing":               {"nothing", "button=merged"},
		"has no piece login":                 {"use-button", "login=merged"},
		"takes <piece>=merged":               {"use-button", "button"},
		"never told of a deploy":             {"use-button", "button=deployed"},
		"cannot wait for itself":             {"use-button", "use-button=merged"},
		"the PR of done (ui) is merged":      {"done", "button=merged"},
		"runs on vm-1":                       {"away", "button=merged"},
		"say what use-button waits for":      {"use-button"},
		"usage: hagos workstream":            {},
		"hagos workstream after does not ta": {"use-button", "button=merged", "--force"},
	} {
		ot.refused(want, append([]string{"after"}, args...)...)
	}
	for _, r := range ot.rows {
		if hasMergeOrder(r.Path) {
			t.Errorf("%s got an order", r.Name)
		}
	}
}

// One that starts just now is no more in the queue's hands, and not yet a
// worktree. Another item can have its number later.
func TestAfterWhileItStarts(t *testing.T) {
	ot := newOrderTest(t)
	ot.row("shop", "button", "working")
	ot.row("shop", "keys", "working")
	ot.after("button=merged")

	if err := updateQueue(func(st *queueState) { st.Items[0].Starting = time.Now() }); err != nil {
		t.Fatal(err)
	}
	ot.refused("starts just now", "after", "1", "keys=merged")

	st := testQueue(t)
	st.Items[0].Starting = time.Time{}
	look, err := ot.app().lookAtWork(true)
	if err != nil {
		t.Fatal(err)
	}
	queued := look.pieces(ot.get("vipps"))[2]
	if err := st.reorder(queued, "another-job", nil, 1, "until x"); err == nil || !strings.Contains(err.Error(), "left the queue") {
		t.Errorf("another item with its number: %v", err)
	}
	if it := st.Items[0]; it.Waits != "until button (shop) is merged" {
		t.Errorf("it waits %q", it.Waits)
	}
}

// ui merges after button, and keys starts after ui: then button cannot wait for
// keys, nor for ui.
func TestAfterNoCircle(t *testing.T) {
	ot := newOrderTest(t)
	button := ot.row("shop", "button", "working")
	use := ot.ordered("use-button", "button=merged")
	ot.after("use-button=merged") // #1

	ot.refused("button (shop) would wait for use-button (ui), which waits for button (shop)", "after", "button", "use-button=merged")
	ot.refused("button (shop) would wait for queued #1 (ui), which waits for use-button (ui), which waits for button (shop)", "after", "button", "1=merged")
	if hasMergeOrder(button.Path) {
		t.Fatal("it got the order")
	}

	// The other way round it is fine once the first wait is gone.
	ot.must("after", "use-button", "--now")
	ot.must("after", "button", "1=merged")
	ot.refused("which waits for use-button (ui)", "after", "use-button", "button=merged")
	ot.block("the old order", use, "")
	ot.block("the new order", button, "until queued #1 (ui) is merged")

	// A piece in the queue is held to it too.
	ot.refused("queued #1 (ui) would wait for button (shop), which waits for queued #1 (ui)", "after", "1", "button=merged")
}

// What is merged waits for nothing, whatever its order says.
func TestAfterAMergedPieceIsNoCircle(t *testing.T) {
	ot := newOrderTest(t)
	button := ot.row("shop", "button", "working")
	first := ot.commit("shop")
	ot.deployed("production", "", first, "succeeded")
	keys := ot.ordered("keys", "button=merged")

	// You merged keys on GitHub before its turn, and its agent still works.
	ot.rows[1].Status = "working"
	ot.happened("merged", keys, 10*time.Second, withPR(5))
	ot.rows[1].PR = &fleet.ListPR{State: "merged", URL: "https://github.com/acme/ui/pull/5"}
	ot.must("after", "button", "keys=merged")
	ot.block("merged already", button, "")
}

// Two changes at once, each fine alone, make no circle.
func TestAfterTwoAtOnce(t *testing.T) {
	ot := newOrderTest(t)
	button, keys := ot.row("shop", "button", "working"), ot.row("shop", "keys", "working")
	w := ot.get("vipps")

	errs := make([]error, 2)
	captureStdout(t, func() {
		var wg sync.WaitGroup
		wg.Go(func() { errs[0] = ot.app().workstreamAfter(w, "button", []string{"keys=merged"}) })
		wg.Go(func() { errs[1] = ot.app().workstreamAfter(w, "keys", []string{"button=merged"}) })
		wg.Wait()
	})
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Errorf("want one of them refused: %v", errs)
	}
	if hasMergeOrder(button.Path) == hasMergeOrder(keys.Path) {
		t.Error("want an order for one of them")
	}
}

// A piece that left the queue is known by its job to the ones that wait for it,
// until the log says where it went.
func TestAfterCircleByJob(t *testing.T) {
	ot := newOrderTest(t)
	button := ot.row("shop", "button", "working")
	first := ot.after("button=merged")
	use := ot.ordered("use-both", "1=merged")

	// #1 starts: its worktree is there, and no event yet.
	if err := updateQueue(func(st *queueState) { st.Items = nil }); err != nil {
		t.Fatal(err)
	}
	started := ot.row("ui", "started", "working")
	task := *started.Task
	task.Job = first.Job
	r, err := git.Find(started.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeTaskJSON(r, started.Path, &task); err != nil {
		t.Fatal(err)
	}

	ot.refused("started (ui) would wait for use-both (ui), which waits for started (ui)", "after", "started", "use-both=merged")
	ot.block("the first order", use, "is merged")
	ot.block("no order", button, "")
}

// The watch service works on copies. One it took before the order changed does
// not start the piece, give it up, or say the old reason.
func TestAfterWhileTheQueueLooks(t *testing.T) {
	ot := newOrderTest(t)
	button := ot.row("shop", "button", "working")
	ot.row("shop", "keys", "working")
	seen := ot.after("button=merged")
	ot.happened("merged", button, 10*time.Second, withPR(4))
	ot.must("after", "1", "keys=merged")

	started := true
	captureStdout(t, func() {
		ot.qr.wait(seen, "until the old one")
		ot.qr.fail(seen, "the old one was closed", "")
		if err := ot.qr.order.catchUp(seen); err != nil {
			t.Error(err)
		}
		started = ot.qr.start(seen, fleet.Placement{Machine: fleet.Machine{Local: true}})
	})
	if started {
		t.Error("it was started on its old order")
	}
	ot.waits("the new order", "until keys (shop) is merged")
}

// How far the log was read for the old order says nothing of the new one: what
// happened between the look and the change counts.
func TestAfterReadsTheLogAgain(t *testing.T) {
	ot := newOrderTest(t)
	button, keys := ot.row("shop", "button", "working"), ot.row("shop", "keys", "working")
	ot.after("button=merged")
	ot.happened("merged", keys, 20*time.Second, withPR(5))
	ot.happened("done", button, 10*time.Second)
	ot.waits("the log is read", "until button (shop) is merged") // past the merge of keys

	// The rows still say that keys is open, as when the look was just before.
	ot.must("after", "1", "keys=merged")
	ot.rows = ot.rows[1:] // max_children is 2
	ot.starts("keys was merged meanwhile")
}

// The order of the merge is in the arguments of the start, and stays.
func TestAfterKeepsTheMergeOrder(t *testing.T) {
	ot := newOrderTest(t)
	ot.row("shop", "button", "working")
	ot.row("shop", "keys", "working")
	if _, _, queued, err := ot.gate("--repo", "ui", "--start-after", "keys=merged", "--merge-after", "button=merged", "use both"); err != nil || !queued {
		t.Fatalf("queued %v, %v", queued, err)
	}

	out := ot.must("after", "1", "button=merged")
	if !strings.Contains(out, "Its PR has an order of its own (--merge-after), which stays: until button (shop) is merged") {
		t.Errorf("it says:\n%s", out)
	}
	if order := testQueue(t).Items[0].mergeOrder(); order == nil || order.After[0].Piece != "button (shop)" {
		t.Errorf("the order of the merge: %+v", order)
	}

	// It counts for a circle too.
	ot.refused("which waits for button (shop)", "after", "button", "1=merged")
}

// Ripple leaves the upgrade to the piece that now waits for the release.
func TestAfterReleasedHasTheLabel(t *testing.T) {
	rt := newReleaseTest(t)
	rt.makes(map[string]string{".": `{"name":"@acme/ui"}`})
	rt.published("@acme/ui", rt.commit("shop"))
	rt.push()
	rt.row("shop", "button", "working")
	rt.row("shop", "keys", "working")
	use := rt.row("ui", "use-button", "idle")
	rt.after("keys=merged")

	rt.must("after", "use-button", "button=released")
	rt.block("not released", use, "until button (shop) is released")
	task := readTaskJSON(use.Path)
	if task.Labels[upgradesLabel] != "@acme/ui" || task.Labels[workstreamLabel] != "vipps" {
		t.Errorf("the piece that runs has the labels %v", task.Labels)
	}

	for range 2 { // no second label the second time
		rt.must("after", "1", "button=released")
	}
	it := testQueue(t).Items[0]
	labels := slices.DeleteFunc(slices.Clone(it.Args), func(a string) bool { return !strings.HasPrefix(a, "--label=upgrades=") })
	if !slices.Equal(labels, []string{"--label=upgrades=@acme/ui"}) || it.labels()[workstreamLabel] != "vipps" {
		t.Errorf("the piece in the queue: %q", it.Args)
	}
}

// When the order cannot be written, the label does not stay either.
func TestAfterThatFailsChangesNothing(t *testing.T) {
	ot := newOrderTest(t)
	use := ot.row("ui", "use-button", "idle")
	if err := git.MkdirIn(use.Path, mergeOrderFile); err != nil { // a folder where the file goes
		t.Fatal(err)
	}

	err := giveMergeOrder(use.Path, &mergeOrder{After: []afterPiece{{State: afterReleased, Packages: "@acme/ui"}}})
	if err == nil {
		t.Fatal("no error")
	}
	if task := readTaskJSON(use.Path); task.Labels[upgradesLabel] != "" || task.Labels[workstreamLabel] != "vipps" {
		t.Errorf("the labels: %v", task.Labels)
	}
}

func TestAddUpgrades(t *testing.T) {
	after := []afterPiece{{Packages: "b,c"}, {State: afterMerged}, {Packages: "a"}}
	for old, want := range map[string]string{"": "a,b,c", "c,d": "a,b,c,d"} {
		if got := addUpgrades(old, after); got != want {
			t.Errorf("addUpgrades(%q) = %q, want %q", old, got, want)
		}
	}
	if got := addUpgrades("", nil); got != "" {
		t.Errorf("of nothing: %q", got)
	}
}
