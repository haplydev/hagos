package main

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
	"sync"

	"github.com/BurntSushi/toml"
)

// worktreeConfigFile holds the options of one worktree: what its agent was
// started with (agentctl -c key=value). loadConfig reads it last, so the
// watch service and every command for the worktree follow it.
//
// It is not in the worktree, as some options are commands that agentctl runs
// outside the agent's sandbox, and the agent and the branch can write there.
func worktreeConfigFile(worktree string) string {
	path := canonicalPath(worktree)
	sum := sha256.Sum256([]byte(path))
	return filepath.Join(stateDir(), "worktrees", slugify(filepath.Base(path), 40)+"-"+hex.EncodeToString(sum[:8])+".toml")
}

// canonicalPath is path without links, also when its folder is gone.
func canonicalPath(path string) string {
	if p, err := filepath.EvalSymlinks(path); err == nil {
		return p
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		return filepath.Join(dir, filepath.Base(path))
	}
	return filepath.Clean(path)
}

// notPerWorktree are the keys that are about the machine, the fleet or the
// whole repo. They are read where no worktree is known.
var notPerWorktree = map[string]bool{
	"digest": true, "plugins": true, "machines": true, "repos_dirs": true, "default_repo": true, "new_repos_dir": true,
	"worktree_dir": true, "loops": true, "proxy_port": true, "https_port": true, "account": true, "default_machine": true,
	// Not options of a repo, or (backend) one for all that agentctl watch looks at.
	"repos": true, "path": true, "push_url": true, "backend": true,
	// Other starts look for taken slots and ports in this file (allocatePorts).
	"env_file": true,
}

func checkPerWorktree(raw map[string]toml.Primitive) error {
	for _, key := range sortedKeys(raw) {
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

// parseSetting reads one key=value of -c into vals. The value is TOML; a
// single word without quotes is a string. A key with dots is a key in a
// table: env.TENANT=acme.
func parseSetting(arg string, vals map[string]any) error {
	key, value, ok := strings.Cut(arg, "=")
	if !ok || !setKeyRe.MatchString(key) {
		return fmt.Errorf("-c takes key=value, with a key from the config (got %q)", arg)
	}
	var doc map[string]any
	_, err := toml.Decode(key+" = "+value+"\n", &doc)
	if err != nil && bareWordRe.MatchString(value) {
		doc = nil
		_, err = toml.Decode(key+" = "+tomlString(value)+"\n", &doc)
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
	// The old names. Saved next to a new one, the new one would win.
	for old, name := range map[string]string{"agent": "harness", "review_agent": "review_harness", "pr_feedback": "auto_pr_feedback"} {
		if x, ok := doc[old]; ok {
			delete(doc, old)
			doc[name] = x
		}
	}
	mergeSettings(vals, doc)
	return nil
}

// mergeSettings puts from into into, tables key by key.
func mergeSettings(into, from map[string]any) {
	for k, v := range from {
		table, ok := v.(map[string]any)
		old, isTable := into[k].(map[string]any)
		if ok && isTable {
			mergeSettings(old, table)
			continue
		}
		into[k] = v
	}
}

func settingsTOML(vals map[string]any) (string, error) {
	var b bytes.Buffer
	enc := toml.NewEncoder(&b)
	enc.Indent = ""
	if err := enc.Encode(vals); err != nil {
		return "", err
	}
	return b.String(), nil
}

// applyWorktree applies the text of a worktree's config.
func (c *Config) applyWorktree(text string) error {
	var raw map[string]toml.Primitive
	md, err := toml.Decode(text, &raw)
	if err != nil {
		return err
	}
	c.layer = "worktree"
	return c.apply(md, raw)
}

// applyTo lays the options of this run over the config: -c, then --harness,
// --ship, --no-ship and --draft.
func (o options) applyTo(cfg *Config) error {
	if len(o.set) > 0 {
		text, err := settingsTOML(o.set)
		if err != nil {
			return fmt.Errorf("-c: %w", err)
		}
		if err := cfg.applyWorktree(text); err != nil {
			return fmt.Errorf("-c: %w", err)
		}
	}
	if o.harness != "" {
		cfg.Harness = o.harness
	}
	if o.ship != "" {
		cfg.AutoShip = o.ship
	}
	if o.draft && cfg.AutoShip == "true" {
		cfg.AutoShip = "draft"
	}
	return nil
}

// startConfig is the config for new work in r. The worktree you are in does
// not count, only with --here: its options are for its own work.
func (o options) startConfig(r *Repo) (Config, error) {
	if !o.here && r.linked() {
		r = r.primary()
	}
	cfg, err := loadConfig(r)
	if err == nil {
		err = o.applyTo(&cfg)
	}
	return cfg, err
}

// reuseConfig is startConfig for new work in a worktree that is there
// already, with its own options.
func (a *app) reuseConfig(wt GitWorktree) (Config, error) {
	cfg, err := loadConfig(a.r.worktree(wt))
	if err == nil {
		err = a.o.applyTo(&cfg)
	}
	return cfg, err
}

// checkModel checks --model and --effort for the harness in cfg.
func (o options) checkModel(cfg Config) error {
	_, err := modelArgs(cfg.kind(), o.model, o.effort)
	return err
}

// checkDetach checks --model and --effort before --detach queues the work,
// when it is sure which harness that gets. The start checks again and gives
// a failed event, so in doubt it goes in the queue.
func (a *app) checkDetach() error {
	if _, set := a.o.set["harness"]; set || a.o.harness != "" {
		return a.o.checkModel(a.cfg) // these win wherever it goes
	}
	if len(remoteMachines(a.cfg)) > 0 {
		// A worktree on another machine may have a harness of its own. Only
		// --on local is sure to stay here.
		if m, err := findMachine(a.cfg, a.o.on); err != nil || !m.Local {
			return nil
		}
	}
	if a.o.branch != "" {
		cfg := a.cfg
		if wt := a.r.FindWorktree(a.branchName()); wt != nil && dirExists(wt.Path) && !samePath(wt.Path, a.r.Primary) {
			var err error
			if cfg, err = a.reuseConfig(*wt); err != nil {
				return err
			}
		}
		return a.o.checkModel(cfg)
	}
	// The task picks the branch when it starts (that asks GitHub for a
	// title), and it may have a worktree already. So it is only sure when
	// no worktree has another harness.
	wts, err := a.r.Worktrees()
	if err != nil {
		return nil
	}
	for _, wt := range wts {
		if cfg, err := a.reuseConfig(wt); err == nil && cfg.kind() != a.cfg.kind() {
			return nil
		}
	}
	return a.o.checkModel(a.cfg)
}

// worktreeConfigError is a worktree's own options that do not load.
// loadConfig gives the repo's config with it, for what must go on without.
type worktreeConfigError struct {
	file string
	err  error
}

func (e *worktreeConfigError) Error() string {
	return fmt.Sprintf("%s: %v (fix or delete that file)", tilde(e.file), e.err)
}

func (e *worktreeConfigError) Unwrap() error { return e.err }

func isWorktreeConfigError(err error) bool {
	_, ok := errors.AsType[*worktreeConfigError](err)
	return ok
}

// loadWorktreeLayer applies the options of the worktree in path, when it has
// any.
func (c *Config) loadWorktreeLayer(path string) error {
	file := worktreeConfigFile(path)
	data, err := os.ReadFile(file)
	if os.IsNotExist(err) {
		return nil
	}
	if err == nil {
		err = c.applyWorktree(string(data))
	}
	if err != nil {
		return &worktreeConfigError{file, err}
	}
	c.Sources = append(c.Sources, file)
	return nil
}

// forgetSettings removes the options of the worktree in path.
func forgetSettings(path string) error {
	return os.RemoveAll(worktreeConfigFile(path))
}

// toldBroken is which worktree options the watch service told you about, and
// what was wrong.
var toldBroken sync.Map

// tellBroken tells you once that a worktree's options do not load, as auto
// review and PR comments stop for it then.
func (a *app) tellBroken(path string, err error) {
	if !isWorktreeConfigError(err) {
		return
	}
	if old, _ := toldBroken.Swap(path, err.Error()); old != err.Error() {
		name := filepath.Base(path)
		a.tell(name+": its options do not load", "No auto review or PR comments there. "+err.Error(), "Ping", name)
	}
}

// showSettings prints what saveSettings would write for -c (--dry-run).
func (a *app) showSettings() {
	if text, err := settingsTOML(a.o.set); err == nil && text != "" {
		fmt.Printf("options   for this worktree:\n%s", text)
	}
}

// saveSettings writes what this start sets (-c, --ship and --no-ship) to the
// worktree's options, over what is there already.
func (a *app) saveSettings(worktree string) error {
	vals := map[string]any{}
	mergeSettings(vals, a.o.set)
	if _, ok := vals["auto_ship"]; ok || a.o.ship != "" {
		if vals["auto_ship"] = a.cfg.AutoShip == "true"; a.cfg.AutoShip == "draft" {
			vals["auto_ship"] = "draft" // with --draft too
		}
	}
	if len(vals) == 0 {
		return nil
	}
	file := worktreeConfigFile(worktree)
	err := func() error {
		all := map[string]any{}
		data, err := os.ReadFile(file)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if _, err := toml.Decode(string(data), &all); err != nil {
			return err
		}
		mergeSettings(all, vals)
		out, err := settingsTOML(all)
		if err != nil {
			return err
		}
		// Only for you to read: env.TOKEN=... may be in it.
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return err
		}
		tmp := file + ".tmp"
		if err := os.WriteFile(tmp, []byte(out), 0o600); err != nil {
			return err
		}
		return os.Rename(tmp, file)
	}()
	switch {
	case err == nil:
		return nil
	case len(a.o.set) == 0: // --ship still counts for this start
		fmt.Fprintf(os.Stderr, "warning: could not save auto_ship in %s: %v\n", tilde(file), err)
		return nil
	}
	return fmt.Errorf("could not save -c in %s: %w", tilde(file), err)
}
