package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// state is the newest version of each package the plugin has seen on npm
// (a version newer than that is news), and the upgrades that wait for an
// earlier ripple agent in the same app to finish.
type state struct {
	Versions map[string]string               `json:"versions"`
	Pending  map[string]map[string]pendingUp `json:"pending,omitempty"` // app → package → upgrade
}

// pendingUp is an upgrade an app has not got yet. It keeps what npm said,
// so starting it later asks npm nothing.
type pendingUp struct {
	Version string `json:"version"`
	From    string `json:"from"` // the version seen before it
	GitHead string `json:"git_head,omitempty"`
	GitHub  string `json:"github,omitempty"`
}

func (st *state) want(app, pkg string, p pendingUp) {
	if st.Pending == nil {
		st.Pending = map[string]map[string]pendingUp{}
	}
	if st.Pending[app] == nil {
		st.Pending[app] = map[string]pendingUp{}
	}
	st.Pending[app][pkg] = p
}

func (st *state) done(app, pkg string) {
	delete(st.Pending[app], pkg)
	if len(st.Pending[app]) == 0 {
		delete(st.Pending, app)
	}
}

func stateFile() string { return filepath.Join(stateDir(), "state.json") }

// loadState reads the state. One it cannot read is an error, not a fresh
// start: that would forget which versions the apps already got.
func loadState() (*state, error) {
	st := &state{Versions: map[string]string{}}
	data, err := os.ReadFile(stateFile())
	if os.IsNotExist(err) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, st); err != nil {
		return nil, fmt.Errorf("%s: %w (fix or remove it; without it, the next round only notes the versions on npm)", stateFile(), err)
	}
	if st.Versions == nil {
		st.Versions = map[string]string{}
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
