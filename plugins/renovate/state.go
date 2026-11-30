package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// state is what the plugin did, so it does nothing twice.
type state struct {
	Fixes   []string `json:"fixes"`   // "owner/name#12 <sha>": one per fix agent
	Reviews []string `json:"reviews"` // "owner/name#12 <sha>": one per review agent
	Read    []string `json:"read"`    // "owner/name#12": release notes read
	// "owner/name#12 <sha>": approved. A repo that wants two approvals, or a
	// code owner team you are not in, still says REVIEW_REQUIRED after yours.
	Approved []string `json:"approved"`
}

const stateKept = 2000

func stateFile() string { return filepath.Join(stateDir(), "state.json") }

// loadState reads the state. The first time, it takes over what renovate-fix
// (the script this plugin replaces) kept, so no PR gets a second agent or
// comment. A state file it cannot read is an error, not a fresh start, for
// the same reason.
func loadState() (*state, error) {
	data, err := os.ReadFile(stateFile())
	if os.IsNotExist(err) {
		return oldState(), nil
	}
	if err != nil {
		return nil, err
	}
	var st state
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("%s: %w (fix or remove it; without it, PRs may get a second agent or comment)", stateFile(), err)
	}
	return &st, nil
}

// oldState is what renovate-fix kept in ~/.local/state/renovate-fix.
func oldState() *state {
	dir := os.Getenv("XDG_STATE_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".local", "state")
	}
	dir = filepath.Join(dir, "renovate-fix")
	return &state{
		Fixes:   readLines(filepath.Join(dir, "started")),
		Reviews: readLines(filepath.Join(dir, "reviews")),
		Read:    readLines(filepath.Join(dir, "read")),
	}
}

func readLines(path string) []string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var lines []string
	for l := range strings.SplitSeq(string(data), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	return lines
}

func (st *state) save() error {
	keep := func(l []string) []string { return l[max(0, len(l)-stateKept):] }
	st.Fixes, st.Reviews, st.Read, st.Approved = keep(st.Fixes), keep(st.Reviews), keep(st.Read), keep(st.Approved)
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

// tries is how many fix agents the PR had, on any commit.
func (st *state) tries(key string) int {
	n := 0
	for _, l := range st.Fixes {
		if strings.HasPrefix(l, key+" ") {
			n++
		}
	}
	return n
}

func has(list []string, s string) bool { return slices.Contains(list, s) }
