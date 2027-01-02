package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/BurntSushi/toml"
)

// WorktreeConfigFile holds the options of one worktree: what its agent was
// started with (hagos -c key=value). Load reads it last, so the
// watch service and every command for the worktree follow it.
//
// It is not in the worktree, as some options are commands that Hagos runs
// outside the agent's sandbox, and the agent and the branch can write there.
func WorktreeConfigFile(worktree string) string {
	path := CanonicalPath(worktree)
	sum := sha256.Sum256([]byte(path))
	return filepath.Join(StateDir(), "worktrees", Slugify(filepath.Base(path), 40)+"-"+hex.EncodeToString(sum[:8])+".toml")
}

// notPerWorktree are the keys that are about the machine, the fleet or the
// whole repo. They are read where no worktree is known.
var notPerWorktree = map[string]bool{
	"github_app": true, "voice": true, "plugins": true, "repo_routes": true, "pools": true, "machines": true, "repos_dirs": true, "default_repo": true, "new_repos_dir": true,
	"worktree_dir": true, "loops": true, "proxy_port": true, "https_port": true, "account": true, "default_machine": true,
	// Not options of a repo, or (backend) one for all that hagos watch looks at.
	"repos": true, "path": true, "backend": true,
	// What an agent's PR must pass, which the agent must not choose.
	"merge_checks": true, "merge_command": true,
	// Other starts look for taken slots and ports in this file (devenv.AllocatePorts).
	"env_file": true,
}

// CheckPerWorktree rejects keys that cannot be set per worktree.
func CheckPerWorktree(raw map[string]toml.Primitive) error {
	for _, key := range SortedKeys(raw) {
		if notPerWorktree[key] {
			return fmt.Errorf("%s belongs in the home config, not in the config of one worktree", key)
		}
	}
	return nil
}

var (
	setKeyRe = regexp.MustCompile(`^[a-z_]+(\.[A-Za-z0-9_-]+)*$`)
	// A value the shell took the quotes off: -c auto_ship="draft".
	bareWordRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._/@:+-]*$`)
)

// ParseSetting reads one key=value of -c into vals. The value is TOML; a
// single word without quotes is a string. A key with dots is a key in a
// table: env.TENANT=acme.
func ParseSetting(arg string, vals map[string]any) error {
	key, value, ok := strings.Cut(arg, "=")
	if !ok || !setKeyRe.MatchString(key) {
		return fmt.Errorf("-c takes key=value, with a key from the config (got %q)", arg)
	}
	var doc map[string]any
	_, err := toml.Decode(key+" = "+value+"\n", &doc)
	if err != nil && bareWordRe.MatchString(value) {
		doc = nil
		_, err = toml.Decode(key+" = "+TOMLString(value)+"\n", &doc)
	}
	if err != nil {
		return fmt.Errorf("-c %s: the value is not TOML (%v)", arg, err)
	}
	// The value must not bring more keys with it.
	parts, v := strings.Split(key, "."), any(doc)
	for _, p := range parts {
		m, _ := v.(map[string]any)
		if len(m) != 1 || m[p] == nil {
			return fmt.Errorf("-c %s: give one key and one value", key)
		}
		v = m[p]
	}
	MergeSettings(vals, doc)
	return nil
}

// MergeSettings puts from into into, tables key by key.
func MergeSettings(into, from map[string]any) {
	for k, v := range from {
		table, ok := v.(map[string]any)
		old, isTable := into[k].(map[string]any)
		if ok && isTable {
			MergeSettings(old, table)
			continue
		}
		into[k] = v
	}
}

// SettingsTOML encodes a map of worktree settings as TOML.
func SettingsTOML(vals map[string]any) (string, error) {
	var b bytes.Buffer
	enc := toml.NewEncoder(&b)
	enc.Indent = ""
	if err := enc.Encode(vals); err != nil {
		return "", err
	}
	return b.String(), nil
}

// ApplyWorktree applies the text of a worktree's config.
func (c *Config) ApplyWorktree(text string) error {
	var raw map[string]toml.Primitive
	md, err := toml.Decode(text, &raw)
	if err != nil {
		return err
	}
	c.layer = "worktree"
	return c.apply(md, raw)
}

// WorktreeConfigError is a worktree's own options that do not load.
// Load gives the repo's config with it, for what must go on without.
type WorktreeConfigError struct {
	File string
	Err  error
}

func (e *WorktreeConfigError) Error() string {
	return fmt.Sprintf("%s: %v (fix or delete that file)", Tilde(e.File), e.Err)
}

func (e *WorktreeConfigError) Unwrap() error { return e.Err }

// IsWorktreeConfigError reports whether err is a *WorktreeConfigError.
func IsWorktreeConfigError(err error) bool {
	_, ok := errors.AsType[*WorktreeConfigError](err)
	return ok
}

// LoadWorktreeLayer applies the options of the worktree in path, when it has
// any.
func (c *Config) LoadWorktreeLayer(path string) error {
	file := WorktreeConfigFile(path)
	data, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		return nil
	}
	if err == nil {
		err = c.ApplyWorktree(string(data))
	}
	if err != nil {
		return &WorktreeConfigError{File: file, Err: err}
	}
	c.Sources = append(c.Sources, file)
	return nil
}

// ForgetSettings removes the options of the worktree in path.
func ForgetSettings(path string) error {
	return os.RemoveAll(WorktreeConfigFile(path))
}

// SaveWorktreeSettings merges vals into the saved per-worktree config file.
func SaveWorktreeSettings(worktree string, vals map[string]any) (string, error) {
	file := WorktreeConfigFile(worktree)
	if len(vals) == 0 {
		return file, nil
	}
	all := map[string]any{}
	data, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		return file, err
	}
	if _, err := toml.Decode(string(data), &all); err != nil {
		return file, err
	}
	MergeSettings(all, vals)
	out, err := SettingsTOML(all)
	if err != nil {
		return file, err
	}
	// Only for you to read: env.TOKEN=... may be in it.
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return file, err
	}
	return file, WriteFileAtomic(file, []byte(out), 0o600)
}

// ForgetSetting takes key out of the saved options of the worktree in
// path. A file with nothing left goes.
func ForgetSetting(worktree, key string) error {
	file := WorktreeConfigFile(worktree)
	data, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	all := map[string]any{}
	if _, err := toml.Decode(string(data), &all); err != nil {
		return err
	}
	if _, ok := all[key]; !ok {
		return nil
	}
	delete(all, key)
	if len(all) == 0 {
		return os.Remove(file)
	}
	out, err := SettingsTOML(all)
	if err != nil {
		return err
	}
	return WriteFileAtomic(file, []byte(out), 0o600)
}
