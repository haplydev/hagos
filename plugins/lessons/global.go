package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"
)

// Rules for all repos (#145). When kinds of mistakes that got a rule in
// globalMin repos or more are the same mistake, the weekly run suggests one
// line for the agents' global instructions, in a notification. It never
// writes the file: which file is yours to pick (~/.claude/CLAUDE.md,
// ~/.codex/AGENTS.md, ...), as you may use more than one harness.
// Each suggestion comes once; agentctl plugin lessons no <id> marks one
// you do not want, and one whose line is in a global file is done.

const globalMin = 3

//go:embed global-prompt.md
var globalPrompt string

// suggestion is one line for the agents' global instructions.
type suggestion struct {
	ID    string     `json:"id"`
	Name  string     `json:"name"`
	Line  string     `json:"line"`
	Kinds []repoKind `json:"kinds"`
	Made  time.Time  `json:"made"`
	State string     `json:"state"` // sent, no (you said no), in (the line is in a global file)
}

type repoKind struct {
	Repo string `json:"repo"`
	Kind string `json:"kind"`
}

func (s suggestion) repos() []string {
	var out []string
	for _, k := range s.Kinds {
		if !slices.Contains(out, k.Repo) {
			out = append(out, k.Repo)
		}
	}
	return out
}

type globalState struct {
	LastRun     time.Time    `json:"last_run,omitzero"`
	Suggestions []suggestion `json:"suggestions,omitempty"`
}

func globalFile() string { return filepath.Join(stateDir(), "global.json") }

func loadGlobal() (globalState, error) {
	var gs globalState
	data, err := os.ReadFile(globalFile())
	if os.IsNotExist(err) {
		return gs, nil
	}
	if err != nil {
		return gs, err
	}
	return gs, json.Unmarshal(data, &gs)
}

// instructionFiles are the global instruction files of the harnesses that
// are set up here.
func instructionFiles() []string {
	home, _ := os.UserHomeDir()
	var out []string
	for _, f := range []string{".claude/CLAUDE.md", ".codex/AGENTS.md", ".gemini/GEMINI.md", ".gemini/config/AGENTS.md", ".config/opencode/AGENTS.md"} {
		if _, err := os.Stat(filepath.Join(home, f)); err == nil {
			out = append(out, "~/"+f)
		}
	}
	return out
}

// inAFile tells whether line is in one of the global instruction files.
func inAFile(line string) bool {
	home, _ := os.UserHomeDir()
	want := strings.ToLower(strings.TrimSpace(line))
	for _, f := range instructionFiles() {
		data, err := os.ReadFile(filepath.Join(home, strings.TrimPrefix(f, "~/")))
		if err == nil && strings.Contains(strings.ToLower(string(data)), want) {
			return true
		}
	}
	return false
}

// overlaps tells whether s is about the same kinds as kinds: half of them
// or more. A group the model names otherwise this week is still the same
// suggestion.
func (s suggestion) overlaps(kinds []repoKind) bool {
	n := 0
	for _, k := range kinds {
		if slices.Contains(s.Kinds, k) {
			n++
		}
	}
	return n > 0 && 2*n >= min(len(kinds), len(s.Kinds))
}

// suggestGlobal runs once a week, after the repos' runs: it groups the
// kinds with rules across repos and sends what is new.
func (t *ticker) suggestGlobal(ctx context.Context, slot, now time.Time) {
	unlock, err := lock()
	if err != nil {
		t.logf("%v", err)
		return
	}
	gs, err := loadGlobal()
	repos, rerr := allRepos()
	unlock()
	if err != nil || rerr != nil {
		t.logf("rules for all repos: %v", cmpErr(err, rerr))
		return
	}
	if !gs.LastRun.Before(slot) || ctx.Err() != nil {
		return // done this week, or the watch stops: next time
	}
	var kinds []repoKind
	withRules := map[string]bool{}
	for _, rs := range repos {
		for _, r := range rs.newestRules() {
			kinds = append(kinds, repoKind{Repo: rs.Repo, Kind: r.Kind})
			withRules[rs.Repo] = true
		}
	}
	var fresh []suggestion
	if len(withRules) >= globalMin {
		if fresh, err = t.groupKinds(ctx, kinds, gs.Suggestions); err != nil {
			if ctx.Err() != nil {
				return // the watch stops: this week again when it starts
			}
			t.logf("rules for all repos: %v; again next week", err)
		}
	}
	unlock, err = lock()
	if err != nil {
		t.logf("%v", err)
		return
	}
	defer unlock()
	if cur, err := loadGlobal(); err == nil {
		gs = cur
	}
	gs.LastRun = now
	for _, s := range fresh {
		if slices.ContainsFunc(gs.Suggestions, func(o suggestion) bool { return o.Name == s.Name || o.overlaps(s.Kinds) }) {
			continue // once
		}
		s.ID, s.Made, s.State = hash(strings.ToLower(s.Name))[:6], now, "sent"
		if inAFile(s.Line) {
			s.State = "in"
		} else if err := t.w.notify(ctx, "A rule for all repos?", notifyBody(s)); err != nil {
			t.logf("rules for all repos: %v", err)
			continue // try again next week
		}
		gs.Suggestions = append(gs.Suggestions, s)
		t.logf("suggested for all repos: %s (%s)", s.Line, strings.Join(s.repos(), ", "))
	}
	for i, s := range gs.Suggestions {
		if s.State == "sent" && inAFile(s.Line) {
			gs.Suggestions[i].State = "in"
		}
	}
	if err := writeJSON(globalFile(), gs); err != nil {
		t.logf("rules for all repos: %v", err)
	}
}

func cmpErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func notifyBody(s suggestion) string {
	where := "your agents' global instructions"
	if files := instructionFiles(); len(files) > 0 {
		where = strings.Join(files, " or ")
	}
	return fmt.Sprintf("%q got a rule in %d repos (%s). Add it to %s? agentctl plugin lessons show", s.Line, len(s.repos()), strings.Join(s.repos(), ", "), where)
}

// groupKinds asks the model which kinds are the same mistake across repos,
// and gives the groups with kinds in globalMin repos or more.
func (t *ticker) groupKinds(ctx context.Context, kinds []repoKind, known []suggestion) ([]suggestion, error) {
	in := struct {
		Known []string   `json:"known,omitempty"`
		Kinds []repoKind `json:"kinds"`
	}{Kinds: kinds}
	for _, s := range known {
		in.Known = append(in.Known, s.Name)
	}
	data, _ := json.MarshalIndent(in, "", "  ")
	said, err := t.w.ask(ctx, t.cfg.Model, globalPrompt, string(data), groupTimeout)
	if err != nil {
		return nil, err
	}
	var out struct {
		Groups []suggestion `json:"groups"`
	}
	i, j := strings.Index(said, "{"), strings.LastIndex(said, "}")
	if i < 0 || j < i {
		return nil, fmt.Errorf("the model gave no JSON: %q", truncate(oneLine(said), 200))
	}
	if err := json.Unmarshal([]byte(said[i:j+1]), &out); err != nil {
		return nil, fmt.Errorf("the model's answer: %w", err)
	}
	var groups []suggestion
	for _, g := range out.Groups {
		// From the model, from findings: no escape codes to the terminal.
		g.Name, g.Line = truncate(oneLine(printable(g.Name)), 80), oneLine(printable(g.Line))
		// Only kinds that came: the model cannot add repos.
		g.Kinds = slices.DeleteFunc(g.Kinds, func(k repoKind) bool { return !slices.Contains(kinds, k) })
		if g.Name != "" && g.Line != "" && len(g.repos()) >= globalMin {
			g.Line = truncate(g.Line, 200)
			groups = append(groups, g)
		}
	}
	return groups, nil
}

// showGlobal lists the suggestions for all repos.
func showGlobal(out io.Writer) error {
	gs, err := loadGlobal()
	if err != nil || len(gs.Suggestions) == 0 {
		return err
	}
	fmt.Fprintln(out, "\nRules for all repos (suggested once; agentctl plugin lessons no <id> if you do not want one):")
	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "  ID\tSTATE\tREPOS\tLINE")
	for _, s := range gs.Suggestions {
		fmt.Fprintf(tw, "  %s\t%s\t%d\t%s\n", s.ID, s.State, len(s.repos()), s.Line)
	}
	return tw.Flush()
}

// sayNo marks the suggestion id as one you do not want.
func sayNo(id string, out io.Writer) error {
	unlock, err := lock()
	if err != nil {
		return err
	}
	defer unlock()
	gs, err := loadGlobal()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(gs.Suggestions, func(s suggestion) bool { return s.ID == id })
	if i < 0 {
		return fmt.Errorf("no suggestion %s (agentctl plugin lessons show lists them)", id)
	}
	gs.Suggestions[i].State = "no"
	if err := writeJSON(globalFile(), gs); err != nil {
		return err
	}
	fmt.Fprintf(out, "It will not come again: %s\n", gs.Suggestions[i].Line)
	return nil
}
