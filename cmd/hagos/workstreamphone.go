package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/phone"
	"github.com/haplydev/hagos/internal/workstream"
)

// The workstreams in the phone app (internal/phone/workstreams.go). The same
// as hagos workstream "goal", list, show and go, but the list is made for an app that
// asks every few seconds: it asks no other machine and not GitHub, and skips
// what is slow and not shown (streamRows).

// phoneTextMax is how much of a goal or task the app gets on each poll.
const phoneTextMax = 300

// streamOf is the workstream task is in, and whether it is the lead's own.
func streamOf(task *fleet.EventTask) (name string, lead bool) {
	if name := task.Labels[workstreamLeadLabel]; name != "" {
		return name, true
	}
	return task.Labels[workstreamLabel], false
}

// streamRows are the rows of all leads and pieces: what listRows gives for
// them, without what is slow there and not shown (cost, ports, review), and
// the last rows the hub has of the other machines. It looks in all known
// repos, as the list of a workstream in all can lack the path of a repo, or
// the repo of a piece that is done, and in the ones on those lists, as adopt
// can add a repo that is not known.
func (a *app) streamRows(all []workstream.Workstream) ([]fleet.ListRow, error) {
	wss, err := a.h.Workspaces()
	if err != nil {
		return nil, err
	}
	agents, err := a.h.Agents()
	if err != nil {
		return nil, err
	}
	reviewTabs := a.reviewTabIDs(wss, agents)
	checkout := map[string]string{} // by workspace
	for _, w := range wss {
		if w.Worktree != nil {
			checkout[w.WorkspaceID] = w.Worktree.CheckoutPath
		}
	}

	repos := config.KnownRepos(a.cfg)
	for _, w := range all {
		for _, r := range w.Repos {
			if r.Path != "" && !slices.ContainsFunc(repos, func(kr config.KnownRepo) bool { return config.SamePath(kr.Path, r.Path) }) {
				repos = append(repos, config.KnownRepo{Name: r.Name, Path: r.Path})
			}
		}
	}

	seenPRs, _ := loadEventState()
	var rows []fleet.ListRow
	for _, kr := range repos {
		primary := kr.Path
		if !hasWorktrees(primary) {
			continue
		}
		wts, _ := (&git.Repo{Primary: primary}).Worktrees()
		for _, wt := range wts {
			if config.SamePath(wt.Path, primary) {
				continue
			}
			task := readTaskJSON(wt.Path)
			if task == nil {
				continue
			}
			if name, _ := streamOf(task); name == "" {
				continue
			}
			row := fleet.ListRow{Name: filepath.Base(wt.Path), Repo: filepath.Base(primary), Branch: wt.Branch, Path: wt.Path,
				Status: "stopped", IsWorktree: true, Task: task, PR: seenPRs.listPR(wt.Path, wt.Branch)}
			for _, ag := range agents {
				path := config.FirstNonEmpty(checkout[ag.WorkspaceID], ag.Cwd)
				if !reviewTabs[ag.TabID] && config.SamePath(path, wt.Path) {
					row.Status, row.Pane = ag.AgentStatus, ag.PaneID
					break
				}
			}
			rows = append(rows, row)
		}
	}
	for _, m := range fleet.RemoteMachines(a.cfg) {
		rows = append(rows, cachedRows(m.Name)...)
	}
	return rows, nil
}

func (a *app) phoneWorkstreams() ([]phone.Workstream, error) {
	db, err := workstream.DB()
	if err != nil {
		return nil, err
	}
	all, err := workstream.List(db, false)
	if err != nil || len(all) == 0 {
		return nil, err // without a look at all the work
	}

	q, err := loadQueue() // first, as in lookAtWork
	if err != nil {
		return nil, fmt.Errorf("the queue: %w", err)
	}
	look := &workLook{queue: q.Items}
	if look.rows, err = a.streamRows(all); err != nil {
		return nil, err
	}
	if err := look.addGone(); err != nil {
		return nil, err
	}

	out := make([]phone.Workstream, 0, len(all))
	for _, w := range all {
		v := a.viewWorkstream(w, look)
		s := phone.Workstream{
			Name: w.Name, Goal: config.Truncate(oneLine(w.Goal), phoneTextMax), Status: v.Status, Waits: v.Waits,
			Go: waitsForGo(w, v.Agent), Done: donePieces(v.Pieces),
			Pieces: []phone.WorkPiece{}, Repos: []string{},
			LeadCommand: leadCommand(w, w.LeadSaid == leadFull), LeadReturns: leadReturns(w), LeadFull: leadReturns(w) && w.LeadSaid == leadFull,
		}
		for _, p := range v.Pieces {
			s.Pieces = append(s.Pieces, phone.WorkPiece{
				Name: p.Name, Repo: p.Repo, Machine: p.Machine, Pane: p.Pane, Task: config.Truncate(oneLine(p.Task), phoneTextMax),
				Status: p.Status, Queue: p.Queue, Waits: config.Truncate(oneLine(p.Waits), phoneTextMax), PR: p.PR, PRState: p.PRState,
			})
		}
		for _, r := range w.Repos {
			s.Repos = append(s.Repos, r.Name)
		}
		out = append(out, s)
	}
	return out, nil
}

// phoneWorkstream is the workstream called name, for the app's own requests.
func phoneWorkstream(name string) (workstream.Workstream, error) {
	db, err := workstream.DB()
	if err != nil {
		return workstream.Workstream{}, err
	}
	w, err := workstream.Get(db, name)
	if errors.Is(err, workstream.ErrNotFound) {
		err = fmt.Errorf("%w: %s", phone.ErrNoWorkstream, name)
	}
	return w, err
}

func phoneWorkstreamPlan(name string) (phone.WorkstreamPlan, error) {
	w, err := phoneWorkstream(name)
	if err != nil {
		return phone.WorkstreamPlan{}, err
	}
	out := phone.WorkstreamPlan{Status: w.Status(), Notes: readText(w.Lead, workstreamFile)}
	if p := readPlan(w.Lead); p != nil {
		out.Plan, out.Truncated, out.At = p.Text, p.Truncated, p.At
	}
	return out, nil
}

// phoneWorkstreamGo is your go to the plan written at seen. The message also
// says when the lead could not be told: it does not start by itself then.
func (a *app) phoneWorkstreamGo(name string, seen time.Time) (string, error) {
	w, err := phoneWorkstream(name)
	if err != nil {
		return "", err
	}
	db, err := workstream.DB()
	if err != nil {
		return "", err
	}
	done, err := a.sayGo(db, w, seen)
	if err != nil {
		return "", err
	}
	fmt.Printf("phone: go for the workstream %s\n", w.Name)

	repos := workstream.Names(done.w.Repos)
	if done.again {
		return fmt.Sprintf("%s has your go already. Repos: %s.", w.Name, repos), nil
	}
	msg := fmt.Sprintf("%s may start work in: %s.", w.Name, repos)
	if err := a.promptLead(done.w, leadGoNote); err != nil {
		msg += " The lead does not know yet: " + strings.TrimSuffix(err.Error(), ".") + "."
	}
	return msg, nil
}

// --- a new one ---

// phoneStreamRepos are the repos a workstream for goal can have, the likely
// ones first: the same list as hagos workstream "goal" shows in a terminal.
func (a *app) phoneStreamRepos(goal string) ([]phone.WorkRepo, error) {
	db, err := workstream.DB()
	if err != nil {
		return nil, err
	}
	guesses, err := a.guessRepos(db, goal, true)
	if err != nil {
		return nil, err
	}

	out := make([]phone.WorkRepo, 0, len(guesses))
	for _, g := range guesses {
		out = append(out, phone.WorkRepo{Path: config.Tilde(g.repo.Path), Name: g.name, Ticked: g.ticked, Why: g.why})
	}
	return out, nil
}

// phoneStreamStart checks a new workstream from the app, so what is wrong is
// said while the goal is still on the screen, and gives the arguments that
// start it (the goal comes after them). left are the repos Hagos had ticked
// and you did not take: started remembers them, as the list in a terminal
// does.
func (a *app) phoneStreamStart(goal string, paths, left []string) (args []string, started func(name string), err error) {
	if !strings.ContainsAny(goal, " \n\t") {
		return nil, nil, fmt.Errorf("%q is one word; say a bit more about the goal", goal)
	}
	if len(paths) == 0 {
		return nil, nil, errors.New("pick at least one repo. The lead can ask for more in its plan")
	}
	known := config.WorkRepos(a.cfg)
	find := func(path string) *config.KnownRepo {
		path = config.ExpandHome(path)
		if i := slices.IndexFunc(known, func(kr config.KnownRepo) bool { return kr.Path == path }); i >= 0 {
			return &known[i]
		}
		return nil
	}

	var take []string
	for _, path := range paths {
		kr := find(path)
		switch {
		case kr == nil:
			return nil, nil, fmt.Errorf("the Mac has no repo %s now. Look at the repos again", path)
		case strings.Contains(kr.Path, ","): // --repos splits there
			return nil, nil, fmt.Errorf("%s has a comma in its path. Start this one in a terminal, with the list", path)
		}
		take = append(take, kr.Path)
	}
	if why := a.noLeadRoom(); why != "" {
		return nil, nil, fmt.Errorf("%s. Try again when there is room, or start it in a terminal with --now", why)
	}

	var no []config.KnownRepo
	for _, path := range left {
		if kr := find(path); kr != nil && !slices.Contains(take, kr.Path) {
			no = append(no, *kr)
		}
	}
	started = func(name string) {
		if err := leaveOut(name, no); err != nil {
			fmt.Fprintf(os.Stderr, "phone: could not note which repos %s does not need: %v\n", name, err)
		}
	}
	return []string{"workstream", "--repos", strings.Join(take, ",")}, started, nil
}

// leaveOut remembers that the workstream called name was not to have repos.
// One that came on its list since then stays there.
func leaveOut(name string, repos []config.KnownRepo) error {
	if len(repos) == 0 {
		return nil
	}
	db, err := workstream.DB()
	if err != nil {
		return err
	}
	left := streamRepos(repos)
	_, err = workstream.Update(db, name, func(w *workstream.Workstream) error {
		for _, r := range left {
			if !w.Has(r) {
				w.Drop(r)
			}
		}
		return nil
	})
	return err
}
