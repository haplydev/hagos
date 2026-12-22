package main

import (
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

func TestCheckChildren(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir()) // not the real queue
	t.Setenv("HAGOS_WORKTREE", "big")
	t.Setenv(agentEnvVar, "1")
	now := time.Now()
	fakeRows(t, look{rows: []fleet.ListRow{child("a", "working", now), child("b", "done", now)}})
	argv := []string{"part three"}
	o, _ := parseArgs(argv)
	a := &app{o: o, cfg: config.Config{MaxChildren: 3}}
	if err := a.checkChildren(argv); err != nil {
		t.Errorf("2 of 3: %v", err)
	}
	t.Setenv(maxChildrenEnv, "2") // the parent's limit; its worktree cannot raise it
	if err := a.checkChildren(argv); err == nil || !strings.Contains(err.Error(), "2 child agents") {
		t.Errorf("2 of 2: %v", err)
	}
	lo, _ := parseArgs([]string{"list"})
	if err := (&app{o: lo, cfg: a.cfg}).checkChildren([]string{"list"}); err != nil {
		t.Errorf("a command: %v", err)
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
