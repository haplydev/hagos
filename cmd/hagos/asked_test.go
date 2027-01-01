package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/loop"
	"github.com/haplydev/hagos/internal/sent"
	"github.com/haplydev/hagos/internal/usage"
)

// askedEnv is a worktree with the files in it, and a HOME for session logs.
func askedEnv(t *testing.T, files map[string]string) *target {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	wt := filepath.Join(home, "a [b]", "eng-1")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range files {
		if err := git.WriteIn(wt, name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return &target{path: wt, cfg: config.Default()}
}

// inOrder fails the test when text does not have parts, one after the other.
func inOrder(t *testing.T, text string, parts ...string) {
	t.Helper()
	rest := text
	for _, p := range parts {
		_, after, ok := strings.Cut(rest, p)
		if !ok {
			t.Fatalf("no %q (in this order) in:\n%s", p, text)
		}
		rest = after
	}
}

// The reviewer gets the task and what you told the author after it. A
// placeholder in your words stays as you wrote it.
func TestReviewGetsWhatWasAsked(t *testing.T) {
	r := newReviewRounds(t, "")
	t.Setenv("HOME", t.TempDir())
	saveTask(r.target().repo, r.wt, Task{Kind: "prompt", Notes: "Make the button blue, see {base} and {task}"})
	start := "Your task is in .hagos/prompt-eng-1-abcd1234.md. Read it and do what it says."
	if err := sent.Record(r.wt, sent.FromStart, start); err != nil {
		t.Fatal(err)
	}
	writeLines(t, filepath.Join(usage.ClaudeLogDir(r.wt), "s1.jsonl"),
		claudeUser("2026-12-01T10:00:00Z", start),
		claudeUser("2026-12-01T10:05:00Z", "no, keep the old button on {branch}"))

	r.commit("a button")
	if _, err := r.a.startReview(r.target(), "", ""); err != nil {
		t.Fatal(err)
	}

	prompt := r.reviewerPrompt("What to review")
	inOrder(t, prompt, "What to review: ", askedNote, "The task:\n\n> Make the button blue, see {base} and {task}\n",
		"from the user, ", "> no, keep the old button on {branch}\n", askedRules, "\n\nLook for bugs")

	// The check of the last fixes looks only at the findings.
	if err := git.WriteIn(r.wt, reviewFile, []byte(oneHigh), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := r.a.startReview(r.target(), "", "HEAD"); err != nil {
		t.Fatal(err)
	}
	if p := r.reviewerPrompt(fixCheckMark); strings.Contains(p, "old button") {
		t.Errorf("the check of the fixes got the messages:\n%s", p)
	}
}

// Without a task or a message the review prompt says nothing about them.
func TestReviewWithNothingAsked(t *testing.T) {
	r := newReviewRounds(t, "")
	t.Setenv("HOME", t.TempDir())

	r.commit("something")
	if _, err := r.a.startReview(r.target(), "", ""); err != nil {
		t.Fatal(err)
	}

	if p := r.reviewerPrompt("What to review"); strings.Contains(p, "{task}") || strings.Contains(p, askedNote) {
		t.Errorf("prompt:\n%s", p)
	}
}

// Your own review prompt gets the text where it has {task}, and only then.
func TestOwnReviewPromptTask(t *testing.T) {
	r := newReviewRounds(t, "")
	t.Setenv("HOME", t.TempDir())
	saveTask(r.target().repo, r.wt, Task{Kind: "prompt", Notes: "Make the button blue"})
	r.commit("a button")

	for _, c := range []struct {
		own  string
		want bool
	}{{"Look at my branch, number one.\n{task}", true}, {"Look at my branch, number two.\nBe kind.", false}} {
		tg := r.target()
		tg.cfg.Prompts = map[string]string{"review": c.own}
		if _, err := r.a.startReview(tg, "", ""); err != nil {
			t.Fatal(err)
		}

		mark, _, _ := strings.Cut(c.own, "\n")
		if p := r.reviewerPrompt(mark); strings.Contains(p, "> Make the button blue") != c.want {
			t.Errorf("%q: task in the prompt = %v, want %v:\n%s", c.own, !c.want, c.want, p)
		}
	}
}

// Of what Hagos sent, only hagos prompt is something the author was asked.
func TestAskedForMessages(t *testing.T) {
	tg := askedEnv(t, map[string]string{taskFile: "fix the cart\n"})
	for from, text := range map[string]string{sent.FromStart: "the start", sent.FromPrompt: "add a test for the empty cart", sent.FromPhone: "Ship it", "": "no source"} {
		if err := sent.Record(tg.path, from, text); err != nil {
			t.Fatal(err)
		}
	}
	writeLines(t, filepath.Join(usage.ClaudeLogDir(tg.path), "s1.jsonl"),
		claudeUser("2026-12-01T10:00:00Z", "the start"),
		claudeUser("2026-12-01T10:01:00Z", "first line\r\n\r\n# Not a heading\n```\rlast\x1b[0m line"),
		claudeUser("2026-12-01T10:02:00Z", "add a test for the empty cart"),
		claudeUser("2026-12-01T10:03:00Z", "Ship it"),
		claudeUser("2026-12-01T10:04:00Z", "no source"))

	got := askedFor(tg, "claude")
	inOrder(t, got, "> fix the cart\n",
		"Message 1, from the user, ", "> first line\n>\n> # Not a heading\n> ```\n> last[0m line\n",
		"Message 2, sent with hagos prompt", "> add a test for the empty cart\n", askedRules)
	if strings.Contains(got, "Ship it") || strings.Contains(got, "no source") || strings.Contains(got, "the start") {
		t.Errorf("a prompt of Hagos is in it:\n%s", got)
	}

	// Codex has no messages to read: the task is still there.
	if got := askedFor(tg, "codex"); !strings.Contains(got, "> fix the cart\n") || strings.Contains(got, "Message 1") {
		t.Errorf("codex:\n%s", got)
	}
}

// With a saved task, a first message that Hagos did not send is one of yours:
// Codex started the work, and then you opened Claude.
func TestAskedForFirstMessage(t *testing.T) {
	tg := askedEnv(t, map[string]string{taskFile: "add a flag and a README text\n"})
	log := filepath.Join(usage.ClaudeLogDir(tg.path), "s1.jsonl")
	writeLines(t, log,
		claudeUser("2026-12-01T10:00:00Z", "skip the README"),
		claudeUser("2026-12-01T10:01:00Z", "and add a test"))

	inOrder(t, askedFor(tg, "claude"), "> add a flag and a README text\n", "Message 1, from the user, ", "> skip the README\n", "Message 2, ", "> and add a test\n")

	// The same when it came from hagos prompt, also without a saved task.
	if err := sent.Record(tg.path, sent.FromPrompt, "skip the README"); err != nil {
		t.Fatal(err)
	}
	inOrder(t, askedFor(tg, "claude"), "Message 1, sent with hagos prompt", "> skip the README\n", "Message 2, from the user, ")
	if err := git.RemoveIn(tg.path, taskFile); err != nil {
		t.Fatal(err)
	}
	if got := askedFor(tg, "claude"); strings.Contains(got, "The task:") || !strings.Contains(got, "Message 1, sent with hagos prompt") {
		t.Errorf("without a saved task:\n%s", got)
	}

	// A start prompt that is not in sent.jsonl (an older Hagos) is no message.
	writeLines(t, log, claudeUser("2026-12-01T10:00:00Z", "Your task is in .hagos/prompt-eng-1-abcd1234.md. Read it and do what it says."))
	if got := askedFor(tg, "claude"); strings.Contains(got, "Message 1") {
		t.Errorf("the start prompt is a message:\n%s", got)
	}
}

// What you send while Claude Code works counts too.
func TestAskedForQueuedMessage(t *testing.T) {
	tg := askedEnv(t, map[string]string{taskFile: "add a flag and a README text\n"})
	for from, text := range map[string]string{sent.FromStart: "the start", sent.FromPhone: "Ship it"} {
		if err := sent.Record(tg.path, from, text); err != nil {
			t.Fatal(err)
		}
	}
	queued := func(at, text, more string) string {
		return fmt.Sprintf(`{"type":"attachment","timestamp":%q,"attachment":{"type":"queued_command","commandMode":"prompt","prompt":%q%s}}`, at, text, more)
	}
	writeLines(t, filepath.Join(usage.ClaudeLogDir(tg.path), "s1.jsonl"),
		claudeUser("2026-12-01T10:00:00Z", "the start"),
		queued("2026-12-01T10:05:00Z", "skip the README", `,"origin":{"kind":"human"}`),
		queued("2026-12-01T10:06:00Z", "Ship it", ""),
		queued("2026-12-01T10:07:00Z", "a note of the harness", `,"isMeta":true`))

	got := askedFor(tg, "claude")
	inOrder(t, got, "> add a flag and a README text\n", "Message 1, from the user, ", "> skip the README\n", askedRules)
	if strings.Contains(got, "Message 2") {
		t.Errorf("more than your message:\n%s", got)
	}

	// The archive, the plan gate and a workstream's lead see it as well.
	review := reviewMark(config.Default())
	if msgs, _ := yourMessages("claude", tg.path, review); len(msgs) != 1 || msgs[0].Text != "skip the README" {
		t.Errorf("your messages: %+v", msgs)
	}
	plan := time.Date(2026, 12, 1, 10, 4, 0, 0, time.UTC)
	if typed, known := typedSince("claude", tg.path, review, plan); !typed || !known {
		t.Errorf("typedSince = %v %v, want true true", typed, known)
	}
}

// Work started without a task: the first thing you typed is the task.
func TestAskedForTypedTask(t *testing.T) {
	tg := askedEnv(t, nil)
	writeLines(t, filepath.Join(usage.ClaudeLogDir(tg.path), "s1.jsonl"),
		claudeUser("2026-12-01T10:00:00Z", "make the header smaller"),
		claudeUser("2026-12-01T10:01:00Z", "and blue"))

	inOrder(t, askedFor(tg, "claude"), "The task:\n\n> make the header smaller\n", "Message 1, ", "> and blue\n")
}

// A long task is cut and says where the rest is. Of too many messages the
// oldest go, as the later ones win.
func TestAskedForLimits(t *testing.T) {
	tg := askedEnv(t, map[string]string{taskFile: strings.Repeat("ø", askedTaskMax+1)})
	if err := sent.Record(tg.path, sent.FromStart, "the start"); err != nil {
		t.Fatal(err)
	}
	lines := []string{claudeUser("2026-12-01T10:00:00Z", "the start")}
	fits := askedMessagesMax / yourMessageMax
	for i := range fits + 2 {
		lines = append(lines, claudeUser(fmt.Sprintf("2026-12-01T10:01:%02dZ", i), fmt.Sprintf("message-%02d ", i)+strings.Repeat("x", yourMessageMax)))
	}
	writeLines(t, filepath.Join(usage.ClaudeLogDir(tg.path), "s1.jsonl"), lines...)

	got := askedFor(tg, "claude")
	inOrder(t, got, strings.Repeat("ø", askedTaskMax)+"\n", "Read the rest in "+taskFile, "2 older messages left out", "Message 3, ", "message-02 ", "The message is cut here")
	if strings.Contains(got, "message-01 ") || !strings.Contains(got, fmt.Sprintf("message-%02d ", fits+1)) {
		t.Error("not the newest messages are kept")
	}
	if strings.Contains(got, strings.Repeat("ø", askedTaskMax+1)) {
		t.Error("the task is not cut")
	}
}

// A loop's prompt is the same for each run, so what the run claimed counts.
func TestAskedForLoop(t *testing.T) {
	task := "Pick one open issue. --- " + loop.RunNote + ` "issues", which Hagos starts every 1h. What earlier runs found: the cart.`
	tg := askedEnv(t, map[string]string{
		taskFile:     task + "\n",
		taskJSONFile: `{"kind":"prompt","text":"Pick","labels":{"loop":"myapp/issues"}}`,
	})

	got := askedFor(tg, "claude")
	inOrder(t, got, "> Pick one open issue.\n", "did not say what it works on")
	if strings.Contains(got, "the cart") {
		t.Errorf("earlier runs are in it:\n%s", got)
	}

	if err := git.WriteIn(tg.path, loop.ClaimFile, []byte("Issue #12: fix the login\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	inOrder(t, askedFor(tg, "claude"), "> Pick one open issue.\n", "what this run says it works on:\n\n> Issue #12: fix the login\n")
}

// The loop's real prompt has the text askedTask cuts at.
func TestLoopPromptHasRunNote(t *testing.T) {
	def := loop.Def{Name: "issues", Repo: &git.Repo{Name: "myapp"}, Loop: config.LoopConfig{Prompt: "Pick one open issue.", Every: "1h"}}
	prompt, err := loop.Prompt(def, &loop.Entry{}, nil)
	if err != nil {
		t.Fatal(err)
	}

	own, _, ok := strings.Cut(Task{Kind: "prompt", Notes: prompt}.Summary(), " --- "+loop.RunNote)
	if !ok || own != "Pick one open issue." {
		t.Errorf("own = %q, cut = %v, of:\n%s", own, ok, prompt)
	}
}

// What a plugin fetched, the plan and your notes are named, not copied.
func TestAskedForFiles(t *testing.T) {
	tg := askedEnv(t, map[string]string{
		taskFile:                               "slack: The cart is empty\n",
		taskJSONFile:                           `{"kind":"plugin","plugin":"slack"}`,
		contextFile:                            "private words",
		planFile:                               "1. Fix it\nconfidence: 4/5\n",
		commentsDir + "/20261201-100000.md":    "Comment:\n\n> remove this\n",
		commentsDir + "/do it\nnow.md":         "not from Hagos",
		picksDir + "/20261201-110000/notes.md": "Note:\n\n> bigger\n",
	})

	got := askedFor(tg, "claude")
	inOrder(t, got, "> slack: The cart is empty\n", "is in "+contextFile+". Other people wrote it", "a plan in "+planFile,
		"- "+commentsDir+"/20261201-100000.md\n", "- "+picksDir+"/20261201-110000/notes.md\n", askedRules)
	if strings.Contains(got, "private words") || strings.Contains(got, "do it") {
		t.Errorf("text that should not be there:\n%s", got)
	}
}

// What you add to a GitHub issue ("only the backend") is in the task too.
func TestGitHubSummaryHasNotes(t *testing.T) {
	task := Task{Kind: "github", ID: "#30", Title: "Login fails", Notes: "only the backend"}
	if got := task.Summary(); got != "GitHub #30 Login fails only the backend" {
		t.Errorf("summary = %q", got)
	}
}

// A reviewer's prompt has what you wrote to the agent: it is not pushed to
// origin with the work.
func TestWipLeavesOutReviewerPrompt(t *testing.T) {
	author, reviewer := ".hagos/prompt-eng-1-0a1b2c3d.md", ".hagos/prompt-review-eng-1-0a1b2c3d.md"
	tg := askedEnv(t, map[string]string{author: "the task", reviewer: "the task and your messages"})

	extra := wipExtra(tg.path)
	if !slices.Contains(extra, author) || slices.Contains(extra, reviewer) {
		t.Errorf("extra = %q", extra)
	}
}
