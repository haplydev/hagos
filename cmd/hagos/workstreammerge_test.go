package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

// gate is a start the lead makes in ui, up to where the work would begin.
func (ot *orderTest) gate(args ...string) (a *app, rest []string, queued bool, err error) {
	ot.t.Helper()
	ot.asLead(func() {
		var argv []string
		argv, err = childArgs(args, startOptions(ot.t, args...))
		if err != nil {
			return
		}
		a = ot.app()
		a.o = startOptions(ot.t, argv...)
		if a.r, err = pickRepo(a.cfg, a.o.repo, Task{}); err != nil {
			return
		}
		captureStdout(ot.t, func() { rest, queued, err = a.pieceGate(argv, a.r.Name, a.r.Primary) })
	})
	return a, rest, queued, err
}

// ordered is a piece in ui that runs, and merges after refs.
func (ot *orderTest) ordered(name string, refs ...string) worktreeState {
	ot.t.Helper()
	args := []string{"--repo", "ui"}
	for _, ref := range refs {
		args = append(args, "--merge-after", ref)
	}
	a, _, queued, err := ot.gate(append(args, "use the button")...)
	if err != nil || queued {
		ot.t.Fatalf("--merge-after %v: queued %v, %v", refs, queued, err)
	}

	a.mergeOrder.Read -= int64(time.Hour) // the tests put events in the past
	wt := ot.row("ui", name, "idle")
	if err := a.mergeOrder.save(a.r, wt.Path); err != nil {
		ot.t.Fatal(err)
	}
	return wt
}

func (ot *orderTest) block(when string, wt worktreeState, want string) mergeBlock {
	ot.t.Helper()
	b := (&orderWatch{}).mergeBlock(wt.Path)
	if (want == "") != (b.reason == "") || !strings.Contains(b.reason, want) {
		ot.t.Errorf("%s: %+v, want %q", when, b, want)
	}
	return b
}

// The start goes on at once, on this machine, and the order is in the new
// worktree before the agent is.
func TestMergeAfterStarts(t *testing.T) {
	ot := newOrderTest(t)
	button := ot.row("shop", "button", "working")

	a, rest, queued, err := ot.gate("--repo", "ui", "--merge-after", "button=merged", "use the button")
	if err != nil || queued {
		t.Fatalf("queued %v, %v", queued, err)
	}
	if a.o.on != "local" || slices.Contains(rest, "--merge-after") || !strings.HasPrefix(rest[0], "--merge-order=") {
		t.Errorf("--on %q, then %q", a.o.on, rest)
	}

	a.o.branch = "use-button"
	out := captureStdout(t, func() { err = a.launch(Task{Kind: "prompt", ID: "use the button"}) })
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	path := filepath.Join(ot.repos, "ui", ".worktrees", "use-button")
	wt := worktreeState{Path: path}
	ot.block("started", wt, "holds it back until button (shop) is merged")
	if status := gitOut(t, path, "status", "--porcelain"); strings.Contains(status, ".hagos") {
		t.Errorf("git sees the order:\n%s", status)
	}

	ot.happened("merged", button, 10*time.Second, withPR(4))
	ot.block("merged", wt, "")
}

// One that finds no room, or that waits with its start too, keeps the order in
// the queue.
func TestMergeAfterFromTheQueue(t *testing.T) {
	ot := newOrderTest(t)
	ot.row("shop", "button", "working")
	ot.row("shop", "keys", "working") // max_children is 2

	if _, _, queued, err := ot.gate("--repo", "ui", "--merge-after", "button=merged", "use the button"); err != nil || !queued {
		t.Fatalf("queued %v, %v", queued, err)
	}
	if _, _, queued, err := ot.gate("--repo", "ui", "--start-after", "keys=merged", "--merge-after", "1=merged", "use both"); err != nil || !queued {
		t.Fatalf("queued %v, %v", queued, err)
	}

	items := testQueue(t).Items
	for i, want := range []string{"button (shop)", "queued #1 (ui)"} {
		o := startOptions(t, items[i].Args...)
		if items[i].On != "local" || !strings.Contains(o.mergeOrder, want) || len(o.mergeAfter)+len(o.startAfter) != 0 {
			t.Errorf("#%d on %q: %q", items[i].ID, items[i].On, items[i].Args)
		}
	}
	if items[0].Waits != "" || items[1].Waits != "until keys (shop) is merged" {
		t.Errorf("waits: %q, %q", items[0].Waits, items[1].Waits)
	}
	if ot.rows = ot.rows[1:]; !strings.Contains(ot.pass(), "--merge-order=") {
		t.Error("the queue starts it without the order")
	}
}

// The piece can run only here, but the lead did not name this machine: when it
// is full, the piece waits for room, at the start and in the queue. With the
// lead's own --on local it does not.
func TestMergeAfterWaitsForRoom(t *testing.T) {
	for name, c := range map[string]struct {
		args  []string
		waits bool
	}{
		"no --on":            {nil, true},
		"outside repos_dirs": {nil, true},
		"--on local":         {[]string{"--on", "local"}, false},
		"--now":              {[]string{"--now"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			ot := newOrderTest(t)
			ot.row("shop", "button", "working")
			dirs := func(dir string) {
				writeHomeConfig(t, "repos_dirs = ["+strconvQuote(dir)+"]\nmax_children = 2\n[machines.local]\nmax_agents = 1\nmax_load = 0\n")
			}
			dirs(ot.repos)
			full := agentsMux{agents: []mux.Agent{{Name: "x"}}}

			a, rest, queued, err := ot.gate(append(c.args, "--repo", "ui", "--merge-after", "button=merged", "use the button")...)
			if err != nil || queued {
				t.Fatalf("queued %v, %v", queued, err)
			}
			if name == "outside repos_dirs" { // as with ws adopt and --from
				a.cfg.ReposDirs = []string{t.TempDir()}
				dirs(a.cfg.ReposDirs[0])
			}
			a.h = full
			t.Setenv("HAGOS_SSH", filepath.Join(t.TempDir(), "no-ssh"))
			a.cfg.Machines["vm-1"] = config.MachineConfig{Target: "vm-1"} // it must not be asked
			task := parseTask(a.o.args, "", a.cfg)
			p, err := a.placeStart(&task)
			fleet.ReleaseClaim(p.Machine, p.Claim)
			nr := (*fleet.NoRoomError)(nil)
			if errors.As(err, &nr) != c.waits || !c.waits && (err != nil || !p.Machine.Local) {
				t.Fatalf("a start on a full machine = %q, %v", p.Machine.Name, err)
			}
			if nr != nil && strings.Contains(nr.Msg, "vm-1") {
				t.Errorf("it looked at another machine: %v", nr)
			}
			if name == "--now" {
				return // not kept in the queue
			}

			captureStdout(t, func() { err = a.enqueue(rest, "ui", a.r.Primary, &fleet.NoRoomError{Msg: "full"}) })
			if err != nil {
				t.Fatal(err)
			}
			ot.qr.a.h = full
			if started := ot.pass(); (started == "") != c.waits {
				t.Errorf("the queue of a full machine started %q", started)
			}
			if !c.waits {
				return
			}

			// The lead starts it by hand, but has no more pieces: it is in the
			// queue again, and still waits for room.
			ot.row("shop", "keys", "working")
			it := testQueue(t).Items[0]
			if _, _, queued, err := ot.gate(it.nowArgs("")...); err != nil || !queued {
				t.Fatalf("hagos queue start: queued %v, %v", queued, err)
			}
			_ = updateQueue(func(st *queueState) { st.remove(it.ID) })
			ot.rows = ot.rows[:1]
			if started := ot.pass(); started != "" {
				t.Errorf("in the queue again, a full machine started %q", started)
			}
			ot.qr.a.h = agentsMux{}
			if started := ot.pass(); !strings.Contains(started, "--on local") || !strings.Contains(started, "--merge-order=") {
				t.Errorf("with room it started %q", started)
			}
		})
	}
}

func TestMergeAfterRefused(t *testing.T) {
	ot := newOrderTest(t)
	ot.row("shop", "button", "working")
	for want, args := range map[string][]string{
		"--merge-after takes <piece>=merged": {"--merge-after", "button"},
		"has no piece login":                 {"--merge-after", "login=merged"},
		"never told of a deploy":             {"--merge-after", "button=deployed"},
		"drop --on any":                      {"--merge-after", "button=merged", "--on", "any"},
	} {
		if _, _, _, err := ot.gate(append(args, "--repo", "ui", "use the button")...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want an error with %q", args, err, want)
		}
	}

	a := &app{o: options{mergeAfter: []string{"button=merged"}}}
	if err := a.mergeOrderHere("ui", ""); err == nil || !strings.Contains(err.Error(), "ui is only on another one") {
		t.Errorf("a repo that is not here: %v", err)
	}
	for want, argv := range map[string][]string{
		"for the lead of a workstream": {"--merge-after", "a=merged", "do it"},
		"not for hagos queue":          {"queue", "--merge-after", "a=merged"},
	} {
		if err := startOptions(t, argv...).checkOrder(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want an error with %q", argv, err, want)
		}
	}
}

// A worktree that is there gets no order: another piece may wait for it, and
// then the two wait for each other. A start that failed halfway goes on.
func TestMergeAfterNoCircle(t *testing.T) {
	ot := newOrderTest(t)
	button := ot.row("shop", "button", "working")
	use := ot.ordered("use-button", "button=merged")

	a, _, _, err := ot.gate("--repo", "shop", "-b", "button", "--merge-after", "use-button=merged", "more")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.reuse(Task{}, "you/button", "button", button.Path); err == nil || !strings.Contains(err.Error(), "is there already") {
		t.Errorf("an order for a worktree that is there: %v", err)
	}
	if hasMergeOrder(button.Path) {
		t.Error("it got the order")
	}

	order, err := readMergeOrder(use.Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := order.sameAs(use.Path); err != nil {
		t.Errorf("the same start again: %v", err)
	}
}

func TestMergeAfterDeployed(t *testing.T) {
	ot := newOrderTest(t)
	button := ot.row("shop", "button", "working")
	first := ot.commit("shop")
	ot.deployed("production", "", first, "succeeded")
	use := ot.ordered("use-button", "button=deployed")
	ot.block("not merged", use, "until button (shop) is deployed to production")

	merge := ot.commit("shop")
	ot.happened("merged", button, 10*time.Second, mergedAs(4, merge))
	ot.happened("destroyed", button, 9*time.Second)
	ot.block("merged", use, "is deployed to production (merged)")
	ot.deployed("production", "", merge, "succeeded")
	ot.block("live", use, "")
	ot.deployed("production", "", first, "succeeded")
	ot.block("rolled back", use, "is deployed to production (merged)")
}

// When the other piece ends without a merge, you and the lead see why, and the
// PR can be let go.
func TestMergeAfterNever(t *testing.T) {
	ot := newOrderTest(t)
	button := ot.row("shop", "button", "working")
	use := ot.ordered("use-button", "button=merged")

	ot.happened("closed", button, 2*time.Minute, withPR(4))
	b := ot.block("closed", use, "it was to merge after button (shop) was merged, but its PR was closed without a merge")
	if !strings.Contains(b.next, "hagos workstream after use-button --now --workstream vipps") {
		t.Errorf("next: %q", b.next)
	}
	if got := ot.one("closed"); !strings.Contains(got, "PR #4 was closed. Hagos does not merge use-button now") {
		t.Errorf("the lead is told:\n%s", got)
	}

	ot.refused("say what use-button waits for", "after", "use-button")
	ot.refused("has no piece login", "after", "login", "--now")
	if out := ot.must("after", "button", "--now"); !strings.Contains(out, "does not wait for another piece") {
		t.Errorf("a piece with no order:\n%s", out)
	}
	for range 2 { // the second time there is nothing to do
		ot.must("after", "use-button", "--now")
		ot.block("let go", use, "")
	}

	ot.after("use-button=merged")
	ot.refused("hagos queue start 1 starts it now", "after", "1", "--now")
}

// The piece it waits for can be dropped from the queue. That looks as one that
// starts just now, so the phone app shows it only when it stays so.
func TestMergeAfterDropped(t *testing.T) {
	ot := newOrderTest(t)
	ot.row("shop", "button", "working")
	ot.after("button=merged")
	use := ot.ordered("use-both", "1=merged")
	if b := ot.block("queued", use, "until queued #1 (ui) is merged"); b.next != "" {
		t.Errorf("queued: next %q", b.next)
	}

	if err := updateQueue(func(st *queueState) { st.Items = nil }); err != nil {
		t.Fatal(err)
	}
	if b := ot.block("dropped", use, "it left the queue"); !strings.Contains(b.next, "after use-both --now") || b.after != githubBlockDelay {
		t.Errorf("dropped: next %q after %s", b.next, b.after)
	}
}

// An order Hagos cannot read is no reason to merge.
func TestMergeAfterBroken(t *testing.T) {
	ot := newOrderTest(t)
	ot.row("shop", "button", "working")
	use := ot.ordered("use-button", "button=merged")

	if err := git.WriteIn(use.Path, mergeOrderFile, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	ot.block("broken", use, "Hagos cannot see if another piece must merge first")
	ot.must("after", "use-button", "--now")
	ot.block("let go", use, "")
}

func TestMergeAfterInShow(t *testing.T) {
	ot := newOrderTest(t)
	button := ot.row("shop", "button", "idle")
	ot.ordered("use-button", "button=merged")
	for i := range ot.rows {
		ot.rows[i].PR = &fleet.ListPR{State: "open", URL: "https://github.com/acme/x/pull/1"}
	}

	out := ot.must("show")
	if !strings.Contains(out, "its merge waits until button (shop) is merged") || !strings.Contains(out, "the PR of button (shop); the turn of use-button (ui)") {
		t.Errorf("ws show:\n%s", out)
	}
	ot.happened("merged", button, 10*time.Second, withPR(1))
	if out := ot.must("show"); strings.Contains(out, "its merge waits") {
		t.Errorf("ws show after the merge:\n%s", out)
	}
}

// After ws end --force the order stays, so the watch goes on to follow the PRs
// as long as the worktree is there.
func TestMergeAfterEnded(t *testing.T) {
	ot := newOrderTest(t)
	ot.row("shop", "button", "working")
	use := ot.ordered("use-button", "button=merged")

	ot.must("end", "vipps", "--force")
	order, err := readMergeOrder(use.Path)
	if err != nil {
		t.Fatal(err)
	}
	late := ot.row("ui", "late", "working") // it was in the queue then
	if err := order.save(&git.Repo{Primary: filepath.Join(ot.repos, "ui")}, late.Path); err != nil {
		t.Fatal(err)
	}
	if err := saveEventState(eventState{At: time.Now(), Worktrees: ot.trees}); err != nil {
		t.Fatal(err)
	}
	if !streamsRun() {
		t.Error("a merge waits for another one, and nothing follows the PRs")
	}
	ot.block("ended", use, "until button (shop) is merged")
	ot.must("after", "use-button", "--now", "--workstream", "vipps")
	if !streamsRun() {
		t.Error("the piece that started later is not followed")
	}
	ot.must("after", filepath.Base(late.Path), "--now", "--workstream", "vipps")
	if streamsRun() {
		t.Error("nothing waits, and the PRs are still followed")
	}
}

// holdMerge lets the PR of tg wait for the piece button, and gives what
// happens to that one.
func holdMerge(t *testing.T, tg *target) (merged func()) {
	t.Helper()
	order := &mergeOrder{After: []afterPiece{{Piece: "button (shop)", State: afterMerged, Machine: "here", Repo: "shop", GitHub: "acme/shop", Worktree: "button"}}}
	if err := order.save(tg.repo, tg.path); err != nil {
		t.Fatal(err)
	}
	return func() {
		emitEvent(pluginEvent{ID: newEventID(), Type: "merged", At: time.Now(), Machine: "here", Repo: "acme/shop", Worktree: "button", PR: &eventPR{Number: 4}})
	}
}

func TestWatchMergesInOrder(t *testing.T) {
	tg, head, log := mergeEnv(t, true, "")
	t.Cleanup(func() { forgetMerge(tg.path) })
	merged := holdMerge(t, tg)
	merge := func() (ok bool, out string) {
		out = captureStdout(t, func() {
			ok = (&app{}).mergeIfSettled(tg, "feat", "https://github.com/o/r/pull/7", cleanPull(head), nil, true, 0)
		})
		return ok, out
	}

	if ok, out := merge(); ok || !strings.Contains(out, "not merged yet: its workstream holds it back until button (shop) is merged") {
		t.Errorf("merged %v:\n%s", ok, out)
	}
	if data, _ := os.ReadFile(log); len(data) > 0 {
		t.Errorf("asked GitHub:\n%s", data)
	}
	if note := shipOrderNote(tg.path); note != "Hagos does not merge it now: its workstream holds it back until button (shop) is merged." {
		t.Errorf("ship says %q", note)
	}

	merged()
	if ok, out := merge(); !ok {
		t.Errorf("not merged after the other one:\n%s", out)
	}
	if note := shipOrderNote(tg.path); note != "" {
		t.Errorf("ship says %q", note)
	}
}

func TestMergeButtonInOrder(t *testing.T) {
	e := newButtonEnv(t)
	merged := holdMerge(t, e.tg)

	if got := reasons(e.look(t)); got != "Its workstream holds it back until button (shop) is merged." {
		t.Errorf("reasons: %q", got)
	}
	if next := e.look(t).Blocks[0].Next; !strings.Contains(next, "hagos workstream after "+filepath.Base(e.tg.path)+" --now") {
		t.Errorf("next: %q", next)
	}
	if _, err := e.merge(); err == nil || e.merges(t) != "" {
		t.Errorf("merged before its turn: %v", err)
	}

	merged()
	if res, err := e.merge(); err != nil || !res.Merged {
		t.Errorf("not merged in its turn: %+v, %v", res, err)
	}
}
