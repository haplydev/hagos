package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// state is what the plugin keeps in state.json.
type state struct {
	// Checks are the deploys to check and the ones checked, newest last.
	Checks []*check `json:"checks"`
	// Agents are the agents a broken check started that are not done, by
	// target (repo, env and app). While one works, the next broken check
	// of the same target starts no other.
	Agents map[string]openAgent `json:"agents"`
}

// openAgent is an agent a check started.
type openAgent struct {
	Check string    `json:"check"`
	At    time.Time `json:"at"`
}

// agentKeep is how long an agent counts as working on a target when no
// event says it ended (the event got lost, the Mac slept a day).
const agentKeep = 24 * time.Hour

// The states of a check.
const (
	stateWaiting = "waiting" // not checked yet, or checked again soon
	stateOK      = "ok"      // all pages fine
	stateBroken  = "broken"  // failed twice
	stateSkipped = "skipped" // a newer deploy of the same target came first
	stateError   = "error"   // the check itself could not run (no browser): no agent
)

// check is one deploy to check.
type check struct {
	ID       string    `json:"id"`    // also its folder in pages/
	Event    string    `json:"event"` // the deployed event's id
	Repo     string    `json:"repo"`  // GitHub owner/name, as the config has it
	Number   int64     `json:"number"`
	Commit   string    `json:"commit"`
	Previous string    `json:"previous,omitempty"`
	Env      string    `json:"env"`
	App      string    `json:"app,omitempty"`
	Rollback bool      `json:"rollback,omitempty"`
	PRs      []eventPR `json:"prs,omitempty"`
	// PRsUnknown is why prs may miss some, from the event.
	PRsUnknown string    `json:"prs_unknown,omitempty"`
	At         time.Time `json:"at"`  // the deploy
	Due        time.Time `json:"due"` // when to check (again)
	State      string    `json:"state"`
	Tries      int       `json:"tries,omitempty"`
	// What the last try saw.
	Pages   []pageResult   `json:"pages,omitempty"`
	Command *commandResult `json:"command,omitempty"`
	// Problem is why the check itself could not run (no browser). It
	// says nothing about the app, so it starts no agent.
	Problem string    `json:"problem,omitempty"`
	Checked time.Time `json:"checked,omitzero"`
	// Agent is set when it started an agent; Local is the repo as agentctl
	// names it, for the start.
	Agent bool   `json:"agent,omitempty"`
	Local string `json:"local,omitempty"`
	// Waits is the check whose agent works on this target already.
	Waits string `json:"waits,omitempty"`
}

// target is what one deploy replaces: a newer deploy of it makes an older
// check old news.
func (c *check) target() string { return targetKey(c.Repo, c.Env, c.App) }

func targetKey(repo, env, app string) string { return lower(repo) + "|" + env + "|" + app }

// commandResult is what the command printed.
type commandResult struct {
	Command string `json:"command"`
	Exit    int    `json:"exit"`
	Output  string `json:"output,omitempty"` // its last outputMax bytes
	Problem string `json:"problem,omitempty"`
	Took    string `json:"took,omitempty"`
}

// failed tells if the check saw something wrong with the app.
func (c *check) failed() bool {
	if c.Command != nil && c.Command.Problem != "" {
		return true
	}
	for _, p := range c.Pages {
		if p.Problem != "" {
			return true
		}
	}
	return false
}

// keep is how long checks and their screenshots are kept.
const (
	keep      = 14 * 24 * time.Hour
	checksMax = 100
)

// prune drops old checks, and agents nothing heard of for a day.
func (s *state) prune(now time.Time) (gone []string) {
	var kept []*check
	for i, c := range s.Checks {
		old := now.Sub(c.At) > keep || len(s.Checks)-i > checksMax
		if old && c.State != stateWaiting {
			gone = append(gone, c.ID)
			continue
		}
		kept = append(kept, c)
	}
	s.Checks = kept
	for k, a := range s.Agents {
		if now.Sub(a.At) > agentKeep {
			delete(s.Agents, k)
		}
	}
	return gone
}

func (s *state) find(id string) *check {
	for _, c := range s.Checks {
		if c.ID == id {
			return c
		}
	}
	return nil
}

// lock keeps the event hook, the watch and the commands from writing
// state.json at the same time: they are separate processes. Hold it only
// while reading and writing files, never while a check runs.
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

func stateFile() string { return filepath.Join(stateDir(), "state.json") }

// loadState reads the state. One it cannot read is an error, not a fresh
// start: that would forget which agents it started.
func loadState() (*state, error) {
	s := &state{}
	data, err := os.ReadFile(stateFile())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if len(data) > 0 {
		if err := json.Unmarshal(data, s); err != nil {
			return nil, fmt.Errorf("%s: %w (fix or remove it)", stateFile(), err)
		}
	}
	if s.Agents == nil {
		s.Agents = map[string]openAgent{}
	}
	return s, nil
}

func (s *state) save() error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(stateFile(), data)
}

// update loads the state under the lock, lets f change it, and saves it.
func update(f func(s *state) error) error {
	unlock, err := lock()
	if err != nil {
		return err
	}
	defer unlock()
	s, err := loadState()
	if err != nil {
		return err
	}
	if err := f(s); err != nil {
		return err
	}
	return s.save()
}

// read loads the state under the lock.
func read() (*state, error) {
	unlock, err := lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	return loadState()
}

// writeFile writes through a temp file, so a crash leaves the old one.
func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp-" + randomID()
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func randomID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
