// Package todo keeps the steps only you can do: make a key, change a
// setting, try it on a real phone. An agent adds one when it finds it, and
// it stays when the agent and its worktree are gone, until you tick it off
// (hagos todo, or the phone app). A step that must be done before the merge
// holds auto merge and the Merge button. The steps are in Hagos' state
// database (internal/store).
package todo

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/store"
)

const (
	// MaxText is the longest step, in bytes. This only stops a mistake (a
	// pasted log) from filling the list.
	MaxText = 4 << 10

	// KeepDone is how long a step you ticked off can be opened again.
	KeepDone = 30 * 24 * time.Hour
)

// ErrNotFound is for a step number that is not there (any more).
var ErrNotFound = errors.New("no such step")

// Step is one thing only you can do.
type Step struct {
	ID   int    `json:"id"`
	Text string `json:"text"`

	// Where it comes from. All are "" for a step you wrote outside a repo.
	Repo string `json:"repo,omitempty"` // owner/name
	Name string `json:"name,omitempty"` // the worktree
	Path string `json:"path,omitempty"` // its folder, while it is there
	PR   string `json:"pr,omitempty"`   // the link

	// BeforeMerge: Hagos does not merge the worktree's PR while this is open.
	BeforeMerge bool `json:"before_merge"`

	Created time.Time `json:"created"`
	Done    time.Time `json:"done,omitzero"`
}

// DB opens Hagos' state database. Tests set XDG_STATE_HOME.
func DB() (*sql.DB, error) { return store.Default() }

type queryer interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

const columns = `SELECT id, created, done, text, repo, name, path, pr, before_merge FROM todos`

func query(q queryer, where string, args ...any) ([]Step, error) {
	rows, err := q.Query(columns+" "+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []Step{}
	for rows.Next() {
		var s Step
		var created, done int64
		if err := rows.Scan(&s.ID, &created, &done, &s.Text, &s.Repo, &s.Name, &s.Path, &s.PR, &s.BeforeMerge); err != nil {
			return nil, err
		}
		s.Created = time.Unix(created, 0)
		if done > 0 {
			s.Done = time.Unix(done, 0)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// List gives the open steps: first those that hold a merge, then the newest.
// With all, the ones you ticked off in KeepDone come after them.
func List(q queryer, all bool) ([]Step, error) {
	const order = " ORDER BY done > 0, done DESC, before_merge DESC, id DESC"
	if !all {
		return query(q, "WHERE done = 0"+order)
	}
	return query(q, "WHERE done = 0 OR done >= ?"+order, time.Now().Add(-KeepDone).Unix())
}

// Add saves a step. The same open step from the same worktree is not added
// twice: then added is false, and it gets the new BeforeMerge.
func Add(db *sql.DB, s Step) (saved Step, added bool, err error) {
	s.Text = strings.TrimSpace(strings.ReplaceAll(s.Text, "\r\n", "\n"))
	switch {
	case s.Text == "":
		return Step{}, false, errors.New("the step is empty: write what to do")
	case len(s.Text) > MaxText:
		return Step{}, false, fmt.Errorf("the step is too long (%d bytes; at most %d): write only what to do", len(s.Text), MaxText)
	case !utf8.ValidString(s.Text):
		return Step{}, false, errors.New("the step is not text (not UTF-8)")
	}

	now := time.Now().Truncate(time.Second)
	err = store.Tx(db, func(tx *sql.Tx) error {
		if _, err := tx.Exec(`DELETE FROM todos WHERE done > 0 AND done < ?`, now.Add(-KeepDone).Unix()); err != nil {
			return err
		}

		same, err := query(tx, `WHERE done = 0 AND text = ? AND repo = ? AND path = ?`, s.Text, s.Repo, s.Path)
		if err != nil {
			return err
		}
		if len(same) > 0 {
			saved, added = same[0], false
			saved.BeforeMerge = s.BeforeMerge
			if s.PR != "" {
				saved.PR = s.PR
			}
			_, err := tx.Exec(`UPDATE todos SET before_merge = ?, pr = ? WHERE id = ?`, saved.BeforeMerge, saved.PR, saved.ID)
			return err
		}

		res, err := tx.Exec(`INSERT INTO todos (created, text, repo, name, path, pr, before_merge) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			now.Unix(), s.Text, s.Repo, s.Name, s.Path, s.PR, s.BeforeMerge)
		if err != nil {
			return err
		}
		id, err := res.LastInsertId()
		saved, added = s, true
		saved.ID, saved.Created, saved.Done = int(id), now, time.Time{}
		return err
	})
	if err != nil {
		return Step{}, false, err
	}
	return saved, added, nil
}

// Tick ticks the steps off, or opens them again. It changes all of them or,
// when one is not there, none. One that is so already stays as it is.
func Tick(db *sql.DB, done bool, ids ...int) error {
	return store.Tx(db, func(tx *sql.Tx) error {
		var missing []string
		for _, id := range ids {
			got, err := query(tx, `WHERE id = ?`, id)
			if err != nil {
				return err
			}
			if len(got) == 0 {
				missing = append(missing, fmt.Sprintf("#%d", id))
				continue
			}
			if done != got[0].Done.IsZero() {
				continue
			}

			at := int64(0)
			if done {
				at = time.Now().Unix()
			}
			if _, err := tx.Exec(`UPDATE todos SET done = ? WHERE id = ?`, at, id); err != nil {
				return err
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("%w: %s", ErrNotFound, strings.Join(missing, ", "))
		}
		return nil
	})
}

// ofWorktree are the steps of the worktree at path that where picks.
func ofWorktree(q queryer, path, where string) ([]Step, error) {
	list, err := query(q, "WHERE path != '' AND "+where+" ORDER BY id")
	if err != nil {
		return nil, err
	}
	var out []Step
	for _, s := range list {
		if git.SamePath(s.Path, path) {
			out = append(out, s)
		}
	}
	return out, nil
}

// Holding are the open steps to do before the PR at url, of the worktree at
// path, may merge. A step of another PR from the same worktree does not
// count; one with no PR yet does.
func Holding(q queryer, path, url string) ([]Step, error) {
	list, err := ofWorktree(q, path, "done = 0 AND before_merge = 1")
	if err != nil {
		return nil, err
	}
	var out []Step
	for _, s := range list {
		if s.PR == "" || url == "" || s.PR == url {
			out = append(out, s)
		}
	}
	return out, nil
}

// SetPR notes the PR at url on the open steps of the worktree at path that
// have none, or have old: a closed PR that the one at url takes over from.
func SetPR(db *sql.DB, path, url, old string) error {
	return store.Tx(db, func(tx *sql.Tx) error {
		list, err := ofWorktree(tx, path, "done = 0")
		if err != nil {
			return err
		}
		for _, s := range list {
			if s.PR != "" && s.PR != old {
				continue
			}
			if _, err := tx.Exec(`UPDATE todos SET pr = ? WHERE id = ?`, url, s.ID); err != nil {
				return err
			}
		}
		return nil
	})
}

// Release is for a worktree that is gone: its steps stay on your list, but
// hold no merge, so a new worktree at the same path starts without them. The
// ones you ticked off too, as you can open those again.
func Release(db *sql.DB, path string) error {
	return store.Tx(db, func(tx *sql.Tx) error {
		list, err := ofWorktree(tx, path, "1 = 1")
		if err != nil {
			return err
		}
		for _, s := range list {
			if _, err := tx.Exec(`UPDATE todos SET path = '', before_merge = 0 WHERE id = ?`, s.ID); err != nil {
				return err
			}
		}
		return nil
	})
}
