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
)

func TestChildArgs(t *testing.T) {
	parse := func(argv ...string) options {
		o, err := parseArgs(argv)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	argv := []string{"fix the login"}

	// Not in an agent's tab: as it is. Your shell tab has the worktree
	// but not the agent mark.
	t.Setenv("HAGOS_WORKTREE", "big-task")
	t.Setenv(agentEnvVar, "")
	if got, err := childArgs(argv, parse(argv...)); err != nil || !slices.Equal(got, argv) {
		t.Errorf("shell tab: %q %v", got, err)
	}

	// In the agent's tab: a child, with no more autonomy.
	t.Setenv(agentEnvVar, "1")
	t.Setenv(autonomyEnv, "draft")
	t.Setenv(worktreeRepoEnv, "")
	got, err := childArgs(argv, parse(argv...))
	if want := []string{"--label=parent=big-task", "-c", "autonomy=draft", "fix the login"}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("child of an agent an older Hagos started: %q %v, want %q", got, err, want)
	}

	t.Setenv(worktreeRepoEnv, "o/web")
	got, err = childArgs(argv, parse(argv...))
	if want := []string{"--label=parent=big-task", "--label=parent_repo=o/web", "-c", "autonomy=draft", "fix the login"}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("child: %q %v, want %q", got, err, want)
	}
	o := parse(got...)
	if o.labels[parentLabel] != "big-task" || o.labels[parentRepoLabel] != "o/web" || o.args[0] != "fix the login" {
		t.Errorf("parsed: %+v", o)
	}
	cfg := config.Config{Autonomy: "automerge"}
	if err := o.applyTo(&cfg); err != nil || cfg.AutonomyLevel() != "draft" {
		t.Errorf("autonomy = %s, %v", cfg.AutonomyLevel(), err)
	}

	// A label it gives is kept; a command is no start.
	own := []string{"--label", "parent=other", "x"}
	if got, _ := childArgs(own, parse(own...)); strings.Count(strings.Join(got, " "), "parent=") != 1 {
		t.Errorf("own label: %q", got)
	}
	if got, _ := childArgs([]string{"list"}, parse("list")); !slices.Equal(got, []string{"list"}) {
		t.Errorf("list: %q", got)
	}

	// Bare Hagos, --help and version stay what they were.
	for _, cmd := range [][]string{{}, {"--help"}, {"version"}, {"--version"}} {
		if got, err := childArgs(cmd, parse(cmd...)); err != nil || !slices.Equal(got, cmd) {
			t.Errorf("%q: %q %v", cmd, got, err)
		}
	}

	// The child's own -c autonomy: lower is kept, higher is refused.
	lower := []string{"-c", "autonomy=local", "x"}
	if got, err := childArgs(lower, parse(lower...)); err != nil || strings.Count(strings.Join(got, " "), "autonomy=") != 1 {
		t.Errorf("lower: %q %v", got, err)
	}
	higher := []string{"-c", "autonomy=automerge", "x"}
	if _, err := childArgs(higher, parse(higher...)); err == nil || !strings.Contains(err.Error(), "no more autonomy") {
		t.Errorf("higher: %v", err)
	}

	// A child starts no children; it can still ask for the usage.
	t.Setenv(parentEnv, "big-task")
	if _, err := childArgs(argv, parse(argv...)); err == nil || !strings.Contains(err.Error(), "started by big-task") {
		t.Errorf("grandchild: %v", err)
	}
	if _, err := childArgs([]string{"--help"}, parse("--help")); err != nil {
		t.Errorf("grandchild --help: %v", err)
	}
}

func TestStillWorking(t *testing.T) {
	now := time.Now()
	young, old := now.Add(-30*time.Second), now.Add(-time.Hour)
	for _, c := range []struct {
		status string
		start  time.Time
		saw    bool
		want   bool
	}{
		{"working", old, true, true},
		{"done", young, false, false},
		{"blocked", young, false, false},
		{"idle", young, false, true}, // starting: no first turn yet
		{"no agent", young, false, true},
		{"idle", young, true, false}, // worked, and is idle now
		{"idle", old, false, false},
	} {
		r := fleet.ListRow{Status: c.status, StartedAt: &c.start}
		if got := stillWorking(r, c.saw, now); got != c.want {
			t.Errorf("%s (saw %v): %v, want %v", c.status, c.saw, got, c.want)
		}
	}
}

// look is what rowsOf gives once: rows, and machines that did not answer.
type look struct {
	rows   []fleet.ListRow
	silent []string
}

// fakeRows gives the looks in turn; the last one again and again.
func fakeRows(t *testing.T, looks ...look) {
	t.Helper()
	old, oldEvery := rowsOf, waitEvery
	t.Cleanup(func() { rowsOf, waitEvery = old, oldEvery })
	waitEvery = 0
	rowsOf = func(*app) ([]fleet.ListRow, []string, error) {
		l := looks[0]
		if len(looks) > 1 {
			looks = looks[1:]
		}
		return l.rows, l.silent, nil
	}
}

func child(name, status string, started time.Time) fleet.ListRow {
	return fleet.ListRow{Name: name, Status: status, IsWorktree: true, StartedAt: &started,
		Task: &fleet.EventTask{Labels: map[string]string{parentLabel: "big"}}}
}

// wait right after the starts: the children show idle while they start,
// and a machine that does not answer is waited for.
func TestWaitCmd(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir()) // not the real queue
	now := time.Now()
	onVM := child("c", "working", now)
	onVM.Machine = "vm-1"
	fakeRows(t,
		look{rows: []fleet.ListRow{child("a", "idle", now), child("b", "no agent", now), onVM}},
		look{rows: []fleet.ListRow{child("a", "idle", now), child("b", "no agent", now)}, silent: []string{"vm-1"}}, // had c: waited for
		look{rows: []fleet.ListRow{child("a", "working", now), child("b", "done", now)}, silent: []string{"vm-1"}},
		look{rows: []fleet.ListRow{child("a", "idle", now), child("b", "done", now), {Name: "c", Machine: "vm-1", Status: "done", IsWorktree: true, Task: onVM.Task}}},
	)
	o, _ := parseArgs([]string{"wait", "--label", "parent=big"})
	a := &app{o: o}
	var err error
	out := captureStdout(t, func() { err = a.waitCmd(nil) })
	if err != nil || !strings.Contains(out, "a ") || !strings.Contains(out, "b ") {
		t.Fatalf("wait: %v\n%s", err, out)
	}

	// A machine that never had any of them and never answers: not waited for.
	fakeRows(t, look{rows: []fleet.ListRow{child("a", "done", now)}, silent: []string{"mac-asleep"}})
	o, _ = parseArgs([]string{"wait", "--label", "parent=big", "--timeout", "1s"})
	if err := (&app{o: o}).waitCmd(nil); err != nil {
		t.Errorf("silent machine with none of them: %v", err)
	}

	fakeRows(t, look{rows: []fleet.ListRow{child("x", "done", now)}})
	o, _ = parseArgs([]string{"wait", "--label", "parent=other"})
	if err := (&app{o: o}).waitCmd(nil); err == nil || !strings.Contains(err.Error(), "no work with parent=other") {
		t.Errorf("no such work: %v", err)
	}
}

// childOf is a worktree in repo that the agent in parent started. parent is
// owner/repo/worktree.
func childOf(parent, repo, name, status string) fleet.ListRow {
	repoOf, worktree := filepath.Split(parent)
	return fleet.ListRow{Name: name, Repo: repo, Status: status, IsWorktree: true, Path: "/x/" + repo + "/" + name,
		Task: &fleet.EventTask{Text: "do " + name, Labels: map[string]string{parentLabel: worktree, parentRepoLabel: strings.TrimSuffix(repoOf, "/")}}}
}

// asParent makes the test run in the tab of the agent in the worktree big of
// acme/api, which may have max children.
func asParent(t *testing.T, max string) {
	t.Helper()
	t.Setenv("HAGOS_WORKTREE", "big")
	t.Setenv(agentEnvVar, "1")
	t.Setenv(worktreeRepoEnv, "acme/api")
	t.Setenv(maxChildrenEnv, max)
}

func TestChildLimit(t *testing.T) {
	newStreamTest(t)
	asParent(t, "")
	limit := func(max int, args ...string) (int, error) {
		a := &app{o: startOptions(t, args...), cfg: config.Config{MaxChildren: max}}
		err := a.checkChildren(args)
		return a.maxChildren, err
	}

	if n, err := limit(3, "part three"); n != 3 || err != nil {
		t.Errorf("from the config: %d, %v", n, err)
	}
	if n, err := limit(3, "list"); n != 0 || err != nil {
		t.Errorf("a command: %d, %v", n, err)
	}

	// The parent's limit, from its start; its worktree cannot raise it.
	t.Setenv(maxChildrenEnv, "2")
	if n, err := limit(3, "part three"); n != 2 || err != nil {
		t.Errorf("from its start: %d, %v", n, err)
	}

	if _, err := limit(0, "part three"); err == nil || !strings.Contains(err.Error(), "may start no child agents") {
		t.Errorf("max_children = 0: %v", err)
	}
}

// A child counts until its PR is merged or closed or its worktree is gone.
// Over the limit it waits in the queue.
func TestChildGate(t *testing.T) {
	st := newStreamTest(t)
	asParent(t, "2")
	st.rows = []fleet.ListRow{
		childOf("acme/api/big", "shop", "a", "working"),
		childOf("acme/api/big", "shop", "a", "idle"), // two agents in one worktree
		childOf("other/web/big", "shop", "b", "working"),
	}
	if _, queued, err := st.start("--repo", "shop", "part two"); err != nil || queued {
		t.Fatalf("1 of 2, and one of an agent with the same name elsewhere: queued %v, %v", queued, err)
	}

	st.rows = append(st.rows, childOf("acme/api/big", "deploy", "c", "done"))
	if _, queued, err := st.start("--now", "--repo", "shop", "part three"); err != nil || !queued {
		t.Fatalf("2 of 2: queued %v, %v", queued, err)
	}
	q := testQueue(t)
	if len(q.Items) != 1 || q.Items[0].MaxChildren != 2 || q.Items[0].Repo != "shop" || q.Items[0].labels()[parentRepoLabel] != "acme/api" {
		t.Fatalf("queue: %+v", q.Items)
	}

	// Work in the folder you are in cannot wait in the queue.
	if _, _, err := st.start("--here", "--repo", "shop", "part four"); err == nil || !strings.Contains(err.Error(), "--here cannot wait") {
		t.Errorf("--here: %v", err)
	}
	// With --detach the queue looks at the limit.
	if _, queued, err := st.start("--detach", "--repo", "shop", "part four"); err != nil || queued {
		t.Errorf("--detach: queued %v, %v", queued, err)
	}
	if q := testQueue(t); len(q.Items) != 1 {
		t.Errorf("queue: %+v", q.Items)
	}

	st.rows[3].PR = &fleet.ListPR{URL: "https://github.com/acme/deploy/pull/1", State: "merged"}
	if _, queued, err := st.start("--repo", "shop", "part four"); err != nil || queued {
		t.Errorf("one is merged: queued %v, %v", queued, err)
	}

	rowsOf = func(*app) ([]fleet.ListRow, []string, error) { return nil, nil, errors.New("no herdr") }
	if _, queued, err := st.start("--repo", "shop", "part four"); err == nil || queued || !strings.Contains(err.Error(), "no herdr") {
		t.Errorf("not known: queued %v, %v", queued, err)
	}
}

// A lead has the limit of its workstream, not the one of a parent.
func TestLeadHasNoChildLimit(t *testing.T) {
	st := newStreamTest(t)
	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "shop", "--go")
	st.asLead(func() {
		a := &app{o: startOptions(t, "--repo", "shop", "x"), cfg: config.Config{MaxChildren: 5}}
		if err := a.checkChildren([]string{"--repo", "shop", "x"}); err != nil || a.maxChildren != 0 {
			t.Errorf("limit %d, %v", a.maxChildren, err)
		}
	})
}

// queuedChild is a start in the queue of a child of the agent in the worktree
// big of acme/api.
func queuedChild(id int, task string) *queueItem {
	return &queueItem{ID: id, Repo: "shop", Task: task, MaxChildren: 1, Job: "j" + task,
		Args: []string{"--label=parent=big", "--label=parent_repo=acme/api", "--", task}}
}

// The watch service leaves a child without a place in the queue, says why,
// and starts it when the PR of another one is merged.
func TestQueueRunnerHoldsChildren(t *testing.T) {
	st := newStreamTest(t)
	log := fakeStarts(t)
	writeHomeConfig(t, "[machines.local]\nmax_load = 0\n")
	st.rows = []fleet.ListRow{childOf("acme/api/big", "shop", "a", "done")}
	if err := updateQueue(func(q *queueState) {
		q.Last = 2
		q.Items = []*queueItem{queuedChild(1, "child"), {ID: 2, Repo: "shop", Task: "other", Args: []string{"--", "other"}}}
	}); err != nil {
		t.Fatal(err)
	}
	if !childrenWait() {
		t.Error("a child waits, and nothing follows the PRs")
	}

	qr := &queueRunner{a: &app{h: agentsMux{}}}
	captureStdout(t, func() { qr.startNext() })
	q := testQueue(t)
	if len(q.Items) != 1 || q.Items[0].ID != 1 || q.Items[0].Waits != "big has 1 child agent open, and may have 1 (max_children): a (shop)" {
		data, _ := os.ReadFile(log)
		t.Fatalf("queue: %+v\nstarted: %s", q.Items, data)
	}
	out := captureStdout(t, func() { _ = (&app{h: st.h}).queueList() })
	if !strings.Contains(out, "waits: big has 1 child agent open") || strings.Contains(out, "starts these right away") {
		t.Errorf("hagos queue:\n%s", out)
	}

	st.rows[0].PR = &fleet.ListPR{URL: "https://github.com/acme/shop/pull/1", State: "merged"}
	captureStdout(t, func() { qr.startNext() })
	if q := testQueue(t); len(q.Items) != 0 {
		t.Errorf("still in the queue: %+v", q.Items[0])
	}
	if data, _ := os.ReadFile(log); !strings.Contains(string(data), "--job jchild") {
		t.Errorf("started: %s", data)
	}
	if childrenWait() {
		t.Error("no child waits, and the PRs are still followed")
	}
}

// A child the queue started on another machine counts before its row shows.
func TestChildRoomElsewhere(t *testing.T) {
	st := newStreamTest(t)
	cfg := config.Config{Machines: map[string]config.MachineConfig{"vm-1": {Target: "vm-1"}}}
	room := &pieceRoom{a: &app{h: st.h, cfg: cfg}}
	if why := room.waits(queuedChild(1, "a")); why != "" {
		t.Fatalf("none is open: %q", why)
	}

	room.start(queuedChild(1, "a"), fleet.Machine{Name: "vm-1"})
	if why := room.waits(queuedChild(2, "b")); !strings.Contains(why, "1 just started") {
		t.Errorf("one just started: %q", why)
	}
	other := queuedChild(3, "c")
	other.Args[1] = "--label=parent_repo=other/web"
	if why := room.waits(other); why != "" {
		t.Errorf("the child of another agent with that name: %q", why)
	}
}

// The PR of a child on another machine: that machine may not follow the PRs, but
// the watch service here does.
func TestChildMergedElsewhere(t *testing.T) {
	st := newStreamTest(t)
	asParent(t, "1")
	away := childOf("acme/api/big", "shop", "a", "done")
	away.Machine, away.Branch = "vm-1", "you/a"
	away.PR = &fleet.ListPR{Number: 7, State: "open"}
	seen := func(state string) {
		wt := worktreeState{Machine: "vm-1", PR: 7, PRState: state, Path: away.Path, Branch: away.Branch}
		if err := saveEventState(eventState{At: time.Now(), Worktrees: map[string]worktreeState{wt.key(): wt}}); err != nil {
			t.Fatal(err)
		}
	}

	for state, waits := range map[string]bool{"OPEN": true, "MERGED": false} {
		st.rows = []fleet.ListRow{away}
		seen(state)
		if _, queued, err := st.start("--repo", "shop", "part two"); err != nil || queued != waits {
			t.Errorf("%s, at the start: queued %v, %v", state, queued, err)
		}

		st.rows = []fleet.ListRow{away}
		if why := (&pieceRoom{a: &app{h: st.h}}).waits(queuedChild(1, "b")); (why != "") != waits {
			t.Errorf("%s, in the queue: %q", state, why)
		}

		// hagos wait must see the same: with a place it is waited for.
		if err := updateQueue(func(q *queueState) { q.Items, q.Last = []*queueItem{queuedChild(1, "b")}, 1 }); err != nil {
			t.Fatal(err)
		}
		st.rows = []fleet.ListRow{away}
		o := startOptions(t, "wait", "--label", "parent=big", "--timeout", "1ms")
		var err error
		captureStdout(t, func() { err = (&app{o: o}).waitCmd(nil) })
		if (err == nil) != waits {
			t.Errorf("%s, in hagos wait: %v", state, err)
		}
	}
}

// --timeout is how long wait takes at most, also when it is shorter than the
// time between two looks.
func TestWaitStopsAtTimeout(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir()) // not the real queue
	every := waitEvery
	fakeRows(t, look{rows: []fleet.ListRow{child("a", "working", time.Now())}})
	waitEvery = every

	began := time.Now()
	o := startOptions(t, "wait", "--label", "parent=big", "--timeout", "50ms")
	err := (&app{o: o}).waitCmd(nil)
	if took := time.Since(began); err == nil || !strings.Contains(err.Error(), "still working after 50ms") || took > every/2 {
		t.Errorf("took %s and said %v, want it to stop after 50ms", took, err)
	}
}

// A child without a place waits for the one who waits here: that agent must
// remove a worktree first. So wait does not wait for it.
func TestWaitWithoutPlace(t *testing.T) {
	newStreamTest(t)
	asParent(t, "1")
	if err := updateQueue(func(q *queueState) { q.Items = []*queueItem{queuedChild(1, "later")} }); err != nil {
		t.Fatal(err)
	}
	wait := func(rows ...fleet.ListRow) (string, error) {
		fakeRows(t, look{rows: rows})
		o := startOptions(t, "wait", "--label", "parent=big", "--timeout", "1ms")
		var err error
		out := captureStdout(t, func() { err = (&app{o: o}).waitCmd(nil) })
		return out, err
	}

	// The agent elsewhere with the same name works, and is not waited for.
	namesake := childOf("other/web/big", "shop", "not-mine", "working")
	out, err := wait(childOf("acme/api/big", "shop", "a", "done"), namesake)
	if err != nil || !strings.Contains(out, "a ") || strings.Contains(out, "not-mine") {
		t.Errorf("only one without a place is left: %v\n%s", err, out)
	}

	if _, err := wait(namesake); err == nil || !strings.Contains(err.Error(), "queued: later") {
		t.Errorf("it has a place, and only waits for a machine: %v", err)
	}
}

// A done child on a machine that does not answer keeps its place in the queue's
// count, so hagos wait must count it too.
func TestWaitWithoutPlaceOffline(t *testing.T) {
	newStreamTest(t)
	asParent(t, "1")
	fleet.SaveRows("vm-1", []fleet.ListRow{childOf("acme/api/big", "shop", "a", "done")})
	if err := updateQueue(func(q *queueState) { q.Items = []*queueItem{queuedChild(1, "b")} }); err != nil {
		t.Fatal(err)
	}

	fakeRows(t, look{silent: []string{"vm-1"}})
	o := startOptions(t, "wait", "--label", "parent=big", "--timeout", "1ms")
	var err error
	out := captureStdout(t, func() { err = (&app{o: o}).waitCmd(nil) })
	if err != nil {
		t.Errorf("it waits for a child without a place: %v", err)
	}
	if strings.Contains(out, "a ") {
		t.Errorf("the machine that does not answer shows as if it did:\n%s", out)
	}
}

// When the queue cannot be read, the watch goes on following the PRs.
func TestChildrenWaitNotKnown(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if childrenWait() {
		t.Error("the queue is empty")
	}

	db, err := queueDB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE queue RENAME TO away`); err != nil {
		t.Fatal(err)
	}
	if !childrenWait() {
		t.Error("not known counts as none")
	}
}

// hagos queue start by the parent, at the limit, puts it back with its id.
func TestQueueKeepsJob(t *testing.T) {
	a := &app{o: startOptions(t, "--now", "--job", "j7", "--label=parent=big", "x"), maxChildren: 2}
	if it := a.newQueueItem([]string{"--now", "--job", "j7", "--label=parent=big", "x"}, "shop", ""); it.Job != "j7" || it.MaxChildren != 2 {
		t.Errorf("item: %+v", it)
	}
}

func TestChildEnv(t *testing.T) {
	a := &app{cfg: config.Config{Autonomy: "pr"}, r: &git.Repo{Primary: "/src/o/web"}}
	env := map[string]string{}
	a.childEnv(env, Task{Labels: map[string]string{parentLabel: "big"}})
	if env[parentEnv] != "big" || env[autonomyEnv] != "pr" || env[worktreeRepoEnv] != "o/web" {
		t.Errorf("env = %v", env)
	}
	env = map[string]string{}
	a.childEnv(env, Task{})
	if _, ok := env[parentEnv]; ok {
		t.Errorf("no parent: %v", env)
	}
}

func TestTreeOrder(t *testing.T) {
	row := func(name, parent string) fleet.ListRow {
		r := fleet.ListRow{Name: name}
		if parent != "" {
			r.Task = &fleet.EventTask{Labels: map[string]string{parentLabel: parent}}
		}
		return r
	}
	rows := []fleet.ListRow{row("a-1", "big"), row("other", ""), row("big", ""), row("a-2", "big"), row("lost", "gone")}
	var got []string
	for _, r := range treeOrder(rows) {
		got = append(got, r.Name)
	}
	if want := []string{"other", "big", "└ a-1", "└ a-2", "lost"}; !slices.Equal(got, want) {
		t.Errorf("tree = %q, want %q", got, want)
	}
}

// Two worktrees can have the same name, and one can have two agents.
func TestTreeOrderSameNames(t *testing.T) {
	rows := []fleet.ListRow{
		{Repo: "api", Name: "vipps"},
		{Repo: "shop", Name: "vipps", Agent: "claude"},
		{Repo: "shop", Name: "vipps", Agent: "codex"},
		childOf("acme/shop/vipps", "shop", "part", "idle"),
		childOf("acme/shop/vipps", "ui", "vipps", "idle"), // a fanout names it as its parent
		childOf("acme/ui/self", "ui", "self", "idle"),
	}
	var got []string
	for _, r := range treeOrder(rows) {
		got = append(got, r.Repo+"/"+r.Name+r.Agent)
	}
	want := []string{"api/vipps", "shop/vippsclaude", "shop/└ part", "ui/└ vipps", "shop/vippscodex", "ui/self"}
	if !slices.Equal(got, want) {
		t.Errorf("tree = %q, want %q", got, want)
	}
}

func TestQueuedWith(t *testing.T) {
	args := []string{"--label=parent=big", "--label", "team=web", "fix it"}
	if !queuedWith(args, map[string]string{"parent": "big"}) || queuedWith(args, map[string]string{"parent": "other"}) {
		t.Error("queuedWith")
	}
	if !hasLabels(&fleet.EventTask{Labels: map[string]string{"a": "1", "b": "2"}}, map[string]string{"a": "1"}) || hasLabels(nil, map[string]string{"a": "1"}) {
		t.Error("hasLabels")
	}
}

func TestChildrenOf(t *testing.T) {
	wt := filepath.Join(t.TempDir(), "o", "web", ".worktrees", "big")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}

	tg := &target{repo: &git.Repo{Primary: filepath.Dir(filepath.Dir(wt)), Name: "web"}, path: wt}
	work := func(name, repo, parent, parentRepo string) childWork {
		return childWork{name: name, repo: repo, labels: map[string]string{parentLabel: parent, parentRepoLabel: parentRepo}}
	}
	self := work("big", "web", "big", "")
	self.path = wt
	all := []childWork{
		self,
		work("a", "web", "big", "o/web"),
		work("b", "forms", "big", "O/Web"),
		work("old", "web", "big", ""),
		work("namesake", "web", "big", "other/web"),
		work("other", "web", "small", "o/web"),
	}

	if got, want := childrenOf(tg, all), []string{"a", "forms/b", "old"}; !slices.Equal(got, want) {
		t.Errorf("children = %q, want %q", got, want)
	}

	// A child of a namesake (a fanout names them alike): the older work
	// with that parent are its siblings. They must not keep each other.
	taskWithLabel(t, wt, parentLabel, "big")
	if got, want := childrenOf(tg, all), []string{"a", "forms/b"}; !slices.Equal(got, want) {
		t.Errorf("children of a child = %q, want %q", got, want)
	}

	if got := childrenText([]string{"a"}, "still works", "still work"); got != "1 of its children still works: a" {
		t.Errorf("one child: %q", got)
	}
}
