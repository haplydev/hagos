package harness

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestHarnesses(t *testing.T) {
	for _, h := range All() {
		if h.Name == "" || h.Kind == "" {
			t.Errorf("harness missing name or kind: %+v", h)
		}
		if (h.Efforts == nil) != (h.Effort == nil) {
			t.Errorf("%s: efforts and effort go together", h.Name)
		}
		if h.Providers != nil && !h.Model {
			t.Errorf("%s: providers without --model", h.Name)
		}
		if got, ok := For(h.Kind); !ok || got.Name != h.Name {
			t.Errorf("For(%q) = %q, %v", h.Kind, got.Name, ok)
		}
		if h.Tier != Tier1 && h.Tier != Tier2 {
			t.Errorf("%s: a known harness is tier 1 or 2, not %v", h.Name, h.Tier)
		}
		// Only tier 1 gets code that must follow each release of the CLI.
		if h.ExtensionDir != "" && h.Tier != Tier1 {
			t.Errorf("%s: an extension is for tier 1 harnesses", h.Name)
		}
	}
	for _, name := range []string{"cursor", "oh-my-pi", "omp", "opencode"} {
		if h, ok := For(name); ok || h.Name != name || h.Kind != name || h.Tier != TierOther {
			t.Errorf("an unknown harness keeps its name: %+v, %v", h, ok)
		}
	}
}

func TestCleanTitle(t *testing.T) {
	claude, _ := For("claude")
	pi, _ := For("pi")
	for title, want := range map[string]string{
		"Claude Code":              "",
		"Claude Code plugin hooks": "Claude Code plugin hooks",
		"Claude Codex setup":       "Claude Codex setup",
	} {
		if got := claude.CleanTitle(title); got != want {
			t.Errorf("CleanTitle(%q) = %q, want %q", title, got, want)
		}
	}
	if got := pi.CleanTitle("π - fix login"); got != "fix login" {
		t.Errorf("pi CleanTitle = %q", got)
	}
}

func TestModelArgs(t *testing.T) {
	cases := []struct {
		kind, model, effort, want string
	}{
		{"claude", "", "", ""},
		{"claude", "opus", "", "--model opus"},
		{"claude", "", "max", "--effort max"},
		{"claude", "anthropic/opus", "high", "--model opus --effort high"},
		{"codex", "openai/gpt-x", "", "--model gpt-x"},
		{"pi", "anthropic/opus", "high", "--model anthropic/opus --thinking high"},
		{"pi", "openrouter/anthropic/opus", "", "--model openrouter/anthropic/opus"},
		{"pi", "sonnet", "", "--model sonnet"},
		{"agy", "", "", ""},
		{"agy", "google/gemini-4-neon", "high", "--model gemini-4-neon --effort high"},
		{"agy", "anthropic/claude-opus-5-5", "medium", "--model claude-opus-5-5 --effort medium"},
		{"agy", "openai/gpt-oss-120b", "", "--model gpt-oss-120b"},
		{"agy", "gemini-4-neon-high", "", "--model gemini-4-neon-high"},
		{"grok", "", "", ""},
		{"grok", "xai/grok-5-beta", "max", "--model grok-5-beta --effort max"},
		{"grok", "xai/grok-4.6", "xhigh", "--model grok-4.6 --effort xhigh"},
		{"grok-build", "grok-4.7", "low", "--model grok-4.7 --effort low"},
	}
	for _, c := range cases {
		args, err := ModelArgs(c.kind, c.model, c.effort)
		if err != nil {
			t.Fatalf("%v: %v", c, err)
		}
		if got := strings.Join(args, " "); got != c.want {
			t.Errorf("%v: got %q, want %q", c, got, c.want)
		}
	}
	for _, bad := range [][3]string{
		{"claude", "", "ultra"},
		{"claude", "openai/gpt-x", ""},
		{"codex", "anthropic/opus", ""},
		{"agy", "xai/grok", ""},
		{"agy", "", "ultra"},
		{"pi", "", "ultra"},
		{"grok", "openai/gpt-x", ""},
		{"grok", "xai/grok-5-beta", "ultra"},
	} {
		if _, err := ModelArgs(bad[0], bad[1], bad[2]); err == nil {
			t.Errorf("%v: want an error", bad)
		}
	}
}

func TestGrokBuild(t *testing.T) {
	h, ok := For("grok")
	if !ok || h.Name != "grok-build" || h.Tier != Tier2 || Kind(h.Name) != "grok" {
		t.Fatalf("grok: %+v", h)
	}
	for _, prompt := range []string{"models", "--help", "Look at this."} {
		if args := h.PromptArgs(prompt); !slices.Equal(args, []string{"--", prompt}) {
			t.Errorf("prompt %q: %q", prompt, args)
		}
	}

	home := t.TempDir()
	if got := h.SkillPath(home); got != "" {
		t.Errorf("skill before Grok setup: %q", got)
	}
	if err := os.Mkdir(filepath.Join(home, ".grok"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := h.SkillPath(home); got != filepath.Join(home, ".grok/skills/hagos/SKILL.md") {
		t.Errorf("skill after Grok setup: %q", got)
	}
}

func TestParseCodexModels(t *testing.T) {
	data := `{"models": [
		{"slug": "a", "visibility": "list", "supported_reasoning_levels": [{"effort": "low"}, {"effort": "high"}]},
		{"slug": "hidden", "visibility": "hide", "supported_reasoning_levels": [{"effort": "secret"}]},
		{"slug": "b", "visibility": "list", "supported_reasoning_levels": [{"effort": "high"}, {"effort": "max"}]}
	]}`
	c, ok := ParseCodexModels([]byte(data))
	if !ok || strings.Join(c.Models, ",") != "openai/a,openai/b" || strings.Join(c.Efforts, ",") != "low,high,max" {
		t.Errorf("got %v %v", c, ok)
	}
	if _, ok := ParseCodexModels([]byte(`{"models": []}`)); ok {
		t.Error("an empty list should not count")
	}
}

func TestParsePiModels(t *testing.T) {
	out := "provider      model         context  max-out  thinking  images\nopenai-codex  gpt-x         272K     128K     yes       yes\nanthropic     claude-opus   500K     128K     yes       yes\n"
	if got := strings.Join(ParsePiModels(out), ","); got != "openai-codex/gpt-x,anthropic/claude-opus" {
		t.Errorf("got %q", got)
	}
	if got := ParsePiModels(""); len(got) != 0 {
		t.Errorf("no output: got %q", got)
	}
}

// A busy machine can take longer than the timeout. The models from before
// must not go away then.
func TestModelsStayWhenTheCommandFails(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	write := func(name, script string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	later := func() {
		piCache.at, agyCache.at = time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)
		grokCache.at = time.Now().Add(-time.Hour)
	}
	t.Cleanup(func() {
		piCache.at, piCache.models = time.Time{}, nil
		agyCache.at, agyCache.models = time.Time{}, nil
		grokCache.at, grokCache.models = time.Time{}, nil
	})

	later()
	write("pi", "echo provider model; echo openai gpt-x\n")
	write("agy", "echo gemini-4-high\n")
	write("grok", `[ "$1" = models ] || exit 1
echo 'You are logged in with grok.com.'
echo 'Default model: grok-4.7'
echo 'Available models:'
echo '  * grok-4.7 (default)'
echo '  - grok-5-beta'
echo '  - custom'
echo '  - --help'
echo '  - grok-5-beta'
`)
	c, ok := ChoicesFor("grok")
	if !ok || !slices.Equal(c.Models, []string{"xai/grok-4.7", "xai/grok-5-beta", "custom"}) || !slices.Equal(c.Efforts, []string{"low", "medium", "high", "xhigh", "max"}) {
		t.Fatalf("Grok choices: %+v", c)
	}
	if pi, agy := PiModels(), AgyModels(); !slices.Equal(pi, []string{"openai/gpt-x"}) || !slices.Equal(agy, []string{"google/gemini-4"}) {
		t.Fatalf("pi %q, agy %q", pi, agy)
	}

	later()
	write("pi", "exit 1\n")
	write("agy", "exit 1\n")
	write("grok", "exit 1\n")
	if got := GrokModels(); !slices.Equal(got, c.Models) {
		t.Errorf("Grok models after a failure: %q", got)
	}
	if pi, agy := PiModels(), AgyModels(); len(pi) != 1 || len(agy) != 1 {
		t.Errorf("after a failure: pi %q, agy %q", pi, agy)
	}
}

func TestParseAgyModels(t *testing.T) {
	out := strings.Join([]string{
		"gemini-4-neon-high\tGemini 4 Neon (High)",
		"gemini-4-neon-xhigh\tGemini 4 Neon (XHigh)",
		"gemini-4-neon-medium\tGemini 4 Neon (Medium)",
		"gemini-4-neon-low\tGemini 4 Neon (Low)",
		"gemini-pro-orchestrator-neon\tOrchestrator (Neon)",
		"gemini-3.8-flash-high\tGemini 3.8 Flash (High)",
		"gemini-3.8-flash-low\tGemini 3.8 Flash (Low)",
		"claude-opus-5-5-low\tClaude Opus 5.5 (Low)",
		"claude-opus-5-5-high\tClaude Opus 5.5 (High)",
		"claude-sonnet-5-5-medium\tClaude Sonnet 5.5 (Medium)",
		"gpt-oss-120b-medium\tGPT-OSS 120B (Medium)",
		"custom-model\tCustom Model",
	}, "\n") + "\n"
	want := strings.Join([]string{
		"google/gemini-4-neon",
		"google/gemini-pro-orchestrator-neon",
		"google/gemini-3.8-flash",
		"anthropic/claude-opus-5-5",
		"anthropic/claude-sonnet-5-5",
		"openai/gpt-oss-120b",
		"custom-model",
	}, ",")
	if got := strings.Join(ParseAgyModels(out), ","); got != want {
		t.Errorf("ParseAgyModels =\n %q\nwant\n %q", got, want)
	}
	if got := ParseAgyModels(""); len(got) != 0 {
		t.Errorf("empty output gave %q", got)
	}
}
