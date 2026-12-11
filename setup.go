package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/usage"
)

// hagos setup puts what Hagos needs in your home folder and starts its
// services again with this build. make install runs it; after brew install
// and brew upgrade you run it, as Homebrew only puts the programs in place.

// The Claude Code mods (claude-plugin/): every session draws reviews as a
// card (hagos-review) and uploaded photos under the prompt that names them
// (hagos-photos), and in a worktree /hagos destroy runs hagos destroy
// without the model (hagos-destroy). Not the tests, and not the types
// folder, which is made on your machine for the editor.
//
//go:embed claude-plugin/.claude-plugin/marketplace.json claude-plugin/*/.claude-plugin/plugin.json
//go:embed claude-plugin/*/hooks claude-plugin/*/README.md claude-plugin/*/tsconfig.json
var claudeMods embed.FS

// claudeModNames are the mods in claudeMods, as Claude Code names them.
var claudeModNames = []string{"hagos-review", "hagos-photos", "hagos-destroy"}

func setupCmd(args []string) error {
	if len(args) > 0 {
		return errors.New("usage: hagos setup")
	}
	var failed []string
	step := func(what string, err error) {
		if err != nil {
			fmt.Printf("! %s: %v\n", what, err)
			failed = append(failed, what)
		}
	}
	if runtime.GOOS == "darwin" {
		// First: make install stopped it, and Claude Code reaches the API
		// through it.
		step("the usage proxy", restartLaunchAgent(usage.ProxyLabel, usage.ProxyPlist()))
	}
	_, err := ensureSkill()
	step("the agent skill", err)
	if runtime.GOOS == "darwin" {
		step("the Herdr scripts", setupHerdrOnMac())
	}
	step("the Claude Code mods", installClaudeMods())
	if runtime.GOOS == "darwin" {
		// The proxy for every agent CLI installed; after hagos usage
		// --uninstall it stays off.
		step("hagos usage", usage.Install(true, launchAgentAdapter{}))
		step("the watch service", startWatchAgain())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	cmd := exec.CommandContext(ctx, "herdr", "machine", "list", "--json")
	cmd.WaitDelay = time.Second // a child that holds stdout open does not keep us waiting
	out, _ := cmd.Output()
	cancel()
	if strings.Contains(string(out), `"id"`) {
		fmt.Println("Your other machines may still run the old Hagos: hagos machine sync --all")
	}
	if len(failed) > 0 {
		return fmt.Errorf("hagos setup did not set up %s (see above); hagos doctor says more", strings.Join(failed, ", "))
	}
	return nil
}

// setupHerdrOnMac puts the Herdr scripts in place, and a copy of Hagos'
// Herdr config to take parts from. The Herdr config is yours, so this only
// says what to add to it.
func setupHerdrOnMac() error {
	dir, err := writeHerdrScripts()
	if err != nil {
		return err
	}
	example := filepath.Join(config.StateDir(), "herdr-config.toml")
	if err := os.MkdirAll(filepath.Dir(example), 0o755); err != nil {
		return err
	}
	if err := config.WriteFileAtomic(example, []byte(herdrConfigExample), 0o644); err != nil {
		return err
	}
	cfg, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if !strings.Contains(string(cfg), "hagos-pr-status.sh") {
		fmt.Printf("PR status in Herdr: add the [ui] parts of %s to ~/.config/herdr/config.toml\n", config.Tilde(example))
	}
	if !strings.Contains(string(cfg), "hagos-destroy.sh") {
		fmt.Printf("Destroy key in Herdr: add the [[keys.command]] for hagos-destroy.sh from %s to ~/.config/herdr/config.toml\n", config.Tilde(example))
	}
	return nil
}

// claudeModsDir is where the mods' marketplace is: a folder, so Claude
// Code reads it there (/reload-plugins picks up a change).
func claudeModsDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "hagos", "claude-plugin")
}

// installClaudeMods writes the mods to claudeModsDir and has Claude Code
// install them, when it is installed.
func installClaudeMods() error {
	if _, err := exec.LookPath("claude"); err != nil {
		return nil
	}
	if err := writeClaudeMods(claudeModsDir()); err != nil {
		return err
	}
	plugins, err := claudeOutput[[]struct {
		ID string `json:"id"`
	}]("plugin", "list", "--json")
	if err != nil {
		return err
	}
	installed := map[string]bool{}
	for _, p := range plugins {
		installed[p.ID] = true
	}
	// The mods from before the rename, or Claude Code runs both.
	for _, m := range []string{"review", "photos", "destroy"} {
		if id := "agentctl-" + m + "@agentctl"; installed[id] {
			_ = claude("plugin", "uninstall", id, "--scope", "user")
		}
	}
	markets, err := claudeOutput[[]struct {
		Name string `json:"name"`
	}]("plugin", "marketplace", "list", "--json")
	if err != nil {
		return err
	}
	names := map[string]bool{}
	for _, m := range markets {
		names[m.Name] = true
	}
	if names["agentctl"] {
		_ = claude("plugin", "marketplace", "remove", "agentctl")
	}
	if !names["hagos"] {
		if err := claude("plugin", "marketplace", "add", claudeModsDir()); err != nil {
			return err
		}
	}
	// Claude Code keeps a copy of each mod: update has it read the folder again.
	_ = claude("plugin", "marketplace", "update", "hagos")
	for _, m := range claudeModNames {
		if !installed[m+"@hagos"] {
			if err := claude("plugin", "install", m+"@hagos", "--scope", "user"); err != nil {
				return err
			}
		}
	}
	fmt.Printf("Claude Code mods %s installed (run /reload-plugins in open sessions)\n", strings.Join(claudeModNames, ", "))
	return nil
}

// writeClaudeMods puts the mods in dir. A new folder is written next to it
// and then takes its place, so Claude Code never reads half of them, and a
// file a mod no longer has goes away.
func writeClaudeMods(dir string) error {
	parent := filepath.Dir(dir)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(parent, ".claude-plugin-new-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	err = fs.WalkDir(claudeMods, "claude-plugin", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := claudeMods.ReadFile(path)
		if err != nil {
			return err
		}
		out := filepath.Join(tmp, strings.TrimPrefix(path, "claude-plugin/"))
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		return os.WriteFile(out, data, 0o644)
	})
	if err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	old, err := os.MkdirTemp(parent, ".claude-plugin-old-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(old)
	moved := filepath.Join(old, "claude-plugin")
	if err := os.Rename(dir, moved); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(tmp, dir); err != nil {
		_ = os.Rename(moved, dir) // the old mods again, not none
		return err
	}
	return nil
}

// claude runs a claude command and says what it printed when it fails.
func claude(args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "claude", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("claude %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// claudeOutput runs a claude command that prints JSON and reads it.
func claudeOutput[T any](args ...string) (T, error) {
	var v T
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, "claude", args...).Output()
	if err != nil {
		return v, fmt.Errorf("claude %s: %v (update Claude Code if it does not know --json)", strings.Join(args, " "), err)
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return v, fmt.Errorf("claude %s: %v", strings.Join(args, " "), err)
	}
	return v, nil
}

// restartLaunchAgent starts a LaunchAgent again, so it runs this build,
// when it is installed.
func restartLaunchAgent(label, plist string) error {
	if _, err := os.Stat(plist); err != nil {
		return nil
	}
	bootoutLaunchAgent(label)
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	if out, err := exec.Command("launchctl", "bootstrap", domain, plist).CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl bootstrap %s: %v: %s", config.Tilde(plist), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// startWatchAgain starts the watch service again with this build, when it
// is installed. One that runs another path (a Homebrew version folder,
// which brew upgrade removes, or make install's ~/.local/bin/hagos after a
// move to Homebrew) is installed again, to run this one.
func startWatchAgain() error {
	plist := plistPath()
	if _, err := os.Stat(plist); err != nil {
		return nil
	}
	self, err := config.SelfPath()
	if err != nil {
		return err
	}
	out, err := exec.Command("plutil", "-extract", "ProgramArguments.0", "raw", plist).Output()
	if err != nil || strings.TrimSpace(string(out)) != self {
		return installWatch()
	}
	return restartLaunchAgent(watchLabel, plist)
}
