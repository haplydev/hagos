package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/loop"
	"github.com/haplydev/hagos/internal/store"
	"github.com/haplydev/hagos/internal/usage"
)

func TestEventLog(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	// No plugin asks: the log still gets them, but not a notification.
	emitEvent(pluginEvent{Type: "started", Worktree: "a"})
	emitEvent(pluginEvent{Type: "notify", Title: "a is done"})
	emitEvent(pluginEvent{Type: "done", Worktree: "a", CostUSD: 1.25})
	all, err := readEventLog(0)
	if err != nil || eventTypes(all) != "started:a done:a" {
		t.Fatalf("log = %q, %v", eventTypes(all), err)
	}
	// An event's id is the cursor: only what came after it.
	after, err := parseSince(all[0].ID, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if rest, _ := readEventLog(after); eventTypes(rest) != "done:a" || rest[0].CostUSD != 1.25 {
		t.Errorf("after the first = %+v", rest)
	}
	if after, _ := parseSince(all[1].ID, time.Now()); after != eventNanos(all[1].ID) {
		t.Errorf("cursor = %d", after)
	}

	// Old events are kept: nothing prunes them.
	emitEvent(pluginEvent{ID: fmt.Sprintf("%d-01", time.Now().Add(-400*24*time.Hour).UnixNano()), Type: "started", Worktree: "old"})
	emitEvent(pluginEvent{Type: "done", Worktree: "b"})
	if evs, _ := readEventLog(0); eventTypes(evs) != "started:old started:a done:a done:b" {
		t.Errorf("with an event from a year ago = %q", eventTypes(evs))
	}
	all, _ = readEventLog(0)
	// The same id twice is one event.
	emitEvent(all[1])
	if evs, _ := readEventLog(0); len(evs) != 4 {
		t.Errorf("the same id twice: %d events", len(evs))
	}
}

// Without --since, hagos events gives the last 30 days, not the whole log.
func TestEventsDefaultWindow(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	emitEvent(pluginEvent{ID: fmt.Sprintf("%d-01", time.Now().Add(-400*24*time.Hour).UnixNano()), Type: "started", Worktree: "old"})
	emitEvent(pluginEvent{Type: "started", Worktree: "new"})
	run := func(since string) eventsOutput {
		t.Helper()
		var out eventsOutput
		data := captureStdout(t, func() {
			a := &app{o: options{output: "json", since: since}}
			if err := a.eventsCmd(nil); err != nil {
				t.Error(err)
			}
		})
		if err := json.Unmarshal([]byte(data), &out); err != nil {
			t.Fatalf("%v: %s", err, data)
		}
		return out
	}
	if out := run(""); eventTypes(out.Events) != "started:new" || out.Cursor != out.Events[0].ID {
		t.Errorf("no --since = %q, cursor %s", eventTypes(out.Events), out.Cursor)
	}
	if out := run("500d"); eventTypes(out.Events) != "started:old started:new" {
		t.Errorf("--since 500d = %q", eventTypes(out.Events))
	}
}

func TestImportEventLog(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	os.MkdirAll(config.StateDir(), 0o700)
	id := func(at time.Time, s string) string { return fmt.Sprintf("%d-%s", at.UnixNano(), s) }
	now := time.Now()
	long := strings.Repeat("x", 5*1024*1024) // longer than a line could be in the old reader
	lines := []string{
		fmt.Sprintf(`{"id":%q,"type":"started","worktree":"old"}`, id(now.Add(-31*24*time.Hour), "01")),
		fmt.Sprintf(`{"id":%q,"type":"started","worktree":"a"}`, id(now.Add(-2*time.Hour), "02")),
		`{"id":"12`, // cut short by a crash
		fmt.Sprintf(`{"id":%q,"type":"failed","worktree":"b","error":%q}`, id(now.Add(-time.Hour), "03"), long),
		fmt.Sprintf(`{"id":%q,"type":"started","worktree":"a"}`, id(now.Add(-2*time.Hour), "02")), // twice
		fmt.Sprintf(`{"id":%q,"type":"done","worktree":"a","future_field":1}`, id(now.Add(-time.Minute), "04")),
	}
	os.WriteFile(eventLogFile(), []byte(strings.Join(lines, "\n")), 0o600) // no newline at the end

	evs, err := readEventLog(0)
	if err != nil || eventTypes(evs) != "started:old started:a failed:b done:a" || len(evs[2].Error) != len(long) {
		t.Fatalf("imported = %q, %v", eventTypes(evs), err)
	}
	if _, err := os.Stat(eventLogFile()); !os.IsNotExist(err) {
		t.Errorf("events.jsonl is still there: %v", err)
	}
	if _, err := os.Stat(eventLogFile() + ".imported"); err != nil {
		t.Errorf("events.jsonl.imported: %v", err)
	}
	// A field this Hagos does not know is kept, for a newer one.
	db, _ := store.Default()
	var raw string
	db.QueryRow(`SELECT event FROM events WHERE id = ?`, evs[3].ID).Scan(&raw)
	if !strings.Contains(raw, "future_field") {
		t.Errorf("stored = %s", raw)
	}

	// Only once: a file an older Hagos writes later is not read.
	eventLogImported.Clear()
	os.WriteFile(eventLogFile(), fmt.Appendf(nil, `{"id":%q,"type":"started","worktree":"c"}`+"\n", id(now, "05")), 0o600)
	if evs, _ := readEventLog(0); len(evs) != 4 {
		t.Errorf("imported twice: %q", eventTypes(evs))
	}
}

func TestImportEventLogFails(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	// A file that cannot be read: hagos events says so, the import is
	// tried again, and new events are still written down.
	os.MkdirAll(eventLogFile(), 0o700)
	if _, err := readEventLog(0); err == nil || !strings.Contains(err.Error(), "could not take in the old event log") {
		t.Fatalf("err = %v", err)
	}
	emitEvent(pluginEvent{Type: "started", Worktree: "new"})
	db, _ := store.Default()
	if _, done, _ := store.Meta(db, "events.imported"); done {
		t.Error("the import is noted as done")
	}
	os.Remove(eventLogFile())
	os.WriteFile(eventLogFile(), fmt.Appendf(nil, `{"id":"%d-01","type":"started","worktree":"old"}`+"\n", time.Now().Add(-time.Hour).UnixNano()), 0o600)
	if evs, err := readEventLog(0); err != nil || eventTypes(evs) != "started:old started:new" {
		t.Errorf("after the fix = %q, %v", eventTypes(evs), err)
	}
}

func TestParseSince(t *testing.T) {
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]int64{
		"":                          0,
		"1795296378000000000-ab12":  1795296378000000000,
		"1795296378000000000-0":     1795296378000000000,
		"2026-11-21T07:00:00Z":      now.Add(-5 * time.Hour).UnixNano(),
		"90m":                       now.Add(-90 * time.Minute).UnixNano(),
		"7d":                        now.Add(-7 * 24 * time.Hour).UnixNano(),
		"2026-11-21T08:00:00+01:00": now.Add(-5 * time.Hour).UnixNano(),
	} {
		if got, err := parseSince(in, now); err != nil || got != want {
			t.Errorf("parseSince(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"yesterday", "-5m", "12"} {
		if _, err := parseSince(in, now); err == nil {
			t.Errorf("parseSince(%q) gave no error", in)
		}
	}
}

func TestParseReview(t *testing.T) {
	rv := parseReview("# Review of you/feat\n\nTwo problems.\n\n## 1. Off by one\n\n**Severity:** High · **Where:** `a.go:12-14`\n\nThe loop stops early.\n\n1. a step\n\n**Fix:** use <=.\n\n---\n\n## 2. No test\n\n**Severity:** medium\n\nAdd one.\n")
	if rv.Title != "Review of you/feat" || rv.Verdict != "Two problems." || len(rv.Findings) != 2 {
		t.Fatalf("review = %+v", rv)
	}
	want := fleet.ReviewFinding{N: 1, Title: "Off by one", Severity: "high", Where: "a.go:12-14", Body: "The loop stops early.\n\n1. a step\n\n**Fix:** use <=."}
	if !reflect.DeepEqual(rv.Findings[0], want) {
		t.Errorf("first finding = %+v", rv.Findings[0])
	}
	if f := rv.Findings[1]; f.Severity != "medium" || f.Where != "" || f.Body != "Add one." {
		t.Errorf("second finding = %+v", f)
	}
	if rv := parseReview("# Review of b\n\nNo findings.\n"); len(rv.Findings) != 0 || rv.Verdict != "No findings." {
		t.Errorf("clean review = %+v", rv)
	}
	for text, want := range map[string]string{"-": "none 0", "needed": "needed 0", "clean": "clean 0", "1 finding": "findings 1", "12 findings": "findings 12"} {
		state, n := reviewStateOf(text)
		if got := fmt.Sprintf("%s %d", state, n); got != want {
			t.Errorf("reviewStateOf(%q) = %s, want %s", text, got, want)
		}
	}
}

func TestReviewEvents(t *testing.T) {
	at := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	wt := func(rv *fleet.WorktreeReview) map[string]worktreeState {
		w := worktreeState{Machine: "mac", Name: "a", Path: "/w/a", Review: rv}
		return map[string]worktreeState{w.key(): w}
	}
	two := &fleet.WorktreeReview{At: at, Count: 2, Findings: []fleet.ReviewFinding{{N: 1, Title: "x", Severity: "high"}, {N: 2, Title: "y"}}}
	clean := &fleet.WorktreeReview{At: at.Add(time.Hour)}
	tests := []struct {
		name     string
		old, cur map[string]worktreeState
		reviews  bool
		want     string
	}{
		{"no review", wt(nil), wt(nil), true, ""},
		{"a first review", wt(nil), wt(two), true, "findings 2"},
		{"the same review", wt(two), wt(two), true, ""},
		{"a new review", wt(two), wt(clean), true, "clean 0"},
		{"the review is archived for the next one", wt(two), wt(nil), true, ""},
		{"the old state did not follow reviews", wt(nil), wt(two), false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ""
			for _, ev := range diffEvents(tt.old, tt.cur, nil, true, tt.reviews) {
				if ev.Type != "review" || ev.Review == nil || ev.Review.Findings == nil {
					t.Fatalf("event = %+v", ev)
				}
				got = fmt.Sprintf("%s %d", ev.Review.State, ev.Review.Count)
			}
			if got != tt.want {
				t.Errorf("review event = %q, want %q", got, tt.want)
			}
		})
	}

	// A review file is news only once it has been left alone for a while.
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, ".hagos"), 0o755)
	path := filepath.Join(dir, reviewFile)
	os.WriteFile(path, []byte("# Review\n\n## 1. One\n\n**Severity:** low · **Where:** `x.go:1`\n\nText.\n"), 0o644)
	if rv := readWorktreeReview(dir); rv != nil {
		t.Errorf("a review written just now = %+v", rv)
	}
	old := time.Now().Add(-time.Minute)
	os.Chtimes(path, old, old)
	rv := readWorktreeReview(dir)
	if rv == nil || rv.Count != 1 || rv.Findings[0].Where != "x.go:1" || rv.Findings[0].Body != "" {
		t.Errorf("review = %+v", rv)
	}
}

func TestAgentEvents(t *testing.T) {
	for _, tt := range []struct{ old, cur, want string }{
		{"working", "blocked", "blocked"}, {"idle", "blocked", "blocked"}, {"working", "done", "done"},
		{"working", "idle", "done"}, {"blocked", "working", ""}, {"done", "idle", ""}, {"blocked", "blocked", ""},
	} {
		if got := fleet.AgentEventType(tt.old, tt.cur); got != tt.want {
			t.Errorf("%s to %s = %q, want %q", tt.old, tt.cur, got, tt.want)
		}
	}
	list := []fleet.RemoteWorktree{{Name: "a", Path: "/r/one/.worktrees/a"}, {Name: "a", Path: "/r/two/.worktrees/a"}, {Name: "b", Path: "/r/one/.worktrees/b"}}
	if wt, ok := fleet.WorktreeOf(list, "/r/two/.worktrees/a", "a"); !ok || wt.Path != "/r/two/.worktrees/a" {
		t.Errorf("by path = %+v, %v", wt, ok)
	}
	// An older Hagos sends no path: the name must be of one worktree.
	if _, ok := fleet.WorktreeOf(list, "", "a"); ok {
		t.Error("a name of two worktrees matched")
	}
	if wt, ok := fleet.WorktreeOf(list, "", "b"); !ok || wt.Name != "b" {
		t.Errorf("by name = %+v, %v", wt, ok)
	}
	if _, ok := fleet.WorktreeOf(list, "/r/one", "one"); ok {
		t.Error("a main checkout matched")
	}

	t.Setenv("XDG_STATE_HOME", t.TempDir())
	agentEvent("done", "vm-1", fleet.RemoteWorktree{Name: "b", Path: "/w/b", Repo: "myapp", GitHub: "o/myapp", Branch: "you/b", CostUSD: 3.5,
		Task: &fleet.EventTask{Kind: "prompt", Text: "fix it", Labels: map[string]string{"note": "42"}}}, "claude")
	evs, _ := readEventLog(0)
	if len(evs) != 1 {
		t.Fatalf("log = %+v", evs)
	}
	if ev := evs[0]; ev.Type != "done" || ev.Machine != "vm-1" || ev.Repo != "o/myapp" || ev.Worktree != "b" || ev.Agent != "claude" ||
		ev.CostUSD != 3.5 || ev.Task.Labels["note"] != "42" {
		t.Errorf("event = %+v", ev)
	}
}

func TestLoopResultForOutput(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	costs := usage.LoadCostCache()
	r := loop.Result{Branch: "you/loop-ux-1025-1415", Text: "**Result: pr**\n\nFixed the menu.\nAnd the footer."}.ForOutput(costs)
	if r.ID != "loop-ux-1025-1415" || r.Result != "pr" || r.Body != "Fixed the menu.\nAnd the footer." || r.CostUSD != 0 {
		t.Errorf("result = %+v", r)
	}
	if r := (loop.Result{Branch: "loop-ux-1025-1415", Text: "It broke."}).ForOutput(costs); r.Result != "none" || r.Body != "It broke." {
		t.Errorf("no Result line = %+v", r)
	}
	d := loop.Def{Name: "ux", Repo: &git.Repo{Name: "myapp"}}
	ev := loopRunToPluginEvent(loop.BuildRunEvent(d, &loop.Run{Branch: "you/loop-ux-1025-1415", Path: "/w/loop-ux-1025-1415", PR: "https://github.com/o/myapp/pull/12"}, "Result: pr\nDone.", readTaskJSON))
	if ev.Type != "loop_run" || ev.Repo != "myapp" || ev.Worktree != "loop-ux-1025-1415" || ev.PR == nil || ev.PR.Number != 12 ||
		ev.Loop.Key != "myapp/ux" || ev.Loop.Run != "loop-ux-1025-1415" || ev.Loop.Result != "pr" || ev.Loop.Text != "Done." {
		t.Errorf("event = %+v, loop %+v", ev, ev.Loop)
	}
	if ev.Task != nil {
		t.Errorf("no worktree, but task %+v", ev.Task)
	}

	// While the worktree is there, the event has its task and labels.
	wt := t.TempDir()
	os.MkdirAll(filepath.Join(wt, ".hagos"), 0o755)
	os.WriteFile(filepath.Join(wt, taskJSONFile), []byte(`{"kind":"prompt","labels":{"loop":"myapp/ux"}}`), 0o644)
	ev = loopRunToPluginEvent(loop.BuildRunEvent(d, &loop.Run{Branch: "you/loop-ux-1025-1415", Path: wt}, "Result: nothing", readTaskJSON))
	if ev.Task == nil || ev.Task.Labels[loop.LabelKey] != "myapp/ux" {
		t.Errorf("task = %+v", ev.Task)
	}
}

func TestWorkOf(t *testing.T) {
	_, wt, run := gitRepoWithOrigin(t)
	r, _ := git.Find(wt)
	tg := &target{repo: r, cfg: config.Default(), path: r.Checkout, branch: r.Branch}
	if w := workOf(tg, reviewBase(tg)); w.BaseBranch != "main" || w.CommitCount != 0 || len(w.Commits) != 0 || w.Commits == nil {
		t.Errorf("no work = %+v", w)
	}
	os.WriteFile(filepath.Join(wt, "b.txt"), []byte("b\nc\n"), 0o644)
	run(wt, "add", ".")
	run(wt, "commit", "-qm", "Add b\n\nIt was missing.\nSecond line.")
	os.WriteFile(filepath.Join(wt, "a.txt"), []byte("changed\n"), 0o644)
	run(wt, "commit", "-qam", "Change a")
	os.WriteFile(filepath.Join(wt, "c.txt"), []byte("not committed\n"), 0o644)
	w := workOf(tg, reviewBase(tg))
	if w.CommitCount != 2 || len(w.Commits) != 2 || w.Files != 2 || w.Insertions != 3 || w.Deletions != 1 || w.Uncommitted != 1 {
		t.Fatalf("work = %+v", w)
	}
	if c := w.Commits[1]; c.Subject != "Add b" || c.Body != "It was missing.\nSecond line." || c.Author != "t" || len(c.SHA) != 40 || c.At.IsZero() {
		t.Errorf("oldest commit = %+v", c)
	}
	if w.Commits[0].Subject != "Change a" || w.Commits[0].Body != "" {
		t.Errorf("newest commit = %+v", w.Commits[0])
	}
}

func TestDetachOptions(t *testing.T) {
	o, err := parseArgs([]string{"-r", "myapp", "--detach", "-o", "json", "--label", "note=42", "--label=from=feed", "--", "fix it"})
	if err != nil || !o.detach || o.output != "json" || !reflect.DeepEqual(o.labels, map[string]string{"note": "42", "from": "feed"}) {
		t.Fatalf("options = %+v, %v", o, err)
	}
	for _, bad := range []string{"note", "=x", "a b=c"} {
		if _, err := parseArgs([]string{"--label", bad}); err == nil {
			t.Errorf("--label %q gave no error", bad)
		}
	}
	// The queue starts it without --detach (or it would queue itself
	// again) and the output format, and keeps the labels.
	got := queueArgs([]string{"-r", "myapp", "--detach", "-o", "json", "-ojson", "--output=json", "--job", "j1", "--label", "note=42", "--ship", "--", "fix it"})
	if want := []string{"--label", "note=42", "--ship", "--", "fix it"}; !reflect.DeepEqual(got, want) {
		t.Errorf("queueArgs = %q, want %q", got, want)
	}
	task := Task{Kind: "prompt", Notes: "fix  it\nnow", Labels: map[string]string{"note": "42"}, Job: "j1"}
	if et := task.eventTask(); et.Text != "fix it now" || et.Labels["note"] != "42" || et.Job != "j1" {
		t.Errorf("task = %+v", et)
	}
}
