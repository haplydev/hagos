package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Hagos was called agentctl. What the old name left behind keeps working:
// the env vars of agents started before (AGENTCTL_*), the folders in
// ~/.config and ~/.local/state (moved on the first run; ~/.local/share only
// has what make install builds again),
// and a repo's .agentctl.toml (read while it has no .hagos.toml).

const (
	envPrefix    = "HAGOS_"
	oldEnvPrefix = "AGENTCTL_"

	// RepoConfigFile is a repo's own config, in its primary checkout.
	RepoConfigFile = ".hagos.toml"
	// OldRepoConfigFile is its name from before the rename.
	OldRepoConfigFile = ".agentctl.toml"
)

// Getenv is os.Getenv for a HAGOS_ variable. When it is not set, it reads
// the old AGENTCTL_ name: agents started before the rename only have that.
func Getenv(key string) string {
	v, _ := LookupEnv(key)
	return v
}

// LookupEnv is os.LookupEnv with the old name as fallback, as Getenv.
func LookupEnv(key string) (string, bool) {
	if v, ok := os.LookupEnv(key); ok {
		return v, true
	}
	if rest, ok := strings.CutPrefix(key, envPrefix); ok {
		return os.LookupEnv(oldEnvPrefix + rest)
	}
	return "", false
}

// OldEnvName is the AGENTCTL_ name of a HAGOS_ variable ("" for others).
func OldEnvName(key string) string {
	if rest, ok := strings.CutPrefix(key, envPrefix); ok {
		return oldEnvPrefix + rest
	}
	return ""
}

// RepoConfigPath is the repo config file in primary: .hagos.toml, or the old
// .agentctl.toml when only that one is there.
func RepoConfigPath(primary string) string {
	p := filepath.Join(primary, RepoConfigFile)
	if _, err := os.Stat(p); err != nil {
		if old := filepath.Join(primary, OldRepoConfigFile); fileExists(old) {
			return old
		}
	}
	return p
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// OldDirs are the folders agentctl used, each with Hagos' folder for it.
func OldDirs() [][2]string {
	home, _ := os.UserHomeDir()
	config := filepath.Join(home, ".config")
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		config = d
	}
	state := filepath.Join(home, ".local", "state")
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		state = d
	}
	return [][2]string{
		{filepath.Join(config, "agentctl"), ConfigHome()},
		{filepath.Join(state, "agentctl"), StateDir()},
	}
}

// MoveOldDirs moves agentctl's folders to Hagos' names. It is cheap when
// there is nothing to move (one lstat per folder), so every run can call it.
func MoveOldDirs() []error {
	var errs []error
	for _, d := range OldDirs() {
		if err := MoveOld(d[0], d[1]); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// afterMove runs between the move and the link; tests use it.
var afterMove = func(old string) {}

// MoveOld moves the folder old to new and leaves a link at old, for programs
// that still use the old name (an agentctl that runs until make install
// restarts it, an agent's old prompt). Nothing happens when old is not a
// folder (gone, or the link already). When new is there too, nothing is
// moved and the error says so: Hagos uses new.
//
// Two runs at the same time are safe: os.Rename moves the folder in one
// step, so only one of them can move it, and the other finds it moved.
func MoveOld(old, new string) error {
	info, err := os.Lstat(old)
	if err != nil || !info.IsDir() {
		return nil
	}
	if _, err := os.Lstat(new); err == nil {
		return fmt.Errorf("%s and %s are both there; Hagos uses %s, so move what you need from %s and remove it", Tilde(old), Tilde(new), Tilde(new), Tilde(old))
	}
	if err := os.MkdirAll(filepath.Dir(new), 0o755); err != nil {
		return err
	}
	if err := os.Rename(old, new); err != nil {
		if _, e := os.Lstat(new); e == nil {
			return nil // another run moved it
		}
		return fmt.Errorf("could not move %s to %s: %w", Tilde(old), Tilde(new), err)
	}
	afterMove(old)
	// Relative when both are in one folder, so the link still works when
	// that folder moves (a repo, a worktree).
	target := new
	if filepath.Dir(old) == filepath.Dir(new) {
		target = filepath.Base(new)
	}
	if err := os.Symlink(target, old); err != nil {
		// Another run made the link first: fine. A folder there means an
		// old agentctl made it again just now, and what it writes there is
		// not seen: say so, the same each run until it is gone.
		if errors.Is(err, fs.ErrExist) {
			if info, e := os.Lstat(old); e == nil && info.Mode()&fs.ModeSymlink != 0 {
				return nil
			}
			return fmt.Errorf("moved %s to %s, but something made %s again (an old agentctl still running?); stop it, move what you need to %s and remove %s", Tilde(old), Tilde(new), Tilde(old), Tilde(new), Tilde(old))
		}
		return fmt.Errorf("moved %s to %s, but the link at the old place is missing: %w", Tilde(old), Tilde(new), err)
	}
	return nil
}
