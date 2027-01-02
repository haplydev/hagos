package usage

import (
	"bufio"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "hagos-usage-test-*")
	if err != nil {
		panic(err)
	}
	os.Setenv("XDG_STATE_HOME", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func writeLog(t testing.TB, dir, name string, lines ...string) string {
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
	fu := ClaudeUsage(path)
	if len(fu.Replies) != 2 {
		t.Fatalf("replies = %+v, want msg_1 and msg_3", fu.Replies)
	}
	r := fu.Replies[0]
	want := TokenCount{Input: 10, Output: 100, CacheRead: 1000, CacheWrite: 200}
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
	fu := CodexUsage(path)
	if len(fu.Replies) != 1 {
		t.Fatalf("replies = %+v, want one", fu.Replies)
	}
	r := fu.Replies[0]
	if want := (TokenCount{Input: 200, Output: 50, CacheRead: 800}); r.Tokens != want || r.Model != "gpt-6.1-sol" || r.ID != "resp_1" {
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
	var sum TokenCount
	fu = CodexUsage(old)
	for _, r := range fu.Replies {
		sum.add(r.Tokens)
	}
	if want := (TokenCount{Input: 150, Output: 30, CacheRead: 100}); len(fu.Replies) != 2 || sum != want {
		t.Errorf("old log: %+v, sum %+v, want 2 replies and %+v", fu.Replies, sum, want)
	}
}

func TestPiUsage(t *testing.T) {
	path := writeLog(t, t.TempDir(), "p.jsonl",
		`{"type":"message","timestamp":"2026-09-04T17:07:46.866Z","message":{"role":"user","content":"hi"}}`,
		`{"type":"message","timestamp":"2026-09-04T17:07:47Z","message":{"role":"assistant","provider":"openai-codex","model":"gpt-5.5","responseId":"resp_9","usage":{"input":1624,"output":73,"cacheRead":0,"cacheWrite":0,"cost":{"total":0.01031}}}}`,
	)
	fu := PiUsage(path)
	if len(fu.Replies) != 1 || fu.Replies[0].Tokens.Total() != 1697 || fu.Replies[0].USD != 0.01031 || fu.Replies[0].ID != "resp_9" {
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
	fu := AgyUsage(compact)
	if len(fu.Replies) != 2 {
		t.Fatalf("replies = %+v, want 2", fu.Replies)
	}
	r := fu.Replies[0]
	want := TokenCount{Input: 1000, Output: 200, CacheRead: 5000}
	wantUSD := (1000*3 + 200*15 + 5000*0.15) / 1e6
	if r.ID != "conv-1:1" || r.Tool != ToolAntigravity || r.Tokens != want || !near(r.USD, wantUSD) || !r.Priced {
		t.Errorf("reply[0] = %+v, want tokens %+v and $%v", r, want, wantUSD)
	}
	if fu.Replies[1].Priced {
		t.Errorf("unknown model should not be priced: %+v", fu.Replies[1])
	}

	sources := []Source{{Dir: brain, Parse: AgyUsage, Match: func(p string) bool { return filepath.Base(p) == "transcript.jsonl" }}}
	rows, _ := Collect(sources, filepath.Join(t.TempDir(), "cache.json"))
	if len(rows) != 2 || rows[0].Requests != 1 || rows[1].Requests != 1 {
		t.Errorf("Collect double-counted transcript_full.jsonl: %+v", rows)
	}
}

func TestEachLog(t *testing.T) {
	dir := t.TempDir()
	claude := filepath.Join(dir, "projects")
	brain := filepath.Join(dir, "brain")
	want := []string{writeLog(t, claude, "top.jsonl", "top")}
	for _, project := range []string{"a", "b", "c", "d", "e", "f"} {
		want = append(want, writeLog(t, claude, project+"/session/subagents/one.jsonl", project))
		writeLog(t, claude, project+"/notes.txt", project)
	}
	want = append(want, writeLog(t, brain, "conv/.system_generated/logs/transcript.jsonl", "step"))
	writeLog(t, brain, "conv/.system_generated/logs/transcript_full.jsonl", "step")
	if err := os.Symlink(claude, filepath.Join(claude, "link")); err != nil {
		t.Fatal(err)
	}

	sources := []Source{
		{Dir: claude},
		{Dir: filepath.Join(dir, "missing")},
		{Dir: brain, Match: func(path string) bool { return filepath.Base(path) == "transcript.jsonl" }},
	}
	var got []string
	eachLog(sources, func(src Source, path string, info os.FileInfo) {
		if !strings.HasPrefix(path, src.Dir+"/") || info.Name() != filepath.Base(path) || info.Size() == 0 {
			t.Errorf("wrong source or file info for %s: %s, %v", path, src.Dir, info)
		}
		got = append(got, path)
	})

	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("logs = %q, want %q", got, want)
	}
}

// Antigravity can have thousands of directories for a few hundred logs.
func BenchmarkEachLog(b *testing.B) {
	brain := b.TempDir()
	for i := range 200 {
		dir := filepath.Join(brain, strconv.Itoa(i), ".system_generated")
		for j := range 48 {
			if err := os.MkdirAll(filepath.Join(dir, strconv.Itoa(j)), 0o755); err != nil {
				b.Fatal(err)
			}
		}
		writeLog(b, dir, "logs/transcript.jsonl", "{}")
	}
	sources := []Source{{Dir: brain, Match: func(path string) bool { return filepath.Base(path) == "transcript.jsonl" }}}

	for b.Loop() {
		n := 0
		eachLog(sources, func(Source, string, os.FileInfo) { n++ })
		if n != 200 {
			b.Fatalf("found %d logs, want 200", n)
		}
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
	// A resumed session copies msg_2. Give its copy a different count
	// to check that the first path wins whichever folder is read first.
	duplicate := strings.Replace(line("msg_2"), `"output_tokens":1`, `"output_tokens":9`, 1)
	writeLog(t, claude, "b/two.jsonl", duplicate, line("msg_3"))
	cachePath := filepath.Join(dir, "cache.json")
	var parsed atomic.Int32
	sources := []Source{{Dir: claude, Parse: func(p string) FileUsage { parsed.Add(1); return ClaudeUsage(p) }}}

	for range 2 {
		rows, _ := Collect(sources, cachePath)
		if len(rows) != 1 || rows[0].Requests != 3 || rows[0].Tokens.Total() != 6 {
			t.Fatalf("rows = %+v, want 3 replies", rows)
		}
	}
	if n := parsed.Load(); n != 2 {
		t.Errorf("parsed %d files, want 2: the second run reads the cache", n)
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
	l, ok := LimitsFromHeaders(h, time.Unix(1795690000, 0))
	if !ok || l.Status != "allowed_warning" || len(l.Windows) != 2 {
		t.Fatalf("limits = %+v, %v", l, ok)
	}
	w5, w7 := l.Windows[0], l.Windows[1]
	if w5.Name != "5h" || !near(w5.Used, 33) || w5.ResetsAt.Unix() != 1795693200 || w5.Status != "allowed" || w7.Name != "7d" || !near(w7.Used, 86) {
		t.Errorf("windows = %+v", l.Windows)
	}
	if _, ok := LimitsFromHeaders(http.Header{"Anthropic-Ratelimit-Requests-Limit": {"50"}}, time.Now()); ok {
		t.Error("API key rate limits are not plan limits")
	}
}

func TestSetJSONEnv(t *testing.T) {
	in := []byte(`{
  "model": "opus",
  "env": {"FOO": "1"},
  "hooks": {"Stop": []}
}`)
	u := "http://127.0.0.1:8401"
	out, err := setJSONEnv(in, "ANTHROPIC_BASE_URL", &u)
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
	out, _ = setJSONEnv(nil, "ANTHROPIC_BASE_URL", &u)
	if out, _ = setJSONEnv(out, "ANTHROPIC_BASE_URL", nil); string(out) != "{}\n" {
		t.Errorf("empty env stays: %s", out)
	}
	if _, err := setJSONEnv([]byte(`[1]`), "X", &u); err == nil {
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
	var saved []PlanLimits
	proxy := httptest.NewServer(NewProxy(u, func(l PlanLimits) { mu.Lock(); saved = append(saved, l); mu.Unlock() }))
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

	resp2, err := http.Get(proxy.URL + HealthPath)
	if err != nil || resp2.StatusCode != 200 {
		t.Errorf("health: %v", err)
	}
}

func TestFormatUsage(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.Local)
	rows := []Row{
		{Day: "2026-11-26", Tool: ToolClaude, Model: "claude-opus-5-5", Requests: 2, Tokens: TokenCount{Input: 1500}, USD: 3, Priced: true},
		{Day: "2026-11-20", Tool: ToolCodex, Model: "gpt-x", Requests: 1, Tokens: TokenCount{Output: 2e6}},
		{Day: "2026-09-01", Tool: ToolPi, Model: "old", Requests: 1, Tokens: TokenCount{Output: 9}, USD: 1, Priced: true},
	}
	limits := []PlanLimits{{Tool: ToolCodex, Plan: "plus", Seen: now.Add(-time.Hour), Windows: []PlanWindow{
		{Name: "5h", Used: 40, ResetsAt: now.Add(-time.Minute)},
		{Name: "7d", Used: 17, ResetsAt: now.Add(2 * time.Hour)},
	}}}
	out := Format(rows, limits, now, 7, false)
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
		"Claude Code  ":   "Claude Code - - - not seen yet: hagos usage --install",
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
	rows := []Row{
		{Day: "2026-11-26", Tool: ToolClaude, Model: "m", Tokens: TokenCount{Input: 10}, USD: 1, Priced: true},
		{Day: "2026-11-20", Tool: ToolClaude, Model: "m", Tokens: TokenCount{Input: 20}, USD: 2, Priced: true},
		{Day: "2026-11-10", Tool: ToolClaude, Model: "m", Tokens: TokenCount{Input: 30}, USD: 3, Priced: true},
	}
	for days, want := range map[int][]string{
		7:  {"Thu Nov 26", "Fri Nov 20"},
		30: {"Thu Nov 26", "Fri Nov 20", "Tue Nov 10"},
	} {
		out := Format(rows, nil, now, days, false)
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
	for _, tool := range []string{ToolCodex, ToolPi, ToolAntigravity, ToolGrok} {
		rows := []Row{{Day: "2026-11-26", Tool: tool, Model: "m", Requests: 1, Tokens: TokenCount{Output: 5}, USD: 0.5, Priced: true}}
		out := Format(rows, nil, now, 7, false)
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
	if err := config.WriteFileSafely(usageOffPath(), nil); err != nil {
		t.Fatal(err)
	}
	if err := Install(true, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(usageOffPath()); err != nil {
		t.Error("make install turned tracking on again after usage --uninstall")
	}
	if err := Install(false, nil); err != nil {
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
	limits, ok := AgyLimitsFromStatusLine(payload, now)
	if !ok || len(limits) != 2 {
		t.Fatalf("limits = %+v, %v; want 2 pools", limits, ok)
	}
	g, tp := limits[0], limits[1]
	if g.Tool != ToolAntigravity || g.Plan != "gemini" || len(g.Windows) != 2 {
		t.Fatalf("gemini = %+v", g)
	}
	if w := g.Windows[0]; w.Name != "5h" || !near(w.Used, 2.1) || !w.ResetsAt.Equal(now.Add(17042*time.Second)) {
		t.Errorf("gemini-5h = %+v", w)
	}
	wantWeekly, _ := time.Parse(time.RFC3339, "2026-12-03T07:50:32Z")
	if w := g.Windows[1]; w.Name != "7d" || !near(w.Used, 1.4) || !w.ResetsAt.Equal(wantWeekly) {
		t.Errorf("gemini-weekly = %+v", w)
	}
	if tp.Tool != ToolAntigravity || tp.Plan != "3p" || len(tp.Windows) != 1 {
		t.Fatalf("3p = %+v", tp)
	}
	if w := tp.Windows[0]; w.Name != "7d" || !near(w.Used, 100) || !w.ResetsAt.Equal(now.Add(315738*time.Second)) {
		t.Errorf("3p-weekly = %+v", w)
	}

	// Disabled or empty quota produces nothing.
	if _, ok := AgyLimitsFromStatusLine([]byte(`{"quota":{"3p-5h":{"remaining_fraction":1,"disabled":true}}}`), now); ok {
		t.Error("all-disabled quota should return ok=false")
	}
	if _, ok := AgyLimitsFromStatusLine([]byte(`{"model":{"id":"x"}}`), now); ok {
		t.Error("missing quota should return ok=false")
	}
	if _, ok := AgyLimitsFromStatusLine([]byte(`not json`), now); ok {
		t.Error("bad json should return ok=false")
	}
}

func TestRunAgyStatusLineAndCollect(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_STATE_HOME", dir)
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)

	p1 := `{"quota":{"gemini-5h":{"remaining_fraction":0.8,"reset_in_seconds":3600}}}`
	if err := RunAgyStatusLine(strings.NewReader(p1), now); err != nil {
		t.Fatal(err)
	}
	got, err := LoadAgyLimits()
	if err != nil || len(got) != 1 || !near(got[0].Windows[0].Used, 20) || !got[0].Seen.Equal(now) {
		t.Fatalf("after first run: %+v, %v", got, err)
	}

	// 5 seconds later with the same fraction and countdown ticked down: no rewrite.
	p2 := `{"quota":{"gemini-5h":{"remaining_fraction":0.8,"reset_in_seconds":3595}}}`
	if err := RunAgyStatusLine(strings.NewReader(p2), now.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	got, _ = LoadAgyLimits()
	if !got[0].Seen.Equal(now) {
		t.Errorf("steady quota within 1m rewrote Seen to %v, want %v", got[0].Seen, now)
	}

	// Quota changed: updates at once.
	p3 := `{"quota":{"gemini-5h":{"remaining_fraction":0.75,"reset_in_seconds":3590}}}`
	if err := RunAgyStatusLine(strings.NewReader(p3), now.Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	got, _ = LoadAgyLimits()
	if !near(got[0].Windows[0].Used, 25) || !got[0].Seen.Equal(now.Add(10*time.Second)) {
		t.Errorf("changed quota = %+v", got)
	}

	// After 1 minute with unchanged quota: Seen refreshes.
	p4 := `{"quota":{"gemini-5h":{"remaining_fraction":0.75,"reset_in_seconds":3520}}}`
	if err := RunAgyStatusLine(strings.NewReader(p4), now.Add(80*time.Second)); err != nil {
		t.Fatal(err)
	}
	got, _ = LoadAgyLimits()
	if !got[0].Seen.Equal(now.Add(80 * time.Second)) {
		t.Errorf("after 1m: Seen = %v, want %v", got[0].Seen, now.Add(80*time.Second))
	}

	// Bad stdin never fails or clobbers saved limits.
	if err := RunAgyStatusLine(strings.NewReader("oops"), now.Add(2*time.Minute)); err != nil {
		t.Errorf("bad stdin returned error: %v", err)
	}
	got, err = LoadAgyLimits()
	if err != nil || len(got) != 1 || !near(got[0].Windows[0].Used, 25) {
		t.Errorf("bad stdin clobbered limits: %+v, %v", got, err)
	}

	// Collect includes Antigravity limits.
	_, limits := Collect(nil, filepath.Join(dir, "cache.json"))
	if len(limits) != 1 || limits[0].Tool != ToolAntigravity || limits[0].Plan != "gemini" {
		t.Errorf("Collect limits = %+v", limits)
	}
}

func TestInstallAndUninstallAgyTracking(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	settings := AgySettingsPath()
	if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(settings, []byte("{\n  \"trustedWorkspaces\": [\"~/dev\"]\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	how, err := InstallAgyTracking()
	if err != nil || !strings.Contains(how, "statusLine") || !strings.Contains(how, "new sessions") {
		t.Fatalf("InstallAgyTracking = %q, %v", how, err)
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
	how, err = InstallAgyTracking()
	if err != nil || strings.Contains(how, "new sessions") {
		t.Errorf("second InstallAgyTracking = %q, %v", how, err)
	}

	// Uninstall removes statusLine and keeps trustedWorkspaces.
	if err := UninstallAgyTracking(); err != nil {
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
		how, err = InstallAgyTracking()
		if err != nil || !strings.Contains(how, "already sets statusLine") {
			t.Errorf("with custom statusLine: install = %q, %v", how, err)
		}
		if err := UninstallAgyTracking(); err != nil {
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
	if _, err := InstallAgyTracking(); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(AgySettingsPath())
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("new settings.json mode = %v, %v; want 0600", fi, err)
	}
}

func TestFormatUsageAntigravityLimits(t *testing.T) {
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.Local)
	rows := []Row{
		{Day: "2026-11-26", Tool: ToolAntigravity, Model: "gemini-4-neon-high", Requests: 1, Tokens: TokenCount{Input: 1000}, USD: 0.01, Priced: true},
	}

	// With Antigravity usage but no limits yet, the top table hints how to enable them.
	out := Format(rows, nil, now, 7, false)
	if !strings.Contains(out, "Antigravity") || strings.Count(out, "not seen yet: hagos usage --install") != 2 {
		t.Errorf("expected Antigravity hint row:\n%s", out)
	}

	// With Antigravity limits present, each pool renders in the top table.
	limits := []PlanLimits{
		{Tool: ToolAntigravity, Plan: "gemini", Seen: now.Add(-10 * time.Minute), Windows: []PlanWindow{
			{Name: "5h", Used: 20, ResetsAt: now.Add(2 * time.Hour)},
			{Name: "7d", Used: 5, ResetsAt: now.Add(48 * time.Hour)},
		}},
		{Tool: ToolAntigravity, Plan: "3p", Seen: now.Add(-10 * time.Minute), Windows: []PlanWindow{
			{Name: "7d", Used: 100, ResetsAt: now.Add(24 * time.Hour)},
		}},
	}
	out = Format(rows, limits, now, 7, false)
	t.Log("\n" + out)
	for _, want := range []string{"Antigravity (gemini)", "Antigravity (3p)", "██░░░░░░░░  20%", "██████████ 100%"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Count(out, "not seen yet: hagos usage --install") != 1 {
		t.Errorf("only Claude Code should still be missing:\n%s", out)
	}
}

func TestAgyCostAndTitle(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	wt := filepath.Join(home, "dev", "my repo", ".worktrees", "eng-1")
	other := filepath.Join(home, "dev", "other")
	os.MkdirAll(wt, 0o755)
	os.MkdirAll(other, 0o755)

	writeConv := func(id, ws, title string, updatedAt time.Time, compact []string) {
		logsDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", id, ".system_generated", "logs")
		if err := os.MkdirAll(logsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(logsDir, "transcript.jsonl"), []byte(strings.Join(compact, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cacheDir := filepath.Join(home, ".gemini", "antigravity-cli", "cache")
		if err := os.MkdirAll(cacheDir, 0o755); err != nil {
			t.Fatal(err)
		}
		metaPath := filepath.Join(cacheDir, "conversation_metadata.json")
		doc := map[string]any{"conversations": map[string]any{}}
		if data, err := os.ReadFile(metaPath); err == nil {
			_ = json.Unmarshal(data, &doc)
		}
		convs := doc["conversations"].(map[string]any)
		uri := (&url.URL{Scheme: "file", Path: ws}).String()
		convs[id] = map[string]any{
			"summary": map[string]any{
				"ID":            id,
				"Title":         title,
				"UpdatedAt":     updatedAt.UTC().Format(time.RFC3339Nano),
				"WorkspaceURIs": []string{uri},
			},
		}
		data, _ := json.MarshalIndent(doc, "", "  ")
		if err := os.WriteFile(metaPath, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now()
	writeConv("conv-old", wt, "Older topic", now.Add(-time.Hour), []string{
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-26T10:00:05Z","model":"gemini-4-neon-high","input_tokens":1000000,"cache_read_tokens":1000000,"output_tokens":100000,"content":"done"}`,
	})
	writeConv("conv-new", wt, "Fix checkout totals", now, []string{
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-26T11:00:05Z","model":"claude-opus-5-5-high","input_tokens":500000,"cache_read_tokens":500000,"output_tokens":100000,"content":"truncated..."}`,
	})
	writeConv("conv-other", other, "Unrelated work", now.Add(time.Minute), []string{
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-26T11:01:00Z","model":"gemini-4-neon-high","input_tokens":9000000,"output_tokens":1000000}`,
	})

	for path, want := range map[string]string{
		"/copies/antigravity/brain/conv-old/.system_generated/logs/transcript.jsonl":  wt,
		"/copies/antigravity/brain/conv-gone/.system_generated/logs/transcript.jsonl": "",
	} {
		if want != "" {
			want = config.RealPath(want)
		}
		if got := AgyWorkspace(path); got != want {
			t.Errorf("AgyWorkspace(%s) = %q, want %q", path, got, want)
		}
	}

	cc := &CostCache{Files: map[string]fileCost{}}
	usd, ok := cc.WorktreeCost(wt)
	if !ok || usd < 8.74 || usd > 8.76 {
		t.Errorf("WorktreeCost = %.4f, %v; want 8.75", usd, ok)
	}
	if got := AgyTitle(wt); got != "Fix checkout totals" {
		t.Errorf("AgyTitle = %q", got)
	}
	link := filepath.Join(home, "wt-link")
	if err := os.Symlink(wt, link); err != nil {
		t.Fatal(err)
	}
	if got := AgyTitle(link); got != "Fix checkout totals" {
		t.Errorf("AgyTitle via symlink = %q", got)
	}
}

func TestSessionCost(t *testing.T) {
	if p, _ := PriceFor("claude-opus-5-5"); p.Input != 4 {
		t.Errorf("opus 5.5 matched %v", p)
	}
	if p, _ := PriceFor("claude-opus-5-20260401"); p.Input != 5 {
		t.Errorf("opus 5 matched %v", p)
	}
	if p, _ := PriceFor("claude-sonnet-4-6"); p.Input != 3 {
		t.Errorf("sonnet 4.6 matched %v", p)
	}
	if _, ok := PriceFor("gpt-6"); ok {
		t.Error("unknown model priced")
	}

	path := filepath.Join(t.TempDir(), "s.jsonl")
	lines := []string{
		`{"type":"user","message":{"role":"user","content":"hi"}}`,
		// One message, logged twice (one line per content block): counted once.
		`{"type":"assistant","message":{"id":"m1","model":"claude-opus-5-5","usage":{"input_tokens":1000000,"output_tokens":100000,"cache_creation_input_tokens":1000000,"cache_read_input_tokens":1000000,"cache_creation":{"ephemeral_1h_input_tokens":1000000,"ephemeral_5m_input_tokens":0}}}}`,
		`{"type":"assistant","message":{"id":"m1","model":"claude-opus-5-5","usage":{"input_tokens":1000000,"output_tokens":100000,"cache_creation_input_tokens":1000000,"cache_read_input_tokens":1000000,"cache_creation":{"ephemeral_1h_input_tokens":1000000,"ephemeral_5m_input_tokens":0}}}}`,
		// Fast mode costs double; 5m cache write is 1.25x input.
		`{"type":"assistant","message":{"id":"m2","model":"claude-opus-5-5","usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":1000000,"speed":"fast"}}}`,
		`{"type":"assistant","message":{"id":"m3","model":"gpt-6","usage":{"input_tokens":5000000}}}`,
	}
	os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	// m1: 1M in $4 + 0.1M out $2 + 1M 1h write $8 + 1M read $0.20 = $14.20
	// m2: 1M 5m write $5 x2 (fast) = $10
	if got := SessionCost(path); got < 24.19 || got > 24.21 {
		t.Errorf("SessionCost = %.4f, want 24.20", got)
	}
	if got := ClaudeLogDir("/Users/x/dev/camino/.worktrees/eng-1"); !strings.HasSuffix(got, "/.claude/projects/-Users-x-dev-camino--worktrees-eng-1") {
		t.Errorf("ClaudeLogDir = %s", got)
	}
}

func TestPiCost(t *testing.T) {
	if got := PiLogDir("/Users/x/dev/github.com/acme/myapp/.worktrees/eng-1"); !strings.HasSuffix(got, "/.pi/agent/sessions/--Users-x-dev-github.com-acme-myapp-.worktrees-eng-1--") {
		t.Errorf("PiLogDir = %s", got)
	}
	path := filepath.Join(t.TempDir(), "s.jsonl")
	os.WriteFile(path, []byte(strings.Join([]string{
		`{"type":"session","id":"x"}`,
		`{"type":"message","message":{"role":"user","content":"hi"}}`,
		`{"type":"message","message":{"role":"assistant","usage":{"input":10,"cost":{"input":0.01,"total":0.25}}}}`,
		`{"type":"message","message":{"role":"assistant","usage":{"input":10,"cost":{"total":1.5}}}}`,
	}, "\n")+"\n"), 0o644)
	if got := PiSessionCost(path); got < 1.749 || got > 1.751 {
		t.Errorf("PiSessionCost = %v, want 1.75", got)
	}
}
