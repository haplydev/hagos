package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// state is the newest version of each package the plugin has seen on npm
// (a version newer than that is news), and the upgrades that wait for an
// earlier ripple agent in the same app to finish.
type state struct {
	Versions map[string]string               `json:"versions"`
	Pending  map[string]map[string]pendingUp `json:"pending,omitempty"` // app → package → upgrade
	Reviews  map[string]reviewTask           `json:"reviews,omitempty"` // branch → upgrade started by this watcher
}

// A worktree can write its own labels. Keep the actual request here,
// outside the worktree, including packages that did not fit the label.
type reviewTask struct {
	App      string            `json:"app"`
	GitHub   string            `json:"github"`
	Packages map[string]string `json:"packages"`
	Started  time.Time         `json:"started"`
}

// Only one watch may start upgrades or submit reviews at a time. The OS
// releases the directory lock even if the watcher is killed.
func lockWatch() (*os.File, error) {
	if err := os.MkdirAll(stateDir(), 0o700); err != nil {
		return nil, err
	}
	dir, err := os.Open(stateDir())
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		dir.Close()
		return nil, fmt.Errorf("cannot lock ripple state (another watch running?): %w", err)
	}
	return dir, nil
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
	defer os.Remove(tmp)
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, stateFile())
}
