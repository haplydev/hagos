package config

import (
	"fmt"
	"slices"
	"strings"
)

// The plan_gate levels, from least to most. Work the gate is on for
// writes its plan to .agentctl/plan.md first and waits for a go-ahead
// (docs/knowledge-plan.md).
const (
	PlanGateOff        = "off"        // no work writes a plan first
	PlanGateUnattended = "unattended" // work a loop or plugin started
	PlanGateAll        = "all"        // your own work too
)

// PlanGateLevels are the levels, from least to most.
var PlanGateLevels = []string{PlanGateOff, PlanGateUnattended, PlanGateAll}

var planGateText = map[string]string{
	PlanGateOff:        "no work writes a plan first",
	PlanGateUnattended: "work a loop or plugin started writes a plan first and waits for a go-ahead",
	PlanGateAll:        "all work, also yours, writes a plan first and waits for a go-ahead",
}

// PlanGateLevel is the repo's level: plan_gate, or off when unset.
func (c Config) PlanGateLevel() string { return FirstNonEmpty(c.PlanGate, PlanGateOff) }

// PlanGateOn tells whether work writes a plan first: all work under all,
// only work a loop or plugin started under unattended.
func (c Config) PlanGateOn(unattended bool) bool {
	switch c.PlanGateLevel() {
	case PlanGateAll:
		return true
	case PlanGateUnattended:
		return unattended
	}
	return false
}

// PlanGateLine is the level, what it does and where it was set, on one
// line.
func (c Config) PlanGateLine() string {
	from := FirstNonEmpty(c.PlanGateFrom, "the default")
	parts := append([]string{fmt.Sprintf("%s (from %s): %s", c.PlanGateLevel(), from, planGateText[c.PlanGateLevel()])}, c.PlanGateLower...)
	return strings.Join(parts, "; ")
}

// setPlanGate applies plan_gate from the layer being applied. The repo's
// own .agentctl.toml and a worktree's options (-c) can only make it
// stricter: the repo and the agent can write those, and must not take the
// gate off their own work.
func (c *Config) setPlanGate(level string) error {
	if !slices.Contains(PlanGateLevels, level) {
		return fmt.Errorf("plan_gate: %q is not %s", level, strings.Join(PlanGateLevels, ", "))
	}
	from := map[string]string{"hub": HubConfigFile, "own": "config.toml", "local": ".agentctl.toml", "worktree": "-c"}[c.layer]
	if c.table != "" {
		from += " [" + c.table + "]"
	}
	rank := func(l string) int { return slices.Index(PlanGateLevels, FirstNonEmpty(l, PlanGateOff)) }
	if (c.layer == "local" || c.layer == "worktree") && rank(level) < rank(c.PlanGate) {
		c.PlanGateLower = append(c.PlanGateLower, fmt.Sprintf("%s asks for %s, but can only make it stricter (set it in config.toml)", from, level))
		return nil
	}
	c.PlanGate, c.PlanGateFrom = level, from
	return nil
}
