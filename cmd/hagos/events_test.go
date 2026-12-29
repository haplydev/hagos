package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
)

func eventTypes(evs []pluginEvent) string {
	var s []string
	for _, ev := range evs {
		s = append(s, ev.Type+":"+ev.Worktree)
	}
	return strings.Join(s, " ")
}

func TestDiffEvents(t *testing.T) {
	wt := func(name string, pr int, state string) worktreeState {
		return worktreeState{Machine: "mac", Name: name, Path: "/w/" + name, Branch: "you/" + name,
			PR: pr, PRState: state}
	}
	born := func(w worktreeState, n int) worktreeState {
		w.Born = time.Date(2026, 12, 8, 10, n, 0, 0, time.UTC)
		return w
	}
	states := func(ws ...worktreeState) map[string]worktreeState {
		m := map[string]worktreeState{}
		for _, w := range ws {
			m[w.key()] = w
		}
		return m
	}
	tests := []struct {
		name     string
		old, cur map[string]worktreeState
		gone     []worktreeState
		prs      bool
		want     string
	}{
		{"nothing changed", states(wt("a", 1, "OPEN")), states(wt("a", 1, "OPEN")), nil, true, ""},
		{"started", states(), states(wt("a", 0, "")), nil, true, "started:a"},
		{"started with an open PR (seen again after a while)", states(), states(wt("a", 3, "OPEN")), nil, true, "started:a"},
		{"started on a merged PR", states(), states(wt("a", 3, "MERGED")), nil, true, "started:a"},
		{"a PR", states(wt("a", 0, "")), states(wt("a", 3, "OPEN")), nil, true, "pr:a"},
		{"a PR merged at once", states(wt("a", 0, "")), states(wt("a", 3, "MERGED")), nil, true, "pr:a merged:a"},
		{"merged", states(wt("a", 3, "OPEN")), states(wt("a", 3, "MERGED")), nil, true, "merged:a"},
		{"closed", states(wt("a", 3, "OPEN")), states(wt("a", 3, "CLOSED")), nil, true, "closed:a"},
		{"merged, no PR events", states(wt("a", 3, "OPEN")), states(wt("a", 3, "MERGED")), nil, false, ""},
		{"destroyed", states(wt("a", 3, "MERGED")), states(), []worktreeState{wt("a", 3, "MERGED")}, true, "destroyed:a"},
		{"merged, then destroyed", states(wt("a", 3, "OPEN")), states(), []worktreeState{wt("a", 3, "MERGED")}, true, "merged:a destroyed:a"},
		// #181: destroyed and made again under the same name between two looks.
		{"made again", states(born(wt("a", 0, ""), 1)), states(born(wt("a", 0, ""), 2)), nil, true, "destroyed:a started:a"},
		{"same worktree, opened again", states(born(wt("a", 0, ""), 1)), states(born(wt("a", 0, ""), 1)), nil, true, ""},
		{"from a Hagos without born", states(wt("a", 0, "")), states(born(wt("a", 0, ""), 2)), nil, true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := eventTypes(diffEvents(tt.old, tt.cur, tt.gone, tt.prs, true)); got != tt.want {
				t.Errorf("events = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestEventWatcher(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HAGOS_MACHINE", "mac")
	events.set(map[string][]string{"fake": {"started", "pr", "merged", "destroyed"}})
	t.Cleanup(func() { events.set(map[string][]string{}) })
	prs := map[string]ghPR{}
	asked := 0
	stubPRs(t, func(slug string, branches []string) (map[string]ghPR, error) {
		asked++
		out := map[string]ghPR{}
		for _, b := range branches {
			out[b] = prs[b]
		}
		return out, nil
	})
	queued := func() string {
		s := eventTypes(loadEventQueue("fake"))
		_ = saveEventQueue("fake", nil)
		return s
	}
	a := fleet.RemoteWorktree{Name: "a", Path: "/w/a", Primary: "/r/myapp", Repo: "myapp", GitHub: "o/myapp", Branch: "you/a",
		Task: &fleet.EventTask{Kind: "plugin", Plugin: "slack", ID: "https://x.slack.com/archives/C1/p1"}}
	b := fleet.RemoteWorktree{Name: "b", Path: "/w/b", Repo: "myapp", GitHub: "o/myapp", Branch: "you/b"}
	vm := func(online bool, wts ...fleet.RemoteWorktree) []fleet.MachineState {
		st := fleet.MachineState{Machine: fleet.Machine{Name: "vm-1"}, Online: online}
		if wts != nil {
			st.Event.Worktrees = &wts
		}
		return []fleet.MachineState{st}
	}
	ew := newEventWatcher()

	// The first time is only the state: what was there is no news.
	ew.check(vm(true, b), []fleet.RemoteWorktree{a}, nil)
	if got := queued(); got != "" {
		t.Errorf("first look sent %q", got)
	}

	// A new worktree on the VM.
	c := fleet.RemoteWorktree{Name: "c", Path: "/w/c", Repo: "myapp", GitHub: "o/myapp", Branch: "you/c"}
	ew.check(vm(true, b, c), []fleet.RemoteWorktree{a}, nil)
	if got := queued(); got != "started:c" {
		t.Errorf("events = %q", got)
	}

	// a gets a PR. GitHub is asked once a minute, unless a branch is new.
	prs["you/a"] = ghPR{Number: 7, State: "OPEN", URL: "https://github.com/o/myapp/pull/7", Title: "Fix it"}
	ew.prs = &prPoller{}
	ew.check(vm(true, b, c), []fleet.RemoteWorktree{a}, nil)
	evs := loadEventQueue("fake")
	if got := queued(); got != "pr:a" {
		t.Fatalf("events = %q", got)
	}
	if ev := evs[0]; ev.Machine != "mac" || ev.Repo != "o/myapp" || ev.Branch != "you/a" || ev.Task.Plugin != "slack" ||
		ev.PR == nil || ev.PR.Number != 7 || ev.PR.URL != "https://github.com/o/myapp/pull/7" || ev.ID == "" || ev.At.IsZero() {
		t.Errorf("event = %+v", ev)
	}
	before := asked
	ew.check(vm(true, b, c), []fleet.RemoteWorktree{a}, nil)
	if asked != before {
		t.Error("GitHub asked again within a minute")
	}

	// The VM goes offline, or runs an old Hagos: its worktrees are kept,
	// not destroyed.
	ew.check(vm(false), []fleet.RemoteWorktree{a}, nil)
	ew.check(vm(true), []fleet.RemoteWorktree{a}, nil)
	if got := queued(); got != "" {
		t.Errorf("events from a machine we cannot see: %q", got)
	}

	// The repo cannot be read for a while (a config key this Hagos does
	// not know): a is unknown, not gone, and its PR is not news again later.
	ew.check(vm(true, b, c), nil, []string{"/r/myapp"})
	ew.check(vm(true, b, c), []fleet.RemoteWorktree{a}, nil)
	if got := queued(); got != "" {
		t.Errorf("events from an unread repo: %q", got)
	}

	// a is merged and auto gc removes it before the next look: it is
	// looked up at once, and merged comes before destroyed.
	// Its PR text names the PR that caused the bug: the merged event
	// says so, in the queue and in the log.
	prs["you/a"] = ghPR{Number: 7, State: "MERGED", URL: "https://github.com/o/myapp/pull/7", Title: "Fix it"}
	defer func(f func(string, int) (string, error)) { lookupPRBody = f }(lookupPRBody)
	lookupPRBody = func(slug string, n int) (string, error) {
		if slug != "o/myapp" || n != 7 {
			return "", fmt.Errorf("asked about %s#%d", slug, n)
		}
		return "Fix it.\n\nCaused by #3\n", nil
	}
	ew.check(vm(true, b, c), nil, nil)
	evs = loadEventQueue("fake")
	if got := queued(); got != "merged:a destroyed:a" {
		t.Errorf("events = %q", got)
	}
	if p := evs[0].PR; p == nil || p.Cause != causePR || !reflect.DeepEqual(p.CausedBy, []int{3}) {
		t.Errorf("merged PR = %+v", p)
	}
	logged, _ := readEventLog(0)
	if last := logged[len(logged)-2]; last.Type != "merged" || last.PR.Cause != causePR {
		t.Errorf("in the log: %+v", last)
	}

	// Machines no longer followed are dropped without events.
	ew.check(nil, nil, nil)
	if got := queued(); got != "" {
		t.Errorf("events = %q", got)
	}
}

func TestEventWatcherStaleState(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HAGOS_MACHINE", "mac")
	events.set(map[string][]string{"fake": {"started"}})
	t.Cleanup(func() { events.set(map[string][]string{}) })

	// State from two days ago is old news, as when events were turned off.
	_ = saveEventState(eventState{At: time.Now().Add(-48 * time.Hour), Worktrees: map[string]worktreeState{}})
	newEventWatcher().check(nil, []fleet.RemoteWorktree{{Name: "a", Path: "/w/a", Branch: "you/a"}}, nil)
	if q := loadEventQueue("fake"); len(q) != 0 {
		t.Errorf("events = %q", eventTypes(q))
	}
}

func TestEmitOnlyToPluginsThatAsked(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	events.set(map[string][]string{"one": {"pr"}, "two": {"notify", "failed"}})
	t.Cleanup(func() { events.set(map[string][]string{}) })
	emitEvent(pluginEvent{Type: "notify", Title: "hi"})
	emitEvent(pluginEvent{Type: "failed", Error: "no"})
	if q := loadEventQueue("one"); len(q) != 0 {
		t.Errorf("one got %q", eventTypes(q))
	}
	if q := loadEventQueue("two"); len(q) != 2 || q[0].Type != "notify" || q[1].Type != "failed" || q[0].ID == q[1].ID {
		t.Errorf("two got %+v", q)
	}
}

// fakeEventPlugin keeps each event it gets in events.log. It fails while
// the file fail is there.
func fakeEventPlugin(t *testing.T) (path, dir string) {
	t.Helper()
	dir = t.TempDir()
	path = filepath.Join(dir, "hagos-fake")
	script := `#!/bin/sh
case "$1" in
describe) printf '%s\n' '{"hooks":["event"],"events":["pr","notify"]}' ;;
event)
	if [ -e "` + dir + `/fail" ]; then echo "Slack is down" >&2; exit 1; fi
	cat >> "` + dir + `/events.log" ;;
esac
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path, dir
}

func TestDeliverEvents(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path, dir := fakeEventPlugin(t)
	defer func(d time.Duration) { eventRetryMin = d }(eventRetryMin)
	eventRetryMin = 50 * time.Millisecond

	cfg := config.Default()
	cfg.Plugins = map[string]map[string]any{"fake": {"command": path}}
	pr := &pluginRunner{running: map[string]*pluginProc{}, warned: map[string]bool{}}
	pr.sync(cfg)
	t.Cleanup(func() { pr.stopAll(); events.set(map[string][]string{}) })
	if len(pr.senders) != 1 || !events.wanted("pr") || events.wanted("merged") {
		t.Fatalf("senders = %v", pr.senders)
	}

	// It fails first: the events wait, on disk, and go in order once it works.
	os.WriteFile(filepath.Join(dir, "fail"), nil, 0o644)
	emitEvent(pluginEvent{Type: "pr", Worktree: "a"})
	emitEvent(pluginEvent{Type: "merged", Worktree: "a"}) // not asked for
	emitEvent(pluginEvent{Type: "notify", Title: "a is done"})
	time.Sleep(200 * time.Millisecond)
	if q := loadEventQueue("fake"); len(q) != 2 {
		t.Errorf("waiting = %q", eventTypes(q))
	}
	os.Remove(filepath.Join(dir, "fail"))

	var got []pluginEvent
	deadline := time.Now().Add(5 * time.Second)
	// The log is written before the plugin exits; the queue after.
	for (len(got) < 2 || len(loadEventQueue("fake")) > 0) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		got = nil
		data, _ := os.ReadFile(filepath.Join(dir, "events.log"))
		for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
			var ev pluginEvent
			if json.Unmarshal([]byte(line), &ev) == nil {
				got = append(got, ev)
			}
		}
	}
	if eventTypes(got) != "pr:a notify:" || got[1].Title != "a is done" {
		t.Errorf("sent = %+v", got)
	}
	if q := loadEventQueue("fake"); len(q) != 0 {
		t.Errorf("still waiting: %q", eventTypes(q))
	}
}

func TestDeliverDropsOldEvents(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path, dir := fakeEventPlugin(t)
	events.set(map[string][]string{"fake": {"pr"}})
	t.Cleanup(func() { events.set(map[string][]string{}) })
	emitEvent(pluginEvent{Type: "pr", Worktree: "old", At: time.Now().Add(-25 * time.Hour)})
	emitEvent(pluginEvent{Type: "pr", Worktree: "new"})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { deliver(ctx, plugin{Name: "fake", Path: path}); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for len(loadEventQueue("fake")) > 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	data, _ := os.ReadFile(filepath.Join(dir, "events.log"))
	if strings.Contains(string(data), `"old"`) || !strings.Contains(string(data), `"new"`) {
		t.Errorf("sent:\n%s", data)
	}
}

func TestTaskJSONAndLocalWorktrees(t *testing.T) {
	primary, wt, run := gitRepoWithOrigin(t)
	run(primary, "remote", "set-url", "origin", "git@github.com:o/myapp.git")
	r, err := git.Find(wt)
	if err != nil {
		t.Fatal(err)
	}
	saveTask(r, wt, Task{Kind: "plugin", Plugin: "slack", ID: "https://x.slack.com/archives/C1/p1", Title: "Checkout fails"})
	want := fleet.EventTask{Kind: "plugin", Plugin: "slack", ID: "https://x.slack.com/archives/C1/p1", Title: "Checkout fails", Text: "slack: Checkout fails"}
	if got := readTaskJSON(wt); got == nil || !reflect.DeepEqual(*got, want) {
		t.Errorf("task.json = %+v", got)
	}

	cfg := config.Default()
	cfg.RepoPaths = []string{primary}
	cfg.ReposDirs = nil
	if err := (checkFixes{PR: "https://github.com/o/myapp/pull/1", Stuck: &checksStuck{Worktree: wt, Branch: "you/feat",
		Commit: "abc", Reason: checksSent}}).save(); err != nil {
		t.Fatal(err)
	}
	worktreeCache.at = time.Time{}
	wts, unread := localWorktrees(cfg)
	if len(wts) != 1 || len(unread) != 0 {
		t.Fatalf("worktrees = %+v", wts)
	}
	if w := wts[0]; w.Name != "feat" || w.Repo != "repo" || w.GitHub != "o/myapp" || w.Primary != r.Primary || w.Branch != "you/feat" || w.Task == nil || w.Task.Plugin != "slack" {
		t.Errorf("worktree = %+v", w)
	}
	if c := wts[0].Checks; c == nil || c.Commit != "abc" || c.Reason != checksSent {
		t.Errorf("its failed checks = %+v", c)
	}

	// A config it cannot read: the repo is unread, its worktrees not gone.
	os.WriteFile(filepath.Join(primary, ".hagos.toml"), []byte("no_such_key = 1\n"), 0o644)
	worktreeCache.at = time.Time{}
	if wts, unread := localWorktrees(cfg); len(wts) != 0 || len(unread) != 1 || unread[0] != r.Primary {
		t.Errorf("bad config: worktrees %+v, unread %v", wts, unread)
	}
	worktreeCache.at = time.Time{}
}

// gitCalls puts a git first on PATH that logs each start, and gives what
// counts them since the last time it was asked.
func gitCalls(t *testing.T) func() int {
	t.Helper()
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	script := fmt.Sprintf("#!/bin/sh\necho x >> %s\nexec %s \"$@\"\n", config.ShellQuote(log), config.ShellQuote(gitPath))
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	return func() int {
		data, _ := os.ReadFile(log)
		_ = os.Remove(log)
		return strings.Count(string(data), "x")
	}
}

// The watch service looks at every repo it knows a few times a minute, so
// one with no worktrees must not start git. What it cannot read stays unread.
func TestReposWithoutWorktrees(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	primary, wt, run := gitRepoWithOrigin(t)
	r, err := git.Find(primary)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.RepoPaths, cfg.ReposDirs = []string{primary}, nil
	configFile := filepath.Join(primary, ".hagos.toml")
	t.Cleanup(func() { worktreeCache.at = time.Time{} })
	calls := gitCalls(t)

	look := func(cfg config.Config) (paths, unread []string) {
		t.Helper()
		worktreeCache.at = time.Time{}
		wts, unread := localWorktrees(cfg)
		for _, w := range wts {
			paths = append(paths, w.Path)
		}
		return paths, unread
	}
	wtPath := filepath.Join(r.Primary, ".worktrees", "feat")

	if paths, unread := look(cfg); !slices.Equal(paths, []string{wtPath}) || len(unread) != 0 {
		t.Fatalf("with a worktree: %v, unread %v", paths, unread)
	}

	run(primary, "worktree", "remove", "--force", wt)
	calls()
	if paths, unread := look(cfg); len(paths) != 0 || len(unread) != 0 {
		t.Errorf("without worktrees: %v, unread %v", paths, unread)
	}
	if gc, prs := followedWorktrees(cfg); len(gc)+len(prs) != 0 {
		t.Errorf("followed without worktrees: %v %v", gc, prs)
	}
	rows, err := (&app{cfg: cfg, h: &agentMux{name: "herdr"}}).listRows(true)
	if err != nil || len(rows) != 0 {
		t.Errorf("list without worktrees: %v, %v", rows, err)
	}
	if n := calls(); n != 0 {
		t.Errorf("without worktrees: git started %d times, want 0", n)
	}

	// In a worktree_dir like this one, the main checkout counts too.
	os.WriteFile(configFile, []byte("worktree_dir = \"..\"\n"), 0o644)
	if paths, unread := look(cfg); !slices.Equal(paths, []string{r.Primary}) || len(unread) != 0 {
		t.Errorf("main checkout in worktree_dir: %v, unread %v", paths, unread)
	}

	os.WriteFile(configFile, []byte("no_such_key = 1\n"), 0o644)
	if paths, unread := look(cfg); len(paths) != 0 || !slices.Equal(unread, []string{r.Primary}) {
		t.Errorf("bad config: %v, unread %v", paths, unread)
	}
	os.Remove(configFile)

	// On a disk that is not there now.
	gone := cfg
	gone.RepoPaths = []string{filepath.Join(t.TempDir(), "gone")}
	if paths, unread := look(gone); len(paths) != 0 || !slices.Equal(unread, gone.RepoPaths) {
		t.Errorf("repo that is gone: %v, unread %v", paths, unread)
	}

	run(primary, "worktree", "add", "-q", wt, "you/feat")
	if paths, _ := look(cfg); !slices.Equal(paths, []string{wtPath}) {
		t.Errorf("made again: %v", paths)
	}
}

func TestStartTask(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	cfg := fakePluginConfig(fakePlugin(t, ""))
	if got := startTask("https://chat.example.com/archives/C1/p1 backend only", cfg); got == nil || got.Kind != "plugin" || got.Plugin != "fake" || got.ID != "https://chat.example.com/archives/C1/p1" {
		t.Errorf("plugin link = %+v", got)
	}
	if got := startTask("fix the flaky test", cfg); got == nil || got.Plugin != "" {
		t.Errorf("prompt = %+v", got)
	}
}

// Made again under the same name: destroyed is no later than the new
// worktree, and so comes before its started in time too (#181).
func TestDiffEventsMadeAgainInOrder(t *testing.T) {
	born := time.Now().Add(-time.Minute).UTC()
	o := worktreeState{Machine: "vm", Name: "a", Path: "/w/a", Born: born.Add(-time.Hour)}
	c := o
	c.Born, c.Started = born, born.Add(5*time.Second)
	evs := diffEvents(map[string]worktreeState{o.key(): o}, map[string]worktreeState{c.key(): c}, nil, true, true)
	if len(evs) != 2 || evs[0].Type != "destroyed" || evs[1].Type != "started" {
		t.Fatalf("events: %+v", evs)
	}
	if !evs[0].At.Equal(born) || !evs[1].At.After(evs[0].At) {
		t.Errorf("destroyed at %s, started at %s", evs[0].At, evs[1].At)
	}
}

// After a merged event for a PR from this machine, the watch pulls its
// base branch in the repo's main checkout: once, also when auto gc removed
// the worktree before the look. Other machines' PRs are not pulled.
func TestPullOnMerge(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HAGOS_MACHINE", "mac")
	events.set(map[string][]string{"fake": {"merged"}})
	t.Cleanup(func() { events.set(map[string][]string{}) })
	prs := map[string]ghPR{}
	stubPRs(t, func(slug string, branches []string) (map[string]ghPR, error) {
		out := map[string]ghPR{}
		for _, b := range branches {
			out[b] = prs[b]
		}
		return out, nil
	})
	var pulls []string
	fail := false
	defer func(f func(string, string) (bool, error)) { pullBranch = f }(pullBranch)
	pullBranch = func(primary, branch string) (bool, error) {
		pulls = append(pulls, primary+" "+branch)
		if fail {
			return false, errors.New("main has commits origin does not have")
		}
		return true, nil
	}
	took := func() string { s := strings.Join(pulls, ", "); pulls = nil; return s }

	wt := func(name string) fleet.RemoteWorktree {
		return fleet.RemoteWorktree{Name: name, Path: "/r/myapp/.worktrees/" + name, Primary: "/r/myapp", Repo: "myapp", GitHub: "o/myapp", Branch: "you/" + name}
	}
	vm := []fleet.MachineState{{Machine: fleet.Machine{Name: "vm-1"}, Online: true}}
	vm[0].Event.Worktrees = &[]fleet.RemoteWorktree{wt("d")}
	ew := newEventWatcher()
	look := func(local ...fleet.RemoteWorktree) { ew.prs = &prPoller{}; ew.check(vm, local, nil) } // a minute later

	for _, b := range []string{"you/a", "you/b", "you/c", "you/d"} {
		prs[b] = ghPR{Number: len(prs) + 1, State: "OPEN", BaseRefName: "main"}
	}
	look(wt("a"), wt("b"), wt("c"))
	look(wt("a"), wt("b"), wt("c"))

	// a and b merge into main together, and d on the VM: one pull, of
	// this machine's main checkout.
	prs["you/a"] = ghPR{Number: 1, State: "MERGED", BaseRefName: "main"}
	prs["you/b"] = ghPR{Number: 2, State: "MERGED", BaseRefName: "main"}
	prs["you/d"] = ghPR{Number: 4, State: "MERGED", BaseRefName: "main"}
	look(wt("a"), wt("b"), wt("c"))
	if got := took(); got != "/r/myapp main" {
		t.Errorf("pulls = %q, want one of main in /r/myapp", got)
	}
	look(wt("a"), wt("b"), wt("c"))
	if got := took(); got != "" {
		t.Errorf("pulled again: %q", got)
	}

	// c merges into release and auto gc removes it before the next look;
	// the pull fails, and is not tried again.
	fail = true
	prs["you/c"] = ghPR{Number: 3, State: "MERGED", BaseRefName: "release"}
	look(wt("a"), wt("b"))
	look(wt("a"), wt("b"))
	if got := took(); got != "/r/myapp release" {
		t.Errorf("pulls = %q, want one of release", got)
	}

	// No plugin wants PR events: no merged events, no pulls.
	events.set(map[string][]string{})
	prs["you/e"] = ghPR{Number: 5, State: "OPEN"}
	look(wt("a"), wt("e"))
	prs["you/e"] = ghPR{Number: 5, State: "MERGED"}
	look(wt("a"), wt("e"))
	if got := took(); got != "" {
		t.Errorf("pulled %q without merged events", got)
	}
}

// pull_on_merge = false in the repo: pullBranch leaves main as it is.
func TestPullOnMergeOff(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@t")
	}
	root := t.TempDir()
	run := func(dir string, args ...string) string {
		t.Helper()
		out, err := git.Run(dir, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	origin, other, mine := filepath.Join(root, "origin.git"), filepath.Join(root, "other"), filepath.Join(root, "mine")
	run(root, "init", "--quiet", "--bare", "-b", "main", origin)
	run(root, "clone", "--quiet", origin, other)
	run(other, "commit", "--quiet", "--allow-empty", "-m", "base")
	run(other, "push", "--quiet", "origin", "main")
	run(root, "clone", "--quiet", origin, mine)
	run(other, "commit", "--quiet", "--allow-empty", "-m", "merged")
	run(other, "push", "--quiet", "origin", "main")
	before := run(mine, "rev-parse", "main")

	os.WriteFile(filepath.Join(mine, "hagos.toml"), []byte("pull_on_merge = false\n"), 0o644)
	if moved, err := pullBranch(mine, "main"); moved || err != nil || run(mine, "rev-parse", "main") != before {
		t.Errorf("moved=%v err=%v with pull_on_merge = false", moved, err)
	}
	os.Remove(filepath.Join(mine, "hagos.toml"))
	if moved, err := pullBranch(mine, "main"); !moved || err != nil || run(mine, "rev-parse", "main") != run(other, "rev-parse", "HEAD") {
		t.Errorf("moved=%v err=%v: main is not pulled", moved, err)
	}
}

// Checks that fail with nobody to fix them give one event, also from another
// machine, and what is kept about the PR goes when it is merged.
func TestChecksFailedEvent(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	url := "https://github.com/o/r/pull/7"
	state := "OPEN"
	stubPRs(t, func(_ string, branches []string) (map[string]ghPR, error) {
		return map[string]ghPR{"you/a": {Number: 7, URL: url, State: state}, "you/b": {}}, nil
	})
	events.set(map[string][]string{"fake": {"merged"}}) // so GitHub is asked
	t.Cleanup(func() { events.set(map[string][]string{}) })

	wt := fleet.RemoteWorktree{Name: "a", Path: "/w/a", Primary: "/r/r", Repo: "r", GitHub: "o/r", Branch: "you/a"}
	look := func(local, there fleet.RemoteWorktree) []pluginEvent {
		t.Helper()
		all, err := readEventLog(0)
		if err != nil {
			t.Fatal(err)
		}
		list := []fleet.RemoteWorktree{there}
		newEventWatcher().check([]fleet.MachineState{{Machine: fleet.Machine{Name: "vm-1"}, Online: true, Event: fleet.NodeEvent{Worktrees: &list}}},
			[]fleet.RemoteWorktree{local}, nil)
		now, err := readEventLog(0)
		if err != nil {
			t.Fatal(err)
		}
		return now[len(all):]
	}

	there := wt
	there.Branch = "you/b"
	look(wt, there)
	failed := wt
	failed.Checks = &fleet.WorktreeChecks{At: time.Now(), URL: url + "/checks", Commit: "abc", Reason: checksLimit, Failed: []string{"Linux"}}
	thereFailed := there
	thereFailed.Checks = &fleet.WorktreeChecks{At: time.Now(), Commit: "def", Reason: checksSent}

	evs := look(failed, thereFailed)
	if eventTypes(evs) != "checks_failed:a checks_failed:a" {
		t.Fatalf("events: %q", eventTypes(evs))
	}
	for _, ev := range evs {
		switch ev.Machine {
		case "vm-1":
			if ev.Checks.Commit != "def" || ev.Checks.Failed == nil {
				t.Errorf("vm-1: %+v", ev.Checks)
			}
		default:
			if ev.PR == nil || ev.PR.Number != 7 || ev.Checks.Reason != checksLimit || !slices.Equal(ev.Checks.Failed, []string{"Linux"}) ||
				!strings.Contains(ev.describe(), "the checks of PR #7 still fail") {
				t.Errorf("here: %+v, %+v, %q", ev.PR, ev.Checks, ev.describe())
			}
		}
	}
	if evs := look(failed, thereFailed); len(evs) != 0 {
		t.Errorf("again: %q", eventTypes(evs))
	}
	if evs := look(wt, there); len(evs) != 0 {
		t.Errorf("they pass: %q", eventTypes(evs))
	}

	if err := (checkFixes{PR: url}).save(); err != nil {
		t.Fatal(err)
	}
	state = "MERGED"
	if evs := look(wt, there); eventTypes(evs) != "merged:a" {
		t.Fatalf("merged: %q", eventTypes(evs))
	}
	if _, err := os.Stat(checkFixesFile(url)); !os.IsNotExist(err) {
		t.Errorf("the PR was merged, and its file is still there: %v", err)
	}
}
