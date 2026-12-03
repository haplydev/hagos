package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/BurntSushi/toml"
	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/fleet"
	"github.com/hanse/agentctl/internal/git"
	"github.com/hanse/agentctl/internal/harness"
)

// applyTo lays the options of this run over the config: -c, then --harness,
// --ship, --no-ship and --draft.
func (o options) applyTo(cfg *config.Config) error {
	if len(o.set) > 0 {
		text, err := config.SettingsTOML(o.set)
		if err != nil {
			return fmt.Errorf("-c: %w", err)
		}
		if err := cfg.ApplyWorktree(text); err != nil {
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
func (o options) startConfig(r *git.Repo) (config.Config, error) {
	if !o.here && r.Linked() {
		r = r.PrimaryRepo()
	}
	cfg, err := config.Load(r)
	if err == nil {
		err = o.applyTo(&cfg)
	}
	return cfg, err
}

// reuseConfig is startConfig for new work in a worktree that is there
// already, with its own options.
func (a *app) reuseConfig(wt git.Worktree) (config.Config, error) {
	cfg, err := config.Load(a.r.WorktreeRepo(wt))
	if err == nil {
		err = a.o.applyTo(&cfg)
	}
	return cfg, err
}

// checkModel checks --model and --effort for the harness in cfg.
func (o options) checkModel(cfg config.Config) error {
	_, err := harness.ModelArgs(cfg.Kind(), o.model, o.effort)
	return err
}

// checkDetach checks --model and --effort before --detach queues the work,
// when it is sure which harness that gets. The start checks again and gives
// a failed event, so in doubt it goes in the queue.
func (a *app) checkDetach() error {
	if _, set := a.o.set["harness"]; set || a.o.harness != "" {
		return a.o.checkModel(a.cfg) // these win wherever it goes
	}
	if len(fleet.RemoteMachines(a.cfg)) > 0 {
		// A worktree on another machine may have a harness of its own. Only
		// --on local is sure to stay here.
		if m, err := fleet.FindMachine(a.cfg, a.o.on); err != nil || !m.Local {
			return nil
		}
	}
	if a.o.branch != "" {
		cfg := a.cfg
		if wt := a.r.FindWorktree(a.branchName()); wt != nil && config.DirExists(wt.Path) && !config.SamePath(wt.Path, a.r.Primary) {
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
		if cfg, err := a.reuseConfig(wt); err == nil && cfg.Kind() != a.cfg.Kind() {
			return nil
		}
	}
	return a.o.checkModel(a.cfg)
}

// toldBroken is which worktree options the watch service told you about, and
// what was wrong.
var toldBroken sync.Map

// tellBroken tells you once that a worktree's options do not load, as auto
// review and PR comments stop for it then.
func (a *app) tellBroken(path string, err error) {
	if !config.IsWorktreeConfigError(err) {
		return
	}
	if old, _ := toldBroken.Swap(path, err.Error()); old != err.Error() {
		name := filepath.Base(path)
		a.tell(name+": its options do not load", "No auto review or PR comments there. "+err.Error(), "Ping", name)
	}
}

// showSettings prints what saveSettings would write for -c (--dry-run).
func (a *app) showSettings() {
	if text, err := config.SettingsTOML(a.o.set); err == nil && text != "" {
		fmt.Printf("options   for this worktree:\n%s", text)
	}
}

// saveSettings writes what this start sets (-c, --ship and --no-ship) to the
// worktree's options, over what is there already.
func (a *app) saveSettings(worktree string) error {
	vals := map[string]any{}
	config.MergeSettings(vals, a.o.set)
	if _, ok := vals["auto_ship"]; ok || a.o.ship != "" {
		if vals["auto_ship"] = a.cfg.AutoShip == "true"; a.cfg.AutoShip == "draft" {
			vals["auto_ship"] = "draft" // with --draft too
		}
	}
	if len(vals) == 0 {
		return nil
	}
	file := config.WorktreeConfigFile(worktree)
	err := func() error {
		all := map[string]any{}
		data, err := os.ReadFile(file)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if _, err := toml.Decode(string(data), &all); err != nil {
			return err
		}
		config.MergeSettings(all, vals)
		out, err := config.SettingsTOML(all)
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
		fmt.Fprintf(os.Stderr, "warning: could not save auto_ship in %s: %v\n", config.Tilde(file), err)
		return nil
	}
	return fmt.Errorf("could not save -c in %s: %w", config.Tilde(file), err)
}
