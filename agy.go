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
	id        string
	title     string
	updatedAt time.Time
}

var agyMetaCache struct {
	sync.Mutex
	path        string
	mtime       time.Time
	size        int64
	byWorkspace map[string][]agyConv
}

// agyConversationsFor returns the conversations in conversation_metadata.json
// for dir (resolved once). The file is decoded and its workspace paths
// resolved once per change, so list does not run EvalSymlinks N*M times.
func agyConversationsFor(dirReal string) []agyConv {
	path := filepath.Join(agyDataDir(), "cache", "conversation_metadata.json")
	st, err := os.Stat(path)
	if err != nil {
		return nil
	}
	agyMetaCache.Lock()
	defer agyMetaCache.Unlock()
	if agyMetaCache.path == path && agyMetaCache.size == st.Size() && agyMetaCache.mtime.Equal(st.ModTime()) {
		return agyMetaCache.byWorkspace[dirReal]
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	byWS := parseAgyMetadata(data)
	agyMetaCache.path, agyMetaCache.size, agyMetaCache.mtime, agyMetaCache.byWorkspace = path, st.Size(), st.ModTime(), byWS
	return byWS[dirReal]
}

func parseAgyMetadata(data []byte) map[string][]agyConv {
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
	byWS := map[string][]agyConv{}
	for key, entry := range doc.Conversations {
		id := firstNonEmpty(entry.Summary.ID, key)
		if id == "" {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, firstNonEmpty(entry.Summary.UpdatedAt, entry.LastModified))
		conv := agyConv{id: id, title: strings.TrimSpace(entry.Summary.Title), updatedAt: at}
		seen := map[string]bool{}
		for _, uri := range entry.Summary.WorkspaceURIs {
			if p := fileURIPath(uri); p != "" {
				resolved := realPath(p)
				if !seen[resolved] {
					seen[resolved] = true
					byWS[resolved] = append(byWS[resolved], conv)
				}
			}
		}
	}
	return byWS
}

// fileURIPath turns file:///Users/me/my%20repo into /Users/me/my repo.
func fileURIPath(uri string) string {
	if u, err := url.Parse(uri); err == nil && u.Scheme == "file" {
		return u.Path
	}
	return uri
}

var agyLastCache struct {
	sync.Mutex
	path  string
	mtime time.Time
	size  int64
	byDir map[string]string
}

// agyLastConversation returns the conversation id in last_conversations.json
// for dirReal (already resolved), cached by file size and mtime.
func agyLastConversation(dirReal string) string {
	path := filepath.Join(agyDataDir(), "cache", "last_conversations.json")
	st, err := os.Stat(path)
	if err != nil {
		return ""
	}
	agyLastCache.Lock()
	defer agyLastCache.Unlock()
	if agyLastCache.path == path && agyLastCache.size == st.Size() && agyLastCache.mtime.Equal(st.ModTime()) {
		return agyLastCache.byDir[dirReal]
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var raw map[string]string
	if json.Unmarshal(data, &raw) != nil {
		return ""
	}
	byDir := make(map[string]string, len(raw))
	for p, id := range raw {
		if id != "" {
			byDir[realPath(p)] = id
		}
	}
	agyLastCache.path, agyLastCache.size, agyLastCache.mtime, agyLastCache.byDir = path, st.Size(), st.ModTime(), byDir
	return byDir[dirReal]
}

// agyLogFiles returns the transcript logs of all Antigravity conversations in
// dir. With subagents == false (for reading the last reply), transcript_full.jsonl
// is preferred so long answers are not cut off; with subagents == true (for cost),
// the smaller transcript.jsonl is used.
func agyLogFiles(dir string, subagents bool) []string {
	dirReal := realPath(dir)
	seen := map[string]bool{}
	var ids []string
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, c := range agyConversationsFor(dirReal) {
		add(c.id)
	}
	add(agyLastConversation(dirReal))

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
	for _, c := range agyConversationsFor(realPath(dir)) {
		if c.title == "" {
			continue
		}
		if !found || c.updatedAt.After(best.updatedAt) {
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
// sent in it, or with sent "" after the last USER_INPUT.
func agyLogReply(path, sent string) (turn logTurn, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return turn, false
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
				case s.Type == "USER_INPUT":
					if turn.first == "" {
						turn.first = s.Content
					}
					if mark == "" || strings.Contains(s.Content, mark) {
						ok, turn.reply, turn.at = true, "", time.Time{}
					}
				case s.Type == "PLANNER_RESPONSE" && ok && strings.TrimSpace(s.Content) != "":
					turn.reply = strings.TrimSpace(s.Content)
					turn.at, _ = time.Parse(time.RFC3339, s.CreatedAt)
				}
			}
		}
		if err != nil {
			break
		}
	}
	return turn, ok
}

// helperHarness picks the CLI agentctl uses for read-only repo helper tasks
// (config init, drafting loop templates): the configured harness when it is
// Claude Code or Antigravity and installed, else whichever of the two is on
// PATH. Digests stay on Claude only, since agy has no flag that turns all
// tools off for untrusted commit/PR text.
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
		return askAgy(ctx, dir, prompt, dots)
	}
	return askClaude(ctx, dir, prompt, dots)
}

// agyReadOnlySettings blocks shell commands, file writes, web/browser actions,
// downloads, MCP tools and unsandboxed execution for this session only (never
// saved), leaving agy's built-in file and search readers so it can study a repo
// without changing anything, exfiltrating data, or running commands.
const agyReadOnlySettings = `{"permissions":{"deny":["command(*)","write_file(*)","read_url(*)","execute_url(*)","download_url(*)","mcp(*)","unsandboxed(*)"]}}`

// askAgy runs Antigravity read-only in dir (`agy -p`) and returns its answer.
// It writes a dot to dots every 15 seconds, so you see it is still busy.
func askAgy(ctx context.Context, dir, prompt string, dots io.Writer) (string, error) {
	cmd := exec.CommandContext(ctx, "agy", "-p", prompt,
		"--output-format", "json",
		"--disable-slash-commands",
		"--settings", agyReadOnlySettings)
	cmd.Dir = dir
	cmd.Stderr = os.Stderr
	done := make(chan struct{})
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
	out, err := cmd.Output()
	close(done)
	fmt.Fprintln(dots)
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
