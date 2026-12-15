package main

import (
	"context"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/mux"
)

// The watch service runs each of its parts on its own goroutine, so one
// that is slow, hangs or panics does not hold up the others: notifications,
// the screens in the phone app and the local names go on.

// background is every goroutine the watch service starts with goSafe. A
// stop waits for them (shutdownWait at most).
var background workGroup

// shutdownWait is how long a stop waits for work that runs: gc that
// removes a worktree, a queue start. launchd kills after 20s.
const shutdownWait = 10 * time.Second

// goSafe runs fn on its own goroutine. A panic in fn is logged with its
// stack and does not stop the watch service.
func goSafe(name string, fn func()) {
	background.Go(func() { runSafe(name, fn) })
}

// runSafe runs fn, and logs a panic in it instead of passing it on.
func runSafe(name string, fn func()) {
	defer func() {
		if v := recover(); v != nil {
			logf("%s: panic: %v (it runs again next time)\n%s", name, v, debug.Stack())
		}
	}()
	fn()
}

// every runs fn every interval until ctx is done, the first time one
// interval from now. A run that takes longer than interval delays the next
// one: two never run at once, and the other parts do not wait for it.
func every(ctx context.Context, name string, interval time.Duration, fn func()) {
	everyOr(ctx, name, interval, nil, nil, fn)
}

// everyOr is every that also runs onWake each time something is sent on
// wake, in between the runs of fn and never at the same time.
func everyOr(ctx context.Context, name string, interval time.Duration, wake <-chan struct{}, onWake, fn func()) {
	goSafe(name, func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-wake:
				runSafe(name, onWake)
			case <-t.C:
				runSafe(name, fn)
			}
		}
	})
}

// workGroup counts goroutines, and can be waited for with a time limit.
// Unlike a sync.WaitGroup, a wait that gave up may be followed by more Go.
type workGroup struct {
	mu   sync.Mutex
	n    int
	idle chan struct{} // closed when n gets to 0
}

// Go runs fn on its own goroutine.
func (g *workGroup) Go(fn func()) {
	g.mu.Lock()
	g.n++
	g.mu.Unlock()
	go func() {
		defer g.done()
		fn()
	}()
}

func (g *workGroup) done() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.n--; g.n == 0 && g.idle != nil {
		close(g.idle)
		g.idle = nil
	}
}

// wait waits until no goroutine runs, d at most. It says if none runs.
func (g *workGroup) wait(d time.Duration) bool {
	g.mu.Lock()
	if g.n == 0 {
		g.mu.Unlock()
		return true
	}
	if g.idle == nil {
		g.idle = make(chan struct{})
	}
	idle := g.idle
	g.mu.Unlock()
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-idle:
		return true
	case <-t.C:
		return false
	}
}

// watchLook is what the watch loop saw last, for the parts that run beside
// it. They read it and never change it: the loop makes a new one each time.
type watchLook struct {
	wss        []mux.Workspace
	agents     []mux.Agent
	tabs       []mux.Tab
	reviewTabs map[string]bool
	since      map[string]time.Time // when each agent's status last changed, by pane|kind
	at         time.Time
}

// lookStale is when a look is too old to act on: herdr does not answer, or
// the watch loop hangs. The parts that start reviews, send PR comments or
// start loops wait for a new one, as they did not run without herdr before.
const lookStale = time.Minute

// lookRetry is how long the watch service asks herdr one thing at a time
// after herdr api snapshot did not work, before it tries that again.
const lookRetry = 10 * time.Minute

// muxLooker reads what the mux has open, in one call where it can.
type muxLooker struct {
	h        mux.Mux
	eachFrom time.Time // the one call failed while the others worked
	warned   bool
	quiet    bool // do not log (node events: stdout is for the hub)
}

// look reads the agents, the workspaces and the tabs of each worktree that
// has an agent: what the watch loop and the parts beside it need.
func (ml *muxLooker) look() (mux.Look, error) {
	if l, ok := ml.h.(mux.Looker); ok && time.Since(ml.eachFrom) >= lookRetry {
		look, err := l.Look()
		if err == nil {
			look.Tabs = slices.DeleteFunc(look.Tabs, notIn(worktreesWithAgent(look.Workspaces, look.Agents)))
			return look, nil
		}
		// herdr down fails both ways; a herdr without the snapshot
		// answers the old calls.
		agents, err2 := ml.h.Agents()
		if err2 != nil {
			return mux.Look{}, err2
		}
		ml.eachFrom = time.Now()
		if !ml.warned && !ml.quiet {
			ml.warned = true
			logf("%v: asking herdr one thing at a time (a newer herdr does it in one call)", err)
		}
		return ml.lookEach(agents)
	}
	agents, err := ml.h.Agents()
	if err != nil {
		return mux.Look{}, err
	}
	return ml.lookEach(agents)
}

// lookEach reads the workspaces, and the tabs of the worktrees with an
// agent, one call each.
func (ml *muxLooker) lookEach(agents []mux.Agent) (mux.Look, error) {
	wss, err := ml.h.Workspaces()
	if err != nil {
		return mux.Look{}, err
	}
	return mux.Look{Agents: agents, Workspaces: wss, Tabs: worktreeTabs(ml.h, wss, agents)}, nil
}

// worktreesWithAgent are the ids of the worktree workspaces (not a main
// checkout) that have an agent: the ones whose tabs the watch service reads.
func worktreesWithAgent(wss []mux.Workspace, agents []mux.Agent) map[string]bool {
	hasAgent := map[string]bool{}
	for _, ag := range agents {
		hasAgent[ag.WorkspaceID] = true
	}
	ids := map[string]bool{}
	for _, w := range wss {
		if w.Worktree != nil && w.Worktree.IsLinked && hasAgent[w.WorkspaceID] {
			ids[w.WorkspaceID] = true
		}
	}
	return ids
}

// notIn tells if a tab is outside the workspaces in ids.
func notIn(ids map[string]bool) func(mux.Tab) bool {
	return func(tab mux.Tab) bool { return !ids[tab.WorkspaceID] }
}

// worktreeTabs reads the tabs of each worktree workspace that has an agent.
func worktreeTabs(h mux.Mux, wss []mux.Workspace, agents []mux.Agent) []mux.Tab {
	ids := worktreesWithAgent(wss, agents)
	var all []mux.Tab
	for _, w := range wss {
		if !ids[w.WorkspaceID] {
			continue
		}
		tabs, _ := h.Tabs(w.WorkspaceID)
		for _, tab := range tabs {
			if tab.WorkspaceID == "" {
				tab.WorkspaceID = w.WorkspaceID
			}
			all = append(all, tab)
		}
	}
	return all
}

// finishedReview is a reviewer that finished its turn.
type finishedReview struct {
	w     mux.Workspace
	label string
	pane  string
}

// reviewQueue hands finished reviews from the watch loop to the reviews
// part, which also runs auto review: one at a time, so a finished review is
// never handled twice. It never makes the watch loop wait.
type reviewQueue struct {
	mu    sync.Mutex
	items []finishedReview
	wake  chan struct{}
}

func newReviewQueue() *reviewQueue {
	return &reviewQueue{wake: make(chan struct{}, 1)}
}

func (q *reviewQueue) add(w mux.Workspace, label, pane string) {
	q.mu.Lock()
	q.items = append(q.items, finishedReview{w, label, pane})
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default: // already woken
	}
}

func (q *reviewQueue) take() []finishedReview {
	q.mu.Lock()
	defer q.mu.Unlock()
	items := q.items
	q.items = nil
	return items
}
