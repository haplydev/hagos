package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"
)

// state is the loops the plugin paused, so it resumes only those, and the
// worktrees it sent a cost notification for, so each gets one.
type state struct {
	Paused map[string]time.Time `json:"paused"` // loop key: when it paused it
	// Spared is the loops you resumed while the plugin held them. It
	// leaves them alone until the limits are under pause_at again.
	Spared []string `json:"spared,omitempty"`
	// Pending is the loops it saved as paused but has not heard back
	// about from agentctl loop pause. One that runs after a crash is
	// paused again, not taken as one you resumed.
	Pending []string `json:"pending,omitempty"`
	// Notified is the worktrees that cost more than max_worktree_usd and
	// got a notification (repo/worktree@machine: when). destroyed drops one;
	// one older than goneAfter is dropped too, as destroyed may never come
	// (a machine no longer followed, an event core gave up on).
	Notified map[string]time.Time `json:"notified,omitempty"`
}

// goneAfter is how long a loop it paused may be missing from loop list
// before it forgets it. A config that cannot be read for a while must not
// leave a loop paused for good. It is also how long it remembers a
// worktree that got a cost notification.
const goneAfter = 30 * 24 * time.Hour

func stateDir() string {
	if d := os.Getenv("AGENTCTL_PLUGIN_STATE"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "agentctl", "plugins", "budget")
}

func stateFile() string { return filepath.Join(stateDir(), "state.json") }

// loadState reads the state. One it cannot read is an error, not a fresh
// start: that would leave the loops it paused paused.
func loadState() (*state, error) {
	st := &state{}
	data, err := os.ReadFile(stateFile())
	switch {
	case os.IsNotExist(err):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(data, st); err != nil {
			return nil, fmt.Errorf("%s: %w (fix it, or resume the loops it paused with agentctl loop resume and remove it)", stateFile(), err)
		}
	}
	if st.Paused == nil {
		st.Paused = map[string]time.Time{}
	}
	if st.Notified == nil {
		st.Notified = map[string]time.Time{}
	}
	return st, nil
}

// save writes the state through a temp file, so a crash leaves the old one.
func (st *state) save() error {
	if err := os.MkdirAll(stateDir(), 0o700); err != nil {
		return err
	}
	data, _ := json.Marshal(st)
	tmp := stateFile() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, stateFile())
}

func (st *state) spared(key string) bool  { return slices.Contains(st.Spared, key) }
func (st *state) pending(key string) bool { return slices.Contains(st.Pending, key) }

// forget drops key from the loops it paused.
func (st *state) forget(key string) {
	delete(st.Paused, key)
	st.Pending = slices.DeleteFunc(st.Pending, func(k string) bool { return k == key })
}

// notifiedAt says if key got a cost notification less than goneAfter ago.
func (st *state) notifiedAt(key string, now time.Time) bool {
	at, ok := st.Notified[key]
	return ok && now.Sub(at) <= goneAfter
}

// pruneNotified drops the worktrees that got a cost notification more than
// goneAfter ago, and says if it dropped any.
func (st *state) pruneNotified(now time.Time) bool {
	n := len(st.Notified)
	for key := range st.Notified {
		if !st.notifiedAt(key, now) {
			delete(st.Notified, key)
		}
	}
	return len(st.Notified) != n
}

// lock keeps the watch and agentctl plugin budget resume from writing the
// state at once.
func lock() (unlock func(), err error) {
	if err := os.MkdirAll(stateDir(), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(stateDir(), "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
