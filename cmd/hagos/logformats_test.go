package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/harness"
	"github.com/haplydev/hagos/internal/usage"
)

// The sample logs of each harness are in internal/usage/testdata. last_reply
// and hagos prompt read the agent's answer from them.
func fixture(name ...string) string {
	return filepath.Join(append([]string{"..", "..", "internal", "usage", "testdata"}, name...)...)
}

func agyFixture(name string) string {
	return fixture("antigravity", "conv-1", ".system_generated", "logs", name)
}

func TestLogFormatReplies(t *testing.T) {
	const answer = "Fixed: empty passwords now get an error.\n\nShould I ship it?"
	for _, c := range []struct{ kind, path string }{
		{"claude", fixture("claude-code.jsonl")},
		{"pi", fixture("pi-coding-agent.jsonl")},
		{"agy", agyFixture("transcript_full.jsonl")},
	} {
		reply := hooksFor(c.kind).reply
		for _, sent := range []string{"", "Fix the login bug.\n\nIt fails on empty passwords."} {
			turn, ok := reply(c.path, sent)
			if !ok || turn.reply != answer || turn.at.IsZero() || !strings.Contains(turn.first, "Fix the login bug.") {
				t.Errorf("%s, sent %q: %+v, %v", c.kind, sent, turn, ok)
			}
		}
		if turn, ok := reply(c.path, "Something else."); ok || turn.reply != "" {
			t.Errorf("%s: a prompt that is not in the log gave %+v", c.kind, turn)
		}
	}
	// Every tier 1 harness has a sample log and a reply from it.
	for _, h := range harness.All() {
		if h.Tier != harness.Tier1 {
			continue
		}
		if _, err := os.Stat(fixture(h.Name + ".jsonl")); err != nil {
			t.Errorf("%s is tier 1, but has no sample log: %v", h.Name, err)
		}
	}
}

func TestDoctorCheckLogs(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, lines ...string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	prompt := func(text string) string {
		return `{"type":"user","message":{"role":"user","content":` + strings.ReplaceAll(`"`+text+`"`, "\n", `\n`) + `}}`
	}
	answer := `{"type":"assistant","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"Done."}]}}`
	toolUse := `{"type":"assistant","message":{"id":"m2","role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Read"}]}}`
	// The session was closed before it answered its last prompt.
	unanswered := write("unanswered.jsonl", prompt("Fix it."), answer, prompt("Fix the review."))
	// Antigravity puts the same line first in each prompt.
	agy := write("agy.jsonl",
		`{"step_index":0,"type":"USER_INPUT","content":"<USER_REQUEST>\nFix it.\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-12-03T13:38:49Z","content":"Done."}`,
		`{"step_index":2,"type":"USER_INPUT","content":"<USER_REQUEST>\nFix the review.\n</USER_REQUEST>"}`,
	)
	noText := write("notext.jsonl", prompt("Fix it."), toolUse)

	for _, c := range []struct {
		name  string
		check usage.LogCheck
		warns int
	}{
		{"parses", usage.LogCheck{Tool: usage.ToolClaude, Logs: 1, Parsed: []string{fixture("claude-code.jsonl")}}, 0},
		{"no answer to the last prompt", usage.LogCheck{Tool: usage.ToolClaude, Logs: 1, Parsed: []string{unanswered}}, 0},
		{"antigravity's prompts", usage.LogCheck{Tool: usage.ToolAntigravity, Logs: 1, Parsed: []string{agy}}, 0},
		{"antigravity's full transcript", usage.LogCheck{Tool: usage.ToolAntigravity, Logs: 1, Parsed: []string{agyFixture("transcript.jsonl")}}, 0},
		{"no harness reply hook", usage.LogCheck{Tool: usage.ToolCodex, Logs: 1, Parsed: []string{fixture("codex.jsonl")}}, 0},
		{"none parse", usage.LogCheck{Tool: usage.ToolPi, Logs: 5}, 1},
		{"cost but no reply", usage.LogCheck{Tool: usage.ToolClaude, Logs: 2, Parsed: []string{noText}}, 1},
	} {
		d := &doctorReport{}
		out := captureStdout(t, func() { d.checkLogs([]usage.LogCheck{c.check}) })
		if d.warns != c.warns || d.fails != 0 {
			t.Errorf("%s: %d warnings, want %d:\n%s", c.name, d.warns, c.warns, out)
		}
	}
	d := &doctorReport{}
	if out := captureStdout(t, func() { d.checkLogs(nil) }); out != "" {
		t.Errorf("no logs on this machine: printed %q", out)
	}
}
