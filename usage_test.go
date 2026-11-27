package main

import (
	"bufio"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func writeLog(t *testing.T, dir, name string, lines ...string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestClaudeUsage(t *testing.T) {
	path := writeLog(t, t.TempDir(), "s.jsonl",
		`{"type":"user","timestamp":"2026-11-20T10:00:00Z","message":{"role":"user","content":"hi"}}`,
		// One message, logged once per content block.
		`{"type":"assistant","timestamp":"2026-11-20T10:00:01Z","message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"input_tokens":10,"output_tokens":100,"cache_read_input_tokens":1000,"cache_creation_input_tokens":200}}}`,
		`{"type":"assistant","timestamp":"2026-11-20T10:00:02Z","message":{"id":"msg_1","model":"claude-opus-5-5","usage":{"input_tokens":10,"output_tokens":100,"cache_read_input_tokens":1000,"cache_creation_input_tokens":200}}}`,
		`{"type":"assistant","timestamp":"2026-11-20T10:00:03Z","message":{"id":"msg_2","model":"<synthetic>","usage":{"input_tokens":0,"output_tokens":0}}}`,
		`{"type":"assistant","timestamp":"2026-11-20T10:00:04Z","message":{"id":"msg_3","model":"claude-new-9","usage":{"input_tokens":5,"output_tokens":5}}}`,
	)
	fu := claudeUsage(path)
	if len(fu.Replies) != 2 {
		t.Fatalf("replies = %+v, want msg_1 and msg_3", fu.Replies)
	}
	r := fu.Replies[0]
	want := tokenCount{Input: 10, Output: 100, CacheRead: 1000, CacheWrite: 200}
	// Opus 5.5: $4 in, $20 out, $0.20 cache read, cache write 1.25x input.
	wantUSD := (10*4 + 100*20 + 1000*0.20 + 200*4*1.25) / 1e6
	if r.ID != "msg_1" || r.Tokens != want || !near(r.USD, wantUSD) || !r.Priced || r.Day != logDay("2026-11-20T10:00:01Z") {
		t.Errorf("msg_1 = %+v, want tokens %+v and $%v", r, want, wantUSD)
	}
	if fu.Replies[1].Priced {
		t.Errorf("an unknown model is not priced: %+v", fu.Replies[1])
	}
}

func TestCodexUsage(t *testing.T) {
	dir := t.TempDir()
	// A new log: one record per reply (the second is a repeat), and limits.
	path := writeLog(t, dir, "new.jsonl",
		`{"timestamp":"2026-11-26T08:00:30Z","type":"turn_context","payload":{"model":"gpt-6.1-sol"}}`,
		`{"timestamp":"2026-11-26T08:00:31Z","type":"token_usage_record","payload":{"response_id":"resp_1","usage":{"input_tokens":1000,"cached_input_tokens":800,"cache_write_input_tokens":0,"output_tokens":50}}}`,
		`{"timestamp":"2026-11-26T08:00:31Z","type":"token_usage_record","payload":{"response_id":"resp_1","usage":{"input_tokens":1000,"cached_input_tokens":800,"cache_write_input_tokens":0,"output_tokens":50}}}`,
		`{"timestamp":"2026-11-26T08:00:32Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":1000,"cached_input_tokens":800,"output_tokens":50}},"rate_limits":{"primary":{"used_percent":6.0,"window_minutes":300,"resets_at":1795698039},"secondary":{"used_percent":17.0,"window_minutes":10080,"resets_at":1796213313},"plan_type":"plus"}}}`,
	)
	fu := codexUsage(path)
	if len(fu.Replies) != 1 {
		t.Fatalf("replies = %+v, want one", fu.Replies)
	}
	r := fu.Replies[0]
	if want := (tokenCount{Input: 200, Output: 50, CacheRead: 800}); r.Tokens != want || r.Model != "gpt-6.1-sol" || r.ID != "resp_1" {
		t.Errorf("reply = %+v, want %+v of gpt-6.1-sol", r, want)
	}
	if want := (200*2 + 50*10 + 800*0.10) / 1e6; !near(r.USD, want) {
		t.Errorf("cost = %v, want %v", r.USD, want)
	}
	l := fu.Limits
	if l == nil || l.Plan != "plus" || len(l.Windows) != 2 || l.Windows[0].Name != "5h" || l.Windows[0].Used != 6 || l.Windows[1].Name != "7d" || l.Windows[1].ResetsAt.Unix() != 1796213313 {
		t.Errorf("limits = %+v", l)
	}

	// An old log: only running totals, which repeat.
	old := writeLog(t, dir, "old.jsonl",
		`{"timestamp":"2026-10-01T08:00:00Z","type":"turn_context","payload":{"model":"gpt-5.5"}}`,
		`{"timestamp":"2026-10-01T08:00:01Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"cached_input_tokens":0,"output_tokens":10}}}}`,
		`{"timestamp":"2026-10-01T08:00:02Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":100,"cached_input_tokens":0,"output_tokens":10}}}}`,
		`{"timestamp":"2026-10-01T08:00:03Z","type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":250,"cached_input_tokens":100,"output_tokens":30}}}}`,
	)
	var sum tokenCount
	fu = codexUsage(old)
	for _, r := range fu.Replies {
		sum.add(r.Tokens)
	}
	if want := (tokenCount{Input: 150, Output: 30, CacheRead: 100}); len(fu.Replies) != 2 || sum != want {
		t.Errorf("old log: %+v, sum %+v, want 2 replies and %+v", fu.Replies, sum, want)
	}
}

func TestPiUsage(t *testing.T) {
	path := writeLog(t, t.TempDir(), "p.jsonl",
		`{"type":"message","timestamp":"2026-09-04T17:07:46.866Z","message":{"role":"user","content":"hi"}}`,
		`{"type":"message","timestamp":"2026-09-04T17:07:47Z","message":{"role":"assistant","provider":"openai-codex","model":"gpt-5.5","responseId":"resp_9","usage":{"input":1624,"output":73,"cacheRead":0,"cacheWrite":0,"cost":{"total":0.01031}}}}`,
	)
	fu := piUsage(path)
	if len(fu.Replies) != 1 || fu.Replies[0].Tokens.total() != 1697 || fu.Replies[0].USD != 0.01031 || fu.Replies[0].ID != "resp_9" {
		t.Errorf("replies = %+v", fu.Replies)
	}
}

func TestAgyUsage(t *testing.T) {
	brain := t.TempDir()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	compact := writeLog(t, brain, "conv-1/.system_generated/logs/transcript.jsonl",
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-26T17:00:00Z","content":"hi"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-26T17:00:01Z","model":"gemini-4-neon-high","input_tokens":1000,"cache_read_tokens":5000,"output_tokens":200}`,
		`{"step_index":2,"type":"PLANNER_RESPONSE","created_at":"2026-11-26T17:00:02Z","model":"gemini-future-9","input_tokens":10,"output_tokens":5}`,
	)
	// transcript_full.jsonl has the same steps and must not be double-counted.
	writeLog(t, brain, "conv-1/.system_generated/logs/transcript_full.jsonl",
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-26T17:00:01Z","model":"gemini-4-neon-high","input_tokens":1000,"cache_read_tokens":5000,"output_tokens":200}`,
	)
	fu := agyUsage(compact)
	if len(fu.Replies) != 2 {
		t.Fatalf("replies = %+v, want 2", fu.Replies)
	}
	r := fu.Replies[0]
	want := tokenCount{Input: 1000, Output: 200, CacheRead: 5000}
	wantUSD := (1000*3 + 200*15 + 5000*0.15) / 1e6
	if r.ID != "conv-1:1" || r.Tool != toolAntigravity || r.Tokens != want || !near(r.USD, wantUSD) || !r.Priced {
		t.Errorf("reply[0] = %+v, want tokens %+v and $%v", r, want, wantUSD)
	}
	if fu.Replies[1].Priced {
		t.Errorf("unknown model should not be priced: %+v", fu.Replies[1])
	}

	sources := []usageSource{{dir: brain, parse: agyUsage, match: func(p string) bool { return filepath.Base(p) == "transcript.jsonl" }}}
	rows, _ := collectUsage(sources, filepath.Join(t.TempDir(), "cache.json"))
	if len(rows) != 2 || rows[0].Requests != 1 || rows[1].Requests != 1 {
		t.Errorf("collectUsage double-counted transcript_full.jsonl: %+v", rows)
	}
}

func TestCollectUsage(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir) // no Claude limits saved there
	line := func(id string) string {
		return `{"type":"assistant","timestamp":"2026-11-20T10:00:01Z","message":{"id":"` + id + `","model":"claude-opus-5-5","usage":{"input_tokens":1,"output_tokens":1}}}`
	}
	claude := filepath.Join(dir, "claude")
	writeLog(t, claude, "a/one.jsonl", line("msg_1"), line("msg_2"))
	// A resumed session copies msg_2 into its own log.
	writeLog(t, claude, "a/two.jsonl", line("msg_2"), line("msg_3"))
	cachePath := filepath.Join(dir, "cache.json")
	parsed := 0
	sources := []usageSource{{dir: claude, parse: func(p string) fileUsage { parsed++; return claudeUsage(p) }}}

	for range 2 {
		rows, _ := collectUsage(sources, cachePath)
		if len(rows) != 1 || rows[0].Requests != 3 || rows[0].Tokens.total() != 6 {
			t.Fatalf("rows = %+v, want 3 replies", rows)
		}
	}
	if parsed != 2 {
		t.Errorf("parsed %d files, want 2: the second run reads the cache", parsed)
	}
}

func TestLimitsFromHeaders(t *testing.T) {
	h := http.Header{}
	for k, v := range map[string]string{
		"Anthropic-Ratelimit-Unified-Status":                 "allowed_warning",
		"Anthropic-Ratelimit-Unified-5h-Utilization":         "0.33",
		"Anthropic-Ratelimit-Unified-5h-Reset":               "1795693200",
		"Anthropic-Ratelimit-Unified-5h-Status":              "allowed",
		"Anthropic-Ratelimit-Unified-7d-Utilization":         "0.86",
		"Anthropic-Ratelimit-Unified-7d-Reset":               "1795690800",
		"Anthropic-Ratelimit-Unified-Grace-5h-Utilization":   "0.1",
		"Anthropic-Ratelimit-Unified-Overage-Status":         "rejected",
		"Anthropic-Ratelimit-Unified-Reset":                  "1795690800",
		"Anthropic-Ratelimit-Unified-Representative-Claim":   "seven_day",
		"Anthropic-Ratelimit-Unified-7d-Surpassed-Threshold": "0.75",
	} {
		h.Set(k, v)
	}
	l, ok := limitsFromHeaders(h, time.Unix(1795690000, 0))
	if !ok || l.Status != "allowed_warning" || len(l.Windows) != 2 {
		t.Fatalf("limits = %+v, %v", l, ok)
	}
	w5, w7 := l.Windows[0], l.Windows[1]
	if w5.Name != "5h" || !near(w5.Used, 33) || w5.ResetsAt.Unix() != 1795693200 || w5.Status != "allowed" || w7.Name != "7d" || !near(w7.Used, 86) {
		t.Errorf("windows = %+v", l.Windows)
	}
	if _, ok := limitsFromHeaders(http.Header{"Anthropic-Ratelimit-Requests-Limit": {"50"}}, time.Now()); ok {
		t.Error("API key rate limits are not plan limits")
	}
}

func TestSetJSONEnv(t *testing.T) {
	in := []byte(`{
  "model": "opus",
  "env": {"FOO": "1"},
  "hooks": {"Stop": []}
}`)
	url := "http://127.0.0.1:8401"
	out, err := setJSONEnv(in, "ANTHROPIC_BASE_URL", &url)
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "model": "opus",
  "env": {
    "FOO": "1",
    "ANTHROPIC_BASE_URL": "http://127.0.0.1:8401"
  },
  "hooks": {
    "Stop": []
  }
}
`
	if string(out) != want {
		t.Errorf("set:\n%s\nwant:\n%s", out, want)
	}
	out, err = setJSONEnv(out, "ANTHROPIC_BASE_URL", nil)
	if err != nil || !strings.Contains(string(out), `"FOO": "1"`) || strings.Contains(string(out), "ANTHROPIC") {
		t.Errorf("remove: %s, %v", out, err)
	}
	// No file yet; and the env goes again when it is empty.
	out, _ = setJSONEnv(nil, "ANTHROPIC_BASE_URL", &url)
	if out, _ = setJSONEnv(out, "ANTHROPIC_BASE_URL", nil); string(out) != "{}\n" {
		t.Errorf("empty env stays: %s", out)
	}
	if _, err := setJSONEnv([]byte(`[1]`), "X", &url); err == nil {
		t.Error("a settings file that is not an object is an error")
	}
}

func TestUsageProxy(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" || r.URL.RawQuery != "beta=true" || r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "bad request "+r.URL.String(), 400)
			return
		}
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Anthropic-Ratelimit-Unified-5h-Utilization", "0.5")
		w.Header().Set("Content-Type", "text/event-stream")
		// A stream: the first event must arrive before the last is sent.
		w.Write([]byte("data: " + string(body) + "\n\n"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer upstream.Close()
	u, _ := url.Parse(upstream.URL)

	var mu sync.Mutex
	var saved []planLimits
	proxy := httptest.NewServer(newUsageProxy(u, func(l planLimits) { mu.Lock(); saved = append(saved, l); mu.Unlock() }))
	defer proxy.Close()

	req, _ := http.NewRequest("POST", proxy.URL+"/v1/messages?beta=true", strings.NewReader("hello"))
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	first, err := bufio.NewReader(resp.Body).ReadString('\n')
	if err != nil || first != "data: hello\n" || resp.StatusCode != 200 {
		t.Fatalf("streamed %q, %v, %d", first, err, resp.StatusCode)
	}
	mu.Lock()
	if len(saved) != 1 || saved[0].Windows[0].Used != 50 {
		t.Errorf("saved = %+v", saved)
	}
	mu.Unlock()

	resp2, err := http.Get(proxy.URL + usageHealthPath)
	if err != nil || resp2.StatusCode != 200 {
		t.Errorf("health: %v", err)
	}
}

func TestFormatUsage(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.Local)
	rows := []usageRow{
		{Day: "2026-11-26", Tool: toolClaude, Model: "claude-opus-5-5", Requests: 2, Tokens: tokenCount{Input: 1500}, USD: 3, Priced: true},
		{Day: "2026-11-20", Tool: toolCodex, Model: "gpt-x", Requests: 1, Tokens: tokenCount{Output: 2e6}},
		{Day: "2026-09-01", Tool: toolPi, Model: "old", Requests: 1, Tokens: tokenCount{Output: 9}, USD: 1, Priced: true},
	}
	limits := []planLimits{{Tool: toolCodex, Plan: "plus", Seen: now.Add(-time.Hour), Windows: []planWindow{
		{Name: "5h", Used: 40, ResetsAt: now.Add(-time.Minute)},
		{Name: "7d", Used: 17, ResetsAt: now.Add(2 * time.Hour)},
	}}}
	out := formatUsage(rows, limits, now, 7, false)
	t.Log("\n" + out)
	lines := strings.Split(out, "\n")
	find := func(prefix string) string {
		for _, l := range lines {
			if strings.HasPrefix(l, prefix) {
				return strings.Join(strings.Fields(l), " ")
			}
		}
		t.Errorf("no line %q", prefix)
		return ""
	}
	for prefix, want := range map[string]string{
		"Claude Code  ":   "Claude Code - - - not seen yet: agentctl usage --install",
		"Codex (plus)":    "Codex (plus) ░░░░░░░░░░ 0% reset since ██░░░░░░░░ 17% 14:00 11:00",
		"Total":           "Total 1.5k 2.0M 2.0M $3.00 $3.00 $3.00",
		"gpt-x":           "gpt-x Codex 1 - 2.0M - - no price",
		"claude-opus-5-5": "claude-opus-5-5 Claude Code 2 1.5k - - - $3.00",
		"Fri Nov 20":      "Fri Nov 20 - 2.0M 2.0M - - -",
	} {
		if got := find(prefix); got != want {
			t.Errorf("%s:\n got %q\nwant %q", prefix, got, want)
		}
	}
	if strings.Contains(out, "old ") || strings.Contains(out, "\nPi ") {
		t.Errorf("Pi has no usage in 30 days but is shown:\n%s", out)
	}
	// Numbers end in the same column as their header.
	usage := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "USAGE") })
	if end := strings.Index(lines[usage], "30 DAYS") + len("30 DAYS"); !strings.HasSuffix(lines[usage+1][:end], "1.5k") {
		t.Errorf("30 DAYS is not over its numbers:\n%s\n%s", lines[usage], lines[usage+1])
	}
}

// The day rows: 7 days by default, 30 with -o wide, days without usage left out.
func TestFormatUsageDays(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.Local)
	rows := []usageRow{
		{Day: "2026-11-26", Tool: toolClaude, Model: "m", Tokens: tokenCount{Input: 10}, USD: 1, Priced: true},
		{Day: "2026-11-20", Tool: toolClaude, Model: "m", Tokens: tokenCount{Input: 20}, USD: 2, Priced: true},
		{Day: "2026-11-10", Tool: toolClaude, Model: "m", Tokens: tokenCount{Input: 30}, USD: 3, Priced: true},
	}
	for days, want := range map[int][]string{
		7:  {"Thu Nov 26", "Fri Nov 20"},
		30: {"Thu Nov 26", "Fri Nov 20", "Tue Nov 10"},
	} {
		out := formatUsage(rows, nil, now, days, false)
		var got []string
		for l := range strings.Lines(out) {
			if f := strings.Fields(l); len(f) > 3 && slices.Contains([]string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}, f[0]) {
				got = append(got, strings.Join(f[:3], " "))
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%d days: day rows %q, want %q:\n%s", days, got, want, out)
		}
	}
}

// One tool that is not Claude Code: its columns are narrower than the group
// titles over them.
func TestFormatUsageOneTool(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.Local)
	for _, tool := range []string{toolCodex, toolPi, toolAntigravity} {
		rows := []usageRow{{Day: "2026-11-26", Tool: tool, Model: "m", Requests: 1, Tokens: tokenCount{Output: 5}, USD: 0.5, Priced: true}}
		out := formatUsage(rows, nil, now, 7, false)
		if !strings.Contains(out, "Thu Nov 26") {
			t.Errorf("%s: no day row in:\n%s", tool, out)
		}
	}
}

func TestMoney(t *testing.T) {
	for usd, want := range map[float64]string{0: "-", 0.001: "<$0.01", 8.917: "$8.92", 103: "$103.00", 1994.5: "$1,994.50", 1234567: "$1,234,567.00"} {
		if got := money(usd); got != want {
			t.Errorf("money(%v) = %q, want %q", usd, got, want)
		}
	}
}

func TestInstallUsageStaysOff(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir()) // no agents, so nothing is set up for real
	if err := writeFileSafely(usageOffPath(), nil); err != nil {
		t.Fatal(err)
	}
	if err := installUsage(true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(usageOffPath()); err != nil {
		t.Error("make install turned tracking on again after usage --uninstall")
	}
	if err := installUsage(false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(usageOffPath()); err == nil {
		t.Error("usage --install leaves tracking off")
	}
}

func TestAgyLimitsFromStatusLine(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	payload := []byte(`{
		"model": {"id": "gemini-4-neon-high"},
		"quota": {
			"gemini-5h": {"remaining_fraction": 0.979, "reset_in_seconds": 17042},
			"gemini-weekly": {"remaining_fraction": 0.986, "reset_time": "2026-12-03T07:50:32Z", "reset_in_seconds": 518821},
			"3p-5h": {"remaining_fraction": 1, "disabled": true},
			"3p-weekly": {"remaining_fraction": 0, "reset_in_seconds": 315738}
		}
	}`)
	limits, ok := agyLimitsFromStatusLine(payload, now)
	if !ok || len(limits) != 2 {
		t.Fatalf("limits = %+v, %v; want 2 pools", limits, ok)
	}
	g, tp := limits[0], limits[1]
	if g.Tool != toolAntigravity || g.Plan != "gemini" || len(g.Windows) != 2 {
		t.Fatalf("gemini = %+v", g)
	}
	if w := g.Windows[0]; w.Name != "5h" || !near(w.Used, 2.1) || !w.ResetsAt.Equal(now.Add(17042*time.Second)) {
		t.Errorf("gemini-5h = %+v", w)
	}
	wantWeekly, _ := time.Parse(time.RFC3339, "2026-12-03T07:50:32Z")
	if w := g.Windows[1]; w.Name != "7d" || !near(w.Used, 1.4) || !w.ResetsAt.Equal(wantWeekly) {
		t.Errorf("gemini-weekly = %+v", w)
	}
	if tp.Tool != toolAntigravity || tp.Plan != "3p" || len(tp.Windows) != 1 {
		t.Fatalf("3p = %+v", tp)
	}
	if w := tp.Windows[0]; w.Name != "7d" || !near(w.Used, 100) || !w.ResetsAt.Equal(now.Add(315738*time.Second)) {
		t.Errorf("3p-weekly = %+v", w)
	}

	// Disabled or empty quota produces nothing.
	if _, ok := agyLimitsFromStatusLine([]byte(`{"quota":{"3p-5h":{"remaining_fraction":1,"disabled":true}}}`), now); ok {
		t.Error("all-disabled quota should return ok=false")
	}
	if _, ok := agyLimitsFromStatusLine([]byte(`{"model":{"id":"x"}}`), now); ok {
		t.Error("missing quota should return ok=false")
	}
	if _, ok := agyLimitsFromStatusLine([]byte(`not json`), now); ok {
		t.Error("bad json should return ok=false")
	}
}

func TestRunAgyStatusLineAndCollect(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

	p1 := `{"quota":{"gemini-5h":{"remaining_fraction":0.8,"reset_in_seconds":3600}}}`
	if err := runAgyStatusLine(strings.NewReader(p1), now); err != nil {
		t.Fatal(err)
	}
	got, err := loadAgyLimits()
	if err != nil || len(got) != 1 || !near(got[0].Windows[0].Used, 20) || !got[0].Seen.Equal(now) {
		t.Fatalf("after first run: %+v, %v", got, err)
	}

	// 5 seconds later with the same fraction and countdown ticked down: no rewrite.
	p2 := `{"quota":{"gemini-5h":{"remaining_fraction":0.8,"reset_in_seconds":3595}}}`
	if err := runAgyStatusLine(strings.NewReader(p2), now.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	got, _ = loadAgyLimits()
	if !got[0].Seen.Equal(now) {
		t.Errorf("steady quota within 1m rewrote Seen to %v, want %v", got[0].Seen, now)
	}

	// Quota changed: updates at once.
	p3 := `{"quota":{"gemini-5h":{"remaining_fraction":0.75,"reset_in_seconds":3590}}}`
	if err := runAgyStatusLine(strings.NewReader(p3), now.Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	got, _ = loadAgyLimits()
	if !near(got[0].Windows[0].Used, 25) || !got[0].Seen.Equal(now.Add(10*time.Second)) {
		t.Errorf("changed quota = %+v", got)
	}

	// After 1 minute with unchanged quota: Seen refreshes.
	p4 := `{"quota":{"gemini-5h":{"remaining_fraction":0.75,"reset_in_seconds":3520}}}`
	if err := runAgyStatusLine(strings.NewReader(p4), now.Add(80*time.Second)); err != nil {
		t.Fatal(err)
	}
	got, _ = loadAgyLimits()
	if !got[0].Seen.Equal(now.Add(80 * time.Second)) {
		t.Errorf("after 1m: Seen = %v, want %v", got[0].Seen, now.Add(80*time.Second))
	}

	// Bad stdin never fails or clobbers saved limits.
	if err := runAgyStatusLine(strings.NewReader("oops"), now.Add(2*time.Minute)); err != nil {
		t.Errorf("bad stdin returned error: %v", err)
	}
	got, err = loadAgyLimits()
	if err != nil || len(got) != 1 || !near(got[0].Windows[0].Used, 25) {
		t.Errorf("bad stdin clobbered limits: %+v, %v", got, err)
	}

	// collectUsage includes Antigravity limits.
	_, limits := collectUsage(nil, filepath.Join(dir, "cache.json"))
	if len(limits) != 1 || limits[0].Tool != toolAntigravity || limits[0].Plan != "gemini" {
		t.Errorf("collectUsage limits = %+v", limits)
	}
}

func TestInstallAndUninstallAgyTracking(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	settings := agySettingsPath()
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte("{\n  \"trustedWorkspaces\": [\"~/dev\"]\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	how, err := installAgyTracking()
	if err != nil || !strings.Contains(how, "statusLine") || !strings.Contains(how, "new sessions") {
		t.Fatalf("installAgyTracking = %q, %v", how, err)
	}
	info, err := readAgyStatusLine()
	if err != nil || !info.ours || !info.enabled || !info.stackWithDefault || info.typ != "command" {
		t.Fatalf("readAgyStatusLine = %+v, %v", info, err)
	}
	if bin := agyStatusLineBinary(info.command); bin == "" {
		t.Errorf("agyStatusLineBinary(%q) = empty", info.command)
	}
	// Existing keys remain in place.
	data, _ := os.ReadFile(settings)
	if !strings.Contains(string(data), `"trustedWorkspaces"`) {
		t.Errorf("settings lost trustedWorkspaces:\n%s", data)
	}

	// Second install is idempotent.
	how, err = installAgyTracking()
	if err != nil || strings.Contains(how, "new sessions") {
		t.Errorf("second installAgyTracking = %q, %v", how, err)
	}

	// Uninstall removes statusLine and keeps trustedWorkspaces.
	if err := uninstallAgyTracking(); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(settings)
	if strings.Contains(string(data), `"statusLine"`) || !strings.Contains(string(data), `"trustedWorkspaces"`) {
		t.Errorf("after uninstall:\n%s", data)
	}

	// An existing user statusLine (with or without a command) is left alone by both install and uninstall.
	for _, custom := range []string{
		"{\n  \"statusLine\": {\n    \"type\": \"command\",\n    \"command\": \"~/.gemini/antigravity-cli/my-statusline.sh\",\n    \"enabled\": false\n  }\n}\n",
		"{\n  \"statusLine\": {\n    \"enabled\": false\n  }\n}\n",
	} {
		if err := os.WriteFile(settings, []byte(custom), 0o600); err != nil {
			t.Fatal(err)
		}
		how, err = installAgyTracking()
		if err != nil || !strings.Contains(how, "already sets statusLine") {
			t.Errorf("with custom statusLine: install = %q, %v", how, err)
		}
		if err := uninstallAgyTracking(); err != nil {
			t.Fatal(err)
		}
		data, _ = os.ReadFile(settings)
		if string(data) != custom {
			t.Errorf("custom statusLine was modified:\n%s", data)
		}
	}

	// Creates settings.json with 0600 when absent.
	home2 := t.TempDir()
	t.Setenv("HOME", home2)
	if _, err := installAgyTracking(); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(agySettingsPath())
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("new settings.json mode = %v, %v; want 0600", fi, err)
	}
}

func TestFormatUsageAntigravityLimits(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.Local)
	rows := []usageRow{
		{Day: "2026-11-26", Tool: toolAntigravity, Model: "gemini-4-neon-high", Requests: 1, Tokens: tokenCount{Input: 1000}, USD: 0.01, Priced: true},
	}

	// With Antigravity usage but no limits yet, the top table hints how to enable them.
	out := formatUsage(rows, nil, now, 7, false)
	if !strings.Contains(out, "Antigravity") || strings.Count(out, "not seen yet: agentctl usage --install") != 2 {
		t.Errorf("expected Antigravity hint row:\n%s", out)
	}

	// With Antigravity limits present, each pool renders in the top table.
	limits := []planLimits{
		{Tool: toolAntigravity, Plan: "gemini", Seen: now.Add(-10 * time.Minute), Windows: []planWindow{
			{Name: "5h", Used: 20, ResetsAt: now.Add(2 * time.Hour)},
			{Name: "7d", Used: 5, ResetsAt: now.Add(48 * time.Hour)},
		}},
		{Tool: toolAntigravity, Plan: "3p", Seen: now.Add(-10 * time.Minute), Windows: []planWindow{
			{Name: "7d", Used: 100, ResetsAt: now.Add(24 * time.Hour)},
		}},
	}
	out = formatUsage(rows, limits, now, 7, false)
	t.Log("\n" + out)
	for _, want := range []string{"Antigravity (gemini)", "Antigravity (3p)", "██░░░░░░░░  20%", "██████████ 100%"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Count(out, "not seen yet: agentctl usage --install") != 1 {
		t.Errorf("only Claude Code should still be missing:\n%s", out)
	}
}
