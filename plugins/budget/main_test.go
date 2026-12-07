package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// fake is agentctl: its plan limits and its loops. pause and resume change
// the loops, as agentctl does.
type fake struct {
	limits    []planLimits
	loops     []loop
	pauseErr  map[string]error // by loop key, for pause and resume
	limitsErr error
	calls     []string // "pause app/a", "resume app/a"
	notified  []string // the JSON agentctl notify got
	notifyErr error
}

func (f *fake) world() *world {
	return &world{run: func(ctx context.Context, stdin, name string, args ...string) (string, error) {
		switch {
		case args[0] == "notify":
			if f.notifyErr != nil {
				return "", f.notifyErr
			}
			f.notified = append(f.notified, stdin)
			return "", nil
		case args[0] == "usage":
			if f.limitsErr != nil {
				return "", f.limitsErr
			}
			data, _ := json.Marshal(map[string]any{"limits": f.limits, "days": []any{}})
			return string(data), nil
		case args[0] == "loop" && args[1] == "list":
			data, _ := json.Marshal(f.loops)
			return string(data), nil
		case args[0] == "loop" && (args[1] == "pause" || args[1] == "resume"):
			f.calls = append(f.calls, args[1]+" "+args[2])
			if err := f.pauseErr[args[2]]; err != nil {
				return "", err
			}
			for i := range f.loops {
				if f.loops[i].Key == args[2] {
					f.loops[i].Paused = args[1] == "pause"
					return "", nil
				}
			}
			return "", errors.New("no loop called " + args[2])
		}
		return "", errors.New("unexpected " + name + " " + strings.Join(args, " "))
	}}
}

func setup(t *testing.T) {
	t.Helper()
	t.Setenv("AGENTCTL_PLUGIN_STATE", t.TempDir())
	t.Setenv("AGENTCTL_PLUGIN_CONFIG", "")
}

var now = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func claude(fiveHour, week float64) []planLimits {
	return []planLimits{{Tool: "claude-code", Windows: []planWindow{
		{Name: "5h", Used: fiveHour, ResetsAt: now.Add(2 * time.Hour)},
		{Name: "7d", Used: week, ResetsAt: now.Add(72 * time.Hour)},
	}}}
}

func someLoops() []loop {
	return []loop{
		{Key: "app/sentry", On: true, CanRun: true},
		{Key: "app/issues", On: true, CanRun: true, Paused: true}, // you paused it
		{Key: "app/off", CanRun: false},
		{Key: "lib/vm", On: true, CanRun: false}, // another machine runs it
	}
}

func cfg80() config { c, _ := loadConfig(); return c }

func roundAt(t *testing.T, f *fake, cfg config, at time.Time) string {
	t.Helper()
	var log bytes.Buffer
	r := &round{w: f.world(), cfg: cfg, log: &log}
	if err := r.run(context.Background(), at); err != nil {
		t.Fatal(err)
	}
	return log.String()
}

func pausedKeys(f *fake) []string {
	var keys []string
	for _, l := range f.loops {
		if l.Paused {
			keys = append(keys, l.Key)
		}
	}
	return keys
}

// A full limit pauses the loops this machine runs, and only those. When
// it resets, it resumes the one it paused, not the one you paused.
func TestPausesAndResumesOnlyItsOwn(t *testing.T) {
	setup(t)
	f := &fake{limits: claude(85, 40), loops: someLoops()}
	log := roundAt(t, f, cfg80(), now)
	if !slices.Equal(f.calls, []string{"pause app/sentry"}) {
		t.Fatalf("calls = %v", f.calls)
	}
	if !strings.Contains(log, "app/sentry: paused it (claude-code 5h at 85% until 14:00)") {
		t.Errorf("log = %q", log)
	}

	// Still full: nothing new.
	f.calls = nil
	roundAt(t, f, cfg80(), now.Add(time.Minute))
	if len(f.calls) != 0 {
		t.Fatalf("calls = %v", f.calls)
	}

	// The 5 hour limit reset: the agent has not run since, so the number
	// is old, but the reset time has passed.
	log = roundAt(t, f, cfg80(), now.Add(2*time.Hour))
	if !slices.Equal(f.calls, []string{"resume app/sentry"}) {
		t.Fatalf("calls = %v", f.calls)
	}
	if !slices.Equal(pausedKeys(f), []string{"app/issues"}) {
		t.Errorf("paused = %v, want only the one you paused", pausedKeys(f))
	}
	if !strings.Contains(log, "app/sentry: resumed it") {
		t.Errorf("log = %q", log)
	}
	st, _ := loadState()
	if len(st.Paused) != 0 {
		t.Errorf("state = %v", st.Paused)
	}
}

func TestWeekLimitCounts(t *testing.T) {
	setup(t)
	f := &fake{limits: claude(10, 80), loops: someLoops()}
	roundAt(t, f, cfg80(), now)
	if !slices.Equal(f.calls, []string{"pause app/sentry"}) {
		t.Fatalf("calls = %v", f.calls)
	}
}

func TestUnderLimitDoesNothing(t *testing.T) {
	setup(t)
	f := &fake{limits: claude(79.9, 50), loops: someLoops()}
	if log := roundAt(t, f, cfg80(), now); log != "" || len(f.calls) != 0 {
		t.Fatalf("calls = %v, log = %q", f.calls, log)
	}
}

// Only the tools in tools count, Claude Code by default: a full Codex plan
// does not pause loops that run Claude.
func TestOnlyToolsCount(t *testing.T) {
	setup(t)
	limits := append(claude(10, 10), planLimits{Tool: "codex", Plan: "plus", Windows: []planWindow{{Name: "5h", Used: 99}}})
	f := &fake{limits: limits, loops: someLoops()}
	roundAt(t, f, cfg80(), now)
	if len(f.calls) != 0 {
		t.Fatalf("calls = %v", f.calls)
	}
	t.Setenv("AGENTCTL_PLUGIN_CONFIG", `{"tools":["claude-code", " codex ", "codex"]}`)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cfg.Tools, []string{"claude-code", "codex"}) {
		t.Errorf("tools = %v", cfg.Tools)
	}
	log := roundAt(t, f, cfg, now)
	if !slices.Equal(f.calls, []string{"pause app/sentry"}) {
		t.Fatalf("calls = %v", f.calls)
	}
	if !strings.Contains(log, "(codex (plus) 5h at 99%)") {
		t.Errorf("log = %q", log)
	}
}

// You resume a loop it paused while the limit is full: it does not pause
// it again until the limit has been under pause_at.
func TestYourResumeWins(t *testing.T) {
	setup(t)
	f := &fake{limits: claude(90, 10), loops: someLoops()}
	roundAt(t, f, cfg80(), now)
	f.loops[0].Paused = false // agentctl loop resume app/sentry
	f.calls = nil
	log := roundAt(t, f, cfg80(), now.Add(time.Minute))
	if len(f.calls) != 0 {
		t.Fatalf("calls = %v", f.calls)
	}
	if !strings.Contains(log, "you resumed it") {
		t.Errorf("log = %q", log)
	}
	roundAt(t, f, cfg80(), now.Add(2*time.Minute))
	if len(f.calls) != 0 {
		t.Fatalf("paused it again: %v", f.calls)
	}
	// The limit reset, and later filled up again: now it pauses.
	roundAt(t, f, cfg80(), now.Add(3*time.Hour))
	f.limits = claude(95, 10)
	f.limits[0].Windows[0].ResetsAt = now.Add(5 * time.Hour)
	roundAt(t, f, cfg80(), now.Add(4*time.Hour))
	if !slices.Equal(f.calls, []string{"pause app/sentry"}) {
		t.Fatalf("calls = %v", f.calls)
	}
}

// A pause that fails is not kept as its own: it would later resume a loop
// you paused.
func TestPauseFails(t *testing.T) {
	setup(t)
	f := &fake{limits: claude(90, 10), loops: someLoops(), pauseErr: map[string]error{"app/sentry": errors.New("locked")}}
	log := roundAt(t, f, cfg80(), now)
	if !strings.Contains(log, "app/sentry: could not pause it: locked") {
		t.Errorf("log = %q", log)
	}
	st, _ := loadState()
	if len(st.Paused) != 0 {
		t.Errorf("state = %v", st.Paused)
	}
}

// A resume that fails is tried again next round.
func TestResumeFailsTriesAgain(t *testing.T) {
	setup(t)
	f := &fake{limits: claude(90, 10), loops: someLoops()}
	roundAt(t, f, cfg80(), now)
	f.limits = claude(5, 10)
	f.pauseErr = map[string]error{"app/sentry": errors.New("locked")}
	log := roundAt(t, f, cfg80(), now.Add(time.Minute))
	if !strings.Contains(log, "app/sentry: could not resume it: locked") {
		t.Errorf("log = %q", log)
	}
	f.pauseErr = nil
	f.calls = nil
	roundAt(t, f, cfg80(), now.Add(2*time.Minute))
	if !slices.Equal(f.calls, []string{"resume app/sentry"}) || len(pausedKeys(f)) != 1 {
		t.Fatalf("calls = %v, paused = %v", f.calls, pausedKeys(f))
	}
}

// A loop it paused that is gone from loop list (a config it cannot read
// for now) is kept, and resumed when it is back; after a month it is
// forgotten.
func TestMissingLoop(t *testing.T) {
	setup(t)
	f := &fake{limits: claude(90, 10), loops: someLoops()}
	roundAt(t, f, cfg80(), now)
	saved := f.loops
	f.loops = nil
	f.limits = claude(5, 10)
	if log := roundAt(t, f, cfg80(), now.Add(time.Hour)); log != "" {
		t.Errorf("log = %q, want nothing each round", log)
	}
	var out bytes.Buffer
	if err := check(context.Background(), f.world(), cfg80(), &out, now.Add(time.Hour)); err != nil || !strings.Contains(out.String(), "app/sentry: not in agentctl loop list") {
		t.Errorf("check = %q, %v", out.String(), err)
	}
	f.loops = saved
	roundAt(t, f, cfg80(), now.Add(2*time.Hour))
	if !slices.Equal(f.calls, []string{"pause app/sentry", "resume app/sentry"}) {
		t.Fatalf("calls = %v", f.calls)
	}

	f.limits = claude(90, 10)
	roundAt(t, f, cfg80(), now.Add(3*time.Hour))
	f.loops, f.limits = nil, claude(5, 10)
	roundAt(t, f, cfg80(), now.Add(3*time.Hour+goneAfter+time.Minute))
	st, _ := loadState()
	if len(st.Paused) != 0 {
		t.Errorf("state = %v", st.Paused)
	}
}

// A state file it cannot read stops the round: a fresh start would forget
// the loops it paused.
func TestBadState(t *testing.T) {
	setup(t)
	if err := os.WriteFile(stateFile(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fake{limits: claude(90, 10), loops: someLoops()}
	r := &round{w: f.world(), cfg: cfg80(), log: &bytes.Buffer{}}
	if err := r.run(context.Background(), now); err == nil || !strings.Contains(err.Error(), "state.json") {
		t.Fatalf("err = %v", err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("calls = %v", f.calls)
	}
}

func TestUsageFails(t *testing.T) {
	setup(t)
	f := &fake{limitsErr: errors.New("agentctl usage: boom"), loops: someLoops()}
	r := &round{w: f.world(), cfg: cfg80(), log: &bytes.Buffer{}}
	if err := r.run(context.Background(), now); err == nil {
		t.Fatal("no error")
	}
	if len(f.calls) != 0 {
		t.Fatalf("calls = %v", f.calls)
	}
}

func TestCheckChangesNothing(t *testing.T) {
	setup(t)
	f := &fake{limits: claude(90, 10), loops: someLoops()}
	var out bytes.Buffer
	if err := check(context.Background(), f.world(), cfg80(), &out, now); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("calls = %v", f.calls)
	}
	for _, want := range []string{"claude-code 5h: 90%", "(full)", "app/sentry: would pause it"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("out = %q, want %q", out.String(), want)
		}
	}
	if _, err := os.Stat(stateFile()); err == nil {
		t.Error("check wrote the state")
	}
}

func TestResumeAll(t *testing.T) {
	setup(t)
	f := &fake{limits: claude(90, 10), loops: someLoops()}
	roundAt(t, f, cfg80(), now)
	f.calls = nil
	var out bytes.Buffer
	if err := run(context.Background(), f.world(), []string{"resume"}, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.calls, []string{"resume app/sentry"}) || !slices.Equal(pausedKeys(f), []string{"app/issues"}) {
		t.Fatalf("calls = %v, paused = %v", f.calls, pausedKeys(f))
	}
	st, _ := loadState()
	if len(st.Paused) != 0 {
		t.Errorf("state = %v", st.Paused)
	}

	// One that fails stays, and the command says so.
	f.loops[0].Paused = false
	roundAt(t, f, cfg80(), now)
	f.pauseErr = map[string]error{"app/sentry": errors.New("locked")}
	err := run(context.Background(), f.world(), []string{"resume"}, &out, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "app/sentry") {
		t.Fatalf("err = %v", err)
	}
	st, _ = loadState()
	if _, ok := st.Paused["app/sentry"]; !ok {
		t.Errorf("state = %v", st.Paused)
	}
}

// resume forgets a loop that is gone from the config: there is nothing
// to resume, and it would fail each time.
func TestResumeAllGoneLoop(t *testing.T) {
	setup(t)
	f := &fake{limits: claude(90, 10), loops: someLoops()}
	roundAt(t, f, cfg80(), now)
	f.loops = f.loops[1:] // app/sentry is removed from the config
	f.calls = nil
	var out bytes.Buffer
	if err := run(context.Background(), f.world(), []string{"resume"}, &out, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 0 || !strings.Contains(out.String(), "app/sentry: not in agentctl loop list any more; forgot it") {
		t.Fatalf("calls = %v, out = %q", f.calls, out.String())
	}
	st, _ := loadState()
	if len(st.Paused) != 0 {
		t.Errorf("state = %v", st.Paused)
	}
}

// A crash between saving the state and the pause: the next round pauses
// the loop again, and does not take it as one you resumed.
func TestPauseDidNotFinish(t *testing.T) {
	setup(t)
	st := &state{Paused: map[string]time.Time{"app/sentry": now}, Pending: []string{"app/sentry"}}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	f := &fake{limits: claude(90, 10), loops: someLoops()}
	log := roundAt(t, f, cfg80(), now.Add(time.Minute))
	if !slices.Equal(f.calls, []string{"pause app/sentry"}) || strings.Contains(log, "you resumed") {
		t.Fatalf("calls = %v, log = %q", f.calls, log)
	}
	st, _ = loadState()
	if _, ok := st.Paused["app/sentry"]; !ok || len(st.Pending) != 0 || len(st.Spared) != 0 {
		t.Errorf("state = %+v", st)
	}

	// The pause went through, but the crash came before the mark was
	// dropped: the next round drops it, so your resume later still wins.
	st.Pending = []string{"app/sentry"}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	roundAt(t, f, cfg80(), now.Add(2*time.Minute))
	st, _ = loadState()
	if len(f.calls) != 0 || len(st.Pending) != 0 {
		t.Fatalf("calls = %v, state = %+v", f.calls, st)
	}
	f.loops[0].Paused = false
	roundAt(t, f, cfg80(), now.Add(3*time.Minute))
	if len(f.calls) != 0 {
		t.Fatalf("paused it again: %v", f.calls)
	}
}

// The watch is stopped while agentctl loop pause runs, after agentctl
// paused the loop. It stays its own, so the next round can resume it.
func TestStoppedMidPause(t *testing.T) {
	setup(t)
	f := &fake{limits: claude(90, 10), loops: someLoops()}
	ctx, cancel := context.WithCancel(context.Background())
	w := f.world()
	inner := w.run
	w.run = func(c context.Context, stdin, name string, args ...string) (string, error) {
		out, err := inner(c, stdin, name, args...)
		if args[0] == "loop" && args[1] == "pause" {
			cancel() // SIGTERM: exec kills agentctl after it wrote the state
			return out, errors.New("signal: killed")
		}
		return out, err
	}
	r := &round{w: w, cfg: cfg80(), log: &bytes.Buffer{}}
	if err := r.run(ctx, now); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	st, _ := loadState()
	if _, ok := st.Paused["app/sentry"]; !ok || !st.pending("app/sentry") {
		t.Fatalf("state = %+v, want app/sentry kept and pending", st)
	}
	// The limit reset: it resumes it.
	f.limits = claude(5, 10)
	roundAt(t, f, cfg80(), now.Add(3*time.Hour))
	if !slices.Equal(pausedKeys(f), []string{"app/issues"}) {
		t.Errorf("paused = %v", pausedKeys(f))
	}
}

// check names the loops budget holds, so "why are my loops paused?" has an
// answer.
func TestCheckNamesHeldLoops(t *testing.T) {
	setup(t)
	f := &fake{limits: claude(90, 10), loops: someLoops()}
	roundAt(t, f, cfg80(), now)
	var out bytes.Buffer
	if err := check(context.Background(), f.world(), cfg80(), &out, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "app/sentry: paused by budget since 12:00") || strings.Contains(out.String(), "Nothing to do") {
		t.Errorf("out = %q", out.String())
	}
}

func TestConfig(t *testing.T) {
	for _, tc := range []struct {
		json    string
		pauseAt float64
		poll    int
		err     string
	}{
		{json: ``, pauseAt: 80, poll: 120},
		{json: `{"pause_at":90,"poll":5}`, pauseAt: 90, poll: 30},
		{json: `{"pause_at":120}`, err: "pause_at"},
		{json: `{"pause_at":-1}`, err: "pause_at"},
		{json: `{"pause_at":"80"}`, err: "[plugins.budget]"},
		{json: `{"max_worktree_usd":-5}`, err: "max_worktree_usd"},
		{json: `{"max_worktree_usd":"30"}`, err: "[plugins.budget]"},
	} {
		t.Setenv("AGENTCTL_PLUGIN_CONFIG", tc.json)
		c, err := loadConfig()
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: err = %v", tc.json, err)
			}
			continue
		}
		if err != nil || c.PauseAt != tc.pauseAt || c.Poll != tc.poll {
			t.Errorf("%s: %+v, %v", tc.json, c, err)
		}
	}
}

func TestBadLoopKey(t *testing.T) {
	setup(t)
	f := &fake{limits: claude(90, 10), loops: []loop{{Key: "--all", On: true, CanRun: true}}}
	log := roundAt(t, f, cfg80(), now)
	if len(f.calls) != 0 || !strings.Contains(log, "no loop key") {
		t.Fatalf("calls = %v, log = %q", f.calls, log)
	}
}

func TestDoctor(t *testing.T) {
	setup(t)
	f := &fake{loops: someLoops()}
	lines := doctor(context.Background(), f.world(), cfg80())
	if !slices.ContainsFunc(lines, func(l doctorLine) bool { return !l.OK && strings.Contains(l.Text, "no plan limits") }) {
		t.Errorf("lines = %+v", lines)
	}
	f.limits = claude(10, 10)
	lines = doctor(context.Background(), f.world(), cfg80())
	if slices.ContainsFunc(lines, func(l doctorLine) bool { return !l.OK }) {
		t.Errorf("lines = %+v", lines)
	}
}
