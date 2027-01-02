package usage

import (
	"bufio"
	"bytes"
	ord "cmp"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/grok"
	"github.com/haplydev/hagos/internal/harness"
)

// hagos usage: tokens, cost and plan limits of the coding agents on this
// machine, from their own session logs.

// usageVersion goes up when the parsers change, so cached results are read again.
const usageVersion = 3

// TokenCount tracks token breakdown for a reply or aggregate.
type TokenCount struct {
	Input      int64 `json:"input"` // not from the cache
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
}

func (t *TokenCount) add(o TokenCount) {
	t.Input += o.Input
	t.Output += o.Output
	t.CacheRead += o.CacheRead
	t.CacheWrite += o.CacheWrite
}

// Total returns the sum of all token categories.
func (t TokenCount) Total() int64 { return t.Input + t.Output + t.CacheRead + t.CacheWrite }

// Row is the usage of one model in one tool on one day.
type Row struct {
	Day      string     `json:"day"` // local date
	Tool     string     `json:"tool"`
	Model    string     `json:"model"`
	Requests int        `json:"requests"`
	Tokens   TokenCount `json:"tokens"`
	USD      float64    `json:"usd"`
	Priced   bool       `json:"priced"` // false: some or all prices are missing
}

// PlanWindow is one rate-limit window (e.g. 5h, 7d) of a subscription plan.
type PlanWindow struct {
	Name     string    `json:"name"` // 5h, 7d
	Used     float64   `json:"used_percent"`
	ResetsAt time.Time `json:"resets_at,omitzero"`
	Status   string    `json:"status,omitempty"`
}

// PlanLimits is how much of a subscription's limits is used, as last seen.
type PlanLimits struct {
	Tool    string       `json:"tool"`
	Plan    string       `json:"plan,omitempty"`
	Status  string       `json:"status,omitempty"`
	Seen    time.Time    `json:"seen"`
	Windows []PlanWindow `json:"windows"`
}

const (
	ToolClaude      = "claude-code"
	ToolCodex       = "codex"
	ToolPi          = "pi"
	ToolAntigravity = "antigravity"
	ToolGrok        = "grok-build"
)

// ToolTitles maps tool identifiers to display titles.
var ToolTitles = map[string]string{
	ToolClaude:      "Claude Code",
	ToolCodex:       "Codex",
	ToolPi:          "Pi",
	ToolAntigravity: "Antigravity",
	ToolGrok:        "Grok Build",
}

// Reply is one reply of a model, as read from a log. Short JSON names: the
// cache holds every reply.
type Reply struct {
	Requests int        `json:"n,omitempty"`  // calls in an aggregate row, zero for an individual reply
	ID       string     `json:"id,omitempty"` // the API's message or response id
	Day      string     `json:"d"`            // local date
	Tool     string     `json:"t"`
	Model    string     `json:"m"`
	Tokens   TokenCount `json:"k"`
	USD      float64    `json:"u,omitempty"`
	Priced   bool       `json:"p,omitempty"` // false: some or all prices are missing
}

func newReply(id, ts, tool, model string, t TokenCount, usd float64, priced bool) (Reply, bool) {
	day := logDay(ts)
	return Reply{ID: id, Day: day, Tool: tool, Model: ord.Or(model, "unknown"), Tokens: t, USD: usd, Priced: priced}, day != ""
}

// rowSet adds up usage by day, tool and model.
type rowSet map[string]*Row

func (s rowSet) add(r Reply) {
	key := r.Day + "\x00" + r.Tool + "\x00" + r.Model
	row := s[key]
	if row == nil {
		row = &Row{Day: r.Day, Tool: r.Tool, Model: r.Model, Priced: true}
		s[key] = row
	}
	row.Requests += max(1, r.Requests)
	row.Tokens.add(r.Tokens)
	row.USD += r.USD
	row.Priced = row.Priced && r.Priced
}

func (s rowSet) rows() []Row {
	out := make([]Row, 0, len(s))
	for _, r := range s {
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b Row) int {
		return ord.Or(ord.Compare(a.Day, b.Day), ord.Compare(a.Tool, b.Tool), ord.Compare(a.Model, b.Model))
	})
	return out
}

// logDay is the local date of a log timestamp (RFC 3339).
func logDay(ts string) string {
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return ""
	}
	return t.Local().Format(time.DateOnly)
}

// Both usage and worktree cost depend on Grok's session kind. The summary
// can appear or change without a write to usage.json.
type logStamp struct {
	Size        int64 `json:"size"`
	ModTime     int64 `json:"mtime"`
	SummaryTime int64 `json:"summary_mtime,omitempty"`
}

func stamp(path string, info fs.FileInfo) logStamp {
	s := logStamp{Size: info.Size(), ModTime: info.ModTime().UnixNano()}
	if info.Name() == "usage.json" {
		if summary, err := os.Stat(filepath.Join(filepath.Dir(path), "summary.json")); err == nil {
			s.SummaryTime = summary.ModTime().UnixNano()
		}
	}
	return s
}

// FileUsage is what one log file holds.
type FileUsage struct {
	logStamp
	Replies  []Reply     `json:"replies,omitempty"`
	Limits   *PlanLimits `json:"limits,omitempty"`
	subagent bool        // doctor skips these logs when sampling recent sessions
}

// ScanLines calls fn for each line that contains one of the words, so the
// big lines (file contents, tool output) are not decoded for nothing.
func ScanLines(path string, words []string, fn func(line []byte)) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		for _, w := range words {
			if bytes.Contains(line, []byte(w)) {
				fn(line)
				break
			}
		}
		if err != nil {
			return
		}
	}
}

// ClaudeUsage reads a Claude Code session log. A message is logged once per
// content block with the same usage, so it is counted once per message id.
func ClaudeUsage(path string) FileUsage {
	type message struct {
		ts    string
		model string
		usage TokenUsage
	}
	byID := map[string]message{}
	var order []string
	ScanLines(path, []string{`"usage"`}, func(line []byte) {
		var e struct {
			Type      string `json:"type"`
			Timestamp string `json:"timestamp"`
			Message   struct {
				ID    string      `json:"id"`
				Model string      `json:"model"`
				Usage *TokenUsage `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &e) != nil || e.Type != "assistant" || e.Message.Usage == nil || e.Message.Model == "<synthetic>" {
			return
		}
		if _, seen := byID[e.Message.ID]; !seen {
			order = append(order, e.Message.ID)
		}
		byID[e.Message.ID] = message{e.Timestamp, e.Message.Model, *e.Message.Usage}
	})
	var fu FileUsage
	for _, id := range order {
		m := byID[id]
		u := m.usage
		t := TokenCount{Input: int64(u.InputTokens), Output: int64(u.OutputTokens), CacheRead: int64(u.CacheReadTokens), CacheWrite: int64(u.CacheCreationTokens)}
		p, priced := PriceFor(m.model)
		if r, ok := newReply(id, m.ts, ToolClaude, m.model, t, u.Cost(p), priced); ok {
			fu.Replies = append(fu.Replies, r)
		}
	}
	return fu
}

type codexTokens struct {
	Input      int64 `json:"input_tokens"` // the cached ones included
	Cached     int64 `json:"cached_input_tokens"`
	CacheWrite int64 `json:"cache_write_input_tokens"`
	Output     int64 `json:"output_tokens"` // reasoning included
}

func (c codexTokens) sub(o codexTokens) codexTokens {
	return codexTokens{c.Input - o.Input, c.Cached - o.Cached, c.CacheWrite - o.CacheWrite, c.Output - o.Output}
}

func (c codexTokens) count() TokenCount {
	return TokenCount{Input: max(0, c.Input-c.Cached-c.CacheWrite), Output: c.Output, CacheRead: c.Cached, CacheWrite: c.CacheWrite}
}

func openAICost(t TokenCount, p Price) float64 {
	return (float64(t.Input)*p.Input + float64(t.Output)*p.Output + float64(t.CacheRead)*p.CacheRead + float64(t.CacheWrite)*p.Input*1.25) / 1e6
}

type codexRateLimits struct {
	Primary   *codexWindow `json:"primary"`
	Secondary *codexWindow `json:"secondary"`
	PlanType  string       `json:"plan_type"`
}

type codexWindow struct {
	UsedPercent   float64 `json:"used_percent"`
	WindowMinutes int     `json:"window_minutes"`
	ResetsAt      int64   `json:"resets_at"`
}

// CodexUsage reads a Codex session log. New logs have a token_usage_record
// per reply; older ones only running totals on token_count events, which
// repeat, so those count what each total added.
func CodexUsage(path string) FileUsage {
	type record struct {
		id, ts, model string
		t             codexTokens
	}
	var (
		model      string
		records    []record
		recordIDs  = map[string]bool{}
		fromTotals []record
		last       codexTokens
		limits     *PlanLimits
	)
	ScanLines(path, []string{`"turn_context"`, `"token_usage_record"`, `"token_count"`}, func(line []byte) {
		var e struct {
			Timestamp string          `json:"timestamp"`
			Type      string          `json:"type"`
			Payload   json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(line, &e) != nil {
			return
		}
		switch e.Type {
		case "turn_context":
			var p struct {
				Model string `json:"model"`
			}
			if json.Unmarshal(e.Payload, &p) == nil && p.Model != "" {
				model = p.Model
			}
		case "token_usage_record":
			var p struct {
				ResponseID string       `json:"response_id"`
				Usage      *codexTokens `json:"usage"`
			}
			if json.Unmarshal(e.Payload, &p) != nil || p.Usage == nil || (p.ResponseID != "" && recordIDs[p.ResponseID]) {
				return
			}
			recordIDs[p.ResponseID] = true
			records = append(records, record{p.ResponseID, e.Timestamp, model, *p.Usage})
		case "event_msg":
			var p struct {
				Type string `json:"type"`
				Info *struct {
					Total codexTokens `json:"total_token_usage"`
				} `json:"info"`
				RateLimits *codexRateLimits `json:"rate_limits"`
			}
			if json.Unmarshal(e.Payload, &p) != nil || p.Type != "token_count" {
				return
			}
			if p.Info != nil {
				d := p.Info.Total.sub(last)
				if d.Input < 0 || d.Output < 0 { // a new count started
					d = p.Info.Total
				}
				if d != (codexTokens{}) {
					fromTotals = append(fromTotals, record{"", e.Timestamp, model, d})
				}
				last = p.Info.Total
			}
			if l := codexLimits(p.RateLimits, e.Timestamp); l != nil {
				limits = l
			}
		}
	})
	if len(records) == 0 {
		records = fromTotals
	}
	fu := FileUsage{Limits: limits}
	for _, rec := range records {
		t := rec.t.count()
		p, priced := PriceFor(rec.model)
		if r, ok := newReply(rec.id, rec.ts, ToolCodex, rec.model, t, openAICost(t, p), priced); ok {
			fu.Replies = append(fu.Replies, r)
		}
	}
	return fu
}

func codexLimits(rl *codexRateLimits, ts string) *PlanLimits {
	if rl == nil || (rl.Primary == nil && rl.Secondary == nil) {
		return nil
	}
	seen, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return nil
	}
	l := &PlanLimits{Tool: ToolCodex, Plan: rl.PlanType, Seen: seen}
	for _, w := range []*codexWindow{rl.Primary, rl.Secondary} {
		if w != nil {
			l.Windows = append(l.Windows, PlanWindow{Name: windowName(w.WindowMinutes), Used: w.UsedPercent, ResetsAt: time.Unix(w.ResetsAt, 0)})
		}
	}
	return l
}

// windowName writes a limit's window the way Anthropic's headers do: 5h, 7d.
func windowName(minutes int) string {
	switch {
	case minutes > 0 && minutes%1440 == 0:
		return strconv.Itoa(minutes/1440) + "d"
	case minutes > 0 && minutes%60 == 0:
		return strconv.Itoa(minutes/60) + "h"
	}
	return strconv.Itoa(minutes) + "m"
}

// windowMinutes is the length of a window named like 5h or 7d, for sorting.
func windowMinutes(name string) int {
	n, err := strconv.Atoi(name[:max(0, len(name)-1)])
	if err != nil {
		return math.MaxInt
	}
	switch name[len(name)-1] {
	case 'd':
		return n * 1440
	case 'h':
		return n * 60
	}
	return n
}

// PiUsage reads a Pi session log. Pi writes each message's cost itself.
func PiUsage(path string) FileUsage {
	var fu FileUsage
	ScanLines(path, []string{`"usage"`}, func(line []byte) {
		var e struct {
			Timestamp string `json:"timestamp"`
			Message   struct {
				Role       string `json:"role"`
				Model      string `json:"model"`
				ResponseID string `json:"responseId"`
				Usage      *struct {
					Input      int64 `json:"input"`
					Output     int64 `json:"output"`
					CacheRead  int64 `json:"cacheRead"`
					CacheWrite int64 `json:"cacheWrite"`
					Cost       struct {
						Total float64 `json:"total"`
					} `json:"cost"`
				} `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &e) != nil || e.Message.Role != "assistant" || e.Message.Usage == nil {
			return
		}
		u := e.Message.Usage
		if r, ok := newReply(e.Message.ResponseID, e.Timestamp, ToolPi, e.Message.Model, TokenCount{u.Input, u.Output, u.CacheRead, u.CacheWrite}, u.Cost.Total, true); ok {
			fu.Replies = append(fu.Replies, r)
		}
	})
	return fu
}

// ClaudeConfigDir returns $CLAUDE_CONFIG_DIR or ~/.claude.
func ClaudeConfigDir() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude")
}

// CodexHome returns $CODEX_HOME or ~/.codex.
func CodexHome() string { return harness.CodexHome() }

// Source describes a directory of agent session logs to parse.
type Source struct {
	Tool  string // ToolClaude, ...
	Dir   string
	Parse func(string) FileUsage
	Match func(string) bool // nil: any *.jsonl file
}

func (src Source) match(path string) bool {
	if src.Match != nil {
		return src.Match(path)
	}
	return strings.HasSuffix(path, ".jsonl")
}

// DefaultSources returns all standard session log sources on this machine.
func DefaultSources() []Source {
	home, _ := os.UserHomeDir()
	return []Source{
		{Tool: ToolClaude, Dir: filepath.Join(ClaudeConfigDir(), "projects"), Parse: ClaudeUsage},
		{Tool: ToolCodex, Dir: filepath.Join(CodexHome(), "sessions"), Parse: CodexUsage},
		{Tool: ToolCodex, Dir: filepath.Join(CodexHome(), "archived_sessions"), Parse: CodexUsage},
		{Tool: ToolPi, Dir: filepath.Join(home, ".pi", "agent", "sessions"), Parse: PiUsage},
		{Tool: ToolGrok, Dir: grok.Sessions(nil), Parse: GrokUsage, Match: func(p string) bool { return filepath.Base(p) == "usage.json" }},
		{Tool: ToolAntigravity, Dir: filepath.Join(AgyDataDir(), "brain"), Parse: AgyUsage, Match: func(p string) bool { return filepath.Base(p) == "transcript.jsonl" }},
	}
}

type usageCache struct {
	Version int                  `json:"version"`
	Files   map[string]FileUsage `json:"files"`
}

// CachePath returns the default usage cache file path.
func CachePath() string { return filepath.Join(config.StateDir(), "usage-cache.json") }

// eachLog calls fn for each log file in sources, one at a time in any order.
func eachLog(sources []Source, fn func(src Source, path string, info fs.FileInfo)) {
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for _, src := range sources {
		visit := func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			mu.Lock()
			defer mu.Unlock()
			if !src.match(path) {
				return nil
			}
			if info, err := d.Info(); err == nil {
				fn(src, path, info)
			}
			return nil
		}

		// Claude projects and Antigravity conversations can have thousands
		// of folders even when every log is cached. Walk a few side by side.
		_ = filepath.WalkDir(src.Dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || path == src.Dir || !d.IsDir() {
				return visit(path, d, err)
			}
			slots <- struct{}{}
			wg.Go(func() {
				defer func() { <-slots }()
				_ = filepath.WalkDir(path, visit)
			})
			return filepath.SkipDir
		})
	}
	wg.Wait()
}

// Collect reads every log from sources, reusing cached entries for unchanged files.
func Collect(sources []Source, cachePath string) ([]Row, []PlanLimits) {
	cache := usageCache{Files: map[string]FileUsage{}}
	if data, err := os.ReadFile(cachePath); err == nil {
		_ = json.Unmarshal(data, &cache)
	}
	if cache.Version != usageVersion || cache.Files == nil {
		cache = usageCache{Version: usageVersion, Files: map[string]FileUsage{}}
	}
	type job struct {
		path  string
		stamp logStamp
		parse func(string) FileUsage
	}
	var jobs []job
	result := map[string]FileUsage{}
	eachLog(sources, func(src Source, path string, info fs.FileInfo) {
		current := stamp(path, info)
		if c, ok := cache.Files[path]; ok && c.logStamp == current {
			result[path] = c
			return
		}
		jobs = append(jobs, job{path, current, src.Parse})
	})
	var mu sync.Mutex
	var wg sync.WaitGroup
	next := make(chan job)
	for range runtime.NumCPU() {
		wg.Go(func() {
			for j := range next {
				fu := j.parse(j.path)
				fu.logStamp = j.stamp
				mu.Lock()
				result[j.path] = fu
				mu.Unlock()
			}
		})
	}
	for _, j := range jobs {
		next <- j
	}
	close(next)
	wg.Wait()

	// Files that are gone drop out of the cache too.
	if len(jobs) > 0 || len(result) != len(cache.Files) {
		cache.Files = result
		if data, err := json.Marshal(cache); err == nil {
			_ = config.WriteFileSafely(cachePath, data)
		}
	}

	// A resumed or forked session copies replies into its new log, so a
	// reply id counts once.
	all := rowSet{}
	seen := map[string]bool{}
	var codex *PlanLimits
	for _, path := range slices.Sorted(maps.Keys(result)) {
		fu := result[path]
		for _, r := range fu.Replies {
			if r.ID != "" {
				key := r.Tool + "\x00" + r.ID
				if seen[key] {
					continue
				}
				seen[key] = true
			}
			all.add(r)
		}
		if fu.Limits != nil && (codex == nil || fu.Limits.Seen.After(codex.Seen)) {
			codex = fu.Limits
		}
	}
	return all.rows(), planLimits(codex)
}

// CommandOptions are the CLI options relevant to `hagos usage`.
type CommandOptions struct {
	Install   bool
	Uninstall bool
	Output    string
}

// RunCommand executes `hagos usage`.
func RunCommand(o CommandOptions, args []string, la LaunchAgent) error {
	switch {
	case len(args) > 0 && args[0] == "proxy":
		return RunProxy() // what the LaunchAgent runs
	case len(args) > 0 && args[0] == AgyStatusLineArg:
		return RunAgyStatusLine(os.Stdin, time.Now()) // what Antigravity's statusLine runs
	case len(args) > 0:
		return fmt.Errorf("unknown usage command %q (hagos usage [--install|--uninstall])", args[0])
	case o.Install:
		return Install(false, la)
	case o.Uninstall:
		return Uninstall(la)
	}
	if o.Output != "" && o.Output != "json" && o.Output != "wide" {
		return fmt.Errorf("unknown output format %q (supported: wide, json)", o.Output)
	}
	rows, limits := Collect(DefaultSources(), CachePath())
	now := time.Now()
	if o.Output == "json" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if limits == nil {
			limits = []PlanLimits{}
		}
		if rows == nil {
			rows = []Row{}
		}
		return enc.Encode(struct {
			Limits []PlanLimits `json:"limits"`
			Days   []Row        `json:"days"`
		}{limits, rows})
	}
	if w := ProxyWarning(); w != "" {
		fmt.Fprintln(os.Stderr, "warning: "+w)
	}
	days := 7
	if o.Output == "wide" {
		days = 30
	}
	fmt.Print(Format(rows, limits, now, days, ColorOut()))
	return nil
}

// FormatTokens formats a token count compactly (e.g. 1.5k, 2.0M).
func FormatTokens(n int64) string {
	switch {
	case n == 0:
		return "-"
	case n < 1000:
		return strconv.FormatInt(n, 10)
	case n < 1e6:
		return fmt.Sprintf("%.1fk", float64(n)/1e3)
	case n < 1e9:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	}
	return fmt.Sprintf("%.2fB", float64(n)/1e9)
}

// FormatWhen writes a time near now short: 14:05 today, Mon 14:05 within a
// week, else Nov 2 14:05.
func FormatWhen(t, now time.Time) string {
	if t.IsZero() {
		return "?"
	}
	t = t.In(now.Location())
	switch d := t.Sub(now); {
	case t.Format(time.DateOnly) == now.Format(time.DateOnly):
		return t.Format("15:04")
	case d > -6*24*time.Hour && d < 6*24*time.Hour:
		return t.Format("Mon 15:04")
	}
	return t.Format("Jan 2 15:04")
}
