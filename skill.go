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

// skillPaths are where Claude Code, Codex, Pi and Antigravity look for user
// skills (same SKILL.md format). The others only when they are set up.
func skillPaths() []string {
	home, _ := os.UserHomeDir()
	paths := []string{filepath.Join(home, ".claude", "skills", "agentctl", "SKILL.md")}
	if info, err := os.Stat(filepath.Join(home, ".codex")); err == nil && info.IsDir() {
		paths = append(paths, filepath.Join(home, ".codex", "skills", "agentctl", "SKILL.md"))
	}
	if info, err := os.Stat(filepath.Join(home, ".pi", "agent")); err == nil && info.IsDir() {
		paths = append(paths, filepath.Join(home, ".pi", "agent", "skills", "agentctl", "SKILL.md"))
	}
	// Antigravity (agy) keeps its config in ~/.gemini (made on its first run).
	if info, err := os.Stat(filepath.Join(home, ".gemini")); err == nil && info.IsDir() {
		paths = append(paths, filepath.Join(home, ".gemini", "config", "skills", "agentctl", "SKILL.md"))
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
