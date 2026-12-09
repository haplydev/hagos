package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/usage"
)

// Hagos was called agentctl. hagos __migrate, which make install runs after
// it put the new hagos in place, moves what the old name left on this machine
// that every run can not move by itself (config.MoveOldDirs does the
// folders): the watch and usage services, and each worktree's .agentctl
// folder. It is safe to run again: what is moved is not there any more.
//
// The services are only renamed, not started: make install starts them
// next, as after any build.

const (
	oldWatchLabel  = "dev.agentctl.watch"
	oldUsageLabel  = "dev.agentctl.usage"
	oldSystemdUnit = "agentctl-watch.service"
	oldWorktreeDir = ".agentctl"
	newWorktreeDir = ".hagos"
	oldName        = "agentctl"
)

func migrateOldNames() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(self); err == nil {
		self = resolved
	}
	var errs []error
	if runtime.GOOS == "darwin" {
		home, _ := os.UserHomeDir()
		dir := filepath.Join(home, "Library", "LaunchAgents")
		for _, s := range [][2]string{{oldWatchLabel, watchLabel}, {oldUsageLabel, usage.ProxyLabel}} {
			if err := migrateLaunchAgent(filepath.Join(dir, s[0]+".plist"), filepath.Join(dir, s[1]+".plist"), s[0], self); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if runtime.GOOS == "linux" {
		if err := migrateSystemd(self); err != nil {
			errs = append(errs, err)
		}
	}
	errs = append(errs, migrateWorktrees()...)
	return errors.Join(errs...)
}

// migrateLaunchAgent stops the old service and writes its plist under the
// new name, with this hagos as the program.
func migrateLaunchAgent(oldPlist, newPlist, oldLabel, self string) error {
	data, err := os.ReadFile(oldPlist)
	if err != nil {
		return nil // not installed
	}
	bootoutLaunchAgent(oldLabel)
	if _, err := os.Stat(newPlist); err != nil {
		if err := os.WriteFile(newPlist, []byte(renameService(string(data), self)), 0o644); err != nil {
			return fmt.Errorf("could not write %s (%s stays): %w", config.Tilde(newPlist), config.Tilde(oldPlist), err)
		}
	}
	if err := os.Remove(oldPlist); err != nil {
		return err
	}
	fmt.Printf("%s is now %s\n", config.Tilde(oldPlist), config.Tilde(newPlist))
	return nil
}

// migrateSystemd moves the watch service's unit to its new name and starts
// it (on Linux, make install starts nothing).
func migrateSystemd(self string) error {
	dir := filepath.Dir(systemdUnitPath())
	oldPath := filepath.Join(dir, oldSystemdUnit)
	data, err := os.ReadFile(oldPath)
	if err != nil {
		return nil
	}
	_ = systemctl("disable", "--now", oldSystemdUnit).Run()
	if _, err := os.Stat(systemdUnitPath()); err != nil {
		if err := os.WriteFile(systemdUnitPath(), []byte(renameService(string(data), self)), 0o644); err != nil {
			return fmt.Errorf("could not write %s (%s stays, stopped): %w", config.Tilde(systemdUnitPath()), config.Tilde(oldPath), err)
		}
	}
	if err := os.Remove(oldPath); err != nil {
		return err
	}
	for _, args := range [][]string{{"daemon-reload"}, {"enable", "--now", systemdUnit}} {
		if out, err := systemctl(args...).CombinedOutput(); err != nil {
			return fmt.Errorf("systemctl --user %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
	}
	fmt.Printf("%s is now %s\n", oldSystemdUnit, systemdUnit)
	return nil
}

// oldProgram is a path to the old agentctl binary in a plist or unit: as a
// plist <string>, or at the start of ExecStart.
var oldProgram = regexp.MustCompile(`(<string>|ExecStart=)"?[^<"\s]*/` + oldName + `"?(</string>|\s)`)

// renameService rewrites a plist or systemd unit agentctl wrote: the new
// labels, log files and env names, and self as the program.
func renameService(text, self string) string {
	text = oldProgram.ReplaceAllStringFunc(text, func(m string) string {
		sub := oldProgram.FindStringSubmatch(m)
		prog := self
		if sub[1] == "ExecStart=" {
			prog = systemdQuote(self)
		} else {
			prog = xmlEscape(self)
		}
		return sub[1] + prog + sub[2]
	})
	return strings.NewReplacer(
		oldWatchLabel, watchLabel,
		oldUsageLabel, usage.ProxyLabel,
		"agentctl-watch.log", "hagos-watch.log",
		"agentctl-usage.log", "hagos-usage.log",
		"AGENTCTL_", "HAGOS_",
		"agentctl watch", "hagos watch",
	).Replace(text)
}

// migrateWorktrees renames .agentctl to .hagos in every checkout of the repos
// Hagos knows, and leaves a link at .agentctl: an agent that runs now has
// the old path in its prompt.
func migrateWorktrees() []error {
	cfg, _ := config.Load(nil)
	var errs []error
	n := 0
	for _, kr := range config.KnownRepos(cfg) {
		r := &git.Repo{Primary: kr.Path, Checkout: kr.Path, Name: kr.Name}
		wts, err := r.Worktrees()
		if err != nil {
			continue
		}
		for _, wt := range wts {
			old := filepath.Join(wt.Path, oldWorktreeDir)
			if info, err := os.Lstat(old); err != nil || !info.IsDir() {
				continue
			}
			if err := config.MoveOld(old, filepath.Join(wt.Path, newWorktreeDir)); err != nil {
				errs = append(errs, err)
				continue
			}
			// The link is a file to git: /.agentctl/ only leaves folders out.
			if err := r.ExcludePath(wt.Path, newWorktreeDir+"/"); err != nil {
				errs = append(errs, err)
			}
			if err := r.ExcludePath(wt.Path, oldWorktreeDir); err != nil {
				errs = append(errs, err)
			}
			n++
		}
	}
	if n > 0 {
		fmt.Printf("Moved .agentctl to .hagos in %d checkouts\n", n)
	}
	return errs
}
