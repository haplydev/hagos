package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/sent"
	"github.com/haplydev/hagos/internal/testgit"
	"github.com/haplydev/hagos/internal/usage"
	"github.com/haplydev/hagos/internal/workstream"
)

// streamMux is a Herdr that opens worktrees and starts agents in them.
type streamMux struct {
	variantsMux
	envs     map[string]map[string]string // by tab label, of the last start
	startErr error
	closeErr error // a tab does not close
}

func (m *streamMux) Here() string { return "" }

func (m *streamMux) WorktreeOpen(_, path, _ string) (*mux.Opened, error) {
	id := "w" + filepath.Base(path)
	if !slices.ContainsFunc(m.wss, func(w mux.Workspace) bool { return w.WorkspaceID == id }) {
		m.add(path, "")
	}
	o := &mux.Opened{}
	o.Workspace.WorkspaceID = id
	return o, nil
}

func (m *streamMux) TabCreate(ws, _, label string, env map[string]string) (*mux.Opened, error) {
	if m.envs == nil {
		m.envs = map[string]map[string]string{}
	}
	m.envs[label] = env
	o := &mux.Opened{}
	o.Tab.TabID, o.RootPane.PaneID = ws+":t1", ws+":p1"
	return o, nil
}

func (m *streamMux) TabClose(id string) error {
	if m.closeErr != nil {
		return m.closeErr
	}
	m.agents = slices.DeleteFunc(m.agents, func(ag mux.Agent) bool { return ag.TabID == id })
	return nil
}

func (m *streamMux) AgentStart(_, kind, pane string, _ []string) (bool, error) {
	if m.startErr != nil {
		return false, m.startErr
	}
	ws, _, _ := strings.Cut(pane, ":")
	m.agents = append(m.agents, mux.Agent{Kind: kind, PaneID: pane, TabID: ws + ":t1", WorkspaceID: ws, AgentStatus: "idle"})
	return false, nil
}

// streamTest is a machine with the repos shop, deploy and ui, and the work
// that rows has.
type streamTest struct {
	t     *testing.T
	h     *streamMux
	rows  []fleet.ListRow
	told  []string // notifications
	repos string   // the folder they are in
	log   pieceLog // the phone app's, kept between looks
}

func newStreamTest(t *testing.T) *streamTest {
	t.Helper()
	fanoutEnv(t)
	gitTestEnv(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", testgit.Path)
	for _, k := range []string{workstreamEnv, worktreeRepoEnv, "HAGOS_BACKEND"} {
		t.Setenv(k, "")
	}
	t.Setenv("HAGOS_MACHINES", "[]")
	repos, _ := filepath.EvalSymlinks(t.TempDir())
	st := &streamTest{t: t, h: &streamMux{}, repos: repos}

	conf := filepath.Join(config.ConfigHome(), "config.toml")
	if err := os.MkdirAll(filepath.Dir(conf), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(conf, []byte("repos_dirs = ["+strconvQuote(repos)+"]\nbranch_prefix = \"you/\"\nmax_children = 2\nautonomy = \"pr\"\nauto_ship = true\n"), 0o644)
	testgit.Copy(t, "streams", repos, func(repos string) {
		for _, name := range []string{"shop", "deploy", "ui"} {
			dir := filepath.Join(repos, name)
			for _, args := range [][]string{{"init", "-q", "-b", "main", dir}, {"-C", dir, "commit", "-q", "--allow-empty", "-m", "the first of " + name}, {"-C", dir, "remote", "add", "origin", "git@github.com:acme/" + name + ".git"}} {
				if _, err := git.Run(repos, args...); err != nil {
					t.Fatal(err)
				}
			}
		}
	})

	oldRows, oldQuick, oldNotify, oldStart := rowsOf, quickRows, workstreamNotify, detachStart
	detachStart = func(j startJob) error {
		_, err := st.h.AgentStart(j.Name, j.Kind, j.Pane, j.Args)
		return err
	}
	rowsOf = func(*app) ([]fleet.ListRow, []string, error) { return st.rows, nil, nil }
	quickRows = func(*app) ([]fleet.ListRow, error) { return st.rows, nil }
	workstreamNotify = func(title, body, _ string) { st.told = append(st.told, title+": "+body) }
	t.Cleanup(func() { rowsOf, quickRows, workstreamNotify, detachStart = oldRows, oldQuick, oldNotify, oldStart })
	return st
}

func strconvQuote(s string) string { data, _ := json.Marshal(s); return string(data) }

// run is hagos workstream with args.
func (st *streamTest) run(args ...string) (string, error) {
	st.t.Helper()
	o := startOptions(st.t, append([]string{"ws"}, args...)...)
	cfg, err := config.Load(nil)
	if err != nil {
		st.t.Fatal(err)
	}
	out := captureStdout(st.t, func() { err = (&app{o: o, cfg: cfg, h: st.h}).workstreamCmd(o.args[1:]) })
	return out, err
}

func (st *streamTest) must(args ...string) string {
	st.t.Helper()
	out, err := st.run(args...)
	if err != nil {
		st.t.Fatalf("hagos ws %q: %v\n%s", args, err, out)
	}
	return out
}

func (st *streamTest) refused(want string, args ...string) {
	st.t.Helper()
	out, err := st.run(args...)
	if err == nil || !strings.Contains(err.Error(), want) {
		st.t.Errorf("hagos ws %q: %v, want an error with %q\n%s", args, err, want, out)
	}
}

func (st *streamTest) get(name string) workstream.Workstream {
	st.t.Helper()
	db, err := workstream.DB()
	if err != nil {
		st.t.Fatal(err)
	}
	w, err := workstream.Get(db, name)
	if err != nil {
		st.t.Fatal(err)
	}
	return w
}

// asLead runs f with the env the lead's agent got when it started.
func (st *streamTest) asLead(f func()) {
	st.t.Helper()
	env := st.h.envs["claude"]
	if env[workstreamEnv] == "" {
		st.t.Fatalf("the lead's tab does not say it leads: %v", env)
	}
	old := map[string]string{}
	for k, v := range env {
		old[k] = os.Getenv(k)
		os.Setenv(k, v)
	}
	defer func() {
		for k, v := range old {
			os.Setenv(k, v)
		}
	}()
	f()
}

// start is a start the lead makes, up to where the work would begin.
func (st *streamTest) start(argv ...string) (o options, queued bool, err error) {
	st.t.Helper()
	argv, err = childArgs(argv, startOptions(st.t, argv...))
	if err != nil {
		return o, false, err
	}
	o = startOptions(st.t, argv...)
	cfg, _ := config.Load(nil)
	a := &app{o: o, cfg: cfg, h: st.h}
	if err := a.checkChildren(argv); err != nil {
		return o, false, err
	}
	r, err := pickRepo(cfg, o.repo, Task{})
	if err != nil {
		return o, false, err
	}
	captureStdout(st.t, func() { _, queued, err = a.pieceGate(argv, r.Name, r.Primary) })
	return o, queued, err
}

func (st *streamTest) write(w workstream.Workstream, name, text string, at time.Time) {
	st.t.Helper()
	if err := git.WriteIn(w.Lead, name, []byte(text), 0o644); err != nil {
		st.t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(w.Lead, name), at, at); err != nil {
		st.t.Fatal(err)
	}
}

func piece(ws, repo, name, status string) fleet.ListRow {
	return fleet.ListRow{Name: name, Repo: repo, Status: status, IsWorktree: true, Path: "/x/" + name, CostUSD: 1.5,
		Task: &fleet.EventTask{Text: "do " + name, Labels: map[string]string{workstreamLabel: ws, parentLabel: ws}}}
}

func TestWorkstreamStart(t *testing.T) {
	st := newStreamTest(t)
	const goal = "Customers can pay with Vipps in the shop"

	// A dry run makes nothing.
	out := st.must("-n", goal, "--repos", "shop")
	if !strings.Contains(out, "customers-can-pay-with-vipps-in") || config.DirExists(config.LeadsRepo()) {
		t.Errorf("dry run (made the repo: %v):\n%s", config.DirExists(config.LeadsRepo()), out)
	}

	out = st.must(goal, "--repos", "shop,deploy", "-c", "autonomy=draft")
	w := st.get("customers-can-pay-with-vipps-in")
	if w.Goal != goal || w.Status() != workstream.Planning || workstream.Names(w.Repos) != "shop, deploy" || w.Autonomy != "draft" || w.MaxPieces != 2 || w.Repos[0].GitHub != "acme/shop" {
		t.Errorf("saved: %+v", w)
	}
	if !strings.Contains(out, "nothing before you say go") {
		t.Errorf("output:\n%s", out)
	}
	task := readTaskJSON(w.Lead)
	if task == nil || task.Labels[workstreamLeadLabel] != w.Name || task.Text != goal {
		t.Errorf("task: %+v", task)
	}
	env := st.h.envs["claude"]
	if env[workstreamEnv] != w.Name || env[autonomyEnv] != "draft" || env["HAGOS_WORKTREE"] != w.Name {
		t.Errorf("env: %v", env)
	}
	if _, ok := st.h.envs["shell"][workstreamEnv]; ok && st.h.envs["shell"][agentEnvVar] != "" {
		t.Error("the shell tab next to the lead counts as the lead")
	}

	// It may read the repos, and only read.
	settings, _ := os.ReadFile(filepath.Join(w.Lead, leadSettingsFile))
	if !strings.Contains(string(settings), `"Read(/`+filepath.Join(st.repos, "ui")+`/**)"`) || strings.Contains(string(settings), "Edit") || !strings.Contains(string(settings), `"Read(//**/.env)"`) || !json.Valid(settings) {
		t.Errorf("settings: %s", settings)
	}

	// Its prompt: the goal, then the note, which asks for no PR or review.
	text := st.leadPrompt(w)
	for _, want := range []string{goal + "\n\nYou are the lead of the workstream " + w.Name, "shop (" + filepath.Join(st.repos, "shop") + ")", "hagos workstream go", "At most 2 are open"} {
		if !strings.Contains(text, want) {
			t.Errorf("prompt lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "hagos ship") {
		t.Errorf("a lead has nothing to ship:\n%s", text)
	}

	// The same goal again is another workstream, with a name of its own.
	st.must(goal, "--repos", "ui")
	if w2 := st.get(w.Name + "-2"); w2.Lead == w.Lead || workstream.Names(w2.Repos) != "ui" || w2.Autonomy != "" {
		t.Errorf("second: %+v", w2)
	}
	if env := st.h.envs["claude"]; env[autonomyEnv] != "" {
		t.Errorf("the pieces follow their repo, but the lead has autonomy %q for them", env[autonomyEnv])
	}
	st.refused("is taken", goal, "-b", w.Name)

	// The leads' repo is not one to work in.
	cfg, _ := config.Load(nil)
	if slices.ContainsFunc(config.WorkRepos(cfg), func(kr config.KnownRepo) bool { return config.IsLeadsRepo(kr.Path) }) ||
		!slices.ContainsFunc(config.KnownRepos(cfg), func(kr config.KnownRepo) bool { return config.IsLeadsRepo(kr.Path) }) {
		t.Error("the leads' repo must be known, and not be offered for work")
	}
	st.refused("no repo called workstreams", goal, "--repos", "workstreams")
	r, _ := git.Find(config.LeadsRepo())
	if err := (&app{r: r, cfg: cfg, o: startOptions(t, "--repo", "workstreams", "do it")}).onlyLeads(); err == nil {
		t.Error("work can start in the leads' repo")
	}
	if err := (&app{r: r, cfg: cfg, o: startOptions(t, "--repo", "workstreams", "-b", w.Name, "go on")}).onlyLeads(); err != nil {
		t.Errorf("a lead cannot start again: %v", err)
	}
}

// A start that fails halfway leaves nothing: no row, folder, branch or
// workspace, and the name is free again.
func TestWorkstreamStartFails(t *testing.T) {
	st := newStreamTest(t)
	st.h.startErr = errors.New("no such agent")

	out, err := st.run("move the login to the new service", "-b", "login", "--repos", "shop")
	if !errors.Is(err, st.h.startErr) || strings.Contains(err.Error(), "is left at") {
		t.Fatalf("%v\n%s", err, out)
	}
	db, _ := workstream.DB()
	if _, err := workstream.Get(db, "login"); !errors.Is(err, workstream.ErrNotFound) {
		t.Errorf("the row is left: %v", err)
	}
	r, _ := git.Find(config.LeadsRepo())
	if wts, _ := r.Worktrees(); len(wts) != 1 {
		t.Errorf("worktrees left: %+v", wts)
	}
	if out, _ := git.Run(r.Primary, "branch", "--list", "you/login"); out != "" {
		t.Errorf("the branch is left: %s", out)
	}
	if !slices.Contains(st.h.closed, "wlogin") {
		t.Errorf("the workspace is left: %q", st.h.closed)
	}

	st.h.startErr, st.h.wss = nil, nil
	st.must("move the login to the new service", "-b", "login", "--repos", "shop")
}

func TestWorkstreamStartRefuses(t *testing.T) {
	st := newStreamTest(t)
	st.refused("no workstream command", "shwo")
	st.refused("no workstream command", "shwo", "login")
	st.refused("no repo called nope", "a new thing", "--repos", "shop,nope")
	st.refused("--repos a,b", "a new thing", "--go")
	st.refused("does not take --here", "a new thing", "--here")
	st.refused("--repos", "a new thing", "--repo", "shop")
	st.refused("runs on this machine", "a new thing", "--on", "vm-1")
	st.refused("max_children = 0", "a new thing", "--repos", "shop", "-c", "max_children=0")
	st.refused("does not take --go", "list", "--go")
	st.refused("no workstreams now", "show")

	t.Setenv(agentEnvVar, "1")
	t.Setenv("HAGOS_WORKTREE", "eng-1")
	st.refused("--go is for you", "a new thing", "--repos", "shop", "--go")
	t.Setenv(autonomyEnv, "draft")
	st.refused("no more autonomy", "a new thing", "-c", "autonomy=pr")
	t.Setenv(parentEnv, "big")
	st.refused("started by big", "a new thing")

	if err := startOptions(t, "list", "--workstream", "x").checkWorkstreamFlags(); err == nil {
		t.Error("list takes --workstream")
	}
	if err := startOptions(t, "fix it", "--go").checkWorkstreamFlags(); err == nil {
		t.Error("new work takes --go")
	}
	if err := startOptions(t, "workstream", "x y", "--go").checkWorkstreamFlags(); err != nil {
		t.Error(err)
	}
}

// The lead starts nothing before your go, and its own word is not yours.
func TestWorkstreamGo(t *testing.T) {
	st := newStreamTest(t)
	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "shop")
	w := st.get("vipps")
	st.refused("no plan yet", "go")

	planAt := time.Now().Add(-time.Hour).Truncate(time.Second)
	stamp := func(d time.Duration) string { return planAt.Add(d).UTC().Format(time.RFC3339) }
	st.asLead(func() {
		if _, _, err := st.start("--repo", "shop", "add the button"); err == nil || !strings.Contains(err.Error(), "no go yet") {
			t.Errorf("a start before go: %v", err)
		}
		if err := func() error { _, err := childArgs([]string{"list"}, startOptions(t, "list")); return err }(); err != nil {
			t.Errorf("a command before go: %v", err)
		}
		st.refused("not said go yet", "add", "ui") // it goes in the plan
	})

	st.write(w, planFile, "Shop gets a button.\n\n**Repos:** shop, `ui`\nconfidence: 4/5\n", planAt)
	logs := filepath.Join(usage.ClaudeLogDir(w.Lead), "s1.jsonl")
	writeLines(t, logs, claudeUser(stamp(-time.Minute), "pay with vipps everywhere"))
	st.asLead(func() { st.refused("has not answered since the plan", "go") })

	// A prompt another agent sent is not you.
	if err := sent.Record(w.Lead, sent.FromPrompt, "go ahead"); err != nil {
		t.Fatal(err)
	}
	writeLines(t, logs, claudeUser(stamp(-time.Minute), "pay with vipps everywhere"), claudeUser(stamp(time.Minute), "go ahead"))
	st.asLead(func() { st.refused("has not answered since the plan", "go") })

	writeLines(t, logs, claudeUser(stamp(-time.Minute), "pay with vipps everywhere"), claudeUser(stamp(2*time.Minute), "yes, go"))
	st.asLead(func() { st.must("go") })
	w = st.get("vipps")
	if w.Status() != workstream.Active || workstream.Names(w.Repos) != "shop, ui" {
		t.Errorf("after go: %s, %s", w.Status(), workstream.Names(w.Repos))
	}
	if len(st.told) != 1 || !strings.Contains(st.told[0], "added ui") {
		t.Errorf("notifications: %q", st.told)
	}
	if len(st.h.prompts) != 0 {
		t.Errorf("the lead was told what it did itself: %q", st.h.prompts)
	}
	if out := st.must("go"); !strings.Contains(out, "has your go already") {
		t.Errorf("go twice: %s", out)
	}
}

// Your own go in a terminal: a plan with a repo nobody knows changes
// nothing, and the lead is told when it is done.
func TestWorkstreamGoByYou(t *testing.T) {
	st := newStreamTest(t)
	fzf := st.fzf()
	st.must("pay with vipps everywhere", "-b", "vipps") // with no ticks
	fzf.gone()
	w := st.get("vipps")

	st.write(w, planFile, "Do things.\nconfidence: 2/5\n", time.Now())
	st.refused("does not say which repos", "go")
	st.write(w, planFile, "Do things.\nrepos: shop, nope\n", time.Now())
	st.refused("no repo called nope", "go", "vipps")
	if w = st.get("vipps"); w.Status() != workstream.Planning || len(w.Repos) != 0 {
		t.Fatalf("a go that failed changed it: %+v", w)
	}

	st.write(w, planFile, "Do things.\nrepos: shop\n", time.Now())
	st.must("go")
	if len(st.h.prompts) != 1 || !strings.HasPrefix(st.h.prompts[0], "wvipps:p1: The user said go") || len(st.told) != 0 {
		t.Errorf("prompts %q, notifications %q", st.h.prompts, st.told)
	}
	// The lead runs it too, to be sure. It wrote the plan after your last
	// prompt, but your go is there.
	st.asLead(func() {
		if out := st.must("go"); !strings.Contains(out, "has your go already") {
			t.Errorf("the lead after your go:\n%s", out)
		}
	})
}

func TestWorkstreamPieces(t *testing.T) {
	st := newStreamTest(t)
	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "shop,deploy", "--go")
	if w := st.get("vipps"); w.Status() != workstream.Active {
		t.Fatalf("--go: %s", w.Status())
	}

	st.asLead(func() {
		if _, _, err := st.start("add the button"); err == nil || !strings.Contains(err.Error(), "say which repo") {
			t.Errorf("no repo: %v", err)
		}
		if _, _, err := st.start("--repo", "shop", "--here", "add it"); err == nil || !strings.Contains(err.Error(), "--here") {
			t.Errorf("--here: %v", err)
		}
		if _, _, err := st.start("--repo", "ui", "add it"); err == nil || !strings.Contains(err.Error(), "hagos workstream add ui") {
			t.Errorf("a repo that is not on the list: %v", err)
		}

		o, queued, err := st.start("--repo", "shop", "add the button")
		if err != nil || queued {
			t.Fatalf("the first piece: queued %v, %v", queued, err)
		}
		if o.labels[workstreamLabel] != "vipps" || o.labels[parentLabel] != "vipps" || o.labels[parentRepoLabel] != "hagos/workstreams" || o.args[0] != "add the button" {
			t.Errorf("piece: %+v", o)
		}
		if _, set := o.set["autonomy"]; set {
			t.Errorf("the piece does not follow its repo's autonomy: %v", o.set)
		}
		var info streamInfo
		if err := json.Unmarshal([]byte(o.streamInfo), &info); err != nil || info.Goal != "pay with vipps everywhere" || len(info.Repos) != 2 || strings.Contains(o.streamInfo, st.repos) {
			t.Errorf("what it is told: %s, %v", o.streamInfo, err)
		}

		// Over the limit it waits in the queue, also with --now.
		st.rows = []fleet.ListRow{piece("vipps", "shop", "a", "working"), piece("vipps", "deploy", "b", "idle"), piece("other", "deploy", "c", "working")}
		if _, queued, err := st.start("--now", "--repo", "shop", "one more"); err != nil || !queued {
			t.Fatalf("over the limit: queued %v, %v", queued, err)
		}
	})
	q := testQueue(t)
	if len(q.Items) != 1 || q.Items[0].labels()[workstreamLabel] != "vipps" || q.Items[0].Repo != "shop" {
		t.Fatalf("queue: %+v", q.Items)
	}

	// The queue holds it while there is no room or a pause, and not after.
	waits := func(it *queueItem) string { return (&pieceRoom{a: &app{h: st.h}}).waits(it) }
	if why := waits(q.Items[0]); !strings.Contains(why, "has 2 pieces open, and may have 2") {
		t.Errorf("waits: %q", why)
	}
	merged := piece("vipps", "shop", "a", "idle")
	merged.PR = &fleet.ListPR{URL: "https://github.com/acme/shop/pull/1", State: "merged"}
	st.rows[0] = merged
	if why := waits(q.Items[0]); why != "" {
		t.Errorf("a merged piece takes room: %q", why)
	}
	st.must("pause")
	st.must("pause") // twice is fine
	if why := waits(q.Items[0]); !strings.Contains(why, "is paused") {
		t.Errorf("paused: %q", why)
	}
	st.asLead(func() {
		if _, _, err := st.start("--repo", "shop", "one more"); err == nil || !strings.Contains(err.Error(), "paused") {
			t.Errorf("a start while paused: %v", err)
		}
		st.refused("has not answered since the pause", "resume")
	})
	st.must("resume")
	if out := st.must("resume"); !strings.Contains(out, "is not paused") {
		t.Errorf("resume twice: %s", out)
	}
	if why := waits(&queueItem{Labels: map[string]string{workstreamLabel: "mine-own-label"}}); why != "" {
		t.Errorf("a label that is no workstream waits: %q", why)
	}
}

// The watch service leaves such a piece in the queue, says why, and starts
// the work behind it.
func TestQueueRunnerHoldsPieces(t *testing.T) {
	st := newStreamTest(t)
	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "shop", "--go")
	st.must("pause")
	state := os.Getenv("XDG_STATE_HOME")
	log := fakeStarts(t)
	t.Setenv("XDG_STATE_HOME", state)
	_ = updateQueue(func(q *queueState) {
		q.Last = 2
		q.Items = []*queueItem{
			{ID: 1, Repo: "shop", Task: "piece", Args: []string{"--label=workstream=vipps", "--", "piece"}},
			{ID: 2, Repo: "shop", Task: "other", Args: []string{"--", "other"}},
		}
	})

	captureStdout(t, func() { (&queueRunner{a: &app{h: agentsMux{}}}).startNext() })
	q := testQueue(t)
	if len(q.Items) != 1 || q.Items[0].ID != 1 || !strings.Contains(q.Items[0].Waits, "vipps is paused") {
		data, _ := os.ReadFile(log)
		t.Errorf("queue: %+v\nstarted: %s", q.Items, data)
	}
}

func TestWorkstreamRepos(t *testing.T) {
	st := newStreamTest(t)
	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "shop", "--go")

	st.must("add", "ui", "deploy")
	if out := st.must("add", "ui"); !strings.Contains(out, "already") {
		t.Errorf("add twice: %s", out)
	}
	if len(st.told) != 0 || len(st.h.prompts) != 1 || !strings.Contains(st.h.prompts[0], "ui, deploy") {
		t.Errorf("your own add: notifications %q, prompts %q", st.told, st.h.prompts)
	}
	st.refused("no repo called nope", "add", "nope")

	st.rows = []fleet.ListRow{piece("vipps", "deploy", "roll-out", "idle")}
	st.refused("open work in deploy: roll-out (deploy)", "rm", "ui", "deploy")
	if names := workstream.Names(st.get("vipps").Repos); names != "shop, ui, deploy" {
		t.Errorf("a refused rm changed the list: %s", names)
	}
	st.must("rm", "ui")
	st.refused("not on the list", "rm", "ui")

	st.asLead(func() { st.must("add", "ui") })
	if len(st.told) != 1 {
		t.Errorf("the lead's add: %q", st.told)
	}
	// Another agent changes nothing.
	t.Setenv(agentEnvVar, "1")
	t.Setenv("HAGOS_WORKTREE", "eng-1")
	st.refused("only you or the workstream's lead", "add", "ui")
	st.must("list")
}

func TestWorkstreamAdopt(t *testing.T) {
	st := newStreamTest(t)
	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "shop", "--go")
	primary := filepath.Join(st.repos, "ui")
	wt := filepath.Join(primary, ".worktrees", "eng-1")
	if _, err := git.Run(primary, "worktree", "add", "-q", "-b", "you/eng-1", wt); err != nil {
		t.Fatal(err)
	}
	taskWithLabel(t, wt, "team", "web")
	st.h.add(wt, "idle")

	st.asLead(func() { st.refused("hagos workstream add ui", "adopt", "eng-1") })
	if task := readTaskJSON(wt); task.Labels[workstreamLabel] != "" {
		t.Errorf("a refused adopt changed it: %v", task.Labels)
	}

	st.must("adopt", "eng-1")
	labels := readTaskJSON(wt).Labels
	if labels[workstreamLabel] != "vipps" || labels[parentLabel] != "vipps" || labels["team"] != "web" {
		t.Errorf("labels: %v", labels)
	}
	if names := workstream.Names(st.get("vipps").Repos); names != "shop, ui" {
		t.Errorf("repos: %s", names)
	}
	if info := readStream(wt); info == nil || info.Goal != "pay with vipps everywhere" {
		t.Errorf("what it knows: %+v", info)
	}
	if len(st.h.prompts) != 2 || !strings.Contains(st.h.prompts[0], reportFile) || !strings.HasPrefix(st.h.prompts[1], "wvipps") {
		t.Errorf("prompts: %q", st.h.prompts)
	}
	if out := st.must("adopt", "eng-1"); !strings.Contains(out, "already") || len(st.h.prompts) != 2 {
		t.Errorf("adopt twice: %s %q", out, st.h.prompts)
	}

	// It keeps its repo's autonomy (pr), as the workstream has no lower one.
	// Its agent started before the adopt, and still may start no agents now.
	if cfg, err := config.Load(&git.Repo{Checkout: wt, Primary: primary, Name: "ui"}); err != nil || cfg.AutonomyLevel() != "pr" {
		t.Errorf("autonomy: %s, %v", cfg.AutonomyLevel(), err)
	}
	saved, _ := git.ReadIn(wt, taskJSONFile)
	t.Run("its agent starts no agents", func(t *testing.T) {
		t.Setenv(agentEnvVar, "1")
		t.Setenv("HAGOS_WORKTREE", "eng-1")
		t.Setenv(worktreeRepoEnv, git.OwnerName(primary))
		t.Setenv(parentEnv, "")
		argv := []string{"--repo", "shop", "more work"}
		start := func() error { _, err := childArgs(argv, startOptions(t, argv...)); return err }

		for _, dir := range []string{wt, filepath.Join(st.repos, "shop"), t.TempDir()} {
			t.Chdir(dir)
			if err := start(); err == nil || !strings.Contains(err.Error(), "a piece of the workstream vipps") {
				t.Errorf("a start from %s: %v", dir, err)
			}
		}
		st.refused("a piece of the workstream vipps", "another goal for all")

		// The same folder name in another repo is other work.
		t.Setenv(worktreeRepoEnv, "acme/other")
		if err := start(); err != nil {
			t.Errorf("another repo's eng-1: %v", err)
		}
		t.Setenv(worktreeRepoEnv, git.OwnerName(primary))

		// So is a label of your own that names no workstream.
		taskWithLabel(t, wt, workstreamLabel, "mine-own-label")
		if err := start(); err != nil {
			t.Errorf("a label of your own: %v", err)
		}
		taskWithLabel(t, wt, workstreamLabel, "vipps")

		// And once the workstream ended.
		db, _ := workstream.DB()
		end := func(at time.Time) {
			if _, err := workstream.Update(db, "vipps", func(w *workstream.Workstream) error { w.Ended = at; return nil }); err != nil {
				t.Fatal(err)
			}
		}
		end(time.Now())
		if err := start(); err != nil {
			t.Errorf("after the end: %v", err)
		}
		end(time.Time{})
	})
	if err := git.WriteIn(wt, taskJSONFile, saved, 0o644); err != nil {
		t.Fatal(err)
	}
	// An agent that starts there again is still a piece.
	task := Task{Kind: "prompt", Notes: "go on", Labels: map[string]string{"team": "db"}}
	carryStream(&task, wt)
	if task.Labels[workstreamLabel] != "vipps" || task.Labels[parentLabel] != "vipps" || task.Labels["team"] != "db" || task.Stream == nil {
		t.Errorf("started again: %+v", task)
	}
	lead := Task{}
	carryStream(&lead, st.get("vipps").Lead)
	if lead.Labels[workstreamLeadLabel] != "vipps" || lead.Stream == nil || !lead.Stream.Lead {
		t.Errorf("a lead started again: %+v", lead)
	}
	if p := lead.Prompt(config.Default(), nil, nil); !strings.Contains(p, "Read `.hagos/workstream.md`") || !strings.Contains(p, "pay with vipps everywhere") || strings.Contains(p, "in advance") {
		t.Errorf("a lead started again is told:\n%s", p)
	}

	st.must("fix the search", "-b", "search", "--repos", "shop")
	st.refused("is in the workstream vipps", "adopt", "eng-1", "--workstream", "search")
	st.refused("the lead of a workstream", "adopt", "vipps", "--workstream", "search")
	st.refused("more than one workstream: vipps, search", "pause")
}

// worktree makes the worktree name in repo, with an idle agent.
func (st *streamTest) worktree(repo, name string) string {
	st.t.Helper()
	wt := filepath.Join(st.repos, repo, ".worktrees", name)
	st.git(repo, "worktree", "add", "-q", "-b", "you/"+name, wt)
	st.h.add(wt, "idle")
	return wt
}

// leadPrompt is what the lead of w was told at its start.
func (st *streamTest) leadPrompt(w workstream.Workstream) string {
	st.t.Helper()
	prompts, _ := filepath.Glob(filepath.Join(w.Lead, ".hagos", "prompt-*.md"))
	if len(prompts) != 1 {
		st.t.Fatalf("prompts: %q", prompts)
	}
	data, err := os.ReadFile(prompts[0])
	if err != nil {
		st.t.Fatal(err)
	}
	return string(data)
}

// --from makes work that runs already the first piece of a new workstream.
func TestWorkstreamFrom(t *testing.T) {
	st := newStreamTest(t)
	wt := st.worktree("ui", "eng-1")
	taskWithLabel(t, wt, "team", "web")

	// A dry run says so, and changes nothing.
	out := st.must("-n", "pay with vipps everywhere", "--repos", "shop", "--from", "eng-1")
	if !strings.Contains(out, "from       eng-1 (ui)") || !strings.Contains(out, "ui, shop") {
		t.Errorf("dry run:\n%s", out)
	}
	if task := readTaskJSON(wt); task.Labels[workstreamLabel] != "" || len(st.h.prompts) != 0 {
		t.Errorf("a dry run took the work: %v %q", task.Labels, st.h.prompts)
	}

	out = st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "shop", "--from", "eng-1", "-c", "autonomy=draft")
	w := st.get("vipps")
	if workstream.Names(w.Repos) != "ui, shop" || w.Status() != workstream.Planning {
		t.Errorf("saved: %+v", w)
	}
	labels := readTaskJSON(wt).Labels
	if labels[workstreamLabel] != "vipps" || labels[parentLabel] != "vipps" || labels["team"] != "web" {
		t.Errorf("labels: %v", labels)
	}
	if info := readStream(wt); info == nil || info.Goal != "pay with vipps everywhere" || len(info.Repos) != 2 {
		t.Errorf("what the piece knows: %+v", info)
	}
	if !strings.Contains(out, "eng-1 (ui) is in vipps now") || !strings.Contains(out, "autonomy is draft for eng-1") {
		t.Errorf("output:\n%s", out)
	}

	// The lead has it in its first prompt, so only the piece gets a new one.
	if text := st.leadPrompt(w); !strings.Contains(text, "One piece runs already, from before this workstream: eng-1 (ui), in "+wt) {
		t.Errorf("the lead is told:\n%s", text)
	}
	if len(st.h.prompts) != 1 || !strings.HasPrefix(st.h.prompts[0], "weng-1") || !strings.Contains(st.h.prompts[0], reportFile) {
		t.Errorf("prompts: %q", st.h.prompts)
	}

	st.refused("eng-1 is in the workstream vipps", "another goal", "--from", "eng-1")
	st.must("another goal", "-b", "other", "--repos", "shop")
	if text := st.leadPrompt(st.get("other")); strings.Contains(text, "runs already") {
		t.Errorf("a lead without --from is told of a piece:\n%s", text)
	}
}

// The repo of the work is ticked in the list, and stays when you untick it.
func TestWorkstreamFromInTheList(t *testing.T) {
	st := newStreamTest(t)
	st.worktree("ui", "eng-1")
	old := interactive
	interactive = func() bool { return false }
	t.Cleanup(func() { interactive = old })

	out := st.must("a new thing with ui and shop", "-b", "new", "--from", "eng-1")
	if !strings.Contains(out, "takes ui: eng-1 is in it\n") || !strings.Contains(out, "takes shop: named in the goal") {
		t.Errorf("the list:\n%s", out)
	}
	if w := st.get("new"); workstream.Names(w.Repos) != "ui, shop" {
		t.Errorf("repos: %+v", w.Repos)
	}

	interactive = func() bool { return true }
	st.worktree("ui", "eng-2")
	st.fzf() // ticks nothing
	st.must("something else", "-b", "else", "--from", "eng-2")
	if w := st.get("else"); workstream.Names(w.Repos) != "ui" || workstream.Names(w.Dropped) != "shop" {
		t.Errorf("with its tick taken away: %+v, dropped %+v", w.Repos, w.Dropped)
	}
}

func TestWorkstreamFromRefuses(t *testing.T) {
	st := newStreamTest(t)
	wt := st.worktree("ui", "eng-1")
	child := st.worktree("ui", "eng-2")
	taskWithLabel(t, child, parentLabel, "big")

	st.refused("say what the goal of the whole is", "--from", "eng-1")
	st.refused("does not take --from", "list", "--from", "eng-1")
	st.refused("no agent or worktree matches", "a new thing", "--repos", "shop", "--from", "nope")
	st.refused("the main checkout of ui", "a new thing", "--repos", "shop", "--from", filepath.Join(st.repos, "ui"))
	st.refused("only work on this machine", "a new thing", "--repos", "shop", "--from", "eng-1@vm-1")
	st.refused("a child of big", "a new thing", "--repos", "shop", "--from", "eng-2")
	if config.DirExists(config.LeadsRepo()) {
		t.Error("a refused start made the folder for leads")
	}

	if err := startOptions(t, "do it", "--from", "eng-1").checkWorkstreamFlags(); err == nil {
		t.Error("other commands take --from")
	}
	if _, err := parseArgs([]string{"ws", "a new thing", "--from="}); err == nil {
		t.Error("an empty --from is dropped without a word")
	}

	// A lead that cannot start leaves the work as it was.
	st.h.startErr = errors.New("no such agent")
	st.refused("no such agent", "a new thing", "-b", "new", "--repos", "shop", "--from", "eng-1", "-c", "autonomy=draft")
	if task := readTaskJSON(wt); (task != nil && task.Labels[workstreamLabel] != "") || readStream(wt) != nil || len(st.h.prompts) != 0 {
		t.Errorf("the work changed: %+v %q", task, st.h.prompts)
	}
}

// When only the last step fails the lead runs, and the error has the command
// that does the rest.
func TestWorkstreamFromHalfway(t *testing.T) {
	st := newStreamTest(t)
	wt := st.worktree("ui", "eng-1")
	inTheWay := filepath.Join(wt, streamFile) // a folder, so the file cannot be written
	if err := os.MkdirAll(filepath.Join(inTheWay, "x"), 0o755); err != nil {
		t.Fatal(err)
	}

	st.refused("Try again: hagos workstream adopt '"+wt+"' --workstream new", "a new thing", "-b", "new", "--repos", "shop", "--from", "eng-1")
	if task := readTaskJSON(wt); task != nil && task.Labels[workstreamLabel] != "" {
		t.Errorf("it counts as a piece, but does not know it: %v", task.Labels)
	}

	if err := os.RemoveAll(inTheWay); err != nil {
		t.Fatal(err)
	}
	st.must("adopt", wt, "--workstream", "new")
	if labels := readTaskJSON(wt).Labels; labels[workstreamLabel] != "new" || readStream(wt) == nil {
		t.Errorf("after the second try: %v", labels)
	}
}

// An agent may not adopt, so it is told to ask you.
func TestWorkstreamFromHalfwayByItsAgent(t *testing.T) {
	st := newStreamTest(t)
	wt := st.worktree("ui", "eng-1")
	if err := os.MkdirAll(filepath.Join(wt, streamFile, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(agentEnvVar, "1")
	t.Setenv("HAGOS_WORKTREE", "eng-1")

	st.refused("Ask the user to run: hagos workstream adopt '"+wt+"' --workstream new", "a new thing", "-b", "new", "--repos", "shop", "--from", "eng-1")
}

// The repo of the work may be outside repos_dirs, so not in the list. It
// still says where to work.
func TestWorkstreamFromOutsideReposDirs(t *testing.T) {
	st := newStreamTest(t)
	old := interactive
	interactive = func() bool { return false }
	t.Cleanup(func() { interactive = old })

	outside, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	primary := filepath.Join(outside, "tools")
	wt := filepath.Join(primary, ".worktrees", "eng-9")
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", primary},
		{"-C", primary, "commit", "-q", "--allow-empty", "-m", "init"},
		{"-C", primary, "worktree", "add", "-q", "-b", "you/eng-9", wt},
	} {
		if _, err := git.Run(outside, args...); err != nil {
			t.Fatal(err)
		}
	}
	st.h.add(wt, "idle")

	out := st.must("a new thing", "-b", "new", "--from", "eng-9")
	if w := st.get("new"); workstream.Names(w.Repos) != "tools" || !strings.Contains(out, "takes tools: eng-9 is in it\n") {
		t.Errorf("repos %+v, output:\n%s", w.Repos, out)
	}

	// The lead may read the work, and its plan may name the repo.
	w := st.get("new")
	settings, err := os.ReadFile(filepath.Join(w.Lead, leadSettingsFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(settings), `"Read(/`+primary+`/**)"`) {
		t.Errorf("settings: %s", settings)
	}

	st.write(w, planFile, "Do it.\n\nrepos: tools, shop\nconfidence: 4/5\n", time.Now())
	st.must("go")
	if w := st.get("new"); workstream.Names(w.Repos) != "tools, shop" || w.Status() != workstream.Active {
		t.Errorf("after go: %s, %+v", w.Status(), w.Repos)
	}
}

// An agent may give its own work, which it then reads about in the output,
// and no other work.
func TestWorkstreamFromByItsAgent(t *testing.T) {
	st := newStreamTest(t)
	wt := st.worktree("ui", "eng-1")
	st.worktree("ui", "eng-2")
	t.Setenv(agentEnvVar, "1")
	t.Setenv("HAGOS_WORKTREE", "eng-1")
	t.Setenv(worktreeRepoEnv, git.OwnerName(filepath.Join(st.repos, "ui")))

	st.refused("only its own work (eng-1)", "a new thing", "--repos", "shop", "--from", "eng-2")

	t.Setenv(worktreeRepoEnv, "acme/other")
	st.refused("only its own work (eng-1)", "a new thing", "--repos", "shop", "--from", "eng-1")

	t.Setenv(worktreeRepoEnv, git.OwnerName(filepath.Join(st.repos, "ui")))
	out := st.must("a new thing", "-b", "new", "--repos", "shop", "--from", "eng-1")
	if !strings.Contains(out, "This work is one piece of the workstream new") || strings.Contains(out, "does not know") || len(st.h.prompts) != 0 {
		t.Errorf("prompts %q, output:\n%s", st.h.prompts, out)
	}
	if labels := readTaskJSON(wt).Labels; labels[workstreamLabel] != "new" {
		t.Errorf("labels: %v", labels)
	}
}

// Work in a repo outside repos_dirs can be adopted too, as Herdr shows it.
// Its agent starts no agents either.
func TestWorkstreamAdoptOutsideReposDirs(t *testing.T) {
	st := newStreamTest(t)
	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "shop", "--go")

	outside, _ := filepath.EvalSymlinks(t.TempDir())
	primary := filepath.Join(outside, "tools")
	wt := filepath.Join(primary, ".worktrees", "eng-9")
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", primary},
		{"-C", primary, "commit", "-q", "--allow-empty", "-m", "init"},
		{"-C", primary, "worktree", "add", "-q", "-b", "you/eng-9", wt},
	} {
		if _, err := git.Run(outside, args...); err != nil {
			t.Fatal(err)
		}
	}
	st.h.add(wt, "idle")

	// Another machine has a repo with this name, so the list has it already,
	// without a path here.
	db, err := workstream.DB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workstream.Update(db, "vipps", func(w *workstream.Workstream) error {
		w.Add(workstream.Repo{Name: "tools"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	st.must("adopt", "eng-9")
	if repos := st.get("vipps").Repos; len(repos) != 2 || repos[1].Path != primary {
		t.Errorf("repos: %+v", repos)
	}

	t.Setenv(agentEnvVar, "1")
	t.Setenv("HAGOS_WORKTREE", "eng-9")
	argv := []string{"--repo", "shop", "more work"}
	for _, repo := range []string{git.OwnerName(primary), ""} { // "": an agent an older Hagos started
		t.Setenv(worktreeRepoEnv, repo)

		for _, dir := range []string{wt, t.TempDir()} {
			t.Chdir(dir)
			if _, err := childArgs(argv, startOptions(t, argv...)); err == nil || !strings.Contains(err.Error(), "a piece of the workstream vipps") {
				t.Errorf("a start from %s with repo %q: %v", dir, repo, err)
			}
		}
	}
}

// Adopted work gets the workstream's autonomy when that is lower.
func TestWorkstreamAdoptAutonomy(t *testing.T) {
	st := newStreamTest(t)
	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "ui", "--go", "-c", "autonomy=draft")
	primary := filepath.Join(st.repos, "ui")
	wt := filepath.Join(primary, ".worktrees", "eng-1")
	if _, err := git.Run(primary, "worktree", "add", "-q", "-b", "you/eng-1", wt); err != nil {
		t.Fatal(err)
	}

	if out := st.must("adopt", "eng-1"); !strings.Contains(out, "autonomy is draft for eng-1") {
		t.Errorf("output:\n%s", out)
	}
	cfg, err := config.Load(&git.Repo{Checkout: wt, Primary: primary, Name: "ui"})
	if err != nil || cfg.AutonomyLevel() != "draft" {
		t.Errorf("autonomy: %s, %v", cfg.AutonomyLevel(), err)
	}
}

// Pieces the queue starts on another machine count at once, before the hub
// has seen them there, and the queue looks at the work once per pass.
func TestPieceRoomElsewhere(t *testing.T) {
	st := newStreamTest(t)
	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "shop", "--go")
	looks := 0
	quickRows = func(*app) ([]fleet.ListRow, error) { looks++; return st.rows, nil }
	item := &queueItem{Repo: "shop", Args: []string{"--label=workstream=vipps", "--", "x"}}
	vm := fleet.Machine{Name: "vm-1"}
	onVM := func(name string) fleet.ListRow {
		r := piece("vipps", "shop", name, "working")
		r.Machine = "vm-1"
		return r
	}
	cfg := config.Config{Machines: map[string]config.MachineConfig{"vm-1": {Target: "vm-1"}}}
	room := &pieceRoom{a: &app{h: st.h, cfg: cfg}}
	waits := func(when, want string) {
		t.Helper()
		if why := room.waits(item); (want == "") != (why == "") || !strings.Contains(why, want) {
			t.Errorf("%s: waits %q, want %q", when, why, want)
		}
	}

	for range 3 {
		waits("nothing runs", "")
	}
	if looks != 1 {
		t.Errorf("looked %d times in one pass", looks)
	}

	room.start(item, vm)
	waits("one started", "")
	room.start(item, vm)
	waits("two started", "2 pieces open, and may have 2 (max_children): 2 just started")

	// Each new row is one of the starts, and is not counted twice.
	st.rows = []fleet.ListRow{onVM("a")}
	room.newPass()
	waits("the first shows", "vipps has 2 pieces open")
	room.newPass()
	waits("the first still shows", "vipps has 2 pieces open")
	st.rows = []fleet.ListRow{onVM("a"), onVM("b")}
	room.newPass()
	waits("both show", "vipps has 2 pieces open")
	if len(room.started) != 0 {
		t.Errorf("still counts the starts: %+v", room.started)
	}
	st.rows = nil
	room.newPass()
	waits("both are gone", "")

	// A machine that went offline sends no rows: its piece counts, however
	// long ago it started. Rows without the piece end that, also when they
	// are the same rows as before.
	room.start(item, vm)
	waits("a third", "")
	room.start(item, vm)
	for i := range room.started {
		room.started[i].at = time.Now().Add(-time.Hour)
	}
	old := time.Now().Add(-2 * time.Hour)
	fleet.SaveRows("vm-1", nil)
	if err := os.Chtimes(fleet.RowsCachePath("vm-1"), old, old); err != nil {
		t.Fatal(err)
	}
	waits("offline since", "vipps has 2 pieces open")

	sameRows := filepath.Join(t.TempDir(), "ssh")
	line, _ := json.Marshal(fleet.NodeEvent{Protocol: fleet.ProtocolVersion, Rows: &[]fleet.ListRow{}})
	if err := os.WriteFile(sameRows, []byte("#!/bin/sh\nwhile echo '"+string(line)+"'; do sleep 0.1; done\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HAGOS_SSH", sameRows)

	watch := fleet.NewWatch()
	t.Cleanup(watch.Stop)
	watch.Sync([]fleet.Machine{{Name: "vm-1", Target: "vm-1"}})

	rowsNewer := func(when string) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if fi, err := os.Stat(fleet.RowsCachePath("vm-1")); err == nil && fi.ModTime().After(old.Add(time.Minute)) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: the time of the rows did not change", when)
			}
		}
	}

	rowsNewer("the first rows")
	if err := os.Chtimes(fleet.RowsCachePath("vm-1"), old, old); err != nil {
		t.Fatal(err)
	}
	rowsNewer("the same rows again")

	watch.Stop()
	waits("back, without them", "")

	// A machine that is taken out of the fleet has no pieces.
	room.start(item, vm)
	waits("one more", "")
	room.start(item, vm)
	room.a.cfg.Machines = nil
	waits("the machine is gone", "")
}

// A piece that waited in the queue is told of the repos that came meanwhile.
func TestQueuedPieceFreshRepos(t *testing.T) {
	st := newStreamTest(t)
	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "shop", "--go")
	info, _ := json.Marshal(pieceStream(st.get("vipps")))
	it := &queueItem{Args: []string{"--workstream-info=" + string(info), "--label=workstream=vipps", "--", "x"}}
	st.must("add", "ui")

	args := it.freshStream()
	if !strings.Contains(args[0], "acme/ui") || !slices.Equal(args[1:], it.Args[1:]) {
		t.Errorf("args: %q", args)
	}
	if strings.Contains(it.Args[0], "acme/ui") {
		t.Error("the item itself changed")
	}
	other := &queueItem{Args: []string{"--", "x"}}
	if got := other.freshStream(); !slices.Equal(got, other.Args) {
		t.Errorf("other work: %q", got)
	}
}

func TestWorkstreamEnd(t *testing.T) {
	st := newStreamTest(t)
	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "shop", "--go")
	w := st.get("vipps")
	st.write(w, workstreamFile, "We use the old API first.\n", time.Now())
	if err := os.WriteFile(filepath.Join(w.Lead, "sketch.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	// destroy and gc leave the lead alone.
	cfg, _ := config.Load(nil)
	a := &app{cfg: cfg, h: st.h, o: options{force: true}}
	if err := a.destroy([]string{w.Lead}); err == nil || !strings.Contains(err.Error(), "hagos workstream end vipps") {
		t.Errorf("destroy: %v", err)
	}
	os.Remove(filepath.Join(w.Lead, "sketch.md"))
	agents := st.h.agents
	st.h.agents = nil
	var remove, keep []gcItem
	captureStdout(t, func() { remove, keep = (&app{cfg: cfg, h: st.h}).gcPlan(gcScope{}) })
	if len(remove) != 0 || len(keep) != 1 || !strings.Contains(keep[0].reason, "leads the workstream vipps") {
		t.Errorf("gc: removes %+v, keeps %+v", remove, keep)
	}
	st.h.agents = agents
	os.WriteFile(filepath.Join(w.Lead, "sketch.md"), []byte("x"), 0o644)

	st.rows = []fleet.ListRow{piece("vipps", "shop", "button", "working")}
	st.refused("open work: button (shop)", "end")
	st.asLead(func() { st.refused("for the user to say", "end", "--force") })
	if w = st.get("vipps"); w.Status() != workstream.Active || !config.DirExists(w.Lead) {
		t.Fatalf("a refused end changed it: %+v", w)
	}

	out := st.must("end", "vipps", "--force")
	w = st.get("vipps")
	if w.Status() != workstream.Ended || len(w.Pieces) != 1 || config.DirExists(w.Lead) || !strings.Contains(out, "Goes on without it: button (shop)") {
		t.Errorf("ended: %+v\n%s", w, out)
	}
	if out := st.must("end", "vipps"); !strings.Contains(out, "already") {
		t.Errorf("end twice: %s", out)
	}
	st.refused("has ended", "go", "vipps")

	// Its notes are in the archive, and show finds them there.
	if out := st.must("show", "vipps"); !strings.Contains(out, "We use the old API first.") || !strings.Contains(out, "button") {
		t.Errorf("show:\n%s", out)
	}
	if out := st.must("list"); strings.Contains(out, "vipps") {
		t.Errorf("list has one that ended:\n%s", out)
	}
	if out := st.must("list", "--all"); !strings.Contains(out, "vipps") {
		t.Errorf("list --all:\n%s", out)
	}
	// What was still open goes on, also from the queue.
	if why := (&pieceRoom{a: a}).waits(&queueItem{Args: []string{"--label=workstream=vipps", "--", "x"}}); why != "" {
		t.Errorf("a queued piece waits for a workstream that ended: %q", why)
	}
}

func TestFindPieces(t *testing.T) {
	t.Setenv("HAGOS_MACHINE", "mac")
	w := workstream.Workstream{Name: "vipps", Repos: []workstream.Repo{{Name: "shop", GitHub: "acme/shop"}}}
	labels := map[string]string{workstreamLabel: "vipps"}
	task := &fleet.EventTask{Text: "x", Labels: labels}
	open := piece("vipps", "shop", "live", "idle")
	open.PR = &fleet.ListPR{URL: "u/1", State: "open"}
	busy := piece("vipps", "shop", "more", "working") // still at it after the merge
	busy.PR = &fleet.ListPR{URL: "u/2", State: "merged"}
	twice := piece("vipps", "shop", "live", "idle")
	twice.Machine = "mac"
	look := &workLook{
		rows: []fleet.ListRow{open, twice, busy, piece("other", "shop", "no", "idle")},
		queue: []*queueItem{
			{ID: 7, Repo: "shop", Task: "later", Args: []string{"--label=workstream=vipps", "later"}},
			{ID: 8, Repo: "shop", Task: "bad", Args: []string{"--label=workstream=vipps", "bad"}, Failed: "no such branch"},
		},
		archive: []archived{
			{Name: "done", Repo: "shop", Task: task, CostUSD: 3, PR: &archivedPR{URL: "u/3", State: "MERGED"}},
			{Name: "done", Repo: "shop", Task: task, PR: &archivedPR{URL: "u/0", State: "CLOSED"}}, // an older one with the name
			{Name: "live", Repo: "shop", Task: task},                                               // started again since
			{Name: "none", Repo: "shop"},
		},
		events: []pluginEvent{
			{Type: "started", Machine: "vm-1", Repo: "acme/shop", Worktree: "far", Task: task},
			{Type: "done", Machine: "vm-1", Repo: "acme/shop", Worktree: "far", Task: task, CostUSD: 2},
			{Type: "merged", Machine: "vm-1", Repo: "acme/shop", Worktree: "far", Task: task, PR: &eventPR{URL: "u/4"}},
			{Type: "destroyed", Machine: "vm-1", Repo: "acme/shop", Worktree: "far", Task: task},
			{Type: "started", Machine: "mac", Repo: "acme/shop", Worktree: "live", Task: task},
		},
	}
	var got []string
	for _, p := range look.pieces(w) {
		s := pieceLabel(p) + " " + p.Status + " " + p.PRState
		if p.Open {
			s += " open"
		}
		got = append(got, s)
	}
	want := []string{"live (shop) idle open open", "more (shop) working merged open", "queued #7 (shop) queued  open", "queued #8 (shop) failed ",
		"done (shop) merged merged", "far@vm-1 (shop) merged merged"}
	if !slices.Equal(got, want) {
		t.Errorf("pieces:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestPlanRepos(t *testing.T) {
	for text, want := range map[string]string{
		"repos: shop, ui": "shop|ui",
		"- **Repos:** `shop`, ui.\nconfidence: 4/5": "shop|ui",
		"repos: old\n\nrepos: shop":                 "shop",
		"The repos are many.":                       "none",
		"repos:\nshop":                              "none",
	} {
		names, ok := planRepos(text)
		got := strings.Join(names, "|")
		if !ok {
			got = "none"
		}
		if got != want {
			t.Errorf("%q: %s, want %s", text, got, want)
		}
	}
}

// A piece in a public repo does not ship the name of a private one.
func TestShipPrivateNames(t *testing.T) {
	_, wt, run := gitRepoWithOrigin(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	run(wt, "commit", "-q", "--allow-empty", "-m", "Add a button")
	r, _ := git.Find(wt)
	run(r.Primary, "remote", "set-url", "origin", "git@github.com:acme/ui.git")
	tg := &target{repo: r, cfg: config.Default(), path: r.Checkout, branch: r.Branch}
	base := reviewBase(tg)

	vis := map[string]string{"acme/ui": "public", "acme/shop": "private", "acme/open": "public"}
	oldVis, oldInteractive := askVisibility, interactive
	askVisibility = func(slug string) (string, error) {
		if v := vis[slug]; v != "" {
			return v, nil
		}
		return "", errors.New("not found")
	}
	reset := func() {
		visibilities.Lock()
		visibilities.m = map[string]visibilityAt{}
		visibilities.Unlock()
	}
	reset()
	interactive = func() bool { return false }
	t.Cleanup(func() { askVisibility, interactive = oldVis, oldInteractive; reset() })

	if err := checkPrivateNames(tg, base, "used by acme/shop"); err != nil {
		t.Errorf("not in a workstream: %v", err)
	}
	info := &streamInfo{Name: "vipps", Goal: "x", Repos: []workstream.Repo{
		{Name: "ui", GitHub: "acme/ui"}, {Name: "shop", GitHub: "acme/shop"}, {Name: "open", GitHub: "acme/open"}, {Name: "deploy", GitHub: "acme/gone"}}}
	if err := info.save(r, wt); err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]string{
		"A button for all":       "",
		"Workshop material":      "",
		"The open repo and ui":   "",
		"For acme/shop":          "the PR text or a reply: shop",
		"The Shop needs it":      "the PR text or a reply: shop",
		"Then deploy goes on":    "deploy", // GitHub could not tell: counts as private
		"See https://x/gone/one": "gone",
	} {
		err := checkPrivateNames(tg, base, text)
		if (err == nil) != (want == "") || (err != nil && !strings.Contains(err.Error(), want)) {
			t.Errorf("%q: %v, want %q", text, err, want)
		}
	}

	run(wt, "commit", "-q", "--allow-empty", "-m", "Button\n\nshop uses this")
	if err := checkPrivateNames(tg, base, "A button"); err == nil || !strings.Contains(err.Error(), "a commit message: shop") {
		t.Errorf("a commit message: %v", err)
	}
	tg.branch = "you/shop-button"
	if err := checkPrivateNames(tg, "HEAD", "A button"); err == nil || !strings.Contains(err.Error(), "the branch name: shop") {
		t.Errorf("the branch: %v", err)
	}
	interactive = func() bool { return true }
	if err := checkPrivateNames(tg, "HEAD", "A button"); err != nil {
		t.Errorf("you in a terminal: %v", err)
	}
	interactive = func() bool { return false }

	// What is on origin already does not stop it: the agent cannot take it
	// back. A new commit does.
	run(wt, "branch", "-m", tg.branch)
	run(wt, "update-ref", "refs/remotes/origin/"+tg.branch, "HEAD")
	if err := checkPrivateNames(tg, base, "A button"); err != nil {
		t.Errorf("pushed before: %v", err)
	}
	run(wt, "commit", "-q", "--allow-empty", "-m", "For shop")
	if err := checkPrivateNames(tg, base); err == nil || !strings.Contains(err.Error(), "a commit message: shop") || strings.Contains(err.Error(), "the branch name") {
		t.Errorf("a new commit: %v", err)
	}
	run(wt, "commit", "-q", "--amend", "--allow-empty", "-m", "For all")

	// A repo that came on the list after the piece started.
	db, err := workstream.DB()
	if err != nil {
		t.Fatal(err)
	}
	vis["acme/late"] = "private"
	if err := workstream.Create(db, workstream.Workstream{Name: "vipps", Goal: "x", Repos: []workstream.Repo{{Name: "late", GitHub: "acme/late"}}}); err != nil {
		t.Fatal(err)
	}
	if err := checkPrivateNames(tg, base, "As in late"); err == nil || !strings.Contains(err.Error(), "late") {
		t.Errorf("a repo added later: %v", err)
	}
	if err := checkPrivateNames(tg, base, "For shop"); err == nil {
		t.Error("a repo that is off the list may be named")
	}

	vis["acme/ui"] = "private"
	reset()
	if err := checkPrivateNames(tg, "HEAD", "A button"); err != nil {
		t.Errorf("a private repo may name them: %v", err)
	}
}

// Chat shows the goal apart from what Hagos adds to it.
func TestWorkstreamNotesInChat(t *testing.T) {
	w := workstream.Workstream{Name: "vipps", Goal: "pay with vipps", MaxPieces: 5, Repos: []workstream.Repo{{Name: "shop", Path: "/r/shop"}, {Name: "ui"}}}
	lead := leadStream(w)
	lead.Earlier = []earlierStream{{Name: "login", Title: streamTitle("one login\n\nfor all", time.Now())}}
	for _, s := range []*streamInfo{lead, pieceStream(w)} {
		if strings.Contains(s.note(), "\n\n") {
			t.Errorf("the note is more than one paragraph:\n%s", s.note())
		}
		task, added := splitTask(Task{Kind: "prompt", Notes: "do this", Stream: s}.Prompt(config.Default(), nil, nil))
		if task != "do this" || !strings.Contains(added, s.note()) {
			t.Errorf("task %q, added %q", task, added)
		}
	}
}
