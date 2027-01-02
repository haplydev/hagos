package main

import (
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestChatMessagesGrok(t *testing.T) {
	wt, _ := chatEnv(t)
	t.Setenv("GROK_HOME", "")
	root := filepath.Join(os.Getenv("HOME"), ".grok", "sessions", url.PathEscape(wt))
	for _, name := range []string{"author", "review", "child"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const prompt = `{"timestamp":1770000000,"method":"session/update","params":{"update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"task"}}}}` + "\n"
	const reply = `{"timestamp":1770000001,"method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Checking "}}}}` + "\n"
	writeChatLog(t, filepath.Join(root, "child", "summary.json"), 0, `{"session_kind":"subagent_fork"}`)
	writeChatLog(t, filepath.Join(root, "child", "updates.jsonl"), 0, strings.Replace(prompt, "task", "child", 1))
	writeChatLog(t, filepath.Join(root, "review", "updates.jsonl"), 0, strings.Replace(prompt, "task", "Your task is in .hagos/prompt-review-eng-1-0a1b2c3d.md. Read it and do what it says.", 1))
	path := filepath.Join(root, "author", "updates.jsonl")
	start := prompt + `{"params":{"update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"thought"}}}}
{"params":{"update":{"sessionUpdate":"user_message_chunk","_meta":{"hostTurn":true},"content":{"type":"text","text":"host"}}}}
{"params":{"update":{"sessionUpdate":"user_message_chunk","content":{"type":"text","text":"shell","_meta":{"bash_command":"ls"}}}}}
` + reply
	next := strings.Replace(reply, "Checking ", "now.", 1)
	writeChatLog(t, path, time.Hour, start+next[:42])

	msgs, _, readable := chatMessages("grok", wt, noMark)
	if !readable || chatTexts(msgs) != "you: task | agent: Checking " || msgs[1].At.Unix() != 1770000001 {
		t.Fatalf("first read: %+v, %v", msgs, readable)
	}

	body := start + next + `{"params":{"update":{"sessionUpdate":"tool_call","title":"private tool data"}}}
{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Done."}}}
` + strings.Replace(prompt, "task", "old", 1)
	writeChatLog(t, path, time.Hour, body)

	msgs, _, _ = chatMessages("grok-build", wt, noMark)
	if got := chatTexts(msgs); got != "you: task | agent: Checking now. | agent: Done. | you: old" {
		t.Errorf("after append: %q", got)
	}

	writeChatLog(t, path, time.Hour, body+`{"method":"_x.ai/session/update","params":{"update":{"sessionUpdate":"rewind_marker","target_prompt_index":1}}}
`+strings.Replace(prompt, "task", "new", 1))
	msgs, _, _ = chatMessages("grok", wt, noMark)
	if got := chatTexts(msgs); got != "you: task | agent: Checking now. | agent: Done. | you: new" {
		t.Errorf("after rewind: %q", got)
	}
}

func TestGrokPromptAcrossPolls(t *testing.T) {
	wt, _ := chatEnv(t)
	t.Setenv("GROK_HOME", t.TempDir())
	dir := filepath.Join(os.Getenv("GROK_HOME"), "sessions", url.PathEscape(wt), "cli")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "updates.jsonl")
	const start = `{"params":{"update":{"sessionUpdate":"user_message_chunk","_meta":{"promptIndex":0},"content":{"type":"text","text":"Check "}}}}
`
	writeChatLog(t, path, 0, start)
	msgs, _, _ := chatMessages("grok", wt, noMark)
	if got := chatTexts(msgs); got != "you: Check" {
		t.Fatalf("first poll: %q", got)
	}

	body := start + strings.Replace(start, "Check ", "the cart.", 1) + `{"params":{"update":{"sessionUpdate":"user_message_chunk","_meta":{"interjection":true},"content":{"type":"text","text":"The user sent a message while you were working:\n<user_query>\nAlso login.\n</user_query>\nIf the user is asking for a response, address the user first. After replying, complete any unfinished tasks.","_meta":{"displayText":"Also login."}}}}}
{"params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"OK"}}}}
{"params":{"update":{"sessionUpdate":"tool_call_update","content":[{"type":"text","text":"private"}]}}}
`
	writeChatLog(t, path, 0, body)
	msgs, _, _ = chatMessages("grok", wt, noMark)
	if got := chatTexts(msgs); got != "you: Check the cart. | you: Also login. | agent: OK" {
		t.Errorf("second poll: %q", got)
	}

	// The interjection belongs to prompt 0. Rewinding to 1 replaces
	// the next prompt and keeps both the interjection and its answer.
	writeChatLog(t, path, 0, body+`{"params":{"update":{"sessionUpdate":"user_message_chunk","_meta":{"promptIndex":1},"content":{"type":"text","text":"Old prompt"}}}}
{"method":"_x.ai/session/update","params":{"update":{"sessionUpdate":"rewind_marker","target_prompt_index":1}}}
{"params":{"update":{"sessionUpdate":"user_message_chunk","_meta":{"promptIndex":1},"content":{"type":"text","text":"New prompt"}}}}
`)
	msgs, _, _ = chatMessages("grok", wt, noMark)
	if got := chatTexts(msgs); got != "you: Check the cart. | you: Also login. | agent: OK | you: New prompt" {
		t.Errorf("after rewind: %q", got)
	}
}
