package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// state is what the plugin knows between rounds.
type state struct {
	// Since is when the plugin first saw each repo (lower-case owner/name).
	// A label or an assignment from before that is old news: those issues
	// stay for you.
	Since map[string]time.Time `json:"since"`
	// Cursor is where the next search starts: issues updated at or after it.
	Cursor time.Time `json:"cursor,omitzero"`
	// Done is the issues it started or left alone for good (lower-case
	// owner/name#N, and " split" for a split), oldest first.
	Done []string `json:"done"`
	// Told is the starts it refused and sent a notification about, so it
	// says so once. They are not done: they start when the reason is gone.
	Told []string `json:"told,omitempty"`
	// Unknown is the issues that wait as GitHub does not say who wrote the
	// texts there, by the key in Done, and since when. Only those that
	// waited in the last round.
	Unknown map[string]time.Time `json:"unknown,omitempty"`
}

// doneKept is how many issues the state remembers. Hagos remembers the
// last 1000 keys too, so an issue starts once even after a restart.
const doneKept = 2000

func (st *state) done(key string) bool { return slices.Contains(st.Done, key) }

func (st *state) markDone(key string) {
	if !st.done(key) {
		st.Done = append(st.Done, key)
	}
}

func (st *state) isTold(key string) bool { return slices.Contains(st.Told, key) }

func (st *state) markTold(key string) {
	if !st.isTold(key) {
		st.Told = append(st.Told, key)
	}
}

// unknownSince is when the issue began to wait: now, when it did not yet.
func (st *state) unknownSince(key string, now time.Time) time.Time {
	if t, ok := st.Unknown[key]; ok {
		return t
	}
	return now
}

func stateFile() string { return filepath.Join(stateDir(), "state.json") }

// loadState reads the state. One it cannot read is an error, not a fresh
// start: that would forget which issues it started.
func loadState() (*state, error) {
	st := &state{Since: map[string]time.Time{}}
	data, err := os.ReadFile(stateFile())
	if os.IsNotExist(err) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, st); err != nil {
		return nil, fmt.Errorf("%s: %w (fix or remove it; without it, the plugin starts from now and forgets what it started)", stateFile(), err)
	}
	if st.Since == nil {
		st.Since = map[string]time.Time{}
	}
	return st, nil
}

// save writes the state through a temp file, so a crash leaves the old one.
func (st *state) save() error {
	st.Done = st.Done[max(0, len(st.Done)-doneKept):]
	st.Told = st.Told[max(0, len(st.Told)-doneKept):]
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
