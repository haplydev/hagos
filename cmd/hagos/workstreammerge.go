package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/store"
	"github.com/haplydev/hagos/internal/workstream"
)

// The order of the merges in a workstream (#365). With --merge-after
// auth=merged (or =released, =deployed) the lead starts a piece now, and Hagos
// does not merge its PR before that is so: not the watch service, not the Merge button.
// A merge on GitHub itself it cannot stop.
//
// The order is a file in the piece's worktree, written once, before its agent
// starts. How far the other pieces are is worked out from the event log each
// time, which is kept for good, so nothing has to be saved. The log is on this
// machine, so the piece runs here too.
//
// A piece can only wait for one that was there before it, and one that is
// there gets no order later, so two never wait for each other.

const mergeOrderFile = ".hagos/merge-after.json"

// mergeOrder is what the merge of a piece waits for.
type mergeOrder struct {
	After []afterPiece `json:"after"` // as they were when the piece was started
	Read  int64        `json:"read"`  // from here on the event log says how they are now
}

// addTo puts the order in the arguments of the start, for the queue.
func (m *mergeOrder) addTo(argv []string) ([]string, error) {
	if m == nil {
		return argv, nil
	}
	data, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return append([]string{"--merge-order=" + string(data)}, argv...), nil
}

// save writes the order in a new worktree.
func (m *mergeOrder) save(r *git.Repo, worktree string) error {
	if m == nil {
		return nil
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if err := git.WriteIn(worktree, mergeOrderFile, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return r.ExcludePath(worktree, ".hagos/")
}

// sameAs refuses to give an order to a worktree that is there already: another
// piece may wait for that one. Fine when it has this order, from a start that
// failed after the worktree was made.
func (m *mergeOrder) sameAs(worktree string) error {
	if m == nil {
		return nil
	}
	has, err := readMergeOrder(worktree)
	if err != nil {
		return err
	}
	if has != nil && has.Read == m.Read && slices.Equal(has.After, m.After) {
		return nil
	}
	return fmt.Errorf("--merge-after is for a new piece, and %s is there already. Start it under another name (-b), or without --merge-after", config.Tilde(worktree))
}

// readMergeOrder is the order of the piece in worktree, or nil.
func readMergeOrder(worktree string) (*mergeOrder, error) {
	data, err := git.ReadIn(worktree, mergeOrderFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m mergeOrder
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", mergeOrderFile, err)
	}
	return &m, nil
}

// hasMergeOrder is also true when the order cannot be read.
func hasMergeOrder(worktree string) bool {
	m, err := readMergeOrder(worktree)
	return m != nil || err != nil
}

// mergeOrderHere keeps a piece with --merge-after on this machine, also one
// that hagos queue start starts. It waits for room there, unless the lead gave
// --on local itself.
func (a *app) mergeOrderHere(repo, primary string) error {
	if len(a.o.mergeAfter) == 0 && a.o.mergeOrder == "" {
		return nil
	}
	const why = "a piece with --merge-after runs on this machine, where Hagos sees how the other pieces are"
	if primary == "" {
		return fmt.Errorf("%s, and %s is only on another one", why, repo)
	}
	if a.o.on != "" {
		if m, err := fleet.FindMachine(a.cfg, a.o.on); err != nil || !m.Local {
			return fmt.Errorf("%s: drop --on %s", why, a.o.on)
		}
		return nil
	}
	a.o.on, a.hereOnly = "local", true
	return nil
}

// see takes in what happened to the pieces.
func (m *mergeOrder) see(evs []pluginEvent) {
	for _, ev := range evs {
		if eventNanos(ev.ID) <= m.Read {
			continue
		}
		for i := range m.After {
			m.After[i].see(ev)
		}
	}
}

// mergeTurn says why the PR of the piece in worktree may not merge yet, or
// that it never may. Both are "" when it may, and for work with no order.
func (o *orderWatch) mergeTurn(worktree string) (waits, never string, err error) {
	order, err := readMergeOrder(worktree)
	if order == nil || err != nil {
		return "", "", err
	}
	evs, err := readEventLog(order.Read)
	if err != nil {
		return "", "", err
	}
	queue, err := loadQueue()
	if err != nil {
		return "", "", err
	}
	db, err := store.Default()
	if err != nil {
		return "", "", err
	}
	waits, never = o.mergeNow(db, order, evs, queue.Items)
	return waits, never, nil
}

func (o *orderWatch) mergeNow(db *sql.DB, order *mergeOrder, evs []pluginEvent, queue []*queueItem) (waits, never string) {
	order.see(evs)
	return o.now(db, "merge", order.After, queue)
}

// mergeBlock is mergeTurn as a reason not to merge.
func (o *orderWatch) mergeBlock(worktree string) mergeBlock {
	waits, never, err := o.mergeTurn(worktree)
	switch {
	case err != nil:
		return mergeBlock{reason: "Hagos cannot see if another piece must merge first: " + err.Error(), next: letGoNext(worktree)}
	case never != "":
		return mergeBlock{reason: never, next: letGoNext(worktree)}
	case waits != "":
		b := mergeBlock{reason: "its workstream holds it back " + waits}
		if strings.Contains(waits, leftQueue) { // most likely dropped, when it stays so
			b.next, b.after = letGoNext(worktree), githubBlockDelay
		}
		return b
	}
	return mergeBlock{}
}

// letGoNext says how the PR of the piece in worktree can merge at once.
func letGoNext(worktree string) string {
	cmd := "hagos workstream after " + filepath.Base(worktree) + " --now"
	if task := readTaskJSON(worktree); task != nil && task.Labels[workstreamLabel] != "" {
		cmd += " --workstream " + task.Labels[workstreamLabel]
	}
	return "To merge it anyway, run " + cmd + " first."
}

// shipOrderNote is what ship says of the order, or "".
func shipOrderNote(worktree string) string {
	b := (&orderWatch{quick: true}).mergeBlock(worktree)
	if b.reason == "" {
		return ""
	}
	return strings.TrimSpace("Hagos does not merge it now: " + b.reason + ". " + b.next)
}

// addMergeWaits says of the pieces here what their merge waits for, for what
// people look at. It asks no network, as the phone app looks often.
func (l *workLook) addMergeWaits(pieces []workstream.Piece) {
	o := &orderWatch{quick: true}
	for i := range pieces {
		p := &pieces[i]
		if !p.Open || p.Name == "" || p.Path == "" {
			continue
		}
		order, err := readMergeOrder(p.Path)
		if order == nil && err == nil {
			continue
		}

		var waits, never string
		if err == nil {
			var db *sql.DB
			if db, err = store.Default(); err == nil {
				waits, never = o.mergeNow(db, order, l.events, l.queue)
			}
		}
		switch {
		case err != nil:
			p.Waits = "Hagos cannot see if another piece must merge first: " + err.Error()
		case never != "":
			p.Waits = never
		case waits != "":
			p.Waits, p.Ordered = "its merge waits "+waits, true
		}
	}
}

// heldForGood names the pieces here that were to merge after the piece of ev,
// which ended without a merge.
func heldForGood(w workstream.Workstream, ev pluginEvent, worktrees map[string]worktreeState) []string {
	mine := map[string]string{workstreamLabel: w.Name}
	var names []string
	for _, key := range config.SortedKeys(worktrees) {
		wt := worktrees[key]
		if wt.Machine != fleet.LocalName() || !hasLabels(wt.Task, mine) || prEndReason(wt.PR, wt.PRState) != "" {
			continue
		}
		order, err := readMergeOrder(wt.Path)
		if order == nil || err != nil {
			continue
		}
		evs, err := readEventLog(order.Read)
		if err != nil {
			continue
		}
		order.see(evs)
		if slices.ContainsFunc(order.After, func(c afterPiece) bool { return c.Gone != "" && c.is(ev) }) {
			names = append(names, oneLine(termSafe(wt.Name)))
		}
	}
	return names
}

// workstreamAfter is hagos workstream after <piece> --now: its PR waits for no
// other piece any more.
func (a *app) workstreamAfter(w workstream.Workstream, name string) error {
	if !a.o.now {
		return errors.New("hagos workstream after <piece> --now lets its PR merge without the pieces it waits for. What a new piece waits for, the lead says when it starts it (--start-after, --merge-after)")
	}
	w.Ended = time.Time{} // one that ended has its pieces as they were then
	pieces, err := a.piecesOf(w, true)
	if err != nil {
		return err
	}
	p, err := findPiece(w, pieces, name)
	if err != nil {
		return err
	}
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
