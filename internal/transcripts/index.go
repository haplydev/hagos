package transcripts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/store"
)

// The index is what people and agents wrote in the copies, for a search in
// all of them at once: the logs are many gigabytes, but nearly all of that
// is tool output, which is not in it. It is made from the copies only, so
// it can be deleted at any time: the next Update builds it again.

// indexSchema has the rules of the migrations in internal/store. When it is
// the reading of the logs that changes, change the file's name instead and
// remove the old file, so all of them are read again.
var indexSchema = []string{
	// files are the logs read so far, up to byte done. tail is what stands
	// right before it, to tell a log that grew from one written again. dir
	// is the folder the session ran in, "" when not known. Times are Unix
	// nanoseconds in files and seconds in messages.
	`CREATE TABLE files (
		id   INTEGER PRIMARY KEY,
		path TEXT NOT NULL UNIQUE,
		size INTEGER NOT NULL,
		mod  INTEGER NOT NULL,
		done INTEGER NOT NULL,
		tail BLOB NOT NULL,
		dir  TEXT NOT NULL
	);
	CREATE TABLE messages (
		id   INTEGER PRIMARY KEY,
		file INTEGER NOT NULL,
		at   INTEGER NOT NULL,
		you  INTEGER NOT NULL
	);
	CREATE INDEX messages_by_file ON messages (file);
	CREATE VIRTUAL TABLE texts USING fts5(text, tokenize = 'unicode61 remove_diacritics 0');`,
}

const (
	// indexTail is how many bytes before the end of what was read are kept.
	indexTail = 512
	// indexSay is how much there is to read before Update tells of it.
	indexSay = 200 << 20
)

// IndexPath is the index's file.
func IndexPath() string { return filepath.Join(config.StateDir(), "transcripts.db") }

// Log is one session log among the copies.
type Log struct {
	Path    string // in Dir, with slashes: claude/projects/..., machines/<name>/...
	File    string // where it is
	Tool    string // claude, codex, pi, antigravity
	Machine string // "" for this machine
	Dir     string // the folder the session ran in, "" when not known
}

// Message is something a person or an agent wrote in a session.
type Message struct {
	Log  Log
	At   time.Time
	You  bool // you wrote it, not an agent
	Text string
}

// LogReader reads l from byte from on and gives each message to add (At,
// You and Text). It returns where it stopped, after the last whole line, and
// the folder the session ran in.
type LogReader func(l Log, from int64, add func(Message)) (end int64, dir string, err error)

// Index is the open index. Close it after use, so one that was deleted is
// not written to for long.
type Index struct{ db *sql.DB }

// OpenIndex opens the index, and makes an empty one when there is none.
func OpenIndex() (*Index, error) {
	db, err := store.OpenFile(IndexPath(), indexSchema)
	if err != nil {
		return nil, indexError(err)
	}
	return &Index{db}, nil
}

func (ix *Index) Close() error { return ix.db.Close() }

// indexError is err with what to do about it.
func indexError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return fmt.Errorf("the index of the transcripts: %w (when it stays broken, delete %s*: it is built again)", err, config.Tilde(IndexPath()))
}

// newLog is the copy at rel (in Dir, with slashes), or ok false when it is
// no session log: a lock, or a tool's output.
func newLog(rel string) (l Log, ok bool) {
	l = Log{Path: rel, File: filepath.Join(Dir(), filepath.FromSlash(rel))}
	if rest, found := strings.CutPrefix(rel, MachinesDir+"/"); found {
		l.Machine, rel, _ = strings.Cut(rest, "/")
	}
	l.Tool, _, ok = strings.Cut(rel, "/")
	return l, ok && isJSONL(rel) && !strings.Contains(rel, "/tool-results/")
}

type indexedFile struct {
	id, size, mod, done int64
	tail                []byte
	dir                 string
}

// indexWaitNotice is how long Update waits for the lock before telling the
// user why it is waiting. Tests make it shorter.
var indexWaitNotice = time.Second

// Update reads what is new in the copies into the index, and takes out the
// logs that are gone. One Update runs at a time; another one waits until
// ctx is done. When ctx ends in the middle, what was read stays, and the
// next Update goes on from there. say tells why it takes long. A log that
// cannot be read is an error in Stats, and the others still go in.
func (ix *Index) Update(ctx context.Context, read LogReader, say func(string)) (Stats, error) {
	var st Stats
	lockFile := filepath.Join(Dir(), ".index.lock")
	short, cancel := context.WithTimeout(ctx, indexWaitNotice)
	unlock, err := lock(short, lockFile)
	cancel()
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		say("Another Hagos reads new transcripts into the index. Waiting for it...")
		unlock, err = lock(ctx, lockFile)
	}
	if err != nil {
		return st, err
	}
	defer unlock()

	known, err := ix.files()
	if err != nil {
		return st, indexError(err)
	}
	type change struct {
		log  Log
		info fs.FileInfo
	}
	var changed []change
	var bytes int64
	there := map[string]bool{}
	whole := true // every folder could be read
	err = filepath.WalkDir(Dir(), func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			whole = false
			st.fail("%s: %v", p, err)
			return nil
		}
		rel, _ := filepath.Rel(Dir(), p)
		l, ok := newLog(filepath.ToSlash(rel))
		if !ok || !d.Type().IsRegular() {
			return nil
		}
		there[l.Path] = true

		info, err := d.Info()
		if err != nil {
			return nil // renamed since the folder was read: the next time
		}
		if f, ok := known[l.Path]; !ok || f.size != info.Size() || f.mod != info.ModTime().UnixNano() {
			changed = append(changed, change{l, info})
			bytes += max(info.Size()-f.done, 0)
		}
		return nil
	})
	if err != nil {
		return st, err // ctx
	}

	if bytes > indexSay {
		say(fmt.Sprintf("Reading %.1f GB of transcripts into the index. This takes a minute or so the first time...", float64(bytes)/1e9))
	}
	for _, c := range changed {
		if ctx.Err() != nil {
			return st, ctx.Err()
		}
		n, err := ix.updateLog(c.log, c.info, known[c.log.Path], read)
		if err != nil {
			st.fail("%s: %v", c.log.Path, err)
			continue
		}
		st.Files++
		st.Bytes += n
	}
	for p, f := range known {
		if !whole || there[p] {
			continue
		}
		if err := store.Tx(ix.db, func(tx *sql.Tx) error { return forget(tx, f.id) }); err != nil {
			return st, indexError(err)
		}
	}
	return st, nil
}

// files are the logs in the index, by their path in Dir.
func (ix *Index) files() (map[string]indexedFile, error) {
	rows, err := ix.db.Query("SELECT id, path, size, mod, done, tail, dir FROM files")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := map[string]indexedFile{}
	for rows.Next() {
		var f indexedFile
		var p string
		if err := rows.Scan(&f.id, &p, &f.size, &f.mod, &f.done, &f.tail, &f.dir); err != nil {
			return nil, err
		}
		out[p] = f
	}
	return out, rows.Err()
}

// updateLog reads what is new in l in one transaction, so its messages and
// how far it was read always fit together. It returns the bytes it read.
func (ix *Index) updateLog(l Log, info fs.FileInfo, f indexedFile, read LogReader) (int64, error) {
	file, err := os.Open(l.File)
	if err != nil {
		return 0, err
	}
	defer file.Close()

	from := f.done
	if string(tailBefore(file, from)) != string(f.tail) {
		from = 0 // it was written again
	}
	l.Dir = f.dir
	var n int64
	err = store.Tx(ix.db, func(tx *sql.Tx) error {
		if from == 0 && f.id != 0 {
			if err := forget(tx, f.id); err != nil {
				return err
			}
		}
		if from == 0 {
			res, err := tx.Exec("INSERT INTO files (path, size, mod, done, tail, dir) VALUES (?, 0, 0, 0, x'', '')", l.Path)
			if err != nil {
				return err
			}
			if f.id, err = res.LastInsertId(); err != nil {
				return err
			}
		}

		var failed error
		end, dir, err := read(l, from, func(m Message) {
			if failed != nil {
				return
			}
			if m.At.IsZero() {
				m.At = info.ModTime()
			}
			failed = insert(tx, f.id, m)
		})
		if err = errors.Join(err, failed); err != nil {
			return err
		}
		n = end - from

		_, err = tx.Exec("UPDATE files SET size = ?, mod = ?, done = ?, tail = ?, dir = ? WHERE id = ?",
			info.Size(), info.ModTime().UnixNano(), end, tailBefore(file, end), dir, f.id)
		return err
	})
	return n, err
}

func insert(tx *sql.Tx, file int64, m Message) error {
	res, err := tx.Exec("INSERT INTO messages (file, at, you) VALUES (?, ?, ?)", file, m.At.Unix(), m.You)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO texts (rowid, text) VALUES (?, ?)", id, m.Text)
	return err
}

// forget takes a log and its messages out.
func forget(tx *sql.Tx, file int64) error {
	for _, q := range []string{
		"DELETE FROM texts WHERE rowid IN (SELECT id FROM messages WHERE file = ?)",
		"DELETE FROM messages WHERE file = ?",
		"DELETE FROM files WHERE id = ?",
	} {
		if _, err := tx.Exec(q, file); err != nil {
			return err
		}
	}
	return nil
}

// tailBefore is the indexTail bytes of f before end, or what there is. Never
// nil: the column takes no NULL.
func tailBefore(f *os.File, end int64) []byte {
	b := make([]byte, min(end, indexTail))
	n, _ := f.ReadAt(b, end-int64(len(b)))
	return b[:n]
}

// Search gives each message that matches the FTS5 query, newest first.
func (ix *Index) Search(ctx context.Context, query string, found func(Message)) error {
	rows, err := ix.db.QueryContext(ctx, `SELECT f.path, f.dir, m.at, m.you, texts.text
		FROM texts JOIN messages m ON m.id = texts.rowid JOIN files f ON f.id = m.file
		WHERE texts MATCH ? ORDER BY m.at DESC, m.id DESC`, query)
	if err != nil {
		return indexError(err)
	}
	defer rows.Close()

	for rows.Next() {
		var m Message
		var p, dir string
		var at int64
		if err := rows.Scan(&p, &dir, &at, &m.You, &m.Text); err != nil {
			return indexError(err)
		}
		m.Log, _ = newLog(p)
		m.Log.Dir, m.At = dir, time.Unix(at, 0).UTC()
		found(m)
	}
	if err := rows.Err(); err != nil {
		return indexError(err)
	}
	return nil
}
