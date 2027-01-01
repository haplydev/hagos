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

	"github.com/haplydev/hagos/internal/sent"
	"github.com/haplydev/hagos/internal/usage"
)

// What you type to an agent after its first prompt ("no, use X", "don't
// touch the migrations") is the best source of rules for the next agents.
// The archive keeps it as your_messages: the prompts in the agent's session
// logs, without the first (the task) and without the ones Hagos sent
// itself, which it lists in .hagos/sent.jsonl. A reviewer gets them too
// (asked.go).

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

// logPrompts are the prompts in a Pi session log, in order.
func logPrompts(path string) []logPrompt { return promptsIn(path, readLogFrom) }

// claudeLogPrompts are the prompts in a Claude Code session log, in order,
// with those you sent while it worked.
func claudeLogPrompts(path string) []logPrompt { return promptsIn(path, claudeReadLogFrom) }

// promptsIn are the prompts read finds in the session log at path.
func promptsIn(path string, read func(string, int64, func(logMessage)) int64) []logPrompt {
	var out []logPrompt
	read(path, 0, func(m logMessage) {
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
			if json.Unmarshal(line, &s) == nil && s.Type == "USER_INPUT" {
				if text := agyPromptText(s.Content); text != "" {
					at, _ := time.Parse(time.RFC3339, s.CreatedAt)
					out = append(out, logPrompt{text, at})
				}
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

// pasteOpen starts text that Claude Code logs as pasted. A prompt that
// Herdr types counts as pasted when it is long.
var pasteOpen = regexp.MustCompile(`<pasted_content id="([^"\n]*)">\n?`)

// unwrapPastes is text without the tags Claude Code puts around what was
// pasted: <pasted_content id="5fd2">, a line break, the text, a line break
// and </pasted_content id="5fd2">. A tag without its end stays.
func unwrapPastes(text string) string {
	var b strings.Builder
	for {
		m := pasteOpen.FindStringSubmatchIndex(text)
		if m == nil {
			break
		}
		end := `</pasted_content id="` + text[m[2]:m[3]] + `">`
		pasted, rest, ok := strings.Cut(text[m[1]:], end)
		if !ok {
			b.WriteString(text[:m[1]])
			text = text[m[1]:]
			continue
		}
		b.WriteString(text[:m[0]])
		b.WriteString(strings.TrimSuffix(pasted, "\n"))
		text = rest
	}
	b.WriteString(text)
	return b.String()
}

// typedText is the part of a prompt you typed, or "" when the harness wrote
// all of it: a note that a background task is done, or that you stopped
// the agent. It has no tags around what you pasted.
func typedText(text string) string {
	text = strings.TrimSpace(systemReminder.ReplaceAllString(text, ""))
	for _, p := range []string{"<task-notification>", "<task-id>", "[Request interrupted by user"} {
		if strings.HasPrefix(text, p) {
			return ""
		}
	}
	return strings.TrimSpace(unwrapPastes(text))
}

// laterPrompt is a prompt an agent got after its task.
type laterPrompt struct {
	logPrompt
	from string // which part of Hagos sent it (sent.FromPrompt, ...); "" for you
}

// laterPrompts are the prompts the agent of worktree got, whole and oldest
// first: the prompts in its session logs, without reviewers' sessions
// (isReviewerSession) and the first prompt of its first session. That one is
// most often the task: first is it when you typed it, and empty when Hagos
// sent it. None when the harness has no prompts hook (Codex).
func laterPrompts(kind, worktree, review string) (first logPrompt, later []laterPrompt) {
	hooks := hooksFor(kind)
	if hooks.logs == nil || hooks.prompts == nil {
		return logPrompt{}, nil
	}
	var sessions [][]logPrompt
	for _, path := range hooks.logs(worktree, false) {
		ps := hooks.prompts(path)
		if len(ps) == 0 || isReviewerSession(ps[0].text, review, worktree) {
			continue
		}
		sessions = append(sessions, ps)
	}
	if len(sessions) == 0 {
		return logPrompt{}, nil
	}
	slices.SortStableFunc(sessions, func(x, y []logPrompt) int { return x[0].at.Compare(y[0].at) })

	sources := sent.Sources(worktree)
	read := func(p logPrompt) laterPrompt {
		text := typedText(p.text)
		from, ours := sources[sent.Hash(p.text)]
		if !ours {
			from, ours = sources[sent.Hash(text)]
		}
		if ours && from == "" {
			from = "hagos" // a line that does not say
		}
		return laterPrompt{logPrompt{text, p.at}, from}
	}
	if p := read(sessions[0][0]); p.from == "" {
		first = p.logPrompt
	}
	sessions[0] = sessions[0][1:]
	for _, ps := range sessions {
		for _, p := range ps {
			if l := read(p); l.text != "" {
				later = append(later, l)
			}
		}
	}
	slices.SortStableFunc(later, func(x, y laterPrompt) int { return x.at.Compare(y.at) })
	return first, later
}

// yourMessages are the messages you wrote to the agent of worktree after its
// task, oldest first (laterPrompts that Hagos did not send). At most
// yourMessagesMax; more is how many were left out. nil when the harness
// has no prompts hook (Codex) or you wrote nothing.
func yourMessages(kind, worktree, review string) (msgs []yourMessage, more int) {
	_, later := laterPrompts(kind, worktree, review)
	for _, p := range later {
		if p.from != "" {
			continue
		}
		if len(msgs) >= yourMessagesMax {
			more++
			continue
		}
		m := yourMessage{}
		m.Text, m.Truncated = cutRunes(p.text, yourMessageMax)
		if !p.at.IsZero() {
			at := p.at
			m.At = &at
		}
		msgs = append(msgs, m)
	}
	return msgs, more
}
