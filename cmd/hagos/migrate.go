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
// it put the new hagos in place (and node setup and node join on a fleet's
// machines), moves what the old name left on this machine that every run can
// not move by itself (config.MoveOldDirs does the folders): an agentctl
// binary next to hagos, the watch and usage services, and each worktree's
// .agentctl folder (and keeps the link it leaves out of git). It is safe to
// run again: what is moved is not there any more.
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
	if err := linkOldCommand(self); err != nil {
		errs = append(errs, err)
	}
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
			moved, err := migrateCheckout(r, wt.Path)
			if err != nil {
				errs = append(errs, err)
			}
			if moved {
				n++
			} else if err := excludeOldLink(r, wt.Path); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if n > 0 {
		fmt.Printf("Moved .agentctl to .hagos in %d checkouts\n", n)
	}
	return errs
}

// migrateCheckout renames one checkout's .agentctl to .hagos, with a link
// at .agentctl, and keeps both out of git. Every run does it for the
// checkout it runs in (one lstat when there is nothing to move), for the
// repos __migrate does not find.
func migrateCheckout(r *git.Repo, dir string) (moved bool, err error) {
	old := filepath.Join(dir, oldWorktreeDir)
	if info, err := os.Lstat(old); err != nil || !info.IsDir() {
		return false, nil
	}
	if err := config.MoveOld(old, filepath.Join(dir, newWorktreeDir)); err != nil {
		return false, err
	}
	// The link is a file to git: /.agentctl/ only leaves folders out.
	return true, errors.Join(r.ExcludePath(dir, newWorktreeDir+"/"), r.ExcludePath(dir, oldWorktreeDir))
}

// excludeOldLink keeps a checkout's .agentctl link out of git. An early build
// of the rename made the link but only had /.agentctl/ in the exclude file,
// which leaves out folders, not links: git status showed it, and gc took it
// for an uncommitted change. Only __migrate does it: it costs a git call.
func excludeOldLink(r *git.Repo, dir string) error {
	info, err := os.Lstat(filepath.Join(dir, oldWorktreeDir))
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return nil
	}
	return r.ExcludePath(dir, oldWorktreeDir)
}

// migrateOnNode is migrateOldNames on a fleet's machine, before node setup or
// join installs the watch service: else the old agentctl watch keeps
// running and holds the watch lock. What fails is said, not fatal.
func migrateOnNode() {
	if err := migrateOldNames(); err != nil {
		fmt.Printf("! moving what agentctl left here: %v\n", err)
	}
}

// linkOldCommand turns an agentctl binary next to self into a link to it,
// so what still runs agentctl (scripts, the old prompts of agents) gets this
// build. make install does the same with ln on the Mac; on a fleet's
// machines machine sync only puts hagos there. Nothing happens when self is
// not called hagos, or agentctl is a link already or not there.
func linkOldCommand(self string) error {
	if filepath.Base(self) != "hagos" {
		return nil
	}
	old := filepath.Join(filepath.Dir(self), oldName)
	info, err := os.Lstat(old)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || info.IsDir() {
		return nil
	}
	// A new link next to it, then rename over: agentctl is never missing.
	tmp := old + ".link"
	_ = os.Remove(tmp)
	if err := os.Symlink("hagos", tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, old); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("could not make %s a link to hagos: %w", config.Tilde(old), err)
	}
	return nil
}
