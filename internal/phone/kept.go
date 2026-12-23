package phone

import (
	"fmt"
	"os"
	"sync"
	"time"
)

// kept keeps the last answer of something slow to ask, like the machines
// or the plan limits. The first call waits for an answer; later ones get
// what is kept, and an answer older than ttl starts a new look in the
// background.
type kept[T any] struct {
	mu   sync.Mutex
	val  T
	have bool
	at   time.Time
	busy bool
	gen  int // counts renew
	// first makes calls that come before there is an answer wait for one
	// fetch, not each do their own.
	first sync.Mutex
}

func (c *kept[T]) get(ttl time.Duration, fetch func() T) T {
	c.mu.Lock()
	if !c.have {
		c.mu.Unlock()
		c.fetchFirst(fetch)
		c.mu.Lock()
	} else if time.Since(c.at) > ttl && !c.busy {
		c.busy = true
		go c.refresh(fetch)
	}
	v := c.val
	c.mu.Unlock()
	return v
}

// fetchFirst gets the first answer. A panic in fetch goes on to the
// caller (net/http catches it for a handler), but first is unlocked, so
// the next call tries again and does not wait for ever.
func (c *kept[T]) fetchFirst(fetch func() T) {
	c.first.Lock()
	defer c.first.Unlock()
	c.mu.Lock()
	have := c.have
	c.mu.Unlock()
	if have {
		return
	}
	v := fetch()
	c.mu.Lock()
	c.val, c.at, c.have = v, time.Now(), true
	c.mu.Unlock()
}

// refresh gets a new answer in the background. A panic in fetch (a log
// it cannot read, say) costs this look, not the watch service: the old
// answer stays, and the next call after ttl tries again.
func (c *kept[T]) refresh(fetch func() T) {
	c.mu.Lock()
	gen := c.gen
	c.mu.Unlock()
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "phone app: refresh failed: %v\n", r)
			c.mu.Lock()
			c.at, c.busy = time.Now(), false // try again after ttl, not on each call
			c.mu.Unlock()
		}
	}()
	v := fetch()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.busy = false
	if gen == c.gen {
		c.val, c.at = v, time.Now()
	}
}

// renew gets a new answer now, for after a change. A look in the background
// that began before is dropped: it may not have the change.
func (c *kept[T]) renew(fetch func() T) {
	v := fetch()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.val, c.at, c.have = v, time.Now(), true
	c.gen++
}
