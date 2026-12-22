package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/harness"
)

// Codex files sessions by start date, not worktree. Only the session_meta
// line at the start of each log tells us which worktree it belongs to.
type codexSession struct {
	dir     string
	pending bool // still waiting for a whole header
	size    int64
	mod     time.Time
}

var codexIndex struct {
	sync.Mutex
	folders map[string]time.Time
	logs    map[string]codexSession
}

// codexChatLogs looks for new sessions when a date folder changes. On a
// normal poll only the folders and this worktree's logs need a stat, even
// when a session from months ago resumes.
func codexChatLogs(dir string) []string {
	root := filepath.Join(harness.CodexHome(), "sessions")
	dir = config.RealPath(dir)
	codexIndex.Lock()
	defer codexIndex.Unlock()

	changed := codexFoldersChanged(root)
	if changed {
		folders := make(map[string]time.Time)
		logs := make(map[string]codexSession)
		_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if entry.IsDir() {
				if info, err := entry.Info(); err == nil {
					folders[path] = info.ModTime()
				}
			} else if entry.Type().IsRegular() && strings.HasSuffix(path, ".jsonl") {
				logs[path] = codexIndex.logs[path]
			}
			return nil
		})
		codexIndex.folders, codexIndex.logs = folders, logs
	}

	var paths []string
	for path, session := range codexIndex.logs {
		if !changed && !session.pending && session.dir != dir {
			continue
		}
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if session.size != info.Size() || !session.mod.Equal(info.ModTime()) {
			// Retry an unfinished header when it grows. Recheck the
			// worktree too, in case a log was replaced.
			cwd, complete := codexSessionDir(path)
			session = codexSession{dir: cwd, pending: !complete, size: info.Size(), mod: info.ModTime()}
			codexIndex.logs[path] = session
		}
		if session.dir == dir {
			paths = append(paths, path)
		}
	}
	return paths
}

func codexFoldersChanged(root string) bool {
	if _, ok := codexIndex.folders[root]; !ok {
		return true
	}
	for path, mod := range codexIndex.folders {
		if info, err := os.Stat(path); err != nil || !info.ModTime().Equal(mod) {
			return true
		}
	}
	return false
}

// codexSessionDir returns an empty directory for a subagent or unknown
// log. complete is false when the header might still be in flight.
func codexSessionDir(path string) (dir string, complete bool) {
	file, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer file.Close()

	// session_meta can contain all the base instructions. Bound the
	// read even if the file is corrupt and has no line breaks.
	line, readErr := bufio.NewReaderSize(io.LimitReader(file, 4<<20), 32<<10).ReadBytes('\n')
	var header struct {
		Type    string `json:"type"`
		Payload struct {
			Cwd          string `json:"cwd"`
			Source       string `json:"source"`
			ThreadSource string `json:"thread_source"`
			Parent       string `json:"parent_thread_id"`
		} `json:"payload"`
	}
	// A subagent (including a guardian review) can share the cwd and
	// the entire conversation. Its source is an object, not a CLI name.
	if json.Unmarshal(line, &header) != nil {
		return "", readErr == nil || json.Valid(line)
	}
	p := header.Payload
	if header.Type != "session_meta" || !filepath.IsAbs(p.Cwd) ||
		p.Parent != "" || p.Source == "subagent" || (p.ThreadSource != "" && p.ThreadSource != "user") {
		return "", true
	}
	return config.RealPath(p.Cwd), true
}

type codexMessage struct {
	Type    string `json:"type"`
	Role    string `json:"role"`
	Phase   string `json:"phase"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Metadata struct {
		Items []struct {
			Provenance struct {
				Type string `json:"type"`
			} `json:"provenance"`
		} `json:"content_item_metadata"`
	} `json:"internal_chat_message_metadata_passthrough"`
}

// codexReadLogFrom reads just the conversation. Codex records it as
// response items and as events (item_completed, or user_message and
// agent_message on older versions). The two copies can come in either
// order, even on opposite sides of a poll. chatLog.push joins them.
func codexReadLogFrom(path string, from int64, f func(logMessage)) int64 {
	return readLogLines(path, from, func(line []byte) {
		if !bytes.Contains(line, []byte(`"message"`)) &&
			!bytes.Contains(line, []byte(`"AgentMessage"`)) &&
			!bytes.Contains(line, []byte(`"UserMessage"`)) {
			return
		}
		var e struct {
			Type      string `json:"type"`
			Timestamp string `json:"timestamp"`
			Payload   struct {
				codexMessage
				Message string       `json:"message"`
				Item    codexMessage `json:"item"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &e) != nil {
			return
		}
		p := e.Payload
		var m logMessage
		switch {
		case e.Type == "response_item" && p.Type == "message":
			m = p.chatText()
		case e.Type == "event_msg" && p.Type == "item_completed":
			switch p.Item.Type {
			case "UserMessage":
				p.Item.Role = "user"
			case "AgentMessage":
				p.Item.Role = "assistant"
			default:
				return
			}
			m = p.Item.chatText()
		case e.Type == "event_msg" && p.Type == "user_message":
			m = logMessage{role: "user", text: strings.TrimSpace(p.Message)}
		case e.Type == "event_msg" && p.Type == "agent_message":
			m = logMessage{role: "assistant", text: strings.TrimSpace(p.Message), progress: p.Phase == "commentary"}
		}
		if m.text != "" {
			m.at, _ = time.Parse(time.RFC3339, e.Timestamp)
			m.format = p.Type
			f(m)
		}
	})
}

func (m codexMessage) chatText() logMessage {
	var parts []string
	for i, block := range m.Content {
		text := strings.TrimSpace(block.Text)
		if text == "" {
			continue
		}
		switch m.Role {
		case "user":
			if block.Type != "input_text" && block.Type != "text" {
				continue
			}
			// The response item wraps a pasted image in text labels,
			// sometimes including a local path. The event omits them.
			// Check the neighboring block so literal tags stay visible.
			if text == "</image>" && i > 0 && m.Content[i-1].Type == "input_image" {
				continue
			}
			if strings.HasPrefix(text, "<image name=[Image #") && strings.HasSuffix(text, ">") &&
				i+1 < len(m.Content) && m.Content[i+1].Type == "input_image" {
				continue
			}

			// The model also receives AGENTS.md and harness context as
			// user input. Older logs lack provenance, but mark these
			// blocks in the text itself.
			if i < len(m.Metadata.Items) {
				if m.Metadata.Items[i].Provenance.Type != "user" {
					continue
				}
			} else if strings.HasPrefix(text, "# AGENTS.md instructions") ||
				strings.HasPrefix(text, "<environment_context>") ||
				strings.HasPrefix(text, "<user_shell_command>") ||
				strings.HasPrefix(text, "<turn_aborted>") ||
				strings.HasPrefix(text, "<subagent_notification>") ||
				strings.HasPrefix(text, "<skill>") {
				continue
			}
		case "assistant":
			if block.Type != "output_text" && block.Type != "Text" && block.Type != "text" {
				continue
			}
		default:
			continue
		}
		parts = append(parts, text)
	}
	return logMessage{role: m.Role, text: strings.Join(parts, "\n\n"), progress: m.Phase == "commentary"}
}
