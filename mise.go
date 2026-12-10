package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/haplydev/hagos/internal/config"
)

// A repo can list the tools it needs (go, node, python...) in a mise config.
// Hagos installs them in each new worktree, so an agent on a machine that
// never built the repo (a new pool VM) finds them: https://mise.jdx.dev.

// miseConfigs are the files in a repo's root where mise reads the tools.
var miseConfigs = []string{"mise.toml", ".mise.toml", ".config/mise.toml", ".config/mise/config.toml", "mise/config.toml", ".tool-versions"}

// miseConfig is the first mise config in dir, or "".
func miseConfig(dir string) string {
	for _, rel := range miseConfigs {
		if info, err := os.Stat(filepath.Join(dir, rel)); err == nil && !info.IsDir() {
			return rel
		}
	}
	return ""
}

// installTools runs mise install in dir when its repo lists tools, before
// prepare, so prepare and the agent find them. A machine without mise gets
// a warning, as its tools may be there anyway (Homebrew, apt). It is quick
// when the tools are installed already.
func installTools(dir string, env []string, out io.Writer) error {
	cfg := miseConfig(dir)
	if cfg == "" {
		return nil
	}
	mise, err := exec.LookPath("mise")
	if err != nil {
		fmt.Fprintf(out, "! %s lists the tools this repo needs, but mise is not installed, so some may be missing: https://mise.jdx.dev/getting-started.html\n", cfg)
		return nil
	}
	fmt.Fprintln(out, "$ mise install --yes")
	cmd := exec.Command(mise, "install", "--yes")
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, out, out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("mise install failed, so the tools in %s are missing: %w (run it in the worktree to see why)", cfg, err)
	}
	return nil
}

// miseShimsRCLine puts mise's shims in PATH. A shim runs the version the
// repo of the folder it runs in lists, in any shell: agents' shells, the
// commands of prepare and dev, and you over ssh. mise activate would only
// change PATH at a prompt.
const miseShimsRCLine = `case ":$PATH:" in *":$HOME/.local/share/mise/shims:"*) ;; *) export PATH="$HOME/.local/share/mise/shims:$PATH" ;; esac # Hagos: the tools repos list for mise`

// miseInstaller is mise's own install script. It puts mise in
// ~/.local/bin and checks the checksum of what it downloads.
var miseInstaller = "https://mise.run"

// ensureMise installs mise on a Linux machine of the fleet when it is not
// there, and puts its shims in PATH, so worktrees there get the tools their
// repo lists. Running it again changes nothing.
func ensureMise() error {
	home, _ := os.UserHomeDir()
	local := filepath.Join(home, ".local", "bin", "mise")
	if _, err := exec.LookPath("mise"); err != nil {
		if _, err := os.Stat(local); err != nil {
			fmt.Println("installing mise, for the tools repos list (https://mise.jdx.dev)")
			// To a file first: curl | sh would run what a failed download
			// left, and exit 0.
			script, err := os.CreateTemp("", "mise-install-*.sh")
			if err != nil {
				return fmt.Errorf("could not install mise: %w", err)
			}
			script.Close()
			defer os.Remove(script.Name())
			if out, err := exec.Command("curl", "-fsSL", "-o", script.Name(), miseInstaller).CombinedOutput(); err != nil {
				return fmt.Errorf("could not download mise's installer from %s: %v: %s", miseInstaller, err, strings.TrimSpace(string(out)))
			}
			if out, err := exec.Command("sh", script.Name()).CombinedOutput(); err != nil {
				return fmt.Errorf("could not install mise: %v: %s", err, lastLine(string(out)))
			}
			if _, err := os.Stat(local); err != nil {
				return fmt.Errorf("mise's installer ran, but %s is not there", config.Tilde(local))
			}
		}
	}
	return addRCLine(miseShimsRCLine, "finds the tools mise installs")
}

// lastLine is the last line of out that is not empty.
func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
