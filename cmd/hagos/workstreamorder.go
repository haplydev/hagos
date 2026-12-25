package main

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/store"
	"github.com/haplydev/hagos/internal/workstream"
)

// The order between the pieces of a workstream (#365). The lead starts a
// piece with --start-after auth=merged (or =released, =deployed), and it stays
// in the queue until that is so. With --merge-after it starts now, and its PR waits
// (workstreammerge.go).
//
// The queue is on the hub, so the machine that does the work needs to know
// nothing of it. What happens to the other piece comes from the event log,
// what is live from the deploys the hook got (deploy.go), and what is released
// from npm or the tags (workstreamrelease.go). When the other
// piece can never get there (its PR was closed, its worktree is gone), the
// waiting one fails as a start that failed: you and the lead are told, and
// hagos queue start starts it anyway. The order can be changed later
// (workstreamafter.go).

const (
	afterMerged   = "merged"
	afterReleased = "released" // on npm, or in a tag (workstreamrelease.go)
	afterDeployed = "deployed" // live in orderEnv

	// orderEnv is the only env that counts: a deploy to staging has not
	// reached the users.
	orderEnv = "production"

	orderRetry = time.Minute // before git is asked again after an error
)

// afterPiece is one thing a piece waits for: with its start or with its merge.
type afterPiece struct {
	Piece string `json:"piece"` // as hagos workstream show names it: "login (auth)"
	State string `json:"state"` // merged, released, deployed

	// Which piece: the job of one that was in the queue, else its worktree.
	Job      string `json:"job,omitempty"`
	Machine  string `json:"machine,omitempty"`
	Repo     string `json:"repo"`             // the folder name
	GitHub   string `json:"github,omitempty"` // owner/name
	Worktree string `json:"worktree,omitempty"`

	// For released: the repo's checkout, and its packages on npm with a comma
	// between them. With none, a tag says that it is released.
	Path     string `json:"path,omitempty"`
	Packages string `json:"packages,omitempty"`

	Merged bool   `json:"merged,omitempty"`
	Commit string `json:"commit,omitempty"` // the merge commit
	Gone   string `json:"gone,omitempty"`   // why it will never be merged
}

// is tells whether ev is about the piece. Once its worktree is known, that
// counts too: an agent that is started again there has no job.
func (c *afterPiece) is(ev pluginEvent) bool {
	if c.Job != "" && ev.Task != nil && ev.Task.Job == c.Job {
		return true
	}
	if c.Worktree == "" || ev.Machine != c.Machine || ev.Worktree != c.Worktree {
		return false
	}
	if c.GitHub != "" {
		return strings.EqualFold(ev.Repo, c.GitHub)
	}
	return ev.Repo[strings.LastIndex(ev.Repo, "/")+1:] == c.Repo
}

// see takes in what happened to the piece. It tells whether that changed
// something.
func (c *afterPiece) see(ev pluginEvent) bool {
	if c.Merged || !c.is(ev) {
		return false
	}
	was := *c

	if c.Worktree == "" && ev.Worktree != "" { // it left the queue
		c.Worktree, c.Machine = ev.Worktree, ev.Machine
		p := workstream.Piece{Name: ev.Worktree, Repo: c.Repo}
		if ev.Machine != fleet.LocalName() {
			p.Machine = ev.Machine
		}
		c.Piece = pieceLabel(p)
	}
	switch ev.Type {
	case "merged":
		c.Merged, c.Gone = true, ""
		if ev.PR != nil {
			c.Commit = ev.PR.Commit
		}
	case "closed":
		c.Gone = "its PR was closed without a merge"
	case "destroyed":
		if c.Gone == "" {
			c.Gone = "its worktree was removed, and Hagos did not see its PR merged"
		}
	}
	return *c != was
}

// never is why it will never be so, or "". does is what waits for it: start
// or merge.
func (c *afterPiece) never(does string) string {
	switch {
	case c.Gone != "":
		return fmt.Sprintf("it was to %s after %s was %s, but %s", does, c.Piece, c.State, c.Gone)
	case c.State != afterMerged && c.Merged && c.Commit == "":
		return fmt.Sprintf("it was to %s after %s was %s, but Hagos does not know the merge commit of its PR, so it cannot tell when that is", does, c.Piece, c.State)
	}
	return ""
}

func (c *afterPiece) text() string {
	if c.State == afterDeployed {
		return c.Piece + " is deployed to " + orderEnv
	}
	return c.Piece + " is " + c.State
}

// untilPrefix starts every reason an order gives, so the queue knows its own.
const untilPrefix = "until "

func untilText(parts []string) string { return untilPrefix + strings.Join(parts, ", and ") }

// --- at the start ---

// checkOrder refuses --start-after and --merge-after where they would do
// nothing.
func (o options) checkOrder() error {
	flag := "--start-after"
	if len(o.startAfter) == 0 {
		flag = "--merge-after"
	}

	switch {
	case len(o.startAfter) == 0 && len(o.mergeAfter) == 0:
		return nil
	case !isStart(o):
		return fmt.Errorf("%s is for new work, not for hagos %s", flag, o.args[0])
	case leadName() == "":
		return fmt.Errorf("%s is for the lead of a workstream, which says what a piece waits for", flag)
	case o.now && len(o.startAfter) > 0:
		return errors.New("--now starts the work at once and --start-after lets it wait: pick one")
	}
	return nil
}

// withoutOrder is argv without --start-after and --merge-after: once the order
// is checked, no other Hagos has to know of it.
func withoutOrder(argv []string) []string {
	var out []string
	for i := 0; i < len(argv); i++ {
		switch a := argv[i]; {
		case a == "--":
			return append(out, argv[i:]...)
		case a == "--start-after", a == "--merge-after":
			i++
		case strings.HasPrefix(a, "--start-after="), strings.HasPrefix(a, "--merge-after="):
		default:
			out = append(out, a)
		}
	}
	return out
}

// readOrder looks up what --start-after and --merge-after name in the pieces
// of w. waits says what is not so yet of --start-after, "" when the piece may
// start now.
func (a *app) readOrder(db *sql.DB, w workstream.Workstream) (waits string, err error) {
	if len(a.o.startAfter) == 0 && len(a.o.mergeAfter) == 0 {
		return "", nil
	}
	// From before the look, so nothing is missed between the two. To see an
	// event twice changes nothing.
	from := time.Now().Add(-time.Minute).UnixNano()
	look, err := a.lookAtWork(true)
	if err != nil {
		return "", err
	}
	pieces := look.pieces(w)

	merge, mergeWaits, err := look.readAfter(db, w, pieces, "--merge-after", "merge", a.o.mergeAfter)
	if err != nil {
		return "", err
	}
	if len(merge) > 0 {
		a.mergeOrder, a.mergeWaits = &mergeOrder{After: merge, Read: from}, mergeWaits
	}

	after, waits, err := look.readAfter(db, w, pieces, "--start-after", "start", a.o.startAfter)
	if err != nil {
		return "", err
	}
	if waits != "" {
		a.after, a.afterRead, a.afterWaits = after, from, waits
	}
	a.waitsFor = slices.Concat(after, merge)
	return waits, nil
}

// readAfter reads what args name in pieces. does is what waits for them: start
// or merge. waits says what is not so yet, "" when all is.
func (l *workLook) readAfter(db *sql.DB, w workstream.Workstream, pieces []workstream.Piece, flag, does string, args []string) (after []afterPiece, waits string, err error) {
	for _, arg := range args {
		c, err := l.afterPiece(db, w, pieces, flag, arg)
		if err != nil {
			return nil, "", err
		}
		if !slices.Contains(after, c) {
			after = append(after, c)
		}
	}

	waits, never := (&orderWatch{}).now(db, does, after, l.queue)
	if never != "" {
		return nil, "", errors.New(never)
	}
	return after, waits, nil
}

// afterPiece reads one <piece>=<state>, given to flag. It refuses what
// would wait for ever.
func (l *workLook) afterPiece(db *sql.DB, w workstream.Workstream, pieces []workstream.Piece, flag, arg string) (afterPiece, error) {
	i := strings.LastIndex(arg, "=")
	if i <= 0 || !slices.Contains([]string{afterMerged, afterReleased, afterDeployed}, arg[i+1:]) {
		return afterPiece{}, fmt.Errorf("%s takes <piece>=merged, <piece>=released or <piece>=deployed (got %q)", flag, arg)
	}
	name, state := arg[:i], arg[i+1:]
	p, err := findPiece(w, pieces, name)
	if err != nil {
		return afterPiece{}, err
	}

	c := afterPiece{Piece: pieceLabel(p), State: state, Machine: config.FirstNonEmpty(p.Machine, fleet.LocalName()), Repo: p.Repo, Worktree: p.Name}
	checkout := ""
	if i := slices.IndexFunc(w.Repos, func(r workstream.Repo) bool { return r.Name == p.Repo }); i >= 0 {
		c.GitHub, checkout = w.Repos[i].GitHub, w.Repos[i].Path
		if c.GitHub == "" && w.Repos[i].Path != "" {
			return c, fmt.Errorf("%s has no origin on GitHub, so Hagos never sees a merge there", p.Repo)
		}
	}
	switch state {
	case afterDeployed:
		if err := deploysKnown(db, c.GitHub, p.Repo); err != nil {
			return c, err
		}
	case afterReleased:
		if checkout == "" {
			return c, fmt.Errorf("%s is not on this machine, so Hagos cannot see when it is released. Use =merged", p.Repo)
		}
		packages, err := releasePackages(checkout, p.Repo)
		if err != nil {
			return c, err
		}
		c.Path, c.Packages = checkout, strings.Join(packages, ",")
	}

	if p.Name == "" {
		it := (&queueState{Items: l.queue}).find(p.Queue)
		switch {
		case p.Status == "failed":
			return c, fmt.Errorf("%s could not start: start it first (hagos queue start %d), or drop it", c.Piece, p.Queue)
		case it == nil || it.Job == "":
			return c, fmt.Errorf("%s was queued by an older Hagos, which gave it no id to follow it by. Wait until it has started", c.Piece)
		}
		c.Job, c.Machine = it.Job, ""
		return c, nil
	}

	// The PR it has now. An earlier one of the same worktree does not count.
	for _, ev := range l.events {
		if ev.Type == "merged" && c.is(ev) && ev.PR != nil && ev.PR.URL == p.PR {
			c.Merged, c.Commit = true, ev.PR.Commit
		}
	}
	c.Merged = c.Merged || p.PRState == "merged"
	if !c.Merged && !p.Open {
		return c, fmt.Errorf("%s is %s without a merge, so there is nothing to wait for", c.Piece, p.Status)
	}
	return c, nil
}

// findPiece is the piece called name: its worktree (also with @machine or
// repo/ in front), its number in the queue, or its repo when that has one
// piece only.
func findPiece(w workstream.Workstream, pieces []workstream.Piece, name string) (workstream.Piece, error) {
	number, _ := strconv.Atoi(strings.TrimPrefix(name, "#"))
	var found, inRepo []workstream.Piece
	for _, p := range pieces {
		full := p.Name
		if p.Machine != "" {
			full += "@" + p.Machine
		}
		switch {
		case p.Name == "" && number > 0 && p.Queue == number,
			p.Name != "" && slices.Contains([]string{p.Name, full, p.Repo + "/" + p.Name, p.Repo + "/" + full}, name):
			found = append(found, p)
		case p.Repo == name:
			inRepo = append(inRepo, p)
		}
	}
	if len(found) == 0 {
		found = inRepo
	}

	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return workstream.Piece{}, fmt.Errorf("%s has no piece %s. It has: %s", w.Name, name, config.OrDash(pieceNames(pieces)))
	}
	return workstream.Piece{}, fmt.Errorf("%s has more than one piece %s: %s. Name one as <repo>/<name> or <name>@<machine>, or by its number in the queue", w.Name, name, pieceNames(found))
}

// deploysKnown refuses to wait for a deploy of a repo when Hagos has not
// been told of one before: then most likely nothing tells it.
func deploysKnown(db *sql.DB, github, repo string) error {
	live, err := liveDeploys(db, github)
	if err != nil {
		return err
	}
	if len(live) == 0 {
		return fmt.Errorf("Hagos was never told of a deploy of %s to %s, so it cannot see when that happens. The deploy tool must call the deploy hook (docs/deploys.md), or use =merged", repo, orderEnv)
	}
	return nil
}

// liveDeploys are the commits that are live now: for each app of the repo
// the last deploy that succeeded.
func liveDeploys(db *sql.DB, github string) ([]deployRow, error) {
	rows, err := db.Query(`SELECT path, sha FROM deploys WHERE id IN (
		SELECT MAX(id) FROM deploys WHERE repo = ? COLLATE NOCASE AND env = ? AND status = 'succeeded' GROUP BY app)`, github, orderEnv)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []deployRow
	for rows.Next() {
		var d deployRow
		if err := rows.Scan(&d.Path, &d.Commit); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// enqueueAfter puts the piece in the queue until what it waits for is so.
func (a *app) enqueueAfter(argv []string, repo, primary, waits string) error {
	it := a.newQueueItem(argv, repo, primary)
	if _, err := addToQueue(it); err != nil {
		return err
	}
	fmt.Printf("Queued as #%d. It waits %s.\n", it.ID, waits)
	fmt.Printf("Another piece can wait for it: --start-after %d=merged. hagos queue start %d starts it now.\n", it.ID, it.ID)
	warnNoWatch()
	return nil
}

// --- in the queue ---

// orderWatch tells the queue which pieces must wait for others.
type orderWatch struct {
	read  map[string]orderRead // by job: how far in the event log
	asked map[string]orderAsk  // merge commit and live commit → is it in there

	// quick asks no network: for what is shown on every refresh. What it
	// cannot tell counts as not so yet.
	quick bool
}

// orderRead is how far the log is read for the order an item had then
// (queueItem.AfterRead). For another order it says nothing.
type orderRead struct{ order, to int64 }

type orderAsk struct {
	live bool
	err  error
	at   time.Time
}

// waits says why it may not start yet, or that it never will.
func (o *orderWatch) waits(it *queueItem, queue []*queueItem) (waits, never string) {
	if err := o.catchUp(it); err != nil {
		return untilPrefix + "Hagos can see what happened to the pieces before it: " + err.Error(), ""
	}
	db, err := store.Default()
	if err != nil {
		return untilPrefix + "the state database can be read: " + err.Error(), ""
	}
	return o.now(db, "start", it.After, queue)
}

// catchUp takes in the events since the last time. What changed is saved
// with how far it read, so a restart goes on from there.
func (o *orderWatch) catchUp(it *queueItem) error {
	from := it.AfterRead
	if read := o.read[it.Job]; read.order == from {
		from = max(from, read.to)
	}
	evs, err := readEventLog(from)
	if err != nil {
		return err
	}

	after, read, changed := slices.Clone(it.After), from, false
	settled := time.Now().Add(-newsSettle).UnixNano() // younger ones may still be on their way to the log
	for _, ev := range evs {
		at := eventNanos(ev.ID)
		if at > settled {
			break
		}
		read = at
		for i := range after {
			changed = after[i].see(ev) || changed
		}
	}
	if changed {
		if err := updateQueue(func(st *queueState) {
			if found := st.find(it.ID); found != nil && found.Job == it.Job && found.AfterRead == it.AfterRead {
				found.After, found.AfterRead = after, read
			}
		}); err != nil {
			return err
		}
		it.After, it.AfterRead = after, read
	}
	if o.read == nil {
		o.read = map[string]orderRead{}
	}
	o.read[it.Job] = orderRead{order: it.AfterRead, to: read}
	return nil
}

// now is what is not so yet of after, or why it never will be. A rollback
// makes a piece that was live wait again; a release stays one. does is what
// waits: start or merge.
func (o *orderWatch) now(db *sql.DB, does string, after []afterPiece, queue []*queueItem) (waits, never string) {
	var parts []string
	for _, c := range after {
		if never := c.never(does); never != "" {
			return "", never
		}
		note := ""
		switch {
		case !c.Merged:
			note = c.lookInQueue(queue)
		case c.State == afterMerged:
			continue
		default:
			so, err := o.reached(db, c)
			if so {
				continue
			}
			note = " (merged)"
			if err != nil {
				note = " (Hagos cannot tell now: " + err.Error() + ")"
			}
		}
		parts = append(parts, c.text()+note)
	}
	if len(parts) == 0 {
		return "", ""
	}
	return untilText(parts), ""
}

// leftQueue is so for a moment when a piece starts, and for good when it was
// dropped from the queue.
const leftQueue = " (it left the queue, and Hagos has not seen its worktree yet)"

// lookInQueue says how a piece is that has not started yet, and names it by
// its number now: one that went back in the queue has a new one.
func (c *afterPiece) lookInQueue(queue []*queueItem) (note string) {
	if c.Worktree != "" {
		return ""
	}

	var it *queueItem
	for _, q := range queue { // the last: the old one may not be gone yet
		if q.Job == c.Job {
			it = q
		}
	}
	if it == nil {
		return leftQueue
	}

	c.Piece = pieceLabel(workstream.Piece{Queue: it.ID, Repo: c.Repo})
	if it.Failed != "" {
		return " (it could not start)"
	}
	return ""
}

// reached tells whether c's merged PR is released, or deployed.
func (o *orderWatch) reached(db *sql.DB, c afterPiece) (bool, error) {
	if c.State == afterReleased {
		return released(db, c, o.quick)
	}
	return o.live(db, c)
}

// live tells whether c's PR is in what is deployed now. For a repo with more
// apps, one that has it is enough: Hagos cannot tell which app a PR is for.
func (o *orderWatch) live(db *sql.DB, c afterPiece) (bool, error) {
	deploys, err := liveDeploys(db, c.GitHub)
	if err != nil {
		return false, err
	}
	if o.asked == nil {
		o.asked = map[string]orderAsk{}
	}

	var failed error
	for _, d := range deploys {
		key := c.Commit + "|" + d.Path + "|" + d.Commit
		ask, ok := o.asked[key]
		if !ok || (ask.err != nil && time.Since(ask.at) > orderRetry) {
			ask = orderAsk{at: time.Now()}
			if !o.quick {
				ask.err = haveCommits(d.Path, c.Commit, d.Commit)
			}
			if ask.err == nil {
				ask.live, ask.err = isAncestor(d.Path, c.Commit, d.Commit)
			}
			if o.quick {
				ask.err = nil // the watch service gets the commits, and says when it cannot
			}
			o.asked[key] = ask
		}
		if ask.live {
			return true, nil
		}
		if ask.err != nil {
			failed = ask.err
		}
	}
	return false, failed
}

// waitingFor are the items of the queue that wait for the piece with job,
// which has not started.
func (st *queueState) waitingFor(job string) []*queueItem {
	var out []*queueItem
	for _, it := range st.Items {
		if job != "" && it.Failed == "" && slices.ContainsFunc(it.After, func(c afterPiece) bool { return c.Job == job && c.Worktree == "" }) {
			out = append(out, it)
		}
	}
	return out
}

// orderedStreams are the workstreams with a piece that waits for another one:
// in the queue, or here with its merge. It does that also when the workstream
// ended (--force), so the watch must go on to follow the PRs.
func orderedStreams() ([]string, error) {
	q, err := loadQueue()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, it := range q.Items {
		if name := it.labels()[workstreamLabel]; name != "" && len(it.After) > 0 && it.Failed == "" {
			names = append(names, name)
		}
	}

	seen, _ := readEventState() // none yet: then nothing was followed before
	for _, wt := range seen.Worktrees {
		if wt.Machine != fleet.LocalName() || wt.Task == nil || wt.Task.Labels[workstreamLabel] == "" {
			continue
		}
		if hasMergeOrder(wt.Path) {
			names = append(names, wt.Task.Labels[workstreamLabel])
		}
	}
	return names, nil
}
