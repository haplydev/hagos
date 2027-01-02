package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/devenv"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/loop"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/phone"
	"github.com/haplydev/hagos/internal/usage"
)

// target is one worktree we manage, found by agent name, branch or dir.
type target struct {
	repo   *git.Repo
	cfg    config.Config
	path   string
	branch string
	ws     string // open workspace, "" when closed

	savedWork string // the ref a forced destroy saved the work in, for the archive
}

func (a *app) findWorktree(name string) (*git.Worktree, error) {
	wts, err := a.r.Worktrees()
	if err != nil {
		return nil, err
	}
	abs, _ := filepath.Abs(name)
	for _, wt := range wts {
		if wt.Branch == name || filepath.Base(wt.Path) == name || config.SamePath(wt.Path, abs) {
			return &wt, nil
		}
	}
	return nil, fmt.Errorf("no worktree matches %q (see hagos list)", name)
}

// lookWorkspacesFirst reads workspaces and agents in one mux.Look call when
// supported, falling back to Workspaces then Agents (ignoring an Agents error
// once Workspaces succeeded, as resolve and hasLocal do).
func (a *app) lookWorkspacesFirst() ([]mux.Workspace, []mux.Agent, error) {
	if look, failedLook := a.looker.Try(a.h); look != nil {
		return look.Workspaces, look.Agents, nil
	} else {
		wss, err := a.h.Workspaces()
		if err != nil {
			return nil, nil, err
		}
		a.looker.NoteFallback(a.h, failedLook)
		agents, _ := a.h.Agents()
		return wss, agents, nil
	}
}

// lookBoth reads workspaces and agents in one mux.Look call when supported,
// falling back to Workspaces and Agents separately. ok is true when both
// succeeded.
func (a *app) lookBoth() (wss []mux.Workspace, agents []mux.Agent, ok bool) {
	if look, failedLook := a.looker.Try(a.h); look != nil {
		return look.Workspaces, look.Agents, true
	} else {
		var wsErr, agErr error
		wss, wsErr = a.h.Workspaces()
		agents, agErr = a.h.Agents()
		if wsErr == nil || agErr == nil {
			a.looker.NoteFallback(a.h, failedLook)
		}
		return wss, agents, wsErr == nil && agErr == nil
	}
}

// resolve finds a worktree by live agent name or workspace label (works from
// anywhere), or by branch / dir name in the current repo.
func (a *app) resolve(name string) (*target, error) {
	wss, agents, err := a.lookWorkspacesFirst()
	if err != nil {
		return nil, err
	}
	checkout := func(wsID string) string {
		for _, w := range wss {
			if w.WorkspaceID == wsID && w.Worktree != nil {
				return w.Worktree.CheckoutPath
			}
		}
		return ""
	}

	path, err := a.resolvePath(name, wss, agents, checkout)
	if err != nil {
		return nil, err
	}

	r, err := git.Find(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	cfg, err := config.Load(r)
	if config.IsWorktreeConfigError(err) && a.anyOptions {
		fmt.Fprintf(os.Stderr, "warning: using the repo's config: %v\n", err)
		err = nil
	}
	if err != nil {
		return nil, err
	}
	t := &target{repo: r, cfg: cfg, path: r.Checkout, branch: r.Branch}
	for _, w := range wss {
		if w.Worktree != nil && config.SamePath(w.Worktree.CheckoutPath, t.path) {
			t.ws = w.WorkspaceID
		}
	}
	return t, nil
}

// listTitleMax is how long the short title of a row may be.
const listTitleMax = 80

// checkFleet refuses --fleet where it does nothing.
func (o options) checkFleet() error {
	switch {
	case !o.fleet:
		return nil
	case len(o.args) != 1 || o.args[0] != "list" && o.args[0] != "ls":
		return errors.New("--fleet is for hagos list -o json")
	case o.output != "json":
		return errors.New("--fleet goes with -o json: the table shows the other machines already")
	case o.on != "":
		return errors.New("--fleet lists every machine and --on one: pick one")
	}
	return nil
}

func (a *app) list() error {
	var wide, asJSON bool
	switch a.o.output {
	case "":
	case "wide":
		wide = true
	case "json":
		asJSON = true
	default:
		return fmt.Errorf("unknown output format %q (supported: wide, json)", a.o.output)
	}
	// The other machines' rows, from the watch service or from them, while
	// this one looks at its own.
	var remote []fleet.MachineResult[[]fleet.ListRow]
	done := make(chan struct{})
	others := []fleet.Machine{}
	if !asJSON || a.o.fleet {
		others = fleet.RemoteMachines(a.cfg)
	}
	go func() {
		remote = fleet.RowsOf(others, 6*time.Second)
		close(done)
	}()
	rows, err := a.listRows(a.o.all || len(a.o.labels) > 0)
	if err != nil {
		return err
	}
	rows = withLabels(rows, a.o.labels)
	if asJSON {
		<-done
		more, err := otherRows(remote)
		if err != nil {
			return err
		}
		rows = append(rows, withLabels(more, a.o.labels)...)
		addHubPRs(rows)
		if rows == nil {
			rows = []fleet.ListRow{}
		}
		return json.NewEncoder(os.Stdout).Encode(rows)
	}
	<-done
	var notes []string
	if len(others) > 0 {
		for i := range rows {
			rows[i].Machine = fleet.LocalName()
		}
	}
	for _, res := range remote {
		if res.Err != nil {
			cached := fleet.CachedRows(res.Machine.Name)
			note := fmt.Sprintf("%s did not answer: %v", res.Machine.Name, res.Err)
			if info, err := os.Stat(fleet.RowsCachePath(res.Machine.Name)); err == nil && len(cached) > 0 {
				note += fmt.Sprintf(" (its rows are from %s)", info.ModTime().Format("Jan 2 15:04"))
			}
			notes = append(notes, note)
			rows = append(rows, offlineRows(res.Machine.Name, cached)...)
			continue
		}
		rows = append(rows, withLabels(res.Val, a.o.labels)...)
	}
	rows = treeOrder(rows)

	fleetMode := len(others) > 0
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	// NAME is what go/dev/destroy take. AGENT is herdr's name for the agent,
	// which herdr drops when the agent in the pane exits or is replaced.
	header := "NAME\tSTATUS\tREVIEW\tCOST\tPORTS\tREPO\tBRANCH\tDESCRIPTION"
	if wide {
		header += "\tAGENT\tSLOT\tASSIGNED\tWORKSPACE\tPATH"
	}
	if fleetMode {
		header = "MACHINE\t" + header
	}
	fmt.Fprintln(tw, header)
	total, counted := 0.0, 0
	for _, r := range rows {
		line := ""
		if fleetMode {
			line = r.Machine + "\t"
		}
		desc := r.Description
		if !wide {
			desc = truncate(desc, 50)
		}
		line += strings.Join([]string{r.Name, r.Status, r.Review, r.Cost, r.Ports, r.Repo, r.Branch, desc}, "\t")
		if wide {
			line += "\t" + strings.Join([]string{r.Agent, r.Slot, r.Assigned, config.OrDash(r.Workspace), config.Tilde(r.Path)}, "\t")
		}
		fmt.Fprintln(tw, line)
		if r.CostUSD > 0 {
			total += r.CostUSD
			counted++
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if counted > 0 {
		fmt.Printf("\nCost at API prices, all sessions in each worktree: %s total\n", usage.FormatUSD(total, true))
	}
	waiting, failed := 0, 0
	queue, err := loadQueue()
	if err != nil {
		notes = append(notes, "the queue could not be read: "+err.Error())
		queue = &queueState{}
	}
	for _, it := range queue.Items {
		if it.Failed != "" {
			failed++
		} else {
			waiting++
		}
	}
	if waiting > 0 {
		notes = append(notes, fmt.Sprintf("%d queued, waiting for room (hagos queue)", waiting))
	}
	if failed > 0 {
		notes = append(notes, fmt.Sprintf("%d queued could not start (hagos queue)", failed))
	}
	if len(notes) > 0 {
		fmt.Println()
		for _, n := range notes {
			fmt.Println("! " + n)
		}
	}
	return nil
}

// offlineRows are the last known rows of a machine that did not answer.
func offlineRows(machine string, cached []fleet.ListRow) []fleet.ListRow {
	var rows []fleet.ListRow
	for _, r := range cached {
		r.Machine, r.Offline, r.Status = machine, true, "offline"
		rows = append(rows, r)
	}
	return rows
}

// otherRows are the other machines' rows for a program (list --fleet). It
// must not take a machine it knows nothing of for one without work, so that
// is an error.
func otherRows(results []fleet.MachineResult[[]fleet.ListRow]) ([]fleet.ListRow, error) {
	var rows []fleet.ListRow
	for _, res := range results {
		name := res.Machine.Name
		if res.Err == nil {
			rows = append(rows, res.Val...)
			continue
		}

		cached, err := fleet.ReadCachedRows(name)
		if err == nil {
			_, err = os.Stat(fleet.RowsCachePath(name)) // no file is no rows yet, not no work
		}
		if err != nil {
			return nil, fmt.Errorf("%s did not answer (%v), and its last rows are not known: %w", name, res.Err, err)
		}
		rows = append(rows, offlineRows(name, cached)...)
	}
	return rows, nil
}

// listRows are this machine's agents, and the worktrees without one: of the
// repo you are in, or with all of every known repo.
func (a *app) listRows(all bool) ([]fleet.ListRow, error) {
	look, err := a.looker.Look(a.h)
	if err != nil {
		return nil, err
	}
	wss, agents := look.Workspaces, look.Agents
	byID := map[string]mux.Workspace{}
	for _, w := range wss {
		byID[w.WorkspaceID] = w
	}
	// Reviewer agents live in "review" tabs; they show in the REVIEW column
	// instead of as rows of their own.
	reviewTabs := mux.ReviewTabs(look.Tabs)
	reviewing := map[string]bool{}
	for _, ag := range agents {
		if reviewTabs[ag.TabID] && (ag.AgentStatus == "working" || ag.AgentStatus == "blocked") {
			reviewing[ag.WorkspaceID] = true
		}
	}

	// Finding ports takes a few hundred ms (lsof); do it while the rest runs.
	listeningCh := make(chan map[string][]int, 1)
	go func() { listeningCh <- devenv.ListeningByDir() }()
	listeningNow := sync.OnceValue(func() map[string][]int { return <-listeningCh })
	costs := usage.LoadCostCache()
	defer costs.Save()
	var slugs sync.Map // primary checkout → func() string, its GitHub owner/name
	// The watch service asks GitHub about the PRs; asking here would make
	// list slow.
	seenPRs, _ := loadEventState()
	// row runs side by side with itself. checkout is the worktree its cost is
	// of, "" when it has none.
	row := func(ag mux.Agent, status, path, ws string) (r fleet.ListRow, checkout string) {
		r = fleet.ListRow{Name: filepath.Base(path), Status: status, Review: "-", Cost: "-", Ports: "-", Repo: "-", Branch: "-",
			Description: config.OrDash(describeWork(ag.Kind, ag.Title, path)), Agent: config.OrDash(ag.Name), Kind: ag.Kind, Slot: "-",
			Assigned: "-", Workspace: ws, Path: path, Pane: ag.PaneID, Focused: ag.Focused}
		if gr, err := git.Find(path); err == nil {
			cfg := a.cfgFor(gr)
			r.Repo, r.Branch = gr.Name, config.OrDash(gr.Branch)
			if l := loop.OfBranch(gr.Branch); l != "" {
				r.Description = strings.TrimSuffix("loop:"+l+" "+r.Description, " -")
			}
			env := devenv.ReadEnv(filepath.Join(gr.Checkout, cfg.EnvFile))
			r.Slot = config.OrDash(env[devenv.SlotVar])
			var set []string
			for _, k := range config.SortedKeys(cfg.Ports) {
				if v, ok := env[k]; ok {
					set = append(set, k+"="+v)
				}
			}
			if len(set) > 0 {
				r.Assigned = strings.Join(set, " ")
			}
			listening := listeningNow()
			// The primary checkout's folder contains every worktree, so only
			// count processes running in the checkout itself, not below it.
			web, _ := strconv.Atoi(env[cfg.WebPort])
			var inUse []int
			if gr.Checkout == gr.Primary {
				inUse = devenv.PortsIn(map[string][]int{gr.Checkout: listening[gr.Checkout]}, gr.Checkout, web)
			} else {
				inUse = devenv.PortsIn(listening, gr.Checkout, web)
			}
			if len(inUse) > 0 {
				var ps []string
				for _, p := range inUse {
					ps = append(ps, strconv.Itoa(p))
				}
				r.Ports = strings.Join(ps, " ")
			}
			r.Review = reviewState(&target{repo: gr, cfg: cfg, path: gr.Checkout, branch: gr.Branch}, reviewing[ws])
			slug, _ := slugs.LoadOrStore(gr.Primary, sync.OnceValue(func() string { return git.RepoSlug(gr.Primary) }))
			r.GitHub = slug.(func() string)()
			if r.IsWorktree = gr.Checkout != gr.Primary; r.IsWorktree {
				if t, ok := git.AgentStarted(gr.Checkout); ok {
					r.StartedAt = &t
				}
				r.Task = readTaskJSON(gr.Checkout)
				r.PR = seenPRs.listPR(fleet.LocalName(), gr.Checkout, gr.Branch)
			}
			// The primary checkout's logs are all your own sessions there,
			// not one agent's work.
			if gr.Checkout != gr.Primary {
				usd, ok := costs.WorktreeCost(gr.Checkout)
				r.Cost = usage.FormatUSD(usd, ok)
				if ok {
					r.CostUSD, checkout = usd, gr.Checkout
				}
			}
		}
		r.ReviewState, r.ReviewFindings = reviewStateOf(r.Review)
		if r.Task != nil && r.Task.Title != "" {
			r.Title = r.Task.Title
		} else if r.Description != "-" {
			r.Title = truncate(firstLine(r.Description), listTitleMax)
		}
		return r, checkout
	}

	type work struct {
		ag               mux.Agent
		status, path, ws string
	}
	var todo []work // the rows to make, in order
	seen := map[string]bool{}
	for _, ag := range agents {
		if reviewTabs[ag.TabID] {
			continue
		}
		path := ag.Cwd
		if w := byID[ag.WorkspaceID]; w.Worktree != nil {
			path = w.Worktree.CheckoutPath
		}
		seen[path] = true
		todo = append(todo, work{ag, ag.AgentStatus, path, ag.WorkspaceID})
	}

	// Worktrees that have no agent right now.
	var repos []*git.Repo
	if all {
		for _, kr := range config.KnownRepos(a.cfg) {
			if git.HasWorktrees(kr.Path) {
				repos = append(repos, &git.Repo{Checkout: kr.Path})
			}
		}
	} else if a.r != nil {
		repos = []*git.Repo{a.r}
	}

	worktrees := make([][]git.Worktree, len(repos))
	phone.InParallel(len(repos), listAtOnce, func(i int) {
		if repos[i].Primary == "" {
			// The path in the config can be a worktree, or a folder in the
			// repo: git knows the main checkout.
			r, err := git.Find(repos[i].Checkout)
			if err != nil {
				return
			}
			repos[i] = r
		}
		worktrees[i], _ = repos[i].Worktrees()
	})

	for i, r := range repos {
		for _, wt := range worktrees[i] {
			// Tools like review bots keep throwaway worktrees inside .git; skip them.
			if seen[wt.Path] || config.SamePath(wt.Path, r.Primary) || strings.Contains(wt.Path, "/.git/") {
				continue
			}
			seen[wt.Path] = true
			ws, status := "", "stopped"
			for _, w := range wss {
				if w.Worktree != nil && config.SamePath(w.Worktree.CheckoutPath, wt.Path) {
					ws, status = w.WorkspaceID, "no agent"
				}
			}
			todo = append(todo, work{mux.Agent{}, status, wt.Path, ws})
		}
	}
	if len(todo) == 0 {
		return nil, nil
	}

	// Each row starts about six git processes, one after the other.
	rows, checkouts := make([]fleet.ListRow, len(todo)), make([]string, len(todo))
	phone.InParallel(len(todo), listAtOnce, func(i int) {
		w := todo[i]
		rows[i], checkouts[i] = row(w.ag, w.status, w.path, w.ws)
	})

	// Two agents in one worktree: its cost counts once, in the first row.
	counted := map[string]bool{}
	for i, checkout := range checkouts {
		if checkout != "" && counted[checkout] {
			rows[i].CostUSD = 0
		}
		counted[checkout] = true
	}
	return rows, nil
}

// listAtOnce is how many worktrees (or repos) listRows looks at side by side.
const listAtOnce = 4

func (a *app) cfgFor(r *git.Repo) config.Config {
	if a.r != nil && a.r.Primary == r.Primary && a.r.Checkout == r.Checkout {
		return a.cfg
	}
	if cfg, err := config.Load(r); err == nil || config.IsWorktreeConfigError(err) {
		return cfg
	}
	return config.Default()
}

func (a *app) goTo(args []string) error {
	if len(args) == 0 {
		name, err := a.pickWorktree("go")
		if err != nil {
			return err
		}
		args = []string{name}
	}
	if len(args) != 1 {
		return errors.New("usage: hagos go <agent|branch>")
	}
	t, err := a.resolve(args[0])
	if err != nil {
		return err
	}
	if t.ws == "" {
		opened, err := a.h.WorktreeOpen(t.repo.Primary, t.path, filepath.Base(t.path))
		if err != nil {
			return err
		}
		t.ws = opened.Workspace.WorkspaceID
	}
	tab := ""
	agents, _ := a.h.Agents()
	for _, ag := range agents {
		if ag.WorkspaceID == t.ws {
			tab = ag.TabID
			break
		}
	}
	if err := a.h.Focus(t.ws, tab); err != nil {
		return err
	}
	loop.MarkReadAt(t.path)
	switch {
	case fleet.IsNode():
		fmt.Printf("Focused %s on %s.\n", filepath.Base(t.path), fleet.LocalName())
	case attachHint(a.h) != "":
		fmt.Printf("Focused workspace %s. %s\n", t.ws, attachHint(a.h))
	}
	return nil
}

// destroy stops the agent (by closing its workspace), runs teardown,
// removes the worktree and deletes the branch. Without --force it refuses
// when work would be lost; with it, it saves that work in a ref first. The
// agents this one started go on, and it says which.
func (a *app) destroy(args []string) error {
	// Run by destroyLater: give the agent that asked a moment to answer.
	if d, err := time.ParseDuration(config.Getenv("HAGOS_DESTROY_DELAY")); err == nil {
		time.Sleep(d)
	}
	if len(args) == 0 && a.r != nil && a.r.Checkout != a.r.Primary {
		args = []string{a.r.Checkout} // inside a worktree: this one
	}
	if len(args) == 0 {
		name, err := a.pickWorktree("destroy")
		if err != nil {
			return err
		}
		args = []string{name}
	}
	if len(args) != 1 {
		return errors.New("usage: hagos destroy <agent|branch> [--force] [--keep-branch]")
	}
	a.anyOptions = true
	t, err := a.resolve(args[0])
	if err != nil {
		return err
	}
	if t.path == t.repo.Primary {
		return errors.New("refusing to destroy the primary checkout")
	}
	if why := leadStays(t.path); why != "" {
		name := filepath.Base(t.path)
		return fmt.Errorf("%s stays: %s. End it with: hagos workstream end %s", name, why, name)
	}
	cwd, _ := os.Getwd()
	inside := config.SamePath(cwd, t.path) || strings.HasPrefix(cwd, t.path+"/")

	problems := lostWork(t, a.o.keepBranch)
	if len(problems) > 0 && !a.o.force {
		if config.Getenv("HAGOS_DESTROY_DELAY") != "" { // nobody is left to read the output
			notify(filepath.Base(t.path)+" was not destroyed", "It has work that would be lost: "+strings.Join(problems, "; "), "Ping", "")
		}
		return fmt.Errorf("%s has work that would be lost:\n  %s\nCommit and push it, or run again with --force (it saves the work in a ref first)",
			config.Tilde(t.path), strings.Join(problems, "\n  "))
	}
	all, err := a.allChildren()
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not look for all its children: %v\n", err)
	}
	if kids := childrenOf(t, all); len(kids) > 0 {
		fmt.Println(childrenText(kids, "goes on without it", "go on without it"))
	}
	if a.o.dryRun {
		if len(problems) > 0 {
			fmt.Printf("would save the work that would be lost in %s/%s-<time>\n", savedWorkRefs, filepath.Base(t.path))
		}
		fmt.Printf("would close workspace %s, run teardown %q, remove %s and delete branch %s\n",
			config.OrDash(t.ws), t.cfg.Teardown, t.path, config.OrDash(t.branch))
		return nil
	}
	if inside {
		// Closing the workspace would kill whoever runs this (often the agent
		// itself), and an agent's sandbox may not allow the removal at all.
		// So hand it to the watch service, or else a detached process.
		return a.destroyLater(t)
	}
	done := "Worktree, branch and workspace are gone."
	if len(problems) > 0 {
		// --force: nothing is lost for good, so a forced destroy can also be
		// asked from inside the worktree, where anything may ask it.
		ref, err := saveWork(t)
		if err != nil {
			err = fmt.Errorf("could not save the work that would be lost, so %s stays: %w", filepath.Base(t.path), err)
			if config.Getenv("HAGOS_DESTROY_DELAY") != "" {
				notify(filepath.Base(t.path)+" was not destroyed", err.Error(), "Ping", "")
			}
			return err
		}
		t.savedWork = ref
		done = fmt.Sprintf("Its work is saved; get it back with: git branch %s %s", orName(t.branch, filepath.Base(t.path)), ref)
		fmt.Printf("Saved the work in %s (kept %d days). Get it back with:\n  git -C %s branch %s %s\n",
			ref, savedWorkDays, config.Tilde(t.repo.Primary), orName(t.branch, filepath.Base(t.path)), ref)
	}
	why := "destroy"
	if a.o.force {
		why = "destroy --force"
	}
	err = a.removeWorktree(t, a.o.keepBranch, why)
	if config.Getenv("HAGOS_DESTROY_DELAY") != "" { // nobody is left to read the output
		if err != nil {
			notify(filepath.Base(t.path)+" was not destroyed", err.Error(), "Ping", "")
		} else {
			notify(filepath.Base(t.path)+" destroyed", done, "Glass", "")
		}
	}
	return err
}

func orName(branch, name string) string {
	if branch != "" {
		return branch
	}
	return name
}

// savedWorkRefs holds the work a forced destroy would have lost: one commit
// per destroy, with the worktree's files (also uncommitted and untracked, not
// ignored ones) on top of its HEAD, so unpushed commits are kept too.
const savedWorkRefs = "refs/hagos/destroyed"

// savedWorkDays: saveWork deletes saved work older than this.
const savedWorkDays = 30

// saveWork commits everything in the worktree to a new ref under
// savedWorkRefs in the repo, without touching the worktree, and returns the
// ref.
func saveWork(t *target) (string, error) {
	index := filepath.Join(os.TempDir(), fmt.Sprintf("hagos-save-%d.index", os.Getpid()))
	defer os.Remove(index)
	gitIndex := func(args ...string) (string, error) {
		cmd := exec.Command("git", append([]string{"-C", t.path}, args...)...)
		// Hagos makes the commit, and git may not know the user (a VM, CI).
		cmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+index,
			"GIT_AUTHOR_NAME=Hagos", "GIT_AUTHOR_EMAIL=Hagos@localhost",
			"GIT_COMMITTER_NAME=Hagos", "GIT_COMMITTER_EMAIL=Hagos@localhost")
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(string(out)))
		}
		return strings.TrimSpace(string(out)), nil
	}
	if _, err := gitIndex("read-tree", "HEAD"); err != nil {
		return "", err
	}
	// Not with ":!/.hagos" in add: git refuses that when .hagos is
	// ignored (in a global gitignore, say), so it is taken out after.
	if _, err := gitIndex("add", "-A", "--", ":/"); err != nil {
		return "", err
	}
	if _, err := gitIndex("rm", "-r", "-q", "--cached", "--ignore-unmatch", "--", ":/.hagos"); err != nil {
		return "", err
	}
	tree, err := gitIndex("write-tree")
	if err != nil {
		return "", err
	}
	name := filepath.Base(t.path)
	commit, err := gitIndex("commit-tree", tree, "-p", "HEAD", "-m",
		fmt.Sprintf("hagos: work in %s (%s) when it was destroyed", name, config.OrDash(t.branch)))
	if err != nil {
		return "", err
	}
	ref := fmt.Sprintf("%s/%s-%s", savedWorkRefs, name, time.Now().Format("20060102-150405"))
	if _, err := git.Run(t.repo.Primary, "update-ref", ref, commit); err != nil {
		return "", err
	}
	pruneSavedWork(t.repo.Primary)
	return ref, nil
}

// oldSavedWorkRefs is savedWorkRefs from before the rename (agentctl).
const oldSavedWorkRefs = "refs/agentctl/destroyed"

// pruneSavedWork deletes saved work older than savedWorkDays, also what was
// saved under the old name.
func pruneSavedWork(primary string) {
	out, _ := git.Run(primary, "for-each-ref", "--format=%(refname) %(committerdate:unix)", savedWorkRefs, oldSavedWorkRefs)
	old := time.Now().AddDate(0, 0, -savedWorkDays).Unix()
	for line := range strings.Lines(out) {
		ref, at, _ := strings.Cut(strings.TrimSpace(line), " ")
		if n, err := strconv.ParseInt(at, 10, 64); err == nil && n < old {
			_, _ = git.Run(primary, "update-ref", "-d", ref)
		}
	}
}

func destroyLogPath() string {
	_ = os.MkdirAll(config.LogDir(), 0o755)
	return filepath.Join(config.LogDir(), "hagos-destroy.log")
}

const destroyRequestFile = ".hagos/destroy"

// destroyRequestTTL (seconds): the watch service drops requests whose time is
// further off than this, like old ones checked in to a branch.
const destroyRequestTTL = 5 * 60

type destroyRequest struct {
	NotBefore  int64 `json:"not_before"` // unix seconds: time for the agent to answer
	KeepBranch bool  `json:"keep_branch"`
	Force      bool  `json:"force"` // safe: destroy saves the work first
}

func (a *app) destroyLater(t *target) error {
	name := filepath.Base(t.path)
	branch := "and its branch " + t.branch
	if a.o.keepBranch || t.branch == "" {
		branch = "(the branch stays)"
	}
	done := fmt.Sprintf("%s will be destroyed in about 8 seconds: its workspace closes (this session too), teardown runs, and the worktree is removed %s.\n", name, branch)

	// The watch service runs outside any sandbox; a request file inside the
	// worktree is something even a sandboxed agent may write. The service
	// checks for lost work again, and a forced destroy saves it first.
	// The service has the backend of the config. When this workspace is in
	// another one (HAGOS_BACKEND), the service would not see it, so it is
	// not asked then.
	if a.h.Name() == mux.Backend(a.cfg.Backend, "").Name() && watchServiceRunning() {
		req, _ := json.Marshal(destroyRequest{NotBefore: time.Now().Add(8 * time.Second).Unix(), KeepBranch: a.o.keepBranch, Force: a.o.force})
		if err := git.WriteIn(t.path, destroyRequestFile, req, 0o644); err == nil {
			fmt.Print(done)
			return nil
		}
	}

	self, err := os.Executable()
	if err != nil {
		return err
	}
	args := []string{"destroy", t.path} // checks again after the delay
	if a.o.force {
		args = append(args, "--force")
	}
	if a.o.keepBranch {
		args = append(args, "--keep-branch")
	}
	if a.o.session != "" {
		args = append(args, "--session", a.o.session)
	}
	if err := startDestroy(self, t.repo.Primary, args, "8s"); err != nil {
		return fmt.Errorf("could not start the removal (a sandbox?): %w. Start the watch service (hagos watch --install) or run hagos destroy %s outside the sandbox", err, name)
	}
	fmt.Print(done)
	return nil
}

// startDestroy runs `hagos destroy ...` detached, from dir, after delay.
func startDestroy(self, dir string, args []string, delay string) error {
	log, err := os.OpenFile(destroyLogPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer log.Close()
	fmt.Fprintf(log, "\n%s  destroy %s\n", time.Now().Format("2006-01-02 15:04:05"), strings.Join(args[1:], " "))
	cmd := exec.Command(self, args...)
	cmd.Dir = dir // outside the worktree, so nothing there holds it
	cmd.Env = append(os.Environ(), "HAGOS_DESTROY_DELAY="+delay)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // survives the workspace closing
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// removeWorktree stops everything in a worktree, saves it in the archive,
// runs teardown, removes it and (unless keepBranch) deletes its branch.
// Callers check for lost work. why goes in the archive: destroy, gc: ...
func (a *app) removeWorktree(t *target, keepBranch bool, why string) error {
	// First, so a share Tailscale does not turn off stops the destroy before
	// anything is gone: the share's record stays, and the next try turns it
	// off. Destroyed anyway, the port could serve the next program on it.
	// --force goes on (Tailscale stopped or logged out): the record in the
	// state folder stays, and the watch turns the share off later.
	if shared, err := stopSharing(t.path); err != nil {
		if !a.o.force {
			return fmt.Errorf("%s is still shared, so it is not destroyed: %w. Then destroy it again, or with --force (the watch turns the share off later)", filepath.Base(t.path), err)
		}
		if err := keepLegacyShare(t.path); err != nil {
			return fmt.Errorf("%s is still shared, and its share could not be kept for later: %w", filepath.Base(t.path), err)
		}
		fmt.Fprintf(os.Stderr, "! %s is still shared (%v); destroyed anyway, and the watch turns the share off when Tailscale answers\n", filepath.Base(t.path), err)
	} else if shared {
		fmt.Printf("Stopped sharing %s on the tailnet\n", filepath.Base(t.path))
	}
	// For the archive, while the workspace is open: the agent's kind, and
	// the workspace label, which names the issue of an older worktree.
	kind, issue := t.cfg.Kind(), a.issueOf(t)
	if t.ws != "" {
		if ag := a.authorAgent(t, ""); ag != nil {
			kind = ag.Kind
		}
	}
	// Close the workspace first so the agent and dev servers stop before
	// teardown drops their database.
	if t.ws != "" {
		if err := a.h.WorkspaceClose(t.ws); err != nil {
			return err
		}
		fmt.Printf("Stopped agent and closed workspace %s\n", t.ws)
	}

	// Some dev servers (Caddy) leave the terminal's process group and survive
	// the workspace closing. Stop whatever still runs inside the worktree,
	// except shared daemons other agents use (see sharedDaemon).
	stopped, spared, stopErr := devenv.StopProcessesIn(t.path)
	if stopErr != nil {
		fmt.Fprintf(os.Stderr, "warning: %v\n", stopErr)
	}
	if stopped > 0 {
		fmt.Printf("Stopped %d leftover process(es) running in the worktree\n", stopped)
	}
	if spared > 0 {
		fmt.Printf("Left %d process(es) of the shared Codex app-server running: agents in other worktrees use it\n", spared)
	}

	// Now that the agent has stopped, so its last files are written. A
	// failed archive does not stop the removal: the work itself is safe
	// (callers check for lost work), only the record is missing.
	archive := ""
	if config.DirExists(t.path) {
		var err error
		if archive, err = archiveWorktree(t, kind, issue, why); err != nil {
			fmt.Fprintf(os.Stderr, "warning: could not save it in the archive: %v\n", err)
		} else {
			fmt.Printf("Saved its record in %s\n", config.Tilde(archive))
		}
	}
	err := a.removeFiles(t, keepBranch)
	if err != nil && archive != "" && config.DirExists(t.path) {
		// Still there, so a later destroy or gc archives it again.
		_ = os.RemoveAll(archive)
	}
	if !config.DirExists(t.path) {
		if perr := a.pieceRemoved(t.path); perr != nil {
			fmt.Fprintf(os.Stderr, "warning: %v\n", perr)
		}
	}
	return err
}

// removeFiles is the part of removeWorktree after the archive.
func (a *app) removeFiles(t *target, keepBranch bool) error {

	if len(t.cfg.Teardown) > 0 && config.DirExists(t.path) {
		vars := teardownVars(t)
		for _, c := range t.cfg.Teardown {
			c = config.Expand(c, vars)
			fmt.Println("$", c)
			cmd := exec.Command("sh", "-c", c)
			cmd.Dir, cmd.Stdout, cmd.Stderr = t.path, os.Stdout, os.Stderr
			if err := cmd.Run(); err != nil {
				fmt.Fprintf(os.Stderr, "warning: teardown command failed: %v\n", err)
			}
		}
	}

	trustOff(t.repo.Primary, t.path)
	loop.RunRemoved(t.path)
	if config.DirExists(t.path) {
		if _, err := git.Run(t.repo.Primary, "worktree", "remove", "--force", t.path); err != nil {
			return err
		}
	}
	_, _ = git.Run(t.repo.Primary, "worktree", "prune")
	if err := config.ForgetSettings(t.path); err != nil {
		fmt.Fprintf(os.Stderr, "warning: its options are left: %v\n", err)
	}
	fmt.Printf("Removed %s\n", config.Tilde(t.path))
	dropWip(t.path)
	releaseSteps(t.path)

	if !keepBranch && t.branch != "" {
		if _, err := git.Run(t.repo.Primary, "branch", "-D", t.branch); err != nil {
			return err
		}
		fmt.Printf("Deleted branch %s\n", t.branch)
	}
	return nil
}

// teardownVars are the placeholders for teardown commands, with the values
// of the worktree's env file that are safe to put in a shell command.
func teardownVars(t *target) map[string]string {
	env := devenv.ReadEnv(filepath.Join(t.path, t.cfg.EnvFile))
	vars := config.TemplateVars(t.repo, t.cfg, t.path, t.branch, filepath.Base(t.path))
	devenv.SetNumber(vars, "n", env[devenv.SlotVar])
	for k := range t.cfg.Ports {
		devenv.SetNumber(vars, k, env[k])
	}
	for k, v := range env {
		if devenv.ShellSafe(v) {
			vars["env."+k] = v
			continue
		}
		delete(vars, "env."+k) // the main checkout's value is not this worktree's
		if strings.Contains(strings.Join(t.cfg.Teardown, "\n"), "{env."+k+"}") {
			fmt.Fprintf(os.Stderr, "warning: not using %s from %s in teardown: %q has characters the shell would read\n", k, t.cfg.EnvFile, v)
		}
	}
	return vars
}

// lostWork lists uncommitted changes and commits that exist nowhere else.
// Files Hagos wrote itself (env file, copied files) do not count.
func lostWork(t *target, keepBranch bool) []string {
	var problems []string
	dirty := changedFiles(t)
	if len(dirty) > 0 {
		if len(dirty) > 5 {
			dirty = append(dirty[:5], "...")
		}
		problems = append(problems, fmt.Sprintf("uncommitted changes: %s", strings.Join(dirty, ", ")))
	}
	if t.branch != "" && !keepBranch {
		// Commits only this branch has: not on a remote, not on another branch.
		out, _ := git.Run(t.path, "rev-list", "--count", t.branch, "--not", "--remotes", "--exclude="+t.branch, "--branches")
		if out != "" && out != "0" {
			if p := unpushedProblem(t, out); p != "" {
				problems = append(problems, p)
			}
		}
	}
	return problems
}

// unpushedProblem describes commits that look unpushed. After a squash merge
// the branch's commits are on no remote once origin deletes the branch, but
// the PR has them: then only commits made after the PR's last one count.
func unpushedProblem(t *target, count string) string {
	msg := fmt.Sprintf("%s commit(s) on %s that are not pushed", count, t.branch)
	if _, err := exec.LookPath("gh"); err != nil {
		return msg
	}
	pr := findPR(t.path, t.branch)
	if pr == nil || pr.State != "MERGED" || pr.HeadOid == "" {
		return msg
	}
	// Fails when the PR's last commit is not here, so it was not pushed from here.
	after, err := git.Run(t.path, "rev-list", "--count", pr.HeadOid+".."+t.branch)
	switch {
	case err != nil:
		return msg
	case after == "0":
		return ""
	}
	return fmt.Sprintf("%s commit(s) on %s made after PR #%d was merged", after, t.branch, pr.Number)
}

// ownFiles are the files Hagos writes in a worktree from the config: the
// env file, copied files and [files].
func ownFiles(cfg config.Config) []string {
	out := []string{cfg.EnvFile}
	out = append(out, cfg.Copy...)
	for _, f := range config.SortedKeys(cfg.Files) {
		out = append(out, f)
	}
	return slices.DeleteFunc(out, func(f string) bool { return f == "" })
}

// changedFiles lists uncommitted changes, leaving out files Hagos wrote
// itself (env file, copied files, [files], .hagos/, and .agentctl: the old
// name, a link to .hagos that an early build of the rename left in git's
// sight, so gc took the worktree for one with work in it).
func changedFiles(t *target) []string {
	files, _ := lookChanged(context.Background(), t)
	return files
}

// lookChanged is changedFiles for when it matters that git could not tell.
func lookChanged(ctx context.Context, t *target) ([]string, error) {
	ours := map[string]bool{}
	for _, f := range ownFiles(t.cfg) {
		ours[f] = true
	}
	// Not git.Run(): it trims the output, and the leading space of " M file" matters.
	out, err := exec.CommandContext(ctx, "git", "-C", t.path, "status", "--porcelain", "-z").Output()
	if err != nil {
		return nil, err
	}

	var files []string
	entries := strings.Split(string(out), "\x00")
	for i := 0; i < len(entries); i++ {
		e := entries[i]
		if len(e) < 4 {
			continue
		}
		if e[0] == 'R' || e[0] == 'C' {
			i++ // renames and copies are followed by the old path
		}
		path := e[3:]
		if ours[path] || strings.HasPrefix(path, newWorktreeDir+"/") || path == oldWorktreeDir || strings.HasPrefix(path, oldWorktreeDir+"/") {
			continue
		}
		files = append(files, path)
	}
	return files, nil
}

// reviewState says whether a worktree needs a review: "-" (no changes),
// "needed", "reviewing", "outdated" (changed after the review), "clean" or
// "N findings".
func reviewState(t *target, reviewing bool) string {
	if t.path == t.repo.Primary {
		return "-"
	}
	if reviewing {
		return "reviewing"
	}
	base := reviewBase(t)
	ahead, _ := git.Run(t.path, "rev-list", "--count", base+"..HEAD")
	dirty := changedFiles(t)
	if (ahead == "0" || ahead == "") && len(dirty) == 0 {
		return "-"
	}
	var last time.Time
	if ahead != "0" {
		if ct, err := git.Run(t.path, "log", "-1", "--format=%ct"); err == nil {
			if sec, err := strconv.ParseInt(ct, 10, 64); err == nil {
				last = time.Unix(sec, 0)
			}
		}
	}
	for _, f := range dirty {
		if info, err := os.Stat(filepath.Join(t.path, f)); err == nil && info.ModTime().After(last) {
			last = info.ModTime()
		}
	}
	info, err := os.Stat(filepath.Join(t.path, reviewFile))
	if err != nil {
		return "needed"
	}
	if info.ModTime().Before(last) {
		return "outdated"
	}
	n, _ := countFindings(t.path)
	switch n {
	case 0:
		return "clean"
	case 1:
		return "1 finding"
	}
	return fmt.Sprintf("%d findings", n)
}

// A finding: "## 1. Title" (findingHeading), or "1. ..." in older reviews.
var (
	findingHeading = regexp.MustCompile(`^#{2,3}\s+\d+[.)]\s`)
	findingLine    = regexp.MustCompile(`^\s*\d+\.\s`)
)

// resolvePath finds the worktree a name means. It collects every match
// (herdr agent name, worktree folder or branch, in any repo) and only picks
// one when that is clear: a single match, or one in the repo you are in.
// "repo/name" (camino/browser-test) names it exactly.
func (a *app) resolvePath(name string, wss []mux.Workspace, agents []mux.Agent, checkout func(string) string) (string, error) {
	repos := config.KnownRepos(a.cfg)
	repoFilter, short := "", name
	// otherRepo/otherName: "x/name" where x is no repo in the config. It
	// can be a branch, or a worktree Herdr shows in repo x (the Mac app
	// names agents so, and they can be in any repo).
	otherRepo, otherName := "", ""
	if i := strings.Index(name, "/"); i > 0 {
		otherRepo, otherName = name[:i], name[i+1:]
		for _, kr := range repos {
			if kr.Name == name[:i] {
				repoFilter, short = kr.Name, name[i+1:]
				otherRepo, otherName = "", ""
			}
		}
	}
	repoOf := func(p string) string {
		if r, err := git.Find(p); err == nil {
			return r.Name
		}
		return ""
	}
	if abs, err := filepath.Abs(name); err == nil && (filepath.IsAbs(name) || strings.HasPrefix(name, ".")) && config.DirExists(abs) {
		return abs, nil
	}

	var found []string
	seen := map[string]bool{}
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			found = append(found, p)
		}
	}
	if repoFilter == "" {
		for _, ag := range agents {
			if ag.Name == name {
				add(config.FirstNonEmpty(checkout(ag.WorkspaceID), ag.Cwd))
			}
		}
	}
	for _, w := range wss {
		if w.Worktree == nil || !w.Worktree.IsLinked {
			continue
		}
		p := w.Worktree.CheckoutPath
		if w.Label == name || filepath.Base(p) == short ||
			otherRepo != "" && filepath.Base(p) == otherName && repoOf(p) == otherRepo {
			add(p)
		}
	}
	for _, kr := range repos {
		if repoFilter != "" && kr.Name != repoFilter {
			continue
		}
		wts, _ := (&git.Repo{Primary: kr.Path}).Worktrees()
		for _, wt := range wts {
			if strings.Contains(wt.Path, "/.git/") {
				continue
			}
			if wt.Branch == name || wt.Branch == short || filepath.Base(wt.Path) == short {
				add(wt.Path)
			}
		}
	}
	if a.r != nil {
		if wt, err := a.findWorktree(name); err == nil {
			add(wt.Path)
		}
	}

	if repoFilter != "" {
		var keep []string
		for _, p := range found {
			if repoOf(p) == repoFilter {
				keep = append(keep, p)
			}
		}
		found = keep
	}
	switch len(found) {
	case 0:
		return "", noMatchError(fmt.Sprintf("no agent or worktree matches %q (see hagos list)", name))
	case 1:
		return found[0], nil
	}
	if a.r != nil {
		var here []string
		for _, p := range found {
			if p == a.r.Primary || strings.HasPrefix(p, a.r.Primary+"/") {
				here = append(here, p)
			}
		}
		if len(here) == 1 {
			return here[0], nil
		}
	}
	var options []string
	for _, p := range found {
		options = append(options, repoOf(p)+"/"+filepath.Base(p))
	}
	if fzf, err := exec.LookPath("fzf"); err == nil && interactive() && !a.noPick {
		cmd := exec.Command(fzf, "--height=40%", "--reverse", "--prompt=which> ",
			"--header="+name+" is in more than one repo")
		cmd.Stdin, cmd.Stderr = strings.NewReader(strings.Join(options, "\n")+"\n"), os.Stderr
		if out, err := cmd.Output(); err == nil {
			picked := strings.TrimSpace(string(out))
			for i, o := range options {
				if o == picked {
					return found[i], nil
				}
			}
		}
		return "", errors.New("nothing picked")
	}
	return "", fmt.Errorf("%q matches more than one worktree: %s. Use repo/name", name, strings.Join(options, ", "))
}
