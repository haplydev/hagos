package transcripts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// A hub keeps the transcripts of its machines too: it asks each machine
// it reaches for the list of its copies, and fetches what it does not
// have yet, into machines/<name>/. On the machine's node API:
//
//	GET /v1/transcripts/list                      {"files": [{"path", "size"}]}, after a sync
//	GET /v1/transcripts/file?path=&from=[&limit=] the bytes of a copy from from, at most limit (or chunkMax)
//
// A tunneled machine buffers each answer whole, so a file comes in pieces.

// chunkMax is the most one GET /v1/transcripts/file gives (a var for tests).
var chunkMax = 8 << 20

const (
	// listMax is the most a list may be.
	listMax = 64 << 20
	// serveSync is how long a list waits for its sync (another one may
	// run): after that it lists what is there.
	serveSync = 2 * time.Minute
)

// ErrNotServed: the machine runs a Hagos that does not serve transcripts.
var ErrNotServed = errors.New("its Hagos does not serve transcripts (hagos machine sync updates it)")

// Handler serves this machine's copies to its hubs, under /list and
// /file. Mount it with the /v1/transcripts prefix stripped.
func Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /list", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), serveSync)
		_, _ = Sync(ctx) // what failed stays as it was; the list says what is there
		cancel()
		files, err := List()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"files": files})
	})
	m.HandleFunc("GET /file", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		rel := q.Get("path")
		from, err := strconv.ParseInt(q.Get("from"), 10, 64)
		if err != nil || from < 0 || !validRel(rel) {
			http.Error(w, "want path= (a path from /list) and from= (a byte offset)", http.StatusBadRequest)
			return
		}
		limit := int64(chunkMax)
		if q.Has("limit") {
			n, err := strconv.ParseInt(q.Get("limit"), 10, 64)
			if err != nil || n <= 0 {
				http.Error(w, "limit= must be a positive byte count", http.StatusBadRequest)
				return
			}
			limit = min(n, limit)
		}
		data, err := readChunk(rel, from, limit)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			http.Error(w, "no such transcript", http.StatusNotFound)
			return
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(data)
	})
	return m
}

// readChunk is at most limit bytes of the copy rel from from, capped at
// chunkMax.
func readChunk(rel string, from, limit int64) ([]byte, error) {
	root, err := os.OpenRoot(Dir())
	if err != nil {
		return nil, err
	}
	defer root.Close()

	f, err := root.Open(filepath.FromSlash(rel))
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, fs.ErrNotExist
	}
	if from >= info.Size() {
		return nil, nil
	}
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return nil, err
	}

	want := min(limit, int64(chunkMax), info.Size()-from)
	buf := make([]byte, want)
	n, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	return buf[:n], nil
}

// Getter GETs path (/v1/transcripts/...) from a machine's node API. The
// caller closes the body.
type Getter func(ctx context.Context, path string) (*http.Response, error)

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// folderName is machine name as one folder name: what is not a letter,
// digit, dot, dash or underscore becomes a dash, and it does not start
// with a dot (the locks do).
func folderName(name string) string {
	s := strings.TrimLeft(unsafeName.ReplaceAllString(name, "-"), ".")
	if s == "" {
		return "-"
	}
	return s
}

// MachineDir is where the copies from machine name are.
func MachineDir(name string) string { return filepath.Join(Dir(), MachinesDir, folderName(name)) }

// Pull fetches what is new in machine name's copies into MachineDir(name).
// One pull per machine runs at a time; another waits until ctx is done.
// ErrNotServed when the machine's Hagos does not serve them.
func Pull(ctx context.Context, name string, get Getter) (Stats, error) {
	var st Stats
	unlock, err := lock(ctx, filepath.Join(Dir(), MachinesDir, "."+folderName(name)+".lock"))
	if err != nil {
		return st, err
	}
	defer unlock()

	resp, err := get(ctx, "/v1/transcripts/list")
	if err != nil {
		return st, err
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return st, ErrNotServed
	}
	if resp.StatusCode != http.StatusOK {
		return st, fmt.Errorf("transcripts list: %s", answerError(resp))
	}
	var list struct {
		Files []File `json:"files"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, listMax)).Decode(&list)
	resp.Body.Close()
	if err != nil {
		return st, fmt.Errorf("transcripts list: unexpected answer: %w", err)
	}

	dir := MachineDir(name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return st, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return st, err
	}
	defer root.Close()
	for _, f := range list.Files {
		if err := ctx.Err(); err != nil {
			return st, err
		}
		if !validRel(f.Path) || f.Size < 0 {
			st.fail("%q: not a transcript path", f.Path)
			continue
		}
		n, kept, err := pullFile(ctx, root, f, get)
		if n > 0 || kept {
			st.Files++
		}
		st.Bytes += n
		if kept {
			st.Kept++
		}
		if err != nil {
			st.fail("%s: %v", f.Path, err)
		}
	}
	return st, nil
}

// pullFile brings the copy of f in root up to f.Size. As in a sync, a copy
// that is not the start of the machine's one is kept as an old copy.
func pullFile(ctx context.Context, root *os.Root, f File, get Getter) (int64, bool, error) {
	p := filepath.FromSlash(f.Path)
	have := int64(0)
	kept := false
	info, err := root.Lstat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := root.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return 0, false, err
		}
	case err != nil:
		return 0, false, err
	case !info.Mode().IsRegular():
		return 0, false, errors.New("not a file here")
	case info.Size() == f.Size:
		return 0, false, nil
	default:
		have = info.Size()
	}

	if have > 0 {
		same := false
		if have < f.Size {
			if same, err = sameStart(ctx, get, root, p, f.Path, have); err != nil {
				return 0, false, err
			}
		}
		if !same {
			if _, err := keepOld(p, root.Rename, func(n string) bool { _, err := root.Lstat(n); return err == nil }); err != nil {
				return 0, false, err
			}
			have, kept = 0, true
		}
	}

	out, err := root.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return 0, kept, err
	}
	defer out.Close()
	var n int64
	write := func(data []byte) error {
		data = data[:min(int64(len(data)), f.Size-have)]
		if _, err := out.Write(data); err != nil {
			return err
		}
		have += int64(len(data))
		n += int64(len(data))
		return nil
	}
	for have < f.Size {
		data, err := fetch(ctx, get, f.Path, have, f.Size-have)
		if err != nil {
			return n, kept, err
		}
		if len(data) == 0 {
			break // shorter than the list said: the rest comes next time
		}
		if err := write(data); err != nil {
			return n, kept, err
		}
	}
	return n, kept, out.Close()
}

// sameStart tells whether the copy p here (have bytes) is the start of the
// machine's copy rel: its first and last checkLen bytes are the machine's.
func sameStart(ctx context.Context, get Getter, root *os.Root, p, rel string, have int64) (bool, error) {
	local, err := root.Open(p)
	if err != nil {
		return false, err
	}
	defer local.Close()

	l := min(have, checkLen)
	offsets := []int64{0}
	if tail := have - l; tail > 0 {
		offsets = append(offsets, tail)
	}

	mine := make([]byte, l)
	for _, off := range offsets {
		if _, err := local.ReadAt(mine, off); err != nil {
			return false, err
		}
		theirs, err := fetchRange(ctx, get, rel, off, l)
		if err != nil {
			return false, err
		}
		if !bytes.Equal(mine, theirs) {
			return false, nil
		}
	}
	return true, nil
}

// fetchRange is n bytes of the machine's copy rel from off, fewer when it
// is shorter.
func fetchRange(ctx context.Context, get Getter, rel string, off, n int64) ([]byte, error) {
	var out []byte
	for int64(len(out)) < n {
		got := int64(len(out))
		data, err := fetch(ctx, get, rel, off+got, n-got)
		if err != nil {
			return nil, err
		}
		if len(data) == 0 {
			break
		}
		out = append(out, data...)
	}
	return out[:min(int64(len(out)), n)], nil
}

// fetch is one piece of the machine's copy rel, from from, up to limit
// bytes (0: the server's chunkMax). An older node ignores limit and sends
// up to chunkMax; callers slice to what they need.
func fetch(ctx context.Context, get Getter, rel string, from, limit int64) ([]byte, error) {
	req := "/v1/transcripts/file?path=" + url.QueryEscape(rel) + "&from=" + strconv.FormatInt(from, 10)
	if limit > 0 {
		req += "&limit=" + strconv.FormatInt(limit, 10)
	}
	resp, err := get(ctx, req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(answerError(resp))
	}
	return io.ReadAll(io.LimitReader(resp.Body, int64(chunkMax)+1))
}

func answerError(resp *http.Response) string {
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if msg := string(bytes.TrimSpace(data)); msg != "" {
		return msg
	}
	return resp.Status
}
