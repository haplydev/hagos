package main

import (
	"errors"
	"reflect"
	"strconv"
	"testing"
	"time"
)

// agentsMux is a Mux with a fixed list of agents.
type agentsMux struct {
	Mux
	agents []Agent
}

func (m agentsMux) Agents() ([]Agent, error) { return m.agents, nil }

func TestPlaceFullGoesToQueue(t *testing.T) {
	t.Setenv("AGENTCTL_MACHINE", "mac")
	t.Setenv("AGENTCTL_MACHINES", "[]")
	cfg := Config{Machines: map[string]MachineConfig{"local": {MaxAgents: 2}}, ReposDirs: []string{t.TempDir()}}
	a := &app{cfg: cfg, h: agentsMux{agents: []Agent{{Name: "a"}, {Name: "b"}}}}

	_, err := a.place("", "", cfg)
	var nr *noRoomError
	if !errors.As(err, &nr) {
		t.Fatalf("place at max_agents = %v, want a noRoomError", err)
	}

	a.o.now = true
	if m, err := a.place("", "", cfg); err != nil || !m.Local {
		t.Fatalf("place --now = %v, %v; want this machine", m.Name, err)
	}

	a.o.now = false
	a.h = agentsMux{agents: []Agent{{Name: "a"}}}
	if m, err := a.place("", "", cfg); err != nil || !m.Local {
		t.Fatalf("place with room = %v, %v; want this machine", m.Name, err)
	}

	// max_working counts only the agents at work.
	cfg.Machines["local"] = MachineConfig{MaxWorking: 1}
	a.cfg = cfg
	a.h = agentsMux{agents: []Agent{{Name: "a", AgentStatus: "idle"}, {Name: "b", AgentStatus: "done"}}}
	if m, err := a.place("", "", cfg); err != nil || !m.Local {
		t.Fatalf("place with idle agents = %v, %v; want this machine", m.Name, err)
	}
	a.h = agentsMux{agents: []Agent{{Name: "a", AgentStatus: "working"}, {Name: "b", AgentStatus: "done"}}}
	if _, err := a.place("", "", cfg); !errors.As(err, &nr) {
		t.Fatalf("place with max_working at work = %v, want a noRoomError", err)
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
	ux := loopDef{repo: &Repo{Name: "myapp", Primary: "/dev/myapp"}, name: "ux"}
	wants := map[string]loopDef{"myapp/ux": ux}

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
	_ = updateLoops(func(st *loopsState) { st.entry("myapp/ux").Due = true })
	id := loadQueue().Items[1].ID
	a := &app{}
	if err := a.queueCmd([]string{"rm", strconv.Itoa(id)}); err != nil {
		t.Fatal(err)
	}
	if loadLoops().Loops["myapp/ux"].Due {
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
	wants := map[string]loopDef{
		"myapp/a": {repo: &Repo{Name: "myapp"}, name: "a"},
		"myapp/b": {repo: &Repo{Name: "myapp"}, name: "b"},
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
	qr = &queueRunner{a: &app{cfg: Config{Machines: map[string]MachineConfig{"local": {MaxWorking: 2}}}, h: agentsMux{}}}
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
