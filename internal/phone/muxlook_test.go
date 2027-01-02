package phone

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

type spyLookMux struct {
	mux.Mux
	name   string
	calls  map[string]int
	look   func() (mux.Look, error)
	wss    []mux.Workspace
	wssErr error
	agents []mux.Agent
	tabs   map[string][]mux.Tab
}

func (m *spyLookMux) Name() string {
	if m.name != "" {
		return m.name
	}
	return "herdr"
}

func (m *spyLookMux) Look() (mux.Look, error) {
	m.calls["look"]++
	return m.look()
}

func (m *spyLookMux) Workspaces() ([]mux.Workspace, error) {
	m.calls["workspaces"]++
	return m.wss, m.wssErr
}

func (m *spyLookMux) Agents() ([]mux.Agent, error) {
	m.calls["agents"]++
	return m.agents, nil
}

func (m *spyLookMux) Tabs(ws string) ([]mux.Tab, error) {
	m.calls["tabs:"+ws]++
	return m.tabs[ws], nil
}

func TestPhoneAgentsUsesLook(t *testing.T) {
	t.Run("single Look filters linked review tabs and keeps main checkout", func(t *testing.T) {
		root := t.TempDir()
		wt := filepath.Join(root, "wt-1")
		mainDir := filepath.Join(root, "main")

		m := &spyLookMux{
			calls: map[string]int{},
			look: func() (mux.Look, error) {
				return mux.Look{
					Workspaces: []mux.Workspace{
						{WorkspaceID: "w1", Worktree: &mux.WorkspaceWorktree{CheckoutPath: wt, RepoRoot: root, IsLinked: true}},
						{WorkspaceID: "m", Worktree: &mux.WorkspaceWorktree{CheckoutPath: mainDir, RepoRoot: root}},
					},
					Agents: []mux.Agent{
						{PaneID: "w1:p1", TabID: "w1:t1", WorkspaceID: "w1", Kind: "claude", AgentStatus: "idle", Cwd: wt},
						{PaneID: "w1:p2", TabID: "w1:t2", WorkspaceID: "w1", Kind: "codex", AgentStatus: "working", Cwd: wt},
						{PaneID: "m:p1", TabID: "m:t2", WorkspaceID: "m", Kind: "claude", AgentStatus: "idle", Cwd: mainDir},
					},
					Tabs: []mux.Tab{
						{TabID: "w1:t1", WorkspaceID: "w1", Label: "claude"},
						{TabID: "w1:t2", WorkspaceID: "w1", Label: "review"},
						{TabID: "m:t2", WorkspaceID: "m", Label: "review"},
					},
				}, nil
			},
		}

		var reviewCalled bool
		rm := New(Deps{
			Mux: m,
			ReviewTabIDs: func([]mux.Workspace, []mux.Agent) map[string]bool {
				reviewCalled = true
				return nil
			},
			ReviewState: func(_ *git.Repo, _ config.Config, reviewing bool) string {
				if reviewing {
					return "reviewing"
				}
				return "-"
			},
		})

		got, err := rm.agents()
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[0].Pane != "w1:p1" || got[1].Pane != "m:p1" {
			t.Fatalf("agents = %+v, want w1:p1 and m:p1", got)
		}
		if reviewCalled {
			t.Error("ReviewTabIDs callback ran despite Look() succeeding")
		}
		if m.calls["look"] != 1 || len(m.calls) != 1 {
			t.Errorf("calls = %v, want only 1 look", m.calls)
		}
	})

	t.Run("older backend falls back and caches backoff", func(t *testing.T) {
		wt := t.TempDir()
		m := &spyLookMux{
			calls:  map[string]int{},
			look:   func() (mux.Look, error) { return mux.Look{}, errors.New("unknown command") },
			wss:    []mux.Workspace{{WorkspaceID: "w1", Worktree: &mux.WorkspaceWorktree{CheckoutPath: wt, IsLinked: true}}},
			agents: []mux.Agent{{PaneID: "w1:p1", TabID: "w1:t1", WorkspaceID: "w1", Kind: "claude", AgentStatus: "idle", Cwd: wt}, {PaneID: "w1:p2", TabID: "w1:t2", WorkspaceID: "w1", Kind: "codex", AgentStatus: "working", Cwd: wt}},
			tabs:   map[string][]mux.Tab{"w1": {{TabID: "w1:t2", Label: "review"}}},
		}

		rm := New(Deps{
			Mux: m,
			ReviewTabIDs: func(wss []mux.Workspace, agents []mux.Agent) map[string]bool {
				return mux.ReviewTabs(mux.WorktreeTabs(m, wss, agents))
			},
		})

		for range 3 {
			got, err := rm.agents()
			if err != nil || len(got) != 1 || got[0].Pane != "w1:p1" {
				t.Fatalf("agents = %+v, %v", got, err)
			}
		}
		if m.calls["look"] != 1 {
			t.Errorf("look calls = %d, want 1 (cached fallback)", m.calls["look"])
		}
		if m.calls["workspaces"] != 3 || m.calls["agents"] != 3 || m.calls["tabs:w1"] != 3 {
			t.Errorf("fallback calls = %v", m.calls)
		}
	})

	t.Run("backend down retries Look next time", func(t *testing.T) {
		m := &spyLookMux{
			calls:  map[string]int{},
			look:   func() (mux.Look, error) { return mux.Look{}, errors.New("no server") },
			wssErr: errors.New("no server"),
		}

		rm := New(Deps{Mux: m})
		for range 2 {
			if _, err := rm.agents(); err == nil {
				t.Fatal("expected error")
			}
		}
		if m.calls["look"] != 2 {
			t.Errorf("look calls = %d, want 2", m.calls["look"])
		}
	})
}

func fakeHerdrCLI(tb testing.TB, worktrees int) (counter string) {
	tb.Helper()
	dir := tb.TempDir()
	counter = filepath.Join(dir, "calls")
	root := tb.TempDir()

	var wss []mux.Workspace
	var agents []mux.Agent
	var tabs []mux.Tab
	tabsByWS := map[string][]mux.Tab{}

	for i := range worktrees {
		ws := fmt.Sprintf("w%d", i+1)
		wtPath := filepath.Join(root, fmt.Sprintf("wt-%d", i+1))
		wss = append(wss, mux.Workspace{
			WorkspaceID: ws,
			Label:       fmt.Sprintf("wt-%d", i+1),
			Worktree: &mux.WorkspaceWorktree{
				CheckoutPath: wtPath,
				RepoRoot:     root,
				IsLinked:     true,
			},
		})
		mainTab := mux.Tab{TabID: ws + ":t1", WorkspaceID: ws, Label: "claude"}
		wsTabs := []mux.Tab{mainTab}
		agents = append(agents, mux.Agent{
			Name:        fmt.Sprintf("wt-%d", i+1),
			Kind:        "claude",
			AgentStatus: "working",
			PaneID:      ws + ":p1",
			TabID:       mainTab.TabID,
			WorkspaceID: ws,
			Cwd:         wtPath,
		})
		if i%3 == 0 {
			revTab := mux.Tab{TabID: ws + ":t2", WorkspaceID: ws, Label: "review"}
			wsTabs = append(wsTabs, revTab)
			agents = append(agents, mux.Agent{
				Name:        "review",
				Kind:        "codex",
				AgentStatus: "working",
				PaneID:      ws + ":p2",
				TabID:       revTab.TabID,
				WorkspaceID: ws,
				Cwd:         wtPath,
			})
		}
		tabs = append(tabs, wsTabs...)
		tabsByWS[ws] = wsTabs
	}

	writeJSON := func(name string, v any) string {
		data, err := json.Marshal(v)
		if err != nil {
			tb.Fatal(err)
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			tb.Fatal(err)
		}
		return p
	}

	wsFile := writeJSON("workspaces.json", map[string]any{"result": map[string]any{"workspaces": wss}})
	agFile := writeJSON("agents.json", map[string]any{"result": map[string]any{"agents": agents}})
	snapFile := writeJSON("snapshot.json", map[string]any{"result": map[string]any{"snapshot": map[string]any{
		"workspaces": wss,
		"agents":     agents,
		"tabs":       tabs,
	}}})
	for ws, ts := range tabsByWS {
		writeJSON("tabs-"+ws+".json", map[string]any{"result": map[string]any{"tabs": ts}})
	}

	script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$*" >> %q
case "$1 $2" in
  "api snapshot") cat %q ;;
  "workspace list") cat %q ;;
  "agent list") cat %q ;;
  "tab list") cat "%s/tabs-$4.json" ;;
  *) echo '{"error":{"code":"unknown","message":"unknown"}}' >&2; exit 1 ;;
esac
`, counter, snapFile, wsFile, agFile, dir)

	if err := os.WriteFile(filepath.Join(dir, "herdr"), []byte(script), 0o755); err != nil {
		tb.Fatal(err)
	}
	tb.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return counter
}

func BenchmarkPhoneAgentsMuxLook(b *testing.B) {
	b.Setenv("XDG_STATE_HOME", b.TempDir())
	b.Setenv("XDG_CONFIG_HOME", b.TempDir())

	for _, n := range []int{2, 6, 10} {
		b.Run(fmt.Sprintf("worktrees=%d", n), func(b *testing.B) {
			counter := fakeHerdrCLI(b, n)
			h := mux.Herdr{}
			rm := New(Deps{
				Mux: h,
				ReviewTabIDs: func(wss []mux.Workspace, agents []mux.Agent) map[string]bool {
					hasAgent := map[string]bool{}
					for _, ag := range agents {
						hasAgent[ag.WorkspaceID] = true
					}
					ids := map[string]bool{}
					for _, w := range wss {
						if w.Worktree == nil || !w.Worktree.IsLinked || !hasAgent[w.WorkspaceID] {
							continue
						}
						tabs, _ := h.Tabs(w.WorkspaceID)
						for _, tab := range tabs {
							if tab.Label == "review" {
								ids[tab.TabID] = true
							}
						}
					}
					return ids
				},
			})

			// Warm up and verify output.
			got, err := rm.agents()
			if err != nil || len(got) != n {
				b.Fatalf("agents() = %d, %v; want %d", len(got), err, n)
			}
			_ = os.WriteFile(counter, nil, 0o644)

			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if _, err := rm.agents(); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			data, _ := os.ReadFile(counter)
			calls := 0
			for _, c := range data {
				if c == '\n' {
					calls++
				}
			}
			b.ReportMetric(float64(calls)/float64(b.N), "herdr-calls/op")
		})
	}
}
