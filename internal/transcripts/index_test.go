package transcripts

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// lineReader takes each whole line of a log as a message; "you: " starts
// yours, and a log with "broken" in it cannot be read.
func lineReader(l Log, from int64, add func(Message)) (int64, string, error) {
	data, err := os.ReadFile(l.File)
	if err != nil {
		return from, "", err
	}
	if strings.Contains(string(data), "broken") {
		add(Message{Text: "half read"})
		return from, "", errors.New("broken log")
	}

	end := from
	for line := range strings.Lines(string(data[from:])) {
		if !strings.HasSuffix(line, "\n") {
			break
		}
		text, you := strings.CutPrefix(strings.TrimSpace(line), "you: ")
		add(Message{Text: text, You: you})
		end += int64(len(line))
	}
	return end, "/w", nil
}

func copyLog(t *testing.T, rel, text string) string {
	t.Helper()
	p := filepath.Join(Dir(), filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func openIndex(t *testing.T) *Index {
	t.Helper()
	ix, err := OpenIndex()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ix.Close() })
	return ix
}

func update(t *testing.T, ix *Index) Stats {
	t.Helper()
	st, err := ix.Update(context.Background(), lineReader, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// texts are the messages that match, as <path>:<text>, sorted.
func texts(t *testing.T, ix *Index, query string) []string {
	t.Helper()
	got := []string{}
	if err := ix.Search(context.Background(), query, func(m Message) { got = append(got, m.Log.Path+":"+m.Text) }); err != nil {
		t.Fatal(err)
	}
	slices.Sort(got)
	return got
}

func TestIndexUpdate(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	a := copyLog(t, "claude/projects/w/a.jsonl", "you: an owl\nowl two\nowl hal")
	copyLog(t, "machines/vm-1/codex/sessions/b.jsonl", "far owl\n")
	copyLog(t, "claude/projects/w/a/tool-results/x.jsonl", "tool owl\n")
	copyLog(t, "claude/projects/w/a/notes.txt", "text owl\n")
	copyLog(t, "machines/.vm-1.lock", "lock owl\n")
	ix := openIndex(t)

	if st := update(t, ix); st.Files != 2 {
		t.Errorf("first update: %+v, want 2 logs", st)
	}
	want := []string{"claude/projects/w/a.jsonl:an owl", "claude/projects/w/a.jsonl:owl two", "machines/vm-1/codex/sessions/b.jsonl:far owl"}
	if got := texts(t, ix, "owl"); !slices.Equal(got, want) {
		t.Errorf("owl = %q, want %q", got, want)
	}
	if err := ix.Search(context.Background(), "far OR an", func(m Message) {
		wantMachine := map[bool]string{true: "", false: "vm-1"}[m.You]
		if m.Log.Machine != wantMachine || m.Log.Dir != "/w" || m.At.IsZero() || (m.Log.Tool == "claude") != m.You {
			t.Errorf("message %+v", m)
		}
	}); err != nil {
		t.Fatal(err)
	}

	// Nothing new: nothing read, nothing twice.
	if st := update(t, ix); st.Files != 0 || st.Bytes != 0 {
		t.Errorf("second update: %+v, want nothing", st)
	}

	// It grew: only the rest is read, with the line that was half there.
	copyLog(t, "claude/projects/w/a.jsonl", "you: an owl\nowl two\nowl half\n")
	if st := update(t, ix); st.Files != 1 || st.Bytes != int64(len("owl half\n")) {
		t.Errorf("after it grew: %+v", st)
	}
	if got := texts(t, ix, "half OR hal"); !slices.Equal(got, []string{"claude/projects/w/a.jsonl:owl half"}) {
		t.Errorf("the half line: %q", got)
	}

	// Written again, and longer: all of the old text is out.
	copyLog(t, "claude/projects/w/a.jsonl", "a fox\n"+strings.Repeat("filler\n", 200))
	update(t, ix)
	if got := texts(t, ix, "owl OR fox"); !slices.Equal(got, []string{"claude/projects/w/a.jsonl:a fox", "machines/vm-1/codex/sessions/b.jsonl:far owl"}) {
		t.Errorf("written again: %q", got)
	}

	// Gone.
	if err := os.Remove(a); err != nil {
		t.Fatal(err)
	}
	update(t, ix)
	if got := texts(t, ix, "fox OR filler"); len(got) != 0 {
		t.Errorf("a log that is gone: %q", got)
	}
}

// A log that cannot be read leaves nothing half in, does not stop the
// others, and is read once it can be.
func TestIndexUnreadableLog(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	copyLog(t, "pi/sessions/a.jsonl", "broken\n")
	copyLog(t, "pi/sessions/b.jsonl", "good owl\n")
	ix := openIndex(t)

	for range 2 {
		if st := update(t, ix); st.Err() == nil || !strings.Contains(st.Err().Error(), "pi/sessions/a.jsonl: broken log") {
			t.Errorf("errors: %v", st.Err())
		}
	}
	if got := texts(t, ix, "half OR owl"); !slices.Equal(got, []string{"pi/sessions/b.jsonl:good owl"}) {
		t.Errorf("found %q", got)
	}

	copyLog(t, "pi/sessions/a.jsonl", "mended owl\n")
	if st := update(t, ix); st.Err() != nil {
		t.Error(st.Err())
	}
	if got := texts(t, ix, "mended"); len(got) != 1 {
		t.Errorf("after it was mended: %q", got)
	}
}

// Two at once (the watch and a search) read each log once.
func TestIndexTwoUpdates(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	for _, name := range []string{"a", "b", "c", "d"} {
		copyLog(t, "pi/sessions/"+name+".jsonl", strings.Repeat("owl "+name+"\n", 50))
	}

	var wg sync.WaitGroup
	for range 4 {
		ix := openIndex(t)
		wg.Go(func() {
			if _, err := ix.Update(context.Background(), lineReader, func(string) {}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()

	if got := texts(t, openIndex(t), "owl"); len(got) != 200 {
		t.Errorf("%d messages, want 200", len(got))
	}
}

// It says why it waits, and stops when ctx is done.
func TestIndexWaits(t *testing.T) {
	oldNotice := indexWaitNotice
	indexWaitNotice = 20 * time.Millisecond
	t.Cleanup(func() { indexWaitNotice = oldNotice })

	t.Setenv("XDG_STATE_HOME", t.TempDir())
	unlock, err := lock(context.Background(), filepath.Join(Dir(), ".index.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	ix := openIndex(t) // before the clock starts: it can be slow on a busy machine
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	said := ""
	if _, err := ix.Update(ctx, lineReader, func(s string) { said += s }); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the timeout", err)
	}
	if !strings.Contains(said, "Waiting") {
		t.Errorf("it said %q", said)
	}
}

// Only you can read what is in it, and a file that is no database says what
// to do.
func TestIndexFile(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	copyLog(t, "pi/sessions/a.jsonl", "owl\n")
	update(t, openIndex(t))

	files, _ := filepath.Glob(IndexPath() + "*")
	for _, f := range files {
		if info, err := os.Stat(f); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v, want mode 600", f, info.Mode(), err)
		}
	}
	if len(files) == 0 {
		t.Error("no index file")
	}

	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := os.MkdirAll(filepath.Dir(IndexPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(IndexPath(), []byte(strings.Repeat("not a database ", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenIndex(); err == nil || !strings.Contains(err.Error(), "delete ") {
		t.Errorf("a broken file: %v", err)
	}
}
