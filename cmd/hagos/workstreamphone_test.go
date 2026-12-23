package main

import (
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

func (st *streamTest) agentStatus(status string) {
	for i := range st.h.agents {
		st.h.agents[i].AgentStatus = status
	}
}

// addWork makes a worktree called name in repo, for a task with labels.
func (st *streamTest) addWork(repo, name string, labels map[string]string) {
	st.t.Helper()
	primary := filepath.Join(st.repos, repo)
	dir := filepath.Join(primary, ".worktrees", name)
	if _, err := git.Run(primary, "worktree", "add", "-q", "-b", "you/"+name, dir); err != nil {
		st.t.Fatal(err)
	}
	r := &git.Repo{Checkout: dir, Primary: primary, Name: repo}
	if err := writeTaskJSON(r, dir, &fleet.EventTask{Text: "do " + name, Labels: labels}); err != nil {
		st.t.Fatal(err)
	}
}

// addPiece makes the worktree of a piece of vipps.
func (st *streamTest) addPiece(repo, name string) {
	st.t.Helper()
	st.addWork(repo, name, map[string]string{workstreamLabel: "vipps", parentLabel: "vipps"})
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
	if s := st.phoneStream(); !s.Go {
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
	st.addWork("shop", "other", nil)

	button, _ := git.Find(filepath.Join(shop, ".worktrees", "button"))
	keys, _ := git.Find(filepath.Join(shop, ".worktrees", "keys"))
	st.h.add(button.Checkout, "working")

	seen := eventState{At: time.Now(), Worktrees: map[string]worktreeState{
		fleet.LocalName() + "|" + keys.Checkout: {Branch: "you/keys", PR: 7, PRURL: "https://github.com/acme/shop/pull/7", PRState: "MERGED"},
	}}
	if err := saveEventState(seen); err != nil {
		t.Fatal(err)
	}

	conf := filepath.Join(config.ConfigHome(), "config.toml")
	data, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conf, append(data, "\n[machines.vm-1]\ntarget = \"vm-1\"\n"...), 0o644); err != nil {
		t.Fatal(err)
	}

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

	var got []string
	for _, p := range st.phoneStream().Pieces {
		got = append(got, p.Repo+"/"+p.Name)
	}
	slices.Sort(got)
	if strings.Join(got, " ") != "deploy/keys shop/button" {
		t.Errorf("pieces: %q", got)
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
