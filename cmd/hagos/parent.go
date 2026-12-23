package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/workstream"
)

// Parent agents (#144): an agent splits a big task, starts children with
// Hagos, waits for them with hagos wait, and joins the work. A start
// from inside an agent's worktree is a child of that agent: it gets the
// labels parent=<the worktree> and parent_repo=<its repo>, and limits keep
// a parent from starting without end. gc keeps a parent while it has
// children.

const (
	parentLabel = "parent"
	// The parent's repo, as git.OwnerName: two repos can have a worktree
	// with the same name. Older work does not have it.
	parentRepoLabel = "parent_repo"
	// The agent's env: its repo, its own parent, and its autonomy, for the
	// starts it makes.
	worktreeRepoEnv = "HAGOS_WORKTREE_REPO"
	parentEnv       = "HAGOS_PARENT"
	autonomyEnv     = "HAGOS_AUTONOMY"
	maxChildrenEnv  = "HAGOS_MAX_CHILDREN"
	// A child that started this long ago may still be starting: its row
	// shows no agent or idle until its first turn.
	childSettle = 2 * time.Minute
)

// parentName is the worktree of the agent this runs in, or "": the agent's
// tab only, not the shell tab next to it, where you work.
func parentName() string {
	if config.Getenv(agentEnvVar) == "" {
		return ""
	}
	return config.Getenv("HAGOS_WORKTREE")
}

// isStart tells whether args start new work, not a command.
func isStart(o options) bool {
	return len(o.args) == 0 || !(subcommands[o.args[0]] || strings.HasPrefix(o.args[0], "__"))
}

// childArgs are argv for a start made inside an agent's worktree: with
// the labels parent=<that worktree> and parent_repo=<its repo>, unless it
// has a parent label, and no more autonomy than the agent has. A child
// cannot start children. argv is as it was outside an agent.
func childArgs(argv []string, o options) ([]string, error) {
	if !childStart(argv, o) {
		return argv, nil
	}
	if p := config.Getenv(parentEnv); p != "" {
		return nil, fmt.Errorf("this agent was started by %s, and a child agent starts no agents of its own: do the work here, or tell %s what to split", p, p)
	}
	if name := adoptedBy(); name != "" {
		return nil, fmt.Errorf("this work is a piece of the workstream %s, and a piece starts no agents of its own: do the work here, or tell the lead what to split", name)
	}
	var extra []string
	if o.labels[parentLabel] == "" {
		extra = append(extra, "--label="+parentLabel+"="+parentName())
		if repo := config.Getenv(worktreeRepoEnv); repo != "" { // not in an agent an older Hagos started
			extra = append(extra, "--label="+parentRepoLabel+"="+repo)
		}
	}
	if level := config.Getenv(autonomyEnv); level != "" && !o.here {
		own, _ := o.set["autonomy"].(string)
		switch {
		case own == "":
			extra = append(extra, "-c", "autonomy="+level) // -c only lowers it
		case config.AutonomyRank(own) > config.AutonomyRank(level):
			return nil, fmt.Errorf("-c autonomy=%s: a child gets no more autonomy than its parent (%s)", own, level)
		}
	}
	if leadName() != "" {
		more, err := pieceArgs(o)
		if err != nil {
			return nil, err
		}
		extra = append(extra, more...)
	}
	return append(extra, argv...), nil
}

// adoptedBy is the workstream that took over the work this agent does, as
// long as it runs. The agent started before that, so its env does not say it
// has a parent. It may stand in another folder, so its worktree is found by
// what its env does say: in the repos of the workstreams, which may be outside
// repos_dirs, and in all known repos.
func adoptedBy() string {
	me := parentName()
	if me == "" {
		return ""
	}
	db, err := workstream.DB()
	if err != nil {
		return ""
	}
	running, err := workstream.List(db, false)
	if err != nil || len(running) == 0 {
		return "" // the usual case, without a look at all repos
	}

	var primaries []string
	add := func(path string) {
		if path != "" && !slices.Contains(primaries, path) { // "": only another machine has it
			primaries = append(primaries, path)
		}
	}
	for _, w := range running {
		for _, r := range w.Repos {
			add(r.Path)
		}
	}
	cfg, _ := config.Load(nil)
	for _, kr := range config.KnownRepos(cfg) {
		add(kr.Path)
	}

	repo := config.Getenv(worktreeRepoEnv) // "" in an agent an older Hagos started
	for _, primary := range primaries {
		if repo != "" && git.OwnerName(primary) != repo {
			continue
		}
		wts, _ := (&git.Repo{Primary: primary}).Worktrees()
		for _, wt := range wts {
			if filepath.Base(wt.Path) != me {
				continue
			}
			task := readTaskJSON(wt.Path)
			if task == nil {
				continue
			}
			name := task.Labels[workstreamLabel]
			if slices.ContainsFunc(running, func(w workstream.Workstream) bool { return w.Name == name }) {
				return name
			}
		}
	}
	return ""
}

// childStart tells whether argv, run in an agent's tab, starts a child:
// new work, not a command, the usage or the version.
func childStart(argv []string, o options) bool {
	return parentName() != "" && len(argv) > 0 && !o.help && !o.version && isStart(o) &&
		!(len(o.args) > 0 && o.args[0] == "version")
}

// childEnv is what an agent gets for the starts it makes.
func (a *app) childEnv(env map[string]string, task Task) {
	if p := task.Labels[parentLabel]; p != "" {
		env[parentEnv] = p
	}
	if a.r != nil {
		env[worktreeRepoEnv] = git.OwnerName(a.r.Primary)
	}
	env[autonomyEnv] = a.cfg.AutonomyLevel()
	env[maxChildrenEnv] = strconv.Itoa(a.cfg.MaxChildren)

	// A lead's own level (local, as it has nothing to ship) is not its
	// pieces': they follow their repo, and the workstream when that is lower.
	if lead := task.Labels[workstreamLeadLabel]; lead != "" {
		env[workstreamEnv] = lead
		if db, err := workstream.DB(); err == nil { // else local: too little is the safe side
			if w, err := workstream.Get(db, lead); err == nil {
				env[autonomyEnv] = w.Autonomy
			}
		}
	}
}

// checkChildren refuses a start from inside an agent that has
// max_children children already: live worktrees and queued starts. It is a
// guard against an agent that starts without end, not a hard limit: two
// starts at the same moment both see the same count.
func (a *app) checkChildren(argv []string) error {
	if !childStart(argv, a.o) || leadName() != "" { // a lead has its own limit (pieceGate)
		return nil
	}
	return a.childRoom(parentName(), 1)
}

// childRoom refuses adding more children to agent me when that takes it
// over its max_children: live worktrees and queued starts.
func (a *app) childRoom(me string, adding int) error {
	// The parent's limit, from when it started: its worktree's own config
	// or -c cannot raise it.
	limit := a.cfg.MaxChildren
	if n, err := strconv.Atoi(config.Getenv(maxChildrenEnv)); err == nil && n < limit {
		limit = n
	}
	if limit <= 0 {
		return fmt.Errorf("%s may start no child agents (max_children = 0)", me)
	}
	rows, _, _ := rowsOf(a)
	mine := map[string]string{parentLabel: me}
	var kids []string
	for _, r := range rows {
		if r.IsWorktree && hasLabels(r.Task, mine) {
			kids = append(kids, r.Name)
		}
	}
	if q, err := loadQueue(); err == nil {
		for _, it := range q.Items {
			if it.Failed == "" && queuedWith(it.Args, mine) {
				kids = append(kids, "queued "+it.displayTask())
			}
		}
	}
	if len(kids)+adding > limit {
		if len(kids) == 0 {
			return fmt.Errorf("%s may start %d child agents (max_children = %d), not %d", me, limit, limit, adding)
		}
		return fmt.Errorf("%s has %d child agents already (max_children = %d): %s. Wait for them (hagos wait --label %s=%s) and remove the ones that are done first",
			me, len(kids), limit, strings.Join(kids, ", "), parentLabel, me)
	}
	return nil
}

// rowsOf are the rows of list --all, of this machine and the others, and
// the machines that did not answer.
var rowsOf = func(a *app) ([]fleet.ListRow, []string, error) {
	others := fleet.RemoteMachines(a.cfg)
	done := make(chan []fleet.MachineResult[[]fleet.ListRow], 1)
	go func() { done <- fleet.RowsOf(others, 6*time.Second) }()
	rows, err := a.listRows(true)
	var silent []string
	for _, res := range <-done {
		if res.Err != nil {
			silent = append(silent, res.Machine.Name)
			continue
		}
		for _, r := range res.Val {
			r.Machine = res.Machine.Name
			rows = append(rows, r)
		}
	}
	return rows, silent, err
}

// withLabels are the rows started with all of labels.
func withLabels(rows []fleet.ListRow, labels map[string]string) []fleet.ListRow {
	if len(labels) == 0 {
		return rows
	}
	return slices.DeleteFunc(rows, func(r fleet.ListRow) bool { return !hasLabels(r.Task, labels) })
}

// hasLabels tells whether r was started with all of labels.
func hasLabels(task *fleet.EventTask, labels map[string]string) bool {
	for k, v := range labels {
		if task == nil || task.Labels[k] != v {
			return false
		}
	}
	return true
}

// stillWorking tells whether the agent of r still works on its own: it
// works, or it started a moment ago and has not had its first turn, or
// this wait has not seen it work yet and it is young. Done and blocked
// (waits for an answer) end it.
func stillWorking(r fleet.ListRow, sawWorking bool, now time.Time) bool {
	switch r.Status {
	case "working", "starting":
		return true
	case "done", "blocked":
		return false
	}
	young := r.StartedAt != nil && now.Sub(*r.StartedAt) < childSettle
	return young && !sawWorking
}

const waitUsage = "usage: hagos wait --label key=value [--label ...] [--timeout 2h] [-o json]"

// waitCmd is hagos wait: until no agent with the labels works any
// more (each is done, waits for an answer, or is gone), and none is
// queued. Then it lists them. A piece in the queue that waits for another
// piece does not count: its turn may come days from now.
func (a *app) waitCmd(args []string) error {
	if len(args) > 0 || len(a.o.labels) == 0 {
		return errors.New(waitUsage)
	}
	if a.o.output != "" && a.o.output != "json" {
		return fmt.Errorf("unknown output format %q (supported: json)", a.o.output)
	}
	timeout := 2 * time.Hour
	if a.o.timeout != "" {
		d, err := time.ParseDuration(a.o.timeout)
		if err != nil || d <= 0 {
			return fmt.Errorf("--timeout %q: give a duration like 30m or 2h", a.o.timeout)
		}
		timeout = d
	}
	end := time.Now().Add(timeout)
	last := ""
	sawWorking := map[string]bool{}
	hadSome := map[string]bool{} // machines this wait saw some of them on
	warned := map[string]bool{}
	for {
		rows, silent, err := rowsOf(a)
		if err != nil {
			return err
		}
		var mine []fleet.ListRow
		var working []string
		for _, r := range rows {
			if r.IsWorktree && hasLabels(r.Task, a.o.labels) {
				mine = append(mine, r)
				hadSome[r.Machine] = true
				key := r.Machine + "|" + r.Name
				if r.Status == "working" {
					sawWorking[key] = true
				}
				if stillWorking(r, sawWorking[key], time.Now()) {
					working = append(working, r.Name)
				}
			}
		}
		// A machine that does not answer is waited for only when it had
		// some of them: in this wait, or in the rows the hub last got from
		// it. Work is placed on machines that answer, so others have none,
		// unless they went away after the start.
		for _, m := range silent {
			switch {
			case hadSome[m] || cachedWorking(m, a.o.labels):
				working = append(working, m+" (did not answer, and had some of them)")
			case !warned[m]:
				fmt.Fprintf(os.Stderr, "warning: %s did not answer; work there is not shown\n", m)
				warned[m] = true
			}
		}
		var later []string
		if q, err := loadQueue(); err == nil {
			for _, it := range q.Items {
				switch {
				case it.Failed != "" || !queuedWith(it.Args, a.o.labels):
				case strings.HasPrefix(it.Waits, untilPrefix):
					later = append(later, fmt.Sprintf("#%d waits %s", it.ID, it.Waits))
				default:
					working = append(working, "queued: "+it.displayTask())
				}
			}
		}
		if len(mine) == 0 && len(working) == 0 && len(later) == 0 {
			return fmt.Errorf("no work with %s (hagos list -o json shows the labels)", labelText(a.o.labels))
		}
		if len(working) == 0 {
			for _, line := range later {
				fmt.Fprintln(os.Stderr, "not waited for: "+line)
			}
			return printWaited(mine, a.o.output == "json")
		}
		if now := strings.Join(working, ", "); now != last {
			fmt.Fprintf(os.Stderr, "%s  waiting for %s\n", time.Now().Format("15:04:05"), now)
			last = now
		}
		if time.Now().After(end) {
			return fmt.Errorf("still working after %s: %s (run hagos wait again to go on waiting)", timeout, last)
		}
		time.Sleep(waitEvery)
	}
}

var waitEvery = 15 * time.Second

// cachedWorking tells whether the rows the hub last got from machine have
// an agent with labels that still worked then.
func cachedWorking(machine string, labels map[string]string) bool {
	for _, r := range fleet.CachedRows(machine) {
		if r.IsWorktree && hasLabels(r.Task, labels) && stillWorking(r, false, time.Now()) {
			return true
		}
	}
	return false
}

// queuedWith tells whether queued args have all of labels.
func queuedWith(args []string, labels map[string]string) bool {
	o, err := parseArgs(args)
	if err != nil {
		return false
	}
	for k, v := range labels {
		if o.labels[k] != v {
			return false
		}
	}
	return true
}

// childWork is work an agent started: a worktree, or a start in the queue.
type childWork struct {
	name   string // the worktree, or "queued #12 (web)"
	repo   string // the folder name of the repo a worktree is in
	path   string // a worktree on this machine
	labels map[string]string
}

// allChildren is all work with a parent label: worktrees on this machine,
// those in the last rows the hub has of its other machines (it asks none of
// them), and starts in the queue that did not fail. With an error the list
// can miss some.
func (a *app) allChildren() ([]childWork, error) {
	var all []childWork
	var errs []error
	add := func(c childWork) {
		if c.labels[parentLabel] != "" {
			all = append(all, c)
		}
	}

	// The queue first: a start that leaves it meanwhile has its worktree
	// by then.
	q, err := loadQueue()
	if err != nil {
		errs = append(errs, fmt.Errorf("the queue: %w", err))
	} else {
		for _, it := range q.Items {
			if it.Failed != "" {
				continue
			}
			add(childWork{name: fmt.Sprintf("queued #%d (%s)", it.ID, it.Repo), labels: it.labels()})
		}
	}

	repos := config.KnownRepos(a.cfg)
	if a.r != nil && !slices.ContainsFunc(repos, func(kr config.KnownRepo) bool { return config.SamePath(kr.Path, a.r.Primary) }) {
		repos = append(repos, config.KnownRepo{Name: a.r.Name, Path: a.r.Primary})
	}
	for _, kr := range repos {
		if !hasWorktrees(kr.Path) {
			continue
		}
		r := &git.Repo{Checkout: kr.Path, Primary: kr.Path, Name: kr.Name}
		wts, err := r.Worktrees()
		if err != nil {
			errs = append(errs, fmt.Errorf("the worktrees of %s: %w", r.Name, err))
			continue
		}
		for _, wt := range wts {
			if config.SamePath(wt.Path, r.Primary) {
				continue
			}
			if task := readTaskJSON(wt.Path); task != nil {
				add(childWork{name: filepath.Base(wt.Path), repo: r.Name, path: wt.Path, labels: task.Labels})
			}
		}
	}

	for _, m := range fleet.RemoteMachines(a.cfg) {
		rows, err := fleet.ReadCachedRows(m.Name)
		if err != nil {
			errs = append(errs, fmt.Errorf("the last rows of %s: %w", m.Name, err))
			continue
		}
		seen := map[string]bool{} // a worktree with two agents has two rows
		for _, r := range rows {
			if !r.IsWorktree || r.Task == nil || seen[r.Path] {
				continue
			}
			seen[r.Path] = true
			add(childWork{name: r.Name + "@" + m.Name, repo: r.Repo, labels: r.Task.Labels})
		}
	}
	return all, errors.Join(errs...)
}

// hasWorktrees says if the main checkout primary can have linked worktrees.
// It does not run git: most repos have none, and to ask git in all of them
// makes destroy wait a second or two.
func hasWorktrees(primary string) bool {
	info, err := os.Stat(filepath.Join(primary, ".git"))
	if err != nil {
		return false // no repo (any more)
	}
	return !info.IsDir() || config.DirExists(filepath.Join(primary, ".git", "worktrees"))
}

// childrenOf names the ones of all that the agent in t started: with their
// repo when it is another one than t's.
func childrenOf(t *target, all []childWork) []string {
	me, repo := filepath.Base(t.path), git.OwnerName(t.repo.Primary)

	// Without parent_repo (older work) the name is all there is. A fanout
	// often gives its children the parent's own name, so a worktree whose
	// parent has its name is one of them, not the parent of the others.
	// Else they would keep each other for good.
	byName := true
	if task := readTaskJSON(t.path); task != nil && task.Labels[parentLabel] == me {
		byName = false
	}

	var names []string
	for _, c := range all {
		if c.labels[parentLabel] != me || (c.path != "" && config.SamePath(c.path, t.path)) {
			continue
		}
		if r := c.labels[parentRepoLabel]; (r == "" && !byName) || (r != "" && !strings.EqualFold(r, repo)) {
			continue
		}
		name := c.name
		if c.repo != "" && c.repo != t.repo.Name {
			name = c.repo + "/" + name
		}
		names = append(names, name)
	}
	return names
}

// childrenText is "2 of its children still work: a, b".
func childrenText(names []string, one, more string) string {
	verb := more
	if len(names) == 1 {
		verb = one
	}
	return fmt.Sprintf("%d of its children %s: %s", len(names), verb, strings.Join(names, ", "))
}

func labelText(labels map[string]string) string {
	var parts []string
	for _, k := range config.SortedKeys(labels) {
		parts = append(parts, k+"="+labels[k])
	}
	return strings.Join(parts, " ")
}

func printWaited(rows []fleet.ListRow, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(os.Stdout).Encode(rows)
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSTATUS\tBRANCH\tPR")
	for _, r := range rows {
		name, pr := r.Name, "-"
		if r.Machine != "" && r.Machine != fleet.LocalName() {
			name += "@" + r.Machine
		}
		if r.PR != nil {
			pr = r.PR.URL
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", name, r.Status, r.Branch, pr)
	}
	return tw.Flush()
}

// treeOrder puts each child right after its parent, named "└ child". A
// child whose parent is not in rows stays where it is.
func treeOrder(rows []fleet.ListRow) []fleet.ListRow {
	key := func(r fleet.ListRow) string { return r.Machine + "|" + r.Name }
	names := map[string]bool{}
	for _, r := range rows {
		names[r.Name] = true
	}
	parentOf := func(r fleet.ListRow) string {
		if r.Task == nil {
			return ""
		}
		if p := r.Task.Labels[parentLabel]; p != "" && p != r.Name && names[p] {
			return p
		}
		return ""
	}
	kids := map[string][]fleet.ListRow{}
	for _, r := range rows {
		if p := parentOf(r); p != "" {
			kids[p] = append(kids[p], r)
		}
	}
	out := make([]fleet.ListRow, 0, len(rows))
	placed := map[string]bool{}
	for _, r := range rows {
		if parentOf(r) != "" || placed[key(r)] {
			continue
		}
		out = append(out, r)
		placed[key(r)] = true
		for _, k := range kids[r.Name] {
			if !placed[key(k)] {
				placed[key(k)] = true
				k.Name = "└ " + k.Name
				out = append(out, k)
			}
		}
	}
	for _, r := range rows { // a child of a child: as it is
		if !placed[key(r)] {
			out = append(out, r)
		}
	}
	return out
}
