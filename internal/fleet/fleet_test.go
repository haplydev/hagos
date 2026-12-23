package fleet

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "hagos-fleet-test-*")
	if err != nil {
		panic(err)
	}
	// Run inside a Hagos agent or on a fleet machine, the shell may have
	// HAGOS_MACHINE, HAGOS_PROTOCOL and so on (or AGENTCTL_ from before
	// the rename). Tests must not see them.
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "HAGOS_") || strings.HasPrefix(name, "AGENTCTL_") {
			os.Unsetenv(name)
		}
	}
	os.Setenv("XDG_STATE_HOME", dir)
	LoadAverage = func() float64 { return 0 } // not how busy this machine is
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func TestSplitAt(t *testing.T) {
	tests := []struct{ in, name, machine string }{
		{"eng-123@vm-1", "eng-123", "vm-1"},
		{"myapp/eng-123@vm-1", "myapp/eng-123", "vm-1"},
		{"eng-123", "eng-123", ""},
		{"@vm-1", "@vm-1", ""},
		{"eng-123@", "eng-123@", ""},
		{"mail bob@example.com", "mail bob@example.com", ""},
		{"https://x@y.com/a", "https://x@y.com/a", ""},
	}
	for _, tt := range tests {
		if n, m := SplitAt(tt.in); n != tt.name || m != tt.machine {
			t.Errorf("SplitAt(%q) = %q, %q; want %q, %q", tt.in, n, m, tt.name, tt.machine)
		}
	}
}

func TestForwardArgs(t *testing.T) {
	got := ForwardArgs([]string{"--on", "vm-1", "ship", "eng-1@vm-1", "--draft", "--session=x", "--", "--on", "a@b"}, "eng-1")
	want := []string{"ship", "eng-1", "--draft", "--", "--on", "a@b"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ForwardArgs = %q, want %q", got, want)
	}
}

func TestSSHHost(t *testing.T) {
	for in, want := range map[string][2]string{
		"workbox":                   {"workbox", ""},
		"me@host":                   {"me@host", ""},
		"ssh://me@server:2222":      {"me@server", "2222"},
		"ssh://server":              {"server", ""},
		"ssh://me@[2001:db8::1]:22": {"me@2001:db8::1", "22"},
	} {
		if h, p := SSHHost(in); h != want[0] || p != want[1] {
			t.Errorf("SSHHost(%q) = %q %q, want %q %q", in, h, p, want[0], want[1])
		}
	}
}

func TestGoPlatform(t *testing.T) {
	for in, want := range map[string][2]string{
		"Linux x86_64\n": {"linux", "amd64"},
		"Linux aarch64":  {"linux", "arm64"},
		"Darwin arm64":   {"darwin", "arm64"},
		"":               {"linux", "amd64"},
	} {
		if osName, arch := GoPlatform(in); osName != want[0] || arch != want[1] {
			t.Errorf("GoPlatform(%q) = %s/%s", in, osName, arch)
		}
	}
}

func TestPickNumbers(t *testing.T) {
	if got := PickNumbers("3, 1 9 1", 4); !reflect.DeepEqual(got, []int{0, 2}) {
		t.Errorf("PickNumbers = %v", got)
	}
	if got := PickNumbers("all", 3); !reflect.DeepEqual(got, []int{0, 1, 2}) {
		t.Errorf("PickNumbers all = %v", got)
	}
	if got := PickNumbers("", 3); len(got) != 0 {
		t.Errorf("PickNumbers empty = %v", got)
	}
}

func TestCloneTarget(t *testing.T) {
	home, _ := os.UserHomeDir()
	if got := CloneTarget(filepath.Join(home, "dev", "github.com", "o", "r")); got != "dev/github.com/o/r" {
		t.Error(got)
	}
	if got := CloneTarget("/opt/src/r"); got != "dev/r" {
		t.Error(got)
	}
}

func TestAccepts(t *testing.T) {
	vm := Machine{Name: "vm-1", Cfg: config.MachineConfig{Account: "personal", Repos: []string{"hobby"}}}
	if why := Accepts(vm, "hobby", config.Config{Account: "personal"}); why != "" {
		t.Errorf("should accept: %s", why)
	}
	if why := Accepts(vm, "hobby", config.Config{Account: "work"}); !strings.Contains(why, "account") {
		t.Errorf("work repo on a personal machine: %q", why)
	}
	if why := Accepts(vm, "other", config.Config{}); !strings.Contains(why, "does not take") {
		t.Errorf("repo not in repos: %q", why)
	}
}

func TestBusyLess(t *testing.T) {
	c := func(name string, agents int, load float64, sleeps bool) Candidate {
		return Candidate{Machine: Machine{Name: name, Cfg: config.MachineConfig{Sleeps: sleeps}}, Info: &NodeInfo{Agents: agents, Load: load, CPUs: 4}}
	}
	list := []Candidate{c("air", 0, 0, true), c("vm-1", 3, 1, false), c("vm-2", 1, 3, false), c("vm-3", 1, 0.5, false)}
	slices.SortStableFunc(list, func(a, b Candidate) int {
		if BusyLess(a, b) {
			return -1
		}
		if BusyLess(b, a) {
			return 1
		}
		return 0
	})
	var names []string
	for _, x := range list {
		names = append(names, x.Machine.Name)
	}
	if want := []string{"vm-3", "vm-2", "vm-1", "air"}; !reflect.DeepEqual(names, want) {
		t.Errorf("order = %v, want %v", names, want)
	}
}

func TestMachinesFor(t *testing.T) {
	t.Setenv("HAGOS_MACHINES", `[{"id":"a1","label":"vm-1","target":"vm-1","session":"default","enabled":true},
		{"id":"a2","label":"vm-2","target":"vm-2","session":"default","enabled":true},
		{"id":"a3","label":"old","target":"old","session":"default","enabled":false},
		{"id":"a4","label":"herdr-only","target":"x","session":"default","enabled":true}]`)
	t.Setenv("HAGOS_PROTOCOL", "")
	cfg := config.Default()
	cfg.Machines = map[string]config.MachineConfig{"vm-1": {Group: "hetzner"}, "vm-2": {Group: "hetzner"}}
	names := func(ms []Machine) []string {
		var out []string
		for _, m := range ms {
			out = append(out, m.Name)
		}
		return out
	}
	ms, err := MachinesFor(cfg, "hetzner")
	if err != nil || !reflect.DeepEqual(names(ms), []string{"vm-1", "vm-2"}) {
		t.Errorf("group: %v %v", names(ms), err)
	}
	if ms, _ := MachinesFor(cfg, "any"); len(ms) != 3 || !ms[0].Local {
		t.Errorf("any: %v", names(ms))
	}
	if ms, _ := MachinesFor(cfg, "a2"); len(ms) != 1 || ms[0].Name != "vm-2" {
		t.Errorf("by id: %v", names(ms))
	}
	if _, err := MachinesFor(cfg, "old"); err == nil {
		t.Error("a disabled machine is not in the fleet")
	}
	if _, err := MachinesFor(cfg, "herdr-only"); err == nil {
		t.Error("a machine without [machines.<label>] is not in the fleet")
	}
	if ms, _ := MachinesFor(cfg, "local"); len(ms) != 1 || !ms[0].Local {
		t.Errorf("local: %v", names(ms))
	}
}

func TestMachinesFromConfigWithoutHerdr(t *testing.T) {
	t.Setenv("HAGOS_MACHINES", "[]") // herdr knows nothing
	t.Setenv("HAGOS_PROTOCOL", "")
	cfg := config.Default()
	cfg.Machines = map[string]config.MachineConfig{"vm-1": {Target: "dev@vm-1"}, "hand-written": {}, "local": {Account: "work"}}
	ms := Machines(cfg)
	if len(ms) != 2 || !ms[0].Local || ms[0].Cfg.Account != "work" || ms[1].Name != "vm-1" || ms[1].Target != "dev@vm-1" {
		t.Errorf("Machines = %+v", ms)
	}
}

func TestOlderBuild(t *testing.T) {
	for _, tt := range []struct {
		a, b  string
		older bool
	}{
		{"20261013.0900-abc", "20261013.1000-def", true},
		{"20261013.1000-def", "20261013.0900-abc", false},
		{"20261013.1000-def-dirty", "20261013.1000-def", false},
		{"dev", "20261013.1000-def", false},
		{"20261013.1000-def", "", false},
	} {
		if got := OlderBuild(tt.a, tt.b); got != tt.older {
			t.Errorf("OlderBuild(%q, %q) = %v", tt.a, tt.b, got)
		}
	}
}

func TestRemoteNotifier(t *testing.T) {
	var got []string
	rn := NewRemoteNotifier(NotifyCallbacks{
		Notify:   func(title, body, sound, agent string) { got = append(got, title) },
		UserAway: func() bool { return false },
	})
	vm := Machine{Name: "vm-1"}
	state := func(herdrDown bool, agents ...RemoteAgent) []MachineState {
		return []MachineState{{Machine: vm, Online: true, HerdrDown: herdrDown, Event: NodeEvent{Agents: agents}}}
	}
	a := func(pane, status string) RemoteAgent {
		return RemoteAgent{Pane: pane, Name: "wt-" + pane, Kind: "claude", Status: status}
	}
	rn.Tick(state(false, a("p1", "blocked")))                     // there before: not news
	rn.Tick(state(false, a("p1", "blocked"), a("p2", "blocked"))) // new and stuck at startup
	rn.Tick(state(false, a("p1", "blocked"), a("p2", "blocked"), a("p3", "working")))
	rn.Tick(state(true)) // herdr down: nothing changes
	rn.Tick(state(false, a("p1", "working"), a("p2", "blocked"), a("p3", "done")))
	want := []string{"wt-p2@vm-1 needs your input", "wt-p3@vm-1 is done"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("notifications = %q, want %q", got, want)
	}
}

// An agent that starts and is done between two looks is first seen done.
// It got its task after the watch started following the machine, so it is
// news; one that was done before that is not (#184).
func TestRemoteNotifierFastAgent(t *testing.T) {
	var got, events []string
	rn := NewRemoteNotifier(NotifyCallbacks{
		Notify:   func(title, body, sound, agent string) { got = append(got, title) },
		UserAway: func() bool { return false },
		AgentEvent: func(typ, machine string, wt RemoteWorktree, kind string) bool {
			events = append(events, typ+":"+wt.Name)
			return true
		},
	})
	vm := Machine{Name: "vm-1"}
	old := RemoteWorktree{Name: "old", Path: "/w/old", Started: time.Now().Add(-time.Hour)}
	state := func(wts []RemoteWorktree, agents ...RemoteAgent) []MachineState {
		return []MachineState{{Machine: vm, Online: true, Event: NodeEvent{Agents: agents, Worktrees: &wts}}}
	}
	rn.Tick(state([]RemoteWorktree{old}))
	fast := RemoteWorktree{Name: "fast", Path: "/w/fast", Started: time.Now().Add(time.Second)}
	rn.Tick(state([]RemoteWorktree{old, fast},
		RemoteAgent{Pane: "p1", Name: "old", Path: "/w/old", Kind: "claude", Status: "done"},   // opened again, done long ago
		RemoteAgent{Pane: "p2", Name: "fast", Path: "/w/fast", Kind: "claude", Status: "done"}, // new and done already
	))
	if want := []string{"fast@vm-1 is done"}; !reflect.DeepEqual(got, want) {
		t.Errorf("notifications = %q, want %q", got, want)
	}
	if want := []string{"done:fast"}; !reflect.DeepEqual(events, want) {
		t.Errorf("events = %q, want %q", events, want)
	}

	// A harness that is still starting shows idle: no done. One whose
	// worktree the machine's list does not have yet is looked at again.
	got, events = nil, nil
	booting := RemoteWorktree{Name: "booting", Path: "/w/booting", Started: time.Now().Add(time.Second)}
	late := RemoteAgent{Pane: "p4", Name: "late", Path: "/w/late", Kind: "claude", Status: "done"}
	rn.Tick(state([]RemoteWorktree{old, fast, booting},
		RemoteAgent{Pane: "p3", Name: "booting", Path: "/w/booting", Kind: "claude", Status: "idle"}, late))
	if len(got) != 0 {
		t.Fatalf("notifications = %q, want none", got)
	}
	lateWt := RemoteWorktree{Name: "late", Path: "/w/late", Started: time.Now().Add(time.Second)}
	rn.Tick(state([]RemoteWorktree{old, fast, booting, lateWt},
		RemoteAgent{Pane: "p3", Name: "booting", Path: "/w/booting", Kind: "claude", Status: "idle"}, late))
	if want := []string{"late@vm-1 is done"}; !reflect.DeepEqual(got, want) {
		t.Errorf("notifications = %q, want %q", got, want)
	}

	// A new agent in an old worktree (reuse): the list still has the old
	// start for a while. It is looked at again until the list is new.
	clock := time.Now()
	now = func() time.Time { return clock }
	t.Cleanup(func() { now = time.Now })
	got = nil
	reused := RemoteWorktree{Name: "reused", Path: "/w/reused", Started: time.Now().Add(-time.Hour)}
	again := RemoteAgent{Pane: "p5", Name: "reused", Path: "/w/reused", Kind: "claude", Status: "done"}
	base := []RemoteWorktree{old, fast, booting, lateWt}
	rn.Tick(state(append(base, reused), again))
	clock = clock.Add(5 * time.Second)
	reused.Started = time.Now().Add(time.Second) // the list is new
	rn.Tick(state(append(base, reused), again))
	if want := []string{"reused@vm-1 is done"}; !reflect.DeepEqual(got, want) {
		t.Errorf("reuse: notifications = %q, want %q", got, want)
	}

	// An old agent opened again stays quiet once the list must be new.
	got = nil
	stale := RemoteWorktree{Name: "stale", Path: "/w/stale", Started: time.Now().Add(-time.Hour)}
	opened := RemoteAgent{Pane: "p6", Name: "stale", Path: "/w/stale", Kind: "claude", Status: "done"}
	for range 3 {
		rn.Tick(state(append(base, reused, stale), again, opened))
		clock = clock.Add(15 * time.Second)
	}
	if len(got) != 0 || len(rn.unsure) != 0 {
		t.Errorf("old agent: notifications = %q, unsure = %v", got, rn.unsure)
	}
}

// An agent that stopped on a plan (plan_gate) has a plan ready, not work
// done. A reviewer is never one.
func TestRemoteNotifierPlanReady(t *testing.T) {
	var got []string
	rn := NewRemoteNotifier(NotifyCallbacks{
		Notify:   func(title, body, sound, agent string) { got = append(got, title) },
		UserAway: func() bool { return false },
	})
	vm := Machine{Name: "vm-1"}
	state := func(agents ...RemoteAgent) []MachineState {
		return []MachineState{{Machine: vm, Online: true, Event: NodeEvent{Agents: agents}}}
	}
	a := func(pane, status string, plan, review bool) RemoteAgent {
		return RemoteAgent{Pane: pane, Name: "wt-" + pane, Kind: "claude", Status: status, PlanReady: plan, Review: review}
	}
	rn.Tick(state(a("p1", "working", false, false), a("p2", "working", false, false), a("p3", "working", false, true)))
	rn.Tick(state(a("p1", "done", true, false), a("p2", "idle", false, false), a("p3", "done", true, true)))
	rn.Tick(state(a("p1", "blocked", true, false), a("p2", "idle", false, false), a("p3", "done", true, true)))
	want := []string{"wt-p1@vm-1 has a plan ready", "wt-p2@vm-1 is done", "wt-p3@vm-1 review is done", "wt-p1@vm-1 needs your input"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("notifications = %q, want %q", got, want)
	}
}

func TestRemoteNotifierStuck(t *testing.T) {
	type notice struct{ title, body, sound string }
	var got []notice
	rn := NewRemoteNotifier(NotifyCallbacks{
		Notify:   func(title, body, sound, agent string) { got = append(got, notice{title, body, sound}) },
		UserAway: func() bool { return false },
	})
	vm := Machine{Name: "hetzner-abc", Pool: "hetzner"}
	state := func(agents ...RemoteAgent) []MachineState {
		return []MachineState{{Machine: vm, Online: true, Event: NodeEvent{Agents: agents}}}
	}
	a := func(pane, status, stuck string, plan bool) RemoteAgent {
		return RemoteAgent{Pane: pane, Name: "wt-" + pane, Kind: "claude", Status: status, Context: "app · b", Stuck: stuck, PlanReady: plan}
	}
	rn.Tick(state(a("p1", "working", "", false), a("p2", "working", "", false), a("p3", "working", "", false)))
	rn.Tick(state(a("p1", "done", "Go is not installed, and I cannot run the tests.", false), a("p2", "done", "", false),
		a("p3", "done", "a plan", true)))
	want := []notice{
		{"wt-p1@hetzner-abc is stuck", "Go is not installed, and I cannot run the tests. · app · b · claude", "Ping"},
		{"wt-p2@hetzner-abc is done", "app · b · claude", "Glass"},
		{"wt-p3@hetzner-abc has a plan ready", "app · b · claude", "Glass"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("notifications = %q, want %q", got, want)
	}
}

// A done agent whose lead is told gives you nothing, on no channel. The event
// still comes, as that is how the lead is told.
func TestRemoteNotifierQuiet(t *testing.T) {
	var got, events []string
	away, logged, stuck := false, true, ""
	rn := NewRemoteNotifier(NotifyCallbacks{
		AgentEvent: func(typ, _ string, wt RemoteWorktree, _ string) bool {
			events = append(events, wt.Name+" "+typ)
			return logged
		},
		Quiet:      func(wt RemoteWorktree) bool { return wt.Task != nil },
		Phone:      func(_, _, title, _ string) { got = append(got, "phone: "+title) },
		EmitNotify: func(title, _ string) { got = append(got, "plugins: "+title) },
		Notify:     func(title, _, _, _ string) { got = append(got, "mac: "+title) },
		UserAway:   func() bool { return away },
	})
	list := []RemoteWorktree{{Name: "piece", Path: "/w/piece", Task: &EventTask{}}, {Name: "yours", Path: "/w/yours"}}
	tick := func(piece, yours string) {
		rn.Tick([]MachineState{{Machine: Machine{Name: "vm-1"}, Online: true, Event: NodeEvent{Worktrees: &list, Agents: []RemoteAgent{
			{Pane: "p1", Name: "piece", Path: "/w/piece", Kind: "claude", Status: piece, Stuck: stuck},
			{Pane: "p2", Name: "yours", Path: "/w/yours", Kind: "claude", Status: yours},
		}}}})
	}

	tick("working", "working")
	tick("done", "done")
	away = true
	tick("working", "working")
	tick("done", "working")
	tick("blocked", "working")

	want := []string{"phone: yours@vm-1 is done", "mac: yours@vm-1 is done", "phone: piece@vm-1 needs your input", "plugins: piece@vm-1 needs your input"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("notifications = %q, want %q", got, want)
	}
	if want := []string{"piece done", "yours done", "piece done", "piece blocked"}; !reflect.DeepEqual(events, want) {
		t.Errorf("events = %q, want %q", events, want)
	}

	// Its lead does not hear of it, or it is stuck on a pool's machine.
	got, away = nil, false
	logged = false
	tick("working", "working")
	tick("done", "working")
	logged, stuck = true, "Go is not installed."
	tick("working", "working")
	tick("done", "working")

	want = []string{"phone: piece@vm-1 is done", "mac: piece@vm-1 is done", "phone: piece@vm-1 is stuck", "mac: piece@vm-1 is stuck"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("not in the log, and stuck: notifications = %q, want %q", got, want)
	}
}

func TestPlaceOnPool(t *testing.T) {
	t.Setenv("HAGOS_MACHINES", "[]")
	t.Setenv("HAGOS_PROTOCOL", "")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	cfg := config.Default()
	cfg.Pools = map[string]config.PoolConfig{"cloud": {Create: "c", Destroy: "d", Max: 2}}
	// A pool with no machines yet is a group with none: no error.
	if ms, err := MachinesFor(cfg, "cloud"); err != nil || len(ms) != 0 {
		t.Errorf("MachinesFor(pool) = %v, %v; want none, no error", ms, err)
	}
	if _, err := MachinesFor(cfg, "nowhere"); err == nil {
		t.Error("MachinesFor(unknown) gave no error")
	}
	// --on the pool: no room yet, so the work goes in the queue, where the
	// pool makes a machine for it.
	_, err := Place(cfg, PlaceOpts{Spec: "cloud", Repo: "myapp"})
	var nr *NoRoomError
	if !errors.As(err, &nr) || !strings.Contains(err.Error(), "pool cloud") {
		t.Errorf("Place(--on pool) = %v, want a NoRoomError", err)
	}
	if !slices.Contains(TakenNames(cfg), "cloud") {
		t.Error("a machine that joins can be called like the pool")
	}
}

// A start on a pool's machine always takes a claim, also with no limits and
// when --on names it: the pool deletes an idle machine only when it has
// given no room, so the machine is not deleted under the start.
func TestPlaceClaimsOnPoolMachine(t *testing.T) {
	membersHome(t)
	t.Setenv("HAGOS_PROTOCOL", "")
	calls := filepath.Join(t.TempDir(), "calls")
	t.Setenv("HAGOS_SSH", writeScript(t, `#!/bin/sh
echo "$*" >> `+calls+`
case "$*" in
*claim*) cat >/dev/null; echo '{"id":"0123456789abcdef","agents":0,"working":0}' ;;
*) echo '{"protocol":`+strconv.Itoa(ProtocolVersion)+`,"agents":0,"cpus":2,"repos":[]}' ;;
esac
`))
	if err := saveMember(Member{Name: "cloud-abc", ID: "n1", Target: "dev@100.64.0.5", Group: "cloud", Pool: "cloud"}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Pools = map[string]config.PoolConfig{"cloud": {Create: "c", Destroy: "d", Max: 2}}
	claims := func() int {
		data, _ := os.ReadFile(calls)
		return strings.Count(string(data), "claim")
	}

	// Named with --on: no room asked for, but a claim.
	p, err := Place(cfg, PlaceOpts{Spec: "cloud-abc", Repo: "myapp"})
	if err != nil || p.Claim != "0123456789abcdef" || p.Machine.Pool != "cloud" {
		t.Fatalf("--on the pool's machine = %+v, %v; want it, with a claim", p, err)
	}
	// The pool's group, no limits, and the repo not there yet: picked,
	// with a claim.
	p, err = Place(cfg, PlaceOpts{Spec: "cloud", Repo: "myapp"})
	if err != nil || p.Machine.Name != "cloud-abc" || p.Claim == "" {
		t.Fatalf("--on the pool = %+v, %v; want cloud-abc, with a claim", p, err)
	}
	// A start from the queue has its claim already (--claim): no second
	// one, which nobody would use, and which would fill the machine.
	before := claims()
	if p, err := Place(cfg, PlaceOpts{Spec: "cloud-abc", Repo: "myapp", Claimed: true}); err != nil || p.Claim != "" || claims() != before {
		t.Errorf("--on with --claim = %+v, %v (%d claims asked); want no claim", p, err, claims()-before)
	}
	if p, err := Place(cfg, PlaceOpts{Spec: "cloud", Repo: "myapp", Claimed: true}); err != nil || p.Claim != "" || claims() != before {
		t.Errorf("--on the pool with --claim = %+v, %v; want no claim", p, err)
	}
	// -n starts nothing, so it takes nothing.
	if p, err := Place(cfg, PlaceOpts{Spec: "cloud-abc", Repo: "myapp", Look: true}); err != nil || p.Claim != "" || claims() != before {
		t.Errorf("-n = %+v, %v; want no claim", p, err)
	}
}

func TestPhoneEvent(t *testing.T) {
	for _, tc := range []struct {
		old, cur, title string
		review          bool
		want            string
	}{
		{"working", "blocked", "needs your input", true, ""},
		{"idle", "blocked", "needs your input", true, ""},
		{"working", "done", "review is done", true, "review"},
		{"working", "idle", "review is done", true, "review"},
		{"working", "blocked", "needs your input", false, "blocked"},
		{"working", "done", PlanReadyTitle, false, "blocked"},
		{"working", "idle", StuckTitle, false, "blocked"},
		{"working", "done", "is done", false, "done"},
	} {
		if got := PhoneEvent(tc.old, tc.cur, tc.title, tc.review); got != tc.want {
			t.Errorf("PhoneEvent(%q, %q, %q, %v) = %q, want %q", tc.old, tc.cur, tc.title, tc.review, got, tc.want)
		}
	}
}

func TestPhoneNotificationPresentAndAway(t *testing.T) {
	for _, away := range []bool{true, false} {
		var got []string
		desktop := 0
		rn := NewRemoteNotifier(NotifyCallbacks{
			Phone:    func(event, pane, title, body string) { got = append(got, event+" "+pane) },
			Notify:   func(string, string, string, string) { desktop++ },
			UserAway: func() bool { return away },
		})
		tick := func(status string, review bool) {
			a := RemoteAgent{Pane: "w1:p3", Name: "branch", Path: "/work/branch", Kind: "claude", Status: status, Review: review}
			agents := []RemoteAgent{a}
			if review {
				agents = append(agents,
					RemoteAgent{Pane: "w2:p1", Name: "branch", Path: "/other/branch", Status: "working"},
					RemoteAgent{Pane: "w1:p1", Name: "branch", Path: a.Path, Status: "working"})
			}
			rn.Tick([]MachineState{{Machine: Machine{Name: "work"}, Online: true, Event: NodeEvent{Agents: agents}}})
		}
		tick("working", false)
		tick("blocked", false)
		tick("working", false)
		tick("done", false)
		tick("working", true)
		tick("blocked", true)
		tick("working", true)
		tick("done", true)
		if !reflect.DeepEqual(got, []string{"blocked w1:p3@work", "done w1:p3@work", "review w1:p1@work"}) ||
			away && desktop != 0 || !away && desktop != 3 {
			t.Errorf("away=%v, phone %v, desktop %d", away, got, desktop)
		}
	}
}

func TestNoRoom(t *testing.T) {
	load := func(v float64) *float64 { return &v }
	const busy = "busy: its load is over max_load (2 per CPU, 8 CPUs)"
	for _, c := range []struct {
		name string
		m    Machine
		info *NodeInfo
		want string
	}{
		{"at the default", Machine{}, &NodeInfo{Load: 16, CPUs: 8}, ""},
		{"over the default", Machine{}, &NodeInfo{Load: 16.1, CPUs: 8}, busy},
		{"over, but under max_working", Machine{Cfg: config.MachineConfig{MaxWorking: 5}}, &NodeInfo{Working: 1, Load: 45, CPUs: 8}, busy},
		{"full and busy", Machine{Cfg: config.MachineConfig{MaxAgents: 1}}, &NodeInfo{Agents: 1, Load: 45, CPUs: 8}, "full"},
		{"max_load = 0", Machine{Cfg: config.MachineConfig{MaxLoad: load(0)}}, &NodeInfo{Load: 45, CPUs: 8}, ""},
		{"max_load = 0.5", Machine{Cfg: config.MachineConfig{MaxLoad: load(0.5)}}, &NodeInfo{Load: 5, CPUs: 8}, "busy: its load is over max_load (0.5 per CPU, 8 CPUs)"},
		{"no CPU count", Machine{}, &NodeInfo{Load: 45}, ""},
		{"no answer", Machine{}, nil, ""},
		{"a pool's new machine", Machine{Pool: "cloud"}, &NodeInfo{Load: 45, CPUs: 8}, ""},
		{"a pool's machine with an agent", Machine{Pool: "cloud"}, &NodeInfo{Agents: 1, Load: 45, CPUs: 8}, busy},
	} {
		if got := (Candidate{Machine: c.m, Info: c.info}).NoRoom(); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// sysctl writes 2,10 in a locale with a decimal comma.
func TestReadLoadInOtherLocale(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("reads the load with sysctl")
	}
	t.Setenv("LC_ALL", "nb_NO.UTF-8")

	if got := readLoad(); got <= 0 {
		t.Errorf("load = %v, want the load of this Mac", got)
	}
}

func TestFirstNumber(t *testing.T) {
	for in, want := range map[string]float64{"2.10 1.95 1.80 3/512 4711\n": 2.1, " 45.25 25.63 24.32 ": 45.25, "": 0, "\n": 0, "x": 0} {
		if got := firstNumber(in); got != want {
			t.Errorf("firstNumber(%q) = %v, want %v", in, got, want)
		}
	}
}
