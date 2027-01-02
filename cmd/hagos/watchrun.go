package main

import (
	"context"
	"runtime/debug"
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
