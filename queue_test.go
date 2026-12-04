package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/fleet"
	"github.com/hanse/agentctl/internal/git"
	"github.com/hanse/agentctl/internal/loop"
	"github.com/hanse/agentctl/internal/mux"
)

// agentsMux is a Mux with a fixed list of agents.
type agentsMux struct {
	mux.Mux
	agents []mux.Agent
}

func (m agentsMux) Agents() ([]mux.Agent, error) { return m.agents, nil }

func testPlace(a *app, spec, repo string, repoCfg config.Config) (fleet.Machine, error) {
	return fleet.Place(a.cfg, spec, repo, repoCfg, a.o.now, func() *fleet.NodeInfo { return fleet.LocalInfo(a.cfg, a.h, version) }, version)
}

func TestPlaceFullGoesToQueue(t *testing.T) {
	t.Setenv("AGENTCTL_MACHINE", "mac")
	t.Setenv("AGENTCTL_MACHINES", "[]")
	cfg := config.Config{Machines: map[string]config.MachineConfig{"local": {MaxAgents: 2}}, ReposDirs: []string{t.TempDir()}}
	a := &app{cfg: cfg, h: agentsMux{agents: []mux.Agent{{Name: "a"}, {Name: "b"}}}}

	_, err := testPlace(a, "", "", cfg)
	var nr *fleet.NoRoomError
	if !errors.As(err, &nr) {
		t.Fatalf("place at max_agents = %v, want a NoRoomError", err)
	}

	a.o.now = true
	if m, err := testPlace(a, "", "", cfg); err != nil || !m.Local {
		t.Fatalf("place --now = %v, %v; want this machine", m.Name, err)
	}

	a.o.now = false
	a.h = agentsMux{agents: []mux.Agent{{Name: "a"}}}
	if m, err := testPlace(a, "", "", cfg); err != nil || !m.Local {
		t.Fatalf("place with room = %v, %v; want this machine", m.Name, err)
	}

	// max_working counts only the agents at work.
	cfg.Machines["local"] = config.MachineConfig{MaxWorking: 1}
	a.cfg = cfg
	a.h = agentsMux{agents: []mux.Agent{{Name: "a", AgentStatus: "idle"}, {Name: "b", AgentStatus: "done"}}}
	if m, err := testPlace(a, "", "", cfg); err != nil || !m.Local {
		t.Fatalf("place with idle agents = %v, %v; want this machine", m.Name, err)
	}
	a.h = agentsMux{agents: []mux.Agent{{Name: "a", AgentStatus: "working"}, {Name: "b", AgentStatus: "done"}}}
	if _, err := testPlace(a, "", "", cfg); !errors.As(err, &nr) {
		t.Fatalf("place with max_working at work = %v, want a NoRoomError", err)
	}
}

func TestQueueArgs(t *testing.T) {
	got := queueArgs([]string{"--on", "vm-1", "-r", "myapp", "--now", "--session=x", "-m", "opus", "--repo=other", "fix", "it", "--", "--on", "x"})
	want := []string{"-m", "opus", "fix", "it", "--", "--on", "x"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("queueArgs = %q, want %q", got, want)
	}
}

func TestQueueState(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	for _, task := range []string{"one", "two", "three"} {
		if err := updateQueue(func(st *queueState) {
			st.Last++
			st.Items = append(st.Items, &queueItem{ID: st.Last, Task: task})
		}); err != nil {
			t.Fatal(err)
		}
	}
	_ = updateQueue(func(st *queueState) { st.remove(2) })
	st := loadQueue()
	if len(st.Items) != 2 || st.Items[0].Task != "one" || st.Items[1].Task != "three" || st.Last != 3 {
		t.Fatalf("queue after rm 2 = %+v", st)
	}
	// An empty queue starts counting again.
	_ = updateQueue(func(st *queueState) { st.Items = nil })
	if st := loadQueue(); st.Last != 0 {
		t.Errorf("Last = %d after the queue emptied, want 0", st.Last)
	}
}

func TestQueueItemStatus(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		it             queueItem
		status         string
		waiting, stuck bool
	}{
		{queueItem{}, "waiting", true, false},
		{queueItem{Starting: now.Add(-time.Minute)}, "starting", false, false},
		{queueItem{Starting: now.Add(-time.Hour)}, "starting", false, true}, // the watch service stopped while it started
		{queueItem{Failed: "no repo"}, "failed", false, false},
	} {
		if s, w, st := c.it.status(), c.it.waiting(), c.it.stuck(now); s != c.status || w != c.waiting || st != c.stuck {
			t.Errorf("%+v: status %s, waiting %v, stuck %v; want %s, %v, %v", c.it, s, w, st, c.status, c.waiting, c.stuck)
		}
	}
}

func TestLoopRunsInQueue(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ux := loop.Def{Repo: &git.Repo{Name: "myapp", Primary: "/dev/myapp"}, Name: "ux"}
	wants := map[string]loop.Def{"myapp/ux": ux}

	// Other work came first; the due run waits behind it.
	_ = updateQueue(func(st *queueState) {
		st.Last++
		st.Items = append(st.Items, &queueItem{ID: st.Last, Repo: "myapp", Task: "an idea"})
	})
	syncLoopQueue(wants, nil)
	syncLoopQueue(wants, nil) // still one
	st := loadQueue()
	if len(st.Items) != 2 || st.Items[1].Loop != "myapp/ux" || st.Items[1].Task != "loop ux" || !st.Items[1].waiting() {
		t.Fatalf("queue = %+v", st.Items)
	}

	// Its turn: the loop runner may start it, and nothing else starts meanwhile.
	qr := &queueRunner{}
	if !qr.letGo(st.Items[1], true) || qr.lastStart.IsZero() {
		t.Fatal("letGo")
	}
	if it := loadQueue().find(st.Items[1].ID); !it.Go || it.waiting() || it.status() != "starting" {
		t.Errorf("after letGo: %+v", it)
	}

	// Started: out of the queue; the other work stays.
	syncLoopQueue(wants, []string{"myapp/ux"})
	if st := loadQueue(); len(st.Items) != 1 || st.Items[0].Loop != "" {
		t.Fatalf("after the start: %+v", st.Items)
	}

	// Taken out by hand: the run is skipped, so it does not come back.
	syncLoopQueue(wants, nil)
	_ = loop.Update(func(st *loop.State) { st.Entry("myapp/ux").Due = true })
	id := loadQueue().Items[1].ID
	a := &app{}
	if err := a.queueCmd([]string{"rm", strconv.Itoa(id)}); err != nil {
		t.Fatal(err)
	}
	if loop.Load().Loops["myapp/ux"].Due {
		t.Error("queue rm left the loop run due")
	}

	// A loop that is not due (paused, removed) leaves the queue.
	syncLoopQueue(wants, nil)
	syncLoopQueue(nil, nil)
	if st := loadQueue(); len(st.Items) != 1 {
		t.Errorf("after the loop went: %+v", st.Items)
	}
}

func TestLoopRunsWithoutLimit(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("AGENTCTL_MACHINE", "mac")
	wants := map[string]loop.Def{
		"myapp/a": {Repo: &git.Repo{Name: "myapp"}, Name: "a"},
		"myapp/b": {Repo: &git.Repo{Name: "myapp"}, Name: "b"},
	}
	syncLoopQueue(wants, nil)

	// No max_agents or max_working: every due run goes at once, and other
	// work is not held back for a minute.
	qr := &queueRunner{a: &app{h: agentsMux{}}}
	qr.startNext()
	for _, it := range loadQueue().Items {
		if !it.Go {
			t.Errorf("%s waits without a limit", it.Loop)
		}
	}
	if !qr.lastStart.IsZero() {
		t.Error("letting loop runs go without a limit holds back the next start")
	}

	// With a limit, one at a time.
	_ = updateQueue(func(st *queueState) { st.Items = nil })
	syncLoopQueue(wants, nil)
	qr = &queueRunner{a: &app{cfg: config.Config{Machines: map[string]config.MachineConfig{"local": {MaxWorking: 2}}}, h: agentsMux{}}}
	qr.startNext()
	gone := 0
	for _, it := range loadQueue().Items {
		if it.Go {
			gone++
		}
	}
	if gone != 1 {
		t.Errorf("%d loop runs went at once with max_working, want 1", gone)
	}
}

// fakeStarts makes the queue's starts run a script that only writes down
// its arguments, and keeps notifications away from this Mac.
func fakeStarts(t *testing.T) (log string) {
	t.Helper()
	dir := t.TempDir()
	log = filepath.Join(dir, "starts")
	shell := filepath.Join(dir, "sh")
	if err := os.WriteFile(shell, []byte("#!/bin/sh\necho \"$@\" >> "+log+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SHELL", shell)
	t.Setenv("PATH", dir) // no terminal-notifier, no osascript
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("AGENTCTL_MACHINE", "mac")
	t.Setenv("AGENTCTL_MACHINES", "[]")
	return log
}

func TestQueueStartsWithoutLimit(t *testing.T) {
	queueTwo := func() {
		_ = updateQueue(func(st *queueState) {
			st.Items = nil
			for _, task := range []string{"one", "two"} {
				st.Last++
				st.Items = append(st.Items, &queueItem{ID: st.Last, Repo: "myapp", Task: task, Job: "j" + task, Args: []string{"--", task}})
			}
		})
	}
	starts := func(log string) int {
		data, _ := os.ReadFile(log)
		return strings.Count(string(data), "\n")
	}

	// No limit: one pass starts them all, and nothing holds back the next.
	log := fakeStarts(t)
	queueTwo()
	qr := &queueRunner{a: &app{h: agentsMux{}}}
	qr.startNext()
	if n, left := starts(log), len(loadQueue().Items); n != 2 || left != 0 {
		t.Errorf("without a limit: %d starts, %d left in the queue; want 2 and 0", n, left)
	}
	if !qr.lastStart.IsZero() {
		t.Error("a start without a limit holds back the next start")
	}
	if data, _ := os.ReadFile(log); !strings.Contains(string(data), "--job jone") {
		t.Errorf("the start did not get its job id: %s", data)
	}

	// With a limit: one, and then a wait.
	_ = os.Remove(log)
	queueTwo()
	qr = &queueRunner{a: &app{cfg: config.Config{Machines: map[string]config.MachineConfig{"local": {MaxWorking: 2}}}, h: agentsMux{}}}
	qr.startNext()
	if n, left := starts(log), len(loadQueue().Items); n != 1 || left != 1 {
		t.Errorf("with max_working: %d starts, %d left in the queue; want 1 and 1", n, left)
	}
	if qr.lastStart.IsZero() {
		t.Error("a start with max_working does not hold back the next start")
	}
	qr.startNext()
	if n := starts(log); n != 1 {
		t.Errorf("with max_working: %d starts within the minute, want 1", n)
	}
}
