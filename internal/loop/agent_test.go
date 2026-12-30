package loop

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/usage"
)

// A harness you pick replaces the loop's model and effort, also with
// none; a model or effort alone replaces only that one.
func TestWithAgent(t *testing.T) {
	d := Def{Loop: config.LoopConfig{Harness: "claude-code", Model: "anthropic/opus", Effort: "high"}}
	tests := []struct {
		a    Agent
		want []string
	}{
		{Agent{}, []string{"--harness", "claude-code", "--model", "anthropic/opus", "--effort", "high"}},
		{Agent{Harness: "codex"}, []string{"--harness", "codex"}},
		{Agent{Harness: "claude", Model: "anthropic/haiku"}, []string{"--harness", "claude-code", "--model", "anthropic/haiku"}},
		{Agent{Model: "anthropic/sonnet"}, []string{"--harness", "claude-code", "--model", "anthropic/sonnet", "--effort", "high"}},
		{Agent{Effort: "low"}, []string{"--harness", "claude-code", "--model", "anthropic/opus", "--effort", "low"}},
	}
	for _, tt := range tests {
		got := d.WithAgent(tt.a).Loop.AgentArgs()
		if strings.Join(got, " ") != strings.Join(tt.want, " ") {
			t.Errorf("%+v: %q, want %q", tt.a, got, tt.want)
		}
	}
	if d.Loop.Model != "anthropic/opus" {
		t.Error("WithAgent changed the loop it was given")
	}
}

// CheckAgent knows a model that the harness cannot run, also when the
// harness is the repo's.
func TestCheckAgent(t *testing.T) {
	ok := []Def{
		{Loop: config.LoopConfig{Harness: "claude-code", Model: "anthropic/opus", Effort: "high"}},
		{Cfg: config.Config{Harness: "codex"}, Loop: config.LoopConfig{Model: "openai/gpt-5.2-codex"}},
		{},
	}
	for _, d := range ok {
		if err := d.CheckAgent(); err != nil {
			t.Errorf("%+v: %v", d.Loop, err)
		}
	}
	bad := []Def{
		{Loop: config.LoopConfig{Harness: "claude-code", Model: "openai/gpt-5.2-codex"}},
		{Cfg: config.Config{Harness: "codex"}, Loop: config.LoopConfig{Model: "anthropic/opus"}},
		{Loop: config.LoopConfig{Harness: "claude-code", Effort: "huge"}},
	}
	for _, d := range bad {
		if err := d.CheckAgent(); err == nil {
			t.Errorf("%+v: no error", d.Loop)
		}
	}
}

func TestRunNowWithAgent(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HAGOS_MACHINE", "")
	l := config.LoopConfig{Every: "1h", Prompt: "Audit.", Harness: "codex", Model: "openai/gpt", Effort: "high"}
	l.SetOwn(true)
	d := Def{Repo: &git.Repo{Name: "app", Primary: t.TempDir()}, Name: "audit", Loop: l}
	pick := Agent{Harness: "claude-code", Model: "anthropic/opus", Effort: "low"}
	if err := Update(func(st *State) {
		st.Entry(d.Key()).Runs = []*Run{{Branch: "busy"}}
	}); err != nil {
		t.Fatal(err)
	}

	// A retry still waits for room. A different request cannot take
	// over the run, including a count that would bypass the limit.
	for range 2 {
		if msg, err := RunNowWithAgent(d, pick); err != nil || !strings.Contains(msg, "full") {
			t.Fatalf("Run now: %q, %v", msg, err)
		}
	}
	if _, err := RunNow(d, 3); err == nil {
		t.Fatal("count replaced the waiting run")
	}
	if _, err := RunNowWithAgent(d, Agent{Harness: "codex"}); err == nil {
		t.Fatal("changed the waiting run's harness")
	}

	e := Load().Entry(d.Key())
	if !e.Due || e.DueAgent != pick || e.HasRoom(l) || e.Asked != 0 {
		t.Fatalf("waiting run = %+v", e)
	}
	e.Runs = nil
	lr := NewRunner(d.Cfg, RunnerDeps{})
	now := time.Now()
	lr.fire(d, e, now) // a timer tick while this run still waits
	s, err := lr.prepare(d, e, now)
	if err != nil {
		t.Fatal(err)
	}
	if args := strings.Join(s.Args(""), " "); !strings.Contains(args, "--label loop=app/audit --harness claude-code --model anthropic/opus --effort low -- Audit.") {
		t.Errorf("run arguments: %s", args)
	}

	next, err := lr.prepare(d, e, now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !e.DueAgent.IsZero() || next.Def.Loop.Harness != "codex" || next.Def.Loop.Model != "openai/gpt" || next.Def.Loop.Effort != "high" {
		t.Errorf("choice leaked to the next run: %+v", next.Def.Loop)
	}
}

func TestRemoveLoopWithPendingRunFails(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	r := &git.Repo{Name: "app", Primary: t.TempDir()}
	home := filepath.Join(config.ConfigHome(), "config.toml")
	const text = "[repos.app.loops.audit]\nevery = \"1h\"\nprompt = \"Audit.\"\n"
	if err := os.MkdirAll(config.ConfigHome(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(home, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	pick := Agent{Harness: "codex"}
	if err := Update(func(st *State) {
		e := st.Entry("app/audit")
		e.Due, e.DueAgent = true, pick
	}); err != nil {
		t.Fatal(err)
	}

	// Block the state write after the home config changed.
	if err := os.Mkdir(File()+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Turn(r, "audit", false, true); err == nil || !strings.Contains(err.Error(), "not removed") {
		t.Fatalf("remove: %v", err)
	}

	if data, err := os.ReadFile(home); err != nil || string(data) != text {
		t.Errorf("config after failure: %q, %v", data, err)
	}
	if e := Load().Entry("app/audit"); !e.Due || e.DueAgent != pick {
		t.Errorf("lost waiting run: %+v", e)
	}
}

// The agent you picked goes in the template over what the helper wrote.
// A harness takes out the helper's model and effort too.
func TestSetAgent(t *testing.T) {
	draft := "+++\nevery = \"24h\"\nmodel = \"anthropic/opus\"\neffort = \"high\"\n+++\nReview.\n"
	tests := []struct {
		a    Agent
		want string
	}{
		{Agent{}, draft},
		{Agent{Harness: "codex"}, "+++\nevery = \"24h\"\nharness = \"codex\"\n+++\nReview.\n"},
		{Agent{Harness: "claude", Model: "anthropic/haiku", Effort: "low"},
			"+++\nevery = \"24h\"\nharness = \"claude-code\"\nmodel = \"anthropic/haiku\"\neffort = \"low\"\n+++\nReview.\n"},
		{Agent{Model: "anthropic/sonnet"}, "+++\nevery = \"24h\"\neffort = \"high\"\nmodel = \"anthropic/sonnet\"\n+++\nReview.\n"},
	}
	for _, tt := range tests {
		got, err := SetAgent(draft, tt.a)
		if err != nil || got != tt.want {
			t.Errorf("%+v: got\n%s\nwant\n%s(err %v)", tt.a, got, tt.want, err)
			continue
		}
		if err := CheckTemplate(got); err != nil {
			t.Errorf("%+v: %v", tt.a, err)
		}
	}
	// A model with a quote in it stays one TOML string.
	got, err := SetAgent(draft, Agent{Harness: "pi-coding-agent", Model: `x" = 1`})
	if err != nil {
		t.Fatal(err)
	}
	front, _ := config.SplitFrontMatter(got)
	if l, err := config.ParseLoopTemplate(front); err != nil || l.Model != `x" = 1` {
		t.Errorf("model = %q, %v", l.Model, err)
	}
}

// DraftTemplate tells the helper to leave the agent out, and writes it
// itself.
func TestDraftTemplateAgent(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var asked string
	deps := TemplateDeps{
		HelperHarness: func(config.Config) string { return "claude" },
		AskHelper: func(_ context.Context, _, _, prompt string, _ io.Writer) (string, error) {
			asked = prompt
			return "+++\nevery = \"24h\"\nmodel = \"anthropic/opus\"\n+++\nReview.\n", nil
		},
	}
	r := &git.Repo{Primary: t.TempDir(), Name: "app"}
	text, err := DraftTemplate(context.Background(), r, "review", "Review", Often{}, Agent{Harness: "codex"}, io.Discard, deps)
	if err != nil || text != "+++\nevery = \"24h\"\nharness = \"codex\"\n+++\nReview.\n" {
		t.Fatalf("draft = %q, %v", text, err)
	}
	if !strings.Contains(asked, "Hagos writes harness, model, effort in the settings itself") {
		t.Errorf("prompt does not say so:\n%s", asked)
	}
}

// loop list -o json and the phone get the loop's own harness, model and
// effort.
func TestRowsAgent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	l := config.LoopConfig{Every: "1h", Prompt: "x", Harness: "claude", Model: "anthropic/opus", Effort: "high"}
	d := Def{Repo: &git.Repo{Name: "r", Primary: t.TempDir()}, Name: "bugs", Loop: l}
	rows := Rows([]Def{d, {Repo: d.Repo, Name: "plain", Loop: config.LoopConfig{Every: "1h", Prompt: "x"}}}, usage.LoadCostCache())
	if len(rows) != 2 || rows[0].Harness != "claude-code" || rows[0].Model != "anthropic/opus" || rows[0].Effort != "high" ||
		rows[1].Harness != "" || rows[1].Model != "" || rows[1].Effort != "" {
		t.Errorf("rows = %+v", rows)
	}
}
