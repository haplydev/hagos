package main

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"text/tabwriter"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/loop"
	"github.com/haplydev/hagos/internal/store"
)

// The queue holds new work that found no room: every machine that may take
// it is full (max_agents, or max_working agents at work), or busy (its load
// is over max_load, also when it is under the other two). The watch service
// tries it in queue order once a machine has room again. A pool
// ([pools.<name>], pool.go) makes a machine for such work.
//
// Due loop runs wait in the same queue, so they take turns with other work.
// The loop runner puts them in; when one's turn comes and this machine has
// room, the queue sets Go, and the loop runner starts it on its next tick
// (it writes the run's prompt then, from the newest results). It lives on the machine you started the work from
// (the hub), which places it like `hagos <task>` would.

const (
	queueStartTimeout = 30 * time.Minute // a start that takes longer was cut off
	queueFleetCheck   = 30 * time.Second // how often the queue asks other machines for room
	queueSettle       = time.Minute      // after a start: a new agent is not working yet, so it does not count for max_working, nor for the load (a 1-minute average)
)

type queueItem struct {
	ID       int       `json:"id"`
	Added    time.Time `json:"added"`
	Repo     string    `json:"repo"`
	Primary  string    `json:"primary,omitempty"`   // the repo here; "" when only another machine has it
	On       string    `json:"on,omitempty"`        // --on as given
	HereOnly bool      `json:"here_only,omitempty"` // On is this machine as it can run nowhere else, not as you named it
	Args     []string  `json:"args"`                // Hagos' arguments, without --on, --repo and --session
	Task     string    `json:"task"`                // task text for --detach and failed events
	Title    string    `json:"title,omitempty"`     // display title for an internal plugin run
	Starting time.Time `json:"starting,omitzero"`
	Failed   string    `json:"failed,omitempty"` // why it could not start; the watch service leaves it then
	Waits    string    `json:"waits,omitempty"`  // why it waits, when not for room (machines down, a broken config)
	Loop     string    `json:"loop,omitempty"`   // a due run of this loop (repo/loop); the loop runner starts it
	Go       bool      `json:"go,omitempty"`     // the loop run's turn came: the loop runner starts it

	// Work started with --detach: the id the caller got, which the started
	// and failed events have as task.job, and its --label marks.
	// A piece of a workstream always has an id, so another can wait for it.
	Job    string            `json:"job,omitempty"`
	Labels map[string]string `json:"labels,omitempty"`

	// A piece of a workstream: what it waits for (workstreamorder.go), and
	// how far in the event log that is looked up.
	After     []afterPiece `json:"after,omitempty"`
	AfterRead int64        `json:"after_read,omitempty"`

	// A child of an agent: how many that agent may have open at once. Its
	// labels say which agent. 0 for other work.
	MaxChildren int `json:"max_children,omitempty"`

	order int // the order the watch service saw when it read this item
}

func newJobID() string { return "j" + strconv.FormatInt(time.Now().UnixNano(), 36) }

type queueState struct {
	Last  int          `json:"last"` // the last ID handed out
	Items []*queueItem `json:"items"`

	order     int
	skipLoops []string // pending loop runs removed by hand
}

// The rank of each item at the last write, and a revision that changes
// only on a move. A watch pass may start several items in order.
type queueOrder struct {
	Revision int
	Rank     map[string]int
}

// The queue is in Hagos' state database (internal/store), so every
// change is one transaction: the CLI, the watch service and the phone
// server can change it at the same time. It was in queue.json before; the
// first Hagos that uses the database takes that in (importQueueJSON).

// queueJSON is where the queue was before the state database.
func queueJSON() string { return filepath.Join(config.StateDir(), "queue.json") }

// queueImported has the databases this process has seen queue.json taken
// into, so it looks only once.
var queueImported sync.Map

func queueDB() (*sql.DB, error) {
	db, err := store.Default()
	if err != nil {
		return nil, err
	}
	if _, done := queueImported.Load(store.Path()); done {
		return db, nil
	}
	if err := importQueueJSON(db, queueJSON()); err != nil {
		return nil, err
	}
	queueImported.Store(store.Path(), true)
	return db, nil
}

// importQueueJSON moves the queue from queue.json, which an older Hagos
// wrote, into the database. It runs once per database: the same
// transaction notes that it ran. The file is kept, as queue.json.imported.
func importQueueJSON(db *sql.DB, file string) error {
	read := false
	err := store.Tx(db, func(tx *sql.Tx) error {
		if _, done, err := store.Meta(tx, "queue.imported"); err != nil || done {
			return err
		}
		data, err := os.ReadFile(file)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			// Tried again next time.
			return fmt.Errorf("could not take in the old queue: %w\nMake it readable, or move it away to start with an empty queue", err)
		default:
			read = true
			old := &queueState{}
			if err := json.Unmarshal(data, old); err != nil {
				// The old Hagos read such a file as an empty queue too.
				fmt.Fprintf(os.Stderr, "warning: %s is not a queue (%v); starting with an empty queue, the file is kept as %s.imported\n", config.Tilde(file), err, filepath.Base(file))
			} else if err := writeQueue(tx, old); err != nil {
				return err
			}
		}
		return store.SetMeta(tx, "queue.imported", time.Now().UTC().Format(time.RFC3339))
	})
	if err == nil && read {
		_ = os.Rename(file, file+".imported") // the database has it; this file is only read once anyway
	}
	return err
}

type queryer interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

func readQueue(q queryer) (*queueState, error) {
	// Read the order first. If it changes before the items are read, the
	// watch service will see that when it tries to claim one (same).
	order, _, err := store.Meta(q, "queue.order")
	if err != nil {
		return nil, err
	}
	st := &queueState{}
	rows, err := q.Query(`SELECT id, item FROM queue ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int
		var data string
		if err := rows.Scan(&id, &data); err != nil {
			return nil, err
		}
		it := &queueItem{}
		if err := json.Unmarshal([]byte(data), it); err != nil {
			return nil, fmt.Errorf("queue item #%d: %w", id, err)
		}
		it.ID = id
		st.Items = append(st.Items, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if order != "" {
		var saved queueOrder
		if err := json.Unmarshal([]byte(order), &saved); err != nil {
			return nil, fmt.Errorf("queue order: %w", err)
		}
		st.order = saved.Revision
		positions := make(map[int]int, len(st.Items))
		for _, it := range st.Items {
			it.order = st.order
			positions[it.ID] = cmp.Or(saved.Rank[it.key()], it.ID)
		}
		slices.SortStableFunc(st.Items, func(a, b *queueItem) int {
			return cmp.Compare(positions[a.ID], positions[b.ID])
		})
	}
	last, _, err := store.Meta(q, "queue.last")
	if err != nil {
		return nil, err
	}
	if last != "" {
		if st.Last, err = strconv.Atoi(last); err != nil {
			return nil, fmt.Errorf("queue.last %q: %w", last, err)
		}
	}
	return st, nil
}

// writeQueue replaces the queue with st. The queue is short, so it writes
// all of it.
func writeQueue(tx *sql.Tx, st *queueState) error {
	if _, err := tx.Exec(`DELETE FROM queue`); err != nil {
		return err
	}
	for _, it := range st.Items {
		data, err := json.Marshal(it)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO queue (id, item) VALUES (?, ?)`, it.ID, string(data)); err != nil {
			return fmt.Errorf("queue item #%d: %w", it.ID, err)
		}
	}
	// Keep the order apart from the items: even an older CLI that rewrites
	// all their JSON when it appends work leaves the order alone. New IDs
	// are larger than every rank. An empty queue starts over.
	if st.order > 0 && len(st.Items) == 0 {
		if _, err := tx.Exec(`DELETE FROM meta WHERE key = 'queue.order'`); err != nil {
			return err
		}
	} else if st.order > 0 {
		saved := queueOrder{Revision: st.order, Rank: make(map[string]int, len(st.Items))}
		for i, it := range st.Items {
			saved.Rank[it.key()] = i + 1
		}
		data, err := json.Marshal(saved)
		if err != nil {
			return err
		}
		if err := store.SetMeta(tx, "queue.order", string(data)); err != nil {
			return err
		}
	}
	return store.SetMeta(tx, "queue.last", strconv.Itoa(st.Last))
}

func loadQueue() (*queueState, error) {
	db, err := queueDB()
	if err != nil {
		return nil, err
	}
	return readQueue(db)
}

// updateQueue changes the queue in one transaction: f gets the queue as it
// is, and what f leaves is saved. Another change waits until this one is
// done.
func updateQueue(f func(st *queueState)) error {
	return changeQueue(func(st *queueState) error {
		f(st)
		return nil
	})
}

func changeQueue(f func(st *queueState) error) error {
	db, err := queueDB()
	if err != nil {
		return err
	}
	return store.Tx(db, func(tx *sql.Tx) error {
		st, err := readQueue(tx)
		if err != nil {
			return err
		}
		if err := f(st); err != nil {
			return err
		}
		if len(st.Items) == 0 {
			st.Last = 0 // keeps the numbers short
		}
		if err := writeQueue(tx, st); err != nil {
			return err
		}
		// The loop runner would put a due run back. Cancel it only after
		// the queue writes succeeded, and roll them back if skipping fails.
		if len(st.skipLoops) > 0 {
			return loop.Update(func(loops *loop.State) {
				for _, key := range st.skipLoops {
					loops.Entry(key).CancelPending()
				}
			})
		}
		return nil
	})
}

func (st *queueState) find(id int) *queueItem {
	for _, it := range st.Items {
		if it.ID == id {
			return it
		}
	}
	return nil
}

// Numbers start over when the queue empties. A phone or watch pass may
// still have a copy of the last item with this number.
func (it *queueItem) key() string {
	return fmt.Sprintf("%d/%d", it.ID, it.Added.UnixNano())
}

// same is the waiting item the watch saw, unless it was removed, edited,
// moved, started by hand or given another order (hagos workstream after).
func (st *queueState) same(it *queueItem) *queueItem {
	if found := st.find(it.ID); found != nil && found.waiting() && found.Added.Equal(it.Added) &&
		found.order == it.order && found.Task == it.Task && found.AfterRead == it.AfterRead {
		return found
	}
	return nil
}

// A start already claimed can finish even if the waiting work was moved.
func (st *queueState) sameStart(it *queueItem) *queueItem {
	if found := st.find(it.ID); found != nil && found.Added.Equal(it.Added) && found.Starting.Equal(it.Starting) {
		return found
	}
	return nil
}

func (st *queueState) remove(id int) {
	st.Items = slices.DeleteFunc(st.Items, func(it *queueItem) bool { return it.ID == id })
}

func (st *queueState) drop(it *queueItem) {
	if it.Loop != "" {
		st.skipLoops = append(st.skipLoops, it.Loop)
	}
	st.remove(it.ID)
}

// waiting tells whether the watch service may start it.
func (it *queueItem) waiting() bool {
	return it.Failed == "" && it.Starting.IsZero() && !it.Go
}

// stuck tells whether its start was cut off, like when the watch service
// stopped meanwhile. It may have started anyway, so it is not tried again.
func (it *queueItem) stuck(now time.Time) bool {
	return it.Failed == "" && !it.Starting.IsZero() && now.Sub(it.Starting) > queueStartTimeout
}

func (it *queueItem) status() string {
	switch {
	case it.Failed != "":
		return "failed"
	case !it.Starting.IsZero() || it.Go:
		return "starting"
	}
	return "waiting"
}

// repoArg is --repo for starting it: the path here, else the name.
func (it *queueItem) repoArg(local bool) string {
	if local && it.Primary != "" {
		return it.Primary
	}
	return it.Repo
}

// queueArgs is argv without what the queue sets itself when it starts the
// work: where (--on, --repo), the herdr session, and --now. --detach and
// the output format were for the call that put it in the queue.
func queueArgs(argv []string) []string {
	var out []string
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		name, _, hasValue := strings.Cut(a, "=")
		switch {
		case a == "--":
			return append(out, argv[i:]...)
		case a == "--now", a == "--detach":
			continue
		case slices.Contains([]string{"--on", "--session", "--repo", "-r", "-o", "--output", "--job", "--start-after"}, a):
			i++
			continue
		case hasValue && slices.Contains([]string{"--on", "--session", "--repo", "--output", "--job", "--start-after"}, name):
			continue
		case strings.HasPrefix(a, "-o") && !strings.HasPrefix(a, "--"): // -ojson
			continue
		}
		// The queue starts the work from another folder.
		if a == "--attach" && i+1 < len(argv) {
			if abs, err := filepath.Abs(argv[i+1]); err == nil {
				out = append(out, a, abs)
				i++
				continue
			}
		} else if name == "--attach" && hasValue {
			if abs, err := filepath.Abs(a[len(name)+1:]); err == nil {
				out = append(out, name+"="+abs)
				continue
			}
		}
		out = append(out, a)
	}
	return out
}

const pluginRunPrefix = "https://hagos.invalid/"

// newQueueItem keeps the plugin's title with the work. Listing the queue
// should not need the plugin or its (possibly expired) resolve cache.
func (a *app) newQueueItem(argv []string, repo, primary string) *queueItem {
	task := strings.Join(a.o.args, " ")
	if task == "" && a.o.branch != "" {
		task = "-b " + a.o.branch
	}

	it := &queueItem{
		Added: time.Now(), Repo: repo, Primary: primary, On: a.o.on, HereOnly: a.hereOnly,
		Args: queueArgs(argv), Task: config.FirstNonEmpty(task, "(no task)"),
		Job: a.o.job, MaxChildren: a.maxChildren,
	}
	if r := a.resolved; r != nil && strings.HasPrefix(r.URL, pluginRunPrefix) {
		it.Title = printable(oneLine(r.Title))
	}
	// One that goes back in the queue (hagos queue start by the lead or the
	// parent, at the limit) keeps its id: others may wait for it.
	if it.Job == "" && a.o.labels[workstreamLabel] != "" {
		it.Job = newJobID()
	}
	if it.After, it.AfterRead = a.after, a.afterRead; len(it.After) > 0 {
		it.Waits = a.afterWaits
	}
	return it
}

// addToQueue gives it a number and puts it last. ahead is how many wait
// before it.
func addToQueue(it *queueItem) (ahead int, err error) {
	err = updateQueue(func(st *queueState) {
		st.Last++
		it.ID = st.Last
		for _, o := range st.Items {
			if o.Failed == "" {
				ahead++
			}
		}
		st.Items = append(st.Items, it)
	})
	return ahead, err
}

func warnNoWatch() {
	if !watchServiceRunning() {
		fmt.Fprintln(os.Stderr, "warning: the watch service is not running, so nothing starts it (hagos watch --install)")
	}
}

// displayTask shows a plugin's internal run link like hagos list, keeping
// real links and ordinary prompts as typed.
func (it *queueItem) displayTask() string {
	run, ok := strings.CutPrefix(it.Task, pluginRunPrefix)
	if !ok {
		return it.Task
	}

	link, notes, _ := strings.Cut(run, " ")
	name, id, _ := strings.Cut(link, "/")
	if !pluginNameRe.MatchString(name) || !pluginNameRe.MatchString(id) {
		return it.Task
	}

	// Smoke already starts its titles with "smoke: ". For older Lessons
	// entries, match the title from resolve in plugins/lessons/weekly.go.
	title := strings.TrimPrefix(it.Title, name+": ")
	if title == "" && name == "lessons" {
		title = "rules and checks from earlier work"
	}
	return Task{Kind: "plugin", Plugin: name, Title: title, ID: id, Notes: notes}.Summary()
}

// enqueue puts new work that found no room in the queue.
func (a *app) enqueue(argv []string, repo, primary string, why *fleet.NoRoomError) error {
	it := a.newQueueItem(argv, repo, primary)
	ahead, err := addToQueue(it)
	if err != nil {
		return err
	}
	_, reasons, _ := strings.Cut(why.Msg, "\n")
	fmt.Fprintf(os.Stderr, "No room for new work:\n%s\n", reasons)
	where := "first in line"
	if ahead > 0 {
		where = fmt.Sprintf("%d ahead of it", ahead)
	}
	fmt.Printf("Queued as #%d (%s). The watch service starts it when there is room.\n", it.ID, where)
	fmt.Printf("hagos queue lists the queue; hagos queue start %d starts it now.\n", it.ID)
	warnNoWatch()
	return nil
}

// detachOutput is what a start with --detach -o json prints.
type detachOutput struct {
	ID     string            `json:"id"`     // task.job in the started or failed event that follows
	Queue  int               `json:"queue"`  // its number in hagos queue
	Status string            `json:"status"` // queued
	Repo   string            `json:"repo"`
	Task   string            `json:"task"`
	Labels map[string]string `json:"labels,omitempty"`
}

// detach is a start with --detach: the work goes in the queue, and the
// watch service starts it within about 10 seconds when there is room, like any
// other queued work. The caller gets an id at once and does not wait for
// the worktree's setup. How it went comes as an event: started, or failed
// with the error.
func (a *app) detach(argv []string, repo, primary string) error {
	if a.o.output != "" && a.o.output != "json" {
		return fmt.Errorf("unknown output format %q (supported: json)", a.o.output)
	}
	if a.o.dryRun {
		return errors.New("--detach starts the work later, so there is nothing to show with --dry-run")
	}
	if !watchServiceRunning() {
		return errors.New("--detach needs the watch service, which starts the work (hagos watch --install)")
	}

	it := a.newQueueItem(argv, repo, primary)
	it.Job, it.Labels = newJobID(), a.o.labels

	if _, err := addToQueue(it); err != nil {
		return err
	}
	if a.o.output == "json" {
		return json.NewEncoder(os.Stdout).Encode(detachOutput{ID: it.Job, Queue: it.ID, Status: "queued", Repo: repo, Task: it.Task, Labels: it.Labels})
	}
	if len(it.After) > 0 {
		fmt.Printf("Queued as #%d (job %s). It waits %s.\n", it.ID, it.Job, it.Waits)
	} else {
		fmt.Printf("Queued as #%d (job %s). The watch service starts it within about 10 seconds when there is room.\n", it.ID, it.Job)
	}
	fmt.Println("hagos queue lists what waits; hagos events shows how the start went.")
	return nil
}

// queueRow is one item of `hagos queue list -o json`.
type queueRow struct {
	*queueItem
	Status string `json:"status"` // waiting, starting, failed
}

func (a *app) queueCmd(args []string) error {
	sub := "list"
	if len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	switch sub {
	case "list", "ls":
		switch a.o.output {
		case "":
			return a.queueList()
		case "json":
			st, err := loadQueue()
			if err != nil {
				return err
			}
			rows := []queueRow{}
			for _, it := range st.Items {
				rows = append(rows, queueRow{queueItem: it, Status: it.status()})
			}
			return json.NewEncoder(os.Stdout).Encode(rows)
		}
		return fmt.Errorf("unknown output format %q (supported: json)", a.o.output)
	case "rm", "remove", "drop":
		var ids []int
		if !a.o.all {
			var err error
			if ids, err = queueIDs(args); err != nil {
				return err
			}
		}
		var missing, left []string
		var gone []*queueItem
		err := updateQueue(func(st *queueState) {
			if a.o.all {
				for _, it := range st.Items {
					ids = append(ids, it.ID)
				}
			}
			for _, id := range ids {
				it := st.find(id)
				if it == nil {
					missing = append(missing, "#"+strconv.Itoa(id))
					continue
				}
				st.drop(it)
				gone = append(gone, it)
			}
			for _, it := range gone {
				for _, w := range st.waitingFor(it.Job) {
					left = append(left, fmt.Sprintf("#%d waits for #%d, which is gone now. hagos queue start %d starts it anyway, %s, hagos queue rm %d drops it.", w.ID, it.ID, w.ID, w.otherOrder(), w.ID))
				}
			}
		})
		if err != nil {
			return err
		}
		for _, line := range left {
			fmt.Println(line)
		}
		for _, it := range gone {
			if it.Loop != "" {
				fmt.Printf("Skipped this run of loop %s; the next comes at its time.\n", it.Loop)
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("not in the queue: %s", strings.Join(missing, ", "))
		}
		return nil
	case "start", "run":
		ids, err := queueIDs(args)
		if err != nil {
			return err
		}
		if len(ids) != 1 {
			return errors.New("usage: hagos queue start <n>")
		}
		return a.queueStartNow(ids[0])
	}
	return fmt.Errorf("unknown queue command %q (list, start <n>, rm <n>... or rm --all)", sub)
}

func queueIDs(args []string) ([]int, error) {
	if len(args) == 0 {
		return nil, errors.New("which one? Give its number from hagos queue")
	}
	var ids []int
	for _, s := range args {
		id, err := strconv.Atoi(strings.TrimPrefix(s, "#"))
		if err != nil {
			return nil, fmt.Errorf("%q is not a queue number (see hagos queue)", s)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

func (a *app) queueList() error {
	st, err := loadQueue()
	if err != nil {
		return err
	}
	if len(st.Items) == 0 {
		fmt.Println("The queue is empty. New work goes here when every machine is full (max_agents, max_working) or busy (max_load).")
		return nil
	}
	now := time.Now()
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "#\tSTATUS\tQUEUED\tREPO\tON\tTASK")
	var failed []string
	for _, it := range st.Items {
		fmt.Fprintf(tw, "%d\t%s\t%s ago\t%s\t%s\t%s\n", it.ID, it.status(), config.ShortDuration(now.Sub(it.Added)), it.Repo, config.OrDash(it.On), truncate(oneLine(it.displayTask()), 60))
		if it.Failed != "" {
			failed = append(failed, fmt.Sprintf("#%d could not start: %s", it.ID, it.Failed))
		} else if it.Waits != "" {
			fmt.Fprintf(tw, "\t\t\t\t\twaits: %s\n", truncate(it.Waits, 100))
		}
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	fmt.Println()
	for _, f := range failed {
		fmt.Println("! " + f)
	}
	if len(failed) > 0 {
		fmt.Println("  hagos queue start <n> tries again, rm <n> drops it.")
	}
	for _, line := range poolSummary(fleet.PoolMachines()) {
		fmt.Println(line)
	}
	here := fleet.Candidate{Machine: fleet.LocalMachine(a.cfg), Info: fleet.LocalInfo(a.cfg, a.h, version)}
	switch why := here.NoRoom(); {
	case why != "":
		fmt.Printf("This machine: %s is %s.\n", here.Describe(), why)
	case here.Machine.Cfg.Paced():
		fmt.Printf("This machine: %s. The queue starts one a minute.\n", here.Describe())
	case len(fleet.RemoteMachines(a.cfg)) == 0 && slices.ContainsFunc(st.Items, func(it *queueItem) bool { return it.Waits == "" }):
		fmt.Println("This machine has no max_agents, max_working or max_load, so the watch service starts these right away.")
	}
	if !watchServiceRunning() {
		fmt.Println("! The watch service is not running, so nothing starts them (hagos watch --install).")
	}
	return nil
}

// queueStartNow starts queued work in this terminal, also when there is no
// room.
func (a *app) queueStartNow(id int) error {
	var it *queueItem
	if err := updateQueue(func(st *queueState) {
		// A stuck start (Ctrl-C during queue start) may be started again.
		if found := st.find(id); found != nil && (found.status() != "starting" || found.stuck(time.Now())) {
			found.Starting, found.Failed, found.Waits = time.Now(), "", ""
			it = found
		}
	}); err != nil {
		return err
	}
	if it == nil {
		return fmt.Errorf("#%d is not in the queue, or is starting already (see hagos queue)", id)
	}
	if it.Loop != "" {
		// The loop runner starts it, with the run's prompt.
		if err := updateQueue(func(st *queueState) {
			if found := st.sameStart(it); found != nil {
				found.Starting, found.Go = time.Time{}, true
			}
		}); err != nil {
			return err
		}
		fmt.Printf("The watch service starts this run of loop %s within a few seconds.\n", it.Loop)
		if !watchServiceRunning() {
			fmt.Println("! The watch service is not running, so nothing starts it (hagos watch --install).")
		}
		return nil
	}
	self, err := os.Executable()
	if err != nil {
		self = "hagos"
	}
	cmd := exec.Command(self, it.nowArgs(a.o.session)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	runErr := cmd.Run()
	_ = updateQueue(func(st *queueState) {
		found := st.sameStart(it)
		if found == nil {
			return
		}
		if runErr == nil {
			st.remove(id)
		} else {
			found.Starting, found.Failed = time.Time{}, "hagos queue start failed; see its output"
		}
	})
	if runErr != nil {
		return fleet.ErrAlreadyShown
	}
	return nil
}

// nowArgs are Hagos' arguments to start it now. --work: Hagos checked the
// task before it went in the queue, and nobody is there to ask again.
func (it *queueItem) nowArgs(session string) []string {
	args := []string{"--work", "--now", "--repo", it.repoArg(true)}
	if it.On != "" && !it.HereOnly { // the start sees by itself that it must run here
		args = append(args, "--on", it.On)
	}
	if session != "" {
		args = append(args, "--session", session)
	}
	if it.Job != "" {
		args = append(args, "--job", it.Job)
	}
	return append(args, it.Args...)
}

// queueRunner is the watch service's part: it starts queued work when a
// machine has room, one at a time.
type queueRunner struct {
	a         *app
	busy      atomic.Bool
	lastFleet time.Time
	lastStart time.Time
	errMu     sync.Mutex
	lastErr   string      // the error logged last, so it is not logged every tick
	pools     *poolRunner // makes machines for work that finds no room; nil: none
	pieces    pieceRoom   // which pieces of a workstream and children of an agent may start
	order     orderWatch  // which of them wait for another one
}

func (qr *queueRunner) tick() {
	st, err := qr.load()
	if err != nil || len(st.Items) == 0 || !qr.busy.CompareAndSwap(false, true) {
		return
	}
	goSafe("queue", func() {
		defer qr.busy.Store(false)
		qr.startNext()
	})
}

// load reads the queue, and logs it when that fails (once, not every tick).
func (qr *queueRunner) load() (*queueState, error) {
	st, err := loadQueue()
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	qr.errMu.Lock() // tick and startNext both read the queue
	defer qr.errMu.Unlock()
	if msg != "" && msg != qr.lastErr {
		fmt.Printf("%s  queue: %s\n", time.Now().Format("15:04:05"), msg)
	}
	qr.lastErr = msg
	return st, err
}

// startNext starts the first queued work that has room. Work that cannot
// go anywhere for another reason than room is marked failed, and stays for
// you to look at.
func (qr *queueRunner) startNext() {
	a := qr.a
	turn := qr.checkOrder()
	// ready is not true for a piece that waits for another one, nor for one that
	// got another order after that look.
	ready := func(it *queueItem) bool {
		order, ok := turn[it.Job]
		return it.waiting() && (len(it.After) == 0 || (ok && order == it.AfterRead))
	}
	// The config as it is now: a.cfg is the one the watch service started
	// with, and a pool or machine added since must take work too.
	global, err := config.Load(&git.Repo{})
	loaded := err == nil
	if !loaded {
		global = a.cfg // half edited: as it was
	}

	lm := fleet.LocalMachine(global)
	here := fleet.Candidate{Machine: lm, Info: &fleet.NodeInfo{Load: fleet.LoadAverage(), CPUs: fleet.NumCPU()}}
	if !lm.Cfg.Paced() {
		// No limit here, also not max_load: loop runs go at once, all of
		// them, as before the queue. The waits below are for limits.
		st, err := qr.load()
		if err != nil {
			return
		}
		for _, it := range st.Items {
			if it.Loop != "" && it.waiting() {
				qr.letGo(it, false)
			}
		}
	}

	if time.Since(qr.lastStart) < queueSettle {
		return
	}
	// This machine first: a quick look.
	agents, err := a.h.Agents()
	if err != nil {
		return
	}
	here.Info.Agents, here.Info.Working = len(agents), fleet.CountWorking(agents)
	var pools map[string]config.PoolConfig
	if qr.pools != nil {
		pools = qr.pools.poolsIn(global, loaded)
	}
	alone := len(fleet.RemoteMachines(global)) == 0 && len(pools) == 0
	if !alone {
		// Asking every machine is slow; room does not come that often.
		if time.Since(qr.lastFleet) < queueFleetCheck {
			return
		}
		qr.lastFleet = time.Now()
	} else {
		// All work waits for this machine, so what it says goes for all but
		// the work you gave it by name (--on local): that skips the limits.
		st, err := qr.load()
		if err != nil {
			return
		}
		qr.noteHere(st.Items, here)
		named := func(it *queueItem) bool { return ready(it) && it.named(lm) }
		if here.NoRoom() != "" && !slices.ContainsFunc(st.Items, named) {
			return
		}
	}
	now := time.Now()
	type refusal struct {
		pool string // the pool that may make a machine for the work
		busy string // the machines that are busy, when that is why
	}
	noRoom := map[string]refusal{} // repo and --on that found no room in this pass
	want := map[string]int{}       // by pool: the work that waits for it
	waitsFor := map[int]string{}   // by item: the pool it waits for
	st, err := qr.load()
	if err != nil {
		return
	}
	qr.pieces.a = &app{h: a.h, r: a.r, cfg: global, o: a.o} // the machines as the config has them now
	qr.pieces.newPass()
	// stop ends the pass after a start. The rest was not looked at now, so an
	// old note about a busy machine may be wrong.
	stop := func(rest []*queueItem) {
		if alone {
			qr.noteHere(rest, here)
			return
		}
		for _, it := range rest {
			qr.noteBusy(it, "")
		}
	}
	for i, it := range st.Items {
		if it.stuck(now) {
			qr.fail(it, "its start was cut off; look for it in hagos list before you start it again", "")
			continue
		}
		if !ready(it) {
			continue // before the look for room: a pool makes no machine for it
		}
		if it.Loop != "" {
			// A loop runs on this machine: other machines and pools do not
			// matter.
			qr.wait(it, here.BusyNote())
			if here.NoRoom() == "" && qr.letGo(it, true) {
				stop(st.Items[i+1:])
				return
			}
			continue
		}

		stay := lm.Is(it.On) && !it.named(lm)
		if stay && here.NoRoom() != "" {
			qr.wait(it, here.BusyNote())
			continue
		}

		key := it.Repo + "|" + it.On
		if stay {
			key += "|stay" // no room for it, but for work that names this machine
		}
		if no, ok := noRoom[key]; ok {
			if no.pool != "" {
				want[no.pool]++
				waitsFor[it.ID] = no.pool
			} else {
				qr.noteBusy(it, no.busy)
			}
			continue
		}
		if why := qr.pieces.waits(it); why != "" {
			qr.wait(it, why)
			continue
		}
		r := &git.Repo{Name: it.Repo}
		if it.Primary != "" {
			if found, err := git.Find(it.Primary); err == nil {
				r = found
			}
		}
		cfg, err := config.Load(r)
		if err != nil {
			// Maybe half edited; try again next time.
			qr.wait(it, "the config does not load: "+err.Error())
			continue
		}
		opts := a.placeOpts(global, it.On, it.Repo, cfg)
		opts.Stay = stay
		p, err := fleet.Place(global, opts)
		var nr *fleet.NoRoomError
		var de *fleet.DownError
		switch {
		case errors.As(err, &nr):
			pool := poolFor(it, cfg, pools)
			if pool != "" {
				want[pool]++
				waitsFor[it.ID] = pool
			} else {
				qr.wait(it, nr.Busy)
			}
			noRoom[key] = refusal{pool: pool, busy: nr.Busy} // the next may fit elsewhere
		case errors.As(err, &de):
			qr.wait(it, de.Msg) // asleep or offline machines come back
			noRoom[key] = refusal{}
		case err != nil:
			qr.fail(it, err.Error(), "")
		default:
			if qr.start(it, p) {
				qr.pieces.start(it, p.Machine)
			}
			if p.Machine.Cfg.Paced() {
				stop(st.Items[i+1:])
				return
			}
		}
	}
	// Work no machine has room for: the pools make machines for it.
	if len(want) > 0 {
		status := qr.pools.grow(pools, want)
		for _, it := range st.Items {
			if pool := waitsFor[it.ID]; pool != "" {
				qr.wait(it, status[pool])
			}
		}
	}
}

// named tells whether you named m for the work (--on), so it starts there
// also when m is full or busy. Variants and pieces with --merge-after name this
// machine too, but only as they can run nowhere else: they wait for room.
func (it *queueItem) named(m fleet.Machine) bool {
	return m.Is(it.On) && !it.HereOnly && it.labels()[variantsLabel] == ""
}

// noteHere notes on the work that waits that this machine (here) is busy, or
// takes that note away when it is not. Work that names this machine does not
// wait for that.
func (qr *queueRunner) noteHere(items []*queueItem, here fleet.Candidate) {
	for _, it := range items {
		note := here.BusyNote()
		if it.named(here.Machine) {
			note = ""
		}
		qr.noteBusy(it, note)
	}
}

// noteBusy notes on it, when it waits, that the load of a machine is why
// (busy, a BusyNote), or takes that note away again (""). Another reason,
// like a piece that waits for its turn, stays.
func (qr *queueRunner) noteBusy(it *queueItem, busy string) {
	if it.waiting() && (it.Waits == "" || strings.Contains(it.Waits, fleet.OverMaxLoad)) {
		qr.wait(it, busy)
	}
}

// checkOrder looks at the pieces that wait for others, also when there is no
// room now: hagos queue says what they wait for. It gives the jobs of the ones
// whose turn it is, with the order (AfterRead) it saw, and fails the ones that
// never can start. One that came in the queue after this look is not in there,
// so it waits for the next.
func (qr *queueRunner) checkOrder() map[string]int64 {
	st, err := qr.load()
	if err != nil {
		return nil // startNext cannot read it either
	}

	turn := map[string]int64{}
	for _, it := range st.Items {
		if len(it.After) == 0 || !it.waiting() {
			continue
		}
		why, never := qr.order.waits(it, st.Items)
		switch {
		case never != "":
			qr.fail(it, fmt.Sprintf("%s. hagos queue start %d starts it anyway, %s, hagos queue rm %d drops it", never, it.ID, it.otherOrder(), it.ID), "")
		case why != "":
			qr.wait(it, why)
		default:
			turn[it.Job] = it.AfterRead
			if strings.HasPrefix(it.Waits, untilPrefix) {
				qr.wait(it, "") // now only for room
			}
		}
	}
	return turn
}

// otherOrder says how the piece can wait for another one.
func (it *queueItem) otherOrder() string {
	return fmt.Sprintf("hagos workstream after %d <piece>=merged --workstream %s lets it wait for another piece", it.ID, it.labels()[workstreamLabel])
}

// letGo gives a loop run its turn: the loop runner starts it. settle holds
// back the next start a minute, for max_working and max_load.
func (qr *queueRunner) letGo(it *queueItem, settle bool) bool {
	ok := false
	err := updateQueue(func(st *queueState) {
		if found := st.same(it); found != nil {
			found.Go, found.Waits, ok = true, "", true
		}
	})
	if err != nil {
		fmt.Printf("%s  queue: could not give #%d its turn: %v\n", time.Now().Format("15:04:05"), it.ID, err)
		return false
	}
	if ok && settle {
		qr.lastStart = time.Now()
	}
	if ok {
		fmt.Printf("%s  queue: #%d, loop %s, may start\n", time.Now().Format("15:04:05"), it.ID, it.Loop)
	}
	return ok
}

// wait notes why it waits, when that changes.
func (qr *queueRunner) wait(it *queueItem, why string) {
	why = strings.NewReplacer(":\n  ", ": ", "\n  ", "; ").Replace(why) // one line
	if it.Waits == why {
		return
	}
	_ = updateQueue(func(st *queueState) {
		if found := st.same(it); found != nil {
			found.Waits = why
		}
	})
}

// fail marks it failed and tells you and the plugins why. out is what the
// start printed before its error, when it got that far.
func (qr *queueRunner) fail(it *queueItem, why, out string) {
	failed := false
	err := updateQueue(func(st *queueState) {
		found := st.same(it)
		if !it.Starting.IsZero() {
			found = st.sameStart(it)
		}
		if found != nil {
			found.Starting, found.Failed, found.Waits = time.Time{}, why, ""
			failed = true
		}
	})
	if err != nil {
		fmt.Printf("%s  queue: could not record the failure of #%d (%s): %v\n", time.Now().Format("15:04:05"), it.ID, why, err)
		return
	}
	if !failed {
		return // an old copy, so do not send a failed event for it
	}

	qr.a.tell(fmt.Sprintf("Queued #%d could not start", it.ID), why, "Ping", "")
	task := startTask(it.Task, qr.a.cfg)
	if labels := it.labels(); it.Job != "" || len(labels) > 0 {
		if task == nil {
			task = &fleet.EventTask{}
		}
		task.Job, task.Labels = it.Job, labels
	}
	repo := it.Repo
	if it.Primary != "" {
		repo = config.FirstNonEmpty(git.RepoSlug(it.Primary), repo) // as the other events name it
	}
	emitEvent(pluginEvent{Type: "failed", Machine: fleet.LocalName(), Repo: repo, Start: it.Task, Task: task, Error: why, Output: out})
}

// start runs it on m like `hagos <task>` in a terminal, through your
// login shell, so prepare commands find your tools. --on names the machine,
// so it does not wait for room again.
func (qr *queueRunner) start(it *queueItem, p fleet.Placement) bool {
	m := p.Machine
	claimed := false
	err := updateQueue(func(st *queueState) {
		if found := st.same(it); found != nil {
			found.Starting, found.Waits, claimed = time.Now(), "", true
			it.Starting = found.Starting
		}
	})
	if err != nil || !claimed {
		fleet.ReleaseClaim(m, p.Claim)
		if err != nil {
			fmt.Printf("%s  queue: could not claim #%d: %v\n", time.Now().Format("15:04:05"), it.ID, err)
		}
		return false
	}
	on := m.Name
	if m.Local {
		on = "local"
	}
	args := []string{"--work", "--on", on, "--repo", it.repoArg(m.Local)} // --work: as in nowArgs
	if qr.a.o.session != "" {
		args = append(args, "--session", qr.a.o.session)
	}
	if it.Job != "" {
		args = append(args, "--job", it.Job)
	}
	if p.Claim != "" {
		args = append(args, "--claim", p.Claim) // the room m gave
	}
	args = append(args, it.freshStream()...)
	// A new agent is not working yet, so it does not count for a limit:
	// the next start waits. A machine without a limit needs no wait.
	if m.Cfg.Paced() {
		qr.lastStart = time.Now()
	}
	summary := oneLine(it.displayTask())
	fmt.Printf("%s  queue: starting #%d on %s: %s\n", time.Now().Format("15:04:05"), it.ID, m.Name, summary)
	out, err := config.HagosInShell(args).CombinedOutput()
	if m.Cfg.Paced() {
		qr.lastStart = time.Now() // the agent starts working after Hagos returns
	}
	if err != nil {
		log := strings.TrimSpace(config.ShellNoise.ReplaceAllString(string(out), ""))
		why, before := config.StartError(log)
		fmt.Printf("%s  queue: #%d could not start: %v\n%s\n", time.Now().Format("15:04:05"), it.ID, err, log)
		fleet.ReleaseClaim(m, p.Claim)
		qr.fail(it, why, before)
		return false
	}
	_ = updateQueue(func(st *queueState) {
		if st.sameStart(it) != nil {
			st.remove(it.ID)
		}
	})
	qr.a.tell("Started from the queue", it.Repo+" · "+truncate(summary, 80), "", "")
	return true
}
