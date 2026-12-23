package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/sent"
	"github.com/haplydev/hagos/internal/usage"
)

// claudeUser is a user line of a Claude Code log.
func claudeUser(at, text string) string {
	content, _ := json.Marshal(text)
	return fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"role":"user","content":%s}}`, at, content)
}

func writeLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func messageTexts(msgs []yourMessage) []string {
	var out []string
	for _, m := range msgs {
		out = append(out, m.Text)
	}
	return out
}

func TestYourMessages(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	wt := filepath.Join(home, "dev", "myapp", ".worktrees", "eng-1")
	os.MkdirAll(wt, 0o755)
	logDir := usage.ClaudeLogDir(wt)
	review := reviewMark(config.Default())

	if msgs, more := yourMessages("claude", wt, review); msgs != nil || more != 0 {
		t.Errorf("no logs: %v %d", msgs, more)
	}

	task := "Your task is in .hagos/prompt-eng-1-abcd1234.md. Read it and do what it says."
	selfReview := "Before branch you/eng-1 goes out as a pull request, review your own change.\n\nRead the whole diff."
	for _, p := range []struct{ from, text string }{{sent.FromStart, task}, {sent.FromSelfReview, selfReview}, {sent.FromPhone, "ship it"}, {sent.FromPhone, "Ship it as a draft"}} {
		if err := sent.Record(wt, p.from, p.text); err != nil {
			t.Fatal(err)
		}
	}
	writeLines(t, filepath.Join(logDir, "s1.jsonl"),
		claudeUser("2026-12-01T10:00:00Z", task),
		`{"type":"assistant","timestamp":"2026-12-01T10:00:05Z","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"On it."}]}}`,
		claudeUser("2026-12-01T10:05:00Z", "no, use the store package, not raw SQL"),
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"ok"}]}}`,
		`{"type":"user","isMeta":true,"message":{"role":"user","content":"<local-command-caveat>Caveat</local-command-caveat>"}}`,
		claudeUser("2026-12-01T10:06:00Z", "<command-name>/cost</command-name>"),
		claudeUser("2026-12-01T10:07:00Z", "<task-notification>\n<task-id>b1</task-id> done</task-notification>"),
		`{"type":"user","timestamp":"2026-12-01T10:08:00Z","message":{"role":"user","content":[{"type":"text","text":"[Request interrupted by user]"}]}}`,
		`{"type":"user","isSidechain":true,"message":{"role":"user","content":"a subagent's prompt"}}`,
		// Sent by Hagos, with other line breaks than it sent.
		claudeUser("2026-12-01T10:09:00Z", "Before branch you/eng-1 goes out as a pull request, review your own change. Read the whole diff."),
		claudeUser("2026-12-01T10:10:00Z", "ship it"),
		// Claude Code takes a long prompt from Herdr for a paste.
		claudeUser("2026-12-01T10:10:30Z", pasted("Ship it as a draft")),
		claudeUser("2026-12-01T10:10:40Z", pasted("use the\nold colours")),
		// Claude Code adds a note to a typed message.
		`{"type":"user","timestamp":"2026-12-01T10:11:00Z","message":{"role":"user","content":[{"type":"text","text":"don't touch the migrations"},{"type":"text","text":"<system-reminder>\nA note.\n</system-reminder>"}]}}`,
		claudeUser("2026-12-01T10:12:00Z", "Ship it"), // you typed it: not what the phone sent
	)
	// After /clear: a new session, whose first prompt is yours.
	writeLines(t, filepath.Join(logDir, "s2.jsonl"),
		claudeUser("2026-12-01T11:00:00Z", "start over with a smaller change"))
	// The agent started again with its task: in sent.jsonl.
	writeLines(t, filepath.Join(logDir, "s3.jsonl"),
		claudeUser("2026-12-01T12:00:00Z", task),
		claudeUser("2026-12-01T12:01:00Z", "the tests in api/ are slow, run only those you touch"))
	// A reviewer of the same harness: none of it is yours. The default
	// review prompt is too long to type, so it gets the short line.
	writeLines(t, filepath.Join(logDir, "review-long.jsonl"),
		claudeUser("2026-12-01T10:20:00Z", "Your task is in .hagos/prompt-"+agentBaseName(reviewerBase(wt))+"-0a1b2c3d.md. Read it and do what it says."),
		claudeUser("2026-12-01T10:21:00Z", "another prompt to the reviewer"))
	writeLines(t, filepath.Join(logDir, "review.jsonl"),
		claudeUser("2026-12-01T10:30:00Z", "Review the changes on branch you/eng-1 like a careful senior engineer."),
		claudeUser("2026-12-01T10:31:00Z", "a prompt to the reviewer"))

	msgs, more := yourMessages("claude", wt, review)
	want := []string{
		"no, use the store package, not raw SQL",
		"use the\nold colours",
		"don't touch the migrations",
		"Ship it",
		"start over with a smaller change",
		"the tests in api/ are slow, run only those you touch",
	}
	if got := messageTexts(msgs); strings.Join(got, "|") != strings.Join(want, "|") || more != 0 {
		t.Errorf("your messages:\n%q\nwant\n%q (more %d)", got, want, more)
	}
	if len(msgs) > 0 && (msgs[0].At == nil || !msgs[0].At.Equal(time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC))) {
		t.Errorf("at: %v", msgs[0].At)
	}

	if msgs, _ := yourMessages("codex", wt, review); msgs != nil {
		t.Errorf("codex has no your_messages: %v", msgs)
	}
}

// With no sent.jsonl (a worktree from before it), only the first prompt is
// left out. A long message is cut, and too many are counted.
func TestYourMessagesLimits(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	wt := filepath.Join(home, "wt")
	logDir := usage.ClaudeLogDir(wt)
	lines := []string{claudeUser("2026-12-01T10:00:00Z", "the task")}
	long := strings.Repeat("ø", yourMessageMax+10)
	lines = append(lines, claudeUser("2026-12-01T10:00:01Z", long))
	for i := range yourMessagesMax + 2 {
		lines = append(lines, claudeUser(time.Date(2026, 12, 1, 11, 0, i, 0, time.UTC).Format(time.RFC3339), fmt.Sprintf("message %d", i)))
	}
	writeLines(t, filepath.Join(logDir, "s.jsonl"), lines...)

	msgs, more := yourMessages("claude", wt, "")
	if len(msgs) != yourMessagesMax || more != 3 {
		t.Fatalf("%d messages, %d more; want %d and 3", len(msgs), more, yourMessagesMax)
	}
	if !msgs[0].Truncated || len([]rune(msgs[0].Text)) != yourMessageMax || msgs[1].Truncated || msgs[1].Text != "message 0" {
		t.Errorf("first two: %+v %+v", msgs[0].Truncated, msgs[1])
	}
}

// Pi and Antigravity logs give your messages too.
func TestYourMessagesPiAndAgy(t *testing.T) {
	pi := filepath.Join(t.TempDir(), "s.jsonl")
	writeLines(t, pi,
		`{"type":"message","timestamp":"2026-12-01T10:00:00Z","message":{"role":"user","content":[{"type":"text","text":"the task"}]}}`,
		`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"ok"}]}}`,
		`{"type":"message","timestamp":"2026-12-01T10:01:00Z","message":{"role":"user","content":[{"type":"text","text":"use pnpm"}]}}`)
	if got := logPrompts(pi); len(got) != 2 || got[1].text != "use pnpm" || got[1].at.IsZero() {
		t.Errorf("pi: %+v", got)
	}
	agy := filepath.Join(t.TempDir(), "s.jsonl")
	writeLines(t, agy,
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-12-01T10:00:00Z","content":"the task"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","content":"ok"}`,
		`{"step_index":2,"type":"USER_INPUT","created_at":"2026-12-01T10:01:00Z","content":"  use pnpm\n"}`,
		`{"step_index":3,"type":"USER_INPUT","content":" "}`,
		`not json`)
	if got := agyLogPrompts(agy); len(got) != 2 || got[1].text != "use pnpm" || got[1].at.IsZero() {
		t.Errorf("agy: %+v", got)
	}
	if got := agyLogPrompts(filepath.Join(t.TempDir(), "gone.jsonl")); got != nil {
		t.Errorf("no log: %+v", got)
	}
}
