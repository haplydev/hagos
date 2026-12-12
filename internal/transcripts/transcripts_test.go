package transcripts

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// setup points HOME and the state folder at temporary ones, and returns
// HOME.
func setup(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	return home
}

func write(t *testing.T, p, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func appendTo(t *testing.T, p, data string) {
	t.Helper()
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(data); err != nil {
		t.Fatal(err)
	}
	f.Close()
}

func read(t *testing.T, p string) string {
	t.Helper()
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func sync1(t *testing.T) Stats {
	t.Helper()
	st, err := Sync(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Errs != nil {
		t.Fatalf("errors: %v", st.Errs)
	}
	return st
}

// oldCopies are the old copies next to p.
func oldCopies(t *testing.T, p string) []string {
	t.Helper()
	m, _ := filepath.Glob(strings.TrimSuffix(p, ".jsonl") + ".old-*")
	return m
}

func TestSyncCopiesEveryHarness(t *testing.T) {
	home := setup(t)
	brain := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "c1", ".system_generated", "logs")
	src := map[string]string{
		".claude/projects/-w/s1.jsonl":                                                  "claude/projects/-w/s1.jsonl",
		".claude/projects/-w/s1/subagents/a.jsonl":                                      "claude/projects/-w/s1/subagents/a.jsonl",
		".claude/projects/-w/s1/tool-results/x.txt":                                     "claude/projects/-w/s1/tool-results/x.txt",
		".codex/sessions/2026/12/12/rollout-1.jsonl":                                    "codex/sessions/2026/12/12/rollout-1.jsonl",
		".codex/archived_sessions/rollout-0.jsonl":                                      "codex/archived_sessions/rollout-0.jsonl",
		".pi/agent/sessions/--w--/1_a.jsonl":                                            "pi/sessions/--w--/1_a.jsonl",
		".gemini/antigravity-cli/brain/c1/.system_generated/logs/transcript.jsonl":      "antigravity/brain/c1/.system_generated/logs/transcript.jsonl",
		".gemini/antigravity-cli/brain/c1/.system_generated/logs/transcript_full.jsonl": "antigravity/brain/c1/.system_generated/logs/transcript_full.jsonl",
	}
	for s := range src {
		write(t, filepath.Join(home, s), "line of "+s+"\n")
	}
	// Not session logs: memory, settings, Antigravity's chunks, a link.
	write(t, filepath.Join(home, ".claude/projects/-w/memory/MEMORY.md"), "x")
	write(t, filepath.Join(home, ".claude/settings.json"), "{}")
	write(t, filepath.Join(brain, "chunks", "transcript", "00000000.jsonl"), "dup\n")
	secret := filepath.Join(home, "secret.jsonl")
	write(t, secret, "secret\n")
	if err := os.Symlink(secret, filepath.Join(home, ".claude/projects/-w/link.jsonl")); err != nil {
		t.Fatal(err)
	}

	st := sync1(t)
	if st.Files != len(src) {
		t.Errorf("copied %d files, want %d", st.Files, len(src))
	}
	for s, d := range src {
		if got := read(t, filepath.Join(Dir(), d)); got != "line of "+s+"\n" {
			t.Errorf("%s: %q", d, got)
		}
		p, ok := Path(filepath.Join(home, s))
		if !ok || p != filepath.Join(Dir(), d) {
			t.Errorf("Path(%s) = %q, %v", s, p, ok)
		}
	}
	files, err := List()
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != len(src) {
		t.Errorf("List has %d files, want only the logs: %v", len(files), files)
	}
	if _, ok := Path(filepath.Join(home, ".claude/projects/-w/memory/MEMORY.md")); ok {
		t.Error("memory is not a session log")
	}
	if _, ok := Path(filepath.Join(home, "elsewhere/x.jsonl")); ok {
		t.Error("a file outside the harness folders is not a session log")
	}

	// The second sync has nothing to do.
	if st := sync1(t); st.Files != 0 || st.Bytes != 0 {
		t.Errorf("second sync copied %+v", st)
	}
}

func TestSyncAppendsKeepsAndOutlives(t *testing.T) {
	home := setup(t)
	src := filepath.Join(home, ".claude/projects/-w/s.jsonl")
	dst := filepath.Join(Dir(), "claude/projects/-w/s.jsonl")
	write(t, src, "one\n")
	sync1(t)

	// It grew: only the new line is copied.
	appendTo(t, src, "two\n")
	if st := sync1(t); st.Bytes != 4 || st.Kept != 0 {
		t.Errorf("growth: %+v, want 4 bytes appended", st)
	}
	if got := read(t, dst); got != "one\ntwo\n" {
		t.Errorf("after growth: %q", got)
	}

	// Rewritten, longer and with another start: the old copy stays.
	write(t, src, "ONE\ntwo\nthree\n")
	if st := sync1(t); st.Kept != 1 {
		t.Errorf("rewrite: %+v, want an old copy kept", st)
	}
	if got := read(t, dst); got != "ONE\ntwo\nthree\n" {
		t.Errorf("after rewrite: %q", got)
	}
	old := oldCopies(t, dst)
	if len(old) != 1 || read(t, old[0]) != "one\ntwo\n" || !strings.HasSuffix(old[0], ".jsonl") {
		t.Fatalf("old copies: %v", old)
	}

	// Shorter: the old copy stays too, next to the first one.
	write(t, src, "x\n")
	if st := sync1(t); st.Kept != 1 {
		t.Errorf("shorter: %+v", st)
	}
	if got := read(t, dst); got != "x\n" {
		t.Errorf("after shorter: %q", got)
	}
	if old := oldCopies(t, dst); len(old) != 2 {
		t.Errorf("old copies: %v", old)
	}

	// Same size, same bytes, new time: nothing kept, nothing copied.
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(src, later, later); err != nil {
		t.Fatal(err)
	}
	if st := sync1(t); st.Kept != 0 || st.Bytes != 0 {
		t.Errorf("touched: %+v", st)
	}

	// The harness deletes it: the copy stays.
	if err := os.Remove(src); err != nil {
		t.Fatal(err)
	}
	sync1(t)
	if got := read(t, dst); got != "x\n" {
		t.Errorf("after the harness deleted it: %q", got)
	}
}

// A copy cut short (a crash, or ctx) goes on where it stopped.
func TestSyncFinishesCopyCutShort(t *testing.T) {
	home := setup(t)
	src := filepath.Join(home, ".pi/agent/sessions/--w--/s.jsonl")
	dst := filepath.Join(Dir(), "pi/sessions/--w--/s.jsonl")
	write(t, src, strings.Repeat("a line\n", 2000))
	write(t, dst, strings.Repeat("a line\n", 700)[:4000]) // in the middle of a line
	if st := sync1(t); st.Kept != 0 {
		t.Errorf("a copy cut short is the start of the log: %+v", st)
	}
	if read(t, dst) != read(t, src) {
		t.Error("the copy is not the log")
	}
}

func TestSyncWaitsForAnother(t *testing.T) {
	home := setup(t)
	write(t, filepath.Join(home, ".claude/projects/-w/s.jsonl"), "x\n")
	unlock, err := lock(context.Background(), filepath.Join(Dir(), ".lock"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	_, err = Sync(ctx)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Sync while another runs: %v, want it to wait until ctx ends", err)
	}
	unlock()

	// Two at once: both finish, the log is copied once.
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			if _, err := Sync(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if got := read(t, filepath.Join(Dir(), "claude/projects/-w/s.jsonl")); got != "x\n" {
		t.Errorf("copy: %q", got)
	}
}

func TestSyncNoHarness(t *testing.T) {
	setup(t)
	if st := sync1(t); st.Files != 0 {
		t.Errorf("%+v", st)
	}
	files, err := List()
	if err != nil || len(files) != 0 {
		t.Errorf("List = %v, %v; want none", files, err)
	}
}

// serve is a machine's node API with only the transcripts, as a Getter.
func serve(t *testing.T) (Getter, *[]string) {
	t.Helper()
	srv := httptest.NewServer(http.StripPrefix("/v1/transcripts", Handler()))
	t.Cleanup(srv.Close)
	var mu sync.Mutex
	var asked []string
	return func(ctx context.Context, path string) (*http.Response, error) {
		mu.Lock()
		asked = append(asked, path)
		mu.Unlock()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
		return http.DefaultClient.Do(req)
	}, &asked
}

func pull1(t *testing.T, get Getter) Stats {
	t.Helper()
	st, err := Pull(context.Background(), "vm-1", get)
	if err != nil {
		t.Fatal(err)
	}
	if st.Errs != nil {
		t.Fatalf("errors: %v", st.Errs)
	}
	return st
}

func TestPull(t *testing.T) {
	home := setup(t)
	old := chunkMax
	chunkMax = 10 // so a file comes in pieces
	t.Cleanup(func() { chunkMax = old })
	get, asked := serve(t)

	src := filepath.Join(home, ".codex/sessions/2026/12/12/r.jsonl")
	write(t, src, "first line\nsecond line\n")
	got := filepath.Join(MachineDir("vm-1"), "codex/sessions/2026/12/12/r.jsonl")
	if st := pull1(t, get); st.Files != 1 || st.Bytes != 23 {
		t.Errorf("first pull: %+v", st)
	}
	if read(t, got) != "first line\nsecond line\n" {
		t.Errorf("pulled: %q", read(t, got))
	}

	// Nothing new: only the list is asked.
	*asked = nil
	if st := pull1(t, get); st.Files != 0 {
		t.Errorf("second pull: %+v", st)
	}
	if len(*asked) != 1 {
		t.Errorf("asked %v, want only the list", *asked)
	}

	// It grew: the rest is appended.
	appendTo(t, src, "third line\n")
	if st := pull1(t, get); st.Bytes != 11 || st.Kept != 0 {
		t.Errorf("growth: %+v", st)
	}
	if read(t, got) != "first line\nsecond line\nthird line\n" {
		t.Errorf("after growth: %q", read(t, got))
	}

	// The copy here is not the machine's start: kept, and fetched anew.
	write(t, got, "something else\n")
	if st := pull1(t, get); st.Kept != 1 {
		t.Errorf("other copy here: %+v", st)
	}
	if read(t, got) != "first line\nsecond line\nthird line\n" {
		t.Errorf("after refetch: %q", read(t, got))
	}
	if old := oldCopies(t, got); len(old) != 1 || read(t, old[0]) != "something else\n" {
		t.Errorf("old copies here: %v", old)
	}

	// What came from machines is not served on: a hub's list is its own.
	files, _ := List()
	for _, f := range files {
		if strings.HasPrefix(f.Path, MachinesDir+"/") {
			t.Errorf("List has %s", f.Path)
		}
	}
}

func TestPullOlderMachine(t *testing.T) {
	setup(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	_, err := Pull(context.Background(), "vm-1", func(ctx context.Context, path string) (*http.Response, error) {
		return http.Get(srv.URL + path)
	})
	if !errors.Is(err, ErrNotServed) {
		t.Errorf("err = %v, want ErrNotServed", err)
	}
}

// A machine's list is text from another machine: its paths cannot write
// outside the machine's folder.
func TestPullRefusesPaths(t *testing.T) {
	setup(t)
	bad := []string{"../x.jsonl", "/etc/passwd", "machines/vm-2/x.jsonl", "a/../../x", ".lock", ".x/y", "", "a\\b", "a//b"}
	list := `{"files":[`
	for i, p := range bad {
		if i > 0 {
			list += ","
		}
		list += `{"path":"` + strings.ReplaceAll(p, `\`, `\\`) + `","size":3}`
	}
	list += `]}`
	var fetched []string
	st, err := Pull(context.Background(), "vm-1", func(ctx context.Context, path string) (*http.Response, error) {
		rec := httptest.NewRecorder()
		if path == "/v1/transcripts/list" {
			rec.WriteString(list)
		} else {
			fetched = append(fetched, path)
			rec.WriteString("bad")
		}
		return rec.Result(), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(fetched) != 0 || len(st.Errs) != min(len(bad), maxErrs) {
		t.Errorf("fetched %v, errors %v", fetched, st.Errs)
	}
	if _, err := os.Stat(filepath.Join(Dir(), "x.jsonl")); err == nil {
		t.Error("wrote outside the machine's folder")
	}
	for name, want := range map[string]string{"vm-1": "vm-1", "../x": "-x", "a/b": "a-b", "": "-", ".hidden": "hidden", "my mac": "my-mac", "..": "-"} {
		if got := MachineDir(name); got != filepath.Join(Dir(), MachinesDir, want) {
			t.Errorf("MachineDir(%q) = %s, want machines/%s", name, got, want)
		}
	}
}

func TestHandlerRefusesPaths(t *testing.T) {
	home := setup(t)
	write(t, filepath.Join(home, ".claude/projects/-w/s.jsonl"), "x\n")
	write(t, filepath.Join(MachineDir("vm-2"), "claude/projects/-w/s.jsonl"), "theirs\n")
	sync1(t)
	h := http.StripPrefix("/v1/transcripts", Handler())
	for path, want := range map[string]int{
		"/v1/transcripts/file?path=claude/projects/-w/s.jsonl&from=0":               200,
		"/v1/transcripts/file?path=claude/projects/-w/s.jsonl&from=-1":              400,
		"/v1/transcripts/file?path=claude/projects/-w/s.jsonl":                      400,
		"/v1/transcripts/file?path=../hagos/phone-key&from=0":                       400,
		"/v1/transcripts/file?path=machines/vm-2/claude/projects/-w/s.jsonl&from=0": 400,
		"/v1/transcripts/file?path=.lock&from=0":                                    400,
		"/v1/transcripts/file?path=claude/projects&from=0":                          404,
		"/v1/transcripts/file?path=claude/nope.jsonl&from=0":                        404,
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", path, rec.Code, want)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/transcripts/list", nil))
	if !strings.Contains(rec.Body.String(), `"claude/projects/-w/s.jsonl"`) || strings.Contains(rec.Body.String(), "vm-2") {
		t.Errorf("list: %s", rec.Body.String())
	}
}

func TestSummarize(t *testing.T) {
	setup(t)
	write(t, filepath.Join(Dir(), "claude/projects/a.jsonl"), "12345")
	write(t, filepath.Join(Dir(), "claude/projects/b/c.jsonl"), "1")
	write(t, filepath.Join(Dir(), "codex/sessions/r.jsonl"), "12")
	write(t, filepath.Join(Dir(), ".lock"), "")
	write(t, filepath.Join(MachineDir("vm-1"), "pi/sessions/x.jsonl"), "1")
	got := Summarize(Dir())
	want := []Summary{{"claude", 2, 6}, {"codex", 1, 2}}
	if !slices.Equal(got, want) {
		t.Errorf("Summarize = %+v, want %+v", got, want)
	}
	if got := Summarize(MachineDir("vm-1")); !slices.Equal(got, []Summary{{"pi", 1, 1}}) {
		t.Errorf("machine: %+v", got)
	}
}

// SyncLogs copies only the logs it is given, with their session folder
// (subagents, tool-results), and not the rest of the machine.
func TestSyncLogs(t *testing.T) {
	home := setup(t)
	session := filepath.Join(home, ".claude/projects/-w/s.jsonl")
	write(t, session, "s\n")
	write(t, filepath.Join(home, ".claude/projects/-w/s/subagents/a.jsonl"), "a\n")
	write(t, filepath.Join(home, ".claude/projects/-w/s/tool-results/t.txt"), "t\n")
	write(t, filepath.Join(home, ".claude/projects/-w/s/notes.md"), "not a log\n")
	write(t, filepath.Join(home, ".claude/projects/-other/o.jsonl"), "o\n")
	outside := filepath.Join(home, "x.jsonl")
	write(t, outside, "x\n")
	st, err := SyncLogs(context.Background(), []string{session, outside, filepath.Join(home, ".claude/projects/-w/gone.jsonl")})
	if err != nil || st.Errs != nil {
		t.Fatal(err, st.Errs)
	}
	files, _ := List()
	var got []string
	for _, f := range files {
		got = append(got, f.Path)
	}
	want := []string{"claude/projects/-w/s.jsonl", "claude/projects/-w/s/subagents/a.jsonl", "claude/projects/-w/s/tool-results/t.txt"}
	if !slices.Equal(got, want) {
		t.Errorf("copied %v, want %v", got, want)
	}
}
