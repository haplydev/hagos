package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/usage"
)

// Antigravity (agy) asks "Do you trust the contents of this project?" for
// every folder, and a worktree does not inherit its repo's trust. When you
// already trust the repo in agy, agentctl trusts its worktrees too (and
// takes them out of the list again on destroy). It never trusts a repo you
// have not trusted yourself.

func agySettingsPath() string {
	return filepath.Join(usage.AgyDataDir(), "settings.json")
}

// agyTrust adds (on) or removes (off) worktree in agy's trustedWorkspaces.
// Adding only happens when primary is trusted. It keeps every other setting.
func agyTrust(primary, worktree string, on bool) {
	path := agySettingsPath()
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var settings map[string]any
	if json.Unmarshal(data, &settings) != nil {
		return
	}
	raw, _ := settings["trustedWorkspaces"].([]any)
	var list []string
	has, repoTrusted := false, false
	primaryReal := realPath(primary)
	for _, v := range raw {
		p, _ := v.(string)
		if p == "" {
			continue
		}
		expanded := config.ExpandHome(p)
		if config.SamePath(expanded, worktree) {
			has = true
			if !on {
				continue
			}
		}
		expandedReal := realPath(expanded)
		if config.SamePath(expanded, primary) || strings.HasPrefix(primaryReal+"/", strings.TrimSuffix(expandedReal, "/")+"/") {
			repoTrusted = true
		}
		list = append(list, p)
	}
	switch {
	case on && (has || !repoTrusted):
		return
	case on:
		list = append(list, worktree)
	case !has:
		return
	}
	settings["trustedWorkspaces"] = list
	_ = writeAgySettings(path, settings)
}

// agyTrustDir marks a folder as trusted in agy's settings, creating the file
// if needed. Used by `agentctl node clone` on remote machines.
func agyTrustDir(dir string) error {
	path := agySettingsPath()
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	settings := map[string]any{}
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &settings); err != nil {
			return err
		}
	}
	raw, _ := settings["trustedWorkspaces"].([]any)
	var list []string
	for _, v := range raw {
		p, _ := v.(string)
		if p == "" {
			continue
		}
		if config.SamePath(config.ExpandHome(p), dir) {
			return nil
		}
		list = append(list, p)
	}
	settings["trustedWorkspaces"] = append(list, dir)
	return writeAgySettings(path, settings)
}

func writeAgySettings(path string, settings map[string]any) error {
	out, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	// New settings files keep 0600 like agy's own; existing ones keep their mode.
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		return os.WriteFile(path, append(out, '\n'), 0o600)
	}
	return config.WriteFileSafely(path, append(out, '\n'))
}

func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}
