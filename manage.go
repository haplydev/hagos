package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
)

// target is one worktree we manage, found by agent name, branch or dir.
type target struct {
	repo   *Repo
	cfg    Config
	path   string
	branch string
	ws     string // open herdr workspace, "" when closed
}

func (a *app) findWorktree(name string) (*GitWorktree, error) {
	wts, err := a.r.Worktrees()
	if err != nil {
		return nil, err
	}
	abs, _ := filepath.Abs(name)
	for _, wt := range wts {
		if wt.Branch == name || filepath.Base(wt.Path) == name || samePath(wt.Path, abs) {
			return &wt, nil
		}
	}
	return nil, fmt.Errorf("no worktree matches %q (see agentctl list)", name)
}

// resolve finds a worktree by live agent name or workspace label (works from
// anywhere), or by branch / dir name in the current repo.
func (a *app) resolve(name string) (*target, error) {
	wss, err := a.h.Workspaces()
	if err != nil {
		return nil, err
	}
	agents, _ := a.h.Agents()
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

	r, err := findRepo(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	cfg, err := loadConfig(r)
	if isWorktreeConfigError(err) && a.anyOptions {
		fmt.Fprintf(os.Stderr, "warning: using the repo's config: %v\n", err)
		err = nil
	}
	if err != nil {
		return nil, err
	}
	t := &target{repo: r, cfg: cfg, path: r.Checkout, branch: r.Branch}
	for _, w := range wss {
		if w.Worktree != nil && samePath(w.Worktree.CheckoutPath, t.path) {
			t.ws = w.WorkspaceID
		}
	}
	return t, nil
}

// listRow is one line of agentctl list. -o json prints these; a hub reads
// them from its other machines.
type listRow struct {
	Machine     string  `json:"machine,omitempty"`
	Name        string  `json:"name"`
	Status      string  `json:"status"`
	Review      string  `json:"review"`
	Cost        string  `json:"cost"`
	CostUSD     float64 `json:"cost_usd,omitempty"`
	Ports       string  `json:"ports"`
	Repo        string  `json:"repo"`
	Branch      string  `json:"branch"`
	Description string  `json:"description"`
	Agent       string  `json:"agent"`
	Kind        string  `json:"kind,omitempty"`
	Slot        string  `json:"slot"`
	Assigned    string  `json:"assigned"`
	Workspace   string  `json:"workspace"`
	Path        string  `json:"path"`
	Pane        string  `json:"pane,omitempty"`
	Focused     bool    `json:"focused,omitempty"`
	Offline     bool    `json:"offline,omitempty"` // a hub's last known row of a machine that did not answer

	// The same as the columns above, as fields a program can use. Review,
	// Cost and Description stay the text the table shows.
	ReviewState    string     `json:"review_state,omitempty"`    // none, needed, reviewing, outdated, clean, findings
	ReviewFindings int        `json:"review_findings,omitempty"` // how many, when the state is findings
	IsWorktree     bool       `json:"is_worktree"`               // a worktree, not a repo's main checkout
	GitHub         string     `json:"github,omitempty"`          // owner/name
	StartedAt      *time.Time `json:"started_at,omitempty"`      // when the agent got its task
	Title          string     `json:"title,omitempty"`           // Description, short
	Task           *eventTask `json:"task,omitempty"`            // what it was started with: the whole prompt, the labels
	PR             *listPR    `json:"pr,omitempty"`              // the branch's newest PR, as the watch service last saw it
}

// listPR is a worktree's pull request in list -o json.
type listPR struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	State  string `json:"state"` // open, merged, closed
	Title  string `json:"title,omitempty"`
}

// listTitleMax is how long the short title of a row may be.
const listTitleMax = 80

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
	// Ask the other machines while this one looks at its own.
	var remote []machineResult[[]listRow]
	done := make(chan struct{})
	others := []Machine{}
	if !asJSON {
		others = remoteMachines(a.cfg)
	}
	up, down := reachable(others)
	go func() {
		remote = eachMachine(up, 6*time.Second, fetchRows)
		for _, m := range others {
			if why, ok := down[m.Name]; ok {
				remote = append(remote, machineResult[[]listRow]{m: m, err: errors.New(why + " (the watch service cannot reach it)")})
			}
		}
		close(done)
	}()
	rows, err := a.listRows(a.o.all)
	if err != nil {
		return err
	}
	if asJSON {
		if rows == nil {
			rows = []listRow{}
		}
		return json.NewEncoder(os.Stdout).Encode(rows)
	}
	<-done
	var notes []string
	if len(others) > 0 {
		for i := range rows {
			rows[i].Machine = localName()
		}
	}
	for _, res := range remote {
		if res.err != nil {
			cached := cachedRows(res.m.Name)
			note := fmt.Sprintf("%s did not answer: %v", res.m.Name, res.err)
			if info, err := os.Stat(rowsCachePath(res.m.Name)); err == nil && len(cached) > 0 {
				note += fmt.Sprintf(" (its rows are from %s)", info.ModTime().Format("Jan 2 15:04"))
			}
			notes = append(notes, note)
			for _, r := range cached {
				r.Machine, r.Offline, r.Status = res.m.Name, true, "offline"
				rows = append(rows, r)
			}
			continue
		}
		rows = append(rows, res.val...)
	}

	fleet := len(others) > 0
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	// NAME is what go/dev/destroy take. AGENT is herdr's name for the agent,
	// which herdr drops when the agent in the pane exits or is replaced.
	header := "NAME\tSTATUS\tREVIEW\tCOST\tPORTS\tREPO\tBRANCH\tDESCRIPTION"
	if wide {
		header += "\tAGENT\tSLOT\tASSIGNED\tWORKSPACE\tPATH"
	}
	if fleet {
		header = "MACHINE\t" + header
	}
	fmt.Fprintln(tw, header)
	total, counted := 0.0, 0
	for _, r := range rows {
		line := ""
		if fleet {
			line = r.Machine + "\t"
		}
		desc := r.Description
		if !wide {
			desc = truncate(desc, 50)
		}
		line += strings.Join([]string{r.Name, r.Status, r.Review, r.Cost, r.Ports, r.Repo, r.Branch, desc}, "\t")
		if wide {
			line += "\t" + strings.Join([]string{r.Agent, r.Slot, r.Assigned, orDash(r.Workspace), tilde(r.Path)}, "\t")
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
		fmt.Printf("\nCost at API prices, all Claude sessions in each worktree: %s total\n", formatUSD(total, true))
	}
	waiting, failed := 0, 0
	for _, it := range loadQueue().Items {
		if it.Failed != "" {
			failed++
		} else {
			waiting++
		}
	}
	if waiting > 0 {
		notes = append(notes, fmt.Sprintf("%d queued, waiting for room (agentctl queue)", waiting))
	}
	if failed > 0 {
		notes = append(notes, fmt.Sprintf("%d queued could not start (agentctl queue)", failed))
	}
	if len(notes) > 0 {
		fmt.Println()
		for _, n := range notes {
			fmt.Println("! " + n)
		}
	}
	return nil
}

// listRows are this machine's agents, and the worktrees without one: of the
// repo you are in, or with all of every known repo.
func (a *app) listRows(all bool) ([]listRow, error) {
	wss, err := a.h.Workspaces()
	if err != nil {
		return nil, err
	}
	agents, err := a.h.Agents()
	if err != nil {
		return nil, err
	}
	byID := map[string]Workspace{}
	for _, w := range wss {
		byID[w.WorkspaceID] = w
	}
	// Reviewer agents live in "review" tabs; they show in the REVIEW column
	// instead of as rows of their own.
	reviewTabs, reviewing := map[string]bool{}, map[string]bool{}
	for _, w := range wss {
		if w.Worktree == nil || !w.Worktree.IsLinked {
			continue
		}
		tabs, _ := a.h.Tabs(w.WorkspaceID)
		for _, tab := range tabs {
			if tab.Label == "review" {
				reviewTabs[tab.TabID] = true
			}
		}
	}
	for _, ag := range agents {
		if reviewTabs[ag.TabID] && (ag.AgentStatus == "working" || ag.AgentStatus == "blocked") {
			reviewing[ag.WorkspaceID] = true
		}
	}

	// Finding ports takes a few hundred ms (lsof); do it while the rest runs.
	listeningCh := make(chan map[string][]int, 1)
	go func() { listeningCh <- listeningByDir() }()
	var listening map[string][]int
	gotListening := false
	costs := loadCostCache()
	defer costs.save()
	counted := map[string]bool{}
	seen := map[string]bool{}
	slugs := map[string]string{} // primary checkout → GitHub owner/name
	// The watch service asks GitHub about the PRs; asking here would make
	// list slow.
	seenPRs, _ := loadEventState()
	var rows []listRow
	row := func(ag Agent, status, path, ws string) {
		r := listRow{Name: filepath.Base(path), Status: status, Review: "-", Cost: "-", Ports: "-", Repo: "-", Branch: "-",
			Description: orDash(describeWork(ag.Kind, ag.Title, path)), Agent: orDash(ag.Name), Kind: ag.Kind, Slot: "-",
			Assigned: "-", Workspace: ws, Path: path, Pane: ag.PaneID, Focused: ag.Focused}
		if gr, err := findRepo(path); err == nil {
			cfg := a.cfgFor(gr)
			r.Repo, r.Branch = gr.Name, orDash(gr.Branch)
			if loop := loopOfBranch(gr.Branch); loop != "" {
				r.Description = strings.TrimSuffix("loop:"+loop+" "+r.Description, " -")
			}
			env := readEnv(filepath.Join(gr.Checkout, cfg.EnvFile))
			r.Slot = orDash(env[slotVar])
			var set []string
			for _, k := range sortedKeys(cfg.Ports) {
				if v, ok := env[k]; ok {
					set = append(set, k+"="+v)
				}
			}
			if len(set) > 0 {
				r.Assigned = strings.Join(set, " ")
			}
			if !gotListening {
				listening, gotListening = <-listeningCh, true
			}
			// The primary checkout's folder contains every worktree, so only
			// count processes running in the checkout itself, not below it.
			web, _ := strconv.Atoi(env[cfg.WebPort])
			var inUse []int
			if gr.Checkout == gr.Primary {
				inUse = portsIn(map[string][]int{gr.Checkout: listening[gr.Checkout]}, gr.Checkout, web)
			} else {
				inUse = portsIn(listening, gr.Checkout, web)
			}
			if len(inUse) > 0 {
				var ps []string
				for _, p := range inUse {
					ps = append(ps, strconv.Itoa(p))
				}
				r.Ports = strings.Join(ps, " ")
			}
			r.Review = reviewState(&target{repo: gr, cfg: cfg, path: gr.Checkout, branch: gr.Branch}, reviewing[ws])
			slug, ok := slugs[gr.Primary]
			if !ok {
				slug = repoSlug(gr.Primary)
				slugs[gr.Primary] = slug
			}
			r.GitHub = slug
			if r.IsWorktree = gr.Checkout != gr.Primary; r.IsWorktree {
				if t, ok := agentStarted(gr.Checkout); ok {
					r.StartedAt = &t
				}
				r.Task = readTaskJSON(gr.Checkout)
				if w, ok := seenPRs.Worktrees[localName()+"|"+gr.Checkout]; ok && w.PR != 0 && w.Branch == gr.Branch {
					r.PR = &listPR{Number: w.PR, URL: w.PRURL, State: strings.ToLower(w.PRState), Title: w.PRTitle}
				}
			}
			// The primary checkout's logs are all your own sessions there,
			// not one agent's work.
			if gr.Checkout != gr.Primary {
				usd, ok := costs.worktreeCost(gr.Checkout)
				r.Cost = formatUSD(usd, ok)
				if ok && !counted[gr.Checkout] {
					counted[gr.Checkout] = true
					r.CostUSD = usd
				}
			}
		}
		r.ReviewState, r.ReviewFindings = reviewStateOf(r.Review)
		if r.Task != nil && r.Task.Title != "" {
			r.Title = r.Task.Title
		} else if r.Description != "-" {
			r.Title = truncate(firstLine(r.Description), listTitleMax)
		}
		rows = append(rows, r)
	}
	for _, ag := range agents {
		if reviewTabs[ag.TabID] {
			continue
		}
		path := ag.Cwd
		if w := byID[ag.WorkspaceID]; w.Worktree != nil {
			path = w.Worktree.CheckoutPath
		}
		seen[path] = true
		row(ag, ag.AgentStatus, path, ag.WorkspaceID)
	}

	// Worktrees that have no agent right now.
	var repos []*Repo
	if all {
		for _, kr := range knownRepos(a.cfg) {
			if r, err := findRepo(kr.Path); err == nil {
				repos = append(repos, r)
			}
		}
	} else if a.r != nil {
		repos = []*Repo{a.r}
	}
	for _, r := range repos {
		wts, _ := r.Worktrees()
		for _, wt := range wts {
			// Tools like review bots keep throwaway worktrees inside .git; skip them.
			if seen[wt.Path] || samePath(wt.Path, r.Primary) || strings.Contains(wt.Path, "/.git/") {
				continue
			}
			seen[wt.Path] = true
			ws, status := "", "stopped"
			for _, w := range wss {
				if w.Worktree != nil && samePath(w.Worktree.CheckoutPath, wt.Path) {
					ws, status = w.WorkspaceID, "no agent"
				}
			}
			row(Agent{}, status, wt.Path, ws)
		}
	}
	return rows, nil
}

func (a *app) cfgFor(r *Repo) Config {
	if a.r != nil && a.r.Primary == r.Primary && a.r.Checkout == r.Checkout {
		return a.cfg
	}
	if cfg, err := loadConfig(r); err == nil || isWorktreeConfigError(err) {
		return cfg
	}
	return defaultConfig()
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
		return errors.New("usage: agentctl go <agent|branch>")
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
	markLoopReadAt(t.path)
	switch {
	case isNode():
		fmt.Printf("Focused %s on %s.\n", filepath.Base(t.path), localName())
	case a.h.Name() == "herdr" && os.Getenv("HERDR_ENV") != "1":
		fmt.Printf("Focused herdr workspace %s. Run `herdr` to attach.\n", t.ws)
	}
	return nil
}

// destroy stops the agent (by closing its herdr workspace), runs teardown,
// removes the worktree and deletes the branch. Without --force it refuses
// when work would be lost; with it, it saves that work in a ref first.
func (a *app) destroy(args []string) error {
	// Run by destroyLater: give the agent that asked a moment to answer.
	if d, err := time.ParseDuration(os.Getenv("AGENTCTL_DESTROY_DELAY")); err == nil {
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
		return errors.New("usage: agentctl destroy <agent|branch> [--force] [--keep-branch]")
	}
	a.anyOptions = true
	t, err := a.resolve(args[0])
	if err != nil {
		return err
	}
	if t.path == t.repo.Primary {
		return errors.New("refusing to destroy the primary checkout")
	}
	cwd, _ := os.Getwd()
	inside := samePath(cwd, t.path) || strings.HasPrefix(cwd, t.path+"/")

	problems := lostWork(t, a.o.keepBranch)
	if len(problems) > 0 && !a.o.force {
		if os.Getenv("AGENTCTL_DESTROY_DELAY") != "" { // nobody is left to read the output
			notify(filepath.Base(t.path)+" was not destroyed", "It has work that would be lost: "+strings.Join(problems, "; "), "Ping", "")
		}
		return fmt.Errorf("%s has work that would be lost:\n  %s\nCommit and push it, or run again with --force (it saves the work in a ref first)",
			tilde(t.path), strings.Join(problems, "\n  "))
	}
	if a.o.dryRun {
		if len(problems) > 0 {
			fmt.Printf("would save the work that would be lost in %s/%s-<time>\n", savedWorkRefs, filepath.Base(t.path))
		}
		fmt.Printf("would close workspace %s, run teardown %q, remove %s and delete branch %s\n",
			orDash(t.ws), t.cfg.Teardown, t.path, orDash(t.branch))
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
			if os.Getenv("AGENTCTL_DESTROY_DELAY") != "" {
				notify(filepath.Base(t.path)+" was not destroyed", err.Error(), "Ping", "")
			}
			return err
		}
		done = fmt.Sprintf("Its work is saved; get it back with: git branch %s %s", orName(t.branch, filepath.Base(t.path)), ref)
		fmt.Printf("Saved the work in %s (kept %d days). Get it back with:\n  git -C %s branch %s %s\n",
			ref, savedWorkDays, tilde(t.repo.Primary), orName(t.branch, filepath.Base(t.path)), ref)
	}
	err = a.removeWorktree(t, a.o.keepBranch)
	if os.Getenv("AGENTCTL_DESTROY_DELAY") != "" { // nobody is left to read the output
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
const savedWorkRefs = "refs/agentctl/destroyed"

// savedWorkDays: saveWork deletes saved work older than this.
const savedWorkDays = 30

// saveWork commits everything in the worktree to a new ref under
// savedWorkRefs in the repo, without touching the worktree, and returns the
// ref.
func saveWork(t *target) (string, error) {
	index := filepath.Join(os.TempDir(), fmt.Sprintf("agentctl-save-%d.index", os.Getpid()))
	defer os.Remove(index)
	gitIndex := func(args ...string) (string, error) {
		cmd := exec.Command("git", append([]string{"-C", t.path}, args...)...)
		// agentctl makes the commit, and git may not know the user (a VM, CI).
		cmd.Env = append(os.Environ(), "GIT_INDEX_FILE="+index,
			"GIT_AUTHOR_NAME=agentctl", "GIT_AUTHOR_EMAIL=agentctl@localhost",
			"GIT_COMMITTER_NAME=agentctl", "GIT_COMMITTER_EMAIL=agentctl@localhost")
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(string(out)))
		}
		return strings.TrimSpace(string(out)), nil
	}
	if _, err := gitIndex("read-tree", "HEAD"); err != nil {
		return "", err
	}
	// Not with ":!/.agentctl" in add: git refuses that when .agentctl is
	// ignored (in a global gitignore, say), so it is taken out after.
	if _, err := gitIndex("add", "-A", "--", ":/"); err != nil {
		return "", err
	}
	if _, err := gitIndex("rm", "-r", "-q", "--cached", "--ignore-unmatch", "--", ":/.agentctl"); err != nil {
		return "", err
	}
	tree, err := gitIndex("write-tree")
	if err != nil {
		return "", err
	}
	name := filepath.Base(t.path)
	commit, err := gitIndex("commit-tree", tree, "-p", "HEAD", "-m",
		fmt.Sprintf("agentctl: work in %s (%s) when it was destroyed", name, orDash(t.branch)))
	if err != nil {
		return "", err
	}
	ref := fmt.Sprintf("%s/%s-%s", savedWorkRefs, name, time.Now().Format("20060102-150405"))
	if _, err := git(t.repo.Primary, "update-ref", ref, commit); err != nil {
		return "", err
	}
	pruneSavedWork(t.repo.Primary)
	return ref, nil
}

// pruneSavedWork deletes saved work older than savedWorkDays.
func pruneSavedWork(primary string) {
	out, _ := git(primary, "for-each-ref", "--format=%(refname) %(committerdate:unix)", savedWorkRefs)
	old := time.Now().AddDate(0, 0, -savedWorkDays).Unix()
	for line := range strings.Lines(out) {
		ref, at, _ := strings.Cut(strings.TrimSpace(line), " ")
		if n, err := strconv.ParseInt(at, 10, 64); err == nil && n < old {
			_, _ = git(primary, "update-ref", "-d", ref)
		}
	}
}

func destroyLogPath() string {
	_ = os.MkdirAll(logDir(), 0o755)
	return filepath.Join(logDir(), "agentctl-destroy.log")
}

const destroyRequestFile = ".agentctl/destroy"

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
	// another one (AGENTCTL_BACKEND), the service would not see it, so it is
	// not asked then.
	if a.h.Name() == backendMux(a.cfg.Backend, "").Name() && watchServiceRunning() {
		req, _ := json.Marshal(destroyRequest{NotBefore: time.Now().Add(8 * time.Second).Unix(), KeepBranch: a.o.keepBranch, Force: a.o.force})
		if err := writeIn(t.path, destroyRequestFile, req, 0o644); err == nil {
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
		return fmt.Errorf("could not start the removal (a sandbox?): %w. Start the watch service (agentctl watch --install) or run agentctl destroy %s outside the sandbox", err, name)
	}
	fmt.Print(done)
	return nil
}

// startDestroy runs `agentctl destroy ...` detached, from dir, after delay.
func startDestroy(self, dir string, args []string, delay string) error {
	log, err := os.OpenFile(destroyLogPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer log.Close()
	fmt.Fprintf(log, "\n%s  destroy %s\n", time.Now().Format("2006-01-02 15:04:05"), strings.Join(args[1:], " "))
	cmd := exec.Command(self, args...)
	cmd.Dir = dir // outside the worktree, so nothing there holds it
	cmd.Env = append(os.Environ(), "AGENTCTL_DESTROY_DELAY="+delay)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // survives the workspace closing
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// removeWorktree stops everything in a worktree, runs teardown, removes it
// and (unless keepBranch) deletes its branch. Callers check for lost work.
func (a *app) removeWorktree(t *target, keepBranch bool) error {
	// Close the workspace first so the agent and dev servers stop before
	// teardown drops their database.
	if t.ws != "" {
		if err := a.h.WorkspaceClose(t.ws); err != nil {
			return err
		}
		fmt.Printf("Stopped agent and closed herdr workspace %s\n", t.ws)
	}

	// Some dev servers (Caddy) leave the terminal's process group and survive
	// the workspace closing. Stop whatever still runs inside the worktree.
	if n := stopProcessesIn(t.path); n > 0 {
		fmt.Printf("Stopped %d leftover process(es) running in the worktree\n", n)
	}

	if len(t.cfg.Teardown) > 0 && dirExists(t.path) {
		vars := teardownVars(t)
		for _, c := range t.cfg.Teardown {
			c = expand(c, vars)
			fmt.Println("$", c)
			cmd := exec.Command("sh", "-c", c)
			cmd.Dir, cmd.Stdout, cmd.Stderr = t.path, os.Stdout, os.Stderr
			if err := cmd.Run(); err != nil {
				fmt.Fprintf(os.Stderr, "warning: teardown command failed: %v\n", err)
			}
		}
	}

	trustOff(t.repo.Primary, t.path)
	if st, shared := loadShare(t.path); shared {
		unserve(st.Port)
		fmt.Printf("Stopped sharing %s on the tailnet\n", st.URL)
	}
	loopRunRemoved(t.path)
	if dirExists(t.path) {
		if _, err := git(t.repo.Primary, "worktree", "remove", "--force", t.path); err != nil {
			return err
		}
	}
	_, _ = git(t.repo.Primary, "worktree", "prune")
	if err := forgetSettings(t.path); err != nil {
		fmt.Fprintf(os.Stderr, "warning: its options are left: %v\n", err)
	}
	fmt.Printf("Removed %s\n", tilde(t.path))

	if !keepBranch && t.branch != "" {
		if _, err := git(t.repo.Primary, "branch", "-D", t.branch); err != nil {
			return err
		}
		fmt.Printf("Deleted branch %s\n", t.branch)
	}
	return nil
}

// teardownVars are the placeholders for teardown commands, with the values
// of the worktree's env file that are safe to put in a shell command.
func teardownVars(t *target) map[string]string {
	env := readEnv(filepath.Join(t.path, t.cfg.EnvFile))
	vars := templateVars(t.repo, t.cfg, t.path, t.branch, filepath.Base(t.path))
	setNumber(vars, "n", env[slotVar])
	for k := range t.cfg.Ports {
		setNumber(vars, k, env[k])
	}
	for k, v := range env {
		if shellSafe.MatchString(v) {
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
// Files agentctl wrote itself (env file, copied files) do not count.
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
		out, _ := git(t.path, "rev-list", "--count", t.branch, "--not", "--remotes", "--exclude="+t.branch, "--branches")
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
	after, err := git(t.path, "rev-list", "--count", pr.HeadOid+".."+t.branch)
	switch {
	case err != nil:
		return msg
	case after == "0":
		return ""
	}
	return fmt.Sprintf("%s commit(s) on %s made after PR #%d was merged", after, t.branch, pr.Number)
}

func dirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// stopProcessesIn sends SIGTERM (then SIGKILL) to processes whose working
// directory is dir or below it.
func stopProcessesIn(dir string) int {
	var pids []int
	inside := func(pid int, p string) {
		if pid > 0 && pid != os.Getpid() && (p == dir || strings.HasPrefix(p, dir+"/")) {
			pids = append(pids, pid)
		}
	}
	if onLinux() {
		for pid, cwd := range procCwds() {
			inside(pid, cwd)
		}
	} else {
		out, err := exec.Command("lsof", "-d", "cwd", "-Fpn").Output()
		if err != nil && len(out) == 0 {
			return 0
		}
		pid := 0
		for line := range strings.SplitSeq(string(out), "\n") {
			switch {
			case strings.HasPrefix(line, "p"):
				pid, _ = strconv.Atoi(line[1:])
			case strings.HasPrefix(line, "n"):
				inside(pid, line[1:])
			}
		}
	}
	stopped := len(pids)
	for _, p := range pids {
		_ = syscall.Kill(p, syscall.SIGTERM)
	}
	for i := 0; i < 20 && len(pids) > 0; i++ {
		time.Sleep(100 * time.Millisecond)
		alive := pids[:0]
		for _, p := range pids {
			if syscall.Kill(p, 0) == nil {
				alive = append(alive, p)
			}
		}
		pids = alive
	}
	for _, p := range pids {
		_ = syscall.Kill(p, syscall.SIGKILL)
	}
	return stopped
}

// changedFiles lists uncommitted changes, leaving out files agentctl wrote
// itself (env file, copied files, [files], .agentctl/).
func changedFiles(t *target) []string {
	ours := map[string]bool{t.cfg.EnvFile: true}
	for _, f := range t.cfg.Copy {
		ours[f] = true
	}
	for f := range t.cfg.Files {
		ours[f] = true
	}
	// Not git(): it trims the output, and the leading space of " M file" matters.
	out, _ := exec.Command("git", "-C", t.path, "status", "--porcelain", "-z").Output()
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
		if ours[path] || strings.HasPrefix(path, ".agentctl/") {
			continue
		}
		files = append(files, path)
	}
	return files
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
	ahead, _ := git(t.path, "rev-list", "--count", base+"..HEAD")
	dirty := changedFiles(t)
	if (ahead == "0" || ahead == "") && len(dirty) == 0 {
		return "-"
	}
	var last time.Time
	if ahead != "0" {
		if ct, err := git(t.path, "log", "-1", "--format=%ct"); err == nil {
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
func (a *app) resolvePath(name string, wss []Workspace, agents []Agent, checkout func(string) string) (string, error) {
	repos := knownRepos(a.cfg)
	repoFilter, short := "", name
	if i := strings.Index(name, "/"); i > 0 {
		for _, kr := range repos {
			if kr.Name == name[:i] {
				repoFilter, short = kr.Name, name[i+1:]
			}
		}
	}
	if abs, err := filepath.Abs(name); err == nil && (filepath.IsAbs(name) || strings.HasPrefix(name, ".")) && dirExists(abs) {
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
				add(firstNonEmpty(checkout(ag.WorkspaceID), ag.Cwd))
			}
		}
	}
	for _, w := range wss {
		if w.Worktree != nil && w.Worktree.IsLinked && (w.Label == name || filepath.Base(w.Worktree.CheckoutPath) == short) {
			add(w.Worktree.CheckoutPath)
		}
	}
	for _, kr := range repos {
		if repoFilter != "" && kr.Name != repoFilter {
			continue
		}
		wts, _ := (&Repo{Primary: kr.Path}).Worktrees()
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

	repoOf := func(p string) string {
		if r, err := findRepo(p); err == nil {
			return r.Name
		}
		return ""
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
		return "", noMatchError(fmt.Sprintf("no agent or worktree matches %q (see agentctl list)", name))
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
