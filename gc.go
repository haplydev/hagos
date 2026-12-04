package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/git"
	"github.com/hanse/agentctl/internal/loop"
)

// gcItem is a worktree gc found, with why it can go (or why it stays).
type gcItem struct {
	t      *target
	reason string
}

// gc removes worktrees whose work is finished: the PR was merged or closed,
// or the branch is gone on origin. It also offers worktrees where nothing
// was ever done, and loop reports you have read (unread ones stay). It
// never touches uncommitted changes or a busy agent, and asks before
// removing anything.
func (a *app) gc() error {
	remove, keep := a.gcPlan(nil)
	if len(remove) == 0 && len(keep) == 0 {
		fmt.Println("Nothing to clean up.")
		return nil
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	if len(remove) > 0 {
		fmt.Fprintln(tw, "REMOVE\tREPO\tWHY")
		for _, it := range remove {
			fmt.Fprintf(tw, "%s\t%s\t%s\n", filepath.Base(it.t.path), it.t.repo.Name, it.reason)
		}
	}
	if len(keep) > 0 {
		fmt.Fprintln(tw, "KEEP\tREPO\tWHY")
		for _, it := range keep {
			fmt.Fprintf(tw, "%s\t%s\t%s\n", filepath.Base(it.t.path), it.t.repo.Name, it.reason)
		}
	}
	tw.Flush()
	if len(remove) == 0 || a.o.dryRun {
		return nil
	}

	if !a.o.yes {
		if !interactive() {
			return errors.New("run again with --yes to remove them")
		}
		fmt.Printf("\nRemove %d worktree(s), their branches and databases? [y/N] ", len(remove))
		var answer string
		_, _ = fmt.Scanln(&answer)
		if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
			fmt.Println("Nothing removed.")
			return nil
		}
	}
	for _, it := range remove {
		fmt.Printf("\n%s:\n", filepath.Base(it.t.path))
		if err := a.removeWorktree(it.t, false); err != nil {
			fmt.Fprintf(os.Stderr, "  could not remove: %v\n", err)
		}
	}
	return nil
}

// gcPlan finds the worktrees gc would remove, and the ones it keeps although
// their work is finished. With want, only the ones whose config it likes.
func (a *app) gcPlan(want func(config.Config) bool) (remove, keep []gcItem) {
	var repos []*git.Repo
	if a.r != nil && !a.o.all {
		repos = []*git.Repo{a.r}
	} else {
		for _, kr := range config.KnownRepos(a.cfg) {
			if r, err := git.Find(kr.Path); err == nil {
				repos = append(repos, r)
			}
		}
	}
	hasGH := false
	if _, err := exec.LookPath("gh"); err == nil {
		hasGH = true
	}
	wss, _ := a.h.Workspaces()
	agents, _ := a.h.Agents()
	cwd, _ := os.Getwd()
	loops := loop.Load()

	for _, r := range repos {
		if r.Linked() {
			r = r.PrimaryRepo() // not with the options of the worktree we are in
		}
		cfg, err := config.Load(r)
		if err != nil {
			continue
		}
		root := cfg.WorktreeRoot(r)
		wts, _ := r.Worktrees()
		fetched := false
		for _, wt := range wts {
			// Only worktrees agentctl made.
			if !strings.HasPrefix(wt.Path, root+string(os.PathSeparator)) {
				continue
			}
			// With options that do not load: the repo's config, and it stays.
			cfg, cfgErr := config.Load(r.WorktreeRepo(wt))
			if (cfgErr != nil && !config.IsWorktreeConfigError(cfgErr)) || (want != nil && !want(cfg)) {
				continue
			}
			if !fetched {
				// Learn which branches are gone on origin.
				_ = exec.Command("git", "-C", r.Primary, "fetch", "--prune", "--quiet", "origin").Run()
				fetched = true
			}
			t := &target{repo: r, cfg: cfg, path: wt.Path, branch: wt.Branch}
			for _, w := range wss {
				if w.Worktree != nil && config.SamePath(w.Worktree.CheckoutPath, wt.Path) {
					t.ws = w.WorkspaceID
				}
			}
			busy, hasAgent := false, false
			for _, ag := range agents {
				if ag.WorkspaceID == t.ws && t.ws != "" {
					hasAgent = true
					busy = busy || ag.AgentStatus == "working" || ag.AgentStatus == "blocked"
				}
			}
			reason := gcReason(t, hasGH, hasAgent)
			if run := loops.RunAt(t.path); run != nil && run.Report() {
				if run.Unread() {
					keep = append(keep, gcItem{t, "a loop report you have not read (agentctl loop show)"})
					continue
				}
				reason = "a loop report you have read"
			}
			if reason == "" {
				continue
			}
			switch {
			case config.SamePath(cwd, t.path) || strings.HasPrefix(cwd, t.path+"/"):
				keep = append(keep, gcItem{t, reason + ", but you are inside it"})
			case busy:
				keep = append(keep, gcItem{t, reason + ", but its agent is busy"})
			case cfgErr != nil:
				keep = append(keep, gcItem{t, reason + ", but its options do not load: " + cfgErr.Error()})
			case len(changedFiles(t)) > 0:
				keep = append(keep, gcItem{t, reason + ", but it has uncommitted changes"})
			default:
				remove = append(remove, gcItem{t, reason})
			}
		}
	}
	return remove, keep
}

// gcReason says why a worktree's work is finished, or "" when it is not.
func gcReason(t *target, hasGH, hasAgent bool) string {
	if t.branch == "" {
		return ""
	}
	if hasGH {
		if pr := findPR(t.path, t.branch); pr != nil {
			switch pr.State {
			case "MERGED":
				return fmt.Sprintf("PR #%d merged", pr.Number)
			case "CLOSED":
				return fmt.Sprintf("PR #%d closed", pr.Number)
			}
			return "" // an open PR means work is still going on
		}
	}
	if track, _ := git.Run(t.path, "for-each-ref", "--format=%(upstream:track)", "refs/heads/"+t.branch); strings.Contains(track, "gone") {
		return "branch deleted on origin"
	}
	// An empty worktree with an agent may just have started; only an
	// abandoned one (no agent) counts.
	ahead, _ := git.Run(t.path, "rev-list", "--count", reviewBase(t)+"..HEAD")
	if !hasAgent && (ahead == "0" || ahead == "") && len(changedFiles(t)) == 0 {
		return gcEmpty
	}
	return ""
}

const gcEmpty = "no agent, and nothing was done in it"

// --- in the watch service ---

// gcRunning: one gc at a time in the watch service (auto_gc and the phone),
// and none while one removes.
var gcRunning sync.Mutex

const (
	autoGCTick     = 1800           // watch loops (of watchInterval) between auto gc runs: 1 hour
	autoGCEmptyAge = 24 * time.Hour // how old an empty worktree must be before auto gc removes it
)

// autoGC runs gc for the repos with auto_gc, without asking. On top of what
// gc keeps, it keeps what destroy would refuse (commits that exist nowhere
// else), and an empty worktree until it is a day old, as it may just be
// starting. It runs beside the watch loop: git fetch and gh take a while.
func (a *app) autoGC() {
	if !gcRunning.TryLock() {
		return // the phone is cleaning up, or the last run still goes
	}
	go func() {
		defer gcRunning.Unlock()
		ga := &app{o: a.o, cfg: a.cfg, h: a.h} // all repos, not the one watch started in
		remove, _ := ga.gcPlan(func(c config.Config) bool { return c.AutoGC })
		var gone []string
		for _, it := range remove {
			if autoGCKeeps(it) {
				continue
			}
			fmt.Printf("%s  auto gc: removing %s (%s)\n", time.Now().Format("15:04:05"), it.t.path, it.reason)
			if err := ga.removeWorktree(it.t, false); err != nil {
				fmt.Fprintf(os.Stderr, "auto gc: could not remove %s: %v\n", it.t.path, err)
				continue
			}
			gone = append(gone, filepath.Base(it.t.path))
		}
		if len(gone) > 0 {
			notify("Cleaned up "+config.Plural(len(gone), "worktree"), strings.Join(gone, ", "), "Glass", "")
		}
	}()
}

// autoGCKeeps says if auto gc keeps a worktree that gc would remove.
func autoGCKeeps(it gcItem) bool {
	if len(lostWork(it.t, false)) > 0 {
		return true
	}
	if it.reason == gcEmpty {
		// The .git file of a linked worktree is written once, when it is made.
		st, err := os.Stat(filepath.Join(it.t.path, ".git"))
		return err != nil || time.Since(st.ModTime()) < autoGCEmptyAge
	}
	return false
}
