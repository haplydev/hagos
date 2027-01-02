package main

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/loop"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/phone"
)

// gcItem is a worktree gc found, with why it can go (or why it stays).
type gcItem struct {
	t      *target
	reason string
}

// gc removes worktrees whose work is finished: the PR was merged or closed,
// or the branch is gone on origin. It also offers worktrees where nothing
// was ever done, and loop reports you have read (unread ones stay, and ones
// with commits go when their PR ends, as other work). It never touches
// uncommitted changes, a busy agent, or one whose children (parent.go) are
// still there, and asks before removing anything.
func (a *app) gc() error {
	remove, keep := a.gcPlan(gcScope{})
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
		if err := a.removeWorktree(it.t, false, "gc: "+it.reason); err != nil {
			fmt.Fprintf(os.Stderr, "  could not remove: %v\n", err)
		}
	}
	return nil
}

// gcScope is what gcPlan looks at.
type gcScope struct {
	// want: only the worktrees whose options it likes.
	want func(config.Config) bool
	// ended: only these worktrees (by path), whose PR the watch service saw
	// merged or closed. gcPlan then neither fetches nor asks GitHub.
	ended map[string]endedPR
	// keepUnseen keeps a worktree whose agent is done but you have not seen
	// its last reply (auto gc). Without it, the reply is a note on the
	// worktree gc removes.
	keepUnseen bool
}

// endedPR is a worktree's PR that the watch service saw merged or closed,
// and the branch it was the PR of.
type endedPR struct {
	ghPR
	Branch string
}

// gcUnseen is why a finished worktree stays with auto gc: Herdr shows an
// agent as done until you have looked at it, then as idle. A reply the
// phone app showed you counts as seen too (seen.go).
const gcUnseen = "you have not seen the agent's last reply"

// gcAtOnce is how many repos, and then worktrees, gcPlan looks at side by
// side. Most of the time goes to waiting for git fetch and gh.
const gcAtOnce = 8

// gcPlan finds the worktrees gc would remove, and the ones it keeps although
// their work is finished. Both are in the order of the repos, and of the
// worktrees in each.
func (a *app) gcPlan(s gcScope) (remove, keep []gcItem) {
	// All repos first: when one is known by two paths, both fetches are over
	// before its worktrees are looked at.
	var found [][]gcCandidate
	if a.r != nil && !a.o.all {
		found = [][]gcCandidate{gcCandidates(a.r, s)}
	} else {
		known := config.KnownRepos(a.cfg)
		found = make([][]gcCandidate, len(known))
		phone.InParallel(len(known), gcAtOnce, func(i int) {
			if r, err := git.Find(known[i].Path); err == nil {
				found[i] = gcCandidates(r, s)
			}
		})
	}
	todo := slices.Concat(found...)

	look := &gcLook{a: a, keepUnseen: s.keepUnseen, loops: loop.Load()}
	_, err := exec.LookPath("gh")
	look.hasGH = err == nil
	look.wss, _ = a.h.Workspaces()
	look.agents, _ = a.h.Agents()
	look.cwd, _ = os.Getwd()
	// Once, and only when a worktree could go.
	look.children = sync.OnceValues(a.allChildren)

	type answer struct {
		reason string
		stays  bool
	}
	answers := make([]answer, len(todo))
	phone.InParallel(len(todo), gcAtOnce, func(i int) {
		answers[i].reason, answers[i].stays = look.at(todo[i])
	})

	for i, c := range todo {
		switch it := (gcItem{c.t, answers[i].reason}); {
		case it.reason == "":
		case answers[i].stays:
			keep = append(keep, it)
		default:
			remove = append(remove, it)
		}
	}
	return remove, keep
}

// gcCandidate is a worktree Hagos made that gcPlan has to look at.
type gcCandidate struct {
	t      *target
	cfgErr error    // its options do not load: t has the repo's config, and it stays
	ended  *endedPR // its PR, when the watch service saw it end
}

// gcCandidates are the worktrees of r that s asks about. Unless s knows how
// their PRs ended, it also learns which branches are gone on origin.
func gcCandidates(r *git.Repo, s gcScope) []gcCandidate {
	if r.Linked() {
		r = r.PrimaryRepo() // not with the options of the worktree we are in
	}
	cfg, err := config.Load(r)
	if err != nil {
		return nil
	}
	root := cfg.WorktreeRoot(r)
	if s.ended != nil && !anyUnder(s.ended, root) {
		return nil // none of its worktrees is asked about
	}

	var out []gcCandidate
	wts, _ := r.Worktrees()
	for _, wt := range wts {
		// Only worktrees Hagos made.
		if !strings.HasPrefix(wt.Path, root+string(os.PathSeparator)) {
			continue
		}
		var ended *endedPR
		if s.ended != nil {
			pr, ok := s.ended[wt.Path]
			if !ok || pr.Branch != wt.Branch {
				continue // on another branch since the PR was looked up
			}
			ended = &pr
		}
		cfg, err := config.Load(r.WorktreeRepo(wt))
		if (err != nil && !config.IsWorktreeConfigError(err)) || (s.want != nil && !s.want(cfg)) {
			continue
		}
		out = append(out, gcCandidate{&target{repo: r, cfg: cfg, path: wt.Path, branch: wt.Branch}, err, ended})
	}

	if len(out) > 0 && s.ended == nil {
		_, _ = git.RunCtx(r.Primary, "fetch", "--prune", "--quiet", "origin")
	}
	return out
}

// gcLook is what gcPlan reads once for all worktrees. at runs for more of
// them at the same time, so it only reads from it.
type gcLook struct {
	a          *app
	keepUnseen bool
	hasGH      bool
	wss        []mux.Workspace
	agents     []mux.Agent
	cwd        string
	loops      *loop.State
	children   func() ([]childWork, error)
}

// at says why c can go, or with stays why it does not although its work is
// finished. The reason is "" when its work goes on.
func (l *gcLook) at(c gcCandidate) (reason string, stays bool) {
	t := c.t
	for _, w := range l.wss {
		if w.Worktree != nil && config.SamePath(w.Worktree.CheckoutPath, t.path) {
			t.ws = w.WorkspaceID
		}
	}
	busy, hasAgent := false, false
	var done []mux.Agent
	for _, ag := range l.agents {
		if ag.WorkspaceID == t.ws && t.ws != "" {
			hasAgent = true
			busy = busy || ag.AgentStatus == "working" || ag.AgentStatus == "blocked"
			if ag.AgentStatus == "done" {
				done = append(done, ag)
			}
		}
	}

	if c.ended != nil {
		reason = prEndReason(c.ended.Number, c.ended.State)
	} else {
		reason = gcReason(t, l.hasGH, hasAgent)
	}
	if run := l.loops.RunAt(t.path); run != nil {
		var why string
		if reason, why = loopGCReason(t, run, reason); why != "" {
			return why, true
		}
	}
	if reason == "" {
		return "", false
	}
	if why := leadStays(t.path); why != "" {
		return reason + ", but " + why, true
	}

	// Loop runs and work a plugin started are done by themselves:
	// nobody looks at their agent, so it stays done.
	unseen := len(done) > 0 && !unattended(t.path, l.loops) && l.a.unseenReply(t.ws, done)
	all, childErr := l.children()
	kids := childrenOf(t, all)
	switch {
	case config.SamePath(l.cwd, t.path) || strings.HasPrefix(l.cwd, t.path+"/"):
		return reason + ", but you are inside it", true
	case busy:
		return reason + ", but its agent is busy", true
	case c.cfgErr != nil:
		return reason + ", but its options do not load: " + c.cfgErr.Error(), true
	case len(changedFiles(t)) > 0:
		return reason + ", but it has uncommitted changes", true
	case len(kids) > 0:
		return reason + ", but " + childrenText(kids, "still works", "still work"), true
	case childErr != nil:
		why := strings.Join(strings.Fields(childErr.Error()), " ") // one line of the table
		return reason + ", but Hagos cannot tell if its children still work: " + why, true
	case unseen && l.keepUnseen:
		return reason + ", but " + gcUnseen, true
	case unseen:
		return reason + " (" + gcUnseen + ")", false
	}
	return reason, false
}

// anyUnder says if one of the paths is in dir.
func anyUnder(paths map[string]endedPR, dir string) bool {
	for p := range paths {
		if strings.HasPrefix(p, dir+string(os.PathSeparator)) {
			return true
		}
	}
	return false
}

// unattended says if a worktree is a loop run or work that a plugin or
// auto_fix_main started (see Task.Unattended).
func unattended(path string, loops *loop.State) bool {
	if loops.RunAt(path) != nil {
		return true
	}
	task := readTaskJSON(path)
	return task != nil && (Task{Labels: task.Labels}).Unattended()
}

// unseenReply says if one of the done agents in a workspace has a reply
// you have not seen. Only Herdr tells: it turns done into idle when you
// look at the desk. Rex keeps done until the next prompt, so there it is
// never unseen, and auto gc removes as before (see seesUnseen). A reply
// the phone app showed you counts as seen too, while it is the agent's
// last one (seen.go). A reviewer does not count: you read its findings
// elsewhere, and seldom look at its tab.
func (a *app) unseenReply(ws string, done []mux.Agent) bool {
	if !seesUnseen(a.h) {
		return false
	}
	tabs, err := a.h.Tabs(ws)
	if err != nil {
		return true // cannot tell: keep it
	}
	var seen map[string]string
	for _, ag := range done {
		if slices.ContainsFunc(tabs, func(tab mux.Tab) bool { return tab.TabID == ag.TabID && tab.Label == "review" }) {
			continue
		}
		if seen == nil {
			seen = loadSeen()
		}
		if !seenOnPhone(ag, seen) {
			return true
		}
	}
	return false
}

// seesUnseen says if the backend tells a reply you have seen (idle) from
// one you have not (done). Herdr does, Rex does not.
func seesUnseen(h mux.Mux) bool {
	t, ok := h.(mux.SeenTeller)
	return ok && t.TellsSeen()
}

// attachHint says how to see the backend, or "" when there is nothing to
// run (Hagos runs in it, or it is an app).
func attachHint(h mux.Mux) string {
	if at, ok := h.(mux.Attacher); ok {
		return at.AttachHint()
	}
	return ""
}

// gcReason says why a worktree's work is finished, or "" when it is not.
func gcReason(t *target, hasGH, hasAgent bool) string {
	if t.branch == "" {
		return ""
	}
	if hasGH {
		if pr := findPR(t.path, t.branch); pr != nil {
			// An open PR means work is still going on.
			return prEndReason(pr.Number, pr.State)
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

// loopGCReason is why the worktree of a loop run is finished, or why it stays
// although it looks finished. Both are "" when work goes on. reason is what
// gcReason said, which only knows the branch that is checked out: the run can
// have a PR from another one.
func loopGCReason(t *target, run *loop.Run, reason string) (finished, stays string) {
	branchDone := reason != "" && reason != gcEmpty // its PR ended, or origin deleted it
	switch {
	case run.Unread():
		return "", "a loop report you have not read (hagos loop show)"
	case !branchDone && ownCommits(t):
		// Work, also after a report: you asked its agent for more.
		if reason == "" && run.Report() {
			return "", "a loop report you have read, but it has commits that are not merged"
		}
		return reason, ""
	}

	// It looks finished. Ask GitHub about the run's other PRs that Hagos
	// knows: the one the loop follows and the one ship last wrote. What the
	// loop knows can be some minutes old, or older when the loop is off.
	for _, url := range slices.Compact([]string{shippedPR(t.path), run.PR}) {
		number, _ := strconv.Atoi(path.Base(url))
		if url == "" || strings.HasPrefix(reason, fmt.Sprintf("PR #%d ", number)) {
			continue // none, or the one that ended
		}

		state, err := loopPRState(t.path, url)
		if err != nil {
			return "", fmt.Sprintf("Hagos cannot tell if PR #%d is still open: %s", number, strings.Join(strings.Fields(err.Error()), " "))
		}
		ended := prEndReason(number, state)
		if ended == "" {
			return "", fmt.Sprintf("PR #%d is still open, from another branch", number)
		}
		finished = cmp.Or(finished, ended)
	}

	switch {
	case branchDone:
		return reason, ""
	case finished == "" && run.Report():
		return "a loop report you have read", ""
	}
	return cmp.Or(finished, reason), ""
}

// ownCommits says if a worktree has commits that are not in what it started
// from: origin's default branch, or base in the config. When git cannot tell,
// it has: nothing is removed on a guess.
func ownCommits(t *target) bool {
	base := reviewBase(t)
	if base == "HEAD" {
		return true // found no default branch to compare with
	}

	args := []string{"rev-list", "--count", "HEAD", "^" + base}
	if t.cfg.Base != "" {
		if sha, err := git.Run(t.path, "rev-parse", "--verify", "--quiet", t.cfg.Base+"^{commit}"); err == nil {
			args = append(args, "^"+sha)
		}
	}
	n, err := git.Run(t.path, args...)
	return err != nil || n != "0"
}

// prEndReason is why a worktree whose PR has this state can go, or "" when
// the PR is still open.
func prEndReason(number int, state string) string {
	switch state {
	case "MERGED":
		return fmt.Sprintf("PR #%d merged", number)
	case "CLOSED":
		return fmt.Sprintf("PR #%d closed", number)
	}
	return ""
}

// --- in the watch service ---

// gcRunning: one gc at a time in the watch service (auto gc after a merge,
// the hourly auto gc and the phone), and none while one removes.
var gcRunning sync.Mutex

const (
	autoGCTick     = 1800           // watch loops (of watchInterval) between full auto gc runs: 1 hour
	autoGCEmptyAge = 24 * time.Hour // how old an empty worktree must be before auto gc removes it
)

// autoGC runs gc for the repos with auto_gc, without asking, beside the
// watch loop: git fetch and gh take a while. With ended, only for those
// worktrees, whose PR the watch service just saw merged or closed. It says
// if it started: not while another gc runs.
func (a *app) autoGC(ended map[string]endedPR) bool {
	if !gcRunning.TryLock() {
		return false // the phone is cleaning up, or the last run still goes
	}
	goSafe("auto gc", func() {
		defer gcRunning.Unlock()

		// A parent can have children on a machine added since the start.
		fresh := &app{o: a.o, cfg: a.freshConfig(), h: a.h}
		fresh.autoGCLocked(ended)
	})
	return true
}

// autoGCLocked is autoGC for one who holds gcRunning. On top of what gc
// keeps, it keeps what destroy would refuse (commits that exist nowhere
// else), an empty worktree until it is a day old, as it may just be
// starting, and one whose agent's last reply you have not seen.
func (a *app) autoGCLocked(ended map[string]endedPR) {
	ga := &app{o: a.o, cfg: a.cfg, h: a.h} // all repos, not the one watch started in
	remove, _ := ga.gcPlan(gcScope{want: func(c config.Config) bool { return c.AutoGC }, ended: ended, keepUnseen: true})
	var gone []string
	for _, it := range remove {
		if autoGCKeeps(it) {
			continue
		}
		fmt.Printf("%s  auto gc: removing %s (%s)\n", time.Now().Format("15:04:05"), it.t.path, it.reason)
		if err := ga.removeWorktree(it.t, false, "auto gc: "+it.reason); err != nil {
			fmt.Fprintf(os.Stderr, "auto gc: could not remove %s: %v\n", it.t.path, err)
			continue
		}
		gone = append(gone, filepath.Base(it.t.path))
	}
	if len(gone) > 0 {
		cleanedUp(gone)
	}
}

// cleanedUp tells you what auto gc removed (a variable for tests).
var cleanedUp = func(gone []string) {
	notify("Cleaned up "+config.Plural(len(gone), "worktree"), strings.Join(gone, ", "), "Glass", "")
}

// followedWorktrees are the worktrees Hagos made on this machine whose PR the
// watch asks GitHub about without a plugin that wants to know: gc has those
// auto gc may remove (auto_gc in their options), prs those whose merge
// mainWatch looks at.
func followedWorktrees(cfg config.Config) (gc, prs map[string]bool) {
	gc, prs = map[string]bool{}, map[string]bool{}
	for _, kr := range config.KnownRepos(cfg) {
		if noWorktreesIn(kr.Path) {
			continue
		}

		r, err := git.Find(kr.Path)
		if err != nil {
			continue
		}
		if r.Linked() {
			r = r.PrimaryRepo()
		}
		rc, err := config.Load(r)
		if err != nil {
			continue
		}
		root := rc.WorktreeRoot(r)
		wts, _ := r.Worktrees()
		for _, wt := range wts {
			if !strings.HasPrefix(wt.Path, root+string(os.PathSeparator)) {
				continue
			}
			// As gcPlan: the repo's options when its own do not load.
			c, err := config.Load(r.WorktreeRepo(wt))
			if err != nil && !config.IsWorktreeConfigError(err) {
				continue
			}
			if c.AutoGC {
				gc[wt.Path] = true
			}
			if watchesMain(c) {
				prs[wt.Path] = true
			}
		}
	}
	return gc, prs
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
