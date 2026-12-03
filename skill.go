package main

import (
	_ "embed"
	"os"
	"path/filepath"

	"github.com/hanse/agentctl/internal/harness"
)

// The agentctl skill tells Claude inside agentctl worktrees what it can do
// for you (destroy itself, ship, review, dev). agentctl keeps it installed
// in ~/.claude/skills/agentctl and up to date with this build.

//go:embed skill/SKILL.md
var skillText string

// The agentctl extension gives harnesses that take one (pi) a /destroy
// command that runs agentctl destroy without asking the model. Claude Code
// gets its /destroy from the agentctl-destroy mod (make plugin).
//
//go:embed pi-extension/agentctl.ts
var extensionText string

// skillPaths are where the harnesses look for user skills (all take the
// same SKILL.md format), for those that are set up.
func skillPaths() []string {
	home, _ := os.UserHomeDir()
	var paths []string
	for _, h := range harness.All() {
		if p := h.SkillPath(home); p != "" {
			paths = append(paths, p)
		}
	}
	return paths
}

// extensionPaths are where the agentctl extension goes, for the harnesses
// that take it and are set up.
func extensionPaths() []string {
	home, _ := os.UserHomeDir()
	var paths []string
	for _, h := range harness.All() {
		if p := h.ExtensionPath(home); p != "" {
			paths = append(paths, p)
		}
	}
	return paths
}

// agentFile is a file agentctl keeps up to date for a harness: the skill or
// the extension.
type agentFile struct{ path, text string }

// agentFiles are the skill and extension files of the harnesses set up.
func agentFiles() []agentFile {
	var files []agentFile
	for _, p := range skillPaths() {
		files = append(files, agentFile{p, skillText})
	}
	for _, p := range extensionPaths() {
		files = append(files, agentFile{p, extensionText})
	}
	return files
}

// ensureSkill installs or updates the skill and the extension for every
// agent. It reports whether anything changed.
func ensureSkill() (bool, error) {
	changed := false
	for _, f := range agentFiles() {
		c, err := ensureFile(f.path, f.text)
		changed = changed || c
		if err != nil {
			return changed, err
		}
	}
	return changed, nil
}

// ensureFile writes text to path unless it holds it already.
func ensureFile(path, text string) (bool, error) {
	if data, err := os.ReadFile(path); err == nil && string(data) == text {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		return false, err
	}
	return true, nil
}
