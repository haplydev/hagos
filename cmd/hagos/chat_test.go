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
	t.Setenv("CODEX_HOME", "")
	chatMu.Lock()
	chatLogs, chatReviews = map[string]*chatLog{}, map[string]bool{}
	chatMu.Unlock()

	wt = filepath.Join(home, "dev", "myapp", ".worktrees", "eng-1")
	logDir = usage.ClaudeLogDir(wt)
	for _, dir := range []string{wt, logDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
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

	if msgs, _, readable := chatMessages("unknown", wt, review); readable || msgs != nil {
		t.Errorf("unknown: %v %v, want not readable", msgs, readable)
	}
	if msgs, more, readable := chatMessages("claude", wt, review); !readable || msgs != nil || more != 0 {
		t.Errorf("no logs: %v %d %v, want none, readable", msgs, more, readable)
	}

	writeChatLog(t, filepath.Join(logDir, "old.jsonl"), time.Hour, chatLine("user", "", "an old session"))
	writeChatLog(t, filepath.Join(logDir, "s1.jsonl"), time.Minute, ""+
		`{"type":"user","message":{"role":"user","content":"fix the login<system-reminder>notes</system-reminder>"}}`+"\n"+
		`{"type":"api-request-blob","hash":"1","message":{"role":"user","content":"fix the login"}}`+"\n"+
		`{"type":"api-request-blob","hash":"2","message":{"role":"user","content":[{"type":"tool_result","content":"ok"},{"type":"text","text":"Tool loaded."}]}}`+"\n"+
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

// What you send while Claude Code works is in the log as an attachment. It is
// yours like the rest. What other sessions and background tasks send the same
// way is not.
func TestChatMessagesSentWhileWorking(t *testing.T) {
	wt, logDir := chatEnv(t)
	queued := func(fields string) string {
		return `{"type":"attachment","timestamp":"2026-12-22T10:05:00Z","attachment":{"type":"queued_command",` + fields + `}}` + "\n"
	}
	writeChatLog(t, filepath.Join(logDir, "s1.jsonl"), 0, ""+
		chatLine("user", "", "fix the login")+
		chatLine("assistant", "m1", "Looking.")+
		queued(`"commandMode":"prompt","prompt":"and the logout","origin":{"kind":"human"},"timestamp":"2026-12-22T10:01:00Z"`)+
		queued(`"commandMode":"prompt","prompt":[{"type":"text","text":"an older log"},{"type":"image"}]`)+
		queued(`"commandMode":"prompt","prompt":"from another session","isMeta":true,"origin":{"kind":"peer"}`)+
		queued(`"commandMode":"prompt","prompt":"from a channel","origin":{"kind":"channel"}`)+
		queued(`"commandMode":"task-notification","prompt":"a task ended"`)+
		queued(`"commandMode":"prompt","prompt":""`)+
		queued(`"commandMode":"prompt","prompt":7`)+
		chatLine("assistant", "m2", `Both fixed. It said "queued_command".`))

	msgs, _, _ := chatMessages("claude", wt, noMark)
	want := `you: fix the login | agent: Looking. | you: and the logout | you: an older log | agent: Both fixed. It said "queued_command".`
	if got := chatTexts(msgs); got != want {
		t.Fatalf("messages = %q\nwant %q", got, want)
	}
	// The time you sent it, and when the log does not say, when it was read.
	sent, read := time.Date(2026, 12, 22, 10, 1, 0, 0, time.UTC), time.Date(2026, 12, 22, 10, 5, 0, 0, time.UTC)
	if !msgs[2].At.Equal(sent) || !msgs[3].At.Equal(read) {
		t.Errorf("times = %v, %v; want %v, %v", msgs[2].At, msgs[3].At, sent, read)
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

// Pi, Codex and Antigravity log what you send while they work like any other
// message. The lines are as in their real logs.
func TestChatSentWhileWorkingOtherHarnesses(t *testing.T) {
	const want = "you: fix the login | agent: Looking. | you: and the logout | agent: Both fixed."
	for kind, lines := range map[string][]string{
		"pi": {
			`{"type":"message","message":{"role":"user","content":[{"type":"text","text":"fix the login"}]}}`,
			`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"Looking."},{"type":"toolCall","id":"1","name":"bash"}]}}`,
			`{"type":"message","message":{"role":"toolResult","toolCallId":"1","content":[{"type":"text","text":"ok"}]}}`,
			`{"type":"message","message":{"role":"user","content":[{"type":"text","text":"and the logout"}]}}`,
			`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"Both fixed."}]}}`,
		},
		"codex": {
			`{"type":"event_msg","payload":{"type":"task_started"}}`,
			`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"fix the login"}]}}}`,
			`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","phase":"commentary","content":[{"type":"Text","text":"Looking."}]}}}`,
			`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","aggregated_output":"ok"}}}`,
			`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"and the logout"}]}}}`,
			`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","phase":"final_answer","content":[{"type":"Text","text":"Both fixed."}]}}}`,
			`{"type":"event_msg","payload":{"type":"task_complete"}}`,
		},
		"agy": {
			`{"step_index":0,"type":"USER_INPUT","content":"<USER_REQUEST>\nfix the login\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nThe current local time is: 2026-12-22T10:00:00+01:00.\n</ADDITIONAL_METADATA>"}`,
			`{"step_index":1,"type":"PLANNER_RESPONSE","content":"Looking.","tool_calls":[{"name":"run_command"}]}`,
			`{"step_index":2,"type":"GENERIC","content":"ok"}`,
			`{"step_index":3,"type":"USER_INPUT","content":"<USER_REQUEST>\nand the logout\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nnotes\n</ADDITIONAL_METADATA>\n<USER_SETTINGS_CHANGE>\nmore notes\n</USER_SETTINGS_CHANGE>"}`,
			`{"step_index":4,"type":"PLANNER_RESPONSE","content":"Both fixed."}`,
		},
	} {
		path := filepath.Join(t.TempDir(), "s.jsonl")
		writeLines(t, path, lines...)
		var chat chatLog
		hooksFor(kind).chat(path, 0, chat.add)
		if got := chatTexts(chat.msgs); got != want {
			t.Errorf("%s: messages = %q\nwant %q", kind, got, want)
		}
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

// Codex keeps every worktree's sessions together, in folders by date.
// The newest author's messages appear once even when both copies are logged.
func TestChatMessagesCodex(t *testing.T) {
	wt, _ := chatEnv(t)
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	day := filepath.Join(home, "sessions", "2026", "12", "22")
	if err := os.MkdirAll(day, 0o755); err != nil {
		t.Fatal(err)
	}

	// Even on a filesystem with coarse timestamps, the first file
	// below must change the folder's modification time.
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(day, old, old); err != nil {
		t.Fatal(err)
	}
	if msgs, more, readable := chatMessages("codex", wt, noMark); !readable || len(msgs) != 0 || more != 0 {
		t.Fatalf("no sessions: %v %d %v", msgs, more, readable)
	}

	meta := fmt.Sprintf(`{"type":"session_meta","payload":{"cwd":%q,"source":"cli","thread_source":"user"}}`+"\n", wt)
	setup := `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"# AGENTS.md instructions for /work\n..."},{"type":"input_text","text":"<environment_context>...</environment_context>"}]}}
{"type":"response_item","payload":{"type":"message","role":"developer","content":[{"type":"input_text","text":"instructions"}]}}
`
	first := meta + setup + `{"timestamp":"2026-12-22T10:00:00.123Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"fix it"},{"type":"input_text","text":"<image name=[Image #1] path=\"/tmp/pasted.png\">"},{"type":"input_image","image_url":"data:..."},{"type":"input_text","text":"</image>"},{"type":"input_text","text":"please"}]}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"fix it"},{"type":"text","text":"please"}]}}}
{"type":"response_item","payload":{"type":"reasoning","summary":[{"type":"summary_text","text":"private"}]}}
{"type":"response_item","payload":{"type":"function_call_output","output":"text"}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","aggregated_output":"output"}}}
{"timestamp":"2026-12-22T10:00:01Z","type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","phase":"commentary","content":[{"type":"Text","text":"Checking."}]}}}
`
	path := filepath.Join(day, "rollout-1.jsonl")
	writeChatLog(t, path, time.Minute, first)
	writeChatLog(t, filepath.Join(day, "old.jsonl"), time.Hour, meta+
		`{"type":"event_msg","payload":{"type":"user_message","message":"old"}}`+"\n")

	// These are all newer. None can supply the author's chat.
	other := `{"type":"event_msg","payload":{"type":"user_message","message":"wrong session"}}` + "\n"
	writeChatLog(t, filepath.Join(day, "neighbor.jsonl"), 0, strings.Replace(meta, wt, wt+"-2", 1)+other)
	writeChatLog(t, filepath.Join(day, "subagent.jsonl"), 0, strings.Replace(meta, `"cli"`, `{"subagent":{"thread_spawn":{}}}`, 1)+other)
	writeChatLog(t, filepath.Join(day, "guardian.jsonl"), 0, strings.Replace(meta, `"thread_source":"user"`, `"thread_source":"guardian_review"`, 1)+other)
	writeChatLog(t, filepath.Join(day, "missing-meta.jsonl"), 0, other)
	writeChatLog(t, filepath.Join(day, "review.jsonl"), 0, meta+setup+
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"Your task is in .hagos/prompt-review-eng-1-0a1b2c3d.md. Read it and do what it says."}]}}`+"\n"+other)
	writeChatLog(t, filepath.Join(day, "setup.jsonl"), 0, meta+setup)

	msgs, more, readable := chatMessages("codex", wt, noMark)
	if got := chatTexts(msgs); got != "you: fix it\n\nplease | agent: Checking." || !readable || more != 0 {
		t.Fatalf("messages = %q, %v, %d", got, readable, more)
	}
	if msgs[0].At.Nanosecond() != 123000000 || msgs[1].At.Second() != 1 {
		t.Errorf("timestamps = %v, %v", msgs[0].At, msgs[1].At)
	}

	// Across polls, the second copy of the update and a partial line
	// must not appear.
	next := `{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"Checking."}]}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"generated context"}],"internal_chat_message_metadata_passthrough":{"content_item_metadata":[{"provenance":{"type":"harness"}}]}}}
not JSON
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"AgentMessage","phase":"final_answer","content":[{"type":"Text","text":"Done."}]}}}
{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"Done."}]}}
`
	writeChatLog(t, path, 0, first+next[:strings.Index(next, "Done.")])
	msgs, _, _ = chatMessages("codex", wt, noMark)
	if len(msgs) != 2 {
		t.Fatalf("with a partial line: %q", chatTexts(msgs))
	}

	writeChatLog(t, path, 0, first+next)
	msgs, _, _ = chatMessages("codex", wt, noMark)
	if got := chatTexts(msgs); got != "you: fix it\n\nplease | agent: Checking. | agent: Done." {
		t.Fatalf("after append: %q", got)
	}
	if !msgs[1].Progress || msgs[2].Progress {
		t.Errorf("progress flags: %v", msgs)
	}
}

// Codex puts shell output and the labels around pasted images into
// user-role messages. Check image labels even with user provenance.
func TestChatCodexUserBlocks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	writeLines(t, path,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<user_shell_command>\n<command>pwd</command>\n<result>/tmp</result>\n</user_shell_command>"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<image name=[Image #12]>"},{"type":"input_image","image_url":"data:..."},{"type":"input_text","text":"</image>"},{"type":"input_text","text":"like this"}],"internal_chat_message_metadata_passthrough":{"content_item_metadata":[{"provenance":{"type":"user"}},{"provenance":{"type":"user"}},{"provenance":{"type":"user"}},{"provenance":{"type":"user"}}]}}}`,
		`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"like this"}]}}}`,
		// Literal tags in a conversation about markup are still text.
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"</image>"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"<image name=[Image #1]>"}]}}`)

	var chat chatLog
	codexReadLogFrom(path, 0, chat.add)

	if got := chatTexts(chat.msgs); got != "you: like this | you: </image> | agent: <image name=[Image #1]>" {
		t.Errorf("messages = %q", got)
	}
}

// Older logs can have just response items or just message events.
func TestChatMessagesCodexFormats(t *testing.T) {
	wt, _ := chatEnv(t)
	root := filepath.Join(usage.CodexHome(), "sessions")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	meta := fmt.Sprintf(`{"type":"session_meta","payload":{"cwd":%q}}`+"\n", wt)
	path := filepath.Join(root, "rollout.jsonl")
	writeChatLog(t, path, time.Hour, meta[:18])
	if msgs, _, _ := chatMessages("codex", wt, noMark); len(msgs) != 0 {
		t.Fatalf("partial header: %v", msgs)
	}

	items := meta + `{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}}
{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}}`
	writeChatLog(t, path, time.Minute, items)
	if msgs, _, _ := chatMessages("codex", wt, noMark); chatTexts(msgs) != "you: hi | agent: hello" {
		t.Errorf("response items: %q", chatTexts(msgs))
	}

	// A session resumed with another version can use a different
	// format. The older records must not hide new prompts and answers.
	writeChatLog(t, path, 0, items+"\n"+`{"type":"event_msg","payload":{"type":"user_message","message":"more"}}
{"type":"event_msg","payload":{"type":"agent_message","message":"ok"}}
`)
	if msgs, _, _ := chatMessages("codex", wt, noMark); chatTexts(msgs) != "you: hi | agent: hello | you: more | agent: ok" {
		t.Errorf("resumed session: %q", chatTexts(msgs))
	}

	writeChatLog(t, path, 0, meta+`{"type":"event_msg","payload":{"type":"user_message","message":"go"}}
{"type":"event_msg","payload":{"type":"user_message","message":"go"}}
{"type":"event_msg","payload":{"type":"agent_message","message":"ok"}}
{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":"ok"}}
`)
	if msgs, _, _ := chatMessages("codex", wt, noMark); chatTexts(msgs) != "you: go | you: go | agent: ok" {
		t.Errorf("message events: %q", chatTexts(msgs))
	}

	writeChatLog(t, path, 0, strings.Replace(meta, wt, wt+"-2", 1)+
		`{"type":"event_msg","payload":{"type":"agent_message","message":"other worktree"}}`+"\n")
	if msgs, _, _ := chatMessages("codex", wt, noMark); len(msgs) != 0 {
		t.Errorf("replaced by another session: %q", chatTexts(msgs))
	}
}

// Each new session can be in a new day folder. Two phones asking at once
// must see the same conversation, including through a worktree symlink.
func TestChatCodexIndex(t *testing.T) {
	wt, _ := chatEnv(t)
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(wt, alias); err != nil {
		t.Fatal(err)
	}

	root := filepath.Join(usage.CodexHome(), "sessions", "2026", "12")
	for _, day := range []string{"21", "22"} {
		folder := filepath.Join(root, day)
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		log := fmt.Sprintf(`{"type":"session_meta","payload":{"cwd":%q}}
{"type":"event_msg","payload":{"type":"user_message","message":%q}}
`, wt, day)
		age := time.Duration(0)
		if day == "21" {
			age = time.Hour
			old := time.Now().Add(-age)
			if err := os.Chtimes(root, old, old); err != nil {
				t.Fatal(err)
			}
		}
		writeChatLog(t, filepath.Join(folder, "rollout.jsonl"), age, log)

		done := make(chan string, 2)
		for _, dir := range []string{wt, alias} {
			go func() {
				msgs, _, _ := chatMessages("codex", dir, noMark)
				done <- chatTexts(msgs)
			}()
		}
		for range 2 {
			if got := <-done; got != "you: "+day {
				t.Errorf("day %s: %q", day, got)
			}
		}
	}
}
