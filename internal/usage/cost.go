package usage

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

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/grok"
)

// Cost per worktree, estimated from session logs at API list prices.

// Price holds USD per million tokens for a model.
type Price struct {
	Input     float64
	Output    float64
	CacheRead float64
}

// Longest matching prefix wins. Cache writes are 1.25x input (5 minutes) or
// 2x input (1 hour); cache reads are listed per model. The OpenAI models are
// for Codex (hagos usage); their cache writes are 1.25x input too.
var prices = map[string]Price{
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

// PriceFor returns the price table entry for model using longest prefix match.
func PriceFor(model string) (Price, bool) {
	best, found := "", false
	for prefix := range prices {
		if strings.HasPrefix(model, prefix) && len(prefix) > len(best) {
			best, found = prefix, true
		}
	}
	return prices[best], found
}

// TokenUsage matches Claude Code's message.usage JSON object.
type TokenUsage struct {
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

// Cost calculates the USD cost of u at price p.
func (u TokenUsage) Cost(p Price) float64 {
	write5m, write1h := u.CacheCreationTokens, 0.0
	if u.CacheCreation != nil {
		write5m, write1h = u.CacheCreation.FiveMins, u.CacheCreation.OneHour
	}
	c := (u.InputTokens*p.Input + u.OutputTokens*p.Output +
		write5m*p.Input*1.25 + write1h*p.Input*2 + u.CacheReadTokens*p.CacheRead) / 1e6
	if u.Speed == "fast" {
		c *= 2 // fast mode costs twice the standard rate
	}
	return c
}

type fileCost struct {
	Size    int64              `json:"size"`
	ModTime int64              `json:"mtime"`
	USD     float64            `json:"usd"`
	Turns   map[string]float64 `json:"turns,omitempty"` // Grok forks share turns
}

// CostCache keeps the result per log file, so list only re-reads files that grew.
type CostCache struct {
	mu    sync.Mutex
	path  string
	Files map[string]fileCost `json:"files"`
	dirty bool
}

// LoadCostCache loads the cached per-log cost table from StateDir.
func LoadCostCache() *CostCache {
	c := &CostCache{path: filepath.Join(config.StateDir(), "cost-cache.json"), Files: map[string]fileCost{}}
	if data, err := os.ReadFile(c.path); err == nil {
		_ = json.Unmarshal(data, c)
		if c.Files == nil {
			c.Files = map[string]fileCost{}
		}
	}
	return c
}

// Save writes the cost cache back to disk if modified.
func (c *CostCache) Save() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.dirty {
		return
	}
	if data, err := json.Marshal(c); err == nil {
		_ = os.MkdirAll(filepath.Dir(c.path), 0o755)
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

// ClaudeLogDir is where Claude Code keeps the sessions started in dir.
func ClaudeLogDir(dir string) string {
	return filepath.Join(ClaudeConfigDir(), "projects", nonAlnum.ReplaceAllString(dir, "-"))
}

// PiLogDir is where Pi keeps the sessions started in dir.
func PiLogDir(dir string) string {
	home, _ := os.UserHomeDir()
	safe := "--" + strings.NewReplacer("/", "-", "\\", "-", ":", "-").Replace(strings.TrimPrefix(dir, "/")) + "--"
	return filepath.Join(home, ".pi", "agent", "sessions", safe)
}

// JSONLLogs lists the .jsonl session logs under dirFunc(worktree): all of them
// (including subagents in subfolders) when subagents is true, else only the
// top-level logs.
func JSONLLogs(dirFunc func(string) string) func(string, bool) []string {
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

type costReader struct {
	logs func(dir string, subagents bool) []string
	cost func(path string) float64
}

var costReaders = []costReader{
	{logs: JSONLLogs(ClaudeLogDir), cost: SessionCost},
	{logs: JSONLLogs(PiLogDir), cost: PiSessionCost},
	{logs: AgyLogFiles, cost: AgySessionCost},
}

// cachedCost only reads a log when it changed. A Grok usage file can be
// replaced several times in one second without changing size.
func (c *CostCache) cachedCost(path string, read func(string) fileCost) (fileCost, bool) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return fileCost{}, false
	}

	c.mu.Lock()
	cached, hit := c.Files[path]
	c.mu.Unlock()
	if hit && cached.Size == info.Size() && cached.ModTime == info.ModTime().UnixNano() {
		return cached, true
	}

	cost := read(path)
	cost.Size, cost.ModTime = info.Size(), info.ModTime().UnixNano()
	c.mu.Lock()
	c.Files[path] = cost
	c.dirty = true
	c.mu.Unlock()
	return cost, true
}

// WorktreeCost adds up all sessions (author, reviewers, subagents) that ran
// in the worktree, of every harness whose logs Hagos can read.
func (c *CostCache) WorktreeCost(dir string) (usd float64, ok bool) {
	for _, r := range costReaders {
		for _, path := range r.logs(dir, true) {
			cost, found := c.cachedCost(path, func(p string) fileCost {
				return fileCost{USD: r.cost(p)}
			})
			if found {
				ok = true
				usd += cost.USD
			}
		}
	}

	// Grok copies usage into forks. Count each priced turn once, as
	// Collect does, even if the original session is gone.
	seen := map[string]bool{}
	for _, path := range grok.Files(dir, "usage.json") {
		cost, _ := c.cachedCost(path, grokFileCost)
		for id, amount := range cost.Turns {
			if !seen[id] {
				seen[id] = true
				ok = true
				usd += amount
			}
		}
	}
	return usd, ok
}

// PiSessionCost adds up a Pi session log. Pi writes each message's cost
// itself (usage.cost.total, in USD, for whatever provider it used).
func PiSessionCost(path string) float64 {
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

// SessionCost reads one Claude Code session log. A message is logged once per
// content block with the same usage, so it is counted once per message id.
func SessionCost(path string) float64 {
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
			Usage *TokenUsage `json:"usage"`
		} `json:"message"`
	}
	byID := map[string]float64{}
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 && bytes.Contains(line, []byte(`"usage"`)) && bytes.Contains(line, []byte(`"assistant"`)) {
			var e entry
			if json.Unmarshal(line, &e) == nil && e.Type == "assistant" && e.Message.Usage != nil {
				if p, known := PriceFor(e.Message.Model); known {
					byID[e.Message.ID] = e.Message.Usage.Cost(p)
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

// FormatUSD formats a worktree cost for table display.
func FormatUSD(usd float64, ok bool) string {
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
