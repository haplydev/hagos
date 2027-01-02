package usage

import (
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/grok"
)

func TestGrokUsage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GROK_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	work := "/dev/a + b"
	dir := filepath.Join(grok.Sessions(nil), "%2Fdev%2Fa%20%2B%20b")

	// A fork inherits turn 1 but rewrites sessionId. Each model's usage
	// is already in the turn and session totals.
	const first = `{"turnNumber":1,"endedAt":"2026-12-01T12:00:00.123Z","inputTokens":100,"outputTokens":25,"modelCalls":4,"costUsdTicks":1500000000,"modelUsage":{
		"grok-5-beta":{"inputTokens":90,"cachedReadTokens":30,"cacheCreationTokens":10,"outputTokens":20,"reasoningTokens":5,"modelCalls":3,"costUsdTicks":1000000000},
		"other":{"inputTokens":10,"outputTokens":5,"modelCalls":1,"costUsdTicks":500000000}}}`
	const next = `{"turnNumber":2,"endedAt":"2026-12-02T12:00:00Z","primaryModelId":"grok-5-beta","inputTokens":30,"outputTokens":15,"modelCalls":2,"costUsdTicks":2000000000}`
	writeLog(t, dir, "parent/usage.json", `{"sessionId":"parent","session":{"inputTokens":100,"costUsdTicks":1500000000},"turns":[`+first+`]}`)
	writeLog(t, dir, "fork/usage.json", `{"sessionId":"fork","turns":[`+first+","+next+`]}`)
	writeLog(t, dir, "fork/updates.jsonl", `{"timestamp":123}`)
	writeLog(t, dir, "broken/usage.json", `{"turns":[`)

	for range 2 {
		rows, _ := Collect(DefaultSources(), CachePath())
		if len(rows) != 3 || rows[0].Tool != "grok-build" || rows[0].Model != "grok-5-beta" || rows[0].Requests != 3 ||
			rows[0].Tokens != (TokenCount{Input: 50, CacheRead: 30, CacheWrite: 10, Output: 20}) || !rows[0].Priced || !near(rows[0].USD, .10) ||
			rows[1].Model != "other" || !near(rows[1].USD, .05) || rows[2].Requests != 2 || !near(rows[2].USD, .20) || rows[0].Day == rows[2].Day {
			t.Fatalf("usage: %+v", rows)
		}
		day, _ := time.ParseInLocation(time.DateOnly, rows[2].Day, time.Local)
		if out := Format(rows, nil, day, 7, false); !strings.Contains(out, "Grok Build") || !strings.Contains(out, "$0.35") {
			t.Errorf("usage report:\n%s", out)
		}

		cache := LoadCostCache()
		if cost, ok := cache.WorktreeCost(work); !ok || !near(cost, .35) {
			t.Errorf("worktree cost: %v, %v", cost, ok)
		}
		if cost, ok := cache.WorktreeCost(work + "2"); ok || cost != 0 {
			t.Errorf("unrelated worktree: %v, %v", cost, ok)
		}
		cache.Save()
	}
}

func TestGrokSubagentUsage(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GROK_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	work := "/dev/shop"
	dir := filepath.Join(grok.Sessions(nil), url.PathEscape(work))

	// The parent already includes the child's call. A hidden parent
	// still counts towards usage even though Chat would skip it.
	writeLog(t, dir, "parent/summary.json", `{"session_kind":"headless","hidden":true}`)
	writeLog(t, dir, "parent/usage.json", `{"turns":[{"turnNumber":1,"endedAt":"2026-12-01T12:01:00Z","primaryModelId":"grok-5-beta","inputTokens":100,"modelCalls":2,"costUsdTicks":1000000000}]}`)
	child := writeLog(t, dir, "child/usage.json", `{"turns":[{"turnNumber":1,"endedAt":"2026-12-01T12:00:00Z","primaryModelId":"grok-5-beta","inputTokens":25,"modelCalls":1,"costUsdTicks":200000000}]}`)

	// Prime both caches before the summary identifies the subagent.
	Collect(DefaultSources(), CachePath())
	cache := LoadCostCache()
	cache.WorktreeCost(work)
	cache.Save()
	writeLog(t, dir, "child/summary.json", `{"session_kind":"subagent_fork","hidden":false}`)

	if got := GrokUsage(child); len(got.Replies) != 0 {
		t.Errorf("subagent counted separately: %+v", got)
	}
	for range 2 {
		rows, _ := Collect(DefaultSources(), CachePath())
		if len(rows) != 1 || rows[0].Requests != 2 || rows[0].Tokens.Input != 100 || !near(rows[0].USD, .10) {
			t.Errorf("usage: %+v", rows)
		}
		cache = LoadCostCache()
		if cost, ok := cache.WorktreeCost(work); !ok || !near(cost, .10) {
			t.Errorf("worktree cost: %v, %v", cost, ok)
		}
		cache.Save()
	}

	if checks := CheckLogs(DefaultSources(), 5); len(checks) != 1 || checks[0].Logs != 1 || len(checks[0].Parsed) != 1 {
		t.Errorf("doctor should only check the parent: %+v", checks)
	}
}

func TestGrokMissingPrices(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GROK_HOME", "")
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	work := "/dev/other"
	dir := filepath.Join(grok.Sessions(nil), url.PathEscape(work))
	path := writeLog(t, dir, "one/usage.json", `{"updatedAt":"2026-10-01T10:00:00Z","session":{"primaryModelId":"grok-5-beta","inputTokens":42,"modelCalls":2}}`)

	u := GrokUsage(path)
	if len(u.Replies) != 1 || u.Replies[0].Priced || u.Replies[0].Tokens.Input != 42 {
		t.Fatalf("missing price: %+v", u)
	}
	if cost, ok := LoadCostCache().WorktreeCost(work); ok || cost != 0 {
		t.Errorf("missing price reported as a known cost %v", cost)
	}

	path = writeLog(t, dir, "two/usage.json", `{"turns":[{"endedAt":"bad","inputTokens":12},{"endedAt":"2026-10-01T12:00:00Z","inputTokens":10,"costUsdTicks":100000000,"costIsPartial":true}]}`)
	u = GrokUsage(path)
	if len(u.Replies) != 1 || u.Replies[0].Priced || !near(u.Replies[0].USD, .01) {
		t.Errorf("partial price: %+v", u)
	}
}
