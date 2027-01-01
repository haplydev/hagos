package main

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/phone"
	"github.com/haplydev/hagos/internal/workstream"
)

// The workstreams in the phone app (internal/phone/workstreams.go). The same
// as hagos workstream "goal", list, show, go, add and rm, but
// the list is made for an app that asks every few seconds: it asks no other
// machine and not GitHub, and skips what is slow and not shown (streamRows).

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
				Status: "stopped", IsWorktree: true, Task: task, PR: seenPRs.listPR(fleet.LocalName(), wt.Path, wt.Branch)}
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

// streamLook is the work of all workstreams that is there now, as the hub has
// it: the other machines are not asked.
func (a *app) streamLook(all []workstream.Workstream) (*workLook, error) {
	q, err := loadQueue() // first, as in lookAtWork
	if err != nil {
		return nil, fmt.Errorf("the queue: %w", err)
	}
	look := &workLook{queue: q.Items}
	look.rows, err = a.streamRows(all)
	return look, err
}

// pieceLog is the event log for an app that asks every few seconds. It keeps
// the events it has read, so each look reads only the new rows. All of the log
// takes long to read, as nothing is ever removed from it.
type pieceLog struct {
	mu     sync.Mutex
	since  int64         // the events are after this time
	seq    int64         // the last row it has read
	events []pluginEvent // oldest first, as forPieces gives them
}

// after is the events after the time since, oldest first. The caller must not
// change them: later looks give the same ones.
func (l *pieceLog) after(since int64) ([]pluginEvent, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if since != l.since {
		l.since, l.seq, l.events = since, 0, nil
	}
	fresh, seq, err := readNewEvents(l.seq, since)
	if err != nil {
		return nil, err
	}
	l.seq = seq
	if len(fresh) == 0 {
		return l.events, nil
	}

	old := len(l.events)
	for _, ev := range fresh {
		l.events = append(l.events, forPieces(ev))
	}

	// An event gets its time before it is in the log, so a row can be older
	// than the one before it. Then sort a new list, as others may still read
	// this one.
	byTime := func(x, y pluginEvent) int { return cmp.Compare(eventNanos(x.ID), eventNanos(y.ID)) }
	if !slices.IsSortedFunc(l.events[max(old-1, 0):], byTime) {
		l.events = slices.Clone(l.events)
		slices.SortStableFunc(l.events, byTime)
	}
	return l.events, nil
}

// forget drops the events, for when no workstream runs.
func (l *pieceLog) forget() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.since, l.seq, l.events = 0, 0, nil
}

// forPieces is ev with only what the pieces and their order are found by
// (workLook.pieces, afterPiece.see), as it is kept in memory for as long as the
// workstream runs.
func forPieces(ev pluginEvent) pluginEvent {
	task := ev.Task
	if task != nil && task.Labels[workstreamLabel] == "" {
		task = &fleet.EventTask{Job: task.Job}
	}
	return pluginEvent{ID: ev.ID, Type: ev.Type, Machine: ev.Machine, Repo: ev.Repo, Worktree: ev.Worktree, Task: task, PR: ev.PR, CostUSD: ev.CostUSD}
}

// eventsNeeded is the time from which the pieces of all need the event log: when
// the oldest workstream was made, as no event before that has its label. A piece
// that was in an earlier workstream can have a merge order from before that.
func eventsNeeded(all []workstream.Workstream, rows []fleet.ListRow) int64 {
	since := all[0].Created.UnixNano()
	for _, r := range rows {
		if awayName(r.Machine) != "" {
			continue
		}
		// One that cannot be read needs no events: addMergeWaits says so.
		if order, err := readMergeOrder(r.Path); err == nil && order != nil {
			since = min(since, order.Read)
		}
	}
	return since
}

// phoneWorkstreams are the workstreams that have not ended. log keeps the
// events from one call to the next.
func (a *app) phoneWorkstreams(log *pieceLog) ([]phone.Workstream, error) {
	db, err := workstream.DB()
	if err != nil {
		return nil, err
	}
	all, err := workstream.List(db, false)
	if err != nil {
		return nil, err
	}
	if len(all) == 0 {
		log.forget()
		return nil, nil // without a look at all the work
	}

	look, err := a.streamLook(all)
	if err != nil {
		return nil, err
	}
	look.archive = loadArchive("")
	if look.events, err = log.after(eventsNeeded(all, look.rows)); err != nil {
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
	guesses, err := a.guessRepos(db, goal, nil, true)
	if err != nil {
		return nil, err
	}

	out := make([]phone.WorkRepo, 0, len(guesses))
	for _, g := range guesses {
		out = append(out, phone.WorkRepo{Path: config.Tilde(g.repo.Path), Name: g.name, Ticked: g.ticked, Why: g.why})
	}
	return out, nil
}

// repoFinder finds a repo by the path the app got for it. nil: it is not here
// now.
func (a *app) repoFinder() func(path string) *config.KnownRepo {
	known := config.WorkRepos(a.cfg)
	return func(path string) *config.KnownRepo {
		path = config.ExpandHome(path)
		if i := slices.IndexFunc(known, func(kr config.KnownRepo) bool { return kr.Path == path }); i >= 0 {
			return &known[i]
		}
		return nil
	}
}

func noRepoNow(path string) error {
	return fmt.Errorf("the Mac has no repo %s now. Look at the repos again", path)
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
	find := a.repoFinder()

	var take []string
	for _, path := range paths {
		kr := find(path)
		switch {
		case kr == nil:
			return nil, nil, noRepoNow(path)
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

// --- change its repos ---

// listID is what the app calls a repo of a workstream's list: its path, or
// the name of one that only another machine has.
func listID(r workstream.Repo) string {
	if r.Path == "" {
		return r.Name
	}
	return config.Tilde(r.Path)
}

// hasID tells whether id is what the app calls r.
func hasID(r workstream.Repo, id string) bool {
	if r.Path == "" {
		return r.Name == id
	}
	return r.Path == config.ExpandHome(id)
}

// canReturn tells whether r, which is off the list, can come back though
// Hagos does not find it by itself: only another machine has it, or it is
// outside repos_dirs.
func canReturn(r workstream.Repo) bool {
	return r.Path == "" || config.DirExists(r.Path)
}

// phoneListRepos are the repos the workstream called name has (ticked) and
// can have, the likely ones first.
func (a *app) phoneListRepos(name string) ([]phone.WorkRepo, error) {
	w, err := phoneWorkstream(name)
	if err != nil {
		return nil, err
	}
	if w.Status() == workstream.Ended {
		return nil, fmt.Errorf("%s has ended", w.Name)
	}
	db, err := workstream.DB()
	if err != nil {
		return nil, err
	}
	guesses, err := a.guessRepos(db, w.Goal, &w, true)
	if err != nil {
		return nil, err
	}
	look, err := a.streamLook([]workstream.Workstream{w})
	if err != nil {
		return nil, err
	}
	pieces := look.pieces(w)

	var on, more []phone.WorkRepo
	shown := map[string]bool{}
	for _, g := range guesses {
		if g.listed != nil {
			id := listID(*g.listed)
			shown[id] = true
			on = append(on, phone.WorkRepo{Path: id, Name: g.name, Ticked: true, Open: pieceNames(openIn(pieces, *g.listed))})
			continue
		}
		r := phone.WorkRepo{Path: config.Tilde(g.repo.Path), Name: g.name, Why: g.why}
		shown[r.Path] = true
		for _, d := range w.Dropped {
			if d.Same(workstream.Repo{Name: g.repo.Name, Path: g.repo.Path}) {
				r.Why = "left out of this workstream before"
				shown[listID(d)] = true // it can have a name only, from before it was here
			}
		}
		more = append(more, r)
	}

	for _, r := range w.Repos {
		if id := listID(r); !shown[id] {
			on = append(on, phone.WorkRepo{Path: id, Name: r.Name, Ticked: true, Why: "not in the repos of this machine", Open: pieceNames(openIn(pieces, r))})
		}
	}
	for _, r := range w.Dropped {
		if !shown[listID(r)] && canReturn(r) {
			more = append(more, phone.WorkRepo{Path: listID(r), Name: r.Name, Why: "left out of this workstream before"})
		}
	}
	return slices.Concat(on, more), nil
}

// phoneListChange puts the repos add on the list of the workstream called name
// and takes the repos remove off it, both as phoneListRepos gave them. The app
// sends only what you changed, so what the lead added meanwhile stays.
func (a *app) phoneListChange(name string, add, remove []string) (string, error) {
	w, err := phoneWorkstream(name)
	if err != nil {
		return "", err
	}

	find := a.repoFinder()
	var more, gone []workstream.Repo
	for _, path := range add {
		called := func(r workstream.Repo) bool { return hasID(r, path) }
		switch kr := find(path); {
		case slices.Contains(remove, path):
			return "", fmt.Errorf("%s is both to add and to take off", path)
		case slices.ContainsFunc(w.Repos, called): // the lead was first
		case kr != nil:
			more = append(more, streamRepo(kr.Name, kr.Path))
		default:
			i := slices.IndexFunc(w.Dropped, func(r workstream.Repo) bool { return called(r) && canReturn(r) })
			if i < 0 {
				return "", noRepoNow(path)
			}
			more = append(more, w.Dropped[i])
		}
	}
	for _, r := range w.Repos {
		if slices.ContainsFunc(remove, func(path string) bool { return hasID(r, path) }) {
			gone = append(gone, r)
		}
	}
	if len(more)+len(gone) == 0 {
		return fmt.Sprintf("Nothing to change. Repos: %s.", config.OrDash(workstream.Names(w.Repos))), nil
	}
	if len(gone) == len(w.Repos) && len(more) == 0 {
		return "", errors.New("at least one repo must stay")
	}

	db, err := workstream.DB()
	if err != nil {
		return "", err
	}
	w, added, err := a.changeRepos(db, w, more, gone)
	if err != nil {
		return "", err
	}
	fmt.Printf("phone: the repos of the workstream %s are now %s\n", w.Name, workstream.Names(w.Repos))

	msg := fmt.Sprintf("Repos: %s.", workstream.Names(w.Repos))
	if err := a.tellRepos(w, added, gone); err != nil {
		msg += " The lead does not know yet: " + strings.TrimSuffix(err.Error(), ".") + "."
	}
	return msg, nil
}
