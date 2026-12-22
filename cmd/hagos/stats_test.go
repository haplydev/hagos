package main

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/fleet"
)

// statsEvents writes a month of work to the event log: a loop whose PRs
// needed fixes, your own work, and a plugin's.
func statsEvents(now time.Time) []pluginEvent {
	n := 0
	at := func(days float64) time.Time { return now.Add(-time.Duration(days * 24 * float64(time.Hour))) }
	ev := func(typ string, days float64, wt string, task *fleet.EventTask, pr *eventPR) pluginEvent {
		n++
		t := at(days)
		return pluginEvent{ID: fmt.Sprintf("%d-%04x", t.UnixNano(), n), Type: typ, At: t, Machine: "mac",
			Repo: "o/app", Worktree: wt, Branch: "you/" + wt, Task: task, PR: pr}
	}
	ux := &fleet.EventTask{Kind: "prompt", Labels: map[string]string{"loop": "app/ux"}}
	sentry := &fleet.EventTask{Kind: "sentry", Labels: map[string]string{"plugin": "sentry"}}
	mine := &fleet.EventTask{Kind: "prompt"}
	var evs []pluginEvent
	// The loop's 5 PRs (#1 to #5), by codex; #6 is from before the window.
	evs = append(evs, ev("merged", 40, "ux-0", ux, &eventPR{Number: 6}))
	for i := 1; i <= 5; i++ {
		wt := fmt.Sprintf("ux-%d", i)
		done := ev("done", 26-float64(i), wt, ux, nil)
		done.Agent = "codex"
		evs = append(evs, done, ev("merged", 25-float64(i), wt, ux, &eventPR{Number: i}))
	}
	// Your own fixes, by claude: #10 fixes #1 and #6, #11 fixes #2, and
	// #12 says none. #13 says #14 caused it, which merged after it.
	fix := func(days float64, num int, cause string, causedBy ...int) []pluginEvent {
		wt := fmt.Sprintf("fix-%d", num)
		done := ev("done", days+0.1, wt, mine, nil)
		done.Agent = "claude"
		return []pluginEvent{done, ev("merged", days, wt, mine, &eventPR{Number: num, Cause: cause, CausedBy: causedBy})}
	}
	evs = append(evs, fix(10, 10, causePR, 1, 6)...)
	evs = append(evs, fix(9, 11, causePR, 2)...)
	evs = append(evs, fix(8, 12, causeNone)...)
	evs = append(evs, fix(7, 13, causePR, 14)...)
	evs = append(evs, fix(6, 14, "")...)
	// A second fix of #1, and the same merged event again from another
	// watch: one fix, counted once.
	again := fix(5, 15, causePR, 1)
	evs = append(evs, again...)
	dup := again[1]
	dup.ID += "0"
	evs = append(evs, dup)
	// The plugin's PR, with no agent known; a PR in another repo.
	evs = append(evs, ev("merged", 3, "sentry-1", sentry, &eventPR{Number: 20}))
	other := ev("merged", 2, "x", mine, &eventPR{Number: 1})
	other.Repo = "o/other"
	evs = append(evs, other)
	return evs
}

func TestBuildStats(t *testing.T) {
	now := time.Now()
	st := buildStats(statsEvents(now), now.Add(-30*24*time.Hour))
	if len(st.Repos) != 2 || st.Repos[0].Repo != "o/app" || st.Repos[1].Repo != "o/other" {
		t.Fatalf("repos = %+v", st.Repos)
	}
	r := st.Repos[0]
	type row struct {
		kind, name         string
		merged, fixed, pct int
		suggest            string
	}
	rows := func(gs []statsGroup) []row {
		var out []row
		for _, g := range gs {
			out = append(out, row{g.Kind, g.Name, g.Merged, g.FixedLater, g.Percent, g.Suggest})
		}
		return out
	}
	// #6 merged before the window: not counted, also not as fixed.
	// #14 merged after #13 named it: no fix of it.
	wantWork := []row{
		{"you", "", 6, 0, 0, ""},
		{"loop", "app/ux", 5, 2, 40, "draft"},
		{"plugin", "sentry", 1, 0, 0, ""},
	}
	if got := rows(r.Work); !reflect.DeepEqual(got, wantWork) {
		t.Errorf("work =\n%+v\nwant\n%+v", got, wantWork)
	}
	wantAgents := []row{
		{"agent", "claude", 6, 0, 0, ""},
		{"agent", "codex", 5, 2, 40, ""},
		{"agent", "", 1, 0, 0, ""},
	}
	if got := rows(r.Agents); !reflect.DeepEqual(got, wantAgents) {
		t.Errorf("agents =\n%+v\nwant\n%+v", got, wantAgents)
	}
	loopFixed := r.Work[1].Fixed
	if want := []statsFixed{{Number: 1, FixedBy: []int{10, 15}}, {Number: 2, FixedBy: []int{11}}}; !reflect.DeepEqual(loopFixed, want) {
		t.Errorf("fixed = %+v, want %+v", loopFixed, want)
	}
	if want := (statsFixes{PR: 4, None: 1}); r.Fixes != want {
		t.Errorf("fixes = %+v, want %+v", r.Fixes, want)
	}
}

// The hint needs enough PRs, and a big enough share of them fixed.
func TestStatsSuggest(t *testing.T) {
	g := func(kind string, merged, fixed int) map[string]*statsGroup {
		return map[string]*statsGroup{"x": {Kind: kind, Name: "x", Merged: merged, FixedLater: fixed}}
	}
	tests := []struct {
		kind          string
		merged, fixed int
		want          string
	}{
		{"loop", 6, 2, "draft"},   // 33%
		{"loop", 17, 3, ""},       // 18%
		{"loop", 4, 2, ""},        // too few to say
		{"plugin", 8, 2, "draft"}, // 25%
		{"you", 6, 3, ""},         // you choose your own
		{"agent", 6, 3, ""},
	}
	for _, tt := range tests {
		if got := finishGroups(g(tt.kind, tt.merged, tt.fixed))[0].Suggest; got != tt.want {
			t.Errorf("%s %d merged, %d fixed: suggest %q, want %q", tt.kind, tt.merged, tt.fixed, got, tt.want)
		}
	}
}

func TestStatsCmd(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	a := &app{}
	out := captureStdout(t, func() {
		if err := a.statsCmd(nil); err != nil {
			t.Error(err)
		}
	})
	if !strings.Contains(out, "No merged PRs in the event log (last 30 days)") {
		t.Errorf("empty log:\n%s", out)
	}

	now := time.Now()
	for _, ev := range statsEvents(now) {
		emitEvent(ev)
	}
	out = captureStdout(t, func() {
		if err := a.statsCmd(nil); err != nil {
			t.Error(err)
		}
	})
	for _, want := range []string{
		"o/app, last 30 days\n",
		"  your own work    6 merged    0 fixed later  (0%)\n",
		"  loop app/ux      5 merged    2 fixed later  (40%)  ← maybe draft only?\n",
		"  by agent:\n",
		"  codex            5 merged    2 fixed later  (40%)\n",
		"  agent unknown    1 merged    0 fixed later  (0%)\n",
		"  5 fixes said what caused them: 4 a PR, 1 none, 0 unknown\n",
		"o/other, last 30 days\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}

	// --repo takes the name or owner/name; --since a time.
	a.o.repo, a.o.output, a.o.since = "other", "json", "60d"
	out = captureStdout(t, func() {
		if err := a.statsCmd(nil); err != nil {
			t.Error(err)
		}
	})
	var st statsOutput
	if err := json.Unmarshal([]byte(out), &st); err != nil || len(st.Repos) != 1 || st.Repos[0].Repo != "o/other" {
		t.Fatalf("--repo other -o json = %s (%v)", out, err)
	}
	a.o.repo = "o/app"
	out = captureStdout(t, func() { _ = a.statsCmd(nil) })
	st = statsOutput{}
	if err := json.Unmarshal([]byte(out), &st); err != nil || len(st.Repos) != 1 {
		t.Fatalf("--repo o/app -o json = %s (%v)", out, err)
	}
	// From 60 days back, #6 of the loop counts too, and so does its fix.
	if w := st.Repos[0].Work; w[0].Name != "app/ux" || w[0].Merged != 6 || w[0].FixedLater != 3 {
		t.Errorf("--since 60d: %+v", w)
	}

	a.o.since = "yesterday"
	if err := a.statsCmd(nil); err == nil || !strings.Contains(err.Error(), "--since") {
		t.Errorf("a bad --since: %v", err)
	}
	a.o.since, a.o.output = "", "yaml"
	if err := a.statsCmd(nil); err == nil {
		t.Error("-o yaml worked")
	}
	if err := a.statsCmd([]string{"o/app"}); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("an argument: %v", err)
	}
}

// Names from labels can not move the terminal or break the line.
func TestStatsName(t *testing.T) {
	g := statsGroup{Kind: "loop", Name: "app/x\x1b[2J\nnext"}
	if got := statsName(g); got != "loop app/x[2J next" {
		t.Errorf("statsName = %q", got)
	}
}
