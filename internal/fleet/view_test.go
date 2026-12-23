package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// shortState is a state dir with a path short enough for a Unix socket.
func shortState(t *testing.T) {
	t.Helper()
	dir, err := os.MkdirTemp("", "fv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	t.Setenv("XDG_STATE_HOME", dir)
}

// fakeNode is a machine's node API that counts what it is asked.
type fakeNode struct {
	info, list, claims atomic.Int32
	full               bool
	agents             int
}

func (n *fakeNode) serve(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/info":
			n.info.Add(1)
			writeAPIJSON(w, NodeInfo{Protocol: ProtocolVersion, Agents: n.agents, CPUs: 1, Repos: []NodeRepo{{Name: "myapp"}}, API: r.Host})
		case "/v1/list":
			n.list.Add(1)
			writeAPIJSON(w, []ListRow{{Name: "asked"}})
		case "/v1/claim":
			n.claims.Add(1)
			if n.full {
				writeAPIJSON(w, ClaimAnswer{Full: "full (2/2 agents)"})
				return
			}
			writeAPIJSON(w, ClaimAnswer{ID: "0123456789abcdef"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestHubAnswersFromView(t *testing.T) {
	shortState(t)
	t.Setenv("HAGOS_MACHINE", "hub")
	t.Setenv("HAGOS_MACHINES", "[]")
	t.Setenv("HAGOS_SSH", writeScript(t, "#!/bin/sh\necho 'ssh: Could not resolve hostname' >&2; exit 255\n"))
	vm1, vm2, vm3 := &fakeNode{full: true}, &fakeNode{agents: 1}, &fakeNode{}
	cfg := config.Config{Machines: map[string]config.MachineConfig{
		"vm-1": {Group: "g", MaxAgents: 2, Target: "vm-1"},
		"vm-2": {Group: "g", MaxAgents: 2, Target: "vm-2"},
		"vm-3": {Group: "down", Target: "vm-3"},
		"vm-4": {Group: "down", Target: "vm-4"},
	}}
	ms := map[string]Machine{}
	for name, n := range map[string]*fakeNode{"vm-1": vm1, "vm-2": vm2, "vm-3": vm3} {
		SaveAPIAddr(name, strings.TrimPrefix(n.serve(t).URL, "http://"))
		m, err := FindMachine(cfg, name)
		if err != nil {
			t.Fatal(err)
		}
		ms[name] = m
	}

	// The watch, with what the streams said: vm-1 is the least busy, vm-3
	// is offline.
	fw := NewWatch()
	room := func(agents int) *NodeInfo {
		return &NodeInfo{Protocol: ProtocolVersion, Agents: agents, CPUs: 1, Repos: []NodeRepo{{Name: "myapp"}}}
	}
	for name, agents := range map[string]int{"vm-1": 0, "vm-2": 1} {
		fw.state[name] = &MachineState{Machine: ms[name]}
		fw.update(ms[name], "api", NodeEvent{Protocol: ProtocolVersion, Rows: &[]ListRow{{Name: "eng-" + name}}, Info: room(agents)})
	}
	fw.state["vm-3"] = &MachineState{Machine: ms["vm-3"], Err: "no news for 45 seconds"}
	vm4, _ := FindMachine(cfg, "vm-4")
	fw.state["vm-4"] = &MachineState{Machine: vm4, Err: "no news for 45 seconds"}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- fw.ServeView(ctx) }()
	for deadline := time.Now().Add(5 * time.Second); LoadView() == nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the view does not answer")
		}
	}
	if info, err := os.Stat(ViewSocket()); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("socket: %v %v", info, err)
	}

	// The rows came with the stream: kept for completion and for when the
	// machine is offline.
	if cached := CachedRows("vm-1"); len(cached) != 1 || cached[0].Machine != "vm-1" {
		t.Errorf("cached rows = %+v", cached)
	}

	t.Run("list", func(t *testing.T) {
		res := RowsOf([]Machine{ms["vm-1"], ms["vm-3"]}, time.Second)
		if res[0].Err != nil || len(res[0].Val) != 1 || res[0].Val[0].Name != "eng-vm-1" || res[0].Val[0].Machine != "vm-1" {
			t.Errorf("vm-1: %+v", res[0])
		}
		if res[1].Err == nil || !strings.Contains(res[1].Err.Error(), "no news for 45 seconds") {
			t.Errorf("vm-3: %+v", res[1])
		}
		if n := vm1.list.Load() + vm3.list.Load(); n != 0 {
			t.Errorf("%d machines asked", n)
		}
	})

	t.Run("name lookup", func(t *testing.T) {
		m, err := FindRemote(cfg, "eng-vm-2")
		if err != nil || m.Name != "vm-2" {
			t.Errorf("FindRemote = %v %v", m.Name, err)
		}
		if n := vm1.list.Load() + vm2.list.Load(); n != 0 {
			t.Errorf("%d machines asked", n)
		}
	})

	t.Run("placement asks then confirms", func(t *testing.T) {
		// vm-1 looks emptiest but says it is full: vm-2 gets the work.
		p, err := Place(cfg, PlaceOpts{Spec: "g", Repo: "myapp", Version: "v"})
		if err != nil || p.Machine.Name != "vm-2" || p.Claim != "0123456789abcdef" {
			t.Fatalf("place = %+v %v", p, err)
		}
		if vm1.claims.Load() != 1 || vm2.claims.Load() != 1 {
			t.Errorf("claims asked: vm-1 %d, vm-2 %d", vm1.claims.Load(), vm2.claims.Load())
		}
		if n := vm1.info.Load() + vm2.info.Load(); n != 0 {
			t.Errorf("%d machines asked for info", n)
		}
		// Both full: the queue.
		vm2.full = true
		var nr *NoRoomError
		if _, err := Place(cfg, PlaceOpts{Spec: "g", Repo: "myapp", Version: "v"}); !errors.As(err, &nr) || !strings.Contains(err.Error(), "vm-2 is full (2/2 agents)") {
			t.Errorf("all full: %v", err)
		}
		vm2.full = false
		// --now and -n ask for no room.
		before := vm1.claims.Load() + vm2.claims.Load()
		for _, o := range []PlaceOpts{{Spec: "g", Repo: "myapp", Now: true}, {Spec: "g", Repo: "myapp", Look: true}} {
			if p, err := Place(cfg, o); err != nil || p.Machine.Name != "vm-1" || p.Claim != "" {
				t.Errorf("place %+v = %+v %v", o, p, err)
			}
		}
		if after := vm1.claims.Load() + vm2.claims.Load(); after != before {
			t.Errorf("--now or -n asked for room")
		}
		// A repo the view does not list there (cloned a moment ago): the
		// machine is asked, and its answer counts.
		infoBefore := vm1.info.Load()
		if p, err := Place(cfg, PlaceOpts{Spec: "g", Repo: "newrepo", Look: true}); err == nil || vm1.info.Load() != infoBefore+1 {
			t.Errorf("a repo not in the view: %+v %v, %d info asks", p, err, vm1.info.Load()-infoBefore)
		}
		// Offline in the view: not asked.
		var de *DownError
		if _, err := Place(cfg, PlaceOpts{Spec: "down", Repo: "myapp"}); !errors.As(err, &de) || vm3.info.Load() != 0 {
			t.Errorf("offline: %v, %d asks", err, vm3.info.Load())
		}
	})

	t.Run("placement skips a busy machine", func(t *testing.T) {
		vm1.full = false
		load := func(name string, agents int, load float64) {
			info := room(agents)
			info.Load = load
			fw.update(ms[name], "api", NodeEvent{Protocol: ProtocolVersion, Rows: &[]ListRow{{Name: "eng-" + name}}, Info: info})
		}
		opts := PlaceOpts{Spec: "g", Repo: "myapp", Version: "v"}
		before := vm1.claims.Load()

		// vm-1 has the fewest agents, but its load is over 2 per CPU.
		load("vm-1", 0, 2.5)
		p, err := Place(cfg, opts)
		if err != nil || p.Machine.Name != "vm-2" || vm1.claims.Load() != before {
			t.Errorf("vm-1 busy: %+v %v, %d claims asked of it", p, err, vm1.claims.Load()-before)
		}

		// Both busy: the queue, with why.
		load("vm-2", 1, 7)
		var nr *NoRoomError
		_, err = Place(cfg, opts)
		if !errors.As(err, &nr) || nr.Busy != "vm-1 is busy: its load is over max_load (2 per CPU, 1 CPU); vm-2 is busy: its load is over max_load (2 per CPU, 1 CPU)" {
			t.Errorf("both busy: %v, %+v", err, nr)
		}
		if err != nil && !strings.Contains(err.Error(), "vm-2 (1/2 agents, load 7.0) is busy") {
			t.Errorf("both busy: %v", err)
		}

		// Work with a worktree on this machine, which is busy too: --on g
		// stays in the group, but with g as the default it opens here.
		asks, work := 0, opts
		work.LocalInfo = func() *NodeInfo { return &NodeInfo{Repos: room(0).Repos, Load: 9, CPUs: 1} }
		work.Here = func() (open, running bool) { asks++; return true, false }
		if p, err := Place(cfg, work); !errors.As(err, &nr) || asks != 0 {
			t.Errorf("--on g with a worktree here: %+v %v, asked %d times", p, err, asks)
		}
		for _, def := range []string{"g", "any", "local"} {
			asks = 0
			work.Spec, work.RepoCfg.DefaultMachine = "", def
			if p, err := Place(cfg, work); err != nil || !p.Machine.Local || asks != 1 {
				t.Errorf("default_machine %s with a worktree here: %+v %v, asked %d times", def, p, err, asks)
			}
		}

		// One with room goes first, when it is the default.
		asks = 0
		work.RepoCfg.DefaultMachine = "g"
		load("vm-2", 1, 0)
		if p, err := Place(cfg, work); err != nil || p.Machine.Name != "vm-2" || asks != 0 {
			t.Errorf("vm-2 has room again: %+v %v, asked %d times", p, err, asks)
		}
		load("vm-2", 1, 7)

		opts.Now = true
		if p, err := Place(cfg, opts); err != nil || p.Machine.Name != "vm-1" {
			t.Errorf("--now: %+v %v", p, err)
		}
	})

	// The watch stops: commands ask the machines as before.
	cancel()
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	if LoadView() != nil {
		t.Fatal("a view after the watch stopped")
	}
	if res := RowsOf([]Machine{ms["vm-1"]}, 5*time.Second); res[0].Err != nil || res[0].Val[0].Name != "asked" || vm1.list.Load() != 1 {
		t.Errorf("without the watch: %+v (%d asks)", res[0], vm1.list.Load())
	}
	vm1.full = false
	asked := vm1.info.Load()
	if p, err := Place(cfg, PlaceOpts{Spec: "g", Repo: "myapp", Version: "v"}); err != nil || p.Machine.Name != "vm-1" || vm1.info.Load() != asked+1 {
		t.Errorf("place without the watch: %+v %v (%d info asks)", p, err, vm1.info.Load()-asked)
	}
}

// A stream line carries rows and room; one from an older Hagos does not,
// and then the machine is asked.
func TestViewWithoutRows(t *testing.T) {
	shortState(t)
	fw := NewWatch()
	m := Machine{Name: "vm-1", Target: "vm-1"}
	fw.state["vm-1"] = &MachineState{Machine: m}
	var ev NodeEvent
	if err := json.Unmarshal(fmt.Appendf(nil, `{"protocol":%d,"agents":[],"routes":[]}`, ProtocolVersion), &ev); err != nil {
		t.Fatal(err)
	}
	fw.update(m, "ssh", ev)
	v := fw.View()
	if len(v) != 1 || !v[0].Online || v[0].Rows != nil || v[0].Info != nil {
		t.Errorf("view = %+v", v)
	}
	// herdr down there: the rows it had stay, marked as such.
	fw.update(m, "ssh", NodeEvent{Protocol: ProtocolVersion, Rows: &[]ListRow{{Name: "a"}}})
	fw.update(m, "ssh", NodeEvent{Protocol: ProtocolVersion, Error: "herdr: connection refused"})
	if v := fw.View(); !v[0].HerdrDown || v[0].Rows == nil || len(*v[0].Rows) != 1 {
		t.Errorf("herdr down: %+v", v[0])
	}
}

// The time of the kept rows is when the machine last sent rows, also when
// they are the same ones. A line without rows does not change it.
func TestKeptRowsTime(t *testing.T) {
	shortState(t)
	fw := NewWatch()
	m := Machine{Name: "vm-1", Target: "vm-1"}
	fw.state["vm-1"] = &MachineState{Machine: m}
	rows := NodeEvent{Protocol: ProtocolVersion, Rows: &[]ListRow{{Name: "a"}}}
	fw.update(m, "ssh", rows)

	old := time.Now().Add(-time.Hour)
	isNew := func(ev NodeEvent) bool {
		t.Helper()
		if err := os.Chtimes(RowsCachePath("vm-1"), old, old); err != nil {
			t.Fatal(err)
		}
		fw.update(m, "ssh", ev)

		fi, err := os.Stat(RowsCachePath("vm-1"))
		if err != nil {
			t.Fatal(err)
		}
		return fi.ModTime().After(old.Add(time.Minute))
	}
	if !isNew(rows) {
		t.Error("the same rows again: the time is still the old one")
	}
	if isNew(NodeEvent{Protocol: ProtocolVersion, Error: "herdr: connection refused"}) {
		t.Error("herdr down: a new time without rows")
	}
	if isNew(NodeEvent{Protocol: ProtocolVersion}) {
		t.Error("an older Hagos: a new time without rows")
	}
	if got := CachedRows("vm-1"); len(got) != 1 || got[0].Name != "a" {
		t.Errorf("rows: %+v", got)
	}

	// A machine taken out of the fleet: its last lines do not bring the file
	// back.
	if err := os.Remove(RowsCachePath("vm-1")); err != nil {
		t.Fatal(err)
	}
	fw.update(m, "ssh", rows)
	if _, err := os.Stat(RowsCachePath("vm-1")); !os.IsNotExist(err) {
		t.Errorf("the file is back: %v", err)
	}
}
