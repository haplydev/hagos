// Package workstream keeps the workstreams: one goal, one lead agent, and
// the work for it in many repos (hagos workstream). They are in Hagos'
// state database (internal/store), so the CLI and the watch service see the
// same ones, and two of them can change one at once.
//
// Only what the code needs is here: the name, how far it is and the repo
// list. The plan, the order and the decisions are the lead's, in files in
// its folder. The pieces are not here either: they are the work with the
// workstream's label.
package workstream

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/store"
)

// ErrNotFound is for a name no workstream has.
var ErrNotFound = errors.New("no such workstream")

// ErrExists is for a name a workstream has already, also one that ended.
var ErrExists = errors.New("there is a workstream with that name")

// The status of a workstream.
const (
	Planning = "planning" // the lead writes a plan and waits for your go
	Active   = "active"   // you said go: the lead may start pieces
	Paused   = "paused"   // nothing new starts
	Ended    = "ended"
)

// Repo is a repo where the lead may start work.
type Repo struct {
	Name   string `json:"name"`             // its folder name
	Path   string `json:"path,omitempty"`   // its main checkout here; "" when only another machine has it
	GitHub string `json:"github,omitempty"` // owner/name of its origin
	Root   string `json:"root,omitempty"`   // its first commit, which stays when the repo gets another name
}

// Same tells whether r and o are the same repo.
func (r Repo) Same(o Repo) bool {
	if r.Path != "" && o.Path != "" {
		return config.SamePath(r.Path, o.Path)
	}
	return r.Name == o.Name
}

// Called tells whether name is r's folder name, or its owner/name on GitHub.
func (r Repo) Called(name string) bool {
	return r.Name == name || (r.GitHub != "" && strings.EqualFold(r.GitHub, name))
}

// Workstream is one goal with its repos. The database has it as JSON, so a
// new field needs no migration.
type Workstream struct {
	Name    string    `json:"name"` // the lead's folder and branch too, and the pieces' label. Never used again
	Goal    string    `json:"goal"`
	Lead    string    `json:"lead"` // the lead's folder
	Repos   []Repo    `json:"repos"`
	Created time.Time `json:"created"`
	Went    time.Time `json:"went,omitzero"`   // when you said go
	Paused  time.Time `json:"paused,omitzero"` // since when nothing new starts
	Ended   time.Time `json:"ended,omitzero"`

	// Dropped are the repos Hagos suggested and you did not take, and the
	// ones that were taken off the list.
	Dropped []Repo `json:"dropped,omitempty"`
	// Forgotten keeps it out of the suggestions for new workstreams.
	Forgotten bool `json:"forgotten,omitempty"`

	// Autonomy is the most its pieces may do; "" leaves it to each repo.
	Autonomy string `json:"autonomy,omitempty"`
	// MaxPieces is how many pieces are open at once. The rest waits in the
	// queue.
	MaxPieces int `json:"max_pieces"`
	// Pieces are the pieces as they were when it ended. Before that they
	// are the work with its label.
	Pieces []Piece `json:"pieces,omitempty"`

	// What the watch service told the lead of its pieces.
	Told   time.Time        `json:"told,omitzero"`    // the last time
	Read   int64            `json:"read,omitempty"`   // how far in the event log; 0 when it has not looked yet
	Later  []string         `json:"later,omitempty"`  // events up to Read that the lead was not told yet
	Rounds map[string]Round `json:"rounds,omitempty"` // by piece

	// LeadArgs are the -H, -m and -e its lead was started with, for a new one.
	LeadArgs []string `json:"lead_args,omitempty"`
	// What the watch service did when there were news and no lead ran. All of
	// it is empty again when a lead gets them (LeadBack).
	LeadStarts int    `json:"lead_starts,omitempty"` // times it started one
	LeadError  string `json:"lead_error,omitempty"`  // why the last start failed
	LeadSaid   string `json:"lead_said,omitempty"`   // the reason you were told that none starts
	// LeadClosed is when the watch service closed its lead, as nothing had
	// happened for a day. Zero again when a lead runs.
	LeadClosed time.Time `json:"lead_closed,omitzero"`
}

// LeadBack forgets the starts of a lead: one is there, or may be tried again.
func (w *Workstream) LeadBack() { w.LeadStarts, w.LeadError, w.LeadSaid = 0, "", "" }

// Round counts how often the lead was told that a piece stopped, with no new
// commit in between.
type Round struct {
	N      int       `json:"n"`
	Commit string    `json:"commit,omitempty"`
	At     time.Time `json:"at"` // the last time

	// Question is what the piece asked then, until it goes on or you got it.
	Question string `json:"question,omitempty"`
	// Checked is the stop (its event) where you got the question while the
	// lead was busy, or where it asked nothing: not looked at again.
	Checked string `json:"checked,omitempty"`
}

// Piece is one part of the work: an agent in one repo.
type Piece struct {
	Name    string  `json:"name"` // its worktree; "" while it is queued
	Repo    string  `json:"repo"` // the repo's folder name
	Machine string  `json:"machine,omitempty"`
	Task    string  `json:"task,omitempty"`
	Status  string  `json:"status"` // the agent's status, queued, failed, merged, closed or removed
	Open    bool    `json:"open"`   // there is still work on it
	Queue   int     `json:"queue,omitempty"`
	Waits   string  `json:"waits,omitempty"`   // queued: why; failed: what went wrong; open: what its merge waits for
	Ordered bool    `json:"ordered,omitempty"` // it waits for another piece (--start-after, --merge-after)
	PR      string  `json:"pr,omitempty"`
	PRState string  `json:"pr_state,omitempty"` // open, merged, closed
	CostUSD float64 `json:"cost_usd,omitempty"`
	Path    string  `json:"path,omitempty"` // its worktree on this machine
	Pane    string  `json:"pane,omitempty"` // its agent, as the phone app names it: with @machine on another one
}

// Status is planning, active, paused or ended.
func (w Workstream) Status() string {
	switch {
	case !w.Ended.IsZero():
		return Ended
	case !w.Paused.IsZero():
		return Paused
	case !w.Went.IsZero():
		return Active
	}
	return Planning
}

// Has tells whether r is in the repo list.
func (w Workstream) Has(r Repo) bool { return slices.ContainsFunc(w.Repos, r.Same) }

// Add puts the repos that are not there in the list, and gives those.
func (w *Workstream) Add(repos ...Repo) []Repo {
	var added []Repo
	for _, r := range repos {
		if !w.Has(r) {
			w.Repos = append(w.Repos, r)
			added = append(added, r)
		}
		w.Dropped = slices.DeleteFunc(w.Dropped, r.Same)
	}
	return added
}

// Drop takes the repos off the list, and remembers that.
func (w *Workstream) Drop(repos ...Repo) {
	for _, r := range repos {
		w.Repos = slices.DeleteFunc(w.Repos, r.Same)
		if !slices.ContainsFunc(w.Dropped, r.Same) {
			w.Dropped = append(w.Dropped, r)
		}
	}
}

// Used tells which repos the work was in, and which it did not need: the
// dropped ones, and once it ended the ones on its list where no work came out
// of. One that ended with no work at all says nothing about its list.
func (w Workstream) Used() (used, unused []Repo) {
	unused = slices.Clone(w.Dropped)
	if w.Ended.IsZero() {
		return w.Repos, unused
	}

	worked := map[string]bool{}
	for _, p := range w.Pieces {
		if p.Open || (p.Status != "closed" && p.Status != "failed") {
			worked[p.Repo] = true
		}
	}
	if len(worked) == 0 {
		return nil, unused
	}
	for _, r := range w.Repos {
		if worked[r.Name] {
			used = append(used, r)
		} else {
			unused = append(unused, r)
		}
	}
	return used, unused
}

// RepoName is the folder name of the repo that an event calls repo: its
// owner/name on GitHub, or the folder name already.
func (w Workstream) RepoName(repo string) string {
	for _, r := range w.Repos {
		if r.GitHub != "" && strings.EqualFold(r.GitHub, repo) {
			return r.Name
		}
	}
	return repo[strings.LastIndex(repo, "/")+1:]
}

// Names are the names of repos, "shop, ui".
func Names(repos []Repo) string {
	names := make([]string, len(repos))
	for i, r := range repos {
		names[i] = r.Name
	}
	return strings.Join(names, ", ")
}

// DB opens Hagos' state database. Tests set XDG_STATE_HOME.
func DB() (*sql.DB, error) { return store.Default() }

type queryer interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

// Create saves a new workstream, or gives ErrExists. Of two with the same
// name at once, one gets it.
func Create(db *sql.DB, w Workstream) error {
	data, err := json.Marshal(w)
	if err != nil {
		return err
	}
	res, err := db.Exec(`INSERT INTO workstreams (name, item) VALUES (?, ?) ON CONFLICT (name) DO NOTHING`, w.Name, string(data))
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	return fmt.Errorf("%w: %s", ErrExists, w.Name)
}

func scan(row interface{ Scan(...any) error }) (Workstream, error) {
	var w Workstream
	var data string
	if err := row.Scan(&data); err != nil {
		return w, err
	}
	err := json.Unmarshal([]byte(data), &w)
	return w, err
}

// Get gives the workstream called name.
func Get(q queryer, name string) (Workstream, error) {
	w, err := scan(q.QueryRow(`SELECT item FROM workstreams WHERE name = ?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return w, fmt.Errorf("%w: %s (hagos workstream list shows them)", ErrNotFound, name)
	}
	return w, err
}

// List gives the workstreams, the oldest first: with ended also the ones
// that ended.
func List(q queryer, ended bool) ([]Workstream, error) {
	rows, err := q.Query(`SELECT item FROM workstreams`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Workstream{}
	for rows.Next() {
		w, err := scan(rows)
		if err != nil {
			return nil, err
		}
		if ended || w.Ended.IsZero() {
			out = append(out, w)
		}
	}
	slices.SortStableFunc(out, func(a, b Workstream) int { return a.Created.Compare(b.Created) })
	return out, rows.Err()
}

// Update changes the workstream called name with f, in one transaction, and
// gives it as it is then. When f fails, nothing changes.
func Update(db *sql.DB, name string, f func(*Workstream) error) (Workstream, error) {
	var w Workstream
	err := store.Tx(db, func(tx *sql.Tx) error {
		var err error
		if w, err = Get(tx, name); err != nil {
			return err
		}
		if err := f(&w); err != nil {
			return err
		}
		data, err := json.Marshal(w)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE workstreams SET item = ? WHERE name = ?`, string(data), name)
		return err
	})
	return w, err
}

// Forget deletes a workstream whose lead could not start.
func Forget(db *sql.DB, name string) error {
	_, err := db.Exec(`DELETE FROM workstreams WHERE name = ?`, name)
	return err
}
