package usage

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// Antigravity (agy) keeps its session logs in
// ~/.gemini/antigravity-cli/brain/<conversation-id>/.system_generated/logs/
// (transcript.jsonl and transcript_full.jsonl), and maps conversations to
// folders in ~/.gemini/antigravity-cli/cache/conversation_metadata.json (and
// last_conversations.json).

// AgyDataDir returns ~/.gemini/antigravity-cli.
func AgyDataDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".gemini", "antigravity-cli")
}

// AgySettingsPath returns ~/.gemini/antigravity-cli/settings.json.
func AgySettingsPath() string {
	return filepath.Join(AgyDataDir(), "settings.json")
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
// for dir (resolved once).
func agyConversationsFor(dirReal string) []agyConv {
	path := filepath.Join(AgyDataDir(), "cache", "conversation_metadata.json")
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
		id := config.FirstNonEmpty(entry.Summary.ID, key)
		if id == "" {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, config.FirstNonEmpty(entry.Summary.UpdatedAt, entry.LastModified))
		conv := agyConv{id: id, title: strings.TrimSpace(entry.Summary.Title), updatedAt: at}
		seen := map[string]bool{}
		for _, uri := range entry.Summary.WorkspaceURIs {
			if p := fileURIPath(uri); p != "" {
				resolved := config.RealPath(p)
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

func agyLastConversation(dirReal string) string {
	path := filepath.Join(AgyDataDir(), "cache", "last_conversations.json")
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
			byDir[config.RealPath(p)] = id
		}
	}
	agyLastCache.path, agyLastCache.size, agyLastCache.mtime, agyLastCache.byDir = path, st.Size(), st.ModTime(), byDir
	return byDir[dirReal]
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

// AgyLogFiles returns the transcript logs of all Antigravity conversations in
// dir. With subagents == false (for reading the last reply), transcript_full.jsonl
// is preferred so long answers are not cut off; with subagents == true (for cost),
// the smaller transcript.jsonl is used.
func AgyLogFiles(dir string, subagents bool) []string {
	dirReal := config.RealPath(dir)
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

	brain := filepath.Join(AgyDataDir(), "brain")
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

// AgyTitle returns the title of the newest Antigravity conversation in dir.
func AgyTitle(dir string) string {
	var best agyConv
	found := false
	for _, c := range agyConversationsFor(config.RealPath(dir)) {
		if c.title == "" {
			continue
		}
		if !found || c.updatedAt.After(best.updatedAt) {
			best, found = c, true
		}
	}
	return best.title
}

// AgyWorkspace is the folder of the conversation whose transcript is at
// path (also a copy of it), or "" when Antigravity does not say.
func AgyWorkspace(path string) string {
	id := agyConvID(path)
	agyConversationsFor("") // reads the file when it changed

	agyMetaCache.Lock()
	defer agyMetaCache.Unlock()
	for dir, convs := range agyMetaCache.byWorkspace {
		if slices.ContainsFunc(convs, func(c agyConv) bool { return c.id == id }) {
			return dir
		}
	}
	return ""
}

// AgyStep is one line of an Antigravity transcript.jsonl.
type AgyStep struct {
	StepIndex       int    `json:"step_index"`
	Type            string `json:"type"`
	CreatedAt       string `json:"created_at"`
	Model           string `json:"model"`
	InputTokens     int64  `json:"input_tokens"`
	CacheReadTokens int64  `json:"cache_read_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	Content         string `json:"content"`
}

func (s AgyStep) cost(p Price) float64 {
	return (float64(s.InputTokens)*p.Input + float64(s.OutputTokens)*p.Output + float64(s.CacheReadTokens)*p.CacheRead) / 1e6
}

// AgySessionCost adds up an Antigravity transcript.jsonl at API list prices.
func AgySessionCost(path string) float64 {
	byStep := map[int]float64{}
	ScanLines(path, []string{`"PLANNER_RESPONSE"`}, func(line []byte) {
		var s AgyStep
		if json.Unmarshal(line, &s) != nil || s.Type != "PLANNER_RESPONSE" || s.Model == "" {
			return
		}
		if p, known := PriceFor(s.Model); known {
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

// AgyUsage reads an Antigravity transcript.jsonl for `hagos usage`.
func AgyUsage(path string) FileUsage {
	convID := agyConvID(path)
	byStep := map[int]AgyStep{}
	var order []int
	ScanLines(path, []string{`"PLANNER_RESPONSE"`}, func(line []byte) {
		var s AgyStep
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
	var fu FileUsage
	for _, idx := range order {
		s := byStep[idx]
		t := TokenCount{Input: s.InputTokens, Output: s.OutputTokens, CacheRead: s.CacheReadTokens}
		p, priced := PriceFor(s.Model)
		id := ""
		if convID != "" {
			id = convID + ":" + strconv.Itoa(idx)
		}
		if r, ok := newReply(id, s.CreatedAt, ToolAntigravity, s.Model, t, s.cost(p), priced); ok {
			fu.Replies = append(fu.Replies, r)
		}
	}
	return fu
}
