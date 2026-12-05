package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// The fix-renovate-pr skill is what a fix agent follows. The watch keeps it
// installed and up to date with this build, as agentctl does its own.

//go:embed SKILL.md
var skillText string

const skillName = "fix-renovate-pr"

// skillDirs are where the harnesses look for user skills, for those that are
// set up: Claude Code always, the others when their folder is there.
func skillDirs() []string {
	home, _ := os.UserHomeDir()
	dirs := []string{filepath.Join(home, ".claude", "skills")}
	for _, h := range []struct{ setup, skills string }{
		{".codex", ".codex/skills"},
		{".pi/agent", ".pi/agent/skills"},
		{".gemini", ".gemini/config/skills"},
	} {
		if info, err := os.Stat(filepath.Join(home, h.setup)); err == nil && info.IsDir() {
			dirs = append(dirs, filepath.Join(home, h.skills))
		}
	}
	return dirs
}

// installSkill writes the skill where it is old or missing.
func installSkill() error {
	for _, dir := range skillDirs() {
		d := filepath.Join(dir, skillName)
		// renovate-fix linked this folder into its own repo. Writing through
		// the link would change that repo, and it goes away when the repo is
		// archived.
		if info, err := os.Lstat(d); err == nil && info.Mode()&os.ModeSymlink != 0 {
			if err := os.Remove(d); err != nil {
				return err
			}
		}
		path := filepath.Join(d, "SKILL.md")
		if data, err := os.ReadFile(path); err == nil && string(data) == skillText {
			continue
		}
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(skillText), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func skillInstalled() bool {
	home, _ := os.UserHomeDir()
	data, err := os.ReadFile(filepath.Join(home, ".claude", "skills", skillName, "SKILL.md"))
	return err == nil && string(data) == skillText
}

// oldJob is the launchd job of renovate-fix, the script this plugin
// replaces, when it is still there.
func oldJob() string {
	home, _ := os.UserHomeDir()
	p := filepath.Join(home, "Library", "LaunchAgents", "renovate-fix.plist")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return ""
}

const oldJobFix = `launchctl bootout gui/$(id -u)/renovate-fix; rm ~/Library/LaunchAgents/renovate-fix.plist ~/.local/bin/renovate-fix`

type doctorLine struct {
	OK   bool   `json:"ok"`
	Text string `json:"text"`
	Fix  string `json:"fix,omitempty"`
}

// doctor prints one line per check.
func doctor(ctx context.Context, w *world, cfg config, out io.Writer) error {
	enc := json.NewEncoder(out)
	say := func(ok bool, text, fix string) error { return enc.Encode(doctorLine{OK: ok, Text: text, Fix: fix}) }

	if p := oldJob(); p != "" {
		if err := say(false, "renovate-fix still runs ("+p+"), so the plugin waits", oldJobFix); err != nil {
			return err
		}
	}
	if len(cfg.Repos) == 0 {
		if err := say(false, "no repos, so it runs on none", `set repos = ["myapp"] in [plugins.renovate]`); err != nil {
			return err
		}
	} else if repos, err := w.repoPaths(ctx); err != nil {
		if err := say(false, "could not list the repos: "+err.Error(), ""); err != nil {
			return err
		}
	} else {
		var missing []string
		for _, name := range cfg.Repos {
			rp, ok := repos[name]
			if !ok || rp.Path == "" {
				missing = append(missing, name)
				continue
			}
			var off []string
			if !rp.allows("pr") {
				off = append(off, "fix agents (need pr)")
			}
			if cfg.ReleaseNotes && !rp.allows("draft") {
				off = append(off, "release_notes (needs draft)")
			}
			if cfg.Approve && !rp.allows("automerge") {
				off = append(off, "approve (needs automerge)")
			}
			if len(off) > 0 {
				if err := say(false, fmt.Sprintf("%s: autonomy = %s, so it does no %s", name, rp.Autonomy, strings.Join(off, " or ")),
					"raise autonomy in [repos."+name+"] of config.toml, or leave it: the rest still runs"); err != nil {
					return err
				}
			}
		}
		if len(missing) > 0 {
			if err := say(false, "no repo called "+strings.Join(missing, ", "), "use names from agentctl repos"); err != nil {
				return err
			}
		} else if err := say(true, "repos: "+strings.Join(cfg.Repos, ", "), ""); err != nil {
			return err
		}
	}
	if _, err := w.run(ctx, "", "", "gh", "auth", "status"); err != nil {
		if err := say(false, "gh is not logged in", "gh auth login"); err != nil {
			return err
		}
	}
	if cfg.ReleaseNotes {
		if _, err := exec.LookPath("claude"); err != nil {
			if err := say(false, "release_notes needs claude on the PATH", "install Claude Code, or set release_notes = false"); err != nil {
				return err
			}
		}
	}
	if !skillInstalled() {
		return say(false, fmt.Sprintf("the %s skill is missing or old", skillName), "agentctl plugin renovate setup")
	}
	return nil
}
