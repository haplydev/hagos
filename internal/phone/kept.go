package phone

import (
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
	// first makes calls that come before there is an answer wait for one
	// fetch, not each do their own.
	first sync.Mutex
}

func (c *kept[T]) get(ttl time.Duration, fetch func() T) T {
	c.mu.Lock()
	if !c.have {
		c.mu.Unlock()
		c.first.Lock()
		c.mu.Lock()
		if !c.have {
			c.mu.Unlock()
			v := fetch()
			c.mu.Lock()
			c.val, c.at, c.have = v, time.Now(), true
		}
		c.first.Unlock()
	} else if time.Since(c.at) > ttl && !c.busy {
		c.busy = true
		go func() {
			v := fetch()
			c.mu.Lock()
			c.val, c.at, c.busy = v, time.Now(), false
			c.mu.Unlock()
		}()
	}
	v := c.val
	c.mu.Unlock()
	return v
}
