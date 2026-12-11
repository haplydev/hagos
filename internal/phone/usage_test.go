package phone

import (
	"encoding/json"
	"math"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/usage"
)

func getUsage(t *testing.T, rm *Server) UsageReply {
	t.Helper()
	rec := httptest.NewRecorder()
	rm.Mux().ServeHTTP(rec, httptest.NewRequest("GET", "/api/usage", nil))
	var out UsageReply
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 {
		t.Fatalf("%d %s: %v", rec.Code, rec.Body, err)
	}
	return out
}

func TestUsage(t *testing.T) {
	seen := time.Date(2026, 12, 11, 14, 39, 0, 0, time.UTC)
	reset := seen.Add(time.Hour)
	var asked atomic.Int32
	rm := New(Deps{Usage: func() []usage.PlanLimits {
		asked.Add(1)
		return []usage.PlanLimits{
			{Tool: usage.ToolClaude, Status: "allowed_warning", Seen: seen, Windows: []usage.PlanWindow{
				// Out of order, and a window with no name we know.
				{Name: "7d", Used: 29, ResetsAt: reset},
				{Name: "1d", Used: 0},
				{Name: "5h", Used: 104.5, ResetsAt: reset},
			}},
			{Tool: usage.ToolCodex, Plan: "plus", Status: "rejected", Seen: seen},
		}
	}})
	out := getUsage(t, rm)
	if len(out.Plans) != 2 || out.Hint != "" {
		t.Fatalf("usage = %+v", out)
	}
	claude := out.Plans[0]
	if claude.Title != "Claude Code" || claude.Status != "near the limit" || claude.Limited || !claude.Seen.Equal(seen) {
		t.Errorf("claude = %+v", claude)
	}
	var names, titles []string
	for _, w := range claude.Windows {
		names, titles = append(names, w.Name), append(titles, w.Title)
	}
	if got := names; len(got) != 3 || got[0] != "5h" || got[1] != "1d" || got[2] != "7d" {
		t.Errorf("windows = %v, want 5h 1d 7d", got)
	}
	if got := titles; got[0] != "5 hours" || got[1] != "1d" || got[2] != "week" {
		t.Errorf("titles = %v", got)
	}
	if w := claude.Windows[0]; w.Used != 104.5 || !w.ResetsAt.Equal(reset) {
		t.Errorf("5h = %+v", w)
	}
	codex := out.Plans[1]
	if codex.Title != "Codex (plus)" || codex.Status != "limit reached" || !codex.Limited || codex.Windows == nil {
		t.Errorf("codex = %+v", codex)
	}

	// Kept a while: polling does not read the logs again.
	getUsage(t, rm)
	if n := asked.Load(); n != 1 {
		t.Errorf("asked %d times, want 1", n)
	}
	rm.usage.mu.Lock()
	rm.usage.at = time.Now().Add(-time.Minute)
	rm.usage.mu.Unlock()
	getUsage(t, rm)
	for i := 0; i < 100 && asked.Load() < 2; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if n := asked.Load(); n != 2 {
		t.Errorf("asked %d times after it got old, want 2", n)
	}
}

func TestUsageNone(t *testing.T) {
	// No limits seen: an empty list and what to do.
	out := getUsage(t, New(Deps{Usage: func() []usage.PlanLimits { return nil }}))
	if out.Plans == nil || len(out.Plans) != 0 || out.Hint == "" {
		t.Errorf("no limits: %+v", out)
	}
	// Only Codex: the hint for Claude Code still comes, as in hagos usage.
	out = getUsage(t, New(Deps{Usage: func() []usage.PlanLimits {
		return []usage.PlanLimits{{Tool: usage.ToolCodex, Windows: []usage.PlanWindow{{Name: "5h", Used: 3}}}}
	}}))
	if len(out.Plans) != 1 || out.Hint == "" {
		t.Errorf("only codex: %+v", out)
	}
	// A number JSON cannot hold does not break the reply.
	out = getUsage(t, New(Deps{Usage: func() []usage.PlanLimits {
		return []usage.PlanLimits{{Tool: usage.ToolClaude, Windows: []usage.PlanWindow{{Name: "5h", Used: math.NaN()}, {Name: "7d", Used: math.Inf(1)}}}}
	}}))
	if len(out.Plans) != 1 || out.Plans[0].Windows[0].Used != 0 || out.Plans[0].Windows[1].Used != 0 {
		t.Errorf("NaN and Inf: %+v", out)
	}
	// No Usage at all (tests, older wiring): an empty list, not null.
	rec := httptest.NewRecorder()
	New(Deps{}).Mux().ServeHTTP(rec, httptest.NewRequest("GET", "/api/usage", nil))
	if got := rec.Body.String(); got != "{\"plans\":[]}\n" {
		t.Errorf("no Usage: %q", got)
	}
}
