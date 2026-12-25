package phone

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
)

const (
	// lookKeep is how old the last answer of a look may be, to be given
	// while a new one takes long.
	lookKeep = time.Minute
	// lookStuck is when a look counts as hung (git on a dead disk, say):
	// the next call starts another, so one hang does not stop the app.
	lookStuck = 30 * time.Second
)

// lookWait is how long a call waits for a new look before it gets the last
// answer; tests change it.
var lookWait = 2 * time.Second

var errLook = errors.New("this look failed: hagos logs says why")

// looks is for what the phone wants fresh on each poll but is slow to work
// out on a busy machine, like the agents. All who ask while a look runs
// share it, so polls do not pile up, and a look goes on when the one who
// asked has given up: the next poll gets it. See kept for what may be old.
type looks[T any] struct {
	mu   sync.Mutex
	last *look[T] // the newest that is done; nil: none
	run  *look[T] // the one that runs now; nil: none
	due  bool     // something changed since last: it is too old, whatever its age
}

type look[T any] struct {
	began, ended time.Time
	done         chan struct{} // closed at the end
	val          T
	failed       bool // fetch panicked, so there is no val
}

// start begins a look with fetch, unless one runs or the last one is younger
// than ttl. After a look that took longer than lookWait there is a pause as
// long as the look, so a busy machine does not look all the time. start does
// not wait: the function it gives does. That one says old when it gives the
// last answer because the look took longer than lookWait, or in the pause.
func (l *looks[T]) start(ttl time.Duration, fetch func() T) func(context.Context) (v T, old bool, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	last := l.last
	if last != nil && !l.due {
		age, took := time.Since(last.ended), last.ended.Sub(last.began)
		current := age < ttl
		paused := took > lookWait && age < min(took, lookKeep)
		if current || paused {
			return func(context.Context) (T, bool, error) { return last.val, !current, nil }
		}
	}

	if l.run == nil || time.Since(l.run.began) > lookStuck {
		l.run = &look[T]{began: time.Now(), done: make(chan struct{})}
		go l.fetch(l.run, fetch)
	}
	run := l.run
	usable := last != nil && time.Since(last.ended) < lookKeep
	var late <-chan time.Time
	if usable {
		late = time.After(lookWait)
	}

	return func(ctx context.Context) (v T, old bool, err error) {
		select {
		case <-run.done:
		case <-late:
		case <-ctx.Done():
		}

		// More than one can be true by now: the new look goes first.
		select {
		case <-run.done:
			if !run.failed {
				return run.val, false, nil
			}
			err = errLook
		default:
			err = ctx.Err()
		}
		if usable {
			return last.val, true, nil
		}
		return v, false, err
	}
}

// soon gives the last answer at once, however old, and looks again beside it
// when that is older than ttl. Before the first answer it waits, until ctx is
// done or the look has taken lookWait, so not on every call when it hangs. ok
// is false when there is still none.
func (l *looks[T]) soon(ctx context.Context, ttl time.Duration, fetch func() T) (v T, ok bool) {
	wait := l.start(ttl, fetch)
	l.mu.Lock()
	last, run := l.last, l.run
	l.mu.Unlock()
	if last != nil {
		return last.val, true
	}

	if run != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, run.began.Add(lookWait))
		defer cancel()
	}
	v, _, err := wait(ctx)
	return v, err == nil
}

// fetch does one look. A panic costs this look, not the watch service.
func (l *looks[T]) fetch(run *look[T], fetch func() T) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "phone app: a look failed: %v\n", r)
			run.failed = true
		}
		run.ended = time.Now()

		// Keep it first, then let go of those who wait: their next call must
		// find it.
		defer close(run.done)
		l.mu.Lock()
		defer l.mu.Unlock()
		current := l.run == run // else something changed after it began, or it was stuck
		if current {
			l.run = nil
		}
		if run.failed || l.last != nil && run.began.Before(l.last.began) {
			return
		}

		// Keep one that is not current too, as those who wait get it: no later
		// answer may be from before it. The next call looks again.
		l.last, l.due = run, !current
	}()
	run.val = fetch()
}

// changed makes the next call look again, also when a look runs now: it may
// not have the change.
func (l *looks[T]) changed() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.run, l.due = nil, true
}

// inParallel calls fn for 0 to n-1, at most limit at a time, and waits for
// all. A panic in one goes on to the caller, after the others are done.
func inParallel(n, limit int, fn func(i int)) {
	var wg sync.WaitGroup
	var mu sync.Mutex
	var failed any
	slots := make(chan struct{}, limit)

	for i := range n {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					mu.Lock()
					failed = r
					mu.Unlock()
				}
				<-slots
			}()
			fn(i)
		})
	}
	wg.Wait()

	if failed != nil {
		panic(failed)
	}
}
