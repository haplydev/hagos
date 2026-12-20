package phone

import (
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/haplydev/hagos/internal/usage"
)

// UsageReply is GET /api/usage: how much of each subscription's limits
// is used, as hagos usage shows it at the top.
type UsageReply struct {
	Plans []UsagePlan `json:"plans"`
	// Hint says what to do when Claude Code's limits are not seen yet, as
	// hagos usage does. "": nothing to do.
	Hint string `json:"hint,omitempty"`
}

// UsagePlan is one subscription's limits, as last seen.
type UsagePlan struct {
	Tool    string        `json:"tool"`             // claude-code, codex, antigravity
	Title   string        `json:"title"`            // Claude Code, Codex (plus)
	Status  string        `json:"status,omitempty"` // for people: near the limit, limit reached
	Limited bool          `json:"limited"`          // the limit is reached
	Seen    time.Time     `json:"seen"`
	Windows []UsageWindow `json:"windows"` // shortest first
}

// UsageWindow is one limit of a plan, like 5 hours or a week.
type UsageWindow struct {
	Name     string    `json:"name"`  // 5h, 7d
	Title    string    `json:"title"` // 5 hours, week
	Used     float64   `json:"used"`  // percent; can be over 100
	ResetsAt time.Time `json:"resetsAt,omitzero"`
}

// usageTTL is how long the limits are kept: reading them looks at every
// session log on the machine (most from a cache), which takes about a
// second, and the Mac app asks while its panel is open, the phone app
// while it is in front.
const usageTTL = 30 * time.Second

func (rm *Server) handleUsage(w http.ResponseWriter, r *http.Request) {
	if rm.deps.Usage == nil {
		writeJSON(w, UsageReply{Plans: []UsagePlan{}})
		return
	}
	writeJSON(w, rm.usage.get(usageTTL, func() UsageReply { return usageReply(rm.deps.Usage()) }))
}

func usageReply(limits []usage.PlanLimits) UsageReply {
	out := UsageReply{Plans: []UsagePlan{}}
	for _, l := range limits {
		p := UsagePlan{
			Tool:    l.Tool,
			Title:   l.Title(),
			Status:  usage.StatusText(l.Status),
			Limited: l.Status == "rejected",
			Seen:    l.Seen,
			Windows: []UsageWindow{},
		}
		ws := slices.Clone(l.Windows)
		usage.SortWindows(ws)
		for _, w := range ws {
			used := w.Used
			if math.IsNaN(used) || math.IsInf(used, 0) { // JSON has no such numbers: the whole reply would fail
				used = 0
			}
			p.Windows = append(p.Windows, UsageWindow{Name: w.Name, Title: usage.WindowTitle(w.Name), Used: used, ResetsAt: w.ResetsAt})
		}
		out.Plans = append(out.Plans, p)
	}
	if !slices.ContainsFunc(limits, func(l usage.PlanLimits) bool { return l.Tool == usage.ToolClaude }) {
		out.Hint = "Claude Code's limits are not seen yet: hagos usage --install"
	}
	return out
}
