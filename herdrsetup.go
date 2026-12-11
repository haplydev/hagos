package main

import (
	"bytes"
	"context"
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// The Herdr scripts hagos setup puts on your Mac. A fleet's machine needs
// them too: Herdr runs the tab bar's command entries on the server, so the
// PR link of a workspace on a machine comes from that machine.

//go:embed herdr/hagos-pr-status.sh
var herdrPRStatusScript []byte

//go:embed herdr/hagos-destroy.sh
var herdrDestroyScript []byte

//go:embed herdr/config.toml
var herdrConfigExample string

// machineHerdrConfig is herdr/config.toml for a machine of the fleet: from
// its [ui] on, without the key that opens the PR in a browser, which a
// machine without a screen cannot do.
func machineHerdrConfig() string {
	// The header's comment names [ui] too: the table starts on its own line.
	s := herdrConfigExample[strings.Index(herdrConfigExample, "\n[ui]\n")+1:]
	var out []string
	for block := range strings.SplitSeq(s, "\n\n") {
		if strings.Contains(block, "gh pr view --web") {
			continue
		}
		out = append(out, block)
	}
	return "# Written by Hagos (node setup) for the PR status in Herdr's tab bar and\n" +
		"# sidebar, and the destroy key. Edit it as you like: Hagos does not write\n" +
		"# it again.\n\n" + strings.Join(out, "\n\n")
}

// setupHerdr puts Hagos' Herdr scripts in ~/.config/herdr, and a Herdr
// config that uses them when the machine has none. A config that is there
// is left as it is: without the scripts in it, you get a hint.
func setupHerdr() error {
	dir, err := writeHerdrScripts()
	if err != nil {
		return err
	}
	cfg := filepath.Join(dir, "config.toml")
	old, err := os.ReadFile(cfg)
	switch {
	case os.IsNotExist(err):
		if err := config.WriteFileAtomic(cfg, []byte(machineHerdrConfig()), 0o644); err != nil {
			return err
		}
		fmt.Println("wrote ~/.config/herdr/config.toml: PR status in Herdr's tab bar and sidebar")
		reloadHerdr()
	case err != nil:
		return err
	default:
		if !strings.Contains(string(old), "hagos-pr-status.sh") {
			fmt.Println("! PR status in Herdr: ~/.config/herdr/config.toml is yours, so add the [ui] parts of herdr/config.toml from Hagos to it")
		}
		if !strings.Contains(string(old), "hagos-destroy.sh") {
			fmt.Println("! Destroy key in Herdr: add the [[keys.command]] for hagos-destroy.sh from herdr/config.toml from Hagos to ~/.config/herdr/config.toml")
		}
	}
	return nil
}

// writeHerdrScripts puts Hagos' Herdr scripts in ~/.config/herdr, which it
// returns.
func writeHerdrScripts() (string, error) {
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".config", "herdr")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	for name, data := range map[string][]byte{"hagos-pr-status.sh": herdrPRStatusScript, "hagos-destroy.sh": herdrDestroyScript} {
		path := filepath.Join(dir, name)
		if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
			continue
		}
		if err := config.WriteFileAtomic(path, data, 0o755); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// reloadHerdr has a running Herdr server read its config again.
func reloadHerdr() {
	if _, err := exec.LookPath("herdr"); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, "herdr", "server", "reload-config").Run()
}
