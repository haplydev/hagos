package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
)

func count(t *testing.T, db *sql.DB) int {
	t.Helper()
	v, _, err := Meta(db, "n")
	if err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.Atoi(v)
	return n
}

// add counts up n by one: read, then write, like the queue's changes.
func add(db *sql.DB) error {
	return Tx(db, func(tx *sql.Tx) error {
		v, _, err := Meta(tx, "n")
		if err != nil {
			return err
		}
		n, _ := strconv.Atoi(v)
		return SetMeta(tx, "n", strconv.Itoa(n+1))
	})
}

func TestOpenMigrates(t *testing.T) {
	// A folder that is not there yet, and a name a URL must escape.
	path := filepath.Join(t.TempDir(), "state dir?#x", FileName)
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := Open(path); err != nil || again != db {
		t.Errorf("Open again = %p, %v; want the same handle", again, err)
	}
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != len(migrations) {
		t.Errorf("user_version = %d, %v; want %d", version, err, len(migrations))
	}
	// Each connection gets the settings, not only the first.
	db.SetMaxIdleConns(0)
	for range 2 {
		var mode string
		if err := db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
			t.Errorf("journal_mode = %q, %v; want wal", mode, err)
		}
		var timeout, sync int
		if err := db.QueryRow("PRAGMA busy_timeout").Scan(&timeout); err != nil || timeout != busyTimeout {
			t.Errorf("busy_timeout = %d, %v; want %d", timeout, err, busyTimeout)
		}
		if err := db.QueryRow("PRAGMA synchronous").Scan(&sync); err != nil || sync != 1 {
			t.Errorf("synchronous = %d, %v; want 1 (NORMAL)", sync, err)
		}
	}
	db.SetMaxIdleConns(2)
	if _, err := os.Stat(path); err != nil {
		t.Errorf("the database is not at its path: %v", err)
	}

	// A second handle (another process) finds it migrated and runs nothing again.
	other, err := open(path, migrations)
	if err != nil {
		t.Fatalf("open a migrated database: %v", err)
	}
	other.Close()
}

// A database a released Hagos made, at an older version, is brought up to
// date and keeps what it had.
func TestMigratesOlder(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range migrations[:2] {
		if _, err := old.Exec(m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := old.Exec(`PRAGMA user_version = 2; INSERT INTO queue (id, item) VALUES (1, '{}')`); err != nil {
		t.Fatal(err)
	}
	old.Close()
	db, err := open(path, migrations)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version, items int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != len(migrations) {
		t.Errorf("user_version = %d, %v; want %d", version, err, len(migrations))
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM queue").Scan(&items); err != nil || items != 1 {
		t.Errorf("queue items = %d, %v; want 1", items, err)
	}
	if _, err := db.Exec(`INSERT INTO events (id, at, event) VALUES ('1-a', 1, '{}')`); err != nil {
		t.Errorf("no events table: %v", err)
	}
}

func TestNewerSchema(t *testing.T) {
	// A newer Hagos migrated further; this one uses the database as it is.
	path := filepath.Join(t.TempDir(), FileName)
	db, err := open(path, migrations)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(fmt.Sprintf("PRAGMA user_version = %d", len(migrations)+3)); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = open(path, migrations)
	if err != nil {
		t.Fatalf("open a newer database: %v", err)
	}
	defer db.Close()
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != len(migrations)+3 {
		t.Errorf("user_version = %d, %v; an older Hagos must not change it", version, err)
	}
}

func TestTxRollsBack(t *testing.T) {
	db, err := open(filepath.Join(t.TempDir(), FileName), migrations)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	boom := errors.New("boom")
	err = Tx(db, func(tx *sql.Tx) error {
		if err := SetMeta(tx, "n", "5"); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Tx = %v, want boom", err)
	}
	if _, ok, _ := Meta(db, "n"); ok {
		t.Error("a failed change was kept")
	}
}

func TestChangesAtOnce(t *testing.T) {
	// Handles of their own, like separate processes: no change is lost,
	// and none fails because another holds the lock.
	path := filepath.Join(t.TempDir(), FileName)
	const handles, each = 4, 25
	var wg sync.WaitGroup
	errs := make(chan error, handles*each)
	for range handles {
		db, err := open(path, migrations)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		wg.Go(func() {
			for range each {
				errs <- add(db)
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	db, _ := Open(path)
	if n := count(t, db); n != handles*each {
		t.Errorf("n = %d after %d changes", n, handles*each)
	}
}

// TestProcessesAtOnce is TestChangesAtOnce with real processes: this test
// binary run again as helperAdd.
func TestProcessesAtOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("starts processes")
	}
	path := filepath.Join(t.TempDir(), FileName)
	const procs, each = 4, 25
	var wg sync.WaitGroup
	outs := make([][]byte, procs)
	errs := make([]error, procs)
	for i := range procs {
		wg.Go(func() {
			cmd := exec.Command(os.Args[0], "-test.run=^TestHelperAdd$")
			cmd.Env = append(os.Environ(), "STORE_HELPER_DB="+path, "STORE_HELPER_N="+strconv.Itoa(each))
			outs[i], errs[i] = cmd.CombinedOutput()
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("process %d: %v\n%s", i, err, outs[i])
		}
	}
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if n := count(t, db); n != procs*each {
		t.Errorf("n = %d after %d changes from %d processes", n, procs*each, procs)
	}
}

func TestHelperAdd(t *testing.T) {
	path := os.Getenv("STORE_HELPER_DB")
	if path == "" {
		t.Skip("run by TestProcessesAtOnce")
	}
	n, _ := strconv.Atoi(os.Getenv("STORE_HELPER_N"))
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for range n {
		if err := add(db); err != nil {
			t.Fatal(err)
		}
	}
}

type codeErr int

func (e codeErr) Error() string { return "sqlite " + strconv.Itoa(int(e)) }
func (e codeErr) Code() int     { return int(e) }

func TestBusy(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{codeErr(5), true},                                // SQLITE_BUSY
		{codeErr(5 | 2<<8), true},                         // SQLITE_BUSY_SNAPSHOT
		{fmt.Errorf("migration 1: %w", codeErr(5)), true}, // wrapped
		{codeErr(6), false},                               // SQLITE_LOCKED
		{errors.New("other"), false},
		{nil, false},
	} {
		if got := busy(c.err); got != c.want {
			t.Errorf("busy(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}

func TestFast(t *testing.T) {
	old := noSync
	t.Cleanup(func() { noSync = old })
	Fast()

	db, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })

	var sync int
	if err := db.QueryRow("PRAGMA synchronous").Scan(&sync); err != nil || sync != 0 {
		t.Errorf("synchronous = %d, %v; want 0 (OFF)", sync, err)
	}
}
