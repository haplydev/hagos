package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/phone"
	"github.com/haplydev/hagos/internal/usage"
)

// chatEnv gives a test its own home, an empty chat cache, and the log
// folder of a worktree's Claude Code sessions.
func chatEnv(t *testing.T) (wt, logDir string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	chatMu.Lock()
	chatLogs, chatReviews = map[string]*chatLog{}, map[string]bool{}
	chatMu.Unlock()

	wt = filepath.Join(home, "dev", "myapp", ".worktrees", "eng-1")
	logDir = usage.ClaudeLogDir(wt)
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return wt, logDir
}

// writeChatLog writes a session log, last changed age ago.
func writeChatLog(t *testing.T, path string, age time.Duration, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-age)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// chatLine is a line of a Claude Code log with a text message.
func chatLine(role, id, text string) string {
	return fmt.Sprintf(`{"type":%q,"timestamp":"2026-12-22T10:00:00Z","message":{"id":%q,"role":%q,"content":[{"type":"text","text":%q}]}}`+"\n", role, id, role, text)
}

// noMark is a repo whose review prompt is too short to tell.
func noMark() string { return "" }

func chatTexts(msgs []phone.Message) string {
	var out []string
	for _, m := range msgs {
		out = append(out, m.From+": "+m.Text)
	}
	return strings.Join(out, " | ")
}

// The Chat tab gets your prompts and the agent's text, from the newest
// log that is not a reviewer's, without the harness's own notes.
func TestChatMessages(t *testing.T) {
	wt, logDir := chatEnv(t)
	// The repo's review prompt, which the hub's config does not have.
	cfg := config.Default()
	cfg.Prompts = map[string]string{"review": "Check this branch carefully: {branch}"}
	looked := 0
	review := func() string {
		looked++
		// It runs git: other agents' chats must not wait for it.
		if !chatMu.TryLock() {
			t.Error("the review mark is looked up with chatMu held")
		} else {
			chatMu.Unlock()
		}
		return reviewMark(cfg)
	}

	if msgs, _, readable := chatMessages("codex", wt, review); readable || msgs != nil {
		t.Errorf("codex: %v %v, want not readable", msgs, readable)
	}
	if msgs, more, readable := chatMessages("claude", wt, review); !readable || msgs != nil || more != 0 {
		t.Errorf("no logs: %v %d %v, want none, readable", msgs, more, readable)
	}

	writeChatLog(t, filepath.Join(logDir, "old.jsonl"), time.Hour, chatLine("user", "", "an old session"))
	writeChatLog(t, filepath.Join(logDir, "s1.jsonl"), time.Minute, ""+
		`{"type":"user","message":{"role":"user","content":"fix the login<system-reminder>notes</system-reminder>"}}`+"\n"+
		chatLine("assistant", "m1", "Looking.")+
		`{"type":"assistant","message":{"id":"m1","role":"assistant","content":[{"type":"tool_use","name":"Bash"}]}}`+"\n"+
		chatLine("assistant", "m1", "Found it.")+
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"ok"}]}}`+"\n"+
		`{"type":"assistant","isSidechain":true,"message":{"id":"x","role":"assistant","content":[{"type":"text","text":"a subagent"}]}}`+"\n"+
		chatLine("assistant", "m2", "Fixed.")+
		chatLine("user", "", "<task-notification><task-id>1</task-id></task-notification>")+
		`{"type":"user","isMeta":true,"message":{"role":"user","content":"<local-command-caveat>Caveat</local-command-caveat>"}}`+"\n"+
		chatLine("user", "", "<command-name>/cost</command-name>")+
		chatLine("user", "", "thanks"))
	// Newer, but reviewers' (one from a prompt file, one with the repo's
	// review prompt typed), and one with no messages yet.
	writeChatLog(t, filepath.Join(logDir, "review.jsonl"), 0, ""+
		chatLine("user", "", "Your task is in .hagos/prompt-review-eng-1-0a1b2c3d.md. Read it and do what it says.")+
		chatLine("assistant", "r1", "No findings."))
	writeChatLog(t, filepath.Join(logDir, "typed-review.jsonl"), 0, ""+
		chatLine("user", "", "Check this branch carefully: you/eng-1")+
		chatLine("assistant", "r2", "Two findings."))
	writeChatLog(t, filepath.Join(logDir, "empty.jsonl"), 0, `{"type":"summary","summary":"x"}`+"\n")

	msgs, more, readable := chatMessages("claude", wt, review)
	want := "you: fix the login | agent: Looking.\n\nFound it. | agent: Fixed. | you: thanks"
	if got := chatTexts(msgs); got != want || more != 0 || !readable {
		t.Errorf("messages = %q, %d, %v\nwant %q", got, more, readable, want)
	}
	if !msgs[0].At.IsZero() || !msgs[1].At.Equal(time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("times = %v, %v; want none, then the log's", msgs[0].At, msgs[1].At)
	}

	// The next poll knows which logs are whose: the repo's config is not
	// read again.
	chatMessages("claude", wt, review)
	if looked != 1 {
		t.Errorf("the review mark was looked up %d times, want once", looked)
	}

	// Many review rounds since: their logs are read once, and the author's
	// log is still found.
	for i := range chatTried + 2 {
		writeChatLog(t, filepath.Join(logDir, fmt.Sprintf("review-%d.jsonl", i)), 0,
			chatLine("user", "", fmt.Sprintf("Your task is in .hagos/prompt-review-eng-1-%08d.md. Read it and do what it says.", i)))
	}
	if again, _, _ := chatMessages("claude", wt, review); chatTexts(again) != want {
		t.Errorf("after %d reviews = %q", chatTried+2, chatTexts(again))
	}
	chatMu.Lock()
	reviews, kept := len(chatReviews), chatLogs[filepath.Join(logDir, "review.jsonl")]
	chatMu.Unlock()
	if reviews != chatTried+4 || kept != nil {
		t.Errorf("%d reviewers' logs remembered, want %d, and their messages not kept (%v)", reviews, chatTried+4, kept)
	}

	// The slice is the caller's: changing it changes nothing kept.
	msgs[0].Text = "changed"
	if again, _, _ := chatMessages("claude", wt, review); again[0].Text != "fix the login" {
		t.Errorf("after the caller changed its copy: %q", again[0].Text)
	}
}

// A log that grew is read on from where the last read stopped, a line the
// harness is still writing waits for its end, and a log written again is
// read again from the start.
func TestChatMessagesGrow(t *testing.T) {
	wt, logDir := chatEnv(t)
	path := filepath.Join(logDir, "s1.jsonl")
	first := chatLine("user", "", "go") + chatLine("assistant", "m1", "On it.")
	writeChatLog(t, path, time.Minute, first)
	read := func() string {
		t.Helper()
		msgs, _, _ := chatMessages("claude", wt, noMark)
		return chatTexts(msgs)
	}

	if got := read(); got != "you: go | agent: On it." {
		t.Fatalf("first read = %q", got)
	}

	// Half a line: not yet.
	next := chatLine("assistant", "m2", "Done.")
	writeChatLog(t, path, 0, first+next[:20])
	if got := read(); got != "you: go | agent: On it." {
		t.Errorf("with half a line = %q, want it left for later", got)
	}
	chatMu.Lock()
	end := chatLogs[path].end
	chatMu.Unlock()
	if end != int64(len(first)) {
		t.Errorf("read up to %d, want %d: the end of the last whole line", end, len(first))
	}

	// The rest of it, and the next block of the same answer.
	writeChatLog(t, path, 0, first+next+chatLine("assistant", "m2", "Tests pass."))
	if got := read(); got != "you: go | agent: On it. | agent: Done.\n\nTests pass." {
		t.Errorf("after it grew = %q", got)
	}

	// Written again, longer, with other lines: read from the start.
	chatMu.Lock()
	end = chatLogs[path].end
	chatMu.Unlock()
	answer := strings.TrimSpace(strings.Repeat("a long answer ", 50))
	again := chatLine("user", "", "a new start") + chatLine("assistant", "n1", answer)
	if int64(len(again)) <= end {
		t.Fatalf("the log written again is %d bytes, not more than the %d read", len(again), end)
	}
	writeChatLog(t, path, 0, again)
	if got := read(); got != "you: a new start | agent: "+answer {
		t.Errorf("after it was written again = %q", got)
	}

	// Shorter: read from the start.
	writeChatLog(t, path, 0, chatLine("user", "", "hi"))
	if got := read(); got != "you: hi" {
		t.Errorf("after it got shorter = %q", got)
	}

	// Gone: no messages, and nothing kept of it once the app has not
	// asked for a while.
	os.Remove(path)
	if got := read(); got != "" {
		t.Errorf("after it was removed = %q", got)
	}
	chatMu.Lock()
	chatLogs[path].used = time.Now().Add(-chatKeep - time.Second)
	chatMu.Unlock()
	read()
	chatMu.Lock()
	_, kept := chatLogs[path]
	chatMu.Unlock()
	if kept {
		t.Error("a removed log is still kept")
	}
}

// A long log gives the newest chatMax messages, and a long message the
// start of it, and both say so.
func TestChatMessagesLimits(t *testing.T) {
	wt, logDir := chatEnv(t)
	var log strings.Builder
	for i := range chatMax + 5 {
		log.WriteString(chatLine("user", "", fmt.Sprintf("prompt %d", i)))
	}
	long := strings.Repeat("ø", chatTextMax-3)
	log.WriteString(chatLine("assistant", "m1", long))
	log.WriteString(chatLine("assistant", "m1", "more words"))
	log.WriteString(chatLine("assistant", "m1", "and these are left out"))
	writeChatLog(t, filepath.Join(logDir, "s1.jsonl"), 0, log.String())

	msgs, more, _ := chatMessages("claude", wt, noMark)
	if len(msgs) != chatMax || more != 6 || msgs[0].Text != "prompt 6" {
		t.Fatalf("%d messages, %d more, first %q; want %d, 6, prompt 6", len(msgs), more, msgs[0].Text, chatMax)
	}
	last := msgs[len(msgs)-1]
	if !last.Truncated || len([]rune(last.Text)) != chatTextMax || !strings.HasPrefix(last.Text, long+"\n\nm") || msgs[0].Truncated {
		t.Errorf("long answer: truncated %v, %d characters, ends %q", last.Truncated, len([]rune(last.Text)), last.Text[len(last.Text)-10:])
	}
}

// Antigravity: the prompt without its tags, and a step logged again takes
// the place of what it said before.
func TestChatMessagesAgy(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	wt := filepath.Join(home, "dev", "app")
	os.MkdirAll(wt, 0o755)
	chatMu.Lock()
	chatLogs, chatReviews = map[string]*chatLog{}, map[string]bool{}
	chatMu.Unlock()

	writeAgyConv(t, home, "conv-1", wt, "Totals", time.Now(), []string{
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-12-22T10:00:00Z","content":"<USER_REQUEST>\nfix the totals\n</USER_REQUEST>"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-12-22T10:00:02Z","content":"Let me check."}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-12-22T10:00:03Z","content":"Let me check the totals."}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","created_at":"2026-12-22T10:00:05Z","content":""}`,
		`{"step_index":3,"type":"PLANNER_RESPONSE","created_at":"2026-12-22T10:00:09Z","content":"Fixed."}`,
	}, nil)

	msgs, _, readable := chatMessages("agy", wt, noMark)
	want := "you: fix the totals | agent: Let me check the totals. | agent: Fixed."
	if got := chatTexts(msgs); got != want || !readable {
		t.Errorf("messages = %q, %v; want %q", got, readable, want)
	}
}
