package main

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/grok"
)

func grokChatLogs(dir string) []string {
	return grok.Files(dir, "updates.jsonl")
}

// A subagent can be a fork containing a copy of the author's messages.
// Check the summary only for logs we actually read, once on first use.
func hiddenGrokSession(path string) bool {
	s, err := grok.ReadSummary(path)
	return err != nil || s.Hidden || s.Subagent()
}

// updates.jsonl holds ACP notifications. Only the public text chunks
// belong in Chat. Tool output and thoughts can also contain arbitrary text.
type grokUpdate struct {
	Kind   string `json:"sessionUpdate"`
	Target *int   `json:"target_prompt_index"`
	Meta   struct {
		Host         bool `json:"hostTurn"`
		Prompt       *int `json:"promptIndex"`
		Interjection bool `json:"interjection"`
	} `json:"_meta"`
	Content json.RawMessage `json:"content"`
}

type grokContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
	Meta struct {
		Bash        *string `json:"bash_command"`
		DisplayText *string `json:"displayText"`
	} `json:"_meta"`
}

func grokReadChat(path string, c *chatLog) int64 {
	if c.end == 0 && hiddenGrokSession(path) {
		c.skip = true
		return 0
	}
	c.skip = false

	var messages []logMessage
	var prompts []int // index of each prompt, for rewind_marker
	seenIndex := false
	var text strings.Builder
	var current logMessage
	var index *int
	replay := false
	flush := func() {
		if text.Len() != 0 {
			current.text = text.String()
			messages = append(messages, current)
			text.Reset()
		}
		current = logMessage{}
		index = nil
	}

	end := readLogLines(path, c.end, func(line []byte) {
		if replay || !bytes.Contains(line, []byte(`"sessionUpdate"`)) {
			return
		}
		var event struct {
			Timestamp int64  `json:"timestamp"`
			Method    string `json:"method"`
			Params    struct {
				Update grokUpdate `json:"update"`
			} `json:"params"`
			Update grokUpdate `json:"update"` // legacy form without the envelope
		}
		if json.Unmarshal(line, &event) != nil {
			return
		}
		u := event.Params.Update
		if event.Method == "" && u.Kind == "" {
			u = event.Update
		}
		if event.Method == "_x.ai/session/update" && u.Kind == "rewind_marker" && u.Target != nil && *u.Target >= 0 {
			// A rewind can reach before the cached page of chat. Replay
			// the log once to find the surviving prompts in that case.
			if c.end > 0 {
				replay = true
				return
			}
			flush()
			if n := *u.Target; n < len(prompts) {
				messages = messages[:prompts[n]]
				prompts = prompts[:n]
			}
			return
		}
		if event.Method != "" && event.Method != "session/update" {
			return
		}
		if u.Kind == "tool_call" || u.Kind == "tool_call_update" || u.Meta.Host {
			flush()
			// Break the stream even if the tool runs between two polls.
			if len(messages) == 0 || messages[len(messages)-1].role != "" {
				messages = append(messages, logMessage{})
			}
			return
		}
		if u.Kind != "user_message_chunk" && u.Kind != "agent_message_chunk" {
			return
		}
		var content grokContent
		if json.Unmarshal(u.Content, &content) != nil || content.Type != "text" || content.Meta.Bash != nil {
			return
		}
		// For mid-turn messages, text includes instructions for the model.
		if u.Kind == "user_message_chunk" && content.Meta.DisplayText != nil {
			content.Text = *content.Meta.DisplayText
		}
		if content.Text == "" {
			return
		}
		switch u.Kind {
		case "user_message_chunk":
			if current.role != "user" || u.Meta.Interjection || index == nil || u.Meta.Prompt == nil || *index != *u.Meta.Prompt {
				flush()
				current.role = "user"
				index = u.Meta.Prompt
				// Legacy logs have no indices. After the first indexed
				// prompt, unindexed interjections don't advance a rewind.
				if index != nil || !seenIndex {
					prompts = append(prompts, len(messages))
				}
				seenIndex = seenIndex || index != nil
				if index != nil && !u.Meta.Interjection {
					current.id = "prompt-" + strconv.Itoa(*index)
					// A prompt split across polls must be reassembled
					// before deciding if it names a task or review file.
					if len(messages) == 0 && c.lastID == current.id {
						replay = true
						return
					}
				}
			}
		case "agent_message_chunk":
			if current.role != "assistant" {
				flush()
				current.role = "assistant"
			}
		}
		if event.Timestamp > 0 {
			current.at = time.Unix(event.Timestamp, 0)
		}
		text.WriteString(content.Text)
	})
	if replay {
		*c = chatLog{dir: c.dir}
		return grokReadChat(path, c)
	}
	flush()

	for _, m := range messages {
		switch m.role {
		case "":
			c.lastID = ""
		case "user":
			c.add(m)
			c.lastID = m.id
		case "assistant":
			// ACP deltas can split a word. Join them without the paragraph
			// separator used for separate Claude content blocks.
			if c.lastID == "grok" {
				last := &c.msgs[len(c.msgs)-1]
				if !last.Truncated {
					last.Text, last.Truncated = chatText(last.Text + m.text)
				}
				last.At = m.at
			} else {
				m.id = "grok"
				c.add(m)
			}
		}
	}
	return end
}
