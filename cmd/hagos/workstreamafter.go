package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/workstream"
)

// To change the order of a workstream later (#365): hagos workstream after
// <piece> <other>=<state>. A piece in the queue then waits with its start, and
// one that has started waits with its merge. What it waited for before does not
// count any more.
//
// A new piece can only name ones that were there before it, so only here two
// pieces could come to wait for each other. The check for that and the change
// are one transaction of the queue, so two changes at once cannot make a circle
// either.

// workstreamAfter is hagos workstream after <piece> <other>=<state>..., or
// --now: then it waits for no other piece any more.
func (a *app) workstreamAfter(w workstream.Workstream, name string, refs []string) error {
	switch {
	case a.o.now && len(refs) > 0:
		return errors.New("--now takes the wait away, and <piece>=<state> gives a new one: pick one")
	case !a.o.now && len(refs) == 0:
		return fmt.Errorf("say what %s waits for: hagos workstream after %s <piece>=merged (or =released, =deployed). To let its PR merge without waiting, use --now", name, config.ShellQuote(name))
	}

	w.Ended = time.Time{} // one that ended has its pieces as they were then
	// From before the look, as in readOrder.
	from := time.Now().Add(-time.Minute).UnixNano()
	look, err := a.lookAtWork(true)
	if err != nil {
		return err
	}
	pieces := look.pieces(w)
	p, err := findPiece(w, pieces, name)
	if err != nil {
		return err
	}
	if a.o.now {
		return letMerge(p)
	}

	self := look.waiter(p)
	does := "merge"
	if p.Name == "" {
		does = "start"
	} else if err := canHold(p); err != nil {
		return err
	}
	db, err := workstream.DB()
	if err != nil {
		return err
	}
	after, waits, err := look.readAfter(db, w, pieces, "hagos workstream after", does, refs)
	if err != nil {
		return err
	}

	var refused error
	err = updateQueue(func(st *queueState) {
		if refused = look.checkCircle(w, pieces, st.Items, self, after); refused != nil {
			return
		}
		if p.Name != "" {
			refused = giveMergeOrder(p.Path, &mergeOrder{After: after, Read: from})
			return
		}
		refused = st.reorder(p, self.job, after, from, waits)
	})
	if err := errors.Join(refused, err); err != nil {
		return err
	}

	switch label := pieceLabel(p); {
	case p.Name != "" && waits != "":
		fmt.Printf("Hagos does not merge the PR of %s %s.\n", label, waits)
	case p.Name != "":
		fmt.Printf("All of that is so already, so the PR of %s does not wait now.\n", label)
	case waits != "":
		fmt.Printf("%s waits %s.\n", label, waits)
		warnNoWatch()
	default:
		fmt.Printf("All of that is so already, so %s starts when there is room.\n", label)
		warnNoWatch()
	}
	if it := (&queueState{Items: look.queue}).find(p.Queue); it != nil && p.Name == "" {
		if order := it.mergeOrder(); order != nil {
			waits, never := (&orderWatch{quick: true}).mergeNow(db, order, look.events, look.queue)
			if why := config.FirstNonEmpty(never, waits); why != "" {
				fmt.Printf("Its PR has an order of its own (--merge-after), which stays: %s. When the piece has started, you can change that too.\n", why)
			}
		}
	}
	return nil
}

// letMerge takes away what the merge of p waits for.
func letMerge(p workstream.Piece) error {
	if p.Name == "" {
		return fmt.Errorf("%s has not started: hagos queue start %d starts it now", pieceLabel(p), p.Queue)
	}
	if p.Path == "" || !hasMergeOrder(p.Path) {
		fmt.Printf("%s does not wait for another piece with its merge.\n", pieceLabel(p))
		return nil
	}

	if err := git.RemoveIn(p.Path, mergeOrderFile); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	fmt.Printf("%s does not wait for another piece any more. Its PR merges as in any other work.\n", pieceLabel(p))
	return nil
}

// canHold refuses a piece whose merge Hagos cannot hold back.
func canHold(p workstream.Piece) error {
	switch {
	case p.PRState == "merged":
		return fmt.Errorf("the PR of %s is merged already", pieceLabel(p))
	case !p.Open:
		return fmt.Errorf("%s is %s, so it has no merge to wait with", pieceLabel(p), p.Status)
	case p.Machine != "":
		return fmt.Errorf("%s runs on %s, and Hagos holds back only PRs of pieces on this machine", pieceLabel(p), p.Machine)
	case p.Path == "":
		return fmt.Errorf("Hagos does not find the worktree of %s", pieceLabel(p))
	}
	return nil
}

// giveMergeOrder gives the piece in worktree a new order for its merge, and the
// label for the releases in it: both or none.
func giveMergeOrder(worktree string, order *mergeOrder) error {
	r, err := git.Find(worktree)
	if err != nil {
		return err
	}

	undo := func() error { return nil }
	if task := readTaskJSON(worktree); task != nil {
		old := task.Labels[upgradesLabel]
		if label := addUpgrades(old, order.After); label != old {
			before := *task
			before.Labels = maps.Clone(task.Labels)
			undo = func() error { return writeTaskJSON(r, worktree, &before) }

			task.Labels[upgradesLabel] = label // a piece has labels
			if err := writeTaskJSON(r, worktree, task); err != nil {
				return errors.Join(err, undo())
			}
		}
	}

	if err := order.save(r, worktree); err != nil {
		return errors.Join(err, undo())
	}
	return nil
}

// reorder gives the queued piece p, with this job, a new order for its start.
func (st *queueState) reorder(p workstream.Piece, job string, after []afterPiece, from int64, waits string) error {
	label := pieceLabel(p)
	it := st.find(p.Queue)
	switch {
	case job == "":
		return fmt.Errorf("%s was queued by an older Hagos, and its order cannot be changed", label)
	case it == nil || it.Job != job || it.status() == "starting":
		return fmt.Errorf("%s left the queue, or starts just now. Look in hagos workstream show, and name it by its worktree when it has one", label)
	case it.Failed != "" && !it.gaveUp():
		return fmt.Errorf("%s could not start: %s\nIt waits for no other piece. hagos queue start %d tries again, hagos queue rm %d drops it", label, it.Failed, it.ID, it.ID)
	}

	it.Failed, it.Waits = "", waits
	it.After, it.AfterRead = after, from
	if waits == "" {
		it.After, it.AfterRead = nil, 0
	}
	it.addUpgrades(after)
	return nil
}

// gaveUp tells whether it failed as a piece it waited for never gets there
// (orderWatch.now), not in its own start.
func (it *queueItem) gaveUp() bool {
	return slices.ContainsFunc(it.After, func(c afterPiece) bool {
		never := c.never("start")
		return never != "" && strings.HasPrefix(it.Failed, never)
	})
}

// addUpgrades marks the packages in after on the item, as markUpgrades does at
// a start. A label the lead gave itself in another form stays as it is.
func (it *queueItem) addUpgrades(after []afterPiece) {
	old := it.labels()[upgradesLabel]
	label := addUpgrades(old, after)
	if label == old {
		return
	}

	const flag = "--label=" + upgradesLabel + "="
	if i := slices.Index(it.Args, flag+old); i >= 0 {
		it.Args[i] = flag + label
	} else {
		it.Args = append([]string{flag + label}, it.Args...)
	}
	if it.Labels != nil {
		it.Labels[upgradesLabel] = it.labels()[upgradesLabel]
	}
}

// mergeOrder is what the merge of the queued work waits for, or nil.
func (it *queueItem) mergeOrder() *mergeOrder {
	o, err := parseArgs(it.Args)
	if err != nil || o.mergeOrder == "" {
		return nil
	}
	var m mergeOrder
	if json.Unmarshal([]byte(o.mergeOrder), &m) != nil {
		return nil
	}
	return &m
}

// --- circles ---

// waiter is a piece, and what it waits for.
type waiter struct {
	label    string
	job      string
	repo     string
	worktree string // "" in the queue
	machine  string
	after    []afterPiece
}

// is tells whether c is this piece.
func (n waiter) is(c afterPiece) bool {
	if c.Job != "" && c.Job == n.job {
		return true
	}
	return n.worktree != "" && c.Worktree == n.worktree && c.Repo == n.repo && c.Machine == n.machine
}

// waiter is p, without what it waits for.
func (l *workLook) waiter(p workstream.Piece) waiter {
	n := waiter{label: pieceLabel(p), repo: p.Repo, worktree: p.Name, machine: config.FirstNonEmpty(p.Machine, fleet.LocalName())}
	if p.Name == "" {
		if it := (&queueState{Items: l.queue}).find(p.Queue); it != nil {
			n.job = it.Job
		}
	} else if p.Path != "" {
		if task := readTaskJSON(p.Path); task != nil {
			n.job = task.Job // others may know it only by that, when it started just now
		}
	}
	return n
}

// waiters are the pieces of w that wait for others. queue is the queue as it is
// now; one that left it since the look counts with what it had.
func (l *workLook) waiters(w workstream.Workstream, pieces []workstream.Piece, queue []*queueItem) []waiter {
	var out []waiter
	jobs := map[string]bool{}
	for _, it := range slices.Concat(queue, l.queue) {
		if it.labels()[workstreamLabel] != w.Name || jobs[it.Job] {
			continue
		}
		jobs[it.Job] = true
		n := waiter{label: pieceLabel(workstream.Piece{Queue: it.ID, Repo: it.Repo}), job: it.Job, repo: it.Repo}
		n.waitsFor(&mergeOrder{After: slices.Clone(it.After), Read: it.AfterRead}, l.events)
		n.waitsFor(it.mergeOrder(), l.events)
		out = append(out, n)
	}

	for _, p := range pieces {
		if p.Name == "" || p.Path == "" || !p.Open {
			continue
		}
		// One that cannot be read waits for ever anyway, until it is let go.
		order, _ := readMergeOrder(p.Path)
		n := l.waiter(p)
		n.waitsFor(order, l.events)
		out = append(out, n)
	}
	return out
}

// waitsFor adds what order names, with what happened to it since.
func (n *waiter) waitsFor(order *mergeOrder, evs []pluginEvent) {
	if order != nil {
		order.see(evs)
		n.after = append(n.after, order.After...)
	}
}

// checkCircle refuses an order where p waits for a piece that waits for p. What
// is merged waits for nothing.
func (l *workLook) checkCircle(w workstream.Workstream, pieces []workstream.Piece, queue []*queueItem, p waiter, after []afterPiece) error {
	all := l.waiters(w, pieces, queue)
	seen := make([]bool, len(all))

	var toP func(after []afterPiece) []string
	toP = func(after []afterPiece) []string {
		for _, c := range after {
			if c.Merged {
				continue
			}
			if p.is(c) {
				return []string{p.label}
			}
			for i, n := range all {
				if seen[i] || !n.is(c) {
					continue
				}
				seen[i] = true
				if way := toP(n.after); way != nil {
					return append([]string{n.label}, way...)
				}
			}
		}
		return nil
	}

	switch way := toP(after); len(way) {
	case 0:
		return nil
	case 1:
		return fmt.Errorf("%s cannot wait for itself", p.label)
	default:
		return fmt.Errorf("then none of them could ever merge: %s would wait for %s", p.label, strings.Join(way, ", which waits for "))
	}
}
