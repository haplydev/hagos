package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/hanse/agentctl/internal/sent"
	"github.com/hanse/agentctl/internal/usage"
)

// What you type to an agent after its first prompt ("no, use X", "don't
// touch the migrations") is the best source of rules for the next agents.
// The archive keeps it as your_messages: the prompts in the agent's session
// logs, without the first (the task) and without the ones agentctl sent
// itself, which it lists in .agentctl/sent.jsonl.

// yourMessage is a message you wrote to a worktree's agent.
type yourMessage struct {
	Text      string     `json:"text"`
	Truncated bool       `json:"truncated,omitempty"` // Text is only the first yourMessageMax characters
	At        *time.Time `json:"at,omitempty"`        // when, if the log says
}

const (
	yourMessageMax  = 4000 // characters of one message
	yourMessagesMax = 100  // messages in one record
)

// logPrompt is a prompt in a session log.
type logPrompt struct {
	text string
	at   time.Time // zero when the log does not say
}

// logPrompts are the prompts in a Claude Code or Pi session log, in order.
func logPrompts(path string) []logPrompt {
	var out []logPrompt
	readLog(path, func(m logMessage) {
		if m.role == "user" && isPrompt(m.text, m.meta) {
			out = append(out, logPrompt{m.text, m.at})
		}
	})
	return out
}

// agyLogPrompts are the prompts in an Antigravity session log, in order.
func agyLogPrompts(path string) []logPrompt {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []logPrompt
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if bytes.Contains(line, []byte(`"USER_INPUT"`)) {
			var s usage.AgyStep
			if json.Unmarshal(line, &s) == nil && s.Type == "USER_INPUT" && strings.TrimSpace(s.Content) != "" {
				at, _ := time.Parse(time.RFC3339, s.CreatedAt)
				out = append(out, logPrompt{strings.TrimSpace(s.Content), at})
			}
		}
		if err != nil {
			break
		}
	}
	return out
}

// systemReminder is a note Claude Code adds to a message you typed.
var systemReminder = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)

// typedText is the part of a prompt you typed, or "" when the harness wrote
// all of it: a note that a background task is done, or that you stopped
// the agent.
func typedText(text string) string {
	text = strings.TrimSpace(systemReminder.ReplaceAllString(text, ""))
	for _, p := range []string{"<task-notification>", "<task-id>", "[Request interrupted by user"} {
		if strings.HasPrefix(text, p) {
			return ""
		}
	}
	return text
}

// yourMessages are the messages you wrote to the agent of worktree, oldest
// first: the prompts in its session logs, without reviewers' sessions
// (their first prompt has review in it), the first prompt of its first
// session (the task) and the prompts in sent.jsonl. At most
// yourMessagesMax; more is how many were left out. nil when the harness
// has no log agentctl reads (Codex) or you wrote nothing.
func yourMessages(kind, worktree, review string) (msgs []yourMessage, more int) {
	hooks := hooksFor(kind)
	if hooks.logs == nil || hooks.prompts == nil {
		return nil, 0
	}
	var sessions [][]logPrompt
	for _, path := range hooks.logs(worktree, false) {
		ps := hooks.prompts(path)
		if len(ps) == 0 || (review != "" && strings.Contains(ps[0].text, review)) {
			continue
		}
		sessions = append(sessions, ps)
	}
	if len(sessions) == 0 {
		return nil, 0
	}
	slices.SortStableFunc(sessions, func(x, y []logPrompt) int { return x[0].at.Compare(y[0].at) })
	sessions[0] = sessions[0][1:] // the task
	var all []logPrompt
	for _, ps := range sessions {
		all = append(all, ps...)
	}
	slices.SortStableFunc(all, func(x, y logPrompt) int { return x.at.Compare(y.at) })

	ours := sent.Hashes(worktree)
	for _, p := range all {
		text := typedText(p.text)
		if text == "" || ours[sent.Hash(p.text)] || ours[sent.Hash(text)] {
			continue
		}
		if len(msgs) >= yourMessagesMax {
			more++
			continue
		}
		m := yourMessage{Text: text}
		if r := []rune(text); len(r) > yourMessageMax {
			m.Text, m.Truncated = string(r[:yourMessageMax]), true
		}
		if !p.at.IsZero() {
			at := p.at
			m.At = &at
		}
		msgs = append(msgs, m)
	}
	return msgs, more
}
