package loop

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/usage"
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "hagos-loop-test-*")
	if err != nil {
		panic(err)
	}
	os.Setenv("XDG_STATE_HOME", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func TestLoopConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "hagos"), 0o755)
	write := func(name, s string) { os.WriteFile(filepath.Join(home, "hagos", name), []byte(s), 0o644) }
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
	os.WriteFile(filepath.Join(repo, ".hagos.toml"), []byte(`
[loops.team]
every = "24h"
prompt = "Improve the UX."
max_open = 5
[loops.template]
every = "1h"
prompt = "Nobody turned me on."
`), 0o644)

	r := &git.Repo{Primary: repo, Name: "myrepo"}
	cfg, err := config.Load(r)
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
		_, here, _ := Def{Repo: r, Cfg: cfg, Name: c.name, Loop: l}.Machine()
		if l.IsOn() != c.on || here != c.here || l.ShipMode() != c.ship || l.FreeAtMode() != c.freeAt || l.Every != c.every || l.MaxOpenCount() != c.maxOpen {
			t.Errorf("%s: on=%v here=%v ship=%s free_at=%s every=%s max_open=%d", c.name, l.IsOn(), here, l.ShipMode(), l.FreeAtMode(), l.Every, l.MaxOpenCount())
		}
	}
	if p := cfg.Loops["team"].Problem(); p != "" {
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
		"[repos.myrepo.loops.x]\ncheck = \" \"\n", // an empty command
		"[repos.myrepo.loops.x]\nevry = \"1h\"\n",
		"[repos.myrepo.loops.Big]\nevery = \"1h\"\n",
	} {
		write("config.toml", bad)
		if _, err := config.Load(&git.Repo{Primary: repo, Name: "myrepo"}); err == nil {
			t.Errorf("no error for %q", bad)
		}
	}
}

func TestLoopNext(t *testing.T) {
	now := time.Date(2026, 10, 24, 10, 30, 0, 0, time.Local)
	every := config.LoopConfig{Every: "2h", Backoff: true}
	for nothing, want := range []time.Duration{2, 4, 8, 16, 16} {
		if got := every.Next(now, nothing).Sub(now); got != want*time.Hour {
			t.Errorf("backoff after %d nothing: %s, want %dh", nothing, got, want)
		}
	}
	if got := (config.LoopConfig{Every: "2h"}).Next(now, 3).Sub(now); got != 2*time.Hour {
		t.Errorf("no backoff: %s", got)
	}
	at := config.LoopConfig{At: []string{"09:00", "14:00"}}
	if got := at.Next(now, 0); !got.Equal(time.Date(2026, 10, 24, 14, 0, 0, 0, time.Local)) {
		t.Errorf("at, same day: %s", got)
	}
	if got := at.Next(time.Date(2026, 10, 24, 14, 0, 0, 0, time.Local), 0); !got.Equal(time.Date(2026, 10, 25, 9, 0, 0, 0, time.Local)) {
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
	weekly := config.LoopConfig{At: []string{"01:15"}, Days: []string{"sat"}}
	twice := config.LoopConfig{At: []string{"01:15", "23:30"}, Days: []string{"mon", "thu"}}
	for _, c := range []struct {
		name string
		l    config.LoopConfig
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
		{"without days: tomorrow", config.LoopConfig{At: []string{"01:15"}}, day(24, 12, 0), day(25, 1, 15)},
	} {
		if got := c.l.Next(c.from, 0); !got.Equal(c.want) {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}

	if got := weekly.Schedule(); got != "at 01:15 on sat" {
		t.Errorf("schedule: %s", got)
	}
	if got := (config.LoopConfig{Prompt: "x", Every: "1h", Days: []string{"sat"}}).Problem(); got != "days needs at" {
		t.Errorf("days with every: %q", got)
	}

	// A template's days, your time; and your every drops the template's at and days.
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "hagos", "loops"), 0o755)
	write := func(name, s string) { os.WriteFile(filepath.Join(home, "hagos", name), []byte(s), 0o644) }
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
	cfg, err := config.Load(&git.Repo{Primary: t.TempDir(), Name: "myrepo"})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"your-time":  "at 01:15 on sat",
		"your-day":   "at 03:00 on sun",
		"your-every": "every 2h",
	} {
		if l := cfg.Loops[name]; l.Schedule() != want || l.Problem() != "" {
			t.Errorf("%s: %s, problem %q, want %s", name, l.Schedule(), l.Problem(), want)
		}
	}
}

func TestLoopAtBackoff(t *testing.T) {
	day := func(d, hour, minute int) time.Time { // October 2026: the 24th is a Saturday
		return time.Date(2026, 10, d, hour, minute, 0, 0, time.Local)
	}
	nightly := config.LoopConfig{At: []string{"03:15"}, Backoff: true}
	twice := config.LoopConfig{At: []string{"03:15", "15:15"}, Backoff: true}
	weekly := config.LoopConfig{At: []string{"03:15"}, Days: []string{"sat"}, Backoff: true}
	for _, c := range []struct {
		name    string
		l       config.LoopConfig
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
		{"without backoff", config.LoopConfig{At: []string{"03:15"}}, 3, day(5, 3, 15)},
	} {
		if got := c.l.Next(day(4, 3, 15), c.nothing); !got.Equal(c.want) {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

func TestLoopRoom(t *testing.T) {
	l := config.LoopConfig{MaxWaiting: 2}
	e := &Entry{}
	if !e.HasRoom(l) {
		t.Error("empty loop is full")
	}
	e.Runs = []*Run{{Branch: "a"}}
	if e.HasRoom(l) {
		t.Error("a busy run leaves room with max_open 1")
	}
	e.Runs[0].Free, e.Runs[0].PR, e.Runs[0].PROpen = true, "https://github.com/o/r/pull/1", true
	if !e.HasRoom(l) {
		t.Error("one open PR fills max_waiting 2")
	}
	e.Runs = append(e.Runs, &Run{Branch: "b", Free: true, PR: "https://github.com/o/r/pull/2", PROpen: true})
	if e.HasRoom(l) {
		t.Error("two open PRs leave room with max_waiting 2")
	}
	e.Runs[1].PROpen = false // merged
	if !e.HasRoom(l) {
		t.Error("a merged PR still counts")
	}
	e.Runs = append(e.Runs, &Run{Branch: "c"}, &Run{Branch: "d", Free: true, PR: "https://github.com/o/r/pull/3", PROpen: true})
	e.Asked = 2
	if !e.HasRoom(l) {
		t.Error("runs asked for by count wait for max_open and max_waiting")
	}
	e.Runs = append(e.Runs, &Run{Branch: "e", Starting: true})
	if e.HasRoom(l) {
		t.Error("an asked run starts while another run still starts")
	}
}

func TestLoopRunCount(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	l := config.LoopConfig{Every: "6h", Prompt: "Fix an issue."}
	l.SetOwn(true)
	d := Def{Repo: &git.Repo{Name: "myrepo", Primary: t.TempDir()}, Name: "issues", Loop: l}
	if _, err := RunNow(d, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := RunNow(d, 0); err != nil {
		t.Fatal(err)
	}
	e := Load().Loops[d.Key()]
	if e == nil || !e.Due || e.Asked != 3 {
		t.Fatalf("entry = %+v", e)
	}
}

func TestLoopClaim(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	root := t.TempDir()
	run := func(n string) *Run { return &Run{Branch: "you/" + n, Path: filepath.Join(root, n)} }
	a, b, c, done := run("loop-x-1130-0903"), run("loop-x-1130-0903-2"), run("loop-x-1130-0903-3"), run("loop-x-1129-0800")
	done.Free, done.Claim, done.Result = true, "Issue #1", "Result: nothing"
	for _, r := range []*Run{a, b, c} {
		if err := os.Mkdir(r.Path, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	if err := Update(func(st *State) { st.Entry("r/x").Runs = []*Run{a, b, c, done} }); err != nil {
		t.Fatal(err)
	}
	if key, others, err := ClaimWork(b.Path, "Issue #7"); err != nil || key != "r/x" || len(others) != 0 {
		t.Fatalf("first claim: %q %v %v", key, others, err)
	}
	if _, others, err := ClaimWork(a.Path, "Issue #9"); err != nil || len(others) != 1 || others[0].Claim != "Issue #7" {
		t.Fatalf("second claim: %v %v", others, err)
	}
	_, others, _ := ClaimWork(c.Path, "Issue #7")
	if len(others) != 2 || others[0].Claim != "Issue #7" || others[1].Claim != "Issue #9" {
		t.Errorf("third claim sees %v, want #7 then #9 (and not the finished run)", others)
	}
	if _, _, err := ClaimWork(filepath.Join(root, "other"), "Issue #2"); err == nil {
		t.Error("a worktree that is no loop run can claim")
	}

	// Claiming again replaces the line in the worktree.
	if _, _, err := ClaimWork(a.Path, "Issue #10"); err != nil || ReadClaim(a.Path) != "Issue #10" || ReadClaim(b.Path) != "Issue #7" {
		t.Errorf("in the worktrees: %q %q %v", ReadClaim(a.Path), ReadClaim(b.Path), err)
	}
}

// A run once is not in the state, but its claim is still shown.
func TestLoopClaimOnce(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	wt := filepath.Join(t.TempDir(), "loop-x-1130-0903-0a1b2c3d4e")
	if _, _, err := ClaimWork(wt, "Issue #3"); err == nil {
		t.Error("no error when the worktree is not there")
	}
	if err := os.Mkdir(wt, 0o755); err != nil {
		t.Fatal(err)
	}

	key, others, err := ClaimWork(wt, "Issue #3")

	if err != nil || key != "" || len(others) != 0 || ReadClaim(wt) != "Issue #3" {
		t.Errorf("claim: %q %v %v, in the worktree %q", key, others, err, ReadClaim(wt))
	}
}

func TestLoopRunName(t *testing.T) {
	root := t.TempDir()
	base := "loop-issues-1130-0903"
	if short, path := RunName(root, base, nil); short != base || path != filepath.Join(root, base) {
		t.Errorf("first run: %q %q", short, path)
	}
	runs := []*Run{{Branch: "you/" + base, Path: filepath.Join(root, base), Starting: true}} // no folder yet
	if short, _ := RunName(root, base, runs); short != base+"-2" {
		t.Errorf("second run in the same minute: %q", short)
	}
	if err := os.Mkdir(filepath.Join(root, base+"-2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if short, _ := RunName(root, base, runs); short != base+"-3" {
		t.Errorf("third run: %q", short)
	}
	if OfBranch("you/"+base+"-3") != "issues" || OfBranch("you/loop-x-1130-1130-0903") != "x-1130" {
		t.Error("OfBranch with a suffix")
	}
}

func TestLoopPrompt(t *testing.T) {
	d := Def{Repo: &git.Repo{Name: "myrepo"}, Name: "sentry", Loop: config.LoopConfig{Every: "2h", Prompt: "Fix the top Sentry issue.\n"}}
	e := &Entry{Runs: []*Run{{PR: "https://github.com/o/r/pull/7", PROpen: true, Free: true}}}
	hist := []Result{{Branch: "you/loop-sentry-1024-0800", Started: time.Date(2026, 10, 24, 8, 0, 0, 0, time.Local),
		Text: "Result: nothing\nMYAPP-2TC comes from an old app version."}}
	p, err := Prompt(d, e, hist)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Fix the top Sentry issue.\n\n---", `loop "sentry"`, "every 2h", "MYAPP-2TC comes from an old app version",
		"pull/7", ResultFile, "`hagos ship`", "hagos destroy"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt has no %q:\n%s", want, p)
		}
	}
	if !strings.Contains(p, "hagos loop claim") || strings.Contains(p, "Other runs of this loop") {
		t.Errorf("one run at a time must claim, and not hear about others:\n%s", p)
	}
	for _, other := range []*Entry{{Asked: 2}, {Runs: []*Run{{Branch: "you/loop-sentry-1024-0900"}}}} {
		if p, _ := Prompt(d, other, nil); !strings.Contains(p, "Other runs of this loop") {
			t.Errorf("runs at the same time are not told:\n%s", p)
		}
	}
	d.Loop.Ship = "draft"
	if p, _ := Prompt(d, e, hist); !strings.Contains(p, "`hagos ship --draft`") {
		t.Errorf("draft prompt:\n%s", p)
	}
	d.Loop.Ship = "false"
	if p, _ := Prompt(d, &Entry{}, nil); strings.Contains(p, "hagos ship") || !strings.Contains(p, "Result: report") {
		t.Errorf("report prompt:\n%s", p)
	}

	// The repo's autonomy caps ship: a draft under draft, a report under local.
	d.Loop.Ship = ""
	d.Cfg.Autonomy = "draft"
	if p, _ := Prompt(d, e, hist); !strings.Contains(p, "`hagos ship --draft`") || d.FreeAtMode() != "pr" {
		t.Errorf("autonomy = draft prompt:\n%s", p)
	}
	if p, _ := OncePrompt(d); !strings.Contains(p, "`hagos ship --draft`") || !strings.Contains(p, "hagos loop claim") {
		t.Errorf("autonomy = draft, run once:\n%s", p)
	}
	d.Cfg.Autonomy = "local"
	if p, _ := Prompt(d, &Entry{}, nil); strings.Contains(p, "hagos ship") || !strings.Contains(p, "Result: report") || d.FreeAtMode() != "idle" {
		t.Errorf("autonomy = local prompt (free_at %s):\n%s", d.FreeAtMode(), p)
	}
}

func TestLoopResults(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if k := ResultKind("Result: PR\nFixed it."); k != "pr" {
		t.Errorf("kind = %q", k)
	}
	if k := ResultKind("**Result: nothing**"); k != "nothing" {
		t.Errorf("kind = %q", k)
	}
	if s := ResultSummary("Result: pr\nFixed\nMYAPP-2TB."); s != "Fixed MYAPP-2TB." {
		t.Errorf("summary = %q", s)
	}

	wt := t.TempDir()
	os.MkdirAll(filepath.Join(wt, ".hagos"), 0o755)
	start := time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)
	run := &Run{Branch: "you/loop-sentry-1", Path: wt, Started: start, Result: "Result: pr\nfirst copy"}
	Update(func(st *State) { st.Entry("myrepo/sentry").Runs = []*Run{run} })
	SaveResult("myrepo/sentry", run, run.Result)
	SaveResult("myrepo/sentry", &Run{Branch: "you/loop-sentry-0", Started: start.Add(-time.Hour)}, "Result: nothing")

	// The destroy keeps the final result, in place of the first copy.
	os.WriteFile(filepath.Join(wt, ResultFile), []byte("Result: pr\nfinal\n"), 0o644)
	RunRemoved(wt)
	h := LoadHistory("myrepo/sentry")
	if len(h) != 2 || h[0].Text != "Result: pr\nfinal" || h[1].Branch != "you/loop-sentry-0" {
		t.Errorf("history = %+v", h)
	}
	if runs := Load().Loops["myrepo/sentry"].Runs; len(runs) != 0 {
		t.Errorf("run not dropped: %+v", runs)
	}

	old := time.Now().AddDate(0, -1, 0) // older than a week: only the last 20 stay
	for i := range loopHistoryMax + 5 {
		SaveResult("myrepo/deps", &Run{Branch: "b" + string(rune('a'+i)), Started: old.Add(time.Duration(i) * time.Hour)}, "Result: nothing")
	}
	if h := LoadHistory("myrepo/deps"); len(h) != loopHistoryMax || h[0].Branch != "b"+string(rune('a'+loopHistoryMax+4)) {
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
		dir := usage.ClaudeLogDir(wt)
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "s.jsonl"), []byte(logLine), 0o644)
	}
	e := &Entry{Runs: []*Run{{Path: "/wt/today", Started: now.Add(-time.Hour)}}}
	hist := []Result{
		{Path: "/wt/today", Started: now.Add(-time.Hour)}, // also still a run: counted once
		{Path: "/wt/monday", Started: now.Add(-5 * 24 * time.Hour)},
		{Path: "/wt/old", Started: now.Add(-8 * 24 * time.Hour)},
		{Branch: "no-path", Started: now},
	}
	today, week, ok := Cost(e, hist, usage.LoadCostCache(), now)
	if !ok || today != 15 || week != 30 {
		t.Errorf("cost = %v today, %v week, ok %v", today, week, ok)
	}
	if _, _, ok := Cost(&Entry{}, nil, usage.LoadCostCache(), now); ok {
		t.Error("no runs, but a cost")
	}
}

func TestLoopHistoryKeepsTheWeek(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	now := time.Now()
	for i := range 30 { // hourly: all within the week
		SaveResult("r/l", &Run{Branch: strconv.Itoa(i), Started: now.Add(-time.Duration(i) * time.Hour)}, "Result: nothing")
	}
	SaveResult("r/l", &Run{Branch: "old", Started: now.Add(-9 * 24 * time.Hour)}, "Result: nothing")
	h := LoadHistory("r/l")
	if len(h) != 30 || h[0].Branch != "0" {
		t.Errorf("kept %d, first %s", len(h), h[0].Branch)
	}
}

func TestLoopMachine(t *testing.T) {
	t.Setenv("HAGOS_MACHINE", "vm-2")
	cfg := config.Default()
	cfg.Machines = map[string]config.MachineConfig{
		"vm-1": {Group: "hetzner"}, "vm-2": {Group: "hetzner"}, "vm-3": {Group: "hetzner", Repos: []string{"other"}},
		"mac": {},
	}
	def := func(machine, defaultMachine string, own bool) Def {
		c := cfg
		c.DefaultMachine = defaultMachine
		l := config.LoopConfig{Machine: machine}
		l.SetHome(true)
		l.SetOwn(own)
		return Def{Repo: &git.Repo{Name: "myrepo", Primary: "/x"}, Cfg: c, Name: "sentry", Loop: l}
	}
	cases := []struct {
		d     Def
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
		name, here, problem := c.d.Machine()
		if name != c.name || here != c.here || (problem != "") != c.wrong {
			t.Errorf("%d: %q here=%v problem=%q", i, name, here, problem)
		}
	}

	// A group: always the same machine for a loop, never one that does not
	// take the repo, and the loops spread over the group.
	picked := map[string]bool{}
	for _, loopName := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		d := def("hetzner", "", false)
		d.Name = loopName
		name, here, problem := d.Machine()
		again, _, _ := d.Machine()
		if problem != "" || name != again || name == "vm-3" || here != (name == "vm-2") {
			t.Errorf("%s: %q, then %q, here=%v, problem=%q", loopName, name, again, here, problem)
		}
		picked[name] = true
	}
	if len(picked) != 2 {
		t.Errorf("8 loops all went to %v", picked)
	}
	d := def("hetzner", "", false)
	d.Repo.Name = "work"
	d.Cfg.Machines = map[string]config.MachineConfig{"vm-3": {Group: "hetzner", Repos: []string{"other"}}}
	if _, _, problem := d.Machine(); problem == "" {
		t.Error("no problem when no machine of the group takes the repo")
	}

	missing := def("", "", true)
	missing.Repo = &git.Repo{Name: "myrepo"}
	missing.Loop.Prompt, missing.Loop.Every = "x", "1h"
	if p := missing.Problem(); !strings.Contains(p, "not in") {
		t.Errorf("repo not here: %q", p)
	}
	if def("", "", false).Problem() != "no prompt" {
		t.Error("a loop without a prompt has no problem")
	}
}

func TestLoopReports(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	l := config.LoopConfig{MaxWaiting: 2}
	run := &Run{Branch: "you/loop-ux-1024-0900", Path: "/wt/ux", Free: true, Result: "**Result: report**\nThree things."}
	e := &Entry{Runs: []*Run{run, {Branch: "b", Free: true, PR: "https://github.com/o/r/pull/1", PROpen: true}}}
	if !run.Unread() || !run.Waiting() || e.HasRoom(l) {
		t.Error("an unread report and an open PR leave room with max_waiting 2")
	}
	Update(func(st *State) { st.Loops["r/ux"] = e })

	if n := MarkRead(func(key string, _ *Run) bool { return key == "r/other" }); n != 0 {
		t.Errorf("read %d of another loop", n)
	}
	MarkReadAt("/wt/ux")
	got := Load().RunAt("/wt/ux")
	if got == nil || got.Unread() || got.Read.IsZero() || !got.Report() {
		t.Fatalf("not read: %+v", got)
	}
	if !Load().Loops["r/ux"].HasRoom(l) {
		t.Error("a read report still counts")
	}
	if n := MarkRead(func(string, *Run) bool { return true }); n != 0 {
		t.Errorf("read again: %d", n)
	}

	withPR := &Run{PR: "https://github.com/o/r/pull/2", Result: "Result: report"}
	if withPR.Report() {
		t.Error("a run with a PR is no report")
	}
	if OfBranch("you/loop-ux-fixes-1024-0900") != "ux-fixes" || OfBranch("loop-a-1024-0900") != "a" || OfBranch("you/eng-123") != "" {
		t.Error("OfBranch")
	}
}

// The watch service removes a report's worktree a day after you read it, but
// not one where the agent did more work after the report.
func TestLoopRemovesReadReports(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HAGOS_MACHINE", "")
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "hagos"), 0o755); err != nil {
		t.Fatal(err)
	}
	text := "[repos.myrepo.loops.ux]\nprompt = \"x\"\nevery = \"24h\"\n"
	if err := os.WriteFile(filepath.Join(home, "hagos", "config.toml"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}

	repo := filepath.Join(t.TempDir(), "myrepo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(repo, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.RepoPaths, cfg.ReposDirs = []string{repo}, nil // not your own repos

	dayAgo := time.Now().Add(-25 * time.Hour)
	report := func(name string, read time.Time) *Run {
		return &Run{Branch: "you/" + name, Path: filepath.Join(t.TempDir(), name), Started: dayAgo, Free: true, Result: "Result: report\nx", Read: read}
	}
	runs := []*Run{report("old", dayAgo), report("worked", dayAgo), report("shipped", dayAgo), report("fresh", time.Now()), report("unread", time.Time{})}
	for _, run := range runs {
		if err := os.MkdirAll(run.Path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	defs, errs := (&Finder{Cfg: cfg}).Defs(nil)
	if len(defs) != 1 || len(errs) != 0 {
		t.Fatalf("loops = %v, %v", defs, errs)
	}
	Update(func(st *State) {
		st.Loops[defs[0].Key()] = &Entry{Next: time.Now().Add(time.Hour), Schedule: defs[0].Loop.Schedule() + fmt.Sprintf(" backoff=%v", defs[0].Loop.Backoff), Runs: runs}
	})

	var asked, removed []string
	lr := NewRunner(cfg, RunnerDeps{
		FindPR: func(worktree, _ string) *PRInfo {
			if filepath.Base(worktree) == "shipped" {
				return &PRInfo{URL: "https://github.com/o/r/pull/381", State: "OPEN"}
			}
			return nil
		},
		HasWork: func(worktree string) bool {
			asked = append(asked, filepath.Base(worktree))
			return filepath.Base(worktree) == "worked"
		},
		StartDestroy: func(_, _ string, args []string, _ string) error {
			removed = append(removed, filepath.Base(args[1]))
			return nil
		},
	})
	lr.Tick(nil, nil)
	lr.Tick(nil, nil) // seconds later: git is not asked again

	if fmt.Sprint(removed) != "[old]" {
		t.Errorf("removed %v, want only old", removed)
	}
	if fmt.Sprint(asked) != "[old worked shipped]" {
		t.Errorf("asked git about %v", asked)
	}
	if run := Load().RunAt(runs[2].Path); run == nil || !run.OpenPR() || run.Report() {
		t.Errorf("shipped = %+v, want a run with an open PR", run)
	}
}

func TestLoopAddRemove(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "hagos"), 0o755)
	path := filepath.Join(home, "hagos", "config.toml")
	orig := `harness = "claude"

[repos.myrepo]
harness = "codex"

# other
[repos.other]
harness = "claude"
`
	os.WriteFile(path, []byte(orig), 0o644)
	repo := t.TempDir()
	os.WriteFile(filepath.Join(repo, ".hagos.toml"), []byte(`
[loops.ux]
every = "24h"
prompt = "Improve the UX."
`), 0o644)
	r := &git.Repo{Primary: repo, Name: "myrepo"}
	read := func() string { b, _ := os.ReadFile(path); return string(b) }
	isOn := func() bool {
		cfg, err := config.Load(r)
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Loops["ux"].IsOn()
	}

	if _, err := Turn(r, "ux", true, false); err != nil {
		t.Fatal(err)
	}
	if !isOn() || !strings.Contains(read(), "harness = \"codex\"\n\n[repos.myrepo.loops.ux]\non = true\n\n# other\n[repos.other]") {
		t.Errorf("add:\n%s", read())
	}
	if _, err := Turn(r, "ux", true, false); err != nil { // already on: no change
		t.Fatal(err)
	}
	if _, err := Turn(r, "ux", false, false); err != nil {
		t.Fatal(err)
	}
	if isOn() || read() != orig {
		t.Errorf("remove:\n%s", read())
	}

	// Your own keys stay when you turn it on, and remove asks before it drops them.
	os.WriteFile(path, []byte(orig+"\n[repos.myrepo.loops.ux]\non = false\nmax_open = 2\n"), 0o644)
	if _, err := Turn(r, "ux", true, false); err != nil {
		t.Fatal(err)
	}
	if !isOn() || !strings.Contains(read(), "[repos.myrepo.loops.ux]\non = true\nmax_open = 2\n") {
		t.Errorf("add over on = false:\n%s", read())
	}
	if _, err := Turn(r, "ux", false, false); err == nil || !strings.Contains(err.Error(), "max_open") {
		t.Errorf("remove without force: %v", err)
	}
	if _, err := Turn(r, "ux", false, true); err != nil || isOn() || strings.Contains(read(), "loops") {
		t.Errorf("remove force: %v\n%s", err, read())
	}

	if _, err := Turn(r, "deps", true, false); err == nil || !strings.Contains(err.Error(), "it has ux") {
		t.Errorf("unknown loop: %v", err)
	}
}

// A repo with a file of its own in ~/.config/hagos/repos gets its loops there.
func TestLoopAddRemoveRepoFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "hagos", "repos"), 0o755)
	os.WriteFile(filepath.Join(home, "hagos", "config.toml"), []byte("harness = \"claude\"\n"), 0o644)
	path := filepath.Join(home, "hagos", "repos", "myrepo.toml")
	orig := "harness = \"codex\"\n"
	os.WriteFile(path, []byte(orig), 0o644)
	repo := t.TempDir()
	os.WriteFile(filepath.Join(repo, ".hagos.toml"), []byte("[loops.ux]\nevery = \"24h\"\nprompt = \"Improve the UX.\"\n"), 0o644)
	r := &git.Repo{Primary: repo, Name: "myrepo"}
	read := func() string { b, _ := os.ReadFile(path); return string(b) }

	if _, err := Turn(r, "ux", true, false); err != nil {
		t.Fatal(err)
	}
	if read() != orig+"\n[loops.ux]\non = true\n" {
		t.Errorf("add:\n%s", read())
	}
	if names := RepoNames(); len(names) != 1 || names[0] != "myrepo" {
		t.Errorf("RepoNames = %v", names)
	}
	if _, err := Turn(r, "ux", false, false); err != nil {
		t.Fatal(err)
	}
	if read() != orig {
		t.Errorf("remove:\n%q", read())
	}

	// A new repo gets a file of its own, with no blank first line.
	r.Name = "new.repo"
	path = filepath.Join(home, "hagos", "repos", "new.repo.toml")
	if _, err := Turn(r, "ux", true, false); err != nil {
		t.Fatal(err)
	}
	if read() != "[loops.ux]\non = true\n" {
		t.Errorf("new:\n%q", read())
	}
	cfg, err := config.Load(r)
	if err != nil || !cfg.Loops["ux"].IsOn() {
		t.Errorf("new: loop ux is not on (%v)", err)
	}
	// Remove asks first when the table sets more, naming it as in the file.
	os.WriteFile(path, []byte("[loops.ux]\non = true\nevery = \"1h\"\n"), 0o644)
	if _, err := Turn(r, "ux", false, false); err == nil || !strings.Contains(err.Error(), "[loops.ux] in") {
		t.Errorf("remove with more keys: %v", err)
	}
}

func TestLoopTemplate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "hagos", "loops"), 0o755)
	write := func(name, s string) { os.WriteFile(filepath.Join(home, "hagos", name), []byte(s), 0o644) }
	write("loops/ux.md", "+++\nevery = \"72h\"\nmax_waiting = 1\nbackoff = true\nship = \"draft\"\nmodel = \"opus\"\neffort = \"high\"\ncheck = \"gh issue list | grep -q .\"\n+++\nImprove the UX.\n")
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
	os.WriteFile(filepath.Join(repo, ".hagos.toml"), []byte("[loops.ux]\nevery = \"24h\"\nmax_waiting = 2\n"), 0o644)

	r := &git.Repo{Primary: repo, Name: "myrepo"}
	cfg, err := config.Load(r)
	if err != nil {
		t.Fatal(err)
	}
	// The template is the default, the repo file wins over it, your config over both.
	l := cfg.Loops["ux"]
	if l.Every != "24h" || l.MaxWaiting != 2 || l.Backoff || l.Ship != "draft" || l.Check != "gh issue list | grep -q ." || l.Problem() != "" {
		t.Errorf("ux = %+v, problem %q", l, l.Problem())
	}
	// The run gets the loop's model and effort, like --model and --effort.
	if got := strings.Join(l.AgentArgs(), " "); got != "--model claude-fable-5-2 --effort high" {
		t.Errorf("AgentArgs = %q", got)
	}
	p, err := Prompt(Def{Repo: r, Name: "ux", Loop: l}, &Entry{}, nil)
	if err != nil || !strings.HasPrefix(p, "Improve the UX.\n") || strings.Contains(p, "+++") {
		t.Errorf("prompt %v:\n%s", err, p)
	}
	if p := cfg.Loops["bad"].Problem(); !strings.Contains(p, "prompt belongs in the config") {
		t.Errorf("bad template: %q", p)
	}

	for in, want := range map[string][2]string{
		"+++\na = 1\n+++\nhi\n": {"a = 1\n", "hi\n"},
		"no front\n+++\n":       {"", "no front\n+++\n"},
		"+++\nnever closed\n":   {"", "+++\nnever closed\n"},
	} {
		if f, b := config.SplitFrontMatter(in); f != want[0] || b != want[1] {
			t.Errorf("SplitFrontMatter(%q) = %q, %q", in, f, b)
		}
	}
}

// harness in a loop: the config wins over the template, home over the repo
// file.
func TestLoopHarnessLayers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "hagos", "loops"), 0o755)
	write := func(name, s string) { os.WriteFile(filepath.Join(home, "hagos", name), []byte(s), 0o644) }
	write("loops/ux.md", "+++\nevery = \"72h\"\nharness = \"codex\"\n+++\nImprove the UX.\n")
	write("config.toml", `
[repos.myrepo.loops.ux]
prompt_file = "loops/ux.md"
harness = "claude"

[repos.myrepo.loops.home]
every = "1h"
prompt = "x"
harness = "pi"
`)
	repo := t.TempDir()
	os.WriteFile(filepath.Join(repo, ".hagos.toml"), []byte("[loops.home]\nharness = \"codex\"\n"), 0o644)
	cfg, err := config.Load(&git.Repo{Primary: repo, Name: "myrepo"})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"ux": "claude-code", "home": "pi-coding-agent"} {
		if got := cfg.Loops[name].HarnessName(); got != want {
			t.Errorf("%s: harness %q, want %q", name, got, want)
		}
	}
}

// every and at are one choice, so setting one in a config replaces the
// template's other.
func TestLoopTemplateSchedule(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "hagos", "loops"), 0o755)
	write := func(name, s string) { os.WriteFile(filepath.Join(home, "hagos", name), []byte(s), 0o644) }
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
	cfg, err := config.Load(&git.Repo{Primary: repo, Name: "myrepo"})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"config-at":     "at 01:15, 13:15",
		"config-every":  "every 2h",
		"template-only": "every 6h",
	} {
		l := cfg.Loops[name]
		if got := l.Schedule(); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
		if l.Every != "" && len(l.At) > 0 {
			t.Errorf("%s has both every and at: %+v", name, l)
		}
	}

	// In the repo's .hagos.toml it is the same.
	os.WriteFile(filepath.Join(repo, ".hagos.toml"), []byte("[loops.team]\nprompt_file = \"loops/every.md\"\nat = [\"09:00\"]\n"), 0o644)
	if cfg, err = config.Load(&git.Repo{Primary: repo, Name: "myrepo"}); err != nil {
		t.Fatal(err)
	}
	if got := cfg.Loops["team"].Schedule(); got != "at 09:00" {
		t.Errorf("team: %s", got)
	}
}

func TestLoopAddTemplate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "hagos", "loops"), 0o755)
	path := filepath.Join(home, "hagos", "config.toml")
	os.WriteFile(filepath.Join(home, "hagos", "loops", "deps.md"), []byte("+++\nevery = \"24h\"\n+++\nUpgrade the deps.\n"), 0o644)
	orig := "[repos.myrepo]\nharness = \"codex\"\n"
	os.WriteFile(path, []byte(orig), 0o644)
	r := &git.Repo{Primary: t.TempDir(), Name: "myrepo"}
	read := func() string { b, _ := os.ReadFile(path); return string(b) }

	if _, err := Turn(r, "deps", true, false); err != nil {
		t.Fatal(err)
	}
	cfg, _ := config.Load(r)
	if l := cfg.Loops["deps"]; !l.IsOn() || l.Every != "24h" || read() != orig+"\n[repos.myrepo.loops.deps]\nprompt_file = \"loops/deps.md\"\n" {
		t.Errorf("add: %+v\n%s", l, read())
	}
	// Only the template's own prompt_file: remove does not ask.
	if _, err := Turn(r, "deps", false, false); err != nil || read() != orig {
		t.Errorf("remove: %v\n%s", err, read())
	}
	if _, err := Turn(r, "ux", true, false); err == nil || !strings.Contains(err.Error(), "templates in") || !strings.Contains(err.Error(), "deps") {
		t.Errorf("unknown: %v", err)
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
		err := CheckTemplate(ExtractTemplate(in))
		if (want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), want)) {
			t.Errorf("CheckTemplate(%q) = %v, want %q", in, err, want)
		}
	}
}

func TestLoopStartArgs(t *testing.T) {
	s := Start{Def: Def{Name: "ux", Repo: &git.Repo{Name: "myapp", Primary: "/dev/myapp"}, Loop: config.LoopConfig{Model: "opus"}},
		Run: &Run{Branch: "you/loop-ux-1025-1415-2"}, Prompt: "Fix the UX."}
	got := strings.Join(s.Args("work"), " ")
	if want := "--repo /dev/myapp --on local -b loop-ux-1025-1415-2 --no-ship --label loop=myapp/ux --model opus --session work -- Fix the UX."; got != want {
		t.Errorf("args:\n got %s\nwant %s", got, want)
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
hagos: prepare failed: pnpm run manage migrate up: exit status 1
The worktree is left at ~/x/.worktrees/loop-ux-1103-0543; remove it with: hagos destroy loop-ux-1103-0543`
	why, out := config.StartError(log)
	if why != "prepare failed: pnpm run manage migrate up: exit status 1" {
		t.Errorf("why: %q", why)
	}
	if !strings.Contains(out, `role "faktura" does not exist`) || strings.Contains(out, "hagos:") {
		t.Errorf("out: %q", out)
	}
	if why, out := config.StartError("zsh: command not found: Hagos"); why != "zsh: command not found: Hagos" || out != "" {
		t.Errorf("no Hagos line: %q, %q", why, out)
	}
}

func TestLoopPausedSince(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	d := Def{Repo: &git.Repo{Name: "r"}, Name: "ux"}
	now := time.Now()
	if got := (&Entry{Paused: true}).PausedSince(now); got != "paused" {
		t.Errorf("paused before Hagos kept the time: %q", got)
	}
	Pause(d, true)
	e := Load().Loops["r/ux"]
	if !e.Paused || e.PausedAt.IsZero() || e.PausedSince(now) != "paused since "+e.PausedAt.Format("15:04") {
		t.Fatalf("paused today: %+v, %q", e, e.PausedSince(now))
	}
	at := e.PausedAt
	Pause(d, true)
	if !Load().Loops["r/ux"].PausedAt.Equal(at) {
		t.Error("pausing again moved the time")
	}
	if got := e.PausedSince(now.AddDate(0, 0, 3)); got != "paused since "+at.Format("Jan 2") {
		t.Errorf("days later: %q", got)
	}
	Pause(d, false)
	if e := Load().Loops["r/ux"]; e.Paused || !e.PausedAt.IsZero() {
		t.Errorf("resumed: %+v", e)
	}
}

func TestLoopOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "hagos", "loops"), 0o755)
	path := filepath.Join(home, "hagos", "config.toml")
	os.WriteFile(filepath.Join(home, "hagos", "loops", "audit.md"), []byte("+++\nevery = \"24h\"\nship = false\nmodel = \"opus\"\n+++\nAudit the deps.\n"), 0o644)
	dev := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", filepath.Join(dev, "myrepo")).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	orig := fmt.Sprintf("repos_dirs = [%q]\n\n[repos.myrepo.loops.test]\nevery = \"1h\"\nprompt = \"Test.\"\non = false\n", dev)
	os.WriteFile(path, []byte(orig), 0o644)
	r, rerr := git.Find(filepath.Join(dev, "myrepo"))
	if rerr != nil {
		t.Fatal(rerr)
	}
	now := time.Date(2026, 11, 13, 9, 5, 0, 0, time.Local)

	d, err := OnceLoop(r, "audit")
	if err != nil {
		t.Fatal(err)
	}
	args, err := OnceArgs(d, now)
	if err != nil {
		t.Fatal(err)
	}
	prompt := args[len(args)-1]
	if got := strings.Join(args[:len(args)-1], " "); got != "--repo myrepo -b "+args[3]+" --no-ship --label loop=myrepo/audit --model opus --" {
		t.Errorf("args: %s", got)
	}
	again, err := OnceArgs(d, now)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(args[3], "loop-audit-1113-0905-") || OfBranch(args[3]) != "audit" || args[3] == again[3] {
		t.Errorf("one-off runs in the same minute need their own loop branches: %q, %q", args[3], again[3])
	}
	if !strings.HasPrefix(prompt, "Audit the deps.\n\n---\n") || !strings.Contains(prompt, "change no code") || strings.Contains(prompt, ResultFile) {
		t.Errorf("prompt: %s", prompt)
	}

	// A loop of the repo that is off runs once with its own prompt.
	d, err = OnceLoop(r, "test")
	if err != nil {
		t.Fatal(err)
	}
	if args, _ := OnceArgs(d, now); !strings.HasPrefix(args[len(args)-1], "Test.") || !strings.Contains(args[len(args)-1], "`hagos ship`") {
		t.Errorf("off loop: %q", args)
	}

	// A repo outside repos_dirs is not found by name, so it gets its path.
	other := &git.Repo{Primary: t.TempDir(), Name: "myrepo"}
	if d, err = OnceLoop(other, "audit"); err != nil {
		t.Fatal(err)
	}
	if args, _ := OnceArgs(d, now); args[1] != other.Primary {
		t.Errorf("outside repos_dirs: %q", args[:2])
	}

	// The phone sends any name: it must not reach outside loops/.
	if _, err := OnceLoop(r, "../audit"); err == nil || !strings.Contains(err.Error(), "not a loop name") {
		t.Errorf("../audit: %v", err)
	}
	if _, err := OnceLoop(r, "nope"); err == nil || !strings.Contains(err.Error(), "the templates are audit") {
		t.Errorf("unknown: %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != orig {
		t.Errorf("config changed:\n%s", b)
	}
}

func TestSaveAndCheckNewLoopTemplate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	repo := t.TempDir()
	os.WriteFile(filepath.Join(repo, ".hagos.toml"), []byte("[loops.team]\nevery = \"24h\"\nprompt = \"x\"\n"), 0o644)
	r := &git.Repo{Primary: repo, Name: "myrepo"}
	helper := func(config.Config) string { return "claude" }

	for name, want := range map[string]string{"Bad Name": "cannot be the name", "": "cannot be the name", "team": "already has a loop"} {
		if err := CheckNew(r, name, helper); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("CheckNew(%q) = %v, want %q", name, err, want)
		}
	}

	text := "+++\nevery = \"24h\"\n+++\nHi.\n"
	if _, err := SaveTemplate("ux", text); err != nil {
		t.Fatal(err)
	}
	if _, err := SaveTemplate("ux", "other"); err == nil || !strings.Contains(err.Error(), "already") {
		t.Errorf("a second save = %v, want it to keep the first", err)
	}
	if data, _ := os.ReadFile(TemplatePath("ux")); string(data) != text {
		t.Errorf("template = %q", data)
	}
	if err := CheckNew(r, "ux", helper); err == nil || !strings.Contains(err.Error(), "template called ux") {
		t.Errorf("CheckNew(ux) = %v", err)
	}
}
