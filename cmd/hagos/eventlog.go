package main

// The event log: every event the watch service finds, also when no plugin
// asked for it. It is in Hagos' state database (internal/store), one row
// per event, and kept for good: about 5 MB a month, and --since reads
// only the new rows by an index. `hagos events` reads it, so a program
// that was down can catch up from where it was. It was in events.jsonl
// before; the first Hagos that uses the database takes that in
// (importEventLog).

import (
	"bufio"
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/store"
	"github.com/haplydev/hagos/internal/usage"
)

// eventLogFile is where the log was before the state database.
func eventLogFile() string { return filepath.Join(config.StateDir(), "events.jsonl") }

// eventLogImported has the databases this process has seen events.jsonl
// taken into, so it looks only once.
var eventLogImported sync.Map

// eventLogDB is the state database, with events.jsonl taken in. When that
// fails, it gives the database too: new events can still be written, and
// the import is tried again next time.
func eventLogDB() (*sql.DB, error) {
	db, err := store.Default()
	if err != nil {
		return nil, err
	}
	if _, done := eventLogImported.Load(store.Path()); done {
		return db, nil
	}
	if err := importEventLog(db, eventLogFile()); err != nil {
		return db, err
	}
	eventLogImported.Store(store.Path(), true)
	return db, nil
}

// importEventLog moves the log from events.jsonl, which an older Hagos
// wrote, into the database. It runs once per database: the same
// transaction notes that it ran. The file is kept, as
// events.jsonl.imported.
func importEventLog(db *sql.DB, file string) error {
	read := false
	err := store.Tx(db, func(tx *sql.Tx) error {
		if _, done, err := store.Meta(tx, "events.imported"); err != nil || done {
			return err
		}
		f, err := os.Open(file)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return fmt.Errorf("could not take in the old event log: %w\nMake it readable, or move it away to start with an empty log", err)
		default:
			defer f.Close()
			read = true
			r := bufio.NewReader(f) // no limit on a line's length
			for {
				line, err := r.ReadBytes('\n')
				line = bytes.TrimSpace(line)
				var ev pluginEvent
				// A line cut short by a crash is skipped.
				if len(line) > 0 && json.Unmarshal(line, &ev) == nil && ev.ID != "" {
					if err := insertEvent(tx, ev.ID, line); err != nil {
						return err
					}
				}
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					return fmt.Errorf("could not take in the old event log: %w\nMake it readable, or move it away to start with an empty log", err)
				}
			}
		}
		return store.SetMeta(tx, "events.imported", time.Now().UTC().Format(time.RFC3339))
	})
	if err == nil && read {
		_ = os.Rename(file, file+".imported") // the database has it; this file is only read once anyway
	}
	return err
}

// insertEvent adds an event's JSON to the log. An id that is there
// already is left as it is.
func insertEvent(tx *sql.Tx, id string, data []byte) error {
	_, err := tx.Exec(`INSERT INTO events (id, at, event) VALUES (?, ?, ?) ON CONFLICT (id) DO NOTHING`,
		id, eventNanos(id), string(data))
	return err
}

// logEvent adds ev to the event log. A notification is a message to you,
// not something that happened to the work, so it is left out. The caller
// holds the event bus lock. It tells whether ev is in the log now.
func logEvent(ev pluginEvent) bool {
	if ev.Type == "notify" {
		return false
	}
	data, err := json.Marshal(ev)
	if err != nil {
		return false
	}
	db, err := eventLogDB()
	if db == nil {
		fmt.Fprintf(os.Stderr, "warning: the %s event is not in the event log: %v\n", ev.Type, err)
		return false
	}
	err = store.Tx(db, func(tx *sql.Tx) error { return insertEvent(tx, ev.ID, data) })
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: the %s event is not in the event log: %v\n", ev.Type, err)
	}
	return err == nil
}

// eventNanos is the time in an event's id, which is also the cursor.
func eventNanos(id string) int64 {
	head, _, _ := strings.Cut(id, "-")
	n, _ := strconv.ParseInt(head, 10, 64)
	return n
}

// readEventLog is the events after the cursor time, oldest first.
func readEventLog(after int64) ([]pluginEvent, error) {
	db, err := eventLogDB()
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(`SELECT event FROM events WHERE at > ? ORDER BY at, seq`, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []pluginEvent
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var ev pluginEvent
		if json.Unmarshal([]byte(data), &ev) != nil {
			continue
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

// readNewEvents is the events after the cursor time in the rows after seq, in
// the order they came in the log, and the last of those rows. A row never
// changes, and a new one always gets a higher seq.
func readNewEvents(seq, after int64) ([]pluginEvent, int64, error) {
	db, err := eventLogDB()
	if err != nil {
		return nil, seq, err
	}
	rows, err := db.Query(`SELECT seq, event FROM events WHERE seq > ? AND at > ? ORDER BY seq`, seq, after)
	if err != nil {
		return nil, seq, err
	}
	defer rows.Close()

	var out []pluginEvent
	for rows.Next() {
		var data string
		if err := rows.Scan(&seq, &data); err != nil {
			return nil, seq, err
		}
		var ev pluginEvent
		if json.Unmarshal([]byte(data), &ev) == nil {
			out = append(out, ev)
		}
	}
	return out, seq, rows.Err()
}

var eventCursorRe = regexp.MustCompile(`^\d{16,}-[0-9a-f]+$`)

// parseSince turns --since into a cursor time: the cursor of an earlier
// answer (an event id), a time (RFC 3339), or how long ago (90m, 24h, 7d).
func parseSince(s string, now time.Time) (int64, error) {
	switch {
	case s == "":
		return 0, nil
	case eventCursorRe.MatchString(s):
		return eventNanos(s), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UnixNano(), nil
	}
	if days, ok := strings.CutSuffix(s, "d"); ok {
		if n, err := strconv.ParseFloat(days, 64); err == nil && n >= 0 {
			return now.Add(-time.Duration(n * 24 * float64(time.Hour))).UnixNano(), nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d >= 0 {
		return now.Add(-d).UnixNano(), nil
	}
	return 0, fmt.Errorf("--since %q is not a cursor, a time (2026-11-21T07:00:00Z) or how long ago (90m, 24h, 7d)", s)
}

// eventsDefaultWindow is how far back hagos events goes without --since.
const eventsDefaultWindow = 30 * 24 * time.Hour

// eventsOutput is `hagos events -o json`.
type eventsOutput struct {
	Events []pluginEvent `json:"events"`
	Cursor string        `json:"cursor"` // --since for the next call
}

func printEvents(out eventsOutput) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// eventsCmd is `hagos events [--since <cursor>] [-o json]`: what happened
// to the work, as the watch service wrote it down.
func (a *app) eventsCmd(args []string) error {
	if len(args) > 0 {
		return errors.New("usage: hagos events [--since <cursor | time | 24h>] [--label key=value] [-o json]")
	}
	if a.o.output != "" && a.o.output != "json" {
		return fmt.Errorf("unknown output format %q (supported: json)", a.o.output)
	}
	now := time.Now()
	after, err := parseSince(a.o.since, now)
	if err != nil {
		return err
	}
	// Without --since, the last 30 days: the log is kept for good, and
	// all of it would be long. The cursor still starts from now (below).
	from := after
	if a.o.since == "" {
		from = now.Add(-eventsDefaultWindow).UnixNano()
	}
	evs, err := readEventLog(from)
	if err != nil {
		return err
	}
	// The cursor is the last event read, also one --label left out.
	lastRead := ""
	if len(evs) > 0 {
		lastRead = evs[len(evs)-1].ID
	}
	evs = slices.DeleteFunc(evs, func(e pluginEvent) bool { return !hasLabels(e.Task, a.o.labels) })
	if a.o.output == "json" {
		out := eventsOutput{Events: evs, Cursor: a.o.since}
		switch {
		case lastRead != "":
			out.Cursor = lastRead
		case !eventCursorRe.MatchString(a.o.since):
			// Nothing yet: the next call asks from here, not for it all.
			if after == 0 {
				after = now.UnixNano()
			}
			out.Cursor = fmt.Sprintf("%d-0", after)
		}
		if out.Events == nil {
			out.Events = []pluginEvent{}
		}
		return printEvents(out)
	}
	if len(evs) == 0 {
		fmt.Println("No events. The watch service writes them down as they happen (hagos watch --install).")
		if !watchServiceRunning() {
			fmt.Println("! The watch service is not running.")
		}
		return nil
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "WHEN\tEVENT\tREPO\tWORKTREE\tWHAT")
	for _, ev := range evs {
		where := ev.Worktree
		if ev.Machine != "" && ev.Machine != fleet.LocalName() && where != "" {
			where += "@" + ev.Machine
		}
		// The text is other people's (a build log, a PR title): no
		// escapes for the terminal, and one line.
		what := strings.Join(strings.Fields(termSafe(ev.describe())), " ")
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", ev.At.Local().Format("Jan 2 15:04"), ev.Type, config.OrDash(ev.Repo), config.OrDash(where), truncate(what, 80))
	}
	return tw.Flush()
}

// describe is the event's own facts on one line, for hagos events.
func (ev pluginEvent) describe() string {
	pr := ""
	if ev.PR != nil {
		pr = strings.TrimSpace(fmt.Sprintf("#%d %s", ev.PR.Number, ev.PR.Title))
	}
	switch ev.Type {
	case "started":
		if ev.Task != nil {
			return config.FirstNonEmpty(ev.Task.Title, ev.Task.Text, ev.Task.ID, "-")
		}
	case "blocked", "done":
		return strings.TrimSpace(ev.Agent + " " + usage.FormatUSD(ev.CostUSD, ev.CostUSD > 0))
	case "review":
		if ev.Review != nil && ev.Review.Count > 0 {
			return config.Plural(ev.Review.Count, "finding")
		}
		return "clean"
	case "checks_failed":
		if ev.Checks != nil {
			return checksText(ev.PR, ev.Checks)
		}
	case "main_failed":
		if ev.Checks != nil {
			s := ev.Branch + " is red"
			if ev.PR != nil { // else it can be another one too
				s += fmt.Sprintf(" since #%d", ev.PR.Number)
			}
			return s + ": " + shortList(ev.Checks.Failed)
		}
	case "failed":
		return config.FirstNonEmpty(ev.Error, ev.Start, "-")
	case "merged":
		if ev.PR != nil && ev.PR.Cause != "" {
			return pr + " (" + ev.PR.causeText() + ")"
		}
	case "loop_run":
		if ev.Loop != nil {
			return strings.TrimSpace(ev.Loop.Key + ": " + ev.Loop.Result + " " + pr)
		}
	case "deployed", "deploy_failed":
		if d := ev.Deploy; d != nil {
			s := deployWhere(d.Env, d.App) + " " + shortSHA(d.Commit) + ": "
			switch {
			case ev.Type == "deploy_failed":
				s += config.FirstNonEmpty(ev.Error, "failed")
			case d.Rollback:
				s += "rollback"
			case len(ev.PRs) == 0 && ev.PRsUnknown != "":
				s += "PRs unknown"
			case len(ev.PRs) == 0:
				s += "no PRs"
			default:
				var nums []string
				for _, p := range ev.PRs {
					nums = append(nums, fmt.Sprintf("#%d", p.Number))
				}
				s += strings.Join(nums, " ")
				if ev.PRsUnknown != "" {
					s += ", maybe more"
				}
			}
			return s
		}
	}
	return config.OrDash(pr)
}
