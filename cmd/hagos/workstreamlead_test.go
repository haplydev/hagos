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
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/usage"
	"github.com/haplydev/hagos/internal/workstream"
)

// leadTest is a workstream with news and no lead.
type leadTest struct {
	*newsTest
	starts  [][]string // what the watch service started
	failing error      // a start fails with this
	comes   bool       // the agent of a start is there after it
}

func newLeadTest(t *testing.T) *leadTest {
	t.Helper()
	lt := &leadTest{newsTest: newNewsTest(t), comes: true}
	unlock, err := watchLock() // the watch service runs
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unlock)

	lt.happened("done", lt.piece("shop", "button", "idle"), 2*time.Minute)
	lt.leaves()

	startLead = func(args []string) error {
		lt.starts = append(lt.starts, args)
		if lt.failing != nil {
			return lt.failing
		}
		if lt.comes {
			lt.launch(args)
		}
		return nil
	}
	return lt
}

// launch is hagos with args, from the options to the agent.
func (lt *leadTest) launch(args []string) {
	lt.t.Helper()
	o := startOptions(lt.t, args...)
	cfg, err := config.Load(nil)
	if err != nil {
		lt.t.Fatal(err)
	}
	r, err := pickRepo(cfg, o.repo, Task{})
	if err != nil {
		lt.t.Fatal(err)
	}
	if cfg, err = o.startConfig(r); err != nil {
		lt.t.Fatal(err)
	}

	a := &app{o: o, r: r, cfg: cfg, h: lt.h}
	if err := a.onlyLeads(); err != nil {
		lt.t.Fatal(err)
	}
	if err := a.launch(parseTask(o.args, o.forceKind, cfg)); err != nil {
		lt.t.Fatal(err)
	}
}

// leaves ends the lead's agent.
func (lt *leadTest) leaves() {
	lt.h.agents = slices.DeleteFunc(lt.h.agents, func(ag mux.Agent) bool { return ag.WorkspaceID == "wvipps" })
}

// waited is a look after no lead ran for d.
func (lt *leadTest) waited(when string, d time.Duration) {
	lt.t.Helper()
	lt.n.gone["vipps"] = time.Now().Add(-d)
	lt.quiet(when)
}

func (lt *leadTest) started(when string, want int) {
	lt.t.Helper()
	if len(lt.starts) != want {
		lt.t.Fatalf("%s: %d starts, want %d: %q", when, len(lt.starts), want, lt.starts)
	}
}

func TestNewLead(t *testing.T) {
	lt := newLeadTest(t)
	lt.update(func(w *workstream.Workstream) { w.LeadArgs = []string{"-m", "anthropic/opus"} })

	lt.quiet("no lead")
	lt.started("it may be starting", 0)
	lt.waited("no lead for a while", noLeadAfter)
	lt.started("no lead for a while", 1)
	if got := strings.Join(lt.starts[0], " "); !strings.Contains(got, "--on local -b vipps -m anthropic/opus -- Go on with") {
		t.Errorf("started with %q", got)
	}

	// It leads the workstream, and knows it starts again.
	if env := lt.h.envs["claude"]; env[workstreamEnv] != "vipps" {
		t.Errorf("the new agent does not lead: %v", env)
	}
	files, _ := filepath.Glob(filepath.Join(lt.get("vipps").Lead, ".hagos", "prompt-*.md"))
	var prompts strings.Builder
	for _, file := range files {
		data, _ := os.ReadFile(file)
		prompts.Write(data)
	}
	if !strings.Contains(prompts.String(), newLeadPrompt) || !strings.Contains(prompts.String(), "An agent before you led it") {
		t.Errorf("the prompts in %q:\n%s", files, prompts.String())
	}

	// The news are not lost when the prompt fails, and come once.
	lt.h.fail = errors.New("herdr is busy")
	lt.quiet("the prompt fails")
	if files := lt.newsFiles(); len(files) != 0 || !lt.get("vipps").Told.IsZero() {
		t.Errorf("a prompt that failed left %q, told %s", files, lt.get("vipps").Told)
	}
	lt.h.fail = nil
	if got := lt.one("the new lead is idle"); !strings.Contains(got, "button (shop): done") {
		t.Errorf("the message:\n%s", got)
	}
	lt.quiet("again")
	if w := lt.get("vipps"); w.LeadStarts != 0 || len(lt.told) != 0 || !lt.n.gone["vipps"].IsZero() {
		t.Errorf("after it was told: %d starts, you were told %q", w.LeadStarts, lt.told)
	}

	// Without news it is not started again.
	lt.leaves()
	lt.waited("no news", time.Hour)
	lt.started("no news", 1)
}

func TestNewLeadFails(t *testing.T) {
	lt := newLeadTest(t)
	lt.failing = errors.New("herdr is\nnot there")

	lt.waited("the first", noLeadAfter)
	lt.quiet("right after it")
	lt.started("right after it", 1)
	if out := lt.must("show", "vipps"); !strings.Contains(out, "no lead runs; ") {
		t.Errorf("show between the starts:\n%s", out)
	}
	if !lt.phoneStream().LeadReturns {
		t.Error("the phone app does not say that it starts again")
	}

	// The count is kept over a restart.
	lt.restart()
	lt.waited("the second", noLeadAfter)
	lt.waited("no third", noLeadAfter)
	lt.restart()
	lt.waited("nor after a restart", noLeadAfter)
	lt.started("no third", leadStartsMax)
	if len(lt.told) != 1 || !strings.Contains(lt.told[0], "button (shop): done") || !strings.Contains(lt.told[0], "herdr is not there. Start it yourself: hagos --repo workstreams -b vipps") {
		t.Errorf("you were told %q, want it once", lt.told)
	}
	if lt.phoneStream().LeadReturns {
		t.Error("the phone app says that it starts again, and it does not")
	}
	if out := lt.must("show", "vipps"); !strings.Contains(out, "could not start one (herdr is not there): hagos --repo workstreams -b vipps") {
		t.Errorf("show:\n%s", out)
	}

	// After a pause it tries again.
	lt.must("pause", "vipps")
	lt.waited("paused", time.Hour)
	lt.started("paused", leadStartsMax)
	lt.must("resume", "vipps")
	lt.failing = nil
	lt.waited("resumed", noLeadAfter)
	lt.started("resumed", leadStartsMax+1)
	lt.one("the lead is there")
}

// The start works, but its agent is gone each time.
func TestNewLeadLeaves(t *testing.T) {
	lt := newLeadTest(t)
	lt.comes = false
	lt.maxAgents(2)

	for range leadStartsMax {
		lt.waited("no agent came", noLeadAfter)
		lt.claims("it may still come", 1)
	}
	lt.waited("no agent came", noLeadAfter)
	lt.started("no agent came", leadStartsMax)
	lt.claims("Hagos gave up", 0)
	if len(lt.told) != 1 || !strings.Contains(lt.told[0], "gone before it was told") {
		t.Errorf("you were told %q", lt.told)
	}
}

// maxAgents sets max_agents of this machine; 0 is no limit.
func (lt *leadTest) maxAgents(n int) {
	lt.t.Helper()
	conf := filepath.Join(config.ConfigHome(), "config.toml")
	data, err := os.ReadFile(conf)
	if err != nil {
		lt.t.Fatal(err)
	}

	text, _, _ := strings.Cut(string(data), "[machines.local]")
	text += fmt.Sprintf("[machines.local]\nmax_agents = %d\n", n)
	if err := os.WriteFile(conf, []byte(text), 0o644); err != nil {
		lt.t.Fatal(err)
	}
}

func (lt *leadTest) claims(when string, want int) {
	lt.t.Helper()
	files, _ := filepath.Glob(filepath.Join(config.StateDir(), "claims", "*.json"))
	if len(files) != want {
		lt.t.Errorf("%s: %d claims, want %d", when, len(files), want)
	}
}

func TestNewLeadFullMachine(t *testing.T) {
	lt := newLeadTest(t)
	lt.maxAgents(1)

	lt.waited("full", noLeadAfter)
	if len(lt.told) != 0 {
		t.Errorf("you were told at once: %q", lt.told)
	}
	lt.waited("full for long", leadRoomWait)
	lt.waited("full for longer", 2*leadRoomWait)
	lt.started("full", 0)
	if len(lt.told) != 1 || !strings.Contains(lt.told[0], "1/1 agents") || !strings.Contains(lt.told[0], "--on local -b vipps") {
		t.Errorf("you were told %q, want it once", lt.told)
	}
	if out := lt.must("show", "vipps"); !strings.Contains(out, "this machine is full") {
		t.Errorf("show:\n%s", out)
	}
	if s := lt.phoneStream(); !s.LeadFull || !strings.Contains(s.LeadCommand, "--on local") {
		t.Errorf("the phone app: %+v", s)
	}
	lt.update(func(w *workstream.Workstream) { w.Paused = time.Now() })
	if s := lt.phoneStream(); s.LeadFull || s.LeadReturns {
		t.Errorf("the phone app says that a paused one gets a lead: %+v", s)
	}
	lt.update(func(w *workstream.Workstream) { w.Paused = time.Time{} })

	// There is room, but the start fails: that it was full is over.
	lt.maxAgents(2)
	lt.failing = errors.New("herdr is not there")
	lt.waited("room, and it fails", noLeadAfter)
	lt.started("room, and it fails", 1)
	lt.claims("a start that failed", 0)
	if out := lt.must("show", "vipps"); strings.Contains(out, "is full") {
		t.Errorf("show after the start:\n%s", out)
	}
	lt.maxAgents(1)
	lt.waited("full again", leadRoomWait)
	if len(lt.told) != 2 || !strings.Contains(lt.told[1], "1/1 agents") {
		t.Errorf("you were told %q, want it again", lt.told)
	}

	lt.maxAgents(2)
	lt.failing = nil
	lt.waited("room again", noLeadAfter)
	lt.started("room again", 2)
	lt.one("the lead is there")
	lt.claims("the lead is there", 0)
}

// Two workstreams need a lead in the same look, and there is room for one. A
// started agent does not show in Herdr at once.
func TestNewLeadsRoomForOne(t *testing.T) {
	lt := newLeadTest(t)
	lt.must("pay with klarna everywhere", "-b", "klarna", "--repos", "ui", "--go")
	lt.h.agents = slices.DeleteFunc(lt.h.agents, func(ag mux.Agent) bool { return ag.WorkspaceID == "wklarna" })
	db, err := workstream.DB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := workstream.Update(db, "klarna", func(w *workstream.Workstream) error {
		w.Created = time.Now().Add(-2 * time.Hour)
		w.Read = w.Created.UnixNano()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	icon := lt.piece("ui", "icon", "")
	icon.Task = &fleet.EventTask{Labels: map[string]string{workstreamLabel: "klarna"}}
	lt.happened("done", icon, 2*time.Minute)
	lt.maxAgents(2) // the agent of button is there
	lt.comes = false

	lt.n.gone["klarna"] = time.Now().Add(-noLeadAfter)
	lt.waited("both need one", noLeadAfter)
	lt.started("both need one", 1)
	lt.claims("the lead is on its way", 1)

	// It does not come, so its room is free for the next.
	lt.maxAgents(3)
	lt.waited("room for both", noLeadAfter)
	lt.started("room for both", 3)
}

func TestNewLeadNoFolder(t *testing.T) {
	lt := newLeadTest(t)
	lt.maxAgents(2)
	lt.comes = false
	lt.waited("a lead that does not come", noLeadAfter)
	if err := os.RemoveAll(lt.get("vipps").Lead); err != nil {
		t.Fatal(err)
	}

	lt.waited("no folder", noLeadAfter)
	lt.waited("still no folder", noLeadAfter)
	lt.started("no folder", 1)
	lt.claims("no folder", 0)
	if len(lt.told) != 1 || !strings.Contains(lt.told[0], "hagos workstream end vipps") {
		t.Errorf("you were told %q, want it once", lt.told)
	}
	lt.must("end", "vipps") // what the notification says works
}

// A start that cannot be counted is not made, and one of a workstream that
// was paused in the meantime neither.
func TestNewLeadNotCounted(t *testing.T) {
	lt := newLeadTest(t)
	db, err := workstream.DB()
	if err != nil {
		t.Fatal(err)
	}

	stale := lt.get("vipps")
	lt.must("pause", "vipps")
	if err := lt.n.newLead(db, stale); err != nil {
		t.Errorf("paused: %v", err)
	}
	lt.must("resume", "vipps")
	if _, err := db.Exec(`CREATE TRIGGER full BEFORE UPDATE ON workstreams BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	lt.waited("the count cannot be saved", noLeadAfter)
	lt.started("not counted", 0)
}

// The options of the first lead's agent are for the next one too.
func TestLeadArgsKept(t *testing.T) {
	st := newStreamTest(t)
	st.must("pay with vipps everywhere", "-b", "vipps", "--repos", "shop", "-m", "anthropic/opus", "-e", "high")

	w := st.get("vipps")
	if got := strings.Join(w.LeadArgs, " "); got != "-m anthropic/opus -e high" {
		t.Errorf("saved %q", got)
	}
	if got, want := leadCommand(w, true), "hagos --repo workstreams --on local -b vipps -m 'anthropic/opus' -e 'high'"; got != want {
		t.Errorf("leadCommand: %s, want %s", got, want)
	}
}

// startLead runs through a shell: the arguments arrive as they are, and the
// error is Hagos' own line.
func TestStartLeadInShell(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	t.Setenv("HOME", t.TempDir())
	out := filepath.Join(t.TempDir(), "args")
	t.Setenv("LEAD_TEST_ARGS", out)

	err := startLead([]string{"--", "it's $HOME \"now\""})
	if err == nil || err.Error() != "no such thing" {
		t.Errorf("the error: %v", err)
	}
	data, _ := os.ReadFile(out)
	if got := string(data); got != "--|it's $HOME \"now\"" {
		t.Errorf("the arguments: %q", got)
	}
}

// newQuietTest is a workstream with a piece nobody works on, and a lead that
// has nothing to do (leadQuiet).
func newQuietTest(t *testing.T) (*newsTest, worktreeState) {
	t.Helper()
	nt := newNewsTest(t)
	piece := nt.piece("shop", "button", "idle")
	nt.leadQuiet()
	return nt, piece
}

// leadQuiet makes all as it is when the lead can close: it ended its last turn
// two days ago, with notes.
func (nt *newsTest) leadQuiet() {
	nt.t.Helper()
	lead := nt.get("vipps").Lead
	nt.said(lead, "The PR of button waits for its review.", time.Now().Add(-48*time.Hour))
	if err := os.WriteFile(filepath.Join(lead, workstreamFile), []byte("button is first"), 0o644); err != nil {
		nt.t.Fatal(err)
	}

	nt.status("vipps", "idle")
	nt.status("button", "idle")
	ag := nt.leadAgent()
	ag.Kind, ag.Focused = "claude", false
	nt.update(func(w *workstream.Workstream) { w.Went, w.Paused = w.Created, time.Time{} })
	nt.slept = 0
	delete(nt.n.looked, "vipps")
}

func (nt *newsTest) leadThere() bool {
	return slices.ContainsFunc(nt.h.agents, func(ag mux.Agent) bool { return ag.WorkspaceID == "wvipps" })
}

func (nt *newsTest) leadAgent() *mux.Agent {
	i := slices.IndexFunc(nt.h.agents, func(ag mux.Agent) bool { return ag.WorkspaceID == "wvipps" })
	return &nt.h.agents[i]
}

func TestQuietLeadCloses(t *testing.T) {
	nt, piece := newQuietTest(t)

	nt.quiet("a quiet day")
	if nt.leadThere() || nt.get("vipps").LeadClosed.IsZero() {
		t.Fatalf("the lead is there: %v, closed %s", nt.leadThere(), nt.get("vipps").LeadClosed)
	}
	if len(nt.h.agents) != 1 || len(nt.h.closed) != 0 {
		t.Errorf("more than the lead's tab is closed: %+v, workspaces %q", nt.h.agents, nt.h.closed)
	}
	if out := nt.must("show", "vipps"); !strings.Contains(out, "nothing had happened for a day. It starts again when there are news. Start it now: hagos --repo workstreams -b vipps") {
		t.Errorf("show:\n%s", out)
	}
	if len(nt.told) != 0 {
		t.Errorf("you were told %q", nt.told)
	}

	// The next news start a new one, which gets them.
	starts := 0
	startLead = func([]string) error {
		starts++
		nt.h.add(nt.get("vipps").Lead, "idle")
		return nil
	}
	nt.happened("done", piece, 2*time.Minute)
	nt.n.gone["vipps"] = time.Now().Add(-noLeadAfter)
	nt.quiet("news")
	if starts != 1 || !nt.get("vipps").LeadClosed.IsZero() {
		t.Fatalf("%d starts, closed %s", starts, nt.get("vipps").LeadClosed)
	}
	if got := nt.one("the new lead is idle"); !strings.Contains(got, "button (shop): done") {
		t.Errorf("the message:\n%s", got)
	}
}

func TestQuietLeadStays(t *testing.T) {
	nt, piece := newQuietTest(t)
	lead := nt.get("vipps").Lead

	for _, c := range []struct {
		name   string
		change func()
	}{
		{"it replied today", func() { nt.said(lead, "The PR waits.", time.Now().Add(-23*time.Hour)) }},
		{"it asks you something", func() { nt.said(lead, "Red or blue?", time.Now().Add(-48*time.Hour)) }},
		{"its reply cannot be read", func() { nt.leadAgent().Kind = "codex" }},
		{"a usage limit stopped it", func() { nt.limited(lead, time.Now().Add(48*time.Hour), time.Now().Add(-48*time.Hour)) }},
		{"it did not go on after its usage limit", func() { nt.limited(lead, time.Now().Add(-24*time.Hour), time.Now().Add(-48*time.Hour)) }},
		{"no notes", func() { os.Remove(filepath.Join(lead, workstreamFile)) }},
		{"it works", func() { nt.status("vipps", "working") }},
		{"it waits for you", func() { nt.status("vipps", "blocked") }},
		{"you have it open", func() { nt.leadAgent().Focused = true }},
		{"a piece works", func() { nt.status("button", "working") }},
		{"the Mac slept long", func() { nt.slept = 24 * time.Hour }},
		{"no go yet", func() { nt.update(func(w *workstream.Workstream) { w.Went = time.Time{} }) }},
		{"paused", func() { nt.update(func(w *workstream.Workstream) { w.Paused = time.Now() }) }},
	} {
		nt.leadQuiet()
		c.change()

		nt.quiet(c.name)
		if !nt.leadThere() || !nt.get("vipps").LeadClosed.IsZero() {
			t.Fatalf("%s: the lead is there: %v, closed %s", c.name, nt.leadThere(), nt.get("vipps").LeadClosed)
		}
	}

	// News that are not sent yet. Then without any of it, so the cases above
	// are what kept it.
	nt.leadQuiet()
	nt.happened("done", piece, 10*time.Second)
	nt.quiet("news")
	if !nt.leadThere() {
		t.Fatal("closed with news on their way")
	}
	nt.leadQuiet()
	nt.update(func(w *workstream.Workstream) { w.Read = time.Now().UnixNano() })
	nt.quiet("nothing")
	if nt.leadThere() {
		t.Error("the lead is still there")
	}
}

// seenMux tells a reply you have seen from one you have not, as Herdr does.
type seenMux struct{ *streamMux }

func (seenMux) TellsSeen() bool { return true }

func TestQuietLeadUnseen(t *testing.T) {
	nt, _ := newQuietTest(t)
	nt.n.a.h = seenMux{nt.h}
	ag := nt.leadAgent()
	ag.AgentStatus, ag.TerminalID, ag.CompletionSeq = "done", "term", 3

	nt.quiet("you have not read its reply")
	if !nt.leadThere() {
		t.Fatal("closed with a reply you have not seen")
	}

	if err := markSeen(*ag, nil); err != nil { // in the phone app
		t.Fatal(err)
	}
	nt.quiet("within the hour")
	if !nt.leadThere() {
		t.Fatal("it looked again at once")
	}
	nt.n.looked["vipps"] = time.Now().Add(-leadQuietLook)
	nt.quiet("you read it")
	if nt.leadThere() {
		t.Error("the lead is still there")
	}
}

// The status can change between the look and the close.
func TestQuietLeadWorksAgain(t *testing.T) {
	nt, _ := newQuietTest(t)
	db, err := workstream.DB()
	if err != nil {
		t.Fatal(err)
	}
	l := &watchLook{wss: nt.h.wss, agents: slices.Clone(nt.h.agents), at: time.Now()}
	if err := saveEventState(eventState{At: time.Now(), Worktrees: nt.trees}); err != nil {
		t.Fatal(err)
	}
	w := nt.get("vipps")

	pane := l.lead(w).PaneID + "|claude"
	l.since = map[string]time.Time{pane: time.Now().Add(-time.Minute)}
	if err := nt.n.closeQuiet(db, l, w, l.lead(w), time.Now()); err != nil || !nt.leadThere() {
		t.Errorf("you started it again just now: %v, there %v", err, nt.leadThere())
	}

	l.since = nil
	delete(nt.n.looked, "vipps")
	nt.status("vipps", "working")
	if err := nt.n.closeQuiet(db, l, w, l.lead(w), time.Now()); err != nil || !nt.leadThere() {
		t.Errorf("you wrote to it just now: %v, there %v", err, nt.leadThere())
	}

	nt.status("vipps", "idle")
	delete(nt.n.looked, "vipps")
	nt.must("pause", "vipps")
	if err := nt.n.closeQuiet(db, l, w, l.lead(w), time.Now()); err != nil || !nt.leadThere() {
		t.Errorf("you paused it just now: %v, there %v", err, nt.leadThere())
	}
}

func TestQuietLeadDoesNotClose(t *testing.T) {
	nt, _ := newQuietTest(t)
	nt.h.closeErr = errors.New("herdr is busy")

	nt.quiet("the tab does not close")
	if !nt.leadThere() || !nt.get("vipps").LeadClosed.IsZero() {
		t.Errorf("there %v, closed %s", nt.leadThere(), nt.get("vipps").LeadClosed)
	}

	// The watch stopped in the middle, or you started the lead again.
	nt.update(func(w *workstream.Workstream) { w.LeadClosed = time.Now().Add(-time.Hour) })
	nt.quiet("a lead runs")
	if !nt.get("vipps").LeadClosed.IsZero() {
		t.Error("it still counts as closed")
	}
}

func TestClosedLeadWaits(t *testing.T) {
	w := workstream.Workstream{Name: "vipps", Went: time.Now(), LeadClosed: time.Now()}
	open := []workstream.Piece{{Name: "button", Repo: "shop", Open: true, Status: "idle", PRState: "open"}}

	for _, c := range []struct {
		lead   string
		pieces []workstream.Piece
		want   string
	}{
		{"no agent", nil, "you: say what comes next, or end it"},
		{"stopped", open, "the PR of button (shop)"},
		{"idle", nil, "the lead"}, // it runs again
	} {
		if got := workstreamWaits(w, c.lead, c.pieces); got != c.want {
			t.Errorf("lead %q, %d pieces: %q, want %q", c.lead, len(c.pieces), got, c.want)
		}
	}

	w.Paused = time.Now()
	if got := closedLead(w); strings.Contains(got, "starts again when") {
		t.Errorf("paused, and it says %q", got)
	}
}

// limited makes the last thing in the log of the agent in the folder path that
// a usage limit stopped it at at, as Claude Code 2.1.354 writes it.
func (nt *newsTest) limited(path string, resets, at time.Time) {
	nt.t.Helper()
	nt.said(path, "I start the next piece.", at.Add(-time.Minute))
	line := fmt.Sprintf(`{"type":"assistant","timestamp":%q,"message":{"id":"m2","role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"You've hit your 5-hour limit"}]},`+
		`"error":"rate_limit","isApiErrorMessage":true,"apiError":"usage_limit_reached","quotaLimits":{"status":"rejected","resetsAt":%d,"rateLimitType":"five_hour"}}`+"\n",
		at.UTC().Format(time.RFC3339), resets.Unix())
	nt.logs(path, line)
}

// logs adds a line to the log that said wrote.
func (nt *newsTest) logs(path, line string) {
	nt.t.Helper()
	f, err := os.OpenFile(filepath.Join(usage.ClaudeLogDir(path), "s1.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		nt.t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(line); err != nil {
		nt.t.Fatal(err)
	}
}

// looksAgain lets the time to the next look at the lead's limit go by.
func (nt *newsTest) looksAgain() {
	l := nt.n.limits["vipps"]
	l.at = l.at.Add(-leadLimitLook)
	nt.n.limits["vipps"] = l
}

// newLimitTest has a lead in Claude Code, and a watch service that runs.
func newLimitTest(t *testing.T) (nt *newsTest, lead string) {
	t.Helper()
	nt = newNewsTest(t)
	nt.leadAgent().Kind = "claude"
	lead = nt.get("vipps").Lead
	nt.rows = []fleet.ListRow{{Name: "vipps", Path: lead, Status: "idle", Kind: "claude"}}

	unlock, err := watchLock()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unlock)
	return nt, lead
}

func TestNewsWaitForTheLimit(t *testing.T) {
	nt, lead := newLimitTest(t)
	shop := nt.piece("shop", "button", "idle")
	nt.replies(shop, "Red or blue?")

	resets := time.Now().Add(time.Hour)
	nt.limited(lead, resets, time.Now().Add(-10*time.Minute))
	nt.happened("done", shop, 2*time.Minute)
	nt.quiet("at the limit")
	if w := nt.get("vipps"); !w.Told.IsZero() || len(w.Rounds) != 0 {
		t.Errorf("it counts as told: %+v", w)
	}

	until := "at its usage limit until " + resets.Local().Format("Jan 2 15:04")
	out := nt.must("show", "vipps")
	if !strings.Contains(out, "idle, "+until) || !strings.Contains(out, "sent when the lead goes on after its usage limit") {
		t.Errorf("show:\n%s", out)
	}
	if out = nt.must("show", "vipps", "-o", "json"); !strings.Contains(out, `"limit_until":"`) {
		t.Errorf("json:\n%s", out)
	}

	// The question does not wait for the reset.
	nt.leadBusyFor(answerWait)
	nt.quiet("still at the limit")
	nt.wantTold("still at the limit", "button (shop): Red or blue? (the lead is "+until+")")

	// It went on by itself and is done with that.
	nt.logs(lead, `{"type":"user","isMeta":true,"message":{"role":"user","content":"Your claude.ai usage limit has reset."}}`+"\n"+
		`{"type":"assistant","message":{"id":"m3","role":"assistant","content":[{"type":"text","text":"The next piece runs."}]}}`+"\n")
	nt.quiet("before it looks again")
	nt.looksAgain()
	if got := nt.one("it went on"); !strings.Contains(got, "button (shop): done") {
		t.Errorf("the message:\n%s", got)
	}
	if len(nt.n.limits) != 0 {
		t.Errorf("limits are kept: %v", nt.n.limits)
	}
	if out := nt.must("show", "vipps"); strings.Contains(out, "usage limit") {
		t.Errorf("show after it:\n%s", out)
	}
}

// Claude Code goes on by itself a minute or two after the reset. When it does
// not, the news wake the lead.
func TestNewsAfterTheLimit(t *testing.T) {
	nt, lead := newLimitTest(t)
	nt.happened("done", nt.piece("shop", "button", "idle"), 2*time.Minute)

	nt.limited(lead, time.Now().Add(-time.Minute), time.Now().Add(-time.Hour))
	nt.quiet("just after the reset")
	if out := nt.must("show", "vipps"); !strings.Contains(out, "stopped at its usage limit, which has reset") {
		t.Errorf("show:\n%s", out)
	}

	nt.limited(lead, time.Now().Add(-leadLimitWait-time.Second), time.Now().Add(-time.Hour))
	nt.looksAgain()
	if out := nt.must("show", "vipps"); !strings.Contains(out, "sent when no more has come for a minute") {
		t.Errorf("show:\n%s", out)
	}
	nt.one("it did not go on")
}

func TestLogLimit(t *testing.T) {
	resets := time.Unix(1797259800, 0)
	for _, c := range []struct {
		name, line string
		want       usageStop
	}{
		{"a limit", `{"apiError":"usage_limit_reached","quotaLimits":{"resetsAt":1797259800}}`, usageStop{true, resets}},
		{"no reset", `{"apiError":"usage_limit_reached"}`, usageStop{hit: true}},
		{"a reset that is no number", `{"apiError":"usage_limit_reached","quotaLimits":{"resetsAt":"3pm"}}`, usageStop{hit: true}},
		{"another shape", `{"apiError":"usage_limit_reached","quotaLimits":[1]}`, usageStop{hit: true}},
		{"another error", `{"apiError":"connection_failed"}`, usageStop{}},
		{"a text about it", `{"message":{"content":"apiError is \"usage_limit_reached\""}}`, usageStop{}},
		{"an error of another type", `{"apiError":{"type":"usage_limit_reached"}}`, usageStop{}},
	} {
		if got := logLimit([]byte(c.line)); got.hit != c.want.hit || !got.resets.Equal(c.want.resets) {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}
