// Package draft keeps drafts: ideas for new work, written down to start
// later. A draft is not in the queue and starts no agent; you start it
// yourself when you want (hagos drafts start, or from the phone or the
// Mac app). They are in Hagos' state database (internal/store), so the
// CLI, the phone app and the Mac app see the same drafts, and two of them
// can change drafts at once.
package draft

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/haplydev/hagos/internal/store"
)

// MaxText is the longest draft, in bytes. A draft is a thought, not a
// file; this only stops a mistake (a pasted log) from filling the list.
const MaxText = 64 << 10

// ErrNotFound is for a draft number that is not there (any more).
var ErrNotFound = errors.New("no such draft")

// Draft is one idea.
type Draft struct {
	ID      int       `json:"id"`
	Text    string    `json:"text"`
	Repo    string    `json:"repo,omitempty"` // owner/name, as the phone lists repos; "" for none
	Created time.Time `json:"created"`
	Updated time.Time `json:"updated"`
}

// DB opens Hagos' state database. Tests set XDG_STATE_HOME.
func DB() (*sql.DB, error) { return store.Default() }

// clean checks a draft's text and repo and tidies them.
func clean(text, repo string) (string, string, error) {
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	repo = strings.TrimSpace(repo)
	switch {
	case text == "":
		return "", "", errors.New("the draft is empty: write what the idea is")
	case len(text) > MaxText:
		return "", "", fmt.Errorf("the draft is too long (%d KB; at most %d KB)", len(text)>>10, MaxText>>10)
	case !utf8.ValidString(text) || !utf8.ValidString(repo):
		return "", "", errors.New("the draft is not text (not UTF-8)")
	case strings.ContainsAny(repo, "\n\t"):
		return "", "", fmt.Errorf("%q is not a repo name", repo)
	}
	return text, repo, nil
}

// Add saves a new draft.
func Add(db *sql.DB, text, repo string) (Draft, error) {
	text, repo, err := clean(text, repo)
	if err != nil {
		return Draft{}, err
	}
	now := time.Now().Truncate(time.Second)
	res, err := db.Exec(`INSERT INTO drafts (created, updated, repo, text) VALUES (?, ?, ?, ?)`, now.Unix(), now.Unix(), repo, text)
	if err != nil {
		return Draft{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Draft{}, err
	}
	return Draft{ID: int(id), Text: text, Repo: repo, Created: now, Updated: now}, nil
}

type queryer interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

func scan(row interface{ Scan(...any) error }) (Draft, error) {
	var d Draft
	var created, updated int64
	if err := row.Scan(&d.ID, &created, &updated, &d.Repo, &d.Text); err != nil {
		return Draft{}, err
	}
	d.Created, d.Updated = time.Unix(created, 0), time.Unix(updated, 0)
	return d, nil
}

// List gives all drafts, the newest first.
func List(q queryer) ([]Draft, error) {
	rows, err := q.Query(`SELECT id, created, updated, repo, text FROM drafts ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Draft{}
	for rows.Next() {
		d, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// Get gives draft id.
func Get(q queryer, id int) (Draft, error) {
	d, err := scan(q.QueryRow(`SELECT id, created, updated, repo, text FROM drafts WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Draft{}, fmt.Errorf("%w #%d (see hagos drafts)", ErrNotFound, id)
	}
	return d, err
}

// Update changes draft id's text and repo.
func Update(db *sql.DB, id int, text, repo string) (Draft, error) {
	text, repo, err := clean(text, repo)
	if err != nil {
		return Draft{}, err
	}
	var d Draft
	err = store.Tx(db, func(tx *sql.Tx) error {
		if d, err = Get(tx, id); err != nil {
			return err
		}
		d.Text, d.Repo, d.Updated = text, repo, time.Now().Truncate(time.Second)
		_, err := tx.Exec(`UPDATE drafts SET text = ?, repo = ?, updated = ? WHERE id = ?`, d.Text, d.Repo, d.Updated.Unix(), id)
		return err
	})
	return d, err
}

// Remove deletes the drafts with these numbers, and tells which were not
// there.
func Remove(db *sql.DB, ids ...int) (missing []int, err error) {
	err = store.Tx(db, func(tx *sql.Tx) error {
		missing = nil
		for _, id := range ids {
			res, err := tx.Exec(`DELETE FROM drafts WHERE id = ?`, id)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				missing = append(missing, id)
			}
		}
		return nil
	})
	return missing, err
}

// RemoveAll deletes every draft and tells how many there were.
func RemoveAll(db *sql.DB) (int, error) {
	res, err := db.Exec(`DELETE FROM drafts`)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// Take removes draft id and gives it, to start it. Of two that take the
// same draft at once, one gets ErrNotFound, so it starts once. When the
// start fails, Restore puts it back.
func Take(db *sql.DB, id int) (Draft, error) {
	var d Draft
	err := store.Tx(db, func(tx *sql.Tx) error {
		var err error
		if d, err = Get(tx, id); err != nil {
			return err
		}
		_, err = tx.Exec(`DELETE FROM drafts WHERE id = ?`, id)
		return err
	})
	return d, err
}

// Restore puts back a draft that Take took, with its number: numbers are
// never given out again, so it is still free. Text and repo may be
// changed (what was started). A draft with no number gets a new one.
func Restore(db *sql.DB, d Draft) error {
	if d.ID <= 0 {
		_, err := Add(db, d.Text, d.Repo)
		return err
	}
	text, repo, err := clean(d.Text, d.Repo)
	if err != nil {
		return err
	}
	now := time.Now().Truncate(time.Second)
	if d.Created.IsZero() {
		d.Created = now
	}
	_, err = db.Exec(`INSERT INTO drafts (id, created, updated, repo, text) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET text = excluded.text, repo = excluded.repo, updated = excluded.updated`,
		d.ID, d.Created.Unix(), now.Unix(), repo, text)
	return err
}
