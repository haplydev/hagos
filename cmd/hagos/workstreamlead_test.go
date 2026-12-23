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
	"github.com/haplydev/hagos/internal/mux"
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

	for range leadStartsMax + 1 {
		lt.waited("no agent came", noLeadAfter)
	}
	lt.started("no agent came", leadStartsMax)
	if len(lt.told) != 1 || !strings.Contains(lt.told[0], "gone before it was told") {
		t.Errorf("you were told %q", lt.told)
	}
}

func TestNewLeadFullMachine(t *testing.T) {
	lt := newLeadTest(t)
	conf := filepath.Join(config.ConfigHome(), "config.toml")
	old, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conf, append(old, "[machines.local]\nmax_agents = 1\n"...), 0o644); err != nil {
		t.Fatal(err)
	}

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

	if err := os.WriteFile(conf, old, 0o644); err != nil {
		t.Fatal(err)
	}
	lt.waited("room again", noLeadAfter)
	lt.started("room again", 1)
}

func TestNewLeadNoFolder(t *testing.T) {
	lt := newLeadTest(t)
	if err := os.RemoveAll(lt.get("vipps").Lead); err != nil {
		t.Fatal(err)
	}

	lt.waited("no folder", noLeadAfter)
	lt.waited("still no folder", noLeadAfter)
	lt.started("no folder", 0)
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
