package phone

import (
	"sync/atomic"
	"testing"
	"time"
)

func TestKeptSurvivesPanics(t *testing.T) {
	var c kept[int]
	var calls atomic.Int32
	boom := func() int { calls.Add(1); panic("bad log") }

	// The first fetch panics: the caller gets the panic, and the next call
	// fetches again instead of waiting for ever.
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the first fetch's panic did not reach the caller")
			}
		}()
		c.get(time.Minute, boom)
	}()
	done := make(chan int)
	go func() { done <- c.get(time.Minute, func() int { return 7 }) }()
	select {
	case v := <-done:
		if v != 7 {
			t.Errorf("got %d, want 7", v)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the call after a panic waits for ever")
	}

	// A background refresh panics: the old answer stays and a later call
	// can refresh again.
	c.mu.Lock()
	c.at = time.Now().Add(-time.Hour)
	c.mu.Unlock()
	calls.Store(0)
	if v := c.get(time.Minute, boom); v != 7 {
		t.Errorf("got %d while refreshing, want the old 7", v)
	}
	for i := 0; i < 200; i++ {
		c.mu.Lock()
		busy := c.busy
		c.mu.Unlock()
		if !busy && calls.Load() == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	c.mu.Lock()
	busy := c.busy
	c.mu.Unlock()
	if busy {
		t.Fatal("busy stays set after a panic in the background")
	}
	// It waits for the ttl before it tries again, not on each call.
	c.get(time.Minute, boom)
	time.Sleep(20 * time.Millisecond)
	if n := calls.Load(); n != 1 {
		t.Errorf("fetched %d times right after a failed refresh, want 1", n)
	}
	c.mu.Lock()
	c.at = time.Now().Add(-time.Hour)
	c.mu.Unlock()
	c.get(time.Minute, func() int { return 8 })
	for i := 0; i < 200; i++ {
		if v := c.get(time.Hour, func() int { return 9 }); v == 8 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Error("no new answer after a failed refresh")
}
