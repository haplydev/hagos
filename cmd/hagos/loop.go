package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/loop"
	"github.com/haplydev/hagos/internal/usage"
)

func loopTemplateDeps() loop.TemplateDeps {
	return loop.TemplateDeps{
		HelperHarness:     helperHarness,
		HelperDisplayName: helperDisplayName,
		AskHelper:         askHelper,
	}
}

func loopRunToPluginEvent(ev loop.RunEvent) pluginEvent {
	pe := pluginEvent{
		Type:     "loop_run",
		Machine:  ev.Machine,
		Repo:     ev.Repo,
		Worktree: ev.Worktree,
		Branch:   ev.Branch,
		Task:     ev.Task,
		Loop: &eventLoop{
			Key:     ev.Key,
			Name:    ev.Name,
			Run:     ev.Run,
			Result:  ev.Result,
			Text:    ev.Text,
			CostUSD: ev.CostUSD,
		},
	}
	if ev.PRNumber != 0 || ev.PRURL != "" {
		pe.PR = &eventPR{Number: ev.PRNumber, URL: ev.PRURL}
	}
	return pe
}

func newLoopRunner(a *app) *loop.Runner {
	return loop.NewRunner(a.cfg, loop.RunnerDeps{
		Session: a.o.session,
		Tell:    a.tell,
		EmitRunEvent: func(ev loop.RunEvent) {
			emitEvent(loopRunToPluginEvent(ev))
		},
		FindPR:       a.loopPR,
		HasWork:      loopHasWork,
		ViewPR:       viewLoopPR,
		ReadTaskJSON: readTaskJSON,
		LoadQueueGo: func() map[string]bool {
			goLoops := map[string]bool{}
			st, err := loadQueue()
			if err != nil {
				return goLoops // none may start; queueRunner logs the error
			}
			for _, it := range st.Items {
				if it.Loop != "" && it.Go {
					goLoops[it.Loop] = true
				}
			}
			return goLoops
		},
		SyncQueue:       syncLoopQueue,
		StartDestroy:    startDestroy,
		TerminalInFront: terminalInFront,
	})
}

// loopPR finds the PR of a loop run: the one of the branch it started on, or
// else the one ship last wrote from its worktree. That one is looked up by its
// URL, as the agent may be on another branch by now. A PR the agent only
// checked out does not count. nil when GitHub cannot tell: the loop asks again
// at its next PR check.
func (a *app) loopPR(worktree, branch string) *loop.PRInfo {
	if pr := a.watchPR(worktree, branch); pr != nil {
		return &loop.PRInfo{URL: pr.URL, State: pr.State}
	}

	url := shippedPR(worktree)
	if url == "" || a.prs.paused() {
		return nil
	}
	state, err := loopPRState(worktree, url)
	if err != nil {
		return nil
	}
	return &loop.PRInfo{URL: url, State: state}
}

// loopPRState asks GitHub for the state of the PR at url: OPEN, MERGED or
// CLOSED.
func loopPRState(dir, url string) (string, error) {
	data, err := viewLoopPR(dir, url)
	if err != nil {
		return "", err
	}
	v, err := loop.ParsePRView(data)
	return v.State, err
}

// loopHasWork says if a read report's worktree has more than the report:
// commits of its own, or a PR from another branch that the loop has not seen
// yet. It has when Hagos cannot tell.
func loopHasWork(worktree string) bool {
	if shippedPR(worktree) != "" {
		return true
	}

	r, err := git.Find(worktree)
	if err != nil {
		return true
	}
	cfg, err := config.Load(r)
	if err != nil {
		return true
	}
	return ownCommits(&target{repo: r, cfg: cfg, path: worktree, branch: r.Branch})
}

// viewLoopPR reads how a loop run's PR ended, for loop.ParsePRView.
func viewLoopPR(dir, url string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", "pr", "view", url, "--json", loop.PRViewFields)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			return nil, errors.New(strings.TrimSpace(string(ee.Stderr)))
		}
		return nil, err
	}
	return out, nil
}

// syncLoopQueue makes the queue hold one item for each loop run in wants,
// and none for the other loops (started, skipped, paused, removed).
func syncLoopQueue(wants map[string]loop.Def, started []string) {
	needs := func(st *queueState) bool {
		have := map[string]bool{}
		for _, it := range st.Items {
			if it.Loop == "" {
				continue
			}
			if _, ok := wants[it.Loop]; !ok || slices.Contains(started, it.Loop) {
				return true
			}
			have[it.Loop] = true
		}
		for key := range wants {
			if !have[key] && !slices.Contains(started, key) {
				return true
			}
		}
		return false
	}
	st, err := loadQueue()
	if err != nil || !needs(st) {
		return // most ticks: no write. An error queueRunner logs.
	}
	_ = updateQueue(func(st *queueState) {
		have := map[string]bool{}
		st.Items = slices.DeleteFunc(st.Items, func(it *queueItem) bool {
			if it.Loop == "" {
				return false
			}
			_, ok := wants[it.Loop]
			gone := !ok || slices.Contains(started, it.Loop)
			have[it.Loop] = !gone
			return gone
		})
		var pending *loop.State
		for _, key := range config.SortedKeys(wants) {
			if have[key] || slices.Contains(started, key) {
				continue
			}
			// The app or CLI may have removed the run since the loop
			// runner made wants. Check again under the queue write lock.
			if pending == nil {
				pending = loop.Load()
			}
			if e := pending.Loops[key]; e != nil && !e.Due {
				continue
			}
			d := wants[key]
			st.Last++
			st.Items = append(st.Items, &queueItem{ID: st.Last, Added: time.Now(), Repo: d.Repo.Name, Primary: d.Repo.Primary, Loop: key, Task: "loop " + d.Name})
		}
	})
}

// loopCmd is `hagos loop [list | show | run | pause | resume] [loop]`.
func (a *app) loopCmd(args []string) error {
	sub := "list"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	agent := loop.Agent{Harness: a.o.harness, Model: a.o.model, Effort: a.o.effort}
	if !agent.IsZero() && sub != "run" {
		return fmt.Errorf("-H, -m and -e go with hagos loop run, not loop %s", sub)
	}
	lf := &loop.Finder{Cfg: a.cfg}
	defs, errs := lf.Defs(a.r)
	switch sub {
	case "list", "ls":
		for _, err := range errs {
			fmt.Fprintln(os.Stderr, "warning:", err)
		}
		switch a.o.output {
		case "":
			return a.loopList(defs)
		case "json": // for a hub's loop list
			costs := usage.LoadCostCache()
			defer costs.Save()
			return json.NewEncoder(os.Stdout).Encode(loop.Rows(defs, costs))
		}
		return fmt.Errorf("unknown output format %q (supported: json)", a.o.output)
	case "add", "remove", "rm":
		if len(args) != 1 {
			return fmt.Errorf("usage: hagos loop %s <loop> (or <repo>/<loop>)", sub)
		}
		return a.loopTurn(args[0], sub == "add")
	case "suggest":
		return a.loopSuggest(args)
	case "claim": // from a run's agent, in its worktree
		what := strings.Join(strings.Fields(strings.Join(args, " ")), " ")
		if what == "" {
			return errors.New(`usage: hagos loop claim "<what this run works on>"`)
		}
		if a.r == nil {
			return errors.New("hagos loop claim runs in the worktree of a loop run")
		}
		key, others, err := loop.ClaimWork(a.r.Checkout, what)
		if err != nil {
			return err
		}
		if key == "" {
			fmt.Println("Saved for the list of agents. This run is not part of a loop, so Hagos does not know what other runs took.")
			return nil
		}
		if len(others) == 0 {
			fmt.Printf("Claimed for %s. No other run of it took anything before you.\n", key)
			return nil
		}
		fmt.Printf("Claimed for %s. The other runs of it took, before you:\n", key)
		for _, o := range others {
			state := "works on it"
			if o.PR != "" {
				state = o.PR
			}
			fmt.Printf("- %s (%s, %s)\n", o.Claim, loop.RunID(o.Branch), state)
		}
		return nil
	case "show", "run", "pause", "resume":
	default:
		return errors.New("usage: hagos loop [list | add <loop> | remove <loop> | show <loop> [--all] | run <loop> [n] [-H harness] [-m model] [-e effort] | pause <loop> | resume <loop> | suggest [<id> [<name>]] | claim <what>]")
	}
	count := 0 // loop run <loop> <n>
	if sub == "run" && len(args) == 2 {
		n, err := strconv.Atoi(args[1])
		if err != nil || n < 1 || n > 20 {
			return fmt.Errorf("%q is not a number of runs from 1 to 20", args[1])
		}
		count, args = n, args[:1]
	}
	if len(args) != 1 {
		if sub == "run" {
			return errors.New("usage: hagos loop run <loop> [n] [-H harness] [-m model] [-e effort]")
		}
		return fmt.Errorf("usage: hagos loop %s <loop>", sub)
	}
	if a.o.output != "" && (a.o.output != "json" || sub != "show") {
		return fmt.Errorf("unknown output format %q (supported: json, with list and show)", a.o.output)
	}
	d, err := a.findLoop(defs, args[0])
	if sub == "run" && (err != nil || !d.Loop.IsOn()) {
		// Not on for the repo: one run of it, or of the template.
		if err == nil {
			d, err = loop.OnceLoop(d.Repo, d.Name)
		} else if r, name, terr := a.loopTarget(args[0], sub); terr == nil {
			d, err = loop.OnceLoop(r, name)
		} else {
			err = terr
		}
		if err != nil {
			return err
		}
		if count > 1 {
			return fmt.Errorf("%s is not on, so it runs once; turn it on with hagos loop add %s to start %d runs", d.Key(), d.Key(), count)
		}
		d = d.WithAgent(agent)
		if err := d.CheckAgent(); err != nil {
			return err
		}
		return a.runLoopOnce(d)
	}
	if err != nil {
		return err
	}
	if !agent.IsZero() {
		return fmt.Errorf("%s is on, so hagos loop run uses the loop's own settings. Set harness, model and effort in [repos.%s.loops.%s] to change them", d.Key(), d.Repo.Name, d.Name)
	}
	// From the hub, the command goes to the machine that runs the loop,
	// which has its state and results.
	if name, here, _ := d.Machine(); !here && name != "" && !fleet.IsNode() {
		m, err := fleet.FindMachine(a.cfg, name)
		if err != nil {
			return err
		}
		args := []string{"loop", sub, d.Key()}
		if count > 0 {
			args = append(args, strconv.Itoa(count))
		}
		if a.o.all {
			args = append(args, "--all")
		}
		if a.o.output != "" {
			args = append(args, "-o", a.o.output)
		}
		err = m.Run(args...)
		if err != nil && count > 0 {
			err = fmt.Errorf("%w\n(a Hagos on %s older than loop run <loop> <n> says usage: update it there)", err, name)
		}
		return err
	}
	switch sub {
	case "show":
		if a.o.output == "json" {
			return loop.ShowJSON(d)
		}
		return loop.Show(d, a.o.all, printMarkdown)
	case "run":
		msg, err := loop.RunNow(d, count)
		if err != nil {
			return err
		}
		fmt.Println(msg)
		return nil
	}
	if err := loop.Pause(d, sub == "pause"); err != nil {
		return err
	}
	fmt.Printf("%s %sd\n", d.Key(), sub)
	return nil
}

// runLoopOnce is loop run for a loop that is not on: one run, now, and the
// loop stays as it is.
func (a *app) runLoopOnce(d loop.Def) error {
	args, err := loop.OnceArgs(d, time.Now())
	if err != nil {
		return err
	}
	if a.o.session != "" {
		args = append([]string{"--session", a.o.session}, args...)
	}
	self, err := os.Executable()
	if err != nil {
		self = "hagos"
	}
	fmt.Printf("%s is not on for %s, so this is one run of it; the loop stays off.\n", d.Name, d.Repo.Name)
	cmd := exec.Command(self, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// loopTurn turns a loop of <repo>/hagos.toml on (add) or off (remove)
// in the home config.toml: add writes [repos.<repo>.loops.<loop>] on = true,
// remove takes that table out again.
func (a *app) loopTurn(arg string, on bool) error {
	verb := "remove"
	if on {
		verb = "add"
	}
	r, name, err := a.loopTarget(arg, verb)
	if err != nil {
		return err
	}
	if on && interactive() {
		if err := loop.MakeTemplate(r, name, loopTemplateDeps()); err != nil {
			return err
		}
	}
	msg, err := loop.Turn(r, name, on, a.o.yes)
	if ke := (*loop.KeysError)(nil); errors.As(err, &ke) {
		if !interactive() {
			return fmt.Errorf("%s; pass --yes to remove it", ke)
		}
		if !config.Confirm(ke.Error() + ". Remove it all?") {
			return errors.New("nothing changed")
		}
		msg, err = loop.Turn(r, name, on, true)
	}
	if err != nil {
		return err
	}
	fmt.Println(msg)
	return nil
}

// loopTarget is the repo and loop name of <loop> or <repo>/<loop>: the repo
// it names, else --repo, else the repo you are in.
func (a *app) loopTarget(arg, verb string) (*git.Repo, string, error) {
	repo, name := "", arg
	if i := strings.LastIndex(arg, "/"); i > 0 {
		repo, name = arg[:i], arg[i+1:]
	}
	r := a.r
	repo = config.FirstNonEmpty(repo, a.o.repo)
	if inRepo := r != nil && (r.Name == repo || strings.HasSuffix(r.Primary, "/"+repo)); repo != "" && !inRepo {
		var err error
		if r, err = pickRepo(a.cfg, repo, Task{}); err != nil {
			return nil, "", err
		}
	}
	if r == nil {
		return nil, "", fmt.Errorf("run it in the repo, or say which: hagos loop %s myapp/%s", verb, name)
	}
	return r, name, nil
}

// findLoop finds a loop by name, or repo/name. The repo you are in wins.
func (a *app) findLoop(defs []loop.Def, arg string) (loop.Def, error) {
	repo, name, ok := strings.Cut(arg, "/")
	if !ok {
		repo, name = "", arg
	}
	var found []loop.Def
	for _, d := range defs {
		if d.Name == name && (repo == "" || d.Repo.Name == repo) {
			found = append(found, d)
		}
	}
	if len(found) > 1 && a.r != nil {
		for _, d := range found {
			if d.Repo.Name == a.r.Name {
				return d, nil
			}
		}
	}
	switch len(found) {
	case 0:
		return loop.Def{}, fmt.Errorf("no loop called %s (hagos loop list)", arg)
	case 1:
		return found[0], nil
	}
	return loop.Def{}, fmt.Errorf("%s is in more than one repo; say which: %s/%s", name, found[0].Repo.Name, name)
}

func (a *app) loopList(defs []loop.Def) error {
	// Ask the other machines for the loops they run while this one looks
	// at its own.
	var remote []fleet.MachineResult[[]loop.Row]
	done := make(chan struct{})
	var others []fleet.Machine
	if !fleet.IsNode() {
		others = fleet.RemoteMachines(a.cfg)
	}
	up, down := fleet.Reachable(others)
	go func() {
		remote = fleet.EachMachine(up, 8*time.Second, loop.FetchRows)
		close(done)
	}()
	costs := usage.LoadCostCache()
	rows := loop.Rows(defs, costs)
	costs.Save()
	<-done

	fleetMode := len(others) > 0
	var notes []string
	if fleetMode {
		at := map[string]int{}
		for i := range rows {
			at[rows[i].Key] = i
			if rows[i].CanRun {
				rows[i].Machine = fleet.LocalName()
			}
		}
		for _, res := range remote {
			if res.Err != nil {
				notes = append(notes, fmt.Sprintf("%s did not answer: %v", res.Machine.Name, res.Err))
				continue
			}
			for _, r := range res.Val {
				if !r.CanRun {
					continue // its view of a loop another machine runs
				}
				r.Machine = res.Machine.Name
				if i, ok := at[r.Key]; ok {
					rows[i] = r
				} else {
					at[r.Key] = len(rows)
					rows = append(rows, r)
				}
			}
		}
		for _, name := range config.SortedKeys(down) {
			notes = append(notes, fmt.Sprintf("%s did not answer: %s", name, down[name]))
		}
	}
	if len(rows) == 0 {
		fmt.Println("No loops. Add one to your config: [repos.<name>.loops.<loop>] with a prompt and every or at (see docs/loops-plan.md).")
		return nil
	}

	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	header := "LOOP\tREPO\tSCHEDULE\tNEXT\tRUNS\tTODAY\t7 DAYS\tLAST RESULT"
	if fleetMode {
		header = "MACHINE\t" + header
	}
	fmt.Fprintln(tw, header)
	for _, r := range rows {
		var runs []string
		if r.Busy > 0 {
			runs = append(runs, fmt.Sprintf("%d busy", r.Busy))
		}
		if r.PRs > 0 {
			runs = append(runs, config.Plural(r.PRs, "open PR"))
		}
		if r.Unread > 0 {
			runs = append(runs, config.Plural(r.Unread, "unread report"))
		}
		last := "-"
		if r.Last != nil {
			last = truncate(config.FirstNonEmpty(r.LastKind, "?")+": "+loop.ResultSummary(r.Last.Text), 60)
		}
		if r.Skipped != "" {
			last = truncate(r.Skipped, 60) // newer than the last run
		}
		line := ""
		if fleetMode {
			line = config.OrDash(r.Machine) + "\t"
		}
		fmt.Fprintf(tw, "%s%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", line, r.Name, r.Repo, r.Schedule, r.Next, config.OrDash(strings.Join(runs, ", ")), r.Today, r.Week, last)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, n := range notes {
		fmt.Fprintln(os.Stderr, "warning:", n)
	}
	return nil
}
