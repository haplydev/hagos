// Package store is Hagos' state database: one SQLite file (WAL mode)
// that every Hagos process on a machine shares, the CLI, the watch
// service and the phone server alike. A change is one transaction, so two
// processes that change the same state at once cannot lose each other's
// change or see it half written, and no lock files are needed.
//
// The driver is pure Go (modernc.org/sqlite), so CGO_ENABLED=0 builds for
// other machines (make dist) keep working.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/config"

	_ "modernc.org/sqlite" // the "sqlite" driver
)

// FileName is the database's name in Hagos' state folder.
const FileName = "state.db"

// noSync disables SQLite fsyncs for throwaway test databases.
var noSync bool

// Fast skips SQLite disk flushes for tests in this process, like testgit.Fast
// does for git. Call it in TestMain.
func Fast() { noSync = true }

// migrations make the schema, in order. Migration i brings the database to
// version i+1 (PRAGMA user_version). Only add to the end, and never change
// one that has shipped: databases out there have run it already.
//
// An older Hagos finds a newer version and uses it as it is, so a
// migration may only add (tables, columns with a default), never take away
// or rename what an older Hagos uses.
var migrations = []string{
	// 1: the queue (queue.go). An item is its JSON, so a new field needs
	// no migration. meta holds single values, like the last queue number.
	`CREATE TABLE meta (
		key   TEXT PRIMARY KEY,
		value TEXT NOT NULL
	);
	CREATE TABLE queue (
		id   INTEGER PRIMARY KEY,
		item TEXT NOT NULL
	);`,
	// 2: deploys (deploy.go). merged_prs are the PRs the watch saw merged,
	// with their merge commit, so a deploy can tell which went live.
	// deploys are what POST /hooks/deploy got; done is 1 once its event
	// is sent. Times are Unix seconds.
	`CREATE TABLE merged_prs (
		repo      TEXT NOT NULL,
		number    INTEGER NOT NULL,
		url       TEXT NOT NULL,
		title     TEXT NOT NULL,
		sha       TEXT NOT NULL,
		merged_at INTEGER NOT NULL,
		PRIMARY KEY (repo, number)
	);
	CREATE TABLE deploys (
		id        INTEGER PRIMARY KEY,
		at        INTEGER NOT NULL,
		repo      TEXT NOT NULL,
		path      TEXT NOT NULL,
		env       TEXT NOT NULL,
		app       TEXT NOT NULL,
		sha       TEXT NOT NULL,
		previous  TEXT NOT NULL,
		first     INTEGER NOT NULL,
		status    TEXT NOT NULL,
		url       TEXT NOT NULL,
		error     TEXT NOT NULL,
		sender_id TEXT NOT NULL,
		done      INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX deploys_by_app ON deploys (repo, env, app, id);
	CREATE INDEX deploys_by_sender ON deploys (repo, env, app, sender_id);
	CREATE INDEX deploys_pending ON deploys (done, repo, id);`,
	// 3: the event log (eventlog.go), kept for good. id is the event's
	// id; at is the time in it (Unix nanoseconds), the cursor of hagos
	// events --since. event is the event's JSON, so a new field needs no
	// migration.
	`CREATE TABLE events (
		seq   INTEGER PRIMARY KEY,
		id    TEXT NOT NULL UNIQUE,
		at    INTEGER NOT NULL,
		event TEXT NOT NULL
	);
	CREATE INDEX events_by_at ON events (at, seq);`,
	// 4: drafts (internal/draft): ideas kept for later, not started and
	// not queued. AUTOINCREMENT, so a number is never given out again: a
	// draft taken to start and put back when the start failed keeps its
	// number. Times are Unix seconds; repo is "" for none.
	`CREATE TABLE drafts (
		id      INTEGER PRIMARY KEY AUTOINCREMENT,
		created INTEGER NOT NULL,
		updated INTEGER NOT NULL,
		repo    TEXT NOT NULL DEFAULT '',
		text    TEXT NOT NULL
	);`,
	// 5: workstreams (internal/workstream): one goal with its repos. An item
	// is its JSON, so a new field needs no migration. One that ended stays,
	// so its name is never given to another: the work has it as a label.
	`CREATE TABLE workstreams (
		name TEXT PRIMARY KEY,
		item TEXT NOT NULL
	);`,
	// 6: the merge commits that are in a release (workstreamrelease.go), so
	// npm is asked no more. at is when Hagos saw it, in Unix seconds.
	`CREATE TABLE releases (
		sha TEXT PRIMARY KEY,
		at  INTEGER NOT NULL
	);`,
	// 7: steps only you can do (internal/todo), which outlive the worktree
	// they come from. AUTOINCREMENT, so a number you read earlier never
	// ticks off another step. path is the worktree while it is there, else
	// "". done is 0 while the step is open. Times are Unix seconds.
	`CREATE TABLE todos (
		id           INTEGER PRIMARY KEY AUTOINCREMENT,
		created      INTEGER NOT NULL,
		done         INTEGER NOT NULL DEFAULT 0,
		text         TEXT NOT NULL,
		repo         TEXT NOT NULL DEFAULT '',
		name         TEXT NOT NULL DEFAULT '',
		path         TEXT NOT NULL DEFAULT '',
		pr           TEXT NOT NULL DEFAULT '',
		before_merge INTEGER NOT NULL DEFAULT 0
	);`,
}

// busyTimeout is how long a change waits for another process's change to
// finish before it fails. Changes are small and quick; this is plenty.
const busyTimeout = 10_000 // ms

var (
	mu  sync.Mutex
	dbs = map[string]*sql.DB{} // one handle per file for the whole process
)

// Path is the database in Hagos' state folder.
func Path() string { return filepath.Join(config.StateDir(), FileName) }

// Default opens the database in Hagos' state folder.
func Default() (*sql.DB, error) { return Open(Path()) }

// Open opens the database at path, makes it if it is not there, and brings
// its schema up to date. Each path is opened once per process; later calls
// get the same handle, so callers do not close it.
func Open(path string) (*sql.DB, error) {
	mu.Lock()
	defer mu.Unlock()
	if db := dbs[path]; db != nil {
		return db, nil
	}
	db, err := open(path, migrations)
	if err != nil {
		return nil, err
	}
	dbs[path] = db
	return db, nil
}

// OpenFile opens another SQLite file than the state database, with the same
// settings and its own schema (the same rules as migrations). Only you can
// read it. It is a new handle each time: the caller closes it.
func OpenFile(path string, schema []string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}

	// SQLite gives its -wal and -shm files the mode of the database.
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	return open(path, schema)
}

// open opens a new handle to the database at path, like another process
// would.
func open(path string, schema []string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	// _txlock=immediate: a transaction takes the write lock when it begins,
	// not when it first writes. Every transaction here reads and then
	// writes; with a deferred begin, two of them could both read, and then
	// one would fail at once (SQLITE_BUSY) instead of waiting for the other.
	// _pragma is the driver's documented form; busy_timeout runs first.
	q := url.Values{}
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeout))
	if noSync {
		q.Add("_pragma", "synchronous(OFF)")
	} else {
		q.Add("_pragma", "synchronous(NORMAL)") // safe with WAL; a crash may lose the last change, not corrupt the file
	}
	q.Set("_txlock", "immediate")
	dsn := (&url.URL{Scheme: "file", Path: path, RawQuery: q.Encode()}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// Several processes may open a new database at once. Switching it to
	// WAL does not wait for busy_timeout (SQLite gives SQLITE_BUSY at
	// once), so try again for as long as busy_timeout would have waited.
	// WAL is kept in the file, so this is done once, not per connection.
	for deadline := time.Now().Add(busyTimeout * time.Millisecond); ; {
		err = setup(db, schema)
		if err == nil || !busy(err) || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Duration(10+rand.IntN(40)) * time.Millisecond)
	}
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("the database %s: %w", config.Tilde(path), err)
	}
	return db, nil
}

func setup(db *sql.DB, schema []string) error {
	// Where WAL cannot work (some network folders) SQLite keeps the old
	// journal; that is slower but still safe, so it is not an error.
	if _, err := db.Exec("PRAGMA journal_mode = WAL"); err != nil {
		return err
	}
	return migrate(db, schema)
}

// busy tells whether err is SQLITE_BUSY: another connection holds a lock.
func busy(err error) bool {
	coded, ok := errors.AsType[interface {
		error
		Code() int
	}](err)
	return ok && coded.Code()&0xff == 5 // SQLITE_BUSY and its extended codes
}

func migrate(db *sql.DB, schema []string) error {
	return Tx(db, func(tx *sql.Tx) error {
		// Read in the transaction: another process may have migrated it
		// while this one waited for the lock.
		var version int
		if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		for i := version; i < len(schema); i++ {
			if _, err := tx.Exec(schema[i]); err != nil {
				return fmt.Errorf("migration %d: %w", i+1, err)
			}
		}
		if version < len(schema) {
			// PRAGMA takes no ? parameter; the number is ours.
			if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", len(schema))); err != nil {
				return err
			}
		}
		return nil
	})
}

// Tx runs f in one transaction, which holds the write lock from the start
// (other processes' changes wait for it). It commits when f returns nil,
// and else rolls back, so nothing of a failed change is left.
func Tx(db *sql.DB, f func(tx *sql.Tx) error) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	if err := f(tx); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// Meta reads a value from the meta table; ok is false when it is not set.
func Meta(q interface {
	QueryRow(query string, args ...any) *sql.Row
}, key string) (value string, ok bool, err error) {
	err = q.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return value, err == nil, err
}

// SetMeta sets a value in the meta table.
func SetMeta(tx *sql.Tx, key, value string) error {
	_, err := tx.Exec(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}
