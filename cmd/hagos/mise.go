package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
)

// A repo can list the tools it needs (go, node, python...) in a mise config.
// Hagos installs them in each new worktree, so an agent on a machine that
// never built the repo (a new pool VM) finds them: https://mise.jdx.dev.
// The repo's config can turn it off: mise = false.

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
// prepare, and gives the folders of the tools, to put first in PATH for
// prepare and the agent: a start by the watch service has no shell that
// reads ~/.bashrc. A fleet's Linux machine gets mise the first time a repo
// there needs it. Elsewhere a machine without mise gets a warning, as its
// tools may be there anyway (Homebrew, apt). It is quick when the tools are
// installed already.
func installTools(dir string, env []string, out io.Writer) ([]string, error) {
	cfg := miseConfig(dir)
	node := miseNode(dir, env)
	if cfg == "" && !node {
		return nil, nil
	}
	why := cfg + " lists the tools this repo needs"
	if cfg == "" {
		why = "this repo has a package.json and this machine has no node"
	}
	mise, err := exec.LookPath("mise")
	if err != nil {
		if !fleetMachine() {
			fmt.Fprintf(out, "! %s lists the tools this repo needs, but mise is not installed, so some may be missing: https://mise.jdx.dev/getting-started.html\n", cfg)
			return nil, nil
		}
		if err := ensureMise(out); err != nil {
			return nil, fmt.Errorf("%s, but %w", why, err)
		}
		home, _ := os.UserHomeDir()
		mise = filepath.Join(home, ".local", "bin", "mise")
	}
	if cfg != "" {
		fmt.Fprintln(out, "$ mise install --yes")
		if err := runMise(mise, dir, env, out, "install", "--yes"); err != nil {
			return nil, fmt.Errorf("mise install failed, so the tools in %s are missing: %w (run it in the worktree to see why, or set mise = false in the repo's config to skip it)", cfg, err)
		}
	}
	// Asked here, after the repo's own tools: mise has node for this
	// folder (the repo lists it, or an earlier start installed it). A shim
	// is no proof: mise makes one for a node another repo lists.
	if node && !miseHas(mise, dir, env, "node") {
		// Your Mac has node from somewhere (Homebrew, your global mise),
		// so a repo may list only pnpm. A new pool machine has none, and
		// npm's install scripts (esbuild's) need it.
		fmt.Fprintln(out, "$ mise use --global --yes node@lts   # a package.json, and no node here")
		if err := runMise(mise, dir, env, out, "use", "--global", "--yes", "node@lts"); err != nil {
			return nil, fmt.Errorf("could not install node, which this repo's package.json needs: %w (run mise use --global node@lts on the machine to see why)", err)
		}
	}
	return toolPaths(mise, dir, env, out), nil
}

func runMise(mise, dir string, env []string, out io.Writer, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), miseInstallTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, mise, args...)
	// WaitDelay: a download mise started may hold the output open.
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr, cmd.WaitDelay = dir, env, out, out, 5*time.Second
	return cmd.Run()
}

// miseNode tells whether dir is a Node project on a fleet machine whose
// PATH in env has no node: then node comes from mise (installed once, with
// mise use --global), and its folder goes in PATH with the repo's tools.
func miseNode(dir string, env []string) bool {
	if !fleetMachine() {
		return false
	}
	if _, err := os.Stat(filepath.Join(dir, "package.json")); err != nil {
		return false
	}
	path := os.Getenv("PATH")
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			path = v // the last one counts, as for exec
		}
	}
	for _, d := range filepath.SplitList(path) {
		if d != "" && isExec(filepath.Join(d, "node")) {
			return false
		}
	}
	return true
}

// miseHas tells whether mise has tool installed and in use in dir.
func miseHas(mise, dir string, env []string, tool string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, mise, "which", tool)
	cmd.Dir, cmd.Env, cmd.WaitDelay = dir, env, 5*time.Second
	return cmd.Run() == nil
}

// toolPaths is what mise bin-paths prints in dir: the folders of the tools
// its repo lists. When it fails, out gets a warning, and the agent finds the
// tools only from a shell that runs mise (its shims or mise activate).
func toolPaths(mise, dir string, env []string, out io.Writer) []string {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, mise, "bin-paths")
	cmd.Dir, cmd.Env, cmd.WaitDelay = dir, env, 5*time.Second
	got, err := cmd.Output()
	if err != nil {
		fmt.Fprintf(out, "! mise bin-paths: %v (the tools are installed, but only shells that run mise find them)\n", err)
		return nil
	}
	var paths []string
	for line := range strings.Lines(string(got)) {
		if line = strings.TrimSpace(line); line != "" {
			paths = append(paths, line)
		}
	}
	return paths
}

// reusedToolPaths is toolPaths for a worktree that is there already: its
// tools were installed when it was made, so nothing is installed.
func reusedToolPaths(dir string, env []string, out io.Writer) []string {
	if miseConfig(dir) == "" && !miseNode(dir, env) {
		return nil
	}
	mise, err := exec.LookPath("mise")
	if err != nil {
		home, _ := os.UserHomeDir()
		if mise = filepath.Join(home, ".local", "bin", "mise"); !isExec(mise) {
			return nil
		}
	}
	return toolPaths(mise, dir, env, out)
}

func isExec(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
}

// toolsFirstInPath puts the tools' folders first in env's PATH (or, when
// env has none, this process's), and tells whether it changed it.
func toolsFirstInPath(env map[string]string, paths []string) bool {
	if len(paths) == 0 {
		return false
	}
	env["PATH"] = strings.Join(append(slices.Clone(paths), config.FirstNonEmpty(env["PATH"], os.Getenv("PATH"))), string(os.PathListSeparator))
	return true
}

// miseInstallTimeout is how long mise install may take: it may download a
// few toolchains.
var miseInstallTimeout = 20 * time.Minute

// fleetMachine tells whether this is a Linux machine of a fleet (added or
// joined), where Hagos may install mise itself.
var fleetMachine = func() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	_, err := os.Stat(fleet.MachineNameFile())
	return err == nil
}

// miseShimsRCLine puts mise's shims in PATH. A shim runs the version the
// repo of the folder it runs in lists, in any shell: agents' shells, the
// commands of prepare and dev, and you over ssh. mise activate would only
// change PATH at a prompt.
const miseShimsRCLine = `case ":$PATH:" in *":$HOME/.local/share/mise/shims:"*) ;; *) export PATH="$HOME/.local/share/mise/shims:$PATH" ;; esac # Hagos: the tools repos list for mise`

// miseInstaller is mise's own install script. It puts mise in
// ~/.local/bin and checks the checksum of what it downloads.
var miseInstaller = "https://mise.run"

// ensureMise installs mise in ~/.local/bin when it is not there, and puts
// its shims in PATH in your shell's rc file, so you over ssh and agents in
// other repos' folders get the tools too. Running it again changes nothing.
func ensureMise(out io.Writer) error {
	home, _ := os.UserHomeDir()
	local := filepath.Join(home, ".local", "bin", "mise")
	if _, err := exec.LookPath("mise"); err != nil {
		if _, err := os.Stat(local); err != nil {
			fmt.Fprintln(out, "installing mise, for the tools this repo lists (https://mise.jdx.dev)")
			// To a file first: curl | sh would run what a failed download
			// left, and exit 0.
			script, err := os.CreateTemp("", "mise-install-*.sh")
			if err != nil {
				return fmt.Errorf("could not install mise: %w", err)
			}
			script.Close()
			defer os.Remove(script.Name())
			if got, err := exec.Command("curl", "-fsSL", "--connect-timeout", "20", "--max-time", "120", "-o", script.Name(), miseInstaller).CombinedOutput(); err != nil {
				return fmt.Errorf("could not download mise's installer from %s: %v: %s", miseInstaller, err, strings.TrimSpace(string(got)))
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, "sh", script.Name())
			cmd.WaitDelay = 5 * time.Second // the installer's curl may hold the output open
			if got, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("could not install mise: %v: %s", err, lastLine(string(got)))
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
