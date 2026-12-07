package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// state is what the plugin did per start of a worktree, so it answers at
// most max times, judges each reply and each plan once, and gives at most
// one go-ahead to a plan.
type state struct {
	Worktrees map[string]*worktreeState `json:"worktrees"`
}

type worktreeState struct {
	Answers int       `json:"answers"`
	Seen    []string  `json:"seen"` // replyID of the replies the model judged
	At      time.Time `json:"at"`   // last change; old ones are dropped
	// Plans are the replyID of the plans judged: each one is judged once.
	Plans []string `json:"plans,omitempty"`
	// PlanGo is true once a plan got a go-ahead. A new plan after that is
	// for a person.
	PlanGo bool `json:"plan_go,omitempty"`
}

const (
	stateTTL  = 30 * 24 * time.Hour // a worktree this quiet is long gone
	seenKept  = 20
	stateName = "state.json"
)

func stateDir() string {
	if d := os.Getenv("AGENTCTL_PLUGIN_STATE"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "agentctl", "plugins", "autopilot")
}

func stateFile() string { return filepath.Join(stateDir(), stateName) }

// loadState reads the state. One it cannot read is an error, not a fresh
// start: that would answer worktrees past max.
func loadState() (*state, error) {
	st := &state{Worktrees: map[string]*worktreeState{}}
	data, err := os.ReadFile(stateFile())
	if os.IsNotExist(err) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, st); err != nil {
		return nil, fmt.Errorf("%s: %w (fix or remove it; without it, worktrees may get more answers than max)", stateFile(), err)
	}
	if st.Worktrees == nil {
		st.Worktrees = map[string]*worktreeState{}
	}
	return st, nil
}

// worktree is the state of the worktree with key, made when new.
func (st *state) worktree(key string) *worktreeState {
	wt := st.Worktrees[key]
	if wt == nil {
		wt = &worktreeState{}
		st.Worktrees[key] = wt
	}
	return wt
}

func (wt *worktreeState) seen(id string) bool { return slices.Contains(wt.Seen, id) }

func (wt *worktreeState) judged(plan string) bool { return slices.Contains(wt.Plans, plan) }

func (wt *worktreeState) empty() bool {
	return wt.Answers == 0 && len(wt.Seen) == 0 && len(wt.Plans) == 0 && !wt.PlanGo
}

// save writes the state through a temp file, so a crash leaves the old one.
// Empty worktrees, and ones not changed for stateTTL, are dropped.
func (st *state) save() error {
	now := time.Now()
	for k, wt := range st.Worktrees {
		if wt.empty() {
			delete(st.Worktrees, k)
			continue
		}
		if now.Sub(wt.At) > stateTTL {
			delete(st.Worktrees, k)
			continue
		}
		wt.Seen = wt.Seen[max(0, len(wt.Seen)-seenKept):]
		wt.Plans = wt.Plans[max(0, len(wt.Plans)-seenKept):]
	}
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
