package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/loop"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/phone"
)

// agentsMux is a Mux with a fixed list of agents.
type agentsMux struct {
	mux.Mux
	agents []mux.Agent
}

func (m agentsMux) Agents() ([]mux.Agent, error)   { return m.agents, nil }
func (m agentsMux) Tabs(string) ([]mux.Tab, error) { return nil, nil }

// testPlace places work, and gives back the room it got, as a start that
// ended would.
func testPlace(a *app, spec, repo string, repoCfg config.Config) (fleet.Machine, error) {
	p, err := a.place(spec, repo, repoCfg)
	fleet.ReleaseClaim(p.Machine, p.Claim)
	return p.Machine, err
}

func TestPlaceFullGoesToQueue(t *testing.T) {
	t.Setenv("HAGOS_MACHINE", "mac")
	t.Setenv("HAGOS_MACHINES", "[]")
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

	// Two starts at once with room for one: the first gets it, the second
	// goes in the queue, until the first is done.
	first, err := a.place("", "", cfg)
	if err != nil || first.Claim == "" {
		t.Fatalf("first place = %+v, %v; want a claim", first, err)
	}
	if _, err := a.place("", "", cfg); !errors.As(err, &nr) {
		t.Fatalf("second place while the first starts = %v, want a NoRoomError", err)
	}
	release := fleet.AdoptClaim(first.Claim) // the start takes it over
	if _, err := a.place("", "", cfg); !errors.As(err, &nr) {
		t.Fatalf("place while the first start runs = %v, want a NoRoomError", err)
	}
	release()
	if m, err := testPlace(a, "", "", cfg); err != nil || !m.Local {
		t.Fatalf("place after the first start = %v, %v; want this machine", m.Name, err)
	}
	// -n starts nothing, so it takes no room.
	a.o.dryRun = true
	if p, err := a.place("", "", cfg); err != nil || p.Claim != "" {
		t.Fatalf("place -n = %+v, %v; want no claim", p, err)
	}
	a.o.dryRun = false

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

func TestQueueListMultilineTask(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	const task = "Check the API\n\tand  the docs"
	if err := updateQueue(func(st *queueState) {
		st.Last++
		st.Items = append(st.Items, &queueItem{ID: st.Last, Added: time.Now(), Repo: "app", Task: task, Args: queueArgs([]string{"--", task})})
	}); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if err := (&app{h: agentsMux{}}).queueList(); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(out, "Check the API and the docs\n") {
		t.Errorf("queue list = %q", out)
	}
	if args := testQueue(t).Items[0].Args; !reflect.DeepEqual(args, []string{"--", task}) {
		t.Errorf("queued arguments = %q", args)
	}
}

func TestQueuePluginRun(t *testing.T) {
	fakeStarts(t)
	const link = "https://hagos.invalid/lessons/hanse-app-905e85-2026-12-21"
	const want = "lessons: rules and checks from earlier work"
	argv := []string{"--label", "plugin=lessons", "--", link}
	o, err := parseArgs(argv)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{o: o, h: agentsMux{}, resolved: &resolved{Plugin: "lessons", URL: link, Title: "rules and checks from earlier work"}}

	if err := a.enqueue(argv, "app", "", &fleet.NoRoomError{Msg: "full"}); err != nil {
		t.Fatal(err)
	}

	items, err := phoneQueue()
	if err != nil || len(items) != 1 || items[0].Task != want {
		t.Errorf("phone queue = %+v, %v, want %q", items, err, want)
	}

	out := captureStdout(t, func() {
		if err := a.queueList(); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(out, want) || strings.Contains(out, "hagos.invalid") {
		t.Errorf("queue list = %q", out)
	}

	it := testQueue(t).Items[0]
	if it.Title != a.resolved.Title {
		t.Errorf("saved title = %q, want %q", it.Title, a.resolved.Title)
	}
	if it.Task != link || !reflect.DeepEqual(it.Args, argv) {
		t.Fatalf("start changed: %+v", it)
	}

	(&queueRunner{a: a}).fail(it, "no room", "")
	events, err := readEventLog(0)
	if err != nil || len(events) != 1 || events[0].Start != link {
		t.Errorf("failed event = %+v, %v, want original link", events, err)
	}
}

func TestQueueDetachedPluginRun(t *testing.T) {
	log := fakeStarts(t)
	unlock, err := watchLock()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	const link = "https://hagos.invalid/smoke/app-12"
	argv := []string{"--detach", "-o", "json", "--", link, "check login"}
	o, err := parseArgs(argv)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{o: o, resolved: &resolved{Plugin: "smoke", URL: link, Title: "smoke: deploy\n123 broke\t/home\x1b"}}

	out := captureStdout(t, func() {
		if err := a.detach(argv, "app", ""); err != nil {
			t.Error(err)
		}
	})
	var job detachOutput
	if err := json.Unmarshal([]byte(out), &job); err != nil || job.Task != link+" check login" {
		t.Errorf("detach output = %q, %v", out, err)
	}

	out = captureStdout(t, func() {
		(&queueRunner{a: &app{h: agentsMux{}}}).startNext()
	})
	if !strings.Contains(out, "Started from the queue (app · smoke: deploy 123 broke /home check login)") || strings.Contains(out, "hagos.invalid") {
		t.Errorf("start notification = %q", out)
	}
	if data, err := os.ReadFile(log); err != nil || !strings.Contains(string(data), link) || !strings.Contains(string(data), "check login") {
		t.Errorf("start arguments = %q, %v", data, err)
	}
}

func TestQueueWithoutPluginTitle(t *testing.T) {
	// Older queues have only the original task. Only a run link at the
	// start of a task stands for a plugin run.
	for _, tc := range []struct{ task, want string }{
		{"https://hagos.invalid/lessons/hanse-app-905e85-2026-12-21", "lessons: rules and checks from earlier work"},
		{"https://hagos.invalid/smoke/app-12 check login", "smoke: app-12 check login"},
		{"https://hagos.invalid/lessons/", "https://hagos.invalid/lessons/"},
		{"https://hagos.invalid/lessons/ fix it", "https://hagos.invalid/lessons/ fix it"},
		{"https://hagos.invalid.example/lessons/abc", "https://hagos.invalid.example/lessons/abc"},
		{"explain https://hagos.invalid/lessons/abc", "explain https://hagos.invalid/lessons/abc"},
	} {
		it := queueItem{Task: tc.task}
		if got := it.displayTask(); got != tc.want {
			t.Errorf("task %q shown as %q, want %q", tc.task, got, tc.want)
		}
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
	st := testQueue(t)
	if len(st.Items) != 2 || st.Items[0].Task != "one" || st.Items[1].Task != "three" || st.Last != 3 {
		t.Fatalf("queue after rm 2 = %+v", st)
	}
	// An empty queue starts counting again.
	_ = updateQueue(func(st *queueState) { st.Items = nil })
	if st := testQueue(t); st.Last != 0 {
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
	st := testQueue(t)
	if len(st.Items) != 2 || st.Items[1].Loop != "myapp/ux" || st.Items[1].Task != "loop ux" || !st.Items[1].waiting() {
		t.Fatalf("queue = %+v", st.Items)
	}

	// Its turn: the loop runner may start it, and nothing else starts meanwhile.
	qr := &queueRunner{}
	if !qr.letGo(st.Items[1], true) || qr.lastStart.IsZero() {
		t.Fatal("letGo")
	}
	if it := testQueue(t).find(st.Items[1].ID); !it.Go || it.waiting() || it.status() != "starting" {
		t.Errorf("after letGo: %+v", it)
	}

	// Started: out of the queue; the other work stays.
	syncLoopQueue(wants, []string{"myapp/ux"})
	if st := testQueue(t); len(st.Items) != 1 || st.Items[0].Loop != "" {
		t.Fatalf("after the start: %+v", st.Items)
	}

	// Taken out by hand: the run is skipped, so it does not come back.
	syncLoopQueue(wants, nil)
	_ = loop.Update(func(st *loop.State) {
		e := st.Entry("myapp/ux")
		e.Due, e.DueAgent = true, loop.Agent{Harness: "codex"}
	})
	id := testQueue(t).Items[1].ID
	a := &app{}
	if err := a.queueCmd([]string{"rm", strconv.Itoa(id)}); err != nil {
		t.Fatal(err)
	}
	if e := loop.Load().Loops["myapp/ux"]; e.Due || !e.DueAgent.IsZero() {
		t.Errorf("queue rm left the loop run or its agent: %+v", e)
	}

	// A loop that is not due (paused, removed) leaves the queue.
	syncLoopQueue(wants, nil)
	syncLoopQueue(nil, nil)
	if st := testQueue(t); len(st.Items) != 1 {
		t.Errorf("after the loop went: %+v", st.Items)
	}
}

func TestLoopRunsWithoutLimit(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // the queue reads the config: not yours
	t.Setenv("HAGOS_MACHINE", "mac")
	wants := map[string]loop.Def{
		"myapp/a": {Repo: &git.Repo{Name: "myapp"}, Name: "a"},
		"myapp/b": {Repo: &git.Repo{Name: "myapp"}, Name: "b"},
	}
	syncLoopQueue(wants, nil)

	// No max_agents or max_working: one run goes each minute, so the load
	// can show what it does.
	qr := &queueRunner{a: &app{h: agentsMux{}}}
	qr.startNext()
	qr.startNext()
	items := testQueue(t).Items
	if !items[0].Go || items[1].Go {
		t.Errorf("first minute: %+v, %+v", items[0], items[1])
	}
	qr.lastStart = time.Now().Add(-queueSettle)
	qr.startNext()
	if it := testQueue(t).Items[1]; !it.Go || it.Waits != "" {
		t.Errorf("a minute later: %+v", it)
	}

	// No max_load either: they all go at once, also on a busy machine.
	_ = updateQueue(func(st *queueState) { st.Items = nil })
	syncLoopQueue(wants, nil)
	writeHomeConfig(t, "[machines.local]\nmax_load = 0\n")
	setLoad(t, 50)
	qr = &queueRunner{a: &app{h: agentsMux{}}}
	qr.startNext()
	for _, it := range testQueue(t).Items {
		if !it.Go {
			t.Errorf("%s waits without any limit", it.Loop)
		}
	}
	setLoad(t, 0)

	// With a limit, one at a time.
	_ = updateQueue(func(st *queueState) { st.Items = nil })
	syncLoopQueue(wants, nil)
	writeHomeConfig(t, "[machines.local]\nmax_working = 2\n")
	qr = &queueRunner{a: &app{h: agentsMux{}}}
	qr.startNext()
	gone := 0
	for _, it := range testQueue(t).Items {
		if it.Go {
			gone++
		}
	}
	if gone != 1 {
		t.Errorf("%d loop runs went at once with max_working, want 1", gone)
	}
}

// writeHomeConfig writes the config.toml the queue reads: it reads it as
// it is now, not the watch service's a.cfg from when it started.
func writeHomeConfig(t *testing.T, text string) {
	t.Helper()
	if err := os.MkdirAll(config.ConfigHome(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config.ConfigHome(), "config.toml"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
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
	t.Setenv("HAGOS_MACHINE", "mac")
	t.Setenv("HAGOS_MACHINES", "[]")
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

	// No limit, also not max_load: one pass starts them all, and nothing
	// holds back the next.
	log := fakeStarts(t)
	queueTwo()
	writeHomeConfig(t, "[machines.local]\nmax_load = 0\n")
	qr := &queueRunner{a: &app{h: agentsMux{}}}
	qr.startNext()
	if n, left := starts(log), len(testQueue(t).Items); n != 2 || left != 0 {
		t.Errorf("without a limit: %d starts, %d left in the queue; want 2 and 0", n, left)
	}
	if !qr.lastStart.IsZero() {
		t.Error("a start without a limit holds back the next start")
	}
	if data, _ := os.ReadFile(log); !strings.Contains(string(data), "--job jone") {
		t.Errorf("the start did not get its job id: %s", data)
	}

	// With a limit, also only the default max_load: one, and then a wait.
	for name, conf := range map[string]string{
		"max_working": "[machines.local]\nmax_working = 2\nmax_load = 0\n",
		"max_load":    "",
	} {
		_ = os.Remove(log)
		queueTwo()
		writeHomeConfig(t, conf)
		qr = &queueRunner{a: &app{h: agentsMux{}}}
		qr.startNext()
		if n, left := starts(log), len(testQueue(t).Items); n != 1 || left != 1 {
			t.Errorf("with %s: %d starts, %d left in the queue; want 1 and 1", name, n, left)
		}
		qr.startNext()
		if n := starts(log); n != 1 {
			t.Errorf("with %s: %d starts within the minute, want 1", name, n)
		}
		qr.lastStart = time.Now().Add(-queueSettle)
		qr.startNext()
		if n := starts(log); n != 2 {
			t.Errorf("with %s: %d starts a minute later, want 2", name, n)
		}
	}
}

// Work that names this machine (--detach --on local) skips the limits, and
// the rest goes on waiting. So do variants, which only run here.
func TestQueueStartsNamedWorkWhenBusy(t *testing.T) {
	for name, conf := range map[string]string{
		"busy":             "",
		"full":             "[machines.local]\nmax_agents = 1\nmax_load = 0\n",
		"busy, in a fleet": "[machines.vm-1]\ntarget = \"vm-1\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			log := fakeStarts(t)
			t.Setenv("HAGOS_SSH", filepath.Join(t.TempDir(), "no-ssh")) // vm-1 does not answer
			writeHomeConfig(t, conf)
			if err := updateQueue(func(st *queueState) {
				st.Last = 4
				st.Items = []*queueItem{
					{ID: 1, Task: "one", Args: []string{"--", "one"}},
					{ID: 2, Task: "two", On: "local", Args: []string{"--", "two"}},
					{ID: 3, Task: "three", Args: []string{"--", "three"}},
					{ID: 4, Task: "variant 1/2", On: "local", Labels: map[string]string{variantsLabel: "x"}, Args: []string{"--label", variantsLabel + "=x", "--", "four"}},
				}
			}); err != nil {
				t.Fatal(err)
			}
			setLoad(t, 3)

			qr := &queueRunner{a: &app{h: agentsMux{agents: []mux.Agent{{Name: "x"}}}}}
			for range 2 {
				qr.lastStart, qr.lastFleet = time.Time{}, time.Time{}
				qr.startNext()
			}

			if data, _ := os.ReadFile(log); strings.Count(string(data), "\n") != 1 || !strings.Contains(string(data), "-- two") {
				t.Errorf("started %q, want only two", data)
			}
			for _, it := range testQueue(t).Items {
				if busy := strings.HasPrefix(it.Waits, "mac is busy"); busy != (name != "full") {
					t.Errorf("#%d waits: %q", it.ID, it.Waits)
				}
			}
		})
	}
}

// setLoad makes this machine's load n per CPU until the test ends.
func setLoad(t *testing.T, n float64) {
	t.Helper()
	old := fleet.LoadAverage
	t.Cleanup(func() { fleet.LoadAverage = old })
	fleet.LoadAverage = func() float64 { return n * float64(fleet.NumCPU()) }
}

// A busy machine starts nothing from the queue, with or without max_agents
// and max_working, and the queue says why.
func TestQueueWaitsForLoad(t *testing.T) {
	for name, conf := range map[string]string{
		"no limits":  "",
		"max_agents": "[machines.local]\nmax_agents = 10\n",
	} {
		t.Run(name, func(t *testing.T) {
			log := fakeStarts(t)
			writeHomeConfig(t, conf)
			if err := updateQueue(func(st *queueState) {
				st.Last = 3
				st.Items = []*queueItem{
					{ID: 1, Repo: "myapp", Loop: "myapp/ux", Task: "loop ux"},
					{ID: 2, Repo: "myapp", Task: "one", Args: []string{"--", "one"}},
					{ID: 3, Repo: "myapp", Task: "two", Args: []string{"--", "two"}, Waits: "for its turn"},
				}
			}); err != nil {
				t.Fatal(err)
			}
			a := &app{h: agentsMux{}}
			qr := &queueRunner{a: a}

			setLoad(t, 2.1)
			qr.startNext()
			if data, _ := os.ReadFile(log); len(data) > 0 {
				t.Errorf("a busy machine started %s", data)
			}
			items := testQueue(t).Items
			for _, it := range items[:2] {
				if it.Go || !strings.HasPrefix(it.Waits, "mac is busy: its load is over max_load (2 per CPU") {
					t.Errorf("#%d on a busy machine: %+v", it.ID, it)
				}
			}
			if items[2].Waits != "for its turn" {
				t.Errorf("another reason was lost: %q", items[2].Waits)
			}
			out := captureStdout(t, func() {
				if err := a.queueList(); err != nil {
					t.Error(err)
				}
			})
			if !strings.Contains(out, "is busy: its load is over max_load") {
				t.Errorf("hagos queue does not say the machine is busy:\n%s", out)
			}

			// The load goes down: the work starts, and nothing says busy.
			setLoad(t, 1)
			for range 3 {
				qr.lastStart = time.Time{}
				qr.startNext()
				for _, it := range testQueue(t).Items {
					if strings.Contains(it.Waits, "busy") {
						t.Errorf("#%d says busy on a calm machine", it.ID)
					}
				}
			}
			items = testQueue(t).Items
			if data, _ := os.ReadFile(log); strings.Count(string(data), "\n") != 2 || len(items) != 1 || !items[0].Go {
				t.Errorf("on a calm machine: starts %q, left %+v", data, items)
			}
		})
	}
}

// With other machines, the queue says on each item which machine is busy.
func TestQueueWaitsForLoadInFleet(t *testing.T) {
	log := fakeStarts(t)
	t.Setenv("HAGOS_SSH", filepath.Join(t.TempDir(), "no-ssh")) // vm-1 does not answer
	writeHomeConfig(t, "[machines.vm-1]\ntarget = \"vm-1\"\n")
	if err := updateQueue(func(st *queueState) {
		st.Last = 2
		st.Items = []*queueItem{
			{ID: 1, Task: "one", Args: []string{"--", "one"}},
			{ID: 2, Task: "two", Args: []string{"--", "two"}},
		}
	}); err != nil {
		t.Fatal(err)
	}
	setLoad(t, 3)

	(&queueRunner{a: &app{h: agentsMux{}}}).startNext()

	if data, _ := os.ReadFile(log); len(data) > 0 {
		t.Errorf("a busy machine started %s", data)
	}
	for _, it := range testQueue(t).Items {
		if !strings.HasPrefix(it.Waits, "mac is busy") {
			t.Errorf("#%d waits: %q", it.ID, it.Waits)
		}
	}
}

// New work on a busy machine goes in the queue, also with no max_agents and
// max_working. --now and --on local start it anyway.
func TestPlaceBusyGoesToQueue(t *testing.T) {
	t.Setenv("HAGOS_MACHINE", "mac")
	t.Setenv("HAGOS_MACHINES", "[]")
	cfg := config.Config{ReposDirs: []string{t.TempDir()}}
	a := &app{cfg: cfg, h: agentsMux{}}
	setLoad(t, 3)

	var nr *fleet.NoRoomError
	if _, err := testPlace(a, "", "", cfg); !errors.As(err, &nr) || !strings.HasPrefix(nr.Busy, "mac is busy") {
		t.Errorf("place on a busy machine = %v, want a NoRoomError that says so", err)
	}
	if m, err := testPlace(a, "local", "", cfg); err != nil || !m.Local {
		t.Errorf("place --on local = %v, %v; want this machine", m.Name, err)
	}
	a.o.now = true
	if m, err := testPlace(a, "", "", cfg); err != nil || !m.Local {
		t.Errorf("place --now = %v, %v; want this machine", m.Name, err)
	}

	a.o.now = false
	setLoad(t, 2)
	if m, err := testPlace(a, "", "", cfg); err != nil || !m.Local {
		t.Errorf("place at max_load = %v, %v; want this machine", m.Name, err)
	}
}

// Work that has a worktree here is opened also on a busy machine, not put in
// the queue. When its agent is there, max_agents does not matter either.
func TestPlaceStartOpensWorktreeHere(t *testing.T) {
	primary, wt, run := worktreeConfigEnv(t)
	run(wt, "branch", "-m", "you/eng-123")
	run(wt, "branch", "you/old")
	run(primary, "checkout", "-q", "-b", "you/main")
	t.Setenv("HAGOS_MACHINE", "mac")
	t.Setenv("HAGOS_MACHINES", "[]")
	r, err := git.Find(wt)
	if err != nil {
		t.Fatal(err)
	}
	setLoad(t, 3)

	other := []mux.Agent{{Name: "x", PaneID: "p2", WorkspaceID: "w2"}}
	inIt := []mux.Agent{{Name: "x", PaneID: "p1", WorkspaceID: "w1"}}
	for name, c := range map[string]struct {
		args      []string
		agents    []mux.Agent
		maxAgents int
		def       string // default_machine
		starts    bool
	}{
		"-b, no agent in it":                 {[]string{"-b", "you/eng-123"}, other, 0, "", true},
		"-b, its agent is there":             {[]string{"-b", "you/eng-123"}, inIt, 0, "", true},
		"the issue again":                    {[]string{"ENG-123"}, inIt, 0, "", true},
		"full, no agent in it":               {[]string{"ENG-123"}, other, 1, "", false},
		"full, its agent is there":           {[]string{"ENG-123"}, inIt, 1, "", true},
		"another branch":                     {[]string{"-b", "you/new"}, inIt, 0, "", false},
		"another issue":                      {[]string{"ENG-124"}, inIt, 0, "", false},
		"a prompt is always new":             {[]string{"eng 123"}, inIt, 0, "", false},
		"launch refuses the primary at once": {[]string{"-b", "main"}, inIt, 0, "", true},
		"a branch with no worktree":          {[]string{"-b", "you/old"}, inIt, 0, "", false},
		"default any, no agent in it":        {[]string{"ENG-123"}, other, 0, "any", true},
		"default any, its agent is there":    {[]string{"ENG-123"}, inIt, 1, "any", true},
		"default any, full, no agent in it":  {[]string{"ENG-123"}, other, 1, "any", false},
		"default any, another issue":         {[]string{"ENG-124"}, inIt, 0, "any", false},
		"default is our group":               {[]string{"ENG-123"}, other, 0, "macs", true},
		"default is another group":           {[]string{"ENG-123"}, other, 0, "vms", true},
	} {
		t.Run(name, func(t *testing.T) {
			o := startOptions(t, c.args...)
			cfg, err := o.startConfig(r)
			if err != nil {
				t.Fatal(err)
			}
			cfg.BranchPrefix = "you/"
			cfg.ReposDirs = []string{filepath.Dir(primary)}
			cfg.Machines = map[string]config.MachineConfig{"local": {MaxAgents: c.maxAgents, Group: "macs"}}
			cfg.DefaultMachine = c.def
			if c.def != "" { // a machine that does not answer
				t.Setenv("HAGOS_SSH", filepath.Join(t.TempDir(), "no-ssh"))
				cfg.Machines["vm-1"] = config.MachineConfig{Target: "vm-1", Group: "vms"}
			}
			ws := mux.Workspace{WorkspaceID: "w1", Worktree: &mux.WorkspaceWorktree{CheckoutPath: wt}}
			a := &app{o: o, r: r, cfg: cfg, h: &variantsMux{agents: c.agents, wss: []mux.Workspace{ws}}}
			task := parseTask(o.args, "", cfg)

			p, err := a.placeStart(&task)
			fleet.ReleaseClaim(p.Machine, p.Claim)

			var nr *fleet.NoRoomError
			switch {
			case c.starts && (err != nil || !p.Machine.Local):
				t.Errorf("place = %q, %v; want this machine", p.Machine.Name, err)
			case !c.starts && !errors.As(err, &nr):
				t.Errorf("place = %q, %v; want a NoRoomError", p.Machine.Name, err)
			}
		})
	}
}

// testQueue reads the queue, and fails the test when it cannot.
func testQueue(t *testing.T) *queueState {
	t.Helper()
	st, err := loadQueue()
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestQueueImportsJSON(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	file := queueJSON()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	old := `{"last": 7, "items": [
		{"id": 5, "added": "2026-12-01T10:00:00Z", "repo": "myapp", "args": ["--", "fix it"], "task": "fix it", "job": "jx", "labels": {"k": "v"}},
		{"id": 7, "repo": "myapp", "task": "loop ux", "loop": "myapp/ux", "go": true}
	]}`
	if err := os.WriteFile(file, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	st := testQueue(t)
	if len(st.Items) != 2 || st.Last != 7 {
		t.Fatalf("imported queue = %+v", st)
	}
	if it := st.Items[0]; it.ID != 5 || it.Task != "fix it" || it.Job != "jx" || it.Labels["k"] != "v" || !reflect.DeepEqual(it.Args, []string{"--", "fix it"}) || !it.Added.Equal(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("item 5 = %+v", it)
	}
	if it := st.Items[1]; it.ID != 7 || it.Loop != "myapp/ux" || !it.Go {
		t.Errorf("item 7 = %+v", it)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("queue.json is still there: %v", err)
	}
	if _, err := os.Stat(file + ".imported"); err != nil {
		t.Errorf("queue.json was not kept: %v", err)
	}

	// New numbers go on from the old ones.
	_ = updateQueue(func(st *queueState) {
		st.Last++
		st.Items = append(st.Items, &queueItem{ID: st.Last, Task: "new"})
	})
	if st := testQueue(t); st.Items[2].ID != 8 {
		t.Errorf("new item got #%d, want #8", st.Items[2].ID)
	}

	// Once only: an old Hagos writing queue.json again does not bring
	// back what was taken in, even in a new process.
	if err := os.WriteFile(file, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	queueImported.Clear()
	if st := testQueue(t); len(st.Items) != 3 {
		t.Errorf("queue.json was taken in twice: %+v", st.Items)
	}
}

func TestQueueImportsBrokenJSON(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	file := queueJSON()
	_ = os.MkdirAll(filepath.Dir(file), 0o755)
	if err := os.WriteFile(file, []byte("{half"), 0o644); err != nil {
		t.Fatal(err)
	}
	if st := testQueue(t); len(st.Items) != 0 {
		t.Errorf("queue = %+v, want empty", st.Items)
	}
	if data, err := os.ReadFile(file + ".imported"); err != nil || string(data) != "{half" {
		t.Errorf("the broken file was not kept: %q, %v", data, err)
	}
}

func TestQueueChangeFailsWhole(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	_ = updateQueue(func(st *queueState) {
		st.Last++
		st.Items = append(st.Items, &queueItem{ID: st.Last, Task: "one"})
	})
	// Two items with one number: the change fails, and nothing of it is kept.
	err := updateQueue(func(st *queueState) {
		st.Items[0].Task = "changed"
		st.Items = append(st.Items, &queueItem{ID: 1, Task: "same number"})
	})
	if err == nil {
		t.Fatal("a queue with one number twice was saved")
	}
	if st := testQueue(t); len(st.Items) != 1 || st.Items[0].Task != "one" {
		t.Errorf("after a failed change: %+v", st.Items)
	}
}

func TestQueueAddsAtOnce(t *testing.T) {
	// The CLI, the watch service and the phone server add at the same
	// time: every item gets in, each with its own number.
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	const n = 30
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			if err := updateQueue(func(st *queueState) {
				st.Last++
				st.Items = append(st.Items, &queueItem{ID: st.Last, Task: strconv.Itoa(i)})
			}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	st := testQueue(t)
	seen := map[int]bool{}
	for _, it := range st.Items {
		seen[it.ID] = true
	}
	if len(st.Items) != n || len(seen) != n || st.Last != n {
		t.Errorf("%d items, %d numbers, last %d; want %d of each", len(st.Items), len(seen), st.Last, n)
	}
}

func TestQueueImportUnreadable(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	file := queueJSON()
	_ = os.MkdirAll(file, 0o755) // a folder: there, but not a file to read
	if _, err := loadQueue(); err == nil || !strings.Contains(err.Error(), "move it away") {
		t.Fatalf("loadQueue = %v, want an error that says what to do", err)
	}
	// Fixed: taken in on the next try.
	_ = os.Remove(file)
	if st := testQueue(t); len(st.Items) != 0 {
		t.Errorf("queue = %+v", st.Items)
	}
}

func TestPhoneQueue(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if items, err := phoneQueue(); err != nil || items == nil || len(items) != 0 {
		t.Fatalf("empty queue = %v, %v; want []", items, err)
	}
	added := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	if err := updateQueue(func(st *queueState) {
		st.Last = 2
		st.Items = []*queueItem{
			{ID: 1, Added: added, Repo: "me/app", On: "vm-1", Task: "fix it", Args: []string{"--", "fix it"}, Waits: "vm-1 is offline", Job: "ab12"},
			{ID: 2, Added: added, Repo: "me/app", Task: "loop audit", Loop: "me/app/audit", Failed: "no repo"},
		}
	}); err != nil {
		t.Fatal(err)
	}
	items, err := phoneQueue()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].Version == "" || items[1].Version == "" {
		t.Fatalf("missing queue versions: %+v", items)
	}
	want := []phone.QueueItem{
		{ID: 1, Added: added, Repo: "me/app", On: "vm-1", Task: "fix it", Status: "waiting", Waits: "vm-1 is offline", Version: items[0].Version, Editable: true},
		{ID: 2, Added: added, Repo: "me/app", Task: "loop audit", Status: "failed", Failed: "no repo", Version: items[1].Version, Loop: true},
	}
	if !reflect.DeepEqual(items, want) {
		t.Errorf("phoneQueue() = %+v\nwant %+v", items, want)
	}
}
