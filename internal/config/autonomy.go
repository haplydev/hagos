package config

import (
	"fmt"
	"slices"
	"strings"
)

// The autonomy levels, from least to most. autonomy in the config is the
// most that unattended work (an agent, a loop, a plugin, the watch
// service) may do in a repo. Each auto_* setting and plugin setting still
// says whether a thing runs, but none of them goes past this level.
const (
	AutonomyLocal     = "local"     // work in the worktree; no push, no PR, no GitHub comments
	AutonomyDraft     = "draft"     // also push to and open draft PRs, comment and approve bots' PRs
	AutonomyPR        = "pr"        // also open ready PRs and answer PR comments
	AutonomyAutomerge = "automerge" // also let hagos merge the PR
)

// AutonomyLevels are the levels, from least to most.
var AutonomyLevels = []string{AutonomyLocal, AutonomyDraft, AutonomyPR, AutonomyAutomerge}

// autonomyText says what each level lets unattended work do.
var autonomyText = map[string]string{
	AutonomyLocal:     "works in its worktree; never pushes, opens a PR or comments on GitHub",
	AutonomyDraft:     "may push and open draft PRs, comment on and approve bots' PRs (an approval can let the bot's own automerge merge); no ready PRs, no auto-merge",
	AutonomyPR:        "may open ready PRs and answer PR comments; no auto-merge",
	AutonomyAutomerge: "may open PRs, and Hagos merges them when settled",
}

// AutonomyRank is the place of level in AutonomyLevels, or -1. Unset ("")
// is the top: without autonomy, configs work as they did before it.
func AutonomyRank(level string) int {
	if level == "" {
		return len(AutonomyLevels) - 1
	}
	return slices.Index(AutonomyLevels, level)
}

// AutonomyLevel is the repo's level: autonomy, or automerge when unset.
func (c Config) AutonomyLevel() string { return FirstNonEmpty(c.Autonomy, AutonomyAutomerge) }

// Allows tells whether unattended work may do what level allows.
func (c Config) Allows(level string) bool { return AutonomyRank(c.Autonomy) >= AutonomyRank(level) }

// AutonomyLine is the level, what it allows and where it was set, on one
// line.
func (c Config) AutonomyLine() string {
	from := FirstNonEmpty(c.AutonomyFrom, "the default")
	parts := append([]string{fmt.Sprintf("%s (from %s): unattended work %s", c.AutonomyLevel(), from, autonomyText[c.AutonomyLevel()])}, c.AutonomyRaise...)
	return strings.Join(parts, "; ")
}

// CapShip is a ship setting (true, draft or false) cut down to the level:
// draft under draft, false under local.
func (c Config) CapShip(mode string) string {
	switch {
	case mode == "true" && !c.Allows(AutonomyPR) && c.Allows(AutonomyDraft):
		return "draft"
	case (mode == "true" || mode == "draft") && !c.Allows(AutonomyDraft):
		return "false"
	}
	return mode
}

// AutoMergeOn tells whether Hagos merges a new PR: auto_merge, and the
// level allows it.
func (c Config) AutoMergeOn() bool { return c.AutoMerge && c.Allows(AutonomyAutomerge) }

// OwnMergeRule tells whether you say yourself what a PR must pass before
// Hagos merges it: merge_checks, merge_command or both. Without them the base
// branch needs required checks on GitHub, which a private repo on the free
// plan cannot have.
func (c Config) OwnMergeRule() bool { return len(c.MergeChecks) > 0 || c.MergeCommand != "" }

// PRFeedbackOn tells whether the watch service hands PR comments to the
// agent: auto_pr_feedback, and the level allows it.
func (c Config) PRFeedbackOn() bool { return c.AutoPRFeedback && c.Allows(AutonomyPR) }

// FixChecksOn requires the same autonomy as answering PR comments.
func (c Config) FixChecksOn() bool { return c.AutoFixChecks && c.Allows(AutonomyPR) }

// FixMainOn tells whether the watch service starts an agent when the checks
// of the default branch break: auto_fix_main, and the level allows its PR.
func (c Config) FixMainOn() bool { return c.AutoFixMain && c.Allows(AutonomyPR) }

// OverAutonomy lists the settings of the repo that ask for more than its
// autonomy level, and what they do instead. hagos config and doctor
// show them.
func (c Config) OverAutonomy() []string {
	var out []string
	level := c.AutonomyLevel()
	if mode := FirstNonEmpty(c.AutoShip, "false"); c.CapShip(mode) != mode {
		out = append(out, fmt.Sprintf("auto_ship = %s works as %s under autonomy = %s", mode, c.CapShip(mode), level))
	}
	if c.AutoMerge && !c.AutoMergeOn() {
		out = append(out, fmt.Sprintf("auto_merge = true is off under autonomy = %s (it needs automerge)", level))
	}
	if c.AutoPRFeedback && !c.PRFeedbackOn() {
		out = append(out, fmt.Sprintf("auto_pr_feedback = true is off under autonomy = %s (it needs pr)", level))
	}
	if c.AutoFixChecks && !c.FixChecksOn() {
		out = append(out, fmt.Sprintf("auto_fix_checks = true is off under autonomy = %s (it needs pr)", level))
	}
	if c.AutoFixMain && !c.FixMainOn() {
		out = append(out, fmt.Sprintf("auto_fix_main = true is off under autonomy = %s (it needs pr)", level))
	}
	for _, name := range SortedKeys(c.Loops) {
		l := c.Loops[name]
		if mode := l.ShipMode(); c.CapShip(mode) != mode {
			out = append(out, fmt.Sprintf("loop %s: ship = %s works as %s under autonomy = %s", name, mode, c.CapShip(mode), level))
		}
	}
	return out
}

// setAutonomy applies autonomy from the layer being applied. The repo's
// own hagos.toml and a worktree's options (-c) can only lower it: the
// repo and the agent can write those, and must not give themselves more.
func (c *Config) setAutonomy(level string) error {
	if AutonomyRank(level) < 0 || level == "" {
		return fmt.Errorf("autonomy: %q is not %s", level, strings.Join(AutonomyLevels, ", "))
	}
	from := c.from()
	if (c.layer == "local" || c.layer == "worktree") && AutonomyRank(level) > AutonomyRank(c.Autonomy) {
		c.AutonomyRaise = append(c.AutonomyRaise, fmt.Sprintf("%s asks for %s, but can only lower it (set it in config.toml)", from, level))
		return nil
	}
	c.Autonomy, c.AutonomyFrom = level, from
	return nil
}
