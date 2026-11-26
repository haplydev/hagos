package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Antigravity (agy) keeps its session logs in
// ~/.gemini/antigravity-cli/brain/<conversation-id>/.system_generated/logs/
// (transcript.jsonl and transcript_full.jsonl), and maps conversations to
// folders in ~/.gemini/antigravity-cli/cache/conversation_metadata.json (and
// last_conversations.json).

func agyDataDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".gemini", "antigravity-cli")
}

type agyConv struct {
	id         string
	title      string
	updatedAt  time.Time
	workspaces []string
}

var agyMetaCache struct {
	sync.Mutex
	path  string
	mtime time.Time
	size  int64
	convs []agyConv
}

// agyConversations reads conversation_metadata.json, cached by path, size and
// modification time so list does not decode it for every worktree.
func agyConversations() []agyConv {
	path := filepath.Join(agyDataDir(), "cache", "conversation_metadata.json")
	st, err := os.Stat(path)
	if err != nil {
		return nil
	}
	agyMetaCache.Lock()
	defer agyMetaCache.Unlock()
	if agyMetaCache.path == path && agyMetaCache.size == st.Size() && agyMetaCache.mtime.Equal(st.ModTime()) {
		return agyMetaCache.convs
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	convs := parseAgyMetadata(data)
	agyMetaCache.path, agyMetaCache.size, agyMetaCache.mtime, agyMetaCache.convs = path, st.Size(), st.ModTime(), convs
	return convs
}

func parseAgyMetadata(data []byte) []agyConv {
	var doc struct {
		Conversations map[string]struct {
			Summary struct {
				ID            string   `json:"ID"`
				Title         string   `json:"Title"`
				UpdatedAt     string   `json:"UpdatedAt"`
				WorkspaceURIs []string `json:"WorkspaceURIs"`
			} `json:"summary"`
			LastModified string `json:"last_modified_time"`
		} `json:"conversations"`
	}
	if json.Unmarshal(data, &doc) != nil {
		return nil
	}
	convs := make([]agyConv, 0, len(doc.Conversations))
	for key, entry := range doc.Conversations {
		id := firstNonEmpty(entry.Summary.ID, key)
		if id == "" {
			continue
		}
		var ws []string
		for _, uri := range entry.Summary.WorkspaceURIs {
			if p := fileURIPath(uri); p != "" {
				ws = append(ws, p)
			}
		}
		at, _ := time.Parse(time.RFC3339Nano, firstNonEmpty(entry.Summary.UpdatedAt, entry.LastModified))
		convs = append(convs, agyConv{id: id, title: strings.TrimSpace(entry.Summary.Title), updatedAt: at, workspaces: ws})
	}
	return convs
}

// fileURIPath turns file:///Users/me/my%20repo into /Users/me/my repo.
func fileURIPath(uri string) string {
	if u, err := url.Parse(uri); err == nil && u.Scheme == "file" {
		return u.Path
	}
	return uri
}

// agyLastConversation returns the conversation id in last_conversations.json
// for dir, if any.
func agyLastConversation(dir string) string {
	data, err := os.ReadFile(filepath.Join(agyDataDir(), "cache", "last_conversations.json"))
	if err != nil {
		return ""
	}
	var m map[string]string
	if json.Unmarshal(data, &m) != nil {
		return ""
	}
	for p, id := range m {
		if id != "" && samePath(p, dir) {
			return id
		}
	}
	return ""
}

// agyLogFiles returns the transcript logs of all Antigravity conversations in
// dir. With subagents == false (for reading the last reply), transcript_full.jsonl
// is preferred so long answers are not cut off; with subagents == true (for cost),
// the smaller transcript.jsonl is used.
func agyLogFiles(dir string, subagents bool) []string {
	seen := map[string]bool{}
	var ids []string
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, c := range agyConversations() {
		for _, ws := range c.workspaces {
			if samePath(ws, dir) {
				add(c.id)
				break
			}
		}
	}
	add(agyLastConversation(dir))

	brain := filepath.Join(agyDataDir(), "brain")
	var files []string
	for _, id := range ids {
		logsDir := filepath.Join(brain, id, ".system_generated", "logs")
		if !subagents {
			full := filepath.Join(logsDir, "transcript_full.jsonl")
			if fileExists(full) {
				files = append(files, full)
				continue
			}
		}
		compact := filepath.Join(logsDir, "transcript.jsonl")
		if fileExists(compact) {
			files = append(files, compact)
		}
	}
	return files
}

// agyTitle returns the title of the newest Antigravity conversation in dir.
func agyTitle(dir string) string {
	var best agyConv
	found := false
	for _, c := range agyConversations() {
		if c.title == "" {
			continue
		}
		matched := false
		for _, ws := range c.workspaces {
			if samePath(ws, dir) {
				matched = true
				break
			}
		}
		if matched && (!found || c.updatedAt.After(best.updatedAt)) {
			best, found = c, true
		}
	}
	return best.title
}

// agyStep is one line of an Antigravity transcript.jsonl.
type agyStep struct {
	StepIndex       int    `json:"step_index"`
	Type            string `json:"type"`
	CreatedAt       string `json:"created_at"`
	Model           string `json:"model"`
	InputTokens     int64  `json:"input_tokens"`
	CacheReadTokens int64  `json:"cache_read_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	Content         string `json:"content"`
}

func (s agyStep) cost(p price) float64 {
	return (float64(s.InputTokens)*p.input + float64(s.OutputTokens)*p.output + float64(s.CacheReadTokens)*p.cacheRead) / 1e6
}

// agySessionCost adds up an Antigravity transcript.jsonl at API list prices.
func agySessionCost(path string) float64 {
	byStep := map[int]float64{}
	scanLines(path, []string{`"PLANNER_RESPONSE"`}, func(line []byte) {
		var s agyStep
		if json.Unmarshal(line, &s) != nil || s.Type != "PLANNER_RESPONSE" || s.Model == "" {
			return
		}
		if p, known := priceFor(s.Model); known {
			byStep[s.StepIndex] = s.cost(p)
		}
	})
	total := 0.0
	for _, c := range byStep {
		total += c
	}
	return total
}

// agyConvID extracts <id> from .../brain/<id>/.system_generated/logs/transcript.jsonl.
func agyConvID(path string) string {
	parts := strings.Split(filepath.ToSlash(path), "/")
	for i := len(parts) - 1; i >= 1; i-- {
		if parts[i] == ".system_generated" {
			return parts[i-1]
		}
	}
	return ""
}

// agyUsage reads an Antigravity transcript.jsonl for `agentctl usage`.
func agyUsage(path string) fileUsage {
	convID := agyConvID(path)
	byStep := map[int]agyStep{}
	var order []int
	scanLines(path, []string{`"PLANNER_RESPONSE"`}, func(line []byte) {
		var s agyStep
		if json.Unmarshal(line, &s) != nil || s.Type != "PLANNER_RESPONSE" {
			return
		}
		if s.InputTokens == 0 && s.OutputTokens == 0 && s.CacheReadTokens == 0 {
			return
		}
		if _, seen := byStep[s.StepIndex]; !seen {
			order = append(order, s.StepIndex)
		}
		byStep[s.StepIndex] = s
	})
	var fu fileUsage
	for _, idx := range order {
		s := byStep[idx]
		t := tokenCount{Input: s.InputTokens, Output: s.OutputTokens, CacheRead: s.CacheReadTokens}
		p, priced := priceFor(s.Model)
		id := ""
		if convID != "" {
			id = convID + ":" + strconv.Itoa(idx)
		}
		if r, ok := newReply(id, s.CreatedAt, toolAntigravity, s.Model, t, s.cost(p), priced); ok {
			fu.Replies = append(fu.Replies, r)
		}
	}
	return fu
}

// agyLogReply reads what Antigravity answered after the last USER_INPUT with
// sent in it.
func agyLogReply(path, sent string) (reply string, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	mark := promptMark(sent)
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if bytes.Contains(line, []byte(`"USER_INPUT"`)) || bytes.Contains(line, []byte(`"PLANNER_RESPONSE"`)) {
			var s agyStep
			if json.Unmarshal(line, &s) == nil {
				switch {
				case s.Type == "USER_INPUT" && mark != "" && strings.Contains(s.Content, mark):
					ok, reply = true, ""
				case s.Type == "PLANNER_RESPONSE" && ok && strings.TrimSpace(s.Content) != "":
					reply = strings.TrimSpace(s.Content)
				}
			}
		}
		if err != nil {
			break
		}
	}
	return reply, ok
}

// helperHarness picks the CLI agentctl uses for non-interactive helper tasks
// (config init, drafting loop templates, morning digests): the configured
// harness when it is Claude Code or Antigravity and installed, else whichever
// of the two is on PATH.
func helperHarness(cfg Config) string {
	order := []string{"claude", "agy"}
	if cfg.kind() == "agy" {
		order = []string{"agy", "claude"}
	}
	for _, kind := range order {
		if _, err := exec.LookPath(kind); err == nil {
			return kind
		}
	}
	return ""
}

func helperDisplayName(kind string) string {
	if kind == "agy" {
		return "Antigravity"
	}
	return "Claude"
}

// askHelper runs a read-only prompt with either Claude Code or Antigravity.
func askHelper(ctx context.Context, kind, dir, prompt string, dots io.Writer) (string, error) {
	if kind == "agy" {
		return askAgy(ctx, dir, prompt, true, "", dots)
	}
	return askClaude(ctx, dir, prompt, dots)
}

// askAgy runs Antigravity non-interactively (`agy -p`) and returns its answer.
// With readOnly, --mode plan keeps it from changing files.
func askAgy(ctx context.Context, dir, prompt string, readOnly bool, model string, dots io.Writer) (string, error) {
	args := []string{"-p", prompt, "--output-format", "json"}
	if readOnly {
		args = append(args, "--mode", "plan")
	}
	if model != "" {
		m, err := harnessModel("agy", model)
		if err != nil {
			return "", err
		}
		args = append(args, "--model", m)
	}
	cmd := exec.CommandContext(ctx, "agy", args...)
	cmd.Dir = dir
	if dots != nil {
		cmd.Stderr = os.Stderr
	}
	var done chan struct{}
	if dots != nil {
		done = make(chan struct{})
		go func() {
			for {
				select {
				case <-done:
					return
				case <-time.After(15 * time.Second):
					fmt.Fprint(dots, ".")
				}
			}
		}()
	}
	out, err := cmd.Output()
	if done != nil {
		close(done)
		fmt.Fprintln(dots)
	}
	if ctx.Err() == context.DeadlineExceeded {
		return "", errors.New("agy did not answer in time")
	}
	return agyResult(dir, out, err)
}

// agyResult reads the JSON answer from `agy -p --output-format json`. On
// error agy may print a plain line before the JSON object, so the last JSON
// line counts too.
func agyResult(dir string, out []byte, runErr error) (string, error) {
	var res struct {
		Status   string `json:"status"`
		Response string `json:"response"`
		Error    string `json:"error"`
	}
	parsed := json.Unmarshal(bytes.TrimSpace(out), &res) == nil
	if !parsed {
		for _, line := range slices.Backward(bytes.Split(out, []byte("\n"))) {
			line = bytes.TrimSpace(line)
			if bytes.HasPrefix(line, []byte("{")) && json.Unmarshal(line, &res) == nil {
				parsed = true
				break
			}
		}
	}
	if !parsed {
		if runErr == nil {
			return "", errors.New("agy: could not read its answer")
		}
		msg := fmt.Sprintf("agy failed (%v)", runErr)
		if s := strings.TrimSpace(string(out)); s != "" {
			msg += ":\n\n" + indent(s)
		}
		return "", errors.New(msg)
	}
	if runErr == nil && res.Status == "SUCCESS" {
		return res.Response, nil
	}
	var b strings.Builder
	b.WriteString("agy failed")
	if runErr != nil {
		fmt.Fprintf(&b, " (%v)", runErr)
	}
	b.WriteString(":\n\n")
	if s := strings.TrimSpace(firstNonEmpty(res.Error, res.Response)); s != "" {
		b.WriteString(indent(s))
		b.WriteString("\n")
	} else {
		b.WriteString("  (no message)\n")
	}
	fmt.Fprintf(&b, "\nTo check that Antigravity works here, run: cd %s && agy -p hi", tilde(dir))
	return "", errors.New(b.String())
}
