package phone

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/harness"
	"github.com/haplydev/hagos/internal/mux"
)

// setLookWait changes how long a call waits for a new look: short for one
// that must not wait, long for one that must get it, also on a busy machine.
func setLookWait(t *testing.T, d time.Duration) {
	t.Helper()
	was := lookWait
	lookWait = d
	t.Cleanup(func() { lookWait = was })
}

func ask[T any](t *testing.T, wait func(context.Context) (T, bool, error)) (T, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	v, old, err := wait(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return v, old
}

func TestLooksShareOneSlowLook(t *testing.T) {
	setLookWait(t, 20*time.Millisecond)
	var l looks[int]
	var calls atomic.Int32
	open := make(chan struct{})
	fetch := func() int {
		n := int(calls.Add(1))
		if n > 1 {
			<-open
		}
		return n
	}

	if v, old := ask(t, l.start(0, fetch)); v != 1 || old {
		t.Fatalf("first look: %d, old %v", v, old)
	}

	// The second look hangs: all who ask get the last answer, and start no
	// more looks.
	for range 3 {
		if v, old := ask(t, l.start(0, fetch)); v != 1 || !old {
			t.Errorf("while a look is slow: %d, old %v; want the last one, 1", v, old)
		}
	}
	if n := calls.Load(); n != 2 {
		t.Errorf("%d looks, want 2", n)
	}

	// It gets done after they gave up: the next one gets it.
	setLookWait(t, 5*time.Second)
	wait := l.start(0, fetch)
	close(open)
	if v, old := ask(t, wait); v != 2 || old {
		t.Errorf("after the slow look: %d, old %v; want 2", v, old)
	}
}

func TestLooksWaitWhenTheLastIsTooOld(t *testing.T) {
	setLookWait(t, 20*time.Millisecond)
	var l looks[int]
	ask(t, l.start(0, func() int { return 1 }))
	l.mu.Lock()
	l.last.ended = time.Now().Add(-2 * lookKeep)
	l.mu.Unlock()

	slow := func() int {
		time.Sleep(100 * time.Millisecond)
		return 2
	}
	if v, old := ask(t, l.start(0, slow)); v != 2 || old {
		t.Errorf("got %d, old %v; want to wait for 2", v, old)
	}
}

// Without a pause a busy machine would look at the agents all the time.
func TestLooksRestAfterASlowOne(t *testing.T) {
	setLookWait(t, 50*time.Millisecond)
	var l looks[int]
	var calls atomic.Int32
	slow := func() int {
		time.Sleep(time.Second)
		return int(calls.Add(1))
	}
	ask(t, l.start(0, slow))

	if v, old := ask(t, l.start(0, slow)); v != 1 || !old {
		t.Errorf("right after a slow look: %d, old %v; want 1, as old", v, old)
	}
	if v, old := ask(t, l.start(time.Hour, slow)); v != 1 || old {
		t.Errorf("for who takes an hour old: %d, old %v; want 1, and not old", v, old)
	}
	l.mu.Lock()
	rests := l.run == nil
	l.mu.Unlock()
	if !rests {
		t.Error("started a new look right after a slow one")
	}

	// What you change shows at once all the same.
	l.changed()
	setLookWait(t, 5*time.Second)
	if v, _ := ask(t, l.start(0, slow)); v != 2 {
		t.Errorf("after a change: %d, want 2", v)
	}
}

// The caller did other things first, and both the look and lookWait are done.
func TestLooksPreferTheNewOne(t *testing.T) {
	setLookWait(t, time.Millisecond)
	var l looks[int]
	n := 0
	next := func() int { n++; return n }
	ask(t, l.start(0, next))

	for range 30 {
		wait := l.start(0, next)
		time.Sleep(5 * time.Millisecond)
		if v, old := ask(t, wait); old {
			t.Fatalf("got the last look (%d) when the new one was done", v)
		}
	}
}

func TestLooksChanged(t *testing.T) {
	var l looks[int]
	ask(t, l.start(time.Hour, func() int { return 1 }))
	if v, _ := ask(t, l.start(time.Hour, func() int { return 2 })); v != 1 {
		t.Errorf("looked again before the ttl: %d", v)
	}

	// A look that began before a change does not count after it, also when it
	// ends last.
	l.changed()
	open := make(chan struct{})
	before := l.start(time.Hour, func() int { <-open; return 3 })
	l.changed()
	if v, old := ask(t, l.start(time.Hour, func() int { return 4 })); v != 4 || old {
		t.Errorf("after a change: %d, old %v; want 4", v, old)
	}
	close(open)
	ask(t, before)
	if v, _ := ask(t, l.start(time.Hour, func() int { return 5 })); v != 4 {
		t.Errorf("the look from before the change came back: %d", v)
	}
}

// Who got a look must not get an older one after it: then an agent that was
// there is gone, and the app says that it has stopped.
func TestLooksNeverGoBack(t *testing.T) {
	setLookWait(t, 5*time.Second)
	var l looks[int]
	ask(t, l.start(0, func() int { return 1 }))

	open := make(chan struct{})
	before := l.start(0, func() int { <-open; return 2 })
	l.changed()
	close(open)
	if v, _ := ask(t, before); v != 2 {
		t.Fatalf("who waits for a look got %d, want 2", v)
	}

	setLookWait(t, 20*time.Millisecond)
	hang := make(chan struct{})
	defer close(hang)
	if v, old := ask(t, l.start(time.Hour, func() int { <-hang; return 3 })); v != 2 || !old {
		t.Errorf("while the look after the change is slow: %d, old %v; want 2, as old", v, old)
	}
}

func TestLooksSurviveAPanicAndAHang(t *testing.T) {
	var l looks[int]
	boom := func() int { panic("bad log") }

	if _, _, err := l.start(0, boom)(t.Context()); !errors.Is(err, errLook) {
		t.Fatalf("a first look that fails: %v", err)
	}
	if v, _ := ask(t, l.start(0, func() int { return 1 })); v != 1 {
		t.Fatalf("after a failed look: %d", v)
	}
	if v, old := ask(t, l.start(0, boom)); v != 1 || !old {
		t.Errorf("a later look that fails: %d, old %v; want the last one", v, old)
	}

	// One that hangs is given up after lookStuck, not waited for.
	hang := make(chan struct{})
	defer close(hang)
	l.start(0, func() int { <-hang; return 2 })
	l.mu.Lock()
	l.run.began = time.Now().Add(-2 * lookStuck)
	l.mu.Unlock()
	if v, old := ask(t, l.start(0, func() int { return 3 })); v != 3 || old {
		t.Errorf("after a hang: %d, old %v; want 3", v, old)
	}

	// Who asked went away.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var first looks[int]
	if _, _, err := first.start(0, func() int { <-hang; return 1 })(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("a request that is gone: %v", err)
	}
}

// The models of a harness are asked with a command that can hang: agy models
// did, for 10 seconds every 10 minutes, and the page gave up on the state.
func TestStateDoesNotWaitForModels(t *testing.T) {
	setLookWait(t, 200*time.Millisecond)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	if err := os.WriteFile(filepath.Join(bin, "agy"), nil, 0o755); err != nil {
		t.Fatal(err)
	}

	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	rm := New(Deps{Cfg: config.Config{Harness: "claude-code"}})
	rm.askModels = func(kind string) (harness.AgentChoices, bool) {
		if kind == "agy" {
			<-hang
		}
		return harness.AgentChoices{Models: []string{kind + "/model"}}, true
	}
	h := rm.Mux()

	rec := httptest.NewRecorder()
	began := time.Now()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/state", nil))
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("the state waited %v for agy models", took)
	}

	var s struct {
		Old     bool
		Kinds   []string
		Choices map[string]harness.AgentChoices
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
		t.Fatalf("%v: %s", err, rec.Body)
	}
	agy, claude := s.Choices["antigravity"], s.Choices["claude-code"]
	if !s.Old || !slices.Contains(s.Kinds, "antigravity") || len(agy.Models) != 0 || len(agy.Efforts) == 0 {
		t.Errorf("before agy answers: old %v, kinds %v, choices %+v; want its efforts, as old", s.Old, s.Kinds, agy)
	}
	if len(claude.Models) == 0 {
		t.Error("claude-code lost its models too")
	}
}

func TestLooksSoon(t *testing.T) {
	var l looks[int]
	if v, ok := l.soon(t.Context(), time.Hour, func() int { return 1 }); v != 1 || !ok {
		t.Fatalf("the first answer: %d, %v", v, ok)
	}

	// However old the last one is, it comes at once, and a new look runs.
	l.mu.Lock()
	l.last.ended = time.Now().Add(-24 * time.Hour)
	l.mu.Unlock()
	open := make(chan struct{})
	if v, ok := l.soon(t.Context(), time.Hour, func() int { <-open; return 2 }); v != 1 || !ok {
		t.Errorf("an old answer: %d, %v; want 1 at once", v, ok)
	}
	wait := l.start(time.Hour, func() int { return 3 })
	close(open)
	if v, _ := ask(t, wait); v != 2 {
		t.Errorf("after the look: %d, want 2", v)
	}
}

func TestLooksSoonWaitsOnceForAHang(t *testing.T) {
	setLookWait(t, 300*time.Millisecond)
	hang := make(chan struct{})
	defer close(hang)
	var l looks[int]

	began := time.Now()
	for range 10 {
		if v, ok := l.soon(t.Context(), 0, func() int { <-hang; return 1 }); ok {
			t.Fatalf("got %d before there was an answer", v)
		}
	}
	if took := time.Since(began); took < lookWait || took > 5*lookWait {
		t.Errorf("10 calls waited %v, want about %v in all", took, lookWait)
	}
}

func TestInParallel(t *testing.T) {
	var now, most atomic.Int32
	got := make([]int, 20)
	InParallel(len(got), 3, func(i int) {
		most.Store(max(most.Load(), now.Add(1)))
		time.Sleep(time.Millisecond)
		got[i] = i + 1
		now.Add(-1)
	})
	if slices.Contains(got, 0) || most.Load() > 3 {
		t.Errorf("got %v, %d at once", got, most.Load())
	}

	defer func() {
		if r := recover(); r != "one row" {
			t.Errorf("the panic did not reach the caller: %v", r)
		}
	}()
	InParallel(5, 2, func(i int) {
		if i == 1 {
			panic("one row")
		}
	})
}

// slowMux is a herdr that answers when the test lets it.
type slowMux struct {
	agentsMux
	slow *atomic.Bool
	open chan struct{}
}

func (m slowMux) Workspaces() ([]mux.Workspace, error) { return nil, nil }

func (m slowMux) Agents() ([]mux.Agent, error) {
	if m.slow.Load() {
		<-m.open
	}
	return m.agents, nil
}

// On a busy machine the phone gets the last agents, marked as old, and not
// nothing.
func TestStateWhenBusy(t *testing.T) {
	setLookWait(t, 5*time.Second)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir()) // no installed harnesses to ask
	m := slowMux{agentsMux{agents: []mux.Agent{
		{PaneID: "w1:p1", Kind: "codex", Cwd: t.TempDir()},
		{PaneID: "w1:p2", Kind: "codex", Cwd: t.TempDir()},
	}}, &atomic.Bool{}, make(chan struct{})}
	h := New(Deps{Mux: m}).Mux()

	state := func() (panes []string, old bool) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/state", nil))
		var s struct {
			Old    bool
			Agents []Agent
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil || rec.Code != 200 {
			t.Fatalf("%d %s: %v", rec.Code, rec.Body, err)
		}
		for _, a := range s.Agents {
			panes = append(panes, a.Pane)
		}
		return panes, s.Old
	}
	want := []string{"w1:p1", "w1:p2"}
	if panes, old := state(); !slices.Equal(panes, want) || old {
		t.Fatalf("first: %v, old %v", panes, old)
	}

	m.slow.Store(true)
	setLookWait(t, 20*time.Millisecond)
	if panes, old := state(); !slices.Equal(panes, want) || !old {
		t.Errorf("busy: %v, old %v; want the last ones, as old", panes, old)
	}

	close(m.open)
	setLookWait(t, 5*time.Second)
	if panes, old := state(); !slices.Equal(panes, want) || old {
		t.Errorf("after: %v, old %v", panes, old)
	}
}

// The pause after a slow look must not hide an agent you just started.
func TestStartedAgentShowsInThePause(t *testing.T) {
	bin, err := exec.LookPath("true")
	if err != nil {
		t.Fatal(err)
	}
	setLookWait(t, 5*time.Second)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir()) // no installed harnesses to ask

	rm := New(Deps{Mux: slowMux{agentsMux{agents: []mux.Agent{
		{PaneID: "w1:p1", Kind: "codex", Cwd: t.TempDir()},
	}}, &atomic.Bool{}, nil}})
	rm.hagosCmd = func([]string) *exec.Cmd { return exec.CommandContext(t.Context(), bin) }
	now := time.Now()
	rm.agentList.last = &look[agentsReply]{began: now.Add(-time.Minute), ended: now, val: agentsReply{agents: []Agent{}}}
	state := func() string {
		rec := httptest.NewRecorder()
		rm.Mux().ServeHTTP(rec, httptest.NewRequest("GET", "/api/state", nil))
		return rec.Body.String()
	}

	// No agents is an empty list, also for programs that read the state.
	if s := state(); !strings.Contains(s, `"agents":[]`) || !strings.Contains(s, `"old":true`) {
		t.Errorf("in the pause: %s", s)
	}

	rm.run(&Job{ID: "j"}, nil)
	if s := state(); !strings.Contains(s, `"pane":"w1:p1"`) || !strings.Contains(s, `"old":false`) {
		t.Errorf("after the start: %s", s)
	}
}
