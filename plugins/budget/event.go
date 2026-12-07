package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
)

// event is what agentctl's event hook sends on stdin (the fields we use).
type event struct {
	Type     string  `json:"type"`
	Machine  string  `json:"machine"`
	Repo     string  `json:"repo"`
	Worktree string  `json:"worktree"`
	CostUSD  float64 `json:"cost_usd"` // done, blocked: what the worktree's sessions cost so far
}

// key is the worktree the event is about: names are only unique per
// machine and repo.
func (ev event) key() string {
	k := ev.Repo + "/" + ev.Worktree
	if ev.Machine != "" {
		k += "@" + ev.Machine
	}
	return k
}

// hookBudget is what we take of the 30 seconds the watch gives the event
// hook. A variable for tests.
var hookBudget = 25 * time.Second

// handleEvent sends a notification the first time a worktree costs more
// than max_worktree_usd, and forgets the worktree when it is destroyed. An
// error makes agentctl send the event again later: a notification that
// failed is tried again. It is saved as sent after it went, so a state it
// cannot save then gives a second one, not none.
func handleEvent(ctx context.Context, w *world, cfg config, r io.Reader, log io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, hookBudget)
	defer cancel()
	var ev event
	if err := json.NewDecoder(r).Decode(&ev); err != nil {
		return fmt.Errorf("reading the event: %w", err)
	}
	if ev.Worktree == "" {
		return nil
	}
	switch ev.Type {
	case "destroyed":
		return forgetWorktree(ev.key())
	case "done", "blocked":
		if cfg.MaxWorktreeUSD <= 0 || ev.CostUSD <= cfg.MaxWorktreeUSD {
			return nil
		}
	default:
		return nil
	}
	// Events come one at a time per plugin, so no other hook sends the same
	// notification while this one does. The lock is only for the watch,
	// which writes the same state; it is not held while agentctl notify
	// waits for the phone.
	key := ev.key()
	st, err := lockedState(nil)
	if err != nil {
		return err
	}
	if st.notifiedAt(key, time.Now()) {
		return nil
	}
	title := fmt.Sprintf("%s cost %s", ev.Worktree, usd(ev.CostUSD))
	body := fmt.Sprintf("More than max_worktree_usd (%s) in %s.", usd(cfg.MaxWorktreeUSD), ev.Repo)
	if ev.Machine != "" {
		body += " On " + ev.Machine + "."
	}
	if err := w.notify(ctx, title, body); err != nil {
		return err
	}
	_, err = lockedState(func(st *state) bool {
		st.Notified[key] = time.Now()
		return true
	})
	if err != nil {
		return err
	}
	fmt.Fprintf(log, "%s: costs %s, more than %s; sent a notification\n", key, usd(ev.CostUSD), usd(cfg.MaxWorktreeUSD))
	return nil
}

// forgetWorktree drops key from the worktrees that got a notification, so
// new work with the same name gets one too.
func forgetWorktree(key string) error {
	_, err := lockedState(func(st *state) bool {
		if _, ok := st.Notified[key]; !ok {
			return false
		}
		delete(st.Notified, key)
		return true
	})
	return err
}

// lockedState loads the state under the lock, and saves it when change
// says it changed it.
func lockedState(change func(*state) bool) (*state, error) {
	unlock, err := lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	st, err := loadState()
	if err != nil {
		return nil, err
	}
	if change != nil && change(st) {
		return st, st.save()
	}
	return st, nil
}

// usd writes an amount like agentctl does: $30, $31.20.
func usd(v float64) string {
	s := fmt.Sprintf("$%.2f", v)
	return strings.TrimSuffix(s, ".00")
}
