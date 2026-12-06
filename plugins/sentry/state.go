package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// state is what the plugin keeps between rounds. Issues are keyed by
// org and Sentry's numeric ID ("my-org:4512").
type state struct {
	// Started is every issue it started work on. It never starts one
	// twice, also when it comes back after a fix.
	Started map[string]startedIssue `json:"started"`
	// Noted is the issues that were new or regressed already when it first
	// looked at their project. They are old news while they stay that
	// kind; an issue noted as new that regresses later is news.
	Noted map[string]string `json:"noted,omitempty"` // key → kind
	// Projects is the projects it has looked at once, "org/project".
	Projects map[string]time.Time `json:"projects"`
}

type startedIssue struct {
	At      time.Time `json:"at"`
	ShortID string    `json:"short_id,omitempty"`
	Repo    string    `json:"repo"`
	Kind    string    `json:"kind"`
}

func issueKey(org, id string) string { return org + ":" + id }

// startedSince is how many issues it started after t.
func (st *state) startedSince(t time.Time) int {
	n := 0
	for _, s := range st.Started {
		if s.At.After(t) {
			n++
		}
	}
	return n
}

func stateFile() string { return filepath.Join(stateDir(), "state.json") }

// loadState reads the state. One it cannot read is an error, not a fresh
// start: that would forget which issues it started, and start them again.
func loadState() (*state, error) {
	st := &state{}
	data, err := os.ReadFile(stateFile())
	switch {
	case os.IsNotExist(err):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(data, st); err != nil {
			return nil, fmt.Errorf("%s: %w (fix or remove it; without it, the next round only notes the issues that are there)", stateFile(), err)
		}
	}
	if st.Started == nil {
		st.Started = map[string]startedIssue{}
	}
	if st.Noted == nil {
		st.Noted = map[string]string{}
	}
	if st.Projects == nil {
		st.Projects = map[string]time.Time{}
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
