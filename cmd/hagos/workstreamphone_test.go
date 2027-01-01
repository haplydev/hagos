package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/phone"
	"github.com/haplydev/hagos/internal/store"
	"github.com/haplydev/hagos/internal/workstream"
)

func (st *streamTest) app() *app {
	st.t.Helper()
	cfg, err := config.Load(nil)
	if err != nil {
		st.t.Fatal(err)
	}
	return &app{cfg: cfg, h: st.h}
}

// phoneGo is a go from the phone app to the plan written at seen.
func (st *streamTest) phoneGo(name string, seen time.Time) (msg string, err error) {
	st.t.Helper()
	captureStdout(st.t, func() { msg, err = st.app().phoneWorkstreamGo(name, seen) })
	return msg, err
}

func TestPhoneWorkstreamGo(t *testing.T) {
	st := newStreamTest(t)
	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "shop")
	w := st.get("vipps")

	at := time.Now().Add(-time.Hour)
	if _, err := st.phoneGo("vipps", at); err == nil {
		t.Error("a go without a plan")
	}
	if _, err := st.phoneGo("nope", at); !errors.Is(err, phone.ErrNoWorkstream) {
		t.Errorf("a name nobody has: %v", err)
	}

	st.write(w, planFile, "Shop gets a button.\nrepos: shop\n", at)
	seen, err := phoneWorkstreamPlan("vipps")
	if err != nil || seen.Status != workstream.Planning || !strings.Contains(seen.Plan, "a button") || seen.At.IsZero() {
		t.Fatalf("the plan: %+v, %v", seen, err)
	}

	// The lead writes a new plan while you read the old one.
	st.write(w, planFile, "Shop and ui change.\nrepos: shop, ui\n", at.Add(time.Minute))
	if _, err := st.phoneGo("vipps", seen.At); err == nil || !strings.Contains(err.Error(), "changed the plan") {
		t.Errorf("a go to an old plan: %v", err)
	}
	if w = st.get("vipps"); w.Status() != workstream.Planning || workstream.Names(w.Repos) != "shop" || len(st.h.prompts) != 0 {
		t.Fatalf("a refused go changed it: %+v, prompts %q", w, st.h.prompts)
	}

	seen, _ = phoneWorkstreamPlan("vipps")
	msg, err := st.phoneGo("vipps", seen.At)
	if err != nil || msg != "vipps may start work in: shop, ui." {
		t.Errorf("go: %q, %v", msg, err)
	}
	if w = st.get("vipps"); w.Status() != workstream.Active || len(st.h.prompts) != 1 || !strings.Contains(st.h.prompts[0], "The user said go") {
		t.Errorf("after go: %s, prompts %q", w.Status(), st.h.prompts)
	}

	// Two taps, or a go in a terminal just before.
	msg, err = st.phoneGo("vipps", seen.At)
	if err != nil || !strings.Contains(msg, "has your go already") || len(st.h.prompts) != 1 {
		t.Errorf("go twice: %q, %v, prompts %q", msg, err, st.h.prompts)
	}
}

// The go counts also when the lead cannot be told, and the message says so.
func TestPhoneWorkstreamGoLeadBusy(t *testing.T) {
	st := newStreamTest(t)
	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "shop")
	w := st.get("vipps")
	st.write(w, planFile, "Shop gets a button.\nrepos: shop\n", time.Now())
	st.agentStatus("working")

	seen, err := phoneWorkstreamPlan("vipps")
	if err != nil {
		t.Fatal(err)
	}
	msg, err := st.phoneGo("vipps", seen.At)
	if err != nil || !strings.Contains(msg, "The lead does not know yet: ") || !strings.Contains(msg, "still working") {
		t.Errorf("go: %q, %v", msg, err)
	}
	if w = st.get("vipps"); w.Status() != workstream.Active {
		t.Errorf("status: %s", w.Status())
	}
}

// phoneStream is the only workstream as the app gets it.
func (st *streamTest) phoneStream() phone.Workstream {
	st.t.Helper()
	got, err := st.app().phoneWorkstreams(&st.log)
	if err != nil || len(got) != 1 {
		st.t.Fatalf("workstreams: %+v, %v", got, err)
	}
	return got[0]
}

// phonePieces are the pieces of the only workstream, as "repo/name ...".
func (st *streamTest) phonePieces() string {
	st.t.Helper()
	var got []string
	for _, p := range st.phoneStream().Pieces {
		got = append(got, p.Repo+"/"+p.Name)
	}
	slices.Sort(got)
	return strings.Join(got, " ")
}

// addConfig adds text to the home config.
func (st *streamTest) addConfig(text string) {
	st.t.Helper()
	conf := filepath.Join(config.ConfigHome(), "config.toml")
	data, err := os.ReadFile(conf)
	if err != nil {
		st.t.Fatal(err)
	}
	if err := os.WriteFile(conf, append(data, "\n"+text...), 0o644); err != nil {
		st.t.Fatal(err)
	}
}

func (st *streamTest) agentStatus(status string) {
	for i := range st.h.agents {
		st.h.agents[i].AgentStatus = status
	}
}

// addWork makes a worktree called name in the repo at primary, for a task
// with labels, and gives its path.
func (st *streamTest) addWork(primary, name string, labels map[string]string) string {
	st.t.Helper()
	dir := filepath.Join(primary, ".worktrees", name)
	if _, err := git.Run(primary, "worktree", "add", "-q", "-b", "you/"+name, dir); err != nil {
		st.t.Fatal(err)
	}
	r := &git.Repo{Checkout: dir, Primary: primary, Name: filepath.Base(primary)}
	if err := writeTaskJSON(r, dir, &fleet.EventTask{Text: "do " + name, Labels: labels}); err != nil {
		st.t.Fatal(err)
	}
	return dir
}

// addPiece makes the worktree of a piece of vipps in one of the test's repos.
func (st *streamTest) addPiece(repo, name string) {
	st.t.Helper()
	st.addWork(filepath.Join(st.repos, repo), name, map[string]string{workstreamLabel: "vipps", parentLabel: "vipps"})
}

func TestPhoneWorkstreams(t *testing.T) {
	st := newStreamTest(t)
	if got, err := st.app().phoneWorkstreams(&st.log); err != nil || len(got) != 0 {
		t.Errorf("none: %v, %v", got, err)
	}

	st.must("pay with vipps "+strings.Repeat("everywhere ", 100), "-b", "vipps", "--repos", "shop,ui")
	w := st.get("vipps")
	if s := st.phoneStream(); s.Go || s.Status != "planning" || s.Waits != "the lead's plan" || len([]rune(s.Goal)) > phoneTextMax || s.Pieces == nil {
		t.Errorf("no plan yet: %+v", s)
	}

	st.write(w, planFile, "repos: shop\n", time.Now())
	if s := st.phoneStream(); !s.Go || s.LeadReturns || s.LeadCommand != "hagos --repo workstreams -b vipps" {
		t.Errorf("a plan that waits for you: %+v", s)
	}
	st.agentStatus("working")
	if st.phoneStream().Go {
		t.Error("asks for your go while the lead still writes")
	}
	st.agentStatus("blocked")
	if s := st.phoneStream(); s.Go || s.Waits != "you: the lead asks something" {
		t.Errorf("the lead asks first: %+v", s)
	}
	st.agentStatus("idle")
	st.must("go")

	// Two pieces here, one with an agent and one whose PR merged, and one on
	// another machine. Other work in the same repo is no piece.
	shop := filepath.Join(st.repos, "shop")
	st.addPiece("shop", "button")
	st.addPiece("shop", "keys")
	st.addWork(shop, "other", nil)

	button, _ := git.Find(filepath.Join(shop, ".worktrees", "button"))
	keys, _ := git.Find(filepath.Join(shop, ".worktrees", "keys"))
	st.h.add(button.Checkout, "working")

	seen := eventState{At: time.Now(), Worktrees: map[string]worktreeState{
		fleet.LocalName() + "|" + keys.Checkout: {Branch: "you/keys", PR: 7, PRURL: "https://github.com/acme/shop/pull/7", PRState: "MERGED"},
	}}
	if err := saveEventState(seen); err != nil {
		t.Fatal(err)
	}

	st.addConfig("[machines.vm-1]\ntarget = \"vm-1\"\n")
	there := piece("vipps", "ui", "icon", "idle")
	there.Pane = "w2:p1"
	fleet.SaveRows("vm-1", []fleet.ListRow{there})

	s := st.phoneStream()
	byName := map[string]phone.WorkPiece{}
	for _, p := range s.Pieces {
		byName[p.Name] = p
	}

	if len(s.Pieces) != 3 || s.Done != 1 || s.Go || strings.Join(s.Repos, " ") != "shop ui" {
		t.Errorf("active: %+v", s)
	}
	if p := byName["button"]; p.Status != "working" || p.Pane == "" || p.Repo != "shop" || p.Task != "do button" {
		t.Errorf("a piece that works: %+v", p)
	}
	if p := byName["keys"]; p.Status != "merged" || p.PRState != "merged" || p.PR != "https://github.com/acme/shop/pull/7" {
		t.Errorf("a merged piece: %+v", p)
	}
	if p := byName["icon"]; p.Pane != "w2:p1@vm-1" || p.Machine != "vm-1" {
		t.Errorf("a piece on another machine: %+v", p)
	}
}

// Pieces show also when the workstream's list has no path for their repo, as
// only another machine had it then, or when the repo is off the list now.
func TestPhoneWorkstreamsRepoNotOnList(t *testing.T) {
	st := newStreamTest(t)
	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "shop,ui", "--go")
	st.addPiece("shop", "button")
	st.addPiece("deploy", "keys")

	db, err := workstream.DB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workstream.Update(db, "vipps", func(w *workstream.Workstream) error {
		w.Repos[0].Path = ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if got := st.phonePieces(); got != "deploy/keys shop/button" {
		t.Errorf("pieces: %s", got)
	}
}

// Pieces show also when their repo is on the list but not in repos_dirs, as
// adopt can add one, and when its .git is a file.
func TestPhoneWorkstreamsRepoElsewhere(t *testing.T) {
	st := newStreamTest(t)
	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "shop", "--go")
	elsewhere, _ := filepath.EvalSymlinks(t.TempDir())
	old, split := filepath.Join(elsewhere, "old"), filepath.Join(elsewhere, "split")
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", old},
		{"-C", old, "commit", "-q", "--allow-empty", "-m", "init"},
		{"init", "-q", "-b", "main", "--separate-git-dir", filepath.Join(elsewhere, "split.git"), split},
		{"-C", split, "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		if _, err := git.Run(elsewhere, args...); err != nil {
			t.Fatal(err)
		}
	}

	st.must("adopt", st.addWork(old, "api", nil))
	st.addConfig("[repos.split]\npath = \"" + split + "\"\n")
	st.addWork(split, "docs", map[string]string{workstreamLabel: "vipps", parentLabel: "vipps"})

	if got := st.phonePieces(); got != "old/api split/docs" {
		t.Errorf("pieces: %s", got)
	}
}

// A piece that is gone on another machine is only in the event log, which grows
// while the app looks.
func TestPhoneWorkstreamsFollowLog(t *testing.T) {
	st := newStreamTest(t)
	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "shop,ui", "--go")

	now := time.Now()
	log := func(at time.Time, typ, worktree, stream string, pr int) {
		t.Helper()
		ev := pluginEvent{ID: fmt.Sprintf("%d-%s%d", at.UnixNano(), typ, pr), Type: typ, Machine: "vm-1", Repo: "acme/ui", Worktree: worktree,
			Task: &fleet.EventTask{Text: "do " + worktree, Labels: map[string]string{workstreamLabel: stream}}}
		if pr != 0 {
			ev.PR = &eventPR{Number: pr, URL: fmt.Sprintf("https://github.com/acme/ui/pull/%d", pr)}
		}
		if !logEvent(ev) {
			t.Fatalf("the %s event is not in the log", typ)
		}
	}
	look := func() string {
		t.Helper()
		var got []string
		for _, p := range st.phoneStream().Pieces {
			got = append(got, strings.TrimSpace(p.Name+"@"+p.Machine+" "+p.Status+" "+strings.TrimPrefix(p.PR, "https://github.com/acme/ui/pull/")+" "+p.Task))
		}
		return strings.Join(got, ", ")
	}

	if got := look(); got != "" {
		t.Errorf("nothing in the log: %q", got)
	}

	log(now.Add(time.Second), "started", "icon", "vipps", 0)
	log(now.Add(time.Second), "started", "other", "login", 0)
	if got := look(); got != "icon@vm-1 removed  do icon" {
		t.Errorf("started: %q", got)
	}

	log(now.Add(5*time.Second), "merged", "icon", "vipps", 8)
	if got := look(); got != "icon@vm-1 merged 8 do icon" {
		t.Errorf("merged: %q", got)
	}

	// Its time is from before the merge, but it came in the log after it.
	log(now.Add(3*time.Second), "closed", "icon", "vipps", 7)
	for range 2 {
		if got := look(); got != "icon@vm-1 merged 8 do icon" {
			t.Errorf("a late event: %q", got)
		}
	}

	st.must("end", "vipps", "--force")
	if got, err := st.app().phoneWorkstreams(&st.log); err != nil || len(got) != 0 || st.log.events != nil {
		t.Errorf("ended: %v, %v, and it keeps %d events", got, err, len(st.log.events))
	}
}

// A piece can have its order from a workstream that ended, so what it waits for
// was merged before this one started.
func TestPhoneWorkstreamsOldOrder(t *testing.T) {
	st := newStreamTest(t)
	merged := time.Now().Add(-time.Hour)
	if !logEvent(pluginEvent{ID: fmt.Sprintf("%d-a", merged.UnixNano()), Type: "merged", Machine: "vm-1", Repo: "acme/ui", Worktree: "icon", PR: &eventPR{Number: 8}}) {
		t.Fatal("the event is not in the log")
	}

	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "shop,ui", "--go")
	st.addPiece("shop", "button")
	waits := func(read time.Time) string {
		t.Helper()
		order := &mergeOrder{Read: read.UnixNano(), After: []afterPiece{{Piece: "icon@vm-1 (ui)", State: afterMerged, Machine: "vm-1", Repo: "ui", GitHub: "acme/ui", Worktree: "icon"}}}
		if err := giveMergeOrder(filepath.Join(st.repos, "shop", ".worktrees", "button"), order); err != nil {
			t.Fatal(err)
		}

		for _, p := range st.phoneStream().Pieces {
			if p.Name == "button" {
				return p.Waits
			}
		}
		t.Fatal("no piece button")
		return ""
	}

	if got := waits(merged.Add(-time.Minute)); got != "" {
		t.Errorf("merged after the order was given, but it waits: %q", got)
	}
	if got := waits(merged.Add(time.Minute)); got != "its merge waits until icon@vm-1 (ui) is merged" {
		t.Errorf("merged before the order was given: %q", got)
	}
}

// Each look reads only the rows that came since the last one.
func TestPieceLog(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var log pieceLog
	look := func(since int64) string {
		t.Helper()
		evs, err := log.after(since)
		if err != nil {
			t.Fatal(err)
		}
		return eventTypes(evs)
	}
	emitEvent(pluginEvent{ID: "1000-a", Type: "started", Worktree: "a"})
	emitEvent(pluginEvent{ID: "2000-a", Type: "done", Worktree: "a"})

	if got := look(0); got != "started:a done:a" {
		t.Errorf("the first look: %q", got)
	}

	db, err := store.Default()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE events SET event = '{"id":"1-x","type":"read_again"}'`); err != nil {
		t.Fatal(err)
	}
	old, _ := log.after(0)
	emitEvent(pluginEvent{ID: "3000-a", Type: "merged", Worktree: "a"})
	emitEvent(pluginEvent{ID: "1500-a", Type: "pr", Worktree: "a"})
	if got := look(0); got != "started:a pr:a done:a merged:a" {
		t.Errorf("two new ones, the last with an older time: %q", got)
	}
	if got := eventTypes(old); got != "started:a done:a" {
		t.Errorf("the list from before changed: %q", got)
	}

	// Another time, or no workstream for a while: it reads from the start.
	if got := look(2500); got != "merged:a" {
		t.Errorf("after another time: %q", got)
	}
	log.forget()
	if got := look(2500); got != "merged:a" {
		t.Errorf("after forget: %q", got)
	}
}

// BenchmarkPieceLog looks at a log of 10,000 events, about 30 days of it, with
// one new event for each look.
func BenchmarkPieceLog(b *testing.B) {
	for name, look := range map[string]func() func() ([]pluginEvent, error){
		"whole log": func() func() ([]pluginEvent, error) {
			return func() ([]pluginEvent, error) { return readEventLog(0) }
		},
		"new rows": func() func() ([]pluginEvent, error) {
			var log pieceLog
			return func() ([]pluginEvent, error) { return log.after(0) }
		},
	} {
		b.Run(name, func(b *testing.B) {
			b.Setenv("XDG_STATE_HOME", b.TempDir())
			db, err := eventLogDB()
			if err != nil {
				b.Fatal(err)
			}
			n := 0
			add := func(tx *sql.Tx) error {
				n++
				id := fmt.Sprintf("%d-a", n)
				data, err := json.Marshal(pluginEvent{ID: id, Type: "done", Machine: "here", Repo: "acme/shop", Worktree: "button",
					Task: &fleet.EventTask{Kind: "prompt", Text: strings.Repeat("make the button blue ", 60)}})
				if err != nil {
					return err
				}
				return insertEvent(tx, id, data)
			}
			if err := store.Tx(db, func(tx *sql.Tx) error {
				for range 10_000 {
					if err := add(tx); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				b.Fatal(err)
			}
			read := look()
			if _, err := read(); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()

			for b.Loop() {
				b.StopTimer()
				if err := store.Tx(db, add); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()

				if evs, err := read(); err != nil || len(evs) != n {
					b.Fatalf("%d events, want %d: %v", len(evs), n, err)
				}
			}
		})
	}
}

func TestStreamOf(t *testing.T) {
	for _, tt := range []struct {
		labels map[string]string
		name   string
		lead   bool
	}{
		{nil, "", false},
		{map[string]string{workstreamLabel: "vipps", parentLabel: "vipps"}, "vipps", false},
		{map[string]string{workstreamLeadLabel: "vipps"}, "vipps", true},
	} {
		if name, lead := streamOf(&fleet.EventTask{Labels: tt.labels}); name != tt.name || lead != tt.lead {
			t.Errorf("%v: %q %v", tt.labels, name, lead)
		}
	}
}

// phoneRepos is the app's list for goal: "[x] shop: why" for each repo.
func (st *streamTest) phoneRepos(goal string) string {
	st.t.Helper()
	repos, err := st.app().phoneStreamRepos(goal)
	if err != nil {
		st.t.Fatal(err)
	}

	var lines []string
	for _, r := range repos {
		mark := map[bool]string{true: "x", false: " "}[r.Ticked]
		lines = append(lines, fmt.Sprintf("[%s] %s: %s", mark, r.Name, r.Why))
	}
	return strings.Join(lines, "\n")
}

// A workstream started from the app, and what the next list learns from it.
func TestPhoneStreamStart(t *testing.T) {
	st := newStreamTest(t)
	const goal = "-n share the login of shop and deploy"
	if got, want := st.phoneRepos(goal), "[x] shop: named in the goal\n[x] deploy: named in the goal\n[ ] ui: "; got != want {
		t.Fatalf("the list:\n%s\nwant:\n%s", got, want)
	}

	path := func(name string) string { return filepath.Join(st.repos, name) }
	args, started, err := st.app().phoneStreamStart(goal, []string{path("shop"), path("ui")}, []string{path("deploy")})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"workstream", "--repos", path("shop") + "," + path("ui")}; !slices.Equal(args, want) {
		t.Fatalf("args %q, want %q", args, want)
	}

	// The command the app's job runs, with the goal after "--" as it is.
	st.must(append(args[1:], "-b", "login", "--", goal)...)
	w := st.get("login")
	if w.Goal != goal || workstream.Names(w.Repos) != "shop, ui" || w.Status() != workstream.Planning {
		t.Fatalf("started: %+v", w)
	}

	started("login")
	started("login") // twice changes nothing
	if w = st.get("login"); workstream.Names(w.Dropped) != "deploy" || workstream.Names(w.Repos) != "shop, ui" {
		t.Errorf("dropped %q of %q, want deploy", workstream.Names(w.Dropped), workstream.Names(w.Repos))
	}
	if got := st.phoneRepos("make the shop faster"); !strings.Contains(got, "[ ] deploy: not used in ") || !strings.Contains(got, "[x] ui: with shop in ") {
		t.Errorf("the next list:\n%s", got)
	}
}

// A repo that came on the list before Hagos noted what you left out stays.
func TestPhoneStreamStartLeftThenAdded(t *testing.T) {
	st := newStreamTest(t)
	deploy := filepath.Join(st.repos, "deploy")
	_, started, err := st.app().phoneStreamStart("a new login", []string{filepath.Join(st.repos, "shop")}, []string{deploy, "/gone"})
	if err != nil {
		t.Fatal(err)
	}

	st.must("a new login", "-b", "login", "--repos", "shop,deploy")
	started("login")
	if w := st.get("login"); workstream.Names(w.Repos) != "shop, deploy" || len(w.Dropped) != 0 {
		t.Errorf("repos %q, dropped %q", workstream.Names(w.Repos), workstream.Names(w.Dropped))
	}
}

func TestPhoneStreamStartRefuses(t *testing.T) {
	st := newStreamTest(t)
	shop := filepath.Join(st.repos, "shop")
	comma := filepath.Join(st.repos, "a,b")
	if _, err := git.Run(st.repos, "init", "-q", comma); err != nil {
		t.Fatal(err)
	}
	refused := func(want, goal string, paths ...string) {
		t.Helper()
		if args, _, err := st.app().phoneStreamStart(goal, paths, nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q in %q: %q, %v; want %q", goal, paths, args, err, want)
		}
	}

	refused("is one word", "pause", shop)
	refused("pick at least one repo", "a new login")
	refused("has no repo /etc now", "a new login", shop, "/etc")
	refused("has no repo shop now", "a new login", "shop")
	refused("has a comma", "a new login", comma)
	refused("has no repo", "a new login", config.LeadsRepo())

	st.must("another goal", "--repos", "shop")
	st.addConfig("[machines.local]\nmax_agents = 1\n")
	refused("Try again when there is room", "a new login", shop)
}

// phoneList is the app's list for the workstream vipps: "[x] shop: why" for
// each repo, with its open work instead of the reason.
func (st *streamTest) phoneList() string {
	st.t.Helper()
	repos, err := st.app().phoneListRepos("vipps")
	if err != nil {
		st.t.Fatal(err)
	}

	var lines []string
	for _, r := range repos {
		mark := map[bool]string{true: "x", false: " "}[r.Ticked]
		lines = append(lines, fmt.Sprintf("[%s] %s: %s", mark, r.Name, config.FirstNonEmpty(r.Open, r.Why)))
	}
	return strings.Join(lines, "\n")
}

// phoneChange changes the repos of vipps from the app.
func (st *streamTest) phoneChange(add, remove []string) (msg string, err error) {
	st.t.Helper()
	captureStdout(st.t, func() { msg, err = st.app().phoneListChange("vipps", add, remove) })
	return msg, err
}

func TestPhoneListRepos(t *testing.T) {
	st := newStreamTest(t)
	st.packageJSON("ui", `{"name":"@acme/ui"}`)
	st.packageJSON("shop", `{"dependencies":{"@acme/ui":"^2.0.0"}}`)
	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "deploy,shop", "--go")
	st.addPiece("shop", "button")

	// Its own goal and list are no reason, and ticked is what is on the list.
	if got, want := st.phoneList(), "[x] deploy: \n[x] shop: button (shop)\n[ ] ui: shop uses it"; got != want {
		t.Errorf("the list:\n%s\nwant:\n%s", got, want)
	}

	// Taken off, and one that only another machine has.
	st.must("rm", "deploy")
	st.change("vipps", func(w *workstream.Workstream) { w.Add(workstream.Repo{Name: "far"}) })
	want := "[x] shop: button (shop)\n[x] far: not in the repos of this machine\n[ ] ui: shop uses it\n[ ] deploy: left out of this workstream before"
	if got := st.phoneList(); got != want {
		t.Errorf("then:\n%s\nwant:\n%s", got, want)
	}

	if _, err := st.app().phoneListRepos("nope"); !errors.Is(err, phone.ErrNoWorkstream) {
		t.Errorf("a name nobody has: %v", err)
	}
}

func TestPhoneListChange(t *testing.T) {
	st := newStreamTest(t)
	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "shop,deploy", "--go")
	path := func(name string) string { return filepath.Join(st.repos, name) }
	list := func(want string) {
		t.Helper()
		if got := workstream.Names(st.get("vipps").Repos); got != want {
			t.Errorf("the list is %q, want %q", got, want)
		}
	}
	refused := func(want string, add, remove []string) {
		t.Helper()
		if msg, err := st.phoneChange(add, remove); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("add %q, remove %q: %q, %v; want %q", add, remove, msg, err, want)
		}
	}

	// All or nothing.
	st.rows = []fleet.ListRow{piece("vipps", "deploy", "roll-out", "idle")}
	refused("open work in deploy: roll-out (deploy)", []string{path("ui")}, []string{path("deploy")})
	refused("has no repo /etc now", []string{path("ui"), "/etc"}, nil)
	refused("both to add and to take off", []string{path("ui")}, []string{path("ui")})
	refused("at least one repo must stay", nil, []string{path("shop"), path("deploy")})
	list("shop, deploy")
	if len(st.h.prompts) != 0 {
		t.Fatalf("told the lead of nothing: %q", st.h.prompts)
	}

	// One change is one message to the lead.
	st.rows = nil
	msg, err := st.phoneChange([]string{path("ui")}, []string{path("deploy")})
	if err != nil || msg != "Repos: shop, ui." {
		t.Fatalf("%q, %v", msg, err)
	}
	list("shop, ui")
	want := "wvipps:p1: The user added ui to the repos of this workstream. The user took deploy off the repos of this workstream: start no work there."
	if !slices.Equal(st.h.prompts, []string{want}) {
		t.Errorf("told the lead %q, want %q", st.h.prompts, want)
	}
	if len(st.told) != 0 {
		t.Errorf("your own change gave a notification: %q", st.told)
	}

	// The same again, as after an answer that got lost.
	if msg, err := st.phoneChange([]string{path("ui")}, []string{path("deploy")}); err != nil || !strings.Contains(msg, "Nothing to change") {
		t.Errorf("twice: %q, %v", msg, err)
	}
	if len(st.h.prompts) != 1 {
		t.Errorf("told the lead twice: %q", st.h.prompts)
	}

	st.must("end")
	refused("has ended", []string{path("deploy")}, nil)
}

// A repo only another machine has can go off the list, and come back. The
// same for one outside repos_dirs, as long as it is there.
func TestPhoneListChangeElsewhere(t *testing.T) {
	st := newStreamTest(t)
	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "shop", "--go")
	st.change("vipps", func(w *workstream.Workstream) { w.Add(workstream.Repo{Name: "far", GitHub: "acme/far"}) })

	if _, err := st.phoneChange(nil, []string{"far"}); err != nil {
		t.Fatal(err)
	}
	if got := st.phoneList(); !strings.Contains(got, "[ ] far: left out") {
		t.Errorf("the list:\n%s", got)
	}
	if _, err := st.phoneChange([]string{"far"}, nil); err != nil {
		t.Fatal(err)
	}
	if w := st.get("vipps"); workstream.Names(w.Repos) != "shop, far" || w.Repos[1].GitHub != "acme/far" || len(w.Dropped) != 0 {
		t.Errorf("repos %+v, dropped %+v", w.Repos, w.Dropped)
	}

	outside := filepath.Join(t.TempDir(), "outside")
	if _, err := git.Run(st.repos, "init", "-q", outside); err != nil {
		t.Fatal(err)
	}
	st.change("vipps", func(w *workstream.Workstream) { w.Add(workstream.Repo{Name: "outside", Path: outside}) })
	for _, change := range [][2][]string{{nil, {outside}}, {{outside}, nil}, {nil, {outside}}} {
		if msg, err := st.phoneChange(change[0], change[1]); err != nil || strings.Contains(msg, "Nothing to change") {
			t.Fatalf("add %q, remove %q: %q, %v", change[0], change[1], msg, err)
		}
	}
	if got := st.phoneList(); !strings.Contains(got, "[ ] outside: left out") {
		t.Errorf("the list:\n%s", got)
	}

	if err := os.RemoveAll(outside); err != nil {
		t.Fatal(err)
	}
	if got := st.phoneList(); strings.Contains(got, "outside") {
		t.Errorf("a repo that is gone is on the list:\n%s", got)
	}
	if _, err := st.phoneChange([]string{outside}, nil); err == nil || !strings.Contains(err.Error(), "has no repo") {
		t.Errorf("added a repo that is gone: %v", err)
	}
}

// A repo known by its name only is not lost when it is swapped for one here
// with the same name, and is in the list once when it is cloned here later.
func TestPhoneListChangeSameName(t *testing.T) {
	st := newStreamTest(t)
	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "shop", "--go")
	st.change("vipps", func(w *workstream.Workstream) { w.Repos = []workstream.Repo{{Name: "ui"}} })
	ui := filepath.Join(st.repos, "ui")

	msg, err := st.phoneChange([]string{ui}, []string{"ui"})
	if err != nil || msg != "Repos: ui." {
		t.Fatalf("%q, %v", msg, err)
	}
	if w := st.get("vipps"); len(w.Repos) != 1 || w.Repos[0].Path != ui || len(w.Dropped) != 0 {
		t.Errorf("repos %+v, dropped %+v", w.Repos, w.Dropped)
	}
	if want := "wvipps:p1: The user changed which ui is in the repos of this workstream. Now it is: " + ui + "."; !slices.Equal(st.h.prompts, []string{want}) {
		t.Errorf("told the lead %q, want %q", st.h.prompts, want)
	}

	// And back, with a change of another repo in the same message.
	st.change("vipps", func(w *workstream.Workstream) { w.Dropped = []workstream.Repo{{Name: "ui"}} })
	st.h.prompts = nil
	if msg, err := st.phoneChange([]string{"ui", filepath.Join(st.repos, "shop")}, []string{ui}); err != nil || msg != "Repos: ui, shop." {
		t.Fatalf("back: %q, %v", msg, err)
	}
	if want := "wvipps:p1: The user added shop to the repos of this workstream. The user changed which ui is in the repos of this workstream. Now it is: one on another machine."; !slices.Equal(st.h.prompts, []string{want}) {
		t.Errorf("back: told the lead %q, want %q", st.h.prompts, want)
	}

	// Two here with the same name: one more, and then one less.
	other := filepath.Join(st.repos, "other", "ui")
	if _, err := git.Run(st.repos, "init", "-q", other); err != nil {
		t.Fatal(err)
	}
	st.change("vipps", func(w *workstream.Workstream) { w.Repos = []workstream.Repo{{Name: "ui", Path: ui}} })
	for _, tt := range []struct {
		add, remove []string
		want        string
	}{
		{[]string{other}, nil, ui + ", " + other},
		{nil, []string{ui}, other},
	} {
		st.h.prompts = nil
		if _, err := st.phoneChange(tt.add, tt.remove); err != nil {
			t.Fatal(err)
		}
		if want := "wvipps:p1: The user changed which ui is in the repos of this workstream. Now it is: " + tt.want + "."; !slices.Equal(st.h.prompts, []string{want}) {
			t.Errorf("add %q, remove %q: told the lead %q, want %q", tt.add, tt.remove, st.h.prompts, want)
		}
	}

	st.change("vipps", func(w *workstream.Workstream) { w.Dropped = []workstream.Repo{{Name: "deploy"}} })
	if got := st.phoneList(); strings.Count(got, "deploy: left out") != 1 {
		t.Errorf("the list:\n%s", got)
	}
}

// Before your go the plan has a list too, and go would put a repo back.
func TestPhoneListChangePlanning(t *testing.T) {
	st := newStreamTest(t)
	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "shop,deploy")
	st.write(st.get("vipps"), planFile, "All change.\nrepos: shop, deploy\n", time.Now())
	deploy := []string{filepath.Join(st.repos, "deploy")}

	st.agentStatus("working")
	msg, err := st.phoneChange(nil, deploy)
	if err != nil || !strings.Contains(msg, "The lead does not know yet") || !strings.Contains(msg, "The plan still has deploy, so your go puts it back") {
		t.Errorf("a lead that works: %q, %v", msg, err)
	}
	if out := st.must("add", "deploy"); strings.Contains(out, "puts it back") {
		t.Errorf("add: %s", out)
	}
	if out := st.must("rm", "deploy"); !strings.Contains(out, "puts it back") {
		t.Errorf("rm in the terminal: %s", out)
	}

	st.agentStatus("idle")
	st.must("add", "deploy")
	st.h.prompts = nil
	if msg, err := st.phoneChange(nil, deploy); err != nil || msg != "Repos: shop." {
		t.Errorf("a lead that waits: %q, %v", msg, err)
	}
	if len(st.h.prompts) != 1 || !strings.Contains(st.h.prompts[0], `its "repos:" line`) {
		t.Errorf("told the lead %q", st.h.prompts)
	}

	// Paused before your go: the plan still counts.
	st.must("pause")
	st.h.prompts = nil
	if _, err := st.phoneChange(deploy, nil); err != nil {
		t.Fatal(err)
	}
	if len(st.h.prompts) != 1 || !strings.Contains(st.h.prompts[0], `its "repos:" line`) {
		t.Errorf("paused: told the lead %q", st.h.prompts)
	}
}
