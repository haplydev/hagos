package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// Cost per worktree, estimated from Claude Code's session logs
// (~/.claude/projects/<path with every non-alphanumeric char as "-">/*.jsonl,
// subagents included). Every assistant message carries its model and token
// usage. These are API list prices: on a Claude subscription it is what the
// work would have cost, not what you pay.

type price struct{ input, output, cacheRead float64 } // USD per million tokens

// Longest matching prefix wins. Cache writes are 1.25x input (5 minutes) or
// 2x input (1 hour); cache reads are listed per model. The OpenAI models are
// for Codex (agentctl usage); their cache writes are 1.25x input too.
var prices = map[string]price{
	"claude-fable-5-2":  {8, 40, 0.20},
	"claude-mythos-5-2": {8, 40, 0.20},
	"claude-fable-5-1":  {10, 50, 0.25},
	"claude-mythos-5-1": {10, 50, 0.25},
	"claude-fable-5":    {10, 50, 1.00},
	"claude-mythos-5":   {10, 50, 1.00},
	"claude-opus-5-5":   {4, 20, 0.20},
	"claude-opus-5":     {5, 25, 0.50},
	"claude-opus-4":     {5, 25, 0.50}, // 4.5 - 4.8
	"claude-sonnet-5-5": {2, 10, 0.10},
	"claude-sonnet-5":   {2, 10, 0.20},
	"claude-sonnet-4":   {3, 15, 0.30},
	"claude-haiku-5-5":  {0.10, 0.50, 0.01}, // cache read not listed: 10% of input, as for the others
	"claude-haiku-4-5":  {1, 5, 0.10},

	// Standard tier, prompts under 272k tokens (developers.openai.com/api/docs/pricing).
	"gpt-6.2-astra":       {8, 40, 0.40},
	"gpt-6.1-sol":         {2, 10, 0.10},
	"gpt-5.6-sol":         {5, 30, 0.50},
	"gpt-5.6-terra":       {2, 12, 0.20},
	"gpt-5.6-luna":        {0.20, 1.20, 0.02},
	"gpt-5.5":             {5, 30, 0.50},
	"gpt-5.4-mini":        {0.75, 4.50, 0.075},
	"gpt-5.4":             {2.50, 15, 0.25},
	"gpt-5.3-codex-spark": {1.75, 14, 0.175},

	// Google Gemini API standard tier, prompts under 200k tokens (ai.google.dev/gemini-api/docs/pricing).
	"gemini-4-argon":    {4, 20, 0.40},
	"gemini-4-carbon":   {4, 20, 0.40},
	"gemini-4-neon":     {3, 15, 0.15},
	"gemini-4-hydrogen": {1.50, 7.50, 0.075},
	"gemini-3.8-flash":  {0.75, 3.75, 0.075},
}

func priceFor(model string) (price, bool) {
	best, found := "", false
	for prefix := range prices {
		if strings.HasPrefix(model, prefix) && len(prefix) > len(best) {
			best, found = prefix, true
		}
	}
	return prices[best], found
}

type tokenUsage struct {
	InputTokens         float64 `json:"input_tokens"`
	OutputTokens        float64 `json:"output_tokens"`
	CacheCreationTokens float64 `json:"cache_creation_input_tokens"`
	CacheReadTokens     float64 `json:"cache_read_input_tokens"`
	CacheCreation       *struct {
		OneHour  float64 `json:"ephemeral_1h_input_tokens"`
		FiveMins float64 `json:"ephemeral_5m_input_tokens"`
	} `json:"cache_creation"`
	Speed string `json:"speed"`
}

func (u tokenUsage) cost(p price) float64 {
	write5m, write1h := u.CacheCreationTokens, 0.0
	if u.CacheCreation != nil {
		write5m, write1h = u.CacheCreation.FiveMins, u.CacheCreation.OneHour
	}
	c := (u.InputTokens*p.input + u.OutputTokens*p.output +
		write5m*p.input*1.25 + write1h*p.input*2 + u.CacheReadTokens*p.cacheRead) / 1e6
	if u.Speed == "fast" {
		c *= 2 // fast mode costs twice the standard rate
	}
	return c
}

type fileCost struct {
	Size    int64   `json:"size"`
	ModTime int64   `json:"mtime"`
	USD     float64 `json:"usd"`
}

// costCache keeps the result per log file, so list only re-reads files that grew.
type costCache struct {
	mu    sync.Mutex
	path  string
	Files map[string]fileCost `json:"files"`
	dirty bool
}

func loadCostCache() *costCache {
	c := &costCache{path: filepath.Join(stateDir(), "cost-cache.json"), Files: map[string]fileCost{}}
	if data, err := os.ReadFile(c.path); err == nil {
		_ = json.Unmarshal(data, c)
		if c.Files == nil {
			c.Files = map[string]fileCost{}
		}
	}
	return c
}

func (c *costCache) save() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.dirty {
		return
	}
	if data, err := json.Marshal(c); err == nil {
		_ = os.MkdirAll(filepath.Dir(c.path), 0o755)
		// Several write it (list, the watch service); a reader must
		// never get half a file. A temporary file of its own, so two
		// writers do not share one.
		if tmp, err := os.CreateTemp(filepath.Dir(c.path), ".cost-*.tmp"); err == nil {
			_, werr := tmp.Write(data)
			_ = tmp.Close()
			if werr != nil || os.Rename(tmp.Name(), c.path) != nil {
				_ = os.Remove(tmp.Name())
			}
		}
	}
}

var nonAlnum = regexp.MustCompile(`[^A-Za-z0-9]`)

// claudeLogDir is where Claude Code keeps the sessions started in dir.
func claudeLogDir(dir string) string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude", "projects", nonAlnum.ReplaceAllString(dir, "-"))
}

// piLogDir is where Pi keeps the sessions started in dir.
func piLogDir(dir string) string {
	home, _ := os.UserHomeDir()
	safe := "--" + strings.NewReplacer("/", "-", "\\", "-", ":", "-").Replace(strings.TrimPrefix(dir, "/")) + "--"
	return filepath.Join(home, ".pi", "agent", "sessions", safe)
}

// jsonlLogs lists the .jsonl session logs under dirFunc(worktree): all of them
// (including subagents in subfolders) when subagents is true, else only the
// top-level logs.
func jsonlLogs(dirFunc func(string) string) func(string, bool) []string {
	return func(dir string, subagents bool) []string {
		root := dirFunc(dir)
		if !subagents {
			files, _ := filepath.Glob(filepath.Join(root, "*.jsonl"))
			return files
		}
		var files []string
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(path, ".jsonl") {
				files = append(files, path)
			}
			return nil
		})
		return files
	}
}

// worktreeCost adds up all sessions (author, reviewers, subagents) that ran
// in the worktree, of every harness whose logs agentctl can read. ok is
// false when there are no logs.
func (c *costCache) worktreeCost(dir string) (usd float64, ok bool) {
	for _, h := range harnesses {
		if h.logs == nil {
			continue
		}
		for _, path := range h.logs(dir, true) {
			info, err := os.Stat(path)
			if err != nil {
				continue
			}
			ok = true
			c.mu.Lock()
			cached, hit := c.Files[path]
			c.mu.Unlock()
			if hit && cached.Size == info.Size() && cached.ModTime == info.ModTime().Unix() {
				usd += cached.USD
				continue
			}
			fileUSD := h.cost(path)
			c.mu.Lock()
			c.Files[path] = fileCost{Size: info.Size(), ModTime: info.ModTime().Unix(), USD: fileUSD}
			c.dirty = true
			c.mu.Unlock()
			usd += fileUSD
		}
	}
	return usd, ok
}

// piSessionCost adds up a Pi session log. Pi writes each message's cost
// itself (usage.cost.total, in USD, for whatever provider it used).
func piSessionCost(path string) float64 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	var entry struct {
		Message struct {
			Usage struct {
				Cost struct {
					Total float64 `json:"total"`
				} `json:"cost"`
			} `json:"usage"`
		} `json:"message"`
	}
	total := 0.0
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 && bytes.Contains(line, []byte(`"cost"`)) {
			entry.Message.Usage.Cost.Total = 0
			if json.Unmarshal(line, &entry) == nil {
				total += entry.Message.Usage.Cost.Total
			}
		}
		if err != nil {
			break
		}
	}
	return total
}

// sessionCost reads one session log. A message is logged once per content
// block with the same usage, so it is counted once per message id.
func sessionCost(path string) float64 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	type entry struct {
		Type    string `json:"type"`
		Message struct {
			ID    string      `json:"id"`
			Model string      `json:"model"`
			Usage *tokenUsage `json:"usage"`
		} `json:"message"`
	}
	byID := map[string]float64{}
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 && bytes.Contains(line, []byte(`"usage"`)) && bytes.Contains(line, []byte(`"assistant"`)) {
			var e entry
			if json.Unmarshal(line, &e) == nil && e.Type == "assistant" && e.Message.Usage != nil {
				if p, known := priceFor(e.Message.Model); known {
					byID[e.Message.ID] = e.Message.Usage.cost(p)
				}
			}
		}
		if err != nil {
			break
		}
	}
	total := 0.0
	for _, c := range byID {
		total += c
	}
	return total
}

func formatUSD(usd float64, ok bool) string {
	switch {
	case !ok:
		return "-"
	case usd < 0.01:
		return "<$0.01"
	case usd < 100:
		return fmt.Sprintf("$%.2f", usd)
	}
	return fmt.Sprintf("$%.0f", usd)
}
