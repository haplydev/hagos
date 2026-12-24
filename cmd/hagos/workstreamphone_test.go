package main

import (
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
	got, err := st.app().phoneWorkstreams()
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
	if got, err := st.app().phoneWorkstreams(); err != nil || len(got) != 0 {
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
