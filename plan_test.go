package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/sent"
	"github.com/hanse/agentctl/internal/usage"
)

// The task prompt ends with the plan note only for the work plan_gate is
// on for: under unattended a loop's or plugin's work, under all also yours.
func TestPlanGatePrompt(t *testing.T) {
	own := Task{Kind: "github", ID: "o/r#1"}
	fromLoop := Task{Kind: "prompt", Notes: "look for flaky tests", Labels: map[string]string{"loop": "app/nightly"}}
	fromPlugin := Task{Kind: "issue", ID: "ENG-1", Labels: map[string]string{"plugin": "inbox", "inbox": "o/r#1"}}
	link := Task{Kind: "plugin", ID: "https://chat.example.com/1", Plugin: "slack"} // a link you started
	for _, tc := range []struct {
		gate  string
		task  Task
		gated bool
	}{
		{"", fromLoop, false},
		{"off", fromPlugin, false},
		{"unattended", fromLoop, true},
		{"unattended", fromPlugin, true},
		{"unattended", own, false},
		{"unattended", link, false},
		{"all", own, true},
		{"all", fromLoop, true},
	} {
		cfg := config.Default()
		cfg.PlanGate, cfg.AutoShip = tc.gate, "true"
		p := tc.task.Prompt(cfg, map[string]string{"branch": "b"}, map[string]string{"PORT": "3010"})
		if got := strings.HasSuffix(p, "\n\n"+planGateNote); got != tc.gated {
			t.Errorf("plan_gate %q, %+v: gated %v, want %v:\n%s", tc.gate, tc.task.Labels, got, tc.gated, p)
		}
	}
	if !strings.Contains(planGateNote, "`.agentctl/plan.md`") || !strings.Contains(planGateNote, "`confidence: N/5`") {
		t.Errorf("note: %s", planGateNote)
	}
	if p := (Task{}).Prompt(config.Config{PlanGate: "all"}, nil, nil); p != "" {
		t.Errorf("no task starts empty, also under plan_gate: %q", p)
	}
}

func TestPlanConfidence(t *testing.T) {
	for text, want := range map[string]int{
		"Change x.\n\nconfidence: 4/5":        4,
		"Change x.\nConfidence: 5 / 5\n\n":    5,
		"Change x.\n**Confidence:** 3/5":      3,
		"Change x.\n- confidence: 2/5":        2,
		"confidence: 4/5\nand then more":      0, // not the last line
		"Change x.\nconfidence: 7/5":          0,
		"Change x.\nconfidence: 4/10":         0,
		"Change x.\nconfidence: high":         0,
		"":                                    0,
		"Change x.\nmy confidence: 4/5 or so": 0,
	} {
		if got := planConfidence(text); got != want {
			t.Errorf("planConfidence(%q) = %d, want %d", text, got, want)
		}
	}
}

func TestReadPlan(t *testing.T) {
	wt := t.TempDir()
	if p := readPlan(wt); p != nil {
		t.Errorf("no plan: %+v", p)
	}
	os.MkdirAll(filepath.Join(wt, ".agentctl"), 0o755)
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(wt, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(planFile, "Change store.go.\n\nconfidence: 4/5\n")
	at := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	os.Chtimes(filepath.Join(wt, planFile), at, at)
	p := readPlan(wt)
	if p == nil || p.Text != "Change store.go.\n\nconfidence: 4/5" || p.Confidence != 4 || !p.At.Equal(at) || p.Truncated {
		t.Errorf("plan: %+v", p)
	}

	// A long plan: its start, and the confidence from its end.
	write(planFile, "é"+strings.Repeat("x", planTextMax)+"\nconfidence: 2/5\n")
	if p := readPlan(wt); p == nil || !p.Truncated || p.Confidence != 2 || len(p.Text) > planTextMax || !strings.HasPrefix(p.Text, "éx") {
		t.Errorf("long plan: truncated %v, confidence %d, %d bytes", p.Truncated, p.Confidence, len(p.Text))
	}

	// The worktree is the agent's: a link is not read, not even to a file
	// in it.
	write(".env", "SECRET=1\n")
	os.Remove(filepath.Join(wt, planFile))
	if err := os.Symlink(filepath.Join(wt, ".env"), filepath.Join(wt, planFile)); err != nil {
		t.Fatal(err)
	}
	if p := readPlan(wt); p != nil {
		t.Errorf("a link was read: %+v", p)
	}
	if planReady("claude", wt) {
		t.Error("a link counts as a plan")
	}
}

// A plan waits until a commit, a prompt agentctl sent, or a prompt in the
// agent's session log comes after it.
func TestPlanReady(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("GIT_COMMITTER_DATE", "2026-01-01T00:00:00+00:00")
	primary, wt, run := gitRepoWithOrigin(t)
	// The repo's own review prompt, which the watch's config does not have.
	os.WriteFile(filepath.Join(primary, ".agentctl.toml"), []byte("[prompts]\nreview = \"Look over the work on {branch}\"\n"), 0o644)

	if planReady("claude", wt) {
		t.Error("no plan is ready")
	}
	planAt := time.Now().Add(-time.Hour).Truncate(time.Second)
	os.MkdirAll(filepath.Join(wt, ".agentctl"), 0o755)
	os.WriteFile(filepath.Join(wt, planFile), []byte("Plan.\nconfidence: 4/5\n"), 0o644)
	os.Chtimes(filepath.Join(wt, planFile), planAt, planAt)
	if !planReady("claude", wt) {
		t.Error("a new plan is not ready")
	}

	stamp := func(d time.Duration) string { return planAt.Add(d).UTC().Format(time.RFC3339) }
	logDir := usage.ClaudeLogDir(wt)
	writeLines(t, filepath.Join(logDir, "s1.jsonl"),
		claudeUser(stamp(-time.Minute), "Your task is in .agentctl/prompt-feat-0a1b2c3d.md. Read it and do what it says."),
		claudeUser(stamp(time.Minute), "<task-notification>\n<task-id>b1</task-id> done</task-notification>"))
	writeLines(t, filepath.Join(logDir, "review.jsonl"),
		claudeUser(stamp(time.Minute), "Look over the work on you/feat"),
		claudeUser(stamp(2*time.Minute), "and the tests too"))
	// A reviewer's start goes in sent.jsonl too, but went to the reviewer.
	if err := sent.Record(wt, sent.FromReviewer, "Look over the work on you/feat"); err != nil {
		t.Fatal(err)
	}
	if !planReady("claude", wt) {
		t.Error("the task before the plan, a harness note or a reviewer answered it")
	}
	os.Remove(filepath.Join(wt, sent.File))

	writeLines(t, filepath.Join(logDir, "s2.jsonl"), claudeUser(stamp(2*time.Minute), "go on, but leave the migration out"))
	if planReady("claude", wt) {
		t.Error("your answer in the log does not count")
	}
	if !planReady("codex", wt) {
		t.Error("codex: its logs are not read, so only sent.jsonl counts")
	}
	os.Remove(filepath.Join(logDir, "s2.jsonl"))

	if err := sent.Record(wt, sent.FromPrompt, "Plan approved. Go on."); err != nil {
		t.Fatal(err)
	}
	if planReady("codex", wt) {
		t.Error("a prompt agentctl sent does not count")
	}
	os.Remove(filepath.Join(wt, sent.File))
	if !planReady("claude", wt) {
		t.Error("not ready again without the answers")
	}

	t.Setenv("GIT_COMMITTER_DATE", planAt.Add(time.Minute).Format(time.RFC3339))
	os.WriteFile(filepath.Join(wt, "b.txt"), []byte("b\n"), 0o644)
	run(wt, "add", "b.txt")
	run(wt, "commit", "-qm", "Add b")
	if planReady("claude", wt) {
		t.Error("a commit after the plan does not count")
	}
}
