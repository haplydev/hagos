package usage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The files in testdata are session logs in each harness's own format, as
// they write them now, with made-up content. When a harness changes its
// format, copy the new shape of its lines in here (with made-up content):
// these tests then say what agentctl no longer reads.

func agyFixture() string {
	return filepath.Join("testdata", "antigravity", "conv-1", ".system_generated", "logs", "transcript.jsonl")
}

func TestLogFormats(t *testing.T) {
	cases := []struct {
		tool  string
		path  string
		parse func(string) FileUsage
		cost  func(string) float64 // the per-worktree cost; nil: none
		want  []Reply
	}{
		{ToolClaude, filepath.Join("testdata", "claude-code.jsonl"), ClaudeUsage, SessionCost, []Reply{
			{ID: "msg_01", Model: "claude-opus-5-5", Tokens: TokenCount{Input: 10, Output: 120, CacheRead: 30000, CacheWrite: 2000}},
			{ID: "msg_02", Model: "claude-opus-5-5", Tokens: TokenCount{Input: 5, Output: 60, CacheRead: 32000}},
		}},
		{ToolPi, filepath.Join("testdata", "pi-coding-agent.jsonl"), PiUsage, PiSessionCost, []Reply{
			{ID: "resp_1", Model: "gpt-5.5", Tokens: TokenCount{Input: 1624, Output: 73}, USD: 0.01031},
			{ID: "resp_2", Model: "gpt-5.5", Tokens: TokenCount{Input: 1800, Output: 40, CacheRead: 1600}, USD: 0.0024},
		}},
		{ToolCodex, filepath.Join("testdata", "codex.jsonl"), CodexUsage, nil, []Reply{
			{ID: "resp_1", Model: "gpt-6.1-sol", Tokens: TokenCount{Input: 22474 - 13440, Output: 83, CacheRead: 13440}},
			{ID: "resp_2", Model: "gpt-6.1-sol", Tokens: TokenCount{Input: 600, Output: 40, CacheRead: 22400}},
		}},
		{ToolAntigravity, agyFixture(), AgyUsage, AgySessionCost, []Reply{
			{ID: "conv-1:1", Model: "gemini-4-neon-xhigh", Tokens: TokenCount{Input: 9529, Output: 221}},
			{ID: "conv-1:3", Model: "gemini-4-neon-xhigh", Tokens: TokenCount{Input: 3033, Output: 234, CacheRead: 7472}},
		}},
	}
	for _, c := range cases {
		t.Run(c.tool, func(t *testing.T) {
			fu := c.parse(c.path)
			if len(fu.Replies) != len(c.want) {
				t.Fatalf("%d replies, want %d: %+v", len(fu.Replies), len(c.want), fu.Replies)
			}
			total := 0.0
			for i, r := range fu.Replies {
				w := c.want[i]
				if r.Tool != c.tool || r.ID != w.ID || r.Model != w.Model || r.Tokens != w.Tokens || r.Day == "" {
					t.Errorf("reply %d = %+v, want %+v", i, r, w)
				}
				if !r.Priced || r.USD <= 0 || (w.USD != 0 && !near(r.USD, w.USD)) {
					t.Errorf("reply %d: $%v (priced %v), want a price", i, r.USD, r.Priced)
				}
				total += r.USD
			}
			if c.cost != nil {
				if got := c.cost(c.path); !near(got, total) {
					t.Errorf("worktree cost $%v, want $%v, as agentctl usage counts it", got, total)
				}
			}
		})
	}
	// Codex's limits are in the same log.
	l := CodexUsage(filepath.Join("testdata", "codex.jsonl")).Limits
	if l == nil || l.Plan != "plus" || len(l.Windows) != 2 || l.Windows[0].Name != "5h" || l.Windows[1].Used != 79 {
		t.Errorf("codex limits = %+v", l)
	}
}

func TestCheckLogs(t *testing.T) {
	fixtures := []Source{
		{Tool: ToolClaude, Dir: "testdata", Parse: ClaudeUsage, Match: func(p string) bool { return filepath.Base(p) == "claude-code.jsonl" }},
		{Tool: ToolCodex, Dir: "testdata", Parse: CodexUsage, Match: func(p string) bool { return filepath.Base(p) == "codex.jsonl" }},
		{Tool: ToolPi, Dir: "testdata", Parse: PiUsage, Match: func(p string) bool { return filepath.Base(p) == "pi-coding-agent.jsonl" }},
		{Tool: ToolAntigravity, Dir: filepath.Join("testdata", "antigravity"), Parse: AgyUsage, Match: func(p string) bool { return filepath.Base(p) == "transcript.jsonl" }},
	}
	checks := CheckLogs(fixtures, 5)
	if len(checks) != 4 {
		t.Fatalf("checks = %+v, want one per tool", checks)
	}
	for _, c := range checks {
		if c.Logs != 1 || len(c.Parsed) != 1 {
			t.Errorf("%s: %+v, want its one log parsed", c.Tool, c)
		}
	}

	// A format agentctl no longer reads: Claude Code renamed usage.
	dir := t.TempDir()
	data, err := os.ReadFile(filepath.Join("testdata", "claude-code.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.ReplaceAll(string(data), `"usage"`, `"token_usage"`)
	now := time.Now()
	for i, name := range []string{"old.jsonl", "new-1.jsonl", "new-2.jsonl"} {
		text := changed
		if name == "old.jsonl" {
			text = string(data) // the old format, from before the update
		}
		path := writeLog(t, dir, name, text)
		_ = os.Chtimes(path, now, now.Add(time.Duration(i)*time.Minute))
	}
	if err := os.WriteFile(filepath.Join(dir, "empty.jsonl"), nil, 0o644); err != nil { // a session that wrote nothing yet
		t.Fatal(err)
	}
	src := []Source{{Tool: ToolClaude, Dir: dir, Parse: ClaudeUsage}}
	if c := CheckLogs(src, 2); len(c) != 1 || c[0].Logs != 2 || len(c[0].Parsed) != 0 {
		t.Errorf("the 2 newest logs are in a new format: %+v", c)
	}
	if c := CheckLogs(src, 3); len(c) != 1 || c[0].Logs != 3 || len(c[0].Parsed) != 1 || filepath.Base(c[0].Parsed[0]) != "old.jsonl" {
		t.Errorf("with 3, the old log parses: %+v", c)
	}
	// Subagents' logs have cost, but no reply; newer ones do not count.
	sub := writeLog(t, dir, "session/subagents/agent-1.jsonl", string(data))
	later := now.Add(time.Hour)
	_ = os.Chtimes(sub, later, later)
	if c := CheckLogs(src, 3); len(c) != 1 || c[0].Logs != 3 || len(c[0].Parsed) != 1 || filepath.Base(c[0].Parsed[0]) != "old.jsonl" {
		t.Errorf("a subagent's log was counted: %+v", c)
	}
	if c := CheckLogs([]Source{{Tool: ToolPi, Dir: filepath.Join(dir, "none"), Parse: PiUsage}}, 5); len(c) != 0 {
		t.Errorf("a tool with no logs here is left out: %+v", c)
	}
}
