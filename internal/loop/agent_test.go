package loop

import (
	"context"
	"io"
	"strings"
	"testing"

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
