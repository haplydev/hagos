package usage

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"

	"github.com/haplydev/hagos/internal/grok"
)

type grokCounts struct {
	Input      int64 `json:"inputTokens"`
	Output     int64 `json:"outputTokens"`
	Read       int64 `json:"cachedReadTokens"`
	Write      int64 `json:"cacheCreationTokens"`
	Calls      int   `json:"modelCalls"`
	Ticks      int64 `json:"costUsdTicks"`
	Partial    bool  `json:"costIsPartial"`
	Incomplete bool  `json:"usageIsIncomplete"`
}

type grokTurn struct {
	grokCounts
	Number int                   `json:"turnNumber"`
	Ended  string                `json:"endedAt"`
	Model  string                `json:"primaryModelId"`
	Models map[string]grokCounts `json:"modelUsage"`
}

// GrokUsage reads the per-turn deltas in usage.json. A session total is
// useful only when there are no turns. Within a turn prefer the per-model
// breakdown over its total, since the agent can switch models.
func GrokUsage(path string) FileUsage {
	// Grok already folds a subagent's calls into its parent's ledger.
	// The two usage files have different turn times, so IDs cannot dedupe them.
	if s, err := grok.ReadSummary(path); err == nil && s.Subagent() {
		return FileUsage{subagent: true}
	}

	var file struct {
		Updated string     `json:"updatedAt"`
		Session grokTurn   `json:"session"`
		Turns   []grokTurn `json:"turns"`
	}
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &file) != nil {
		return FileUsage{}
	}
	if len(file.Turns) == 0 {
		file.Session.Ended = file.Updated
		file.Turns = []grokTurn{file.Session}
	}

	var result FileUsage
	for _, turn := range file.Turns {
		if len(turn.Models) == 0 {
			turn.Models = map[string]grokCounts{turn.Model: turn.grokCounts}
		}
		for _, model := range slices.Sorted(maps.Keys(turn.Models)) {
			u := turn.Models[model]
			if u.Input < 0 || u.Output < 0 || u.Read < 0 || u.Write < 0 || u.Read > u.Input || u.Write > u.Input-u.Read || u.Calls < 0 {
				continue
			}
			// Input includes both cache buckets. Output includes reasoning.
			tokens := TokenCount{Input: u.Input - u.Read - u.Write, Output: u.Output, CacheRead: u.Read, CacheWrite: u.Write}
			if tokens.Total() == 0 && u.Calls == 0 && u.Ticks <= 0 {
				continue
			}
			// Forks restamp sessionId but keep the original turn number,
			// precise end time and usage. Deduplicate the inherited rows.
			id := fmt.Sprintf("%s/%d/%d/%d/%s", turn.Ended, turn.Number, u.Input, u.Output, model)
			usd := float64(max(0, u.Ticks)) / 1e10
			priced := u.Ticks > 0 && !u.Partial && !u.Incomplete
			if r, ok := newReply(id, turn.Ended, ToolGrok, model, tokens, usd, priced); ok {
				r.Requests = u.Calls
				result.Replies = append(result.Replies, r)
			}
		}
	}
	return result
}

func grokFileCost(path string) fileCost {
	turns := map[string]float64{}
	for _, r := range GrokUsage(path).Replies {
		if r.USD > 0 {
			turns[r.ID] = r.USD
		}
	}
	return fileCost{Turns: turns}
}
