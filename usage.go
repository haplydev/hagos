package main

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
)

// agentctl usage: tokens, cost and plan limits of the coding agents on this
// machine, from their own session logs. It counts every session, also the
// ones agentctl did not start (headless runs, scripts):
//
//   - Claude Code: ~/.claude/projects/**/*.jsonl, one line per message with
//     its model and token usage.
//   - Codex: ~/.codex/sessions and archived_sessions, a token_usage_record
//     per reply (older logs: running totals on token_count events). The
//     token_count events also carry the plan limits (5 hours, week).
//   - Pi: ~/.pi/agent/sessions, usage and cost per message.
//
// Claude Code writes no plan limits to its logs. The Anthropic API sends
// them as headers on every reply, so `agentctl usage proxy` sits between
// Claude Code and the API and saves them (usageproxy.go).
//
// Costs are API list prices: on a subscription, what the work would have
// cost, not what you pay.

// usageVersion goes up when the parsers change, so cached results are read again.
const usageVersion = 2

type tokenCount struct {
	Input      int64 `json:"input"` // not from the cache
	Output     int64 `json:"output"`
	CacheRead  int64 `json:"cache_read"`
	CacheWrite int64 `json:"cache_write"`
}

func (t *tokenCount) add(o tokenCount) {
	t.Input += o.Input
	t.Output += o.Output
	t.CacheRead += o.CacheRead
	t.CacheWrite += o.CacheWrite
}

func (t tokenCount) total() int64 { return t.Input + t.Output + t.CacheRead + t.CacheWrite }

// usageRow is the usage of one model in one tool on one day.
type usageRow struct {
	Day      string     `json:"day"` // local date
	Tool     string     `json:"tool"`
	Model    string     `json:"model"`
	Requests int        `json:"requests"`
	Tokens   tokenCount `json:"tokens"`
	USD      float64    `json:"usd"`
	Priced   bool       `json:"priced"` // false: the model is not in the price table
}

type planWindow struct {
	Name     string    `json:"name"` // 5h, 7d
	Used     float64   `json:"used_percent"`
	ResetsAt time.Time `json:"resets_at,omitzero"`
	Status   string    `json:"status,omitempty"`
}

// planLimits is how much of a subscription's limits is used, as last seen.
type planLimits struct {
	Tool    string       `json:"tool"`
	Plan    string       `json:"plan,omitempty"`
	Status  string       `json:"status,omitempty"`
	Seen    time.Time    `json:"seen"`
	Windows []planWindow `json:"windows"`
}

const (
	toolClaude = "claude-code"
	toolCodex  = "codex"
	toolPi     = "pi"
)

var toolTitles = map[string]string{toolClaude: "Claude Code", toolCodex: "Codex", toolPi: "Pi"}

// reply is one reply of a model, as read from a log. Short JSON names: the
// cache holds every reply.
type reply struct {
	ID     string     `json:"id,omitempty"` // the API's message or response id
	Day    string     `json:"d"`            // local date
	Tool   string     `json:"t"`
	Model  string     `json:"m"`
	Tokens tokenCount `json:"k"`
	USD    float64    `json:"u,omitempty"`
	Priced bool       `json:"p,omitempty"` // false: the model is not in the price table
}

func newReply(id, ts, tool, model string, t tokenCount, usd float64, priced bool) (reply, bool) {
	day := logDay(ts)
	return reply{id, day, tool, ord.Or(model, "unknown"), t, usd, priced}, day != ""
}

// rowSet adds up usage by day, tool and model.
type rowSet map[string]*usageRow

func (s rowSet) add(r reply) {
	key := r.Day + "\x00" + r.Tool + "\x00" + r.Model
	row := s[key]
	if row == nil {
		row = &usageRow{Day: r.Day, Tool: r.Tool, Model: r.Model, Priced: true}
		s[key] = row
	}
	row.Requests++
	row.Tokens.add(r.Tokens)
	row.USD += r.USD
	row.Priced = row.Priced && r.Priced
}

func (s rowSet) rows() []usageRow {
	out := make([]usageRow, 0, len(s))
	for _, r := range s {
		out = append(out, *r)
	}
	slices.SortFunc(out, func(a, b usageRow) int {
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

// fileUsage is what one log file holds, cached by its size and time.
type fileUsage struct {
	Size    int64       `json:"size"`
	ModTime int64       `json:"mtime"`
	Replies []reply     `json:"replies,omitempty"`
	Limits  *planLimits `json:"limits,omitempty"`
}

// scanLines calls fn for each line that contains one of the words, so the
// big lines (file contents, tool output) are not decoded for nothing.
func scanLines(path string, words []string, fn func(line []byte)) {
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

// claudeUsage reads a Claude Code session log. A message is logged once per
// content block with the same usage, so it is counted once per message id.
func claudeUsage(path string) fileUsage {
	type message struct {
		ts    string
		model string
		usage tokenUsage
	}
	byID := map[string]message{}
	var order []string
	scanLines(path, []string{`"usage"`}, func(line []byte) {
		var e struct {
			Type      string `json:"type"`
			Timestamp string `json:"timestamp"`
			Message   struct {
				ID    string      `json:"id"`
				Model string      `json:"model"`
				Usage *tokenUsage `json:"usage"`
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
	var fu fileUsage
	for _, id := range order {
		m := byID[id]
		u := m.usage
		t := tokenCount{Input: int64(u.InputTokens), Output: int64(u.OutputTokens), CacheRead: int64(u.CacheReadTokens), CacheWrite: int64(u.CacheCreationTokens)}
		p, priced := priceFor(m.model)
		if r, ok := newReply(id, m.ts, toolClaude, m.model, t, u.cost(p), priced); ok {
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

func (c codexTokens) count() tokenCount {
	return tokenCount{Input: max(0, c.Input-c.Cached-c.CacheWrite), Output: c.Output, CacheRead: c.Cached, CacheWrite: c.CacheWrite}
}

func openAICost(t tokenCount, p price) float64 {
	return (float64(t.Input)*p.input + float64(t.Output)*p.output + float64(t.CacheRead)*p.cacheRead + float64(t.CacheWrite)*p.input*1.25) / 1e6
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

// codexUsage reads a Codex session log. New logs have a token_usage_record
// per reply; older ones only running totals on token_count events, which
// repeat, so those count what each total added.
func codexUsage(path string) fileUsage {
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
		limits     *planLimits
	)
	scanLines(path, []string{`"turn_context"`, `"token_usage_record"`, `"token_count"`}, func(line []byte) {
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
	fu := fileUsage{Limits: limits}
	for _, rec := range records {
		t := rec.t.count()
		p, priced := priceFor(rec.model)
		if r, ok := newReply(rec.id, rec.ts, toolCodex, rec.model, t, openAICost(t, p), priced); ok {
			fu.Replies = append(fu.Replies, r)
		}
	}
	return fu
}

func codexLimits(rl *codexRateLimits, ts string) *planLimits {
	if rl == nil || (rl.Primary == nil && rl.Secondary == nil) {
		return nil
	}
	seen, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return nil
	}
	l := &planLimits{Tool: toolCodex, Plan: rl.PlanType, Seen: seen}
	for _, w := range []*codexWindow{rl.Primary, rl.Secondary} {
		if w != nil {
			l.Windows = append(l.Windows, planWindow{Name: windowName(w.WindowMinutes), Used: w.UsedPercent, ResetsAt: time.Unix(w.ResetsAt, 0)})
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

// piUsage reads a Pi session log. Pi writes each message's cost itself.
func piUsage(path string) fileUsage {
	var fu fileUsage
	scanLines(path, []string{`"usage"`}, func(line []byte) {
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
		if r, ok := newReply(e.Message.ResponseID, e.Timestamp, toolPi, e.Message.Model, tokenCount{u.Input, u.Output, u.CacheRead, u.CacheWrite}, u.Cost.Total, true); ok {
			fu.Replies = append(fu.Replies, r)
		}
	})
	return fu
}

func claudeConfigDir() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude")
}

func codexHome() string {
	if d := os.Getenv("CODEX_HOME"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".codex")
}

type usageSource struct {
	dir   string
	parse func(string) fileUsage
}

func usageSources() []usageSource {
	home, _ := os.UserHomeDir()
	return []usageSource{
		{filepath.Join(claudeConfigDir(), "projects"), claudeUsage},
		{filepath.Join(codexHome(), "sessions"), codexUsage},
		{filepath.Join(codexHome(), "archived_sessions"), codexUsage},
		{filepath.Join(home, ".pi", "agent", "sessions"), piUsage},
	}
}

type usageCache struct {
	Version int                  `json:"version"`
	Files   map[string]fileUsage `json:"files"`
}

func usageCachePath() string { return filepath.Join(stateDir(), "usage-cache.json") }

// collectUsage reads every log, the ones that did not change from the cache.
func collectUsage(sources []usageSource, cachePath string) ([]usageRow, []planLimits) {
	cache := usageCache{Files: map[string]fileUsage{}}
	if data, err := os.ReadFile(cachePath); err == nil {
		_ = json.Unmarshal(data, &cache)
	}
	if cache.Version != usageVersion || cache.Files == nil {
		cache = usageCache{Version: usageVersion, Files: map[string]fileUsage{}}
	}
	type job struct {
		path  string
		info  fs.FileInfo
		parse func(string) fileUsage
	}
	var jobs []job
	result := map[string]fileUsage{}
	for _, src := range sources {
		_ = filepath.WalkDir(src.dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			if c, ok := cache.Files[path]; ok && c.Size == info.Size() && c.ModTime == info.ModTime().UnixNano() {
				result[path] = c
				return nil
			}
			jobs = append(jobs, job{path, info, src.parse})
			return nil
		})
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	next := make(chan job)
	for range runtime.NumCPU() {
		wg.Go(func() {
			for j := range next {
				fu := j.parse(j.path)
				fu.Size, fu.ModTime = j.info.Size(), j.info.ModTime().UnixNano()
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
			_ = writeFileSafely(cachePath, data)
		}
	}

	// A resumed or forked session copies replies into its new log, so a
	// reply id counts once.
	all := rowSet{}
	seen := map[string]bool{}
	var codex *planLimits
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
	var limits []planLimits
	if l, err := loadClaudeLimits(); err == nil {
		limits = append(limits, l)
	}
	if codex != nil {
		limits = append(limits, *codex)
	}
	return all.rows(), limits
}

// writeFileSafely writes through a temporary file of its own, so a reader
// never gets half a file and two writers never share one.
func writeFileSafely(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if err := ord.Or(werr, cerr); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return nil
}

// usageCmd is `agentctl usage`: plan limits, then tokens and cost per tool
// and per model. --install sets it up for the installed agents, and `usage
// proxy` is the proxy that sees Claude's limits.
func (a *app) usageCmd(args []string) error {
	switch {
	case len(args) > 0 && args[0] == "proxy":
		return runUsageProxy() // what the LaunchAgent runs
	case len(args) > 0:
		return fmt.Errorf("unknown usage command %q (agentctl usage [--install|--uninstall])", args[0])
	case a.o.install:
		return installUsage(false)
	case a.o.uninstall:
		return uninstallUsage()
	}
	if a.o.output != "" && a.o.output != "json" && a.o.output != "wide" {
		return fmt.Errorf("unknown output format %q (supported: wide, json)", a.o.output)
	}
	rows, limits := collectUsage(usageSources(), usageCachePath())
	now := time.Now()
	if a.o.output == "json" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if limits == nil {
			limits = []planLimits{}
		}
		if rows == nil {
			rows = []usageRow{}
		}
		return enc.Encode(struct {
			Limits []planLimits `json:"limits"`
			Days   []usageRow   `json:"days"`
		}{limits, rows})
	}
	if w := usageProxyWarning(); w != "" {
		fmt.Fprintln(os.Stderr, "warning: "+w)
	}
	fmt.Print(formatUsage(rows, limits, now, a.o.output == "wide"))
	return nil
}

func formatUsage(rows []usageRow, limits []planLimits, now time.Time, wide bool) string {
	var b strings.Builder
	b.WriteString("Plan limits\n")
	if !slices.ContainsFunc(limits, func(l planLimits) bool { return l.Tool == toolClaude }) {
		fmt.Fprintf(&b, "  %-14s not seen yet: agentctl usage --install\n", toolTitles[toolClaude])
	}
	for _, l := range limits {
		title := toolTitles[l.Tool]
		if l.Plan != "" {
			title += " (" + l.Plan + ")"
		}
		fmt.Fprintf(&b, "  %-14s", title)
		for _, w := range l.Windows {
			used, when := w.Used, "resets "+formatWhen(w.ResetsAt, now)
			if !w.ResetsAt.IsZero() && w.ResetsAt.Before(now) {
				used, when = 0, "reset since"
			}
			fmt.Fprintf(&b, "  %-3s %3.0f%%  %-17s", w.Name, used, when)
		}
		fmt.Fprintf(&b, "  seen %s", formatWhen(l.Seen, now))
		if l.Status != "" && l.Status != "allowed" {
			b.WriteString("  (" + strings.ReplaceAll(l.Status, "_", " ") + ")")
		}
		b.WriteString("\n")
	}

	today := now.Format(time.DateOnly)
	since := func(days int) string { return now.AddDate(0, 0, 1-days).Format(time.DateOnly) }
	periods := []struct {
		name string
		from string
	}{{"today", today}, {"7 days", since(7)}, {"30 days", since(30)}}
	type sum struct {
		tokens int64
		usd    float64
	}
	tools := []string{toolClaude, toolCodex, toolPi}
	sums := map[string][]sum{}
	for _, t := range append(tools, "") {
		sums[t] = make([]sum, len(periods))
	}
	for _, r := range rows {
		for i, p := range periods {
			if r.Day >= p.from && r.Day <= today {
				for _, t := range []string{r.Tool, ""} {
					sums[t][i].tokens += r.Tokens.total()
					sums[t][i].usd += r.USD
				}
			}
		}
	}
	fmt.Fprintf(&b, "\n%-16s", "Usage")
	for _, p := range periods {
		fmt.Fprintf(&b, "%18s", p.name)
	}
	b.WriteString("\n")
	for _, t := range append(tools, "") {
		title := toolTitles[t]
		if t == "" {
			title = "Total"
		}
		fmt.Fprintf(&b, "  %-14s", title)
		for _, s := range sums[t] {
			fmt.Fprintf(&b, "%9s %8s", formatTokens(s.tokens), formatCost(s.usd))
		}
		b.WriteString("\n")
	}

	// Models of the last 30 days, the costliest first.
	type modelSum struct {
		tool, model string
		requests    int
		tokens      tokenCount
		usd         float64
		priced      bool
	}
	byModel := map[string]*modelSum{}
	for _, r := range rows {
		if r.Day < periods[2].from {
			continue
		}
		k := r.Tool + "\x00" + r.Model
		m := byModel[k]
		if m == nil {
			m = &modelSum{tool: r.Tool, model: r.Model, priced: true}
			byModel[k] = m
		}
		m.requests += r.Requests
		m.tokens.add(r.Tokens)
		m.usd += r.USD
		m.priced = m.priced && r.Priced
	}
	models := slices.SortedFunc(maps.Values(byModel), func(a, b *modelSum) int {
		return ord.Or(ord.Compare(b.usd, a.usd), ord.Compare(b.tokens.total(), a.tokens.total()), ord.Compare(a.model, b.model))
	})
	if len(models) > 0 {
		fmt.Fprintf(&b, "\n%-36s %8s %8s %8s %10s %10s %9s\n", "Models, 30 days", "replies", "input", "output", "cache read", "cache wrt", "cost")
		for _, m := range models {
			cost := formatCost(m.usd)
			if !m.priced {
				cost = "no price"
			}
			t := m.tokens
			fmt.Fprintf(&b, "  %-22s %-11s %8d %8s %8s %10s %10s %9s\n", m.model, toolTitles[m.tool], m.requests,
				formatTokens(t.Input), formatTokens(t.Output), formatTokens(t.CacheRead), formatTokens(t.CacheWrite), cost)
		}
	}

	if wide {
		fmt.Fprintf(&b, "\n%-14s", "Day")
		for _, t := range tools {
			fmt.Fprintf(&b, "%18s", toolTitles[t])
		}
		fmt.Fprintf(&b, "%18s\n", "Total")
		for d := range 30 {
			day := now.AddDate(0, 0, -d).Format(time.DateOnly)
			daySums := map[string]sum{}
			for _, r := range rows {
				if r.Day == day {
					for _, t := range []string{r.Tool, ""} {
						s := daySums[t]
						s.tokens += r.Tokens.total()
						s.usd += r.USD
						daySums[t] = s
					}
				}
			}
			if daySums[""].tokens == 0 {
				continue
			}
			fmt.Fprintf(&b, "  %-12s", day)
			for _, t := range append(tools, "") {
				fmt.Fprintf(&b, "%9s %8s", formatTokens(daySums[t].tokens), formatCost(daySums[t].usd))
			}
			b.WriteString("\n")
		}
	}

	b.WriteString("\nTokens are the counts the API gave back, cache reads included. Cost is the\nAPI list price: on a subscription you pay the plan, not this.\n")
	return b.String()
}

func formatCost(usd float64) string { return formatUSD(usd, usd > 0) }

func formatTokens(n int64) string {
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

// formatWhen writes a time near now short: 14:05 today, Mon 14:05 within a
// week, else Nov 2 14:05.
func formatWhen(t, now time.Time) string {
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
