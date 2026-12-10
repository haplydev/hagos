package fleet

import (
	"testing"
	"time"
)

// newRoutesWatch is a Watch that has synced, in a new state folder.
func newRoutesWatch(t *testing.T) *Watch {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	fw := NewWatch()
	fw.synced = true
	return fw
}

func TestRoutesOwnership(t *testing.T) {
	fw := newRoutesWatch(t)
	route := RemoteRoute{Host: "eng-1.app.local", Name: "eng-1", Repo: "app", Port: 3001}
	news := func(name string, online bool, routes ...RemoteRoute) {
		fw.mu.Lock()
		defer fw.mu.Unlock()
		st := &MachineState{Machine: Machine{Name: name}, Online: online}
		if routes != nil {
			st.Event, st.At = NodeEvent{Routes: routes}, time.Now()
		}
		fw.state[name] = st
	}
	servedBy := func(host string) string {
		rt, ok := fw.Routes(443)[host]
		if !ok {
			return ""
		}
		return rt.Machine
	}

	// vm-b has the name first; vm-a comes later and does not take it, even
	// though it comes first in name order.
	news("vm-b", true, route)
	if got := servedBy("eng-1.app.local"); got != "vm-b" {
		t.Fatalf("served by %q, want vm-b", got)
	}
	news("vm-a", true, route)
	for range 5 {
		if got := servedBy("eng-1.app.local"); got != "vm-b" {
			t.Fatalf("after vm-a came: served by %q, want vm-b", got)
		}
	}

	// vm-b reconnects: no news yet, offline. The name stays vm-b's, and
	// nobody serves it meanwhile.
	news("vm-b", false)
	if got := servedBy("eng-1.app.local"); got != "" {
		t.Errorf("while vm-b reconnects: served by %q", got)
	}
	news("vm-b", true, route)
	if got := servedBy("eng-1.app.local"); got != "vm-b" {
		t.Errorf("after vm-b reconnected: served by %q", got)
	}

	// vm-b's news lacks the name for a moment (its worktree is made
	// again): vm-a does not get it, and vm-b has it back after.
	eng2 := RemoteRoute{Host: "eng-2.app.local", Name: "eng-2", Repo: "app", Port: 3002}
	news("vm-b", true, eng2)
	if got := servedBy("eng-1.app.local"); got != "" {
		t.Errorf("while vm-b lacks it: served by %q", got)
	}
	news("vm-b", true, route, eng2)
	if got := servedBy("eng-1.app.local"); got != "vm-b" {
		t.Errorf("after vm-b had it again: served by %q, want vm-b", got)
	}

	// vm-b's news has lacked the name for ownerGrace: now vm-a may have it.
	news("vm-b", true, eng2)
	servedBy("eng-1.app.local")
	fw.routesMu.Lock()
	fw.missing["eng-1.app.local"] = time.Now().Add(-ownerGrace)
	fw.routesMu.Unlock()
	if got := servedBy("eng-1.app.local"); got != "vm-a" {
		t.Errorf("after vm-b dropped it: served by %q, want vm-a", got)
	}

	// A member that leaves the fleet leaves its names.
	news("vm-c", true, RemoteRoute{Host: "eng-3.app.local", Name: "eng-3", Repo: "app", Port: 3003})
	if got := servedBy("eng-3.app.local"); got != "vm-c" {
		t.Fatalf("eng-3 served by %q", got)
	}
	fw.mu.Lock()
	delete(fw.state, "vm-c")
	fw.mu.Unlock()
	news("vm-b", true, RemoteRoute{Host: "eng-3.app.local", Name: "eng-3", Repo: "app", Port: 3003})
	if got := servedBy("eng-3.app.local"); got != "vm-b" {
		t.Errorf("after vm-c left: eng-3 served by %q, want vm-b", got)
	}
}

func TestRoutesNewAtOnceInNameOrder(t *testing.T) {
	route := RemoteRoute{Host: "eng-1.app.local", Name: "eng-1", Repo: "app", Port: 3001}
	for range 10 {
		fw := newRoutesWatch(t)
		for _, name := range []string{"vm-z", "vm-m", "vm-a"} {
			fw.state[name] = &MachineState{Machine: Machine{Name: name}, Online: true, At: time.Now(), Event: NodeEvent{Routes: []RemoteRoute{route}}}
		}
		if got := fw.Routes(443)["eng-1.app.local"].Machine; got != "vm-a" {
			t.Fatalf("served by %q, want vm-a", got)
		}
	}
}

func TestRoutesRefuseOtherNames(t *testing.T) {
	fw := newRoutesWatch(t)
	fw.state["vm-a"] = &MachineState{Machine: Machine{Name: "vm-a"}, Online: true, At: time.Now(), Event: NodeEvent{Routes: []RemoteRoute{
		{Host: "main.app.local", Name: "eng-1", Repo: "app", Port: 3001},    // not its worktree's name
		{Host: "eng-2.other.local", Name: "eng-2", Repo: "app", Port: 3002}, // another repo's name
		{Host: "eng-3.app.local", Name: "eng-3", Repo: "app", Port: 0},      // no port
		{Host: "eng-4.app.local", Name: "eng-4", Repo: "app", Port: 3004},
	}}}
	routes := fw.Routes(443)
	for _, host := range []string{"main.app.local", "eng-2.other.local", "eng-3.app.local"} {
		if _, ok := routes[host]; ok {
			t.Errorf("served %s", host)
		}
	}
	if routes["eng-4.app.local"].Machine != "vm-a" {
		t.Errorf("routes = %v", routes)
	}
}

// The watch service starts again: the name stays with the member that had
// it, also when another member answers first, and before Sync knows the
// machines.
func TestRoutesOwnersSurviveRestart(t *testing.T) {
	route := RemoteRoute{Host: "eng-1.app.local", Name: "eng-1", Repo: "app", Port: 3001}
	online := func(fw *Watch, name string) {
		fw.state[name] = &MachineState{Machine: Machine{Name: name}, Online: true, At: time.Now(), Event: NodeEvent{Routes: []RemoteRoute{route}}}
	}
	fw := newRoutesWatch(t)
	online(fw, "vm-b")
	if got := fw.Routes(443)["eng-1.app.local"].Machine; got != "vm-b" {
		t.Fatalf("served by %q, want vm-b", got)
	}

	// Started again; vm-a answers first, vm-b is not back yet.
	fw = NewWatch()
	online(fw, "vm-a")
	if got := fw.Routes(443)["eng-1.app.local"].Machine; got != "" {
		t.Fatalf("before sync: served by %q, want nobody", got)
	}
	fw.synced = true
	fw.state["vm-b"] = &MachineState{Machine: Machine{Name: "vm-b"}}
	if got := fw.Routes(443)["eng-1.app.local"].Machine; got != "" {
		t.Errorf("vm-b offline: served by %q, want nobody", got)
	}
	online(fw, "vm-b")
	if got := fw.Routes(443)["eng-1.app.local"].Machine; got != "vm-b" {
		t.Errorf("vm-b back: served by %q, want vm-b", got)
	}
}
