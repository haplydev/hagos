package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"time"

	_ "modernc.org/sqlite"
)

const (
	// waitMax is how long an event waits for a hub.
	waitMax = 7 * 24 * time.Hour
	// eventAge is how long it keeps an event. GitHub can send a webhook
	// again for 3 days, and that must not make a second event.
	eventAge = waitMax + 3*24*time.Hour
	// hubAge is when it forgets a hub that has been away.
	hubAge = 30 * 24 * time.Hour
	// setUpAge is how long until someone may get the setup link again in
	// the same repo.
	setUpAge = 365 * 24 * time.Hour

	maxHubs    = 10  // of one user
	maxWaiting = 200 // events of one user
)

const schema = `
CREATE TABLE IF NOT EXISTS hubs (
	user INTEGER NOT NULL, id TEXT NOT NULL, seen INTEGER NOT NULL,
	PRIMARY KEY (user, id)
) STRICT;
CREATE TABLE IF NOT EXISTS events (
	id TEXT PRIMARY KEY,
	what TEXT NOT NULL UNIQUE,        -- the comment, or the webhook that had the label
	installation INTEGER NOT NULL,
	repo TEXT NOT NULL,               -- owner/name
	repo_id INTEGER NOT NULL,
	number INTEGER NOT NULL,
	kind TEXT NOT NULL,
	node TEXT NOT NULL,
	thread TEXT NOT NULL,             -- the node of the issue or PR
	user INTEGER NOT NULL,            -- who did it
	at INTEGER NOT NULL,
	hub TEXT NOT NULL DEFAULT '',     -- got the offer, and has not answered
	say TEXT NOT NULL DEFAULT '',     -- the answer Connect must post itself
	tries INTEGER NOT NULL DEFAULT 0, -- to post it
	next_try INTEGER NOT NULL DEFAULT 0,
	done INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE INDEX IF NOT EXISTS events_waiting ON events (user, at) WHERE done = 0;
CREATE TABLE IF NOT EXISTS declined ( -- hubs that do not have the event's repo
	event TEXT NOT NULL REFERENCES events (id) ON DELETE CASCADE, hub TEXT NOT NULL,
	PRIMARY KEY (event, hub)
) STRICT;
CREATE TABLE IF NOT EXISTS said ( -- the refusals and answers hubs posted
	event TEXT NOT NULL, code TEXT NOT NULL, at INTEGER NOT NULL,
	PRIMARY KEY (event, code)
) STRICT;
CREATE TABLE IF NOT EXISTS set_up ( -- who got the setup link where
	user INTEGER NOT NULL, repo_id INTEGER NOT NULL, at INTEGER NOT NULL,
	PRIMARY KEY (user, repo_id)
) STRICT;`

// event is a row of events.
type event struct {
	ID   string
	What string
	place
	Repo   string
	Number int
	Kind   string
	Node   string
	Thread string
	User   int64
	At     time.Time
	Say    string
	Tries  int
}

const eventColumns = "id, what, installation, repo, repo_id, number, kind, node, thread, user, at, say, tries"

func scanEvent(row interface{ Scan(...any) error }) (*event, error) {
	var e event
	var at int64
	err := row.Scan(&e.ID, &e.What, &e.Installation, &e.Repo, &e.RepoID, &e.Number, &e.Kind, &e.Node, &e.Thread, &e.User, &at, &e.Say, &e.Tries)
	e.At = time.Unix(at, 0).UTC()
	return &e, err
}

// store keeps the hubs and the events that wait.
type store struct{ db *sql.DB }

// fastStore skips SQLite disk flushes for throwaway test databases.
var fastStore bool

func openStore(path string) (*store, error) {
	// SQLite would make a file that others can read.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	if fastStore {
		dsn += "&_pragma=synchronous(OFF)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One connection: each change is whole before the next one starts.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		return nil, errors.Join(fmt.Errorf("%s: %w", path, err), db.Close())
	}
	return &store{db}, nil
}

func (s *store) close() error { return s.db.Close() }

func (s *store) tx(ctx context.Context, f func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// add keeps a new event. It is false when the event is there already, or the
// user has too many that wait.
func (s *store) add(ctx context.Context, e *event) (bool, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO events (id, what, installation, repo, repo_id, number, kind, node, thread, user, at)
		SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ? WHERE (SELECT count(*) FROM events WHERE user = ? AND done = 0) < ?
		ON CONFLICT (what) DO NOTHING`,
		e.ID, e.What, e.Installation, e.Repo, e.RepoID, e.Number, e.Kind, e.Node, e.Thread, e.User, e.At.Unix(), e.User, maxWaiting)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

var errHubs = fmt.Errorf("you have %d hubs already: run hagos connect off on one you don't use", maxHubs)

// seen notes that the user's hub is there now.
func (s *store) seen(ctx context.Context, user int64, hub string, now time.Time) error {
	res, err := s.db.ExecContext(ctx, `INSERT INTO hubs (user, id, seen)
		SELECT ?, ?, ? WHERE EXISTS (SELECT 1 FROM hubs WHERE user = ? AND id = ?) OR (SELECT count(*) FROM hubs WHERE user = ?) < ?
		ON CONFLICT (user, id) DO UPDATE SET seen = excluded.seen`, user, hub, now.Unix(), user, hub, user, maxHubs)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return errors.Join(err, errHubs)
	}
	return nil
}

// forget forgets the hub, and tells whether it knew it. What the hub was
// offered goes to the user's next hub.
func (s *store) forget(ctx context.Context, user int64, hub string) (known bool, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM hubs WHERE user = ? AND id = ?`, user, hub)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		known = true
		_, err = tx.ExecContext(ctx, `UPDATE events SET hub = '' WHERE user = ? AND hub = ? AND done = 0`, user, hub)
		return err
	})
	return known, err
}

// next offers the user's oldest event to the hub, or gives nil. An event
// that another hub got and did not answer waits for that one: it may have
// started the work. A hub that was forgotten while it waited gets nothing:
// the event would wait for it, and it does not come back.
func (s *store) next(ctx context.Context, user int64, hub string, now time.Time) (e *event, err error) {
	err = s.tx(ctx, func(tx *sql.Tx) error {
		e, err = scanEvent(tx.QueryRowContext(ctx, `SELECT `+eventColumns+` FROM events
			WHERE user = ? AND done = 0 AND say = '' AND at > ? AND hub IN ('', ?)
			AND NOT EXISTS (SELECT 1 FROM declined WHERE event = events.id AND declined.hub = ?)
			AND EXISTS (SELECT 1 FROM hubs WHERE hubs.user = events.user AND hubs.id = ?)
			ORDER BY at, id LIMIT 1`, user, now.Add(-waitMax).Unix(), hub, hub, hub))
		if errors.Is(err, sql.ErrNoRows) {
			e = nil
			return nil
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE events SET hub = ? WHERE id = ?`, hub, e.ID)
		return err
	})
	return e, err
}

var errNotYours = errors.New("this hub does not have that event any more")

// take notes the hub's answer to an offer. The same answer again is fine: the
// hub may not have heard that it got through. For anything else it is
// errNotYours, and the hub must not do the work.
func (s *store) take(ctx context.Context, user int64, hub, id string, mine bool) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		if mine {
			res, err := tx.ExecContext(ctx, `UPDATE events SET done = 1 WHERE id = ? AND user = ? AND hub = ? AND say = ''`, id, user, hub)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n == 0 {
				return errors.Join(err, errNotYours)
			}
			return nil
		}

		res, err := tx.ExecContext(ctx, `UPDATE events SET hub = '' WHERE id = ? AND user = ? AND hub = ? AND done = 0`, id, user, hub)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			var before bool
			err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM declined JOIN events ON id = event
				WHERE event = ? AND user = ? AND declined.hub = ?)`, id, user, hub).Scan(&before)
			if err != nil || !before {
				return errors.Join(err, errNotYours)
			}
			return nil
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO declined (event, hub) VALUES (?, ?) ON CONFLICT DO NOTHING`, id, hub); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE events SET say = 'not-here' WHERE id = ? AND NOT EXISTS (
			SELECT 1 FROM hubs WHERE user = ? AND id NOT IN (SELECT hub FROM declined WHERE event = ?))`, id, user, id)
		return err
	})
}

// clean forgets what is too old, and marks the events that waited too long.
func (s *store) clean(ctx context.Context, now time.Time) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		for _, q := range []struct {
			sql string
			age time.Duration
		}{
			{`DELETE FROM hubs WHERE seen < ?`, hubAge},
			{`DELETE FROM events WHERE at < ?`, eventAge},
			{`DELETE FROM said WHERE at < ?`, hubAge + eventAge}, // the tickets are too old then
			{`DELETE FROM set_up WHERE at < ?`, setUpAge},
			{`UPDATE events SET say = 'no-hub' WHERE done = 0 AND say = '' AND at <= ? AND user IN (SELECT user FROM hubs)`, waitMax},
		} {
			if _, err := tx.ExecContext(ctx, q.sql, now.Add(-q.age).Unix()); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *store) events(ctx context.Context, where string, args ...any) ([]*event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+eventColumns+` FROM events WHERE `+where+` ORDER BY at, id LIMIT 200`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []*event
	for rows.Next() {
		e, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, e)
	}
	return all, rows.Err()
}

// strays are the events of people with no hub.
func (s *store) strays(ctx context.Context, now time.Time) ([]*event, error) {
	return s.events(ctx, `done = 0 AND say = '' AND next_try <= ? AND user NOT IN (SELECT user FROM hubs)`, now.Unix())
}

// toSay are the events Connect must answer itself.
func (s *store) toSay(ctx context.Context, now time.Time) ([]*event, error) {
	return s.events(ctx, `done = 0 AND say != '' AND next_try <= ?`, now.Unix())
}

func (s *store) done(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE events SET done = 1 WHERE id = ?`, id)
	return err
}

func (s *store) later(ctx context.Context, id string, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE events SET tries = tries + 1, next_try = ? WHERE id = ?`, at.Unix(), id)
	return err
}

// sendSetUp lets the event's answer be the setup link. Not when a hub got
// the event since.
func (s *store) sendSetUp(ctx context.Context, e *event) error {
	_, err := s.db.ExecContext(ctx, `UPDATE events SET say = 'set-up', tries = 0, next_try = 0 WHERE id = ? AND hub = ''`, e.ID)
	return err
}

// hadSetUp tells whether the person got the setup link in the repo: once is
// enough.
func (s *store) hadSetUp(ctx context.Context, e *event) (had bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM set_up WHERE user = ? AND repo_id = ?)`, e.User, e.RepoID).Scan(&had)
	return had, err
}

func (s *store) gotSetUp(ctx context.Context, e *event, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO set_up (user, repo_id, at) VALUES (?, ?, ?) ON CONFLICT DO NOTHING`, e.User, e.RepoID, now.Unix())
	return err
}

// uninstalled deletes the events of an installation that is gone.
func (s *store) uninstalled(ctx context.Context, installation int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM events WHERE installation = ?`, installation)
	return err
}

// maxSaid is how many different comments one event gets.
const maxSaid = 3

// maySay notes that a hub posts the comment, and tells whether it may: each
// one once for an event.
func (s *store) maySay(ctx context.Context, event, code string, now time.Time) (bool, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO said (event, code, at) SELECT ?, ?, ?
		WHERE (SELECT count(*) FROM said WHERE event = ?) < ? ON CONFLICT DO NOTHING`, event, code, now.Unix(), event, maxSaid)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *store) unsay(ctx context.Context, event, code string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM said WHERE event = ? AND code = ?`, event, code)
	return err
}
