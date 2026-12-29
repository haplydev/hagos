package main

// hagos stats: did the work hold? For each repo, the PRs that merged in a
// time, by where the work came from (a loop, a plugin, you) and by agent,
// and how many of them a later fix named in its Caused by line
// (causedby.go). All from the event log.

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/loop"
)

const (
	statsDefaultWindow = 30 * 24 * time.Hour
	// The agent of a PR is in its blocked and done events, which come
	// before it merged: read this much more before the window.
	statsAgentLookback = 14 * 24 * time.Hour
	// A loop or plugin with this many merged PRs or more, of which at
	// least 1 in statsSuggestShare needed a fix, gets the hint to make
	// only draft PRs.
	statsSuggestMin   = 5
	statsSuggestShare = 4
)

// statsOutput is hagos stats -o json.
type statsOutput struct {
	Since time.Time   `json:"since"`
	Repos []statsRepo `json:"repos"`
}

type statsRepo struct {
	Repo   string       `json:"repo"`   // owner/name, else the repo's folder name
	Work   []statsGroup `json:"work"`   // by where the work came from
	Agents []statsGroup `json:"agents"` // by the kind of agent
	Fixes  statsFixes   `json:"fixes"`
}

// statsGroup is the merged PRs of one source of work, or of one agent.
type statsGroup struct {
	Kind       string       `json:"kind"`           // loop, plugin, you; agent
	Name       string       `json:"name,omitempty"` // the loop (repo/name), the plugin, the agent ("" unknown)
	Merged     int          `json:"merged"`
	FixedLater int          `json:"fixed_later"` // of those, how many a later fix named
	Percent    int          `json:"percent"`
	Fixed      []statsFixed `json:"fixed"`
	// Suggest is "draft" when the work of a loop or plugin needs a fix
	// so often that it may be better as draft PRs.
	Suggest string `json:"suggest,omitempty"`
}

// statsFixed is a merged PR that later fixes named.
type statsFixed struct {
	Number  int   `json:"number"`
	FixedBy []int `json:"fixed_by"`
}

// statsFixes counts the fixes that merged in the time: the PRs with a
// Caused by line, by what it said.
type statsFixes struct {
	PR      int `json:"pr"`
	None    int `json:"none"`
	Unknown int `json:"unknown"`
}

func (f statsFixes) total() int { return f.PR + f.None + f.Unknown }

// label is the group as a person reads it.
func (g statsGroup) label() string {
	switch g.Kind {
	case "you":
		return "your own work"
	case "agent":
		return cmp.Or(g.Name, "agent unknown")
	}
	return g.Kind + " " + g.Name
}

// workSource is where the work came from: a loop's runs have
// loop=<repo>/<name>, a plugin's watch starts plugin=<name>, and auto_fix_main
// main-failed=<commit>. The rest you started, also a link a plugin read for you (as Task.Unattended).
func workSource(t *fleet.EventTask) (kind, name string) {
	switch {
	case t != nil && t.Labels[loop.LabelKey] != "":
		return "loop", t.Labels[loop.LabelKey]
	case t != nil && t.Labels["plugin"] != "":
		return "plugin", t.Labels["plugin"]
	case t != nil && t.Labels[mainLabel] != "":
		return "hagos", "auto_fix_main"
	}
	return "you", ""
}

// buildStats makes the stats of the PRs that merged from `from` on, out of
// the events (oldest first; from statsAgentLookback before `from`).
func buildStats(evs []pluginEvent, from time.Time) statsOutput {
	type mergedPR struct {
		ev    pluginEvent
		agent string
	}
	agents := map[string]string{} // machine|worktree|branch → the agent's kind
	key := func(ev pluginEvent) string { return ev.Machine + "|" + ev.Worktree + "|" + ev.Branch }
	index := map[string]int{} // repo#number → its place in merged
	var merged []mergedPR
	prKey := func(repo string, n int) string { return fmt.Sprintf("%s#%d", repo, n) }
	for _, ev := range evs {
		switch {
		case (ev.Type == "blocked" || ev.Type == "done") && ev.Agent != "":
			agents[key(ev)] = ev.Agent
		case ev.Type == "merged" && ev.PR != nil && ev.PR.Number > 0 && ev.Repo != "":
			k := prKey(ev.Repo, ev.PR.Number)
			i, ok := index[k]
			if !ok {
				index[k] = len(merged)
				merged = append(merged, mergedPR{ev, agents[key(ev)]})
				continue
			}
			// The same PR told again (a watch on two machines, or
			// restarted): the first time counts, with what it missed.
			m := &merged[i]
			if m.ev.PR.Cause == "" && ev.PR.Cause != "" {
				pr := *m.ev.PR
				pr.Cause, pr.CausedBy = ev.PR.Cause, ev.PR.CausedBy
				m.ev.PR = &pr
			}
			m.agent = cmp.Or(m.agent, agents[key(ev)])
		}
	}
	fixedBy := map[string][]pluginEvent{} // repo#number → the fixes that name it
	for _, m := range merged {
		for _, n := range m.ev.PR.CausedBy {
			fixedBy[prKey(m.ev.Repo, n)] = append(fixedBy[prKey(m.ev.Repo, n)], m.ev)
		}
	}
	type counts struct {
		repo         statsRepo
		work, agents map[string]*statsGroup // by kind and name
	}
	repos := map[string]*counts{}
	add := func(gs map[string]*statsGroup, kind, name string, num int, fixes []int) {
		g := gs[kind+"\x00"+name]
		if g == nil {
			g = &statsGroup{Kind: kind, Name: name, Fixed: []statsFixed{}}
			gs[kind+"\x00"+name] = g
		}
		g.Merged++
		if len(fixes) > 0 {
			g.FixedLater++
			g.Fixed = append(g.Fixed, statsFixed{Number: num, FixedBy: fixes})
		}
	}
	for _, m := range merged {
		ev := m.ev
		if ev.At.Before(from) {
			continue
		}
		c := repos[ev.Repo]
		if c == nil {
			c = &counts{repo: statsRepo{Repo: ev.Repo}, work: map[string]*statsGroup{}, agents: map[string]*statsGroup{}}
			repos[ev.Repo] = c
		}
		switch ev.PR.Cause {
		case causePR:
			c.repo.Fixes.PR++
		case causeNone:
			c.repo.Fixes.None++
		case causeUnknown:
			c.repo.Fixes.Unknown++
		}
		var fixes []int
		for _, f := range fixedBy[prKey(ev.Repo, ev.PR.Number)] {
			// A fix comes after what it fixes.
			if f.At.After(ev.At) && !slices.Contains(fixes, f.PR.Number) {
				fixes = append(fixes, f.PR.Number)
			}
		}
		kind, name := workSource(ev.Task)
		add(c.work, kind, name, ev.PR.Number, fixes)
		add(c.agents, "agent", m.agent, ev.PR.Number, fixes)
	}
	out := statsOutput{Since: from, Repos: []statsRepo{}}
	for _, name := range config.SortedKeys(repos) {
		c := repos[name]
		c.repo.Work, c.repo.Agents = finishGroups(c.work), finishGroups(c.agents)
		out.Repos = append(out.Repos, c.repo)
	}
	return out
}

// finishGroups adds the share and the hint, and sorts: the most merged
// first.
func finishGroups(m map[string]*statsGroup) []statsGroup {
	gs := make([]statsGroup, 0, len(m))
	for _, g := range m {
		gs = append(gs, *g)
	}
	for i := range gs {
		g := &gs[i]
		g.Percent = (g.FixedLater*100 + g.Merged/2) / g.Merged
		if (g.Kind == "loop" || g.Kind == "plugin") && g.Merged >= statsSuggestMin && g.FixedLater*statsSuggestShare >= g.Merged {
			g.Suggest = "draft"
		}
	}
	slices.SortStableFunc(gs, func(a, b statsGroup) int {
		return cmp.Or(cmp.Compare(b.Merged, a.Merged), cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name))
	})
	return gs
}

// statsRepoMatch tells whether repo (owner/name or a folder name) is one
// of the names --repo gave: the whole of it, or its name.
func statsRepoMatch(repo string, names []string) bool {
	if len(names) == 0 {
		return true
	}
	_, short, _ := strings.Cut(repo, "/")
	for _, n := range names {
		if strings.EqualFold(n, repo) || (short != "" && strings.EqualFold(n, short)) {
			return true
		}
	}
	return false
}

// statsCmd is `hagos stats [--since 30d] [--repo a,b] [-o json]`.
func (a *app) statsCmd(args []string) error {
	if len(args) > 0 {
		return errors.New("usage: hagos stats [--since <time | 30d>] [--repo a,b] [-o json]")
	}
	if a.o.output != "" && a.o.output != "json" {
		return fmt.Errorf("unknown output format %q (supported: json)", a.o.output)
	}
	now := time.Now()
	fromNanos := now.Add(-statsDefaultWindow).UnixNano()
	if a.o.since != "" {
		n, err := parseSince(a.o.since, now)
		if err != nil {
			return err
		}
		fromNanos = n
	}
	from := time.Unix(0, fromNanos)
	evs, err := readEventLog(from.Add(-statsAgentLookback).UnixNano())
	if err != nil {
		return err
	}
	st := buildStats(evs, from)
	var names []string
	for n := range strings.SplitSeq(a.o.repo, ",") {
		if n = strings.TrimSpace(n); n != "" {
			names = append(names, n)
		}
	}
	st.Repos = slices.DeleteFunc(st.Repos, func(r statsRepo) bool { return !statsRepoMatch(r.Repo, names) })
	if a.o.output == "json" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(st)
	}
	when := "since " + from.Local().Format("Jan 2 15:04")
	if a.o.since == "" {
		when = "last 30 days"
	}
	if len(st.Repos) == 0 {
		fmt.Printf("No merged PRs in the event log (%s).\n", when)
		fmt.Println("The watch service finds merged PRs while a plugin asks for merged events (digest, lessons), deploys come in, a workstream has not ended, or a child of an agent is in the queue.")
		if !watchServiceRunning() {
			fmt.Println("! The watch service is not running (hagos watch --install).")
		}
		return nil
	}
	printStats(st, when)
	return nil
}

// statsName is the group's name on one line: names come from labels and
// loop names, so no escapes for the terminal either.
func statsName(g statsGroup) string {
	return truncate(strings.Join(strings.Fields(termSafe(g.label())), " "), 40)
}

func printStats(st statsOutput, when string) {
	for i, r := range st.Repos {
		if i > 0 {
			fmt.Println()
		}
		fmt.Printf("%s, %s\n", termSafe(r.Repo), when)
		groups := r.Work
		// By agent only says more when there is more than one.
		if len(r.Agents) > 1 {
			groups = append(slices.Clone(groups), r.Agents...)
		}
		width := 0
		for _, g := range groups {
			width = max(width, len([]rune(statsName(g))))
		}
		for j, g := range groups {
			if j == len(r.Work) {
				fmt.Println("  by agent:")
			}
			hint := ""
			if g.Suggest == "draft" {
				hint = "  ← maybe draft only?"
			}
			fmt.Printf("  %-*s  %3d merged  %3d fixed later  (%d%%)%s\n", width, statsName(g), g.Merged, g.FixedLater, g.Percent, hint)
		}
		if f := r.Fixes; f.total() > 0 {
			fixes := fmt.Sprintf("%d fixes", f.total())
			if f.total() == 1 {
				fixes = "1 fix"
			}
			fmt.Printf("  %s said what caused them: %d a PR, %d none, %d unknown\n", fixes, f.PR, f.None, f.Unknown)
		}
	}
	fmt.Println("\nA fix names what it fixes with a line in its PR text: Caused by #241 (or none, or unknown).")
}
