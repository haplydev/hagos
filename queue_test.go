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

func (m agentsMux) Agents() ([]mux.Agent, error) { return m.agents, nil }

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
		if err := (&app{}).queueList(); err != nil {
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
	a := &app{o: o, resolved: &resolved{Plugin: "lessons", URL: link, Title: "rules and checks from earlier work"}}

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
	_ = loop.Update(func(st *loop.State) { st.Entry("myapp/ux").Due = true })
	id := testQueue(t).Items[1].ID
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

	// No max_agents or max_working: every due run goes at once, and other
	// work is not held back for a minute.
	qr := &queueRunner{a: &app{h: agentsMux{}}}
	qr.startNext()
	for _, it := range testQueue(t).Items {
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

	// No limit: one pass starts them all, and nothing holds back the next.
	log := fakeStarts(t)
	queueTwo()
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

	// With a limit: one, and then a wait.
	_ = os.Remove(log)
	queueTwo()
	writeHomeConfig(t, "[machines.local]\nmax_working = 2\n")
	qr = &queueRunner{a: &app{h: agentsMux{}}}
	qr.startNext()
	if n, left := starts(log), len(testQueue(t).Items); n != 1 || left != 1 {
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
	want := []phone.QueueItem{
		{ID: 1, Added: added, Repo: "me/app", On: "vm-1", Task: "fix it", Status: "waiting", Waits: "vm-1 is offline"},
		{ID: 2, Added: added, Repo: "me/app", Task: "loop audit", Status: "failed", Failed: "no repo"},
	}
	if !reflect.DeepEqual(items, want) {
		t.Errorf("phoneQueue() = %+v\nwant %+v", items, want)
	}
}
