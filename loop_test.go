package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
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

	r := &Repo{Primary: repo, Name: "myrepo"}
	cfg, err := loadConfig(r)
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
		{"deps", true, false, "true", "pr", "", 1}, // from a hub: not this machine's
		{"vm", true, false, "true", "pr", "1h", 1},
		{"team", true, true, "true", "pr", "24h", 2}, // your max_open wins over the repo's
		{"template", false, false, "true", "pr", "1h", 1},
	}
	for _, c := range cases {
		l, ok := cfg.Loops[c.name]
		if !ok {
			t.Errorf("%s: missing", c.name)
			continue
		}
		_, here, _ := loopDef{repo: r, cfg: cfg, name: c.name, l: l}.machine()
		if l.on() != c.on || here != c.here || l.ship() != c.ship || l.freeAt() != c.freeAt || l.Every != c.every || l.maxOpen() != c.maxOpen {
			t.Errorf("%s: on=%v here=%v ship=%s free_at=%s every=%s max_open=%d", c.name, l.on(), here, l.ship(), l.freeAt(), l.Every, l.maxOpen())
		}
	}
	if p := cfg.Loops["team"].problem(); p != "" {
		t.Errorf("team: %s", p)
	}

	for _, bad := range []string{
		"[loops.x]\nevery = \"2h\"\n",                                       // top level: belongs to a repo
		"[repos.myrepo.loops.x]\nevery = \"soon\"\n",                        // not a duration
		"[repos.myrepo.loops.x]\nat = [\"7am\"]\n",                          // not a time
		"[repos.myrepo.loops.x]\nat = [\"07:00\"]\ndays = [\"saturday\"]\n", // not a day
		"[repos.myrepo.loops.x]\nevery = \"1h\"\nat = [\"07:00\"]\n",        // both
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

func TestLoopDays(t *testing.T) {
	day := func(d, hour, minute int) time.Time { // October 2026: the 24th is a Saturday
		return time.Date(2026, 10, d, hour, minute, 0, 0, time.Local)
	}
	if got := day(24, 12, 0).Weekday(); got != time.Saturday {
		t.Fatalf("the 24th is a %s", got)
	}
	weekly := LoopConfig{At: []string{"01:15"}, Days: []string{"sat"}}
	twice := LoopConfig{At: []string{"01:15", "23:30"}, Days: []string{"mon", "thu"}}
	for _, c := range []struct {
		name string
		l    LoopConfig
		from time.Time
		want time.Time
	}{
		{"earlier that day", weekly, day(24, 1, 0), day(24, 1, 15)},
		{"on the time: next week", weekly, day(24, 1, 15), day(31, 1, 15)},
		{"later that day: next week", weekly, day(24, 12, 0), day(31, 1, 15)},
		{"another day", weekly, day(28, 12, 0), day(31, 1, 15)},
		{"the next day it runs", twice, day(24, 12, 0), day(26, 1, 15)},
		{"the next time that day", twice, day(26, 1, 15), day(26, 23, 30)},
		{"then the other day", twice, day(26, 23, 30), day(29, 1, 15)},
		{"back to the first day", twice, day(29, 23, 30), time.Date(2026, 11, 2, 1, 15, 0, 0, time.Local)},
		{"without days: tomorrow", LoopConfig{At: []string{"01:15"}}, day(24, 12, 0), day(25, 1, 15)},
	} {
		if got := c.l.next(c.from, 0); !got.Equal(c.want) {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}

	if got := weekly.schedule(); got != "at 01:15 on sat" {
		t.Errorf("schedule: %s", got)
	}
	if got := (LoopConfig{Prompt: "x", Every: "1h", Days: []string{"sat"}}).problem(); got != "days needs at" {
		t.Errorf("days with every: %q", got)
	}

	// A template's days, your time; and your every drops the template's at and days.
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "agentctl", "loops"), 0o755)
	write := func(name, s string) { os.WriteFile(filepath.Join(home, "agentctl", name), []byte(s), 0o644) }
	write("loops/deps.md", "+++\nat = [\"03:00\"]\ndays = [\"sat\"]\n+++\nHi.\n")
	write("config.toml", `
[repos.myrepo.loops.your-time]
prompt_file = "loops/deps.md"
at = ["01:15"]

[repos.myrepo.loops.your-day]
prompt_file = "loops/deps.md"
days = ["sun"]

[repos.myrepo.loops.your-every]
prompt_file = "loops/deps.md"
every = "2h"
`)
	cfg, err := loadConfig(&Repo{Primary: t.TempDir(), Name: "myrepo"})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"your-time":  "at 01:15 on sat",
		"your-day":   "at 03:00 on sun",
		"your-every": "every 2h",
	} {
		if l := cfg.Loops[name]; l.schedule() != want || l.problem() != "" {
			t.Errorf("%s: %s, problem %q, want %s", name, l.schedule(), l.problem(), want)
		}
	}
}

func TestLoopAtBackoff(t *testing.T) {
	day := func(d, hour, minute int) time.Time { // October 2026: the 24th is a Saturday
		return time.Date(2026, 10, d, hour, minute, 0, 0, time.Local)
	}
	nightly := LoopConfig{At: []string{"03:15"}, Backoff: true}
	twice := LoopConfig{At: []string{"03:15", "15:15"}, Backoff: true}
	weekly := LoopConfig{At: []string{"03:15"}, Days: []string{"sat"}, Backoff: true}
	for _, c := range []struct {
		name    string
		l       LoopConfig
		nothing int
		want    time.Time
	}{
		{"found something", nightly, 0, day(5, 3, 15)},
		{"nothing once: every 2nd night", nightly, 1, day(6, 3, 15)},
		{"nothing twice: every 4th night", nightly, 2, day(8, 3, 15)},
		{"nothing 3 times: every 8th night", nightly, 3, day(12, 3, 15)},
		{"stops at 8x", nightly, 9, day(12, 3, 15)},
		{"counts times, not days", twice, 1, day(5, 3, 15)},
		{"on set days: every 2nd week", weekly, 1, day(17, 3, 15)},
		{"without backoff", LoopConfig{At: []string{"03:15"}}, 3, day(5, 3, 15)},
	} {
		if got := c.l.next(day(4, 3, 15), c.nothing); !got.Equal(c.want) {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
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
	e.Runs = append(e.Runs, &loopRun{Branch: "c"}, &loopRun{Branch: "d", Free: true, PR: "https://github.com/o/r/pull/3", PROpen: true})
	e.Asked = 2
	if !e.hasRoom(l) {
		t.Error("runs asked for by count wait for max_open and max_waiting")
	}
	e.Runs = append(e.Runs, &loopRun{Branch: "e", Starting: true})
	if e.hasRoom(l) {
		t.Error("an asked run starts while another run still starts")
	}
}

func TestLoopRunCount(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	d := loopDef{repo: &Repo{Name: "myrepo", Primary: t.TempDir()}, name: "issues", l: LoopConfig{Every: "6h", Prompt: "Fix an issue.", home: true, own: true}}
	if _, err := runLoopNow(d, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := runLoopNow(d, 0); err != nil {
		t.Fatal(err)
	}
	e := loadLoops().Loops[d.key()]
	if e == nil || !e.Due || e.Asked != 3 {
		t.Fatalf("entry = %+v", e)
	}
}

func TestLoopClaim(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	root := t.TempDir()
	run := func(n string) *loopRun { return &loopRun{Branch: "you/" + n, Path: filepath.Join(root, n)} }
	a, b, c, done := run("loop-x-1130-0903"), run("loop-x-1130-0903-2"), run("loop-x-1130-0903-3"), run("loop-x-1129-0800")
	done.Free, done.Claim, done.Result = true, "Issue #1", "Result: nothing"
	if err := updateLoops(func(st *loopsState) { st.entry("r/x").Runs = []*loopRun{a, b, c, done} }); err != nil {
		t.Fatal(err)
	}
	if key, others, err := claimLoopWork(b.Path, "Issue #7"); err != nil || key != "r/x" || len(others) != 0 {
		t.Fatalf("first claim: %q %v %v", key, others, err)
	}
	if _, others, err := claimLoopWork(a.Path, "Issue #9"); err != nil || len(others) != 1 || others[0].Claim != "Issue #7" {
		t.Fatalf("second claim: %v %v", others, err)
	}
	_, others, _ := claimLoopWork(c.Path, "Issue #7")
	if len(others) != 2 || others[0].Claim != "Issue #7" || others[1].Claim != "Issue #9" {
		t.Errorf("third claim sees %v, want #7 then #9 (and not the finished run)", others)
	}
	if _, _, err := claimLoopWork(filepath.Join(root, "other"), "Issue #2"); err == nil {
		t.Error("a worktree that is no loop run can claim")
	}
}

func TestLoopRunName(t *testing.T) {
	root := t.TempDir()
	base := "loop-issues-1130-0903"
	if short, path := loopRunName(root, base, nil); short != base || path != filepath.Join(root, base) {
		t.Errorf("first run: %q %q", short, path)
	}
	runs := []*loopRun{{Branch: "you/" + base, Path: filepath.Join(root, base), Starting: true}} // no folder yet
	if short, _ := loopRunName(root, base, runs); short != base+"-2" {
		t.Errorf("second run in the same minute: %q", short)
	}
	if err := os.Mkdir(filepath.Join(root, base+"-2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if short, _ := loopRunName(root, base, runs); short != base+"-3" {
		t.Errorf("third run: %q", short)
	}
	if loopOfBranch("you/"+base+"-3") != "issues" || loopOfBranch("you/loop-x-1130-1130-0903") != "x-1130" {
		t.Error("loopOfBranch with a suffix")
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
		"pull/7", loopResultFile, "`agentctl ship`", "agentctl destroy"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt has no %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "agentctl loop claim") {
		t.Errorf("one run at a time is told about others:\n%s", p)
	}
	for _, other := range []*loopEntry{{Asked: 2}, {Runs: []*loopRun{{Branch: "you/loop-sentry-1024-0900"}}}} {
		if p, _ := loopPrompt(d, other, nil); !strings.Contains(p, "agentctl loop claim") {
			t.Errorf("runs at the same time are not told:\n%s", p)
		}
	}
	d.l.Ship = "draft"
	if p, _ := loopPrompt(d, e, hist); !strings.Contains(p, "`agentctl ship --draft`") {
		t.Errorf("draft prompt:\n%s", p)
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

func TestLoopMachine(t *testing.T) {
	t.Setenv("AGENTCTL_MACHINE", "vm-2")
	cfg := defaultConfig()
	cfg.Machines = map[string]MachineConfig{
		"vm-1": {Group: "hetzner"}, "vm-2": {Group: "hetzner"}, "vm-3": {Group: "hetzner", Repos: []string{"other"}},
		"mac": {},
	}
	def := func(machine, defaultMachine string, own bool) loopDef {
		c := cfg
		c.DefaultMachine = defaultMachine
		return loopDef{repo: &Repo{Name: "myrepo", Primary: "/x"}, cfg: c, name: "sentry", l: LoopConfig{Machine: machine, own: own, home: true}}
	}
	cases := []struct {
		d     loopDef
		name  string
		here  bool
		wrong bool
	}{
		{def("", "", true), "vm-2", true, false},      // its own config
		{def("", "", false), "", false, false},        // a hub's config: the hub runs it
		{def("", "local", false), "", false, false},   // the same
		{def("vm-2", "", false), "vm-2", true, false}, // named
		{def("mac", "", true), "mac", false, false},   // named, another one
		{def("", "mac", true), "mac", false, false},   // the repo's default_machine
		{def("vm-9", "", true), "", false, true},      // no such machine
		{def("hub", "", false), "hub", false, false},  // from hub.toml: may be the hub
		{def("", "nowhere", true), "", false, true},   // nor group
	}
	for i, c := range cases {
		name, here, problem := c.d.machine()
		if name != c.name || here != c.here || (problem != "") != c.wrong {
			t.Errorf("%d: %q here=%v problem=%q", i, name, here, problem)
		}
	}

	// A group: always the same machine for a loop, never one that does not
	// take the repo, and the loops spread over the group.
	picked := map[string]bool{}
	for _, loop := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		d := def("hetzner", "", false)
		d.name = loop
		name, here, problem := d.machine()
		again, _, _ := d.machine()
		if problem != "" || name != again || name == "vm-3" || here != (name == "vm-2") {
			t.Errorf("%s: %q, then %q, here=%v, problem=%q", loop, name, again, here, problem)
		}
		picked[name] = true
	}
	if len(picked) != 2 {
		t.Errorf("8 loops all went to %v", picked)
	}
	d := def("hetzner", "", false)
	d.repo.Name = "work"
	d.cfg.Machines = map[string]MachineConfig{"vm-3": {Group: "hetzner", Repos: []string{"other"}}}
	if _, _, problem := d.machine(); problem == "" {
		t.Error("no problem when no machine of the group takes the repo")
	}

	missing := def("", "", true)
	missing.repo = &Repo{Name: "myrepo"}
	missing.l.Prompt, missing.l.Every = "x", "1h"
	if p := missing.problem(); !strings.Contains(p, "not in") {
		t.Errorf("repo not here: %q", p)
	}
	if def("", "", false).problem() != "no prompt" {
		t.Error("a loop without a prompt has no problem")
	}
}

func TestLoopReports(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	l := LoopConfig{MaxWaiting: 2}
	run := &loopRun{Branch: "you/loop-ux-1024-0900", Path: "/wt/ux", Free: true, Result: "**Result: report**\nThree things."}
	e := &loopEntry{Runs: []*loopRun{run, {Branch: "b", Free: true, PR: "https://github.com/o/r/pull/1", PROpen: true}}}
	if !run.unread() || !run.waiting() || e.hasRoom(l) {
		t.Error("an unread report and an open PR leave room with max_waiting 2")
	}
	updateLoops(func(st *loopsState) { st.Loops["r/ux"] = e })

	if n := markLoopRead(func(key string, _ *loopRun) bool { return key == "r/other" }); n != 0 {
		t.Errorf("read %d of another loop", n)
	}
	markLoopReadAt("/wt/ux")
	got := loadLoops().runAt("/wt/ux")
	if got == nil || got.unread() || got.Read.IsZero() || !got.report() {
		t.Fatalf("not read: %+v", got)
	}
	if !loadLoops().Loops["r/ux"].hasRoom(l) {
		t.Error("a read report still counts")
	}
	if n := markLoopRead(func(string, *loopRun) bool { return true }); n != 0 {
		t.Errorf("read again: %d", n)
	}

	withPR := &loopRun{PR: "https://github.com/o/r/pull/2", Result: "Result: report"}
	if withPR.report() {
		t.Error("a run with a PR is no report")
	}
	if loopOfBranch("you/loop-ux-fixes-1024-0900") != "ux-fixes" || loopOfBranch("loop-a-1024-0900") != "a" || loopOfBranch("you/eng-123") != "" {
		t.Error("loopOfBranch")
	}
	// Work without a task gets agent-<date>-<time>, which looks like an
	// issue ID, but ship must not link it.
	if b := (Task{}).Branch(time.Date(2026, 11, 17, 9, 37, 0, 0, time.UTC)); !taskless.MatchString("you/"+b) || !taskless.MatchString("you/"+b+"-2") {
		t.Errorf("taskless does not match %q", b)
	}
	if taskless.MatchString("you/agent-123") || taskless.MatchString("you/eng-1117-0937") {
		t.Error("taskless matches an issue branch")
	}
}

func TestLoopAddRemove(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "agentctl"), 0o755)
	path := filepath.Join(home, "agentctl", "config.toml")
	orig := `agent = "claude"

[repos.myrepo]
agent = "codex"

# other
[repos.other]
agent = "claude"
`
	os.WriteFile(path, []byte(orig), 0o644)
	repo := t.TempDir()
	os.WriteFile(filepath.Join(repo, ".agentctl.toml"), []byte(`
[loops.ux]
every = "24h"
prompt = "Improve the UX."
`), 0o644)
	a := &app{r: &Repo{Primary: repo, Name: "myrepo"}}
	read := func() string { b, _ := os.ReadFile(path); return string(b) }
	isOn := func() bool {
		cfg, err := loadConfig(a.r)
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Loops["ux"].on()
	}

	if err := a.loopTurn("ux", true); err != nil {
		t.Fatal(err)
	}
	if !isOn() || !strings.Contains(read(), "agent = \"codex\"\n\n[repos.myrepo.loops.ux]\non = true\n\n# other\n[repos.other]") {
		t.Errorf("add:\n%s", read())
	}
	if err := a.loopTurn("ux", true); err != nil { // already on: no change
		t.Fatal(err)
	}
	if err := a.loopTurn("myrepo/ux", false); err != nil {
		t.Fatal(err)
	}
	if isOn() || read() != orig {
		t.Errorf("remove:\n%s", read())
	}

	// Your own keys stay when you turn it on, and remove asks before it drops them.
	os.WriteFile(path, []byte(orig+"\n[repos.myrepo.loops.ux]\non = false\nmax_open = 2\n"), 0o644)
	if err := a.loopTurn("ux", true); err != nil {
		t.Fatal(err)
	}
	if !isOn() || !strings.Contains(read(), "[repos.myrepo.loops.ux]\non = true\nmax_open = 2\n") {
		t.Errorf("add over on = false:\n%s", read())
	}
	if err := a.loopTurn("ux", false); err == nil || !strings.Contains(err.Error(), "max_open") {
		t.Errorf("remove without --yes: %v", err)
	}
	a.o.yes = true
	if err := a.loopTurn("ux", false); err != nil || isOn() || strings.Contains(read(), "loops") {
		t.Errorf("remove --yes: %v\n%s", err, read())
	}

	if err := a.loopTurn("deps", true); err == nil || !strings.Contains(err.Error(), "it has ux") {
		t.Errorf("unknown loop: %v", err)
	}
}

func TestLoopTemplate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "agentctl", "loops"), 0o755)
	write := func(name, s string) { os.WriteFile(filepath.Join(home, "agentctl", name), []byte(s), 0o644) }
	write("loops/ux.md", "+++\nevery = \"72h\"\nmax_waiting = 1\nbackoff = true\nship = \"draft\"\nmodel = \"opus\"\neffort = \"high\"\n+++\nImprove the UX.\n")
	write("loops/bad.md", "+++\nprompt = \"no\"\n+++\nx\n")
	write("config.toml", `
[repos.myrepo.loops.ux]
prompt_file = "loops/ux.md"
backoff = false
model = "claude-fable-5-2"

[repos.myrepo.loops.bad]
prompt_file = "loops/bad.md"
`)
	repo := t.TempDir()
	os.WriteFile(filepath.Join(repo, ".agentctl.toml"), []byte("[loops.ux]\nevery = \"24h\"\nmax_waiting = 2\n"), 0o644)

	r := &Repo{Primary: repo, Name: "myrepo"}
	cfg, err := loadConfig(r)
	if err != nil {
		t.Fatal(err)
	}
	// The template is the default, the repo file wins over it, your config over both.
	l := cfg.Loops["ux"]
	if l.Every != "24h" || l.MaxWaiting != 2 || l.Backoff || l.Ship != "draft" || l.problem() != "" {
		t.Errorf("ux = %+v, problem %q", l, l.problem())
	}
	// The run gets the loop's model and effort, like --model and --effort.
	if got := strings.Join(l.agentArgs(), " "); got != "--model claude-fable-5-2 --effort high" {
		t.Errorf("agentArgs = %q", got)
	}
	p, err := loopPrompt(loopDef{repo: r, name: "ux", l: l}, &loopEntry{}, nil)
	if err != nil || !strings.HasPrefix(p, "Improve the UX.\n") || strings.Contains(p, "+++") {
		t.Errorf("prompt %v:\n%s", err, p)
	}
	if p := cfg.Loops["bad"].problem(); !strings.Contains(p, "prompt belongs in the config") {
		t.Errorf("bad template: %q", p)
	}

	for in, want := range map[string][2]string{
		"+++\na = 1\n+++\nhi\n": {"a = 1\n", "hi\n"},
		"no front\n+++\n":       {"", "no front\n+++\n"},
		"+++\nnever closed\n":   {"", "+++\nnever closed\n"},
	} {
		if f, b := splitFrontMatter(in); f != want[0] || b != want[1] {
			t.Errorf("splitFrontMatter(%q) = %q, %q", in, f, b)
		}
	}
}

// agent is the old name of harness: a layer with one name and a layer with
// the other follow the same rules as two layers with the same name.
func TestLoopHarnessOldName(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "agentctl", "loops"), 0o755)
	write := func(name, s string) { os.WriteFile(filepath.Join(home, "agentctl", name), []byte(s), 0o644) }
	write("loops/ux.md", "+++\nevery = \"72h\"\nharness = \"codex\"\n+++\nImprove the UX.\n")
	write("config.toml", `
[repos.myrepo.loops.ux]
prompt_file = "loops/ux.md"
agent = "claude"

[repos.myrepo.loops.home]
every = "1h"
prompt = "x"
agent = "pi"

[repos.myrepo.loops.both]
every = "1h"
prompt = "x"
agent = "pi"
harness = "codex"
`)
	repo := t.TempDir()
	os.WriteFile(filepath.Join(repo, ".agentctl.toml"), []byte("[loops.home]\nharness = \"codex\"\n"), 0o644)
	cfg, err := loadConfig(&Repo{Primary: repo, Name: "myrepo"})
	if err != nil {
		t.Fatal(err)
	}
	// The config wins over the template, home over the repo file, harness over agent.
	for name, want := range map[string]string{"ux": "claude-code", "home": "pi-coding-agent", "both": "codex"} {
		if got := cfg.Loops[name].harness(); got != want {
			t.Errorf("%s: harness %q, want %q", name, got, want)
		}
	}
}

// every and at are one choice, so setting one in a config replaces the
// template's other.
func TestLoopTemplateSchedule(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "agentctl", "loops"), 0o755)
	write := func(name, s string) { os.WriteFile(filepath.Join(home, "agentctl", name), []byte(s), 0o644) }
	write("loops/every.md", "+++\nevery = \"6h\"\n+++\nHi.\n")
	write("loops/at.md", "+++\nat = [\"07:00\"]\n+++\nHi.\n")
	write("config.toml", `
[repos.myrepo.loops.config-at]
prompt_file = "loops/every.md"
at = ["01:15", "13:15"]

[repos.myrepo.loops.config-every]
prompt_file = "loops/at.md"
every = "2h"

[repos.myrepo.loops.template-only]
prompt_file = "loops/every.md"
`)
	repo := t.TempDir()
	cfg, err := loadConfig(&Repo{Primary: repo, Name: "myrepo"})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"config-at":     "at 01:15, 13:15",
		"config-every":  "every 2h",
		"template-only": "every 6h",
	} {
		l := cfg.Loops[name]
		if got := l.schedule(); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
		if l.Every != "" && len(l.At) > 0 {
			t.Errorf("%s has both every and at: %+v", name, l)
		}
	}

	// In the repo's .agentctl.toml it is the same.
	os.WriteFile(filepath.Join(repo, ".agentctl.toml"), []byte("[loops.team]\nprompt_file = \"loops/every.md\"\nat = [\"09:00\"]\n"), 0o644)
	if cfg, err = loadConfig(&Repo{Primary: repo, Name: "myrepo"}); err != nil {
		t.Fatal(err)
	}
	if got := cfg.Loops["team"].schedule(); got != "at 09:00" {
		t.Errorf("team: %s", got)
	}
}

func TestLoopAddTemplate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "agentctl", "loops"), 0o755)
	path := filepath.Join(home, "agentctl", "config.toml")
	os.WriteFile(filepath.Join(home, "agentctl", "loops", "deps.md"), []byte("+++\nevery = \"24h\"\n+++\nUpgrade the deps.\n"), 0o644)
	orig := "[repos.myrepo]\nagent = \"codex\"\n"
	os.WriteFile(path, []byte(orig), 0o644)
	a := &app{r: &Repo{Primary: t.TempDir(), Name: "myrepo"}}
	read := func() string { b, _ := os.ReadFile(path); return string(b) }

	if err := a.loopTurn("deps", true); err != nil {
		t.Fatal(err)
	}
	cfg, _ := loadConfig(a.r)
	if l := cfg.Loops["deps"]; !l.on() || l.Every != "24h" || read() != orig+"\n[repos.myrepo.loops.deps]\nprompt_file = \"loops/deps.md\"\n" {
		t.Errorf("add: %+v\n%s", l, read())
	}
	// Only the template's own prompt_file: remove does not ask.
	if err := a.loopTurn("deps", false); err != nil || read() != orig {
		t.Errorf("remove: %v\n%s", err, read())
	}
	if err := a.loopTurn("ux", true); err == nil || !strings.Contains(err.Error(), "templates in") || !strings.Contains(err.Error(), "deps") {
		t.Errorf("unknown: %v", err)
	}
}

func TestPhoneLoopTurn(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "agentctl", "loops"), 0o755)
	path := filepath.Join(home, "agentctl", "config.toml")
	os.WriteFile(filepath.Join(home, "agentctl", "loops", "deps.md"), []byte("+++\nevery = \"24h\"\n+++\nUpgrade the deps.\n"), 0o644)
	orig := "[repos.myrepo.loops.test]\nevery = \"1h\"\nprompt = \"Test.\"\n"
	os.WriteFile(path, []byte(orig), 0o644)
	rm := newRemote(&app{})
	call := func(method, url, body string) map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		rm.mux().ServeHTTP(rec, httptest.NewRequest(method, url, strings.NewReader(body)))
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s %s: %d %s", method, url, rec.Code, rec.Body)
		}
		return out
	}

	if got := fmt.Sprint(call("GET", "/api/loops/choices?repo=myrepo", "")["loops"]); got != "[map[name:deps schedule:every 24h template:true]]" {
		t.Errorf("choices: %s", got)
	}
	if msg := fmt.Sprint(call("POST", "/api/loops", `{"repo":"myrepo","name":"deps","on":true}`)["message"]); !strings.HasPrefix(msg, "myrepo/deps is on: every 24h") {
		t.Errorf("add: %s", msg)
	}
	b, _ := os.ReadFile(path)
	os.WriteFile(path, append(b, "max_open = 2\n"...), 0o644)
	if out := call("POST", "/api/loops", `{"repo":"myrepo","name":"deps"}`); !strings.Contains(fmt.Sprint(out["confirm"]), "max_open") {
		t.Errorf("remove without force: %v", out)
	}
	if msg := call("POST", "/api/loops", `{"repo":"myrepo","name":"deps","force":true}`)["message"]; msg != "myrepo/deps is removed" {
		t.Errorf("remove: %v", msg)
	}
	if b, _ := os.ReadFile(path); string(b) != orig {
		t.Errorf("config after remove:\n%s", b)
	}
}

func TestCheckTemplate(t *testing.T) {
	for in, want := range map[string]string{
		"+++\nevery = \"24h\"\n+++\nUpgrade the deps.\n":      "",
		"```markdown\n+++\nat = [\"07:00\"]\n+++\nHi.\n```":   "",
		"Upgrade the deps.\n":                                 "+++ lines",
		"+++\nevery = \"24h\"\n+++\n\n":                       "no prompt",
		"+++\nbackoff = true\n+++\nHi.\n":                     "every or at",
		"+++\nevery = \"24h\"\nprompt = \"x\"\n+++\nHi.\n":    "belongs in the config",
		"+++\nevery = \"soon\"\n+++\nHi.\n":                   "not a duration",
		"+++\nat = [\"01:15\"]\ndays = [\"sat\"]\n+++\nHi.\n": "",
		"+++\nevery = \"24h\"\ndays = [\"sat\"]\n+++\nHi.\n":  "days needs at",
	} {
		err := checkTemplate(extractTemplate(in))
		if (want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), want)) {
			t.Errorf("checkTemplate(%q) = %v, want %q", in, err, want)
		}
	}
}

func TestLoopStartArgs(t *testing.T) {
	s := loopStart{def: loopDef{name: "ux", repo: &Repo{Name: "myapp", Primary: "/dev/myapp"}, l: LoopConfig{Model: "opus"}},
		run: &loopRun{Branch: "you/loop-ux-1025-1415-2"}, prompt: "Fix the UX."}
	got := strings.Join(s.args("work"), " ")
	if want := "--repo /dev/myapp --on local -b loop-ux-1025-1415-2 --no-ship --label loop=myapp/ux --model opus --session work -- Fix the UX."; got != want {
		t.Errorf("args:\n got %s\nwant %s", got, want)
	}
	// The label is one parseArgs takes, and it is in the task.
	o, err := parseArgs(s.args(""))
	if err != nil || o.labels[loopLabelKey] != "myapp/ux" {
		t.Errorf("parseArgs: %v, labels %v", err, o.labels)
	}
}

func TestLoopStartError(t *testing.T) {
	log := `Creating worktree ~/x/.worktrees/loop-ux-1103-0543 on branch hanse/loop-ux-1103-0543
$ pnpm install --frozen-lockfile
Done in 3.2s using pnpm v12.16.1
$ pnpm run manage migrate up
$ bin/server manage migrate up
role "faktura" does not exist
[ELIFECYCLE] Command failed with exit code 1.
agentctl: prepare failed: pnpm run manage migrate up: exit status 1
The worktree is left at ~/x/.worktrees/loop-ux-1103-0543; remove it with: agentctl destroy loop-ux-1103-0543`
	why, out := startError(log)
	if why != "prepare failed: pnpm run manage migrate up: exit status 1" {
		t.Errorf("why: %q", why)
	}
	if !strings.Contains(out, `role "faktura" does not exist`) || strings.Contains(out, "agentctl:") {
		t.Errorf("out: %q", out)
	}
	if why, out := startError("zsh: command not found: agentctl"); why != "zsh: command not found: agentctl" || out != "" {
		t.Errorf("no agentctl line: %q, %q", why, out)
	}
}

func TestLoopPausedSince(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	d := loopDef{repo: &Repo{Name: "r"}, name: "ux"}
	now := time.Now()
	if got := (&loopEntry{Paused: true}).pausedSince(now); got != "paused" {
		t.Errorf("paused before agentctl kept the time: %q", got)
	}
	pauseLoop(d, true)
	e := loadLoops().Loops["r/ux"]
	if !e.Paused || e.PausedAt.IsZero() || e.pausedSince(now) != "paused since "+e.PausedAt.Format("15:04") {
		t.Fatalf("paused today: %+v, %q", e, e.pausedSince(now))
	}
	at := e.PausedAt
	pauseLoop(d, true)
	if !loadLoops().Loops["r/ux"].PausedAt.Equal(at) {
		t.Error("pausing again moved the time")
	}
	if got := e.pausedSince(now.AddDate(0, 0, 3)); got != "paused since "+at.Format("Jan 2") {
		t.Errorf("days later: %q", got)
	}
	pauseLoop(d, false)
	if e := loadLoops().Loops["r/ux"]; e.Paused || !e.PausedAt.IsZero() {
		t.Errorf("resumed: %+v", e)
	}
}

func TestLoopOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "agentctl", "loops"), 0o755)
	path := filepath.Join(home, "agentctl", "config.toml")
	os.WriteFile(filepath.Join(home, "agentctl", "loops", "audit.md"), []byte("+++\nevery = \"24h\"\nship = false\nmodel = \"opus\"\n+++\nAudit the deps.\n"), 0o644)
	dev := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", filepath.Join(dev, "myrepo")).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	orig := fmt.Sprintf("repos_dirs = [%q]\n\n[repos.myrepo.loops.test]\nevery = \"1h\"\nprompt = \"Test.\"\non = false\n", dev)
	os.WriteFile(path, []byte(orig), 0o644)
	r, rerr := findRepo(filepath.Join(dev, "myrepo"))
	if rerr != nil {
		t.Fatal(rerr)
	}
	now := time.Date(2026, 11, 13, 9, 5, 0, 0, time.Local)

	d, err := onceLoop(r, "audit")
	if err != nil {
		t.Fatal(err)
	}
	args, err := onceArgs(d, now)
	if err != nil {
		t.Fatal(err)
	}
	prompt := args[len(args)-1]
	if got := strings.Join(args[:len(args)-1], " "); got != "--repo myrepo -b loop-audit-1113-0905 --no-ship --label loop=myrepo/audit --model opus --" {
		t.Errorf("args: %s", got)
	}
	if !strings.HasPrefix(prompt, "Audit the deps.\n\n---\n") || !strings.Contains(prompt, "change no code") || strings.Contains(prompt, loopResultFile) {
		t.Errorf("prompt: %s", prompt)
	}

	// A loop of the repo that is off runs once with its own prompt.
	d, err = onceLoop(r, "test")
	if err != nil {
		t.Fatal(err)
	}
	if args, _ := onceArgs(d, now); !strings.HasPrefix(args[len(args)-1], "Test.") || !strings.Contains(args[len(args)-1], "`agentctl ship`") {
		t.Errorf("off loop: %q", args)
	}

	// A repo outside repos_dirs is not found by name, so it gets its path.
	other := &Repo{Primary: t.TempDir(), Name: "myrepo"}
	if d, err = onceLoop(other, "audit"); err != nil {
		t.Fatal(err)
	}
	if args, _ := onceArgs(d, now); args[1] != other.Primary {
		t.Errorf("outside repos_dirs: %q", args[:2])
	}

	// The phone sends any name: it must not reach outside loops/.
	if _, err := onceLoop(r, "../audit"); err == nil || !strings.Contains(err.Error(), "not a loop name") {
		t.Errorf("../audit: %v", err)
	}
	if _, err := onceLoop(r, "nope"); err == nil || !strings.Contains(err.Error(), "the templates are audit") {
		t.Errorf("unknown: %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != orig {
		t.Errorf("config changed:\n%s", b)
	}
}

func TestNewLoopTemplate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	repo := t.TempDir()
	os.WriteFile(filepath.Join(repo, ".agentctl.toml"), []byte("[loops.team]\nevery = \"24h\"\nprompt = \"x\"\n"), 0o644)
	r := &Repo{Primary: repo, Name: "myrepo"}

	for name, want := range map[string]string{"Bad Name": "cannot be the name", "": "cannot be the name", "team": "already has a loop"} {
		if err := checkNewLoop(r, name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("checkNewLoop(%q) = %v, want %q", name, err, want)
		}
	}

	text := "+++\nevery = \"24h\"\n+++\nHi.\n"
	if _, err := saveLoopTemplate("ux", text); err != nil {
		t.Fatal(err)
	}
	if _, err := saveLoopTemplate("ux", "other"); err == nil || !strings.Contains(err.Error(), "already") {
		t.Errorf("a second save = %v, want it to keep the first", err)
	}
	if data, _ := os.ReadFile(loopTemplatePath("ux")); string(data) != text {
		t.Errorf("template = %q", data)
	}
	if err := checkNewLoop(r, "ux"); err == nil || !strings.Contains(err.Error(), "template called ux") {
		t.Errorf("checkNewLoop(ux) = %v", err)
	}

	// The phone saves a draft once it is done, and only once.
	// An unknown repo is an error, not a crash.
	rm := &remote{a: &app{}}
	w := httptest.NewRecorder()
	rm.handleLoopNew(w, httptest.NewRequest("POST", "/api/loops/new", strings.NewReader(`{"repo": "nope", "name": "deps", "want": "x"}`)))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "no repo called") {
		t.Errorf("unknown repo: %d %s", w.Code, w.Body)
	}

	rm.jobs = []*job{
		{ID: "a", Loop: "deps", Status: "running"},
		{ID: "b", Loop: "deps2", Status: "done", Draft: text},
		{ID: "c", Status: "done"},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/loops/new/{id}", rm.handleLoopSave)
	post := func(id string) int {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/loops/new/"+id, strings.NewReader("{}")))
		return w.Code
	}
	for id, want := range map[string]int{"a": http.StatusConflict, "c": http.StatusNotFound, "b": 200} {
		if got := post(id); got != want {
			t.Errorf("save %s: %d, want %d", id, got, want)
		}
	}
	if !rm.jobs[1].Saved || post("b") != 200 {
		t.Error("b is not saved, or a second save failed")
	}

	// A new try waits while one runs, and replaces a draft that is not saved.
	if err := rm.addDraft(&job{ID: "d", Loop: "deps", Status: "running"}); err == nil {
		t.Error("a second draft of deps while one runs")
	}
	rm.jobs[0].Status, rm.jobs[0].Draft = "done", text
	if err := rm.addDraft(&job{ID: "e", Loop: "deps", Status: "running"}); err != nil {
		t.Error(err)
	}
	var ids []string
	for _, j := range rm.jobs {
		ids = append(ids, j.ID)
	}
	if got := strings.Join(ids, " "); got != "b c e" {
		t.Errorf("jobs = %s, want b c e", got)
	}
}
