package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// Antigravity (agy) asks "Do you trust the contents of this project?" for
// every folder, and a worktree does not inherit its repo's trust. When you
// already trust the repo in agy, agentctl trusts its worktrees too (and
// takes them out of the list again on destroy). It never trusts a repo you
// have not trusted yourself.

func agySettingsPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")
}

// agyTrust adds (on) or removes (off) worktree in agy's trustedWorkspaces.
// Adding only happens when primary is trusted. It keeps every other setting.
func agyTrust(primary, worktree string, on bool) {
	data, err := os.ReadFile(agySettingsPath())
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
	for _, v := range raw {
		p, _ := v.(string)
		if p == "" {
			continue
		}
		if samePath(p, worktree) {
			has = true
			if !on {
				continue
			}
		}
		if samePath(p, primary) || strings.HasPrefix(primary+"/", strings.TrimSuffix(p, "/")+"/") {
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
	out, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return
	}
	tmp := agySettingsPath() + ".agentctl-tmp"
	if os.WriteFile(tmp, append(out, '\n'), 0o600) == nil {
		_ = os.Rename(tmp, agySettingsPath())
	}
}
