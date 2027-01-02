package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/ourapp"
)

// fake plays Hagos, git and gh.
type fake struct {
	repos   []repo
	origins map[string]string // path → origin URL
	list    string            // hagos list -o json --all
	viewer  string
	issues  []issue // what every search finds, filtered by updated:>=
	count   int     // issueCount; default len(issues)
	ghErr   error
	listErr error
	queue   string // hagos queue list -o json
	now     time.Time
	calls   []string
	queries []string

	edited    map[string]string // owner/name#N → the App that edited it
	appSaid   map[string]string // owner/name#N → a comment of the App
	threadErr error             // who wrote an issue's texts is not known
}

func (f *fake) run(ctx context.Context, dir, stdin, name string, args ...string) (string, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	switch name {
	case "git":
		if u, ok := f.origins[dir]; ok {
			return u + "\n", nil
		}
		return "", errors.New("git remote: no such remote 'origin'")
	case "hagos":
		switch args[0] {
		case "list":
			if f.listErr != nil {
				return "", f.listErr
			}
			if f.list == "" {
				return "[]", nil
			}
			return f.list, nil
		case "queue":
			if f.queue == "" {
				return "[]", nil
			}
			return f.queue, nil
		case "repos":
			b, _ := json.Marshal(map[string]any{"repos": f.repos})
			return string(b), nil
		}
	case "gh":
		if f.ghErr != nil {
			return "", f.ghErr
		}
		if args[1] == "user" {
			return f.viewer + "\n", nil
		}
		if strings.HasPrefix(args[3], "query=") {
			return f.thread(args)
		}
		data := map[string]any{"viewer": map[string]string{"login": f.viewer}}
		for i := 2; i+1 < len(args); i += 2 {
			k, v, _ := strings.Cut(args[i+1], "=")
			if k == "query" {
				continue
			}
			f.queries = append(f.queries, v)
			_, ts, _ := strings.Cut(v, "updated:>=")
			from, err := time.Parse("2006-01-02T15:04:05Z", strings.Fields(ts)[0])
			if err != nil {
				return "", err
			}
			var nodes []issue
			for _, is := range f.issues {
				if !is.UpdatedAt.Before(from) {
					nodes = append(nodes, is)
				}
			}
			count := len(nodes)
			if f.count > 0 {
				count = f.count
			}
			data["s"+strings.TrimPrefix(k, "q")] = map[string]any{"issueCount": count, "nodes": nodes}
		}
		b, _ := json.Marshal(map[string]any{"data": data})
		return string(b), nil
	}
	return "", errors.New("unknown program " + name + " " + strings.Join(args, " "))
}

// thread answers ourapp.Thread.
func (f *fake) thread(args []string) (string, error) {
	if f.threadErr != nil {
		return "", f.threadErr
	}
	key := ""
	for _, is := range f.issues {
		if slices.Contains(args, "name="+strings.Split(is.Repo.NameWithOwner, "/")[1]) && slices.Contains(args, fmt.Sprintf("number=%d", is.Number)) {
			key = fmt.Sprintf("%s#%d", is.Repo.NameWithOwner, is.Number)
		}
	}
	if key == "" {
		return `{"data":{"repository":{"issueOrPullRequest":null}}}`, nil
	}
	text := map[string]any{"__typename": "Issue", "id": "I", "url": "https://github.com/" + key, "body": "It crashes"}
	if who := f.edited[key]; who != "" {
		text["userContentEdits"] = map[string]any{"nodes": []any{map[string]any{"editor": login{who, "Bot"}}}}
	}
	if said := f.appSaid[key]; said != "" {
		text["comments"] = map[string]any{"nodes": []any{map[string]any{"id": "C", "url": "https://github.com/" + key + "#c", "body": said, "author": login{"hagos-bot", "Bot"}}}}
	}
	b, err := json.Marshal(map[string]any{"data": map[string]any{"repository": map[string]any{"issueOrPullRequest": text}}})
	return string(b), err
}

func (f *fake) world() *world { return &world{run: f.run, now: func() time.Time { return f.now }} }

var t0 = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

func newFake(t *testing.T) *fake {
	t.Helper()
	t.Setenv("HAGOS_PLUGIN_STATE", t.TempDir())
	t.Setenv("HAGOS_PLUGIN_CONFIG", "")
	t.Setenv("HAGOS", "hagos")
	return &fake{
		repos: []repo{
			{Name: "app", Path: "/r/app", Autonomy: "automerge"},
			{Name: "lib", Path: "/r/lib", Autonomy: "draft"},
			{Name: "notes", Path: "/r/notes"},
		},
		origins: map[string]string{
			"/r/app": "git@github.com:hanse/app.git",
			"/r/lib": "https://github.com/devmoods/lib",
		},
		viewer: "hanse",
		now:    t0,
	}
}

// issueAt is an issue made at created, with the label and assignment
// events at their times.
func issueAt(repo string, n int, created time.Time, author string) issue {
	is := issue{Number: n, CreatedAt: created, UpdatedAt: created, Author: &login{Login: author}}
	is.Repo.NameWithOwner = repo
	return is
}

// labeled adds the label, put on by you (hanse).
func (is issue) labeled(name string, at time.Time) issue { return is.labeledBy(name, at, "hanse") }

func (is issue) labeledBy(name string, at time.Time, actor string) issue {
	is.Labels.Nodes = append(is.Labels.Nodes, label{name})
	is.Timeline.Nodes = append(is.Timeline.Nodes, timelineItem{Type: "LabeledEvent", CreatedAt: at, Label: &label{name}, Actor: &login{Login: actor}})
	is.UpdatedAt = maxTime(is.UpdatedAt, at)
	return is
}

// assigned assigns who, done by you (hanse).
func (is issue) assigned(who string, at time.Time) issue { return is.assignedBy(who, at, "hanse") }

func (is issue) assignedBy(who string, at time.Time, actor string) issue {
	is.Assignees.Nodes = append(is.Assignees.Nodes, login{Login: who})
	is.Timeline.Nodes = append(is.Timeline.Nodes, timelineItem{Type: "AssignedEvent", CreatedAt: at, Assignee: &login{Login: who}, Actor: &login{Login: actor}})
	is.UpdatedAt = maxTime(is.UpdatedAt, at)
	return is
}

// round runs one watch round and gives the starts it printed and its log.
func (f *fake) round(t *testing.T, cfgJSON string) ([]start, string) {
	t.Helper()
	starts, _, log := f.roundAll(t, cfgJSON)
	return starts, log
}

// roundAll also gives the notifications it printed.
func (f *fake) roundAll(t *testing.T, cfgJSON string) ([]start, []notification, string) {
	t.Helper()
	t.Setenv("HAGOS_PLUGIN_CONFIG", cfgJSON)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	st, err := loadState()
	if err != nil {
		t.Fatal(err)
	}
	var out, log bytes.Buffer
	r := &round{w: f.world(), cfg: cfg, st: st, out: json.NewEncoder(&out), log: &log}
	if err := r.run(context.Background()); err != nil {
		t.Fatalf("round: %v\n%s", err, log.String())
	}
	var starts []start
	var notes []notification
	dec := json.NewDecoder(strings.NewReader(out.String()))
	for dec.More() {
		var line struct {
			start
			Notify *notification `json:"notify"`
		}
		if err := dec.Decode(&line); err != nil {
			t.Fatal(err)
		}
		if line.Notify != nil {
			notes = append(notes, *line.Notify)
		} else {
			starts = append(starts, line.start)
		}
	}
	return starts, notes, log.String()
}

func TestOldIssuesStayAndNewLabelStarts(t *testing.T) {
	f := newFake(t)
	// Labeled and assigned before the plugin ever looked: the backlog.
	f.issues = []issue{
		issueAt("hanse/app", 1, t0.Add(-48*time.Hour), "someone").labeled("agent", t0.Add(-47*time.Hour)).assigned("hanse", t0.Add(-46*time.Hour)),
	}
	f.issues[0].UpdatedAt = t0.Add(-time.Minute) // a comment just now
	starts, log := f.round(t, "")
	if len(starts) != 0 {
		t.Fatalf("first round started %v, want nothing (old news)\n%s", starts, log)
	}

	// A minute later the old issue gets another comment, and a new one
	// gets the label.
	f.now = t0.Add(time.Minute)
	f.issues[0].UpdatedAt = f.now
	f.issues = append(f.issues, issueAt("hanse/app", 2, t0.Add(-time.Hour), "someone").labeled("agent", t0.Add(30*time.Second)))
	starts, log = f.round(t, "")
	if len(starts) != 1 {
		t.Fatalf("starts = %v, want hanse/app#2 only\n%s", starts, log)
	}
	want := start{Start: "hanse/app#2", Key: "hanse/app#2", Repo: "app", Ship: true, Labels: map[string]string{"inbox": "hanse/app#2"}}
	if got := starts[0]; got.Start != want.Start || got.Key != want.Key || got.Repo != want.Repo || !got.Ship || got.Labels["inbox"] != "hanse/app#2" {
		t.Errorf("start = %+v, want %+v", got, want)
	}

	// The next round sees it again (the margin), and a restart reads the
	// state: it starts once.
	f.now = t0.Add(2 * time.Minute)
	if starts, log = f.round(t, ""); len(starts) != 0 {
		t.Fatalf("second look started %v again\n%s", starts, log)
	}
}

func TestSplitLabel(t *testing.T) {
	f := newFake(t)
	f.round(t, "") // note the repos
	f.now = t0.Add(time.Minute)
	f.issues = []issue{
		issueAt("hanse/app", 7, t0.Add(-time.Hour), "someone").labeled("agent", t0.Add(-30*time.Minute)).labeled("Agent:Split", t0.Add(30*time.Second)),
		issueAt("devmoods/lib", 3, t0.Add(-time.Hour), "someone").labeled("agent:split", t0.Add(30*time.Second)),
	}
	starts, log := f.round(t, "")
	if len(starts) != 1 {
		t.Fatalf("starts = %v, want the split of hanse/app#7 only\n%s", starts, log)
	}
	s := starts[0]
	if s.Key != "hanse/app#7 split" || s.Ship || s.Repo != "app" || !strings.HasPrefix(s.Start, "Split GitHub issue hanse/app#7 ") ||
		!strings.Contains(s.Start, "`gh issue view 7 -R hanse/app && gh issue view 7 -R hanse/app --comments`") || !strings.Contains(s.Start, "Do not change code") {
		t.Errorf("split start = %+v", s)
	}
	// lib has autonomy draft: a split opens issues, which needs pr.
	if !strings.Contains(log, "devmoods/lib#3") || !strings.Contains(log, "autonomy = draft") {
		t.Errorf("log does not say why devmoods/lib#3 did not start:\n%s", log)
	}
}

func TestSplitRefusedTellsOnceAndStartsLater(t *testing.T) {
	f := newFake(t)
	f.round(t, "")
	f.now = t0.Add(time.Minute)
	f.issues = []issue{issueAt("devmoods/lib", 3, t0.Add(-time.Hour), "someone").labeled("agent:split", t0.Add(30*time.Second))}
	starts, notes, log := f.roundAll(t, "")
	if len(starts) != 0 || len(notes) != 1 || !strings.Contains(notes[0].Title, "devmoods/lib#3") || !strings.Contains(notes[0].Body, "autonomy = draft") {
		t.Fatalf("starts %v, notifications %v, want one notification\n%s", starts, notes, log)
	}
	// The next round says nothing more.
	f.now = t0.Add(2 * time.Minute)
	if starts, notes, log = f.roundAll(t, ""); len(starts) != 0 || len(notes) != 0 || strings.Contains(log, "devmoods/lib#3") {
		t.Fatalf("second round: starts %v, notifications %v, log:\n%s", starts, notes, log)
	}
	// You raise autonomy and comment on the issue: now it starts.
	f.repos[1].Autonomy = "pr"
	f.now = t0.Add(30 * time.Minute)
	f.issues[0].UpdatedAt = f.now
	if starts, _ = f.round(t, ""); len(starts) != 1 || starts[0].Key != "devmoods/lib#3 split" {
		t.Fatalf("after autonomy = pr: starts = %v, want the split", starts)
	}
}

func TestOldSplitLabelDoesNotWinOverNewWork(t *testing.T) {
	f := newFake(t)
	f.round(t, "")
	f.now = t0.Add(time.Minute)
	// The split ran; then you put agent on it, to do the work.
	f.issues = []issue{issueAt("hanse/app", 9, t0.Add(-time.Hour), "someone").labeled("agent:split", t0.Add(10*time.Second))}
	if starts, _ := f.round(t, ""); len(starts) != 1 || starts[0].Key != "hanse/app#9 split" {
		t.Fatalf("starts = %v, want the split", starts)
	}
	f.now = t0.Add(5 * time.Minute)
	f.issues[0] = f.issues[0].labeled("agent", t0.Add(4*time.Minute))
	starts, log := f.round(t, "")
	if len(starts) != 1 || starts[0].Key != "hanse/app#9" || !starts[0].Ship {
		t.Fatalf("starts = %v, want the work on hanse/app#9\n%s", starts, log)
	}
}

func TestOnlyYourOwnLabelsCount(t *testing.T) {
	f := newFake(t)
	f.round(t, "")
	f.now = t0.Add(time.Minute)
	withTemplate := issueAt("hanse/app", 22, t0.Add(20*time.Second), "outsider")
	withTemplate.Labels.Nodes = []label{{"agent"}} // an issue template's label: no event
	f.issues = []issue{
		issueAt("hanse/app", 20, t0.Add(-time.Hour), "someone").labeledBy("agent", t0.Add(10*time.Second), "triager"),
		issueAt("hanse/app", 21, t0.Add(-time.Hour), "someone").assignedBy("hanse", t0.Add(10*time.Second), "triager"),
		withTemplate,
	}
	if starts, log := f.round(t, ""); len(starts) != 0 {
		t.Fatalf("other people's label, assignment and template started %v\n%s", starts, log)
	}
	f.now = t0.Add(2 * time.Minute)
	starts, log := f.round(t, `{"others": true}`)
	if len(starts) != 3 {
		t.Fatalf("with others: starts = %v, want all three\n%s", starts, log)
	}
}

func TestAssignedAndMine(t *testing.T) {
	f := newFake(t)
	f.round(t, "")
	f.now = t0.Add(time.Minute)
	f.issues = []issue{
		issueAt("hanse/app", 10, t0.Add(-time.Hour), "someone").assigned("hanse", t0.Add(10*time.Second)),
		issueAt("hanse/app", 11, t0.Add(-time.Hour), "someone").assigned("other", t0.Add(10*time.Second)),
		issueAt("hanse/app", 12, t0.Add(20*time.Second), "hanse"),
		issueAt("hanse/elsewhere", 1, t0.Add(20*time.Second), "someone").labeled("agent", t0.Add(20*time.Second)), // Hagos does not know it
	}
	starts, log := f.round(t, "")
	if len(starts) != 1 || starts[0].Key != "hanse/app#10" {
		t.Fatalf("starts = %v, want hanse/app#10 (assigned to you); mine is off by default\n%s", starts, log)
	}

	f.now = t0.Add(2 * time.Minute)
	if starts, log = f.round(t, `{"mine": true, "assigned": false, "ship": false}`); len(starts) != 1 || starts[0].Key != "hanse/app#12" || starts[0].Ship {
		t.Fatalf("with mine: starts = %v, want hanse/app#12 without ship\n%s", starts, log)
	}
}

func TestReposFilter(t *testing.T) {
	f := newFake(t)
	f.round(t, "")
	f.now = t0.Add(time.Minute)
	f.issues = []issue{issueAt("hanse/app", 1, t0.Add(10*time.Second), "x").labeled("agent", t0.Add(10*time.Second))}
	starts, log := f.round(t, `{"repos": ["lib", "gone"]}`)
	if len(starts) != 0 {
		t.Errorf("app is not in repos, but started %v", starts)
	}
	if !strings.Contains(log, "gone: Hagos knows no repo") {
		t.Errorf("log does not name the unknown repo:\n%s", log)
	}
	for _, q := range f.queries[len(f.queries)-1:] {
		if strings.Contains(q, "user:hanse") || !strings.Contains(q, "user:devmoods") {
			t.Errorf("query %q, want only devmoods (lib)", q)
		}
	}
}

func TestReposByOwnerName(t *testing.T) {
	f := newFake(t)
	f.repos = append(f.repos, repo{Name: "app-2", Path: "/r/app-2"}) // a second checkout of hanse/app
	f.origins["/r/app-2"] = "git@github.com:hanse/app.git"
	cfg := `{"repos": ["DevMoods/Lib", "notes", "hanse/gone"]}`
	f.round(t, cfg)
	f.now = t0.Add(time.Minute)
	f.issues = []issue{
		issueAt("hanse/app", 1, t0.Add(10*time.Second), "x").labeled("agent", t0.Add(10*time.Second)),
		issueAt("devmoods/lib", 2, t0.Add(10*time.Second), "x").labeled("agent", t0.Add(10*time.Second)),
	}
	starts, log := f.round(t, cfg)
	if len(starts) != 1 || starts[0].Key != "devmoods/lib#2" || starts[0].Repo != "lib" {
		t.Fatalf("starts = %v, want devmoods/lib#2 in lib (owner/name, any case)\n%s", starts, log)
	}
	if !strings.Contains(log, "hanse/gone: Hagos knows no repo with origin github.com/hanse/gone") {
		t.Errorf("log does not name the unknown owner/name:\n%s", log)
	}
	if strings.Contains(log, "notes: Hagos knows no") || strings.Contains(log, "DevMoods/Lib: Hagos knows no") {
		t.Errorf("log calls a known repo unknown:\n%s", log)
	}
	if q := f.queries[len(f.queries)-1]; strings.Contains(q, "user:hanse") || !strings.Contains(q, "user:devmoods") {
		t.Errorf("query %q, want only devmoods (lib; notes has no GitHub origin)", q)
	}

	// Both checkouts of hanse/app match; the first one gets the work.
	f.now = t0.Add(2 * time.Minute)
	cfg = `{"repos": ["hanse/app"]}`
	f.round(t, cfg)
	f.now = t0.Add(3 * time.Minute)
	f.issues = append(f.issues, issueAt("hanse/app", 3, t0.Add(150*time.Second), "x").labeled("agent", t0.Add(150*time.Second)))
	if starts, log = f.round(t, cfg); len(starts) != 1 || starts[0].Key != "hanse/app#3" || starts[0].Repo != "app" {
		t.Fatalf("starts = %v, want hanse/app#3 in app\n%s", starts, log)
	}
}

func TestDoctorRepos(t *testing.T) {
	f := newFake(t)
	f.repos = append(f.repos, repo{Name: "app-2", Path: "/r/app-2"}) // a second checkout of hanse/app: still one repo
	f.origins["/r/app-2"] = "https://github.com/Hanse/App.git"
	t.Setenv("HAGOS_PLUGIN_CONFIG", `{"repos": ["hanse/app", "devmoods/gone", "nope"]}`)
	var out bytes.Buffer
	if err := run(context.Background(), f.world(), []string{"doctor"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{
		`Hagos knows no repo with origin github.com/devmoods/gone`,
		`Hagos knows no repo \"nope\"`,
		`watches the issues of 1 repos on GitHub`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("doctor does not say %s:\n%s", want, got)
		}
	}
	if strings.Contains(got, "hanse/app") {
		t.Errorf("doctor calls hanse/app unknown:\n%s", got)
	}
}

func TestBusyIssueIsLeft(t *testing.T) {
	f := newFake(t)
	f.round(t, "")
	f.now = t0.Add(time.Minute)
	f.issues = []issue{
		issueAt("hanse/app", 5, t0.Add(-time.Hour), "x").labeled("agent", t0.Add(10*time.Second)),
		issueAt("devmoods/lib", 6, t0.Add(-time.Hour), "x").labeled("agent", t0.Add(10*time.Second)),
		issueAt("hanse/app", 8, t0.Add(-time.Hour), "x").labeled("agent", t0.Add(10*time.Second)),
	}
	f.list = `[
	  {"name": "gh-5-x", "github": "hanse/app", "is_worktree": true, "task": {"kind": "github", "id": "#5"}},
	  {"name": "gh-6-x", "github": "hanse/other", "is_worktree": true, "task": {"kind": "github", "id": "DevMoods/Lib#6"}},
	  {"name": "gh-8-x", "github": "hanse/app", "is_worktree": true, "task": {"kind": "github", "id": "#8"}, "pr": {"state": "MERGED"}}
	]`
	starts, log := f.round(t, "")
	if len(starts) != 1 || starts[0].Key != "hanse/app#8" {
		t.Fatalf("starts = %v, want hanse/app#8 only (its work is merged)\n%s", starts, log)
	}
	if !strings.Contains(log, "it has work already (gh-5-x)") {
		t.Errorf("log:\n%s", log)
	}
}

func TestFailuresKeepTheState(t *testing.T) {
	f := newFake(t)
	f.round(t, "")
	before, _ := os.ReadFile(stateFile())
	f.now = t0.Add(time.Minute)
	f.issues = []issue{issueAt("hanse/app", 5, t0.Add(-time.Hour), "x").labeled("agent", t0.Add(10*time.Second))}

	for name, set := range map[string]func(){
		"gh fails":   func() { f.ghErr = errors.New("gh api: HTTP 502") },
		"list fails": func() { f.listErr = errors.New("hagos list: boom") },
	} {
		f.ghErr, f.listErr = nil, nil
		set()
		cfg, _ := loadConfig()
		st, _ := loadState()
		var out, log bytes.Buffer
		r := &round{w: f.world(), cfg: cfg, st: st, out: json.NewEncoder(&out), log: &log}
		if err := r.run(context.Background()); err == nil {
			t.Errorf("%s: no error", name)
		}
		if out.Len() != 0 {
			t.Errorf("%s: started %s", name, out.String())
		}
		if after, _ := os.ReadFile(stateFile()); !bytes.Equal(before, after) {
			t.Errorf("%s: the state changed:\n%s\n%s", name, before, after)
		}
	}
	// Once GitHub answers again, the issue starts.
	f.ghErr, f.listErr = nil, nil
	f.now = t0.Add(5 * time.Minute)
	if starts, _ := f.round(t, ""); len(starts) != 1 {
		t.Errorf("after the failures: starts = %v, want hanse/app#5", starts)
	}
}

func TestCheckStartsNothing(t *testing.T) {
	f := newFake(t)
	f.round(t, "")
	before, _ := os.ReadFile(stateFile())
	f.now = t0.Add(time.Minute)
	f.issues = []issue{issueAt("hanse/app", 5, t0.Add(-time.Hour), "x").labeled("agent", t0.Add(10*time.Second))}
	var out bytes.Buffer
	if err := run(context.Background(), f.world(), []string{"check"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "hanse/app#5: label agent; would start an agent in app") {
		t.Errorf("check said:\n%s", out.String())
	}
	if after, _ := os.ReadFile(stateFile()); !bytes.Equal(before, after) {
		t.Error("check changed the state")
	}
}

func TestBadState(t *testing.T) {
	newFake(t)
	if err := os.WriteFile(filepath.Join(stateDir(), "state.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadState(); err == nil || !strings.Contains(err.Error(), "fix or remove it") {
		t.Errorf("err = %v", err)
	}
}

func TestQueries(t *testing.T) {
	owners := []string{"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "cccccccccccccccccccccccccccccccccccccc", "dddddddddddddddddddddddddddddddddddddd", "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"}
	qs := queries(owners, t0)
	if len(qs) < 2 {
		t.Fatalf("queries = %q, want them split", qs)
	}
	all := strings.Join(qs, " ")
	for _, q := range qs {
		if len(q) > queryMax {
			t.Errorf("%d bytes: %q", len(q), q)
		}
		if !strings.HasPrefix(q, "is:issue is:open sort:updated-asc updated:>=2026-12-06T10:00:00Z user:") {
			t.Errorf("query %q", q)
		}
	}
	for _, o := range owners {
		if strings.Count(all, "user:"+o) != 1 {
			t.Errorf("owner %s is in %q not once", o, qs)
		}
	}
}

func TestNextCursor(t *testing.T) {
	from, now := t0, t0.Add(time.Hour)
	if got := nextCursor([]page{{Count: 2, Issues: make([]issue, 2)}}, from, now); !got.Equal(now.Add(-margin)) {
		t.Errorf("all found: %v, want now less the margin", got)
	}
	full := page{Count: 120, Issues: make([]issue, pageSize)}
	full.Issues[pageSize-1].UpdatedAt = t0.Add(20 * time.Minute)
	if got := nextCursor([]page{full}, from, now); !got.Equal(t0.Add(20 * time.Minute)) {
		t.Errorf("more than a page: %v, want the newest it got", got)
	}
	full.Issues[pageSize-1].UpdatedAt = t0
	if got := nextCursor([]page{full}, from, now); !got.Equal(t0.Add(time.Second)) {
		t.Errorf("a page in one second: %v, want a step past it", got)
	}
	// It never goes back.
	if got := nextCursor(nil, now, now.Add(time.Minute)); !got.Equal(now) {
		t.Errorf("goes back to %v", got)
	}
}

func TestGitHubRemote(t *testing.T) {
	for url, want := range map[string]string{
		"git@github.com:hanse/certrota.com.git": "hanse/certrota.com",
		"https://github.com/devmoods/ui":        "devmoods/ui",
		"https://github.com/devmoods/ui.git":    "devmoods/ui",
		"https://x-token@github.com/a/b.git":    "a/b",
		"ssh://git@github.com/a/b.git":          "a/b",
		"git@gitlab.com:a/b.git":                "",
		"https://github.com.evil.com/a/b":       "",
	} {
		w := &world{run: func(context.Context, string, string, string, ...string) (string, error) { return url + "\n", nil }}
		if got := w.github(context.Background(), "/x"); got != want {
			t.Errorf("%s: %q, want %q", url, got, want)
		}
	}
}

func TestConfig(t *testing.T) {
	t.Setenv("HAGOS_PLUGIN_CONFIG", "")
	c, err := loadConfig()
	if err != nil || c.Label != "agent" || c.SplitLabel != "agent:split" || !*c.Assigned || c.Mine || !*c.Ship || c.Poll != 60 {
		t.Errorf("defaults: %+v, %v", c, err)
	}
	t.Setenv("HAGOS_PLUGIN_CONFIG", `{"label": "go", "split_label": "Go"}`)
	if _, err := loadConfig(); err == nil {
		t.Error("the same label twice: no error")
	}
	t.Setenv("HAGOS_PLUGIN_CONFIG", `{"poll": 5}`)
	if c, _ := loadConfig(); c.Poll != 30 {
		t.Errorf("poll = %d, want at least 30", c.Poll)
	}
}

func TestDescribe(t *testing.T) {
	t.Setenv("HAGOS_PLUGIN_CONFIG", "")
	var out bytes.Buffer
	if err := run(context.Background(), newWorld(), []string{"describe"}, &out, &out); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != `{"hooks":["watch","doctor"]}` {
		t.Errorf("describe = %s", out.String())
	}
}

func TestIssueInTheQueueIsLeftAlone(t *testing.T) {
	for _, c := range []struct {
		name, queue string
		want        int
	}{
		{"typed in the repo", `[{"id":4,"task":"#5","primary":"/r/app"}]`, 0},
		{"typed with the repo", `[{"id":4,"task":"Hanse/app#5 use a map"}]`, 0},
		{"a link", `[{"id":4,"task":"https://github.com/hanse/app/issues/5"}]`, 0},
		{"from the bot plugin", `[{"id":4,"task":"https://hagos.invalid/bot/c1","args":["--label","plugin=bot","--label","bot=hanse/app#5"]}]`, 0},
		{"another issue", `[{"id":4,"task":"#5","primary":"/r/lib"},{"id":5,"task":"hanse/app#55"}]`, 1},
		{"one that could not start", `[{"id":4,"task":"hanse/app#5","failed":"no such branch"}]`, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			f.round(t, "") // the first look
			f.now = f.now.Add(time.Minute)
			f.queue = c.queue
			f.issues = []issue{issueAt("hanse/app", 5, t0.Add(-time.Hour), "hanse").labeled("agent", f.now)}

			if starts, log := f.round(t, ""); len(starts) != c.want {
				t.Errorf("starts = %+v\n%s", starts, log)
			}
		})
	}
}

func TestOurAppStartsNothing(t *testing.T) {
	made := t0.Add(30 * time.Second)
	byApp := func(is issue) issue {
		for i := range is.Timeline.Nodes {
			is.Timeline.Nodes[i].Actor = &login{"hagos-bot", "Bot"}
		}
		return is
	}
	flood := func(is issue) issue {
		for range timelineMax {
			is = is.labeledBy("x", made, "someone")
		}
		is.Timeline.Nodes = is.Timeline.Nodes[len(is.Timeline.Nodes)-timelineMax:]
		return is
	}
	own := issueAt("hanse/app", 1, made, "someone")
	own.Author.Login, own.Author.Type = "hagos-approve", "Bot"
	own.Labels.Nodes = []label{{"agent"}}

	for name, tc := range map[string]struct {
		is   issue
		want int
	}{
		"its label":               {is: byApp(issueAt("hanse/app", 1, made, "hanse").labeled("agent", made))},
		"its assignment":          {is: byApp(issueAt("hanse/app", 1, made, "hanse").assigned("hanse", made))},
		"its label, pushed out":   {is: flood(byApp(issueAt("hanse/app", 1, made, "hanse").labeled("agent", made)))},
		"its issue":               {is: own},
		"someone's label":         {is: issueAt("hanse/app", 1, made, "someone").labeledBy("agent", made, "someone"), want: 1},
		"the user hagos-bot's":    {is: issueAt("hanse/app", 1, made, "someone").labeledBy("agent", made, "hagos-bot"), want: 1},
		"its label and then your": {is: byApp(issueAt("hanse/app", 1, made, "hanse").labeled("agent", made)).labeled("agent", made), want: 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.round(t, `{"others": true}`)
			f.now = t0.Add(time.Minute)
			f.issues = []issue{tc.is}
			if starts, log := f.round(t, `{"others": true}`); len(starts) != tc.want {
				t.Errorf("starts = %v, want %d\n%s", starts, tc.want, log)
			}
		})
	}
}

func TestIssueOurAppChanged(t *testing.T) {
	f := newFake(t)
	f.round(t, "")
	f.now = t0.Add(time.Minute)
	f.issues = []issue{issueAt("hanse/app", 1, t0, "hanse").labeled("agent", t0.Add(30*time.Second)), issueAt("hanse/app", 2, t0, "hanse").labeled("agent", t0.Add(30*time.Second))}
	f.edited = map[string]string{"hanse/app#1": "hagos-bot"}

	starts, notes, log := f.roundAll(t, "")
	if len(starts) != 1 || starts[0].Start != "hanse/app#2" || len(notes) != 1 || !strings.Contains(notes[0].Body, "the GitHub App of Hagos wrote or changed https://github.com/hanse/app#1") {
		t.Fatalf("starts = %v, notes = %+v\n%s", starts, notes, log)
	}
	if starts, notes, _ := f.roundAll(t, ""); len(starts)+len(notes) != 0 {
		t.Errorf("again: starts = %v, notes = %+v", starts, notes)
	}
}

// The bot plugin let the App answer a question on the issue: that is no reason
// to leave it alone.
func TestIssueWithAnAnswerToAQuestion(t *testing.T) {
	f := newFake(t)
	f.round(t, "")
	if err := ourapp.SaidFile(stateDir()).Add("Yes."); err != nil {
		t.Fatal(err)
	}
	f.now = t0.Add(time.Minute)
	f.issues = []issue{issueAt("hanse/app", 1, t0, "hanse").labeled("agent", t0.Add(30*time.Second)), issueAt("hanse/app", 2, t0, "hanse").labeled("agent", t0.Add(30*time.Second))}
	f.appSaid = map[string]string{"hanse/app#1": ourapp.Reply("hanse", "Yes."), "hanse/app#2": ourapp.Reply("hanse", "No.")}

	starts, notes, log := f.roundAll(t, "")
	if len(starts) != 1 || starts[0].Start != "hanse/app#1" || len(notes) != 1 || !strings.Contains(notes[0].Title, "hanse/app#2") {
		t.Errorf("starts = %v, notes = %+v\n%s", starts, notes, log)
	}
}

// After a long sleep the issue's last change is old. The hour counts from
// when GitHub first did not say.
func TestWhoWroteItIsNotKnownAfterSleep(t *testing.T) {
	f := newFake(t)
	f.round(t, "")
	f.issues = []issue{issueAt("hanse/app", 1, t0, "hanse").labeled("agent", t0.Add(30*time.Second))}
	f.now = t0.Add(5 * time.Hour)
	f.threadErr = errors.New("gh: HTTP 502")
	if starts, notes, log := f.roundAll(t, ""); len(starts)+len(notes) != 0 || !strings.Contains(log, "waits: who wrote") {
		t.Fatalf("starts = %v, notes = %+v\n%s", starts, notes, log)
	}

	f.now = f.now.Add(time.Minute)
	f.threadErr = nil
	if starts, log := f.round(t, ""); len(starts) != 1 {
		t.Errorf("starts = %v\n%s", starts, log)
	}
	if st, err := loadState(); err != nil || len(st.Unknown) != 0 {
		t.Errorf("still waits: %+v, %v", st, err)
	}
}

// When GitHub does not say who wrote the texts, the issue waits, also past
// the margin of the search. After an hour you hear it.
func TestWhoWroteItIsNotKnown(t *testing.T) {
	f := newFake(t)
	f.round(t, "")
	f.now = t0.Add(time.Minute)
	f.issues = []issue{issueAt("hanse/app", 1, t0, "hanse").labeled("agent", t0.Add(30*time.Second))}
	f.threadErr = errors.New("gh: HTTP 502")
	for range 3 {
		if starts, notes, log := f.roundAll(t, ""); len(starts)+len(notes) != 0 || !strings.Contains(log, "waits: who wrote the texts there: gh: HTTP 502") {
			t.Fatalf("starts = %v, notes = %+v\n%s", starts, notes, log)
		}
		f.now = f.now.Add(15 * time.Minute)
	}

	state, err := os.ReadFile(stateFile())
	if err != nil {
		t.Fatal(err)
	}
	f.threadErr = nil
	if starts, log := f.round(t, ""); len(starts) != 1 {
		t.Errorf("GitHub answers again: starts = %v\n%s", starts, log)
	}

	if err := os.WriteFile(stateFile(), state, 0o600); err != nil {
		t.Fatal(err)
	}
	f.threadErr = errors.New("gh: HTTP 502")
	f.now = t0.Add(2 * time.Hour)
	for i, want := range []int{1, 0} {
		if starts, notes, _ := f.roundAll(t, ""); len(starts) != 0 || len(notes) != want {
			t.Errorf("after two hours, look %d: starts = %v, notes = %+v", i+1, starts, notes)
		}
	}
}
