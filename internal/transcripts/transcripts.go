// Package transcripts keeps a copy of every agent session log on this
// machine (Claude Code, Codex, Pi, Antigravity) in Hagos' own state folder,
// for good. The harnesses delete their logs by their own rules (Claude Code
// after 30 days), and a pool machine takes them with it when it is deleted.
//
// <state>/transcripts/
//
//	claude/projects/...          ~/.claude/projects (.jsonl and tool-results)
//	codex/sessions/...           ~/.codex/sessions
//	codex/archived_sessions/...  ~/.codex/archived_sessions
//	pi/sessions/...              ~/.pi/agent/sessions
//	antigravity/brain/...        transcript.jsonl and transcript_full.jsonl
//	machines/<name>/...          the same, pulled from fleet machines (hub)
//
// Nothing here is ever deleted. Session logs only grow, so a sync copies
// what was added since the last one. When a log was rewritten instead (it
// is shorter, or its start or end differs), the old copy is kept next to
// it as <name>.old-<time>.<ext>, and the new one is copied whole.
package transcripts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/usage"
)

// MachinesDir is the folder in Dir with what came from other machines.
const MachinesDir = "machines"

// checkLen is how much of the start and of the end of a copy is compared
// with the source, to tell a log that grew from one that was rewritten.
const checkLen = 4 << 10

// maxErrs is how many errors a sync keeps for its caller.
const maxErrs = 10

// Dir is where the copies are.
func Dir() string { return filepath.Join(config.StateDir(), "transcripts") }

// source is one folder of session logs a harness writes.
type source struct {
	name  string // its folder in Dir
	root  string
	match func(rel string) bool // rel has slashes
}

func isJSONL(rel string) bool { return strings.HasSuffix(rel, ".jsonl") }

// sources are the session log folders of every harness Hagos knows.
func sources() []source {
	home, _ := os.UserHomeDir()
	return []source{
		{"claude/projects", filepath.Join(usage.ClaudeConfigDir(), "projects"), func(rel string) bool {
			// Sessions and subagents are .jsonl; a long tool output is
			// in <session>/tool-results/, and the session points to it.
			return isJSONL(rel) || strings.Contains("/"+rel, "/tool-results/")
		}},
		{"codex/sessions", filepath.Join(usage.CodexHome(), "sessions"), isJSONL},
		{"codex/archived_sessions", filepath.Join(usage.CodexHome(), "archived_sessions"), isJSONL},
		{"pi/sessions", filepath.Join(home, ".pi", "agent", "sessions"), isJSONL},
		{"antigravity/brain", filepath.Join(usage.AgyDataDir(), "brain"), func(rel string) bool {
			// logs/chunks/ has the same lines again, in pieces.
			b := path.Base(rel)
			return (b == "transcript.jsonl" || b == "transcript_full.jsonl") && !strings.Contains(rel, "/chunks/")
		}},
	}
}

// Path is where the copy of the session log src is (or will be). ok is
// false when src is not a session log Hagos keeps.
func Path(src string) (string, bool) {
	for _, s := range sources() {
		rel, err := filepath.Rel(s.root, src)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		if s.match(filepath.ToSlash(rel)) {
			return filepath.Join(Dir(), filepath.FromSlash(s.name), rel), true
		}
	}
	return "", false
}

// Stats is what a sync or a pull did.
type Stats struct {
	Files int      // files that were new or grew
	Bytes int64    // bytes copied
	Kept  int      // old copies kept because the log was rewritten
	Errs  []string // the first maxErrs errors; the other files were still copied
}

func (st *Stats) fail(format string, args ...any) {
	if len(st.Errs) < maxErrs {
		st.Errs = append(st.Errs, fmt.Sprintf(format, args...))
	}
}

// Err is the errors of st as one error, or nil.
func (st Stats) Err() error {
	if len(st.Errs) == 0 {
		return nil
	}
	return errors.New(strings.Join(st.Errs, "; "))
}

// lock takes the flock at p, and waits for it until ctx is done.
func lock(ctx context.Context, p string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				f.Close()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, fmt.Errorf("another sync of the transcripts runs: %w", ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// Sync copies what is new in every session log on this machine. One sync
// runs at a time; another one waits until ctx is done. When ctx ends in
// the middle, what was copied stays, and the next sync goes on from there.
func Sync(ctx context.Context) (Stats, error) {
	var st Stats
	unlock, err := lock(ctx, filepath.Join(Dir(), ".lock"))
	if err != nil {
		return st, err
	}
	defer unlock()
	for _, s := range sources() {
		dstRoot := filepath.Join(Dir(), filepath.FromSlash(s.name))
		err := filepath.WalkDir(s.root, func(p string, d fs.DirEntry, err error) error {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			if err != nil {
				if p != s.root && !errors.Is(err, fs.ErrNotExist) {
					st.fail("%s: %v", p, err)
				}
				return nil // a folder that went, or one it may not read
			}
			if !d.Type().IsRegular() { // folders, and links: not followed
				return nil
			}
			rel, err := filepath.Rel(s.root, p)
			if err != nil || !s.match(filepath.ToSlash(rel)) {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil // gone since the folder was read
			}
			st.copy(p, filepath.Join(dstRoot, rel), info)
			return nil
		})
		if err != nil {
			return st, err // ctx
		}
	}
	return st, nil
}

// copy brings the copy dst of src up to date, and counts it in st.
func (st *Stats) copy(src, dst string, info fs.FileInfo) {
	n, kept, err := syncFile(src, dst, info)
	if n > 0 || kept {
		st.Files++
	}
	st.Bytes += n
	if kept {
		st.Kept++
	}
	if err != nil {
		st.fail("%s: %v", src, err)
	}
}

// SyncLogs copies what is new in the session logs logs, and in the folder
// next to each one with its name (a Claude Code session's subagents and
// tool-results), without walking the rest. For destroy and gc: the watch's
// next Sync copies everything else. It waits for another sync as Sync does.
func SyncLogs(ctx context.Context, logs []string) (Stats, error) {
	var st Stats
	unlock, err := lock(ctx, filepath.Join(Dir(), ".lock"))
	if err != nil {
		return st, err
	}
	defer unlock()
	one := func(p string) {
		dst, ok := Path(p)
		if !ok {
			return
		}
		if info, err := os.Lstat(p); err == nil && info.Mode().IsRegular() {
			st.copy(p, dst, info)
		}
	}
	for _, log := range logs {
		if err := ctx.Err(); err != nil {
			return st, err
		}
		one(log)
		dir, ok := strings.CutSuffix(log, ".jsonl")
		if !ok {
			continue
		}
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				one(p)
			}
			return nil
		})
	}
	return st, nil
}

// syncFile brings the copy dst of src up to date. It returns the bytes it
// copied, and whether it kept an old copy because src was rewritten.
func syncFile(src, dst string, si fs.FileInfo) (int64, bool, error) {
	di, err := os.Stat(dst)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return 0, false, err
		}
		n, err := appendFrom(src, dst, 0, si)
		return n, false, err
	case err != nil:
		return 0, false, err
	case di.Size() == si.Size() && di.ModTime().Equal(si.ModTime()):
		return 0, false, nil
	}
	same := false
	if di.Size() <= si.Size() {
		if same, err = samePrefix(src, dst, di.Size()); err != nil {
			return 0, false, err
		}
	}
	from, kept := di.Size(), false
	if !same {
		if _, err := keepOld(dst, func(old, new string) error { return os.Rename(old, new) }, fileExists); err != nil {
			return 0, false, err
		}
		from, kept = 0, true
	}
	n, err := appendFrom(src, dst, from, si)
	return n, kept, err
}

// appendFrom appends src from byte from to the size it had in si to dst,
// and gives dst src's time when all of it is there. A copy cut short stays:
// it is the start of src, and the next sync goes on from there.
func appendFrom(src, dst string, from int64, si fs.FileInfo) (int64, error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	if _, err := in.Seek(from, io.SeekStart); err != nil {
		return 0, err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, err
	}
	n, err := io.CopyN(out, in, si.Size()-from)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		if errors.Is(err, io.EOF) {
			err = errors.New("it got shorter while it was copied")
		}
		return n, err
	}
	return n, os.Chtimes(dst, si.ModTime(), si.ModTime())
}

// samePrefix tells whether the first n bytes of src start and end as dst
// does (dst is n bytes): then src grew, else it was rewritten.
func samePrefix(src, dst string, n int64) (bool, error) {
	a, err := os.Open(src)
	if err != nil {
		return false, err
	}
	defer a.Close()
	b, err := os.Open(dst)
	if err != nil {
		return false, err
	}
	defer b.Close()
	return sameAt(a, b, n)
}

// sameAt compares the first and last checkLen of n bytes of a and b.
func sameAt(a, b io.ReaderAt, n int64) (bool, error) {
	l := min(n, checkLen)
	for _, off := range []int64{0, n - l} {
		x, y := make([]byte, l), make([]byte, l)
		if _, err := a.ReadAt(x, off); err != nil {
			if errors.Is(err, io.EOF) {
				return false, nil // a is shorter
			}
			return false, err
		}
		if _, err := b.ReadAt(y, off); err != nil {
			return false, err
		}
		if !bytes.Equal(x, y) {
			return false, nil
		}
	}
	return true, nil
}

// keepOld renames the copy p to <name>.old-<time>.<ext> next to it, and
// returns the new name.
func keepOld(p string, rename func(old, new string) error, exists func(string) bool) (string, error) {
	ext := path.Ext(p)
	if strings.HasSuffix(p, ".jsonl") {
		ext = ".jsonl"
	}
	base := strings.TrimSuffix(p, ext) + ".old-" + time.Now().UTC().Format("20060102-150405")
	for i := 1; i <= 100; i++ {
		name := base + ext
		if i > 1 {
			name = fmt.Sprintf("%s-%d%s", base, i, ext)
		}
		if !exists(name) {
			return name, rename(p, name)
		}
	}
	return "", fmt.Errorf("%s: too many old copies", p)
}

func fileExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// File is one copy in Dir, as a hub sees it.
type File struct {
	Path string `json:"path"` // in Dir, with slashes: claude/projects/...
	Size int64  `json:"size"`
}

// List is every copy of this machine's own session logs (not what came
// from other machines), sorted by path.
func List() ([]File, error) {
	root := Dir()
	files := []File{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == root && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipAll
			}
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if p == root {
			return nil
		}
		// Top level: the lock, and what came from other machines.
		if top := !strings.Contains(rel, "/"); top && (strings.HasPrefix(rel, ".") || rel == MachinesDir) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		files = append(files, File{Path: rel, Size: info.Size()})
		return nil
	})
	slices.SortFunc(files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	return files, err
}

// validRel tells whether rel (with slashes) can be a copy of this machine
// or a member's: in the folder, not the lock, not in machines/.
func validRel(rel string) bool {
	if rel == "" || strings.Contains(rel, "\\") || strings.ContainsRune(rel, 0) || !filepath.IsLocal(filepath.FromSlash(rel)) || path.Clean(rel) != rel {
		return false
	}
	first, _, _ := strings.Cut(rel, "/")
	return first != MachinesDir && !strings.HasPrefix(first, ".")
}

// Summary is what a folder of copies holds, per harness folder.
type Summary struct {
	Name  string `json:"name"` // claude, codex, pi, antigravity, or the folder name
	Files int    `json:"files"`
	Bytes int64  `json:"bytes"`
}

// Summarize adds up the files in dir by their first folder.
func Summarize(dir string) []Summary {
	by := map[string]*Summary{}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(dir, p)
		first, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
		if p == dir {
			return nil
		}
		if top := first == filepath.ToSlash(rel); top && (strings.HasPrefix(first, ".") || first == MachinesDir) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		s := by[first]
		if s == nil {
			s = &Summary{Name: first}
			by[first] = s
		}
		s.Files++
		s.Bytes += info.Size()
		return nil
	})
	var out []Summary
	for _, s := range by {
		out = append(out, *s)
	}
	slices.SortFunc(out, func(a, b Summary) int { return strings.Compare(a.Name, b.Name) })
	return out
}
