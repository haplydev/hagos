package main

import (
	_ "embed"
	"os"
	"path/filepath"
)

// The agentctl skill tells Claude inside agentctl worktrees what it can do
// for you (destroy itself, ship, review, dev). agentctl keeps it installed
// in ~/.claude/skills/agentctl and up to date with this build.

//go:embed skill/SKILL.md
var skillText string

// skillPaths are where the harnesses look for user skills (all take the
// same SKILL.md format), for those that are set up.
func skillPaths() []string {
	home, _ := os.UserHomeDir()
	var paths []string
	for _, h := range harnesses {
		if p := h.skillPath(home); p != "" {
			paths = append(paths, p)
		}
	}
	return paths
}

// ensureSkill installs or updates the skill for every agent. It reports
// whether anything changed.
func ensureSkill() (bool, error) {
	changed := false
	for _, path := range skillPaths() {
		if data, err := os.ReadFile(path); err == nil && string(data) == skillText {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return changed, err
		}
		if err := os.WriteFile(path, []byte(skillText), 0o644); err != nil {
			return changed, err
		}
		changed = true
	}
	return changed, nil
}
