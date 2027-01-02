package main

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/haplydev/hagos/internal/phone"
)

// The phone's Chat tab (internal/phone/messages.go) shows what you and an
// agent said to each other: the prompts and the text of the answers in the
// agent's newest session log that has any, not a reviewer's. The app asks
// every few seconds, so each log stays read here, and a log that only grew
// is read on from where the last read stopped.

const (
	chatMax        = 200  // messages the app gets: the newest
	chatTextMax    = 8000 // characters of one message the app gets: its start
	chatTried      = 8    // newest logs read for one with messages, reviewers' not counted
	chatReviewsMax = 500  // reviewers' logs remembered
	chatLogsMax    = 24   // logs kept read
	// chatKeep is how long a log stays read after the app last asked for
	// it. A log that is gone (the worktree was removed) goes then too.
	chatKeep = 10 * time.Minute
	// chatTailLen is how many bytes before the end of what was read are
	// kept, to tell a log that grew from one that was written again.
	chatTailLen = 512
)

// chatLog is what was read of one session log.
type chatLog struct {
	size  int64
	mod   time.Time
	end   int64  // read up to here
	tail  []byte // the last bytes before end
	first string // the first prompt: tells a reviewer's log
	// author: first was checked, and it is not a reviewer's log.
	skip   bool // a hidden session, e.g. a Grok subagent
	author bool
	dir    string // the agent's folder, for the files its prompts name
	msgs   []phone.Message
	more   int // older messages left out of msgs
	// lastID joins blocks of a message, even across polls.
	lastID string
	// Codex record formats seen for the last message, even across polls.
	formats []string
	// sources is what the worktree's sent.jsonl says about each prompt,
	// read at most once per read of the log.
	sources map[string]string
	used    time.Time
}

var (
	chatMu   sync.Mutex
	chatLogs = map[string]*chatLog{}
	// chatReviews are the logs found to be a reviewer's. They stay one, so
	// they are not read again.
	chatReviews = map[string]bool{}
)

// chatMessages are the messages in the newest session log of the agent of
// kind in dir that has any, skipping reviewers' logs (isReviewerSession).
// review gives the repo's reviewMark. It is slow (it reads the repo's
// config), so it is only called for a log not checked before, at most
// once, and without chatMu held. readable is false when Hagos can not read
// kind's logs.
func chatMessages(kind, dir string, review func() string) (msgs []phone.Message, more int, readable bool) {
	hooks := hooksFor(kind)
	if hooks.chat == nil || (hooks.chatLogs == nil && hooks.logs == nil) {
		return nil, 0, false
	}
	if dir == "" {
		return nil, 0, true
	}

	// Finding Codex sessions can take a while the first time. Other
	// agents can still refresh their chats while the index is built.
	var paths []string
	if hooks.chatLogs != nil {
		paths = hooks.chatLogs(dir)
	} else {
		paths = hooks.logs(dir, false)
	}

	chatMu.Lock()
	defer chatMu.Unlock()
	for p, c := range chatLogs {
		if time.Since(c.used) > chatKeep {
			delete(chatLogs, p)
		}
	}
	if len(chatReviews) > chatReviewsMax {
		clear(chatReviews)
	}

	mark, marked := "", false
	tried := 0
	for _, path := range newestLogs(paths, time.Time{}) {
		if chatReviews[path] {
			continue
		}
		c := readChat(path, dir, hooks.chat)
		if c.skip {
			continue
		}
		if c.first != "" && !c.author && !marked {
			// review runs git: the other agents' chats do not wait for it.
			// The deferred Lock holds also when review panics.
			func() {
				chatMu.Unlock()
				defer chatMu.Lock()
				mark = review()
			}()
			marked = true
			c = readChat(path, dir, hooks.chat) // it may have changed meanwhile
		}
		if c.first != "" && !c.author {
			if isReviewerSession(c.first, mark, dir) {
				chatReviews[path] = true
				delete(chatLogs, path)
				continue
			}
			c.author = true
		}
		if len(c.msgs) > 0 {
			return slices.Clone(c.msgs), c.more, true
		}
		if tried++; tried == chatTried {
			break
		}
	}
	return nil, 0, true
}

// chatReader adapts a message reader for the phone. Grok also needs the
// preceding messages to join streamed chunks and handle rewinds.
func chatReader(read func(string, int64, func(logMessage)) int64) func(string, *chatLog) int64 {
	return func(path string, c *chatLog) int64 {
		return read(path, c.end, c.add)
	}
}

// readChat reads path on from where the last read of it stopped, or all
// of it when it is new to us or was written again. dir is the agent's
// folder. Call with chatMu held.
func readChat(path, dir string, read func(string, *chatLog) int64) *chatLog {
	info, err := os.Stat(path)
	if err != nil {
		delete(chatLogs, path)
		return &chatLog{}
	}

	c := chatLogs[path]
	if c != nil && info.Size() == c.size && info.ModTime().Equal(c.mod) {
		c.used = time.Now()
		return c
	}
	if c == nil || !c.grew(path, info.Size()) {
		c = &chatLog{dir: dir}
		chatLogs[path] = c
	}
	c.sources = nil
	c.end = read(path, c)
	c.size, c.mod, c.used = info.Size(), info.ModTime(), time.Now()
	c.tail = readTail(path, c.end)

	if len(chatLogs) > chatLogsMax {
		oldest := ""
		for p, l := range chatLogs {
			if oldest == "" || l.used.Before(chatLogs[oldest].used) {
				oldest = p
			}
		}
		delete(chatLogs, oldest)
	}
	return c
}

// grew tells whether path, now size bytes, still starts with what c read
// of it: it is no shorter and has the same bytes before c.end.
func (c *chatLog) grew(path string, size int64) bool {
	if size < c.end {
		return false
	}
	return bytes.Equal(readTail(path, c.end), c.tail)
}

// readTail is the chatTailLen bytes of path before end, or nil.
func readTail(path string, end int64) []byte {
	n := min(end, chatTailLen)
	if n == 0 {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	b := make([]byte, n)
	if _, err := f.ReadAt(b, end-n); err != nil {
		return nil
	}
	return b
}

// claudeReadLogFrom is readLogFrom with the messages you sent while Claude
// Code worked. It reads those in the middle of a turn, and logs them as an
// attachment, not as a user message.
func claudeReadLogFrom(path string, from int64, f func(logMessage)) int64 {
	return readLogLines(path, from, func(line []byte) {
		if m, ok := queuedMessage(line); ok {
			f(m)
			return
		}
		readLogLine(line, func(m logMessage, side bool) {
			if !side {
				f(m)
			}
		})
	})
}

// queuedMessage reads a message you sent while Claude Code worked. Other
// sessions' messages and the ends of background tasks come the same way:
// those are not yours.
func queuedMessage(line []byte) (m logMessage, ok bool) {
	if !bytes.Contains(line, []byte(`"queued_command"`)) {
		return logMessage{}, false
	}
	var e struct {
		Type       string `json:"type"`
		Sidechain  bool   `json:"isSidechain"`
		Timestamp  string `json:"timestamp"`
		Attachment struct {
			Type      string          `json:"type"`
			Mode      string          `json:"commandMode"`
			Prompt    json.RawMessage `json:"prompt"`
			Meta      bool            `json:"isMeta"`
			Timestamp string          `json:"timestamp"` // when you sent it
			Origin    struct {
				Kind string `json:"kind"`
			} `json:"origin"`
		} `json:"attachment"`
	}
	if json.Unmarshal(line, &e) != nil || e.Type != "attachment" || e.Sidechain {
		return logMessage{}, false
	}
	a := e.Attachment
	yours := a.Origin.Kind == "" || a.Origin.Kind == "human"
	text := contentText(a.Prompt)
	if a.Type != "queued_command" || a.Mode != "prompt" || a.Meta || !yours || text == "" {
		return logMessage{}, false
	}

	at, err := time.Parse(time.RFC3339, a.Timestamp)
	if err != nil {
		at, _ = time.Parse(time.RFC3339, e.Timestamp)
	}
	return logMessage{role: "user", text: text, at: at}, true
}

// add adds what the log says next: a prompt, or (a block of) an answer.
// The harness's own notes, slash commands and messages you did not type
// (isPrompt, typedText) are left out.
func (c *chatLog) add(m logMessage) {
	switch m.role {
	case "user":
		if !isPrompt(m.text, m.meta) {
			return
		}
		if c.first == "" {
			c.first = m.text
		}
		c.lastID = ""
		if text := typedText(m.text); text != "" {
			msg := phone.Message{From: "you", Text: text, At: m.at}
			c.addCard(&msg)
			c.push(msg, m.format)
		}
	case "assistant":
		if n := len(c.msgs); n > 0 && m.id != "" && m.id == c.lastID {
			last := &c.msgs[n-1]
			switch {
			case m.full:
				last.Text, last.Truncated = chatText(m.text)
			case !last.Truncated:
				last.Text, last.Truncated = chatText(last.Text + "\n\n" + m.text)
			}
			last.At = m.at
			return
		}
		c.lastID = m.id
		c.push(phone.Message{From: "agent", Text: m.text, At: m.at, Progress: m.progress}, m.format)
	}
}

// push adds msg, and leaves out the oldest message when there are more
// than chatMax.
func (c *chatLog) push(msg phone.Message, format string) {
	msg.Text, msg.Truncated = chatText(msg.Text)

	// Codex can log the same message both as a response item and as
	// a UI event. Only join adjacent copies in different formats.
	// Repeating the same prompt in the same format starts a new turn.
	if format != "" {
		if n := len(c.msgs); n > 0 && !slices.Contains(c.formats, format) {
			last := &c.msgs[n-1]
			if last.From == msg.From && last.Text == msg.Text && last.Truncated == msg.Truncated {
				c.formats = append(c.formats, format)
				last.Progress = last.Progress || msg.Progress
				return
			}
		}
		c.formats = append(c.formats[:0], format)
	}

	c.msgs = append(c.msgs, msg)
	if len(c.msgs) > chatMax {
		c.msgs = c.msgs[1:]
		c.more++
	}
}

// chatText is the start of text the app gets, and whether that is not all.
func chatText(text string) (string, bool) {
	if utf8.RuneCountInString(text) <= chatTextMax {
		return text, false
	}
	return string([]rune(text)[:chatTextMax]), true
}
