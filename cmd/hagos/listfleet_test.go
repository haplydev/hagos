package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

func TestFleetFlagIsRefusedElsewhere(t *testing.T) {
	for args, want := range map[string]string{
		"list -o json --fleet":           "",
		"ls -o json --all --fleet":       "",
		"list --fleet":                   "goes with -o json",
		"list -o json --fleet --on vm-1": "pick one",
		"repos -o json --fleet":          "is for hagos list",
		"fix it --fleet":                 "is for hagos list",
		"--fleet":                        "is for hagos list",
	} {
		err := startOptions(t, strings.Fields(args)...).checkFleet()
		if (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("hagos %s: %v, want %q", args, err, want)
		}
	}
}

// The bot plugin counts on the machine in the rows, and on an error when a
// machine's work is not known.
func TestListFleetJSON(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HAGOS_MACHINES", "")
	cfg := config.Default()
	cfg.Machines = map[string]config.MachineConfig{"vm-1": {Target: "nobody@127.0.0.1:1"}}
	t.Setenv("PATH", t.TempDir()) // no ssh, so vm-1 does not answer
	list := func(argv ...string) (rows []fleet.ListRow, err error) {
		a := &app{o: startOptions(t, argv...), cfg: cfg, h: gcMux{}}
		out := captureStdout(t, func() { err = a.list() })
		if err == nil {
			err = json.Unmarshal([]byte(out), &rows)
		}
		return rows, err
	}

	if _, err := list("list", "-o", "json", "--fleet"); err == nil || !strings.Contains(err.Error(), "vm-1 did not answer") {
		t.Errorf("vm-1 never sent rows: %v", err)
	}
	if rows, err := list("list", "-o", "json"); err != nil || len(rows) != 0 {
		t.Errorf("without --fleet: %+v, %v", rows, err)
	}

	fleet.SaveRows("vm-1", []fleet.ListRow{{Name: "fix-list", Repo: "app", Status: "idle", IsWorktree: true}})
	rows, err := list("list", "-o", "json", "--fleet")
	if err != nil || len(rows) != 1 || rows[0].Machine != "vm-1" || !rows[0].Offline || rows[0].Name != "fix-list" {
		t.Errorf("the last rows of vm-1: %+v, %v", rows, err)
	}
}

func TestOtherRowsThatAnswer(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	up := fleet.MachineResult[[]fleet.ListRow]{Machine: fleet.Machine{Name: "vm-1"}, Val: []fleet.ListRow{{Machine: "vm-1", Name: "a"}}}
	down := fleet.MachineResult[[]fleet.ListRow]{Machine: fleet.Machine{Name: "vm-2"}, Err: errors.New("offline")}

	if rows, err := otherRows([]fleet.MachineResult[[]fleet.ListRow]{up}); err != nil || len(rows) != 1 || rows[0].Machine != "vm-1" {
		t.Errorf("rows = %+v, err = %v", rows, err)
	}
	if _, err := otherRows([]fleet.MachineResult[[]fleet.ListRow]{up, down}); err == nil {
		t.Error("vm-2 is not known, and that is no error")
	}

	// A machine that said it has nothing is known.
	fleet.SaveRows("vm-2", nil)
	if rows, err := otherRows([]fleet.MachineResult[[]fleet.ListRow]{up, down}); err != nil || len(rows) != 1 {
		t.Errorf("rows = %+v, err = %v", rows, err)
	}
}

// reuseMux has a worktree's workspace open, and stops a start at the new tab.
type reuseMux struct {
	*promptMux
	path string
	tabs int
}

var errTabMade = errors.New("tab made")

func (m *reuseMux) Workspaces() ([]mux.Workspace, error) {
	return []mux.Workspace{{WorkspaceID: "w1", Worktree: &mux.WorkspaceWorktree{CheckoutPath: m.path, IsLinked: true}}}, nil
}

func (m *reuseMux) WorktreeOpen(string, string, string) (*mux.Opened, error) {
	return &mux.Opened{Workspace: mux.Workspace{WorkspaceID: "w1"}}, nil
}

func (m *reuseMux) TabCreate(string, string, string, map[string]string) (*mux.Opened, error) {
	m.tabs++
	return nil, errTabMade
}

// A reviewer's tab stays open after the author is gone. That is no agent for
// the work: a start makes a new one.
func TestReuseWithOnlyAReviewer(t *testing.T) {
	_, wt, _ := worktreeConfigEnv(t)
	t.Setenv("HOME", t.TempDir())
	r, err := git.Find(wt)
	if err != nil {
		t.Fatal(err)
	}
	h := &reuseMux{promptMux: newPromptMux("idle"), path: wt}
	a := &app{r: r, cfg: config.Default(), h: h}

	if !a.hasAgent(wt) {
		t.Error("the author is not seen")
	}
	captureStdout(t, func() { err = a.reuse(Task{}, r.Branch, "x", wt) })
	if err != nil || h.tabs != 0 {
		t.Errorf("with the author there: %v, %d tabs", err, h.tabs)
	}

	h.author = mux.Agent{}
	if a.hasAgent(wt) {
		t.Error("a reviewer counts as the agent")
	}
	captureStdout(t, func() { err = a.reuse(Task{}, r.Branch, "x", wt) })
	if !errors.Is(err, errTabMade) || h.tabs != 1 {
		t.Errorf("with only a reviewer: %v, %d tabs", err, h.tabs)
	}
}
