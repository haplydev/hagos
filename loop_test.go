package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLoopConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "agentctl"), 0o755)
	write := func(name, s string) { os.WriteFile(filepath.Join(home, "agentctl", name), []byte(s), 0o644) }
	write("hub.toml", `
[repos.myrepo.loops.deps]
at = ["07:00"]
prompt = "Upgrade the deps."
[repos.myrepo.loops.vm]
every = "1h"
prompt = "x"
machine = "vm-1"
`)
	write("config.toml", `
[repos.myrepo.loops.sentry]
every = "2h"
prompt = "Fix the top Sentry issue."
ship = false
[repos.myrepo.loops.team]
on = true
max_open = 2
`)
	repo := t.TempDir()
	os.WriteFile(filepath.Join(repo, ".agentctl.toml"), []byte(`
[loops.team]
every = "24h"
prompt = "Improve the UX."
max_open = 5
[loops.template]
every = "1h"
prompt = "Nobody turned me on."
`), 0o644)

	cfg, err := loadConfig(&Repo{Primary: repo, Name: "myrepo"})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name         string
		on, here     bool
		ship, freeAt string
		every        string
		maxOpen      int
	}{
		{"sentry", true, true, "false", "idle", "2h", 1},
		{"deps", true, false, "draft", "pr", "", 1}, // from a hub: not this machine's
		{"vm", true, false, "draft", "pr", "1h", 1},
		{"team", true, true, "draft", "pr", "24h", 2}, // your max_open wins over the repo's
		{"template", false, false, "draft", "pr", "1h", 1},
	}
	for _, c := range cases {
		l, ok := cfg.Loops[c.name]
		if !ok {
			t.Errorf("%s: missing", c.name)
			continue
		}
		if l.on() != c.on || l.runsHere(cfg) != c.here || l.ship() != c.ship || l.freeAt() != c.freeAt || l.Every != c.every || l.maxOpen() != c.maxOpen {
			t.Errorf("%s: on=%v here=%v ship=%s free_at=%s every=%s max_open=%d", c.name, l.on(), l.runsHere(cfg), l.ship(), l.freeAt(), l.Every, l.maxOpen())
		}
	}
	if p := cfg.Loops["team"].problem(); p != "" {
		t.Errorf("team: %s", p)
	}

	for _, bad := range []string{
		"[loops.x]\nevery = \"2h\"\n",                                // top level: belongs to a repo
		"[repos.myrepo.loops.x]\nevery = \"soon\"\n",                 // not a duration
		"[repos.myrepo.loops.x]\nat = [\"7am\"]\n",                   // not a time
		"[repos.myrepo.loops.x]\nevery = \"1h\"\nat = [\"07:00\"]\n", // both
		"[repos.myrepo.loops.x]\nfree_at = \"merged\"\n",
		"[repos.myrepo.loops.x]\nship = \"yes\"\n",
		"[repos.myrepo.loops.x]\nevry = \"1h\"\n",
		"[repos.myrepo.loops.Big]\nevery = \"1h\"\n",
	} {
		write("config.toml", bad)
		if _, err := loadConfig(&Repo{Primary: repo, Name: "myrepo"}); err == nil {
			t.Errorf("no error for %q", bad)
		}
	}
}

func TestLoopNext(t *testing.T) {
	now := time.Date(2026, 10, 24, 10, 30, 0, 0, time.Local)
	every := LoopConfig{Every: "2h", Backoff: true}
	for nothing, want := range []time.Duration{2, 4, 8, 16, 16} {
		if got := every.next(now, nothing).Sub(now); got != want*time.Hour {
			t.Errorf("backoff after %d nothing: %s, want %dh", nothing, got, want)
		}
	}
	if got := (LoopConfig{Every: "2h"}).next(now, 3).Sub(now); got != 2*time.Hour {
		t.Errorf("no backoff: %s", got)
	}
	at := LoopConfig{At: []string{"09:00", "14:00"}}
	if got := at.next(now, 0); !got.Equal(time.Date(2026, 10, 24, 14, 0, 0, 0, time.Local)) {
		t.Errorf("at, same day: %s", got)
	}
	if got := at.next(time.Date(2026, 10, 24, 14, 0, 0, 0, time.Local), 0); !got.Equal(time.Date(2026, 10, 25, 9, 0, 0, 0, time.Local)) {
		t.Errorf("at, next day: %s", got)
	}
}

func TestLoopRoom(t *testing.T) {
	l := LoopConfig{MaxWaiting: 2}
	e := &loopEntry{}
	if !e.hasRoom(l) {
		t.Error("empty loop is full")
	}
	e.Runs = []*loopRun{{Branch: "a"}}
	if e.hasRoom(l) {
		t.Error("a busy run leaves room with max_open 1")
	}
	e.Runs[0].Free, e.Runs[0].PR, e.Runs[0].PROpen = true, "https://github.com/o/r/pull/1", true
	if !e.hasRoom(l) {
		t.Error("one open PR fills max_waiting 2")
	}
	e.Runs = append(e.Runs, &loopRun{Branch: "b", Free: true, PR: "https://github.com/o/r/pull/2", PROpen: true})
	if e.hasRoom(l) {
		t.Error("two open PRs leave room with max_waiting 2")
	}
	e.Runs[1].PROpen = false // merged
	if !e.hasRoom(l) {
		t.Error("a merged PR still counts")
	}
}

func TestLoopPrompt(t *testing.T) {
	d := loopDef{repo: &Repo{Name: "myrepo"}, name: "sentry", l: LoopConfig{Every: "2h", Prompt: "Fix the top Sentry issue.\n"}}
	e := &loopEntry{Runs: []*loopRun{{PR: "https://github.com/o/r/pull/7", PROpen: true, Free: true}}}
	hist := []loopResult{{Branch: "you/loop-sentry-1024-0800", Started: time.Date(2026, 10, 24, 8, 0, 0, 0, time.Local),
		Text: "Result: nothing\nMYAPP-2TC comes from an old app version."}}
	p, err := loopPrompt(d, e, hist)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Fix the top Sentry issue.\n\n---", `loop "sentry"`, "every 2h", "MYAPP-2TC comes from an old app version",
		"pull/7", loopResultFile, "agentctl ship --draft", "agentctl destroy"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt has no %q:\n%s", want, p)
		}
	}
	d.l.Ship = "false"
	if p, _ := loopPrompt(d, &loopEntry{}, nil); strings.Contains(p, "agentctl ship") || !strings.Contains(p, "Result: report") {
		t.Errorf("report prompt:\n%s", p)
	}
}

func TestLoopResults(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if k := resultKind("Result: PR\nFixed it."); k != "pr" {
		t.Errorf("kind = %q", k)
	}
	if k := resultKind("**Result: nothing**"); k != "nothing" {
		t.Errorf("kind = %q", k)
	}
	if s := resultSummary("Result: pr\nFixed\nMYAPP-2TB."); s != "Fixed MYAPP-2TB." {
		t.Errorf("summary = %q", s)
	}

	wt := t.TempDir()
	os.MkdirAll(filepath.Join(wt, ".agentctl"), 0o755)
	start := time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
	run := &loopRun{Branch: "you/loop-sentry-1", Path: wt, Started: start, Result: "Result: pr\nfirst copy"}
	updateLoops(func(st *loopsState) { st.entry("myrepo/sentry").Runs = []*loopRun{run} })
	saveLoopResult("myrepo/sentry", run, run.Result)
	saveLoopResult("myrepo/sentry", &loopRun{Branch: "you/loop-sentry-0", Started: start.Add(-time.Hour)}, "Result: nothing")

	// The destroy keeps the final result, in place of the first copy.
	os.WriteFile(filepath.Join(wt, loopResultFile), []byte("Result: pr\nfinal\n"), 0o644)
	loopRunRemoved(wt)
	h := loadLoopHistory("myrepo/sentry")
	if len(h) != 2 || h[0].Text != "Result: pr\nfinal" || h[1].Branch != "you/loop-sentry-0" {
		t.Errorf("history = %+v", h)
	}
	if runs := loadLoops().Loops["myrepo/sentry"].Runs; len(runs) != 0 {
		t.Errorf("run not dropped: %+v", runs)
	}

	old := time.Now().AddDate(0, -1, 0) // older than a week: only the last 20 stay
	for i := range loopHistoryMax + 5 {
		saveLoopResult("myrepo/deps", &loopRun{Branch: "b" + string(rune('a'+i)), Started: old.Add(time.Duration(i) * time.Hour)}, "Result: nothing")
	}
	if h := loadLoopHistory("myrepo/deps"); len(h) != loopHistoryMax || h[0].Branch != "b"+string(rune('a'+loopHistoryMax+4)) {
		t.Errorf("history not trimmed newest first: %d, %s", len(h), h[0].Branch)
	}
}

func TestLoopCost(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.Local)
	// One assistant message with a million output tokens on Sonnet 4: $15.
	logLine := `{"type":"assistant","message":{"id":"m1","model":"claude-sonnet-4-5","usage":{"output_tokens":1000000}}}` + "\n"
	for _, wt := range []string{"/wt/today", "/wt/monday", "/wt/old"} {
		dir := claudeLogDir(wt)
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "s.jsonl"), []byte(logLine), 0o644)
	}
	e := &loopEntry{Runs: []*loopRun{{Path: "/wt/today", Started: now.Add(-time.Hour)}}}
	hist := []loopResult{
		{Path: "/wt/today", Started: now.Add(-time.Hour)}, // also still a run: counted once
		{Path: "/wt/monday", Started: now.Add(-5 * 24 * time.Hour)},
		{Path: "/wt/old", Started: now.Add(-8 * 24 * time.Hour)},
		{Branch: "no-path", Started: now},
	}
	today, week, ok := loopCost(e, hist, loadCostCache(), now)
	if !ok || today != 15 || week != 30 {
		t.Errorf("cost = %v today, %v week, ok %v", today, week, ok)
	}
	if _, _, ok := loopCost(&loopEntry{}, nil, loadCostCache(), now); ok {
		t.Error("no runs, but a cost")
	}
}

func TestLoopHistoryKeepsTheWeek(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	now := time.Now()
	for i := range 30 { // hourly: all within the week
		saveLoopResult("r/l", &loopRun{Branch: strconv.Itoa(i), Started: now.Add(-time.Duration(i) * time.Hour)}, "Result: nothing")
	}
	saveLoopResult("r/l", &loopRun{Branch: "old", Started: now.Add(-9 * 24 * time.Hour)}, "Result: nothing")
	h := loadLoopHistory("r/l")
	if len(h) != 30 || h[0].Branch != "0" {
		t.Errorf("kept %d, first %s", len(h), h[0].Branch)
	}
}
