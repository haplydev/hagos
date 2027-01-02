package mux

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
)

var (
	_ Looker = Herdr{}
	_ Looker = Plain{}
	_ Looker = Rex{}
)

type fakeLookMux struct {
	Mux
	name      string
	mu        sync.Mutex
	calls     map[string]int
	look      func() (Look, error)
	agents    []Agent
	agentsErr error
	wss       []Workspace
	wssErr    error
	tabs      map[string][]Tab
}

func (m *fakeLookMux) Name() string {
	if m.name != "" {
		return m.name
	}
	return "herdr"
}

func (m *fakeLookMux) note(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.calls == nil {
		m.calls = map[string]int{}
	}
	m.calls[name]++
}

func (m *fakeLookMux) Look() (Look, error) {
	m.note("look")
	return m.look()
}

func (m *fakeLookMux) Agents() ([]Agent, error) {
	m.note("agents")
	return m.agents, m.agentsErr
}

func (m *fakeLookMux) Workspaces() ([]Workspace, error) {
	m.note("workspaces")
	return m.wss, m.wssErr
}

func (m *fakeLookMux) Tabs(ws string) ([]Tab, error) {
	m.note("tabs:" + ws)
	return m.tabs[ws], nil
}

type plainOnlyMux struct {
	Mux
	calls  map[string]int
	agents []Agent
	wss    []Workspace
	tabs   map[string][]Tab
}

func (m *plainOnlyMux) Agents() ([]Agent, error)         { m.calls["agents"]++; return m.agents, nil }
func (m *plainOnlyMux) Workspaces() ([]Workspace, error) { m.calls["workspaces"]++; return m.wss, nil }
func (m *plainOnlyMux) Tabs(ws string) ([]Tab, error) {
	m.calls["tabs:"+ws]++
	return m.tabs[ws], nil
}

func TestSnapshotter(t *testing.T) {
	t.Run("one look call filters worktree tabs without mutating source", func(t *testing.T) {
		srcTabs := []Tab{
			{TabID: "w1:t2", WorkspaceID: "w1", Label: "review"},
			{TabID: "w2:t2", WorkspaceID: "w2", Label: "review"},
			{TabID: "m:t2", WorkspaceID: "m", Label: "review"},
		}
		m := &fakeLookMux{
			look: func() (Look, error) {
				return Look{
					Agents: []Agent{{Name: "one", WorkspaceID: "w1"}, {Name: "main", WorkspaceID: "m"}},
					Workspaces: []Workspace{
						{WorkspaceID: "w1", Worktree: &WorkspaceWorktree{IsLinked: true}},
						{WorkspaceID: "w2", Worktree: &WorkspaceWorktree{IsLinked: true}},
						{WorkspaceID: "m", Worktree: &WorkspaceWorktree{}},
					},
					Tabs: srcTabs,
				}, nil
			},
		}

		var s Snapshotter
		look, err := s.Look(m)
		if err != nil {
			t.Fatal(err)
		}

		if len(look.Tabs) != 1 || look.Tabs[0].TabID != "w1:t2" {
			t.Fatalf("tabs = %+v, want only w1:t2", look.Tabs)
		}
		if len(srcTabs) != 3 || srcTabs[1].TabID != "w2:t2" {
			t.Errorf("FilterTabs mutated source slice: %+v", srcTabs)
		}
		if m.calls["look"] != 1 || len(m.calls) != 1 {
			t.Errorf("calls = %v, want only 1 look", m.calls)
		}
	})

	t.Run("older backend falls back and caches until LookRetry", func(t *testing.T) {
		m := &fakeLookMux{
			look:   func() (Look, error) { return Look{}, errors.New("unknown command") },
			agents: []Agent{{Name: "one", WorkspaceID: "w1"}},
			wss: []Workspace{
				{WorkspaceID: "w1", Worktree: &WorkspaceWorktree{IsLinked: true}},
				{WorkspaceID: "w2", Worktree: &WorkspaceWorktree{IsLinked: true}},
			},
			tabs: map[string][]Tab{"w1": {{TabID: "w1:t2", Label: "review"}}},
		}

		var warnings int
		s := &Snapshotter{OnFallback: func(error) { warnings++ }}
		for range 3 {
			look, err := s.Look(m)
			if err != nil {
				t.Fatal(err)
			}
			if len(look.Tabs) != 1 || look.Tabs[0].WorkspaceID != "w1" || !ReviewTabs(look.Tabs)["w1:t2"] {
				t.Fatalf("tabs = %+v", look.Tabs)
			}
		}

		if m.calls["look"] != 1 {
			t.Errorf("look calls = %d, want 1", m.calls["look"])
		}
		if m.calls["tabs:w2"] != 0 {
			t.Errorf("read tabs of agentless worktree w2")
		}
		if warnings != 1 {
			t.Errorf("warnings = %d, want 1", warnings)
		}

		s.mu.Lock()
		s.eachFrom = time.Now().Add(-LookRetry)
		s.mu.Unlock()
		m.look = func() (Look, error) { return Look{Agents: m.agents, Workspaces: m.wss}, nil }
		if _, err := s.Look(m); err != nil {
			t.Fatal(err)
		}
		if m.calls["look"] != 2 {
			t.Errorf("look calls after retry = %d, want 2", m.calls["look"])
		}
	})

	t.Run("transient Rex failure does not back off or warn", func(t *testing.T) {
		m := &fakeLookMux{
			name:   "rex",
			look:   func() (Look, error) { return Look{}, errors.New("temporary rex error") },
			agents: []Agent{{Name: "one", WorkspaceID: "w1"}},
			wss:    []Workspace{{WorkspaceID: "w1", Worktree: &WorkspaceWorktree{IsLinked: true}}},
			tabs:   map[string][]Tab{"w1": {{TabID: "w1:t2", Label: "review"}}},
		}

		var warnings int
		s := &Snapshotter{OnFallback: func(error) { warnings++ }}
		if _, err := s.Look(m); err != nil {
			t.Fatal(err)
		}
		if warnings != 0 {
			t.Errorf("warnings = %d, want 0 for rex", warnings)
		}

		m.look = func() (Look, error) { return Look{Agents: m.agents, Workspaces: m.wss}, nil }
		if _, err := s.Look(m); err != nil {
			t.Fatal(err)
		}
		if m.calls["look"] != 2 {
			t.Errorf("look calls = %d, want 2 (no backoff for rex)", m.calls["look"])
		}
	})

	t.Run("backend down does not cache fallback", func(t *testing.T) {
		m := &fakeLookMux{
			look:      func() (Look, error) { return Look{}, errors.New("no server") },
			agentsErr: errors.New("no server"),
		}

		var s Snapshotter
		if _, err := s.Look(m); err == nil {
			t.Fatal("expected error")
		}
		if _, err := s.Look(m); err == nil {
			t.Fatal("expected second error")
		}
		if m.calls["look"] != 2 {
			t.Errorf("look calls = %d, want 2", m.calls["look"])
		}
	})

	t.Run("nil snapshotter works for Looker and non-Looker", func(t *testing.T) {
		var nilSnap *Snapshotter
		m := &fakeLookMux{
			look: func() (Look, error) {
				return Look{
					Agents:     []Agent{{Name: "a", WorkspaceID: "w1"}},
					Workspaces: []Workspace{{WorkspaceID: "w1", Worktree: &WorkspaceWorktree{IsLinked: true}}},
					Tabs:       []Tab{{TabID: "t1", WorkspaceID: "w1", Label: "review"}},
				}, nil
			},
		}
		look, err := nilSnap.Look(m)
		if err != nil || len(look.Tabs) != 1 || m.calls["look"] != 1 {
			t.Fatalf("nilSnap Looker: %+v, %v, calls=%v", look, err, m.calls)
		}

		plain := &plainOnlyMux{
			calls:  map[string]int{},
			agents: []Agent{{Name: "a", WorkspaceID: "w1"}},
			wss:    []Workspace{{WorkspaceID: "w1", Worktree: &WorkspaceWorktree{IsLinked: true}}},
			tabs:   map[string][]Tab{"w1": {{TabID: "t1", Label: "review"}}},
		}
		look, err = nilSnap.Look(plain)
		if err != nil || len(look.Tabs) != 1 || plain.calls["tabs:w1"] != 1 {
			t.Fatalf("nilSnap non-Looker: %+v, %v, calls=%v", look, err, plain.calls)
		}
	})

	t.Run("concurrent Try and NoteFallback", func(t *testing.T) {
		m := &fakeLookMux{
			look:   func() (Look, error) { return Look{}, errors.New("unsupported") },
			agents: []Agent{{Name: "a", WorkspaceID: "w1"}},
			wss:    []Workspace{{WorkspaceID: "w1"}},
		}
		var s Snapshotter
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				for range 5 {
					if _, err := s.Look(m); err != nil {
						t.Errorf("concurrent Look: %v", err)
					}
				}
			})
		}
		wg.Wait()
	})
}

func fakeRexSnapshotCLI(tb testing.TB, worktrees int) string {
	tb.Helper()
	dir := tb.TempDir()
	tb.Setenv("XDG_STATE_HOME", dir)
	counter := filepath.Join(dir, "calls")
	repo := filepath.Join(dir, "repo")

	folders := map[string]rexFolder{
		"win:main": {Path: repo, Repo: repo},
	}
	windows := []map[string]any{
		{
			"id":    "win:main",
			"label": "main",
			"blocks": []map[string]any{
				{"id": "block:main", "label": "review", "fg": "claude", "app": "claude-code", "state": "idle", "pwd": repo},
			},
		},
	}
	for i := range worktrees {
		wid := fmt.Sprintf("win:%d", i+1)
		wt := filepath.Join(repo, ".worktrees", fmt.Sprintf("wt-%d", i+1))
		folders[wid] = rexFolder{Path: wt, Repo: repo}
		blocks := []map[string]any{
			{"id": fmt.Sprintf("block:%d-1", i+1), "label": "claude", "fg": "claude", "app": "claude-code", "state": "working", "pwd": wt},
		}
		if i%2 == 0 {
			blocks = append(blocks, map[string]any{
				"id": fmt.Sprintf("block:%d-2", i+1), "label": "review", "fg": "codex", "app": "codex", "state": "working", "pwd": wt,
			})
		}
		windows = append(windows, map[string]any{
			"id":     wid,
			"label":  fmt.Sprintf("wt-%d", i+1),
			"blocks": blocks,
		})
	}
	saveRexFolders(folders)
	setRexAgentName("block:1-1", "custom-name")
	setRexAgentName("block:stale", "gone-agent")

	payload, err := json.Marshal(map[string]any{
		"sessions": []map[string]any{
			{"id": "ses:1", "label": "repo", "windows": windows},
		},
	})
	if err != nil {
		tb.Fatal(err)
	}
	snapFile := filepath.Join(dir, "snapshot.json")
	if err := os.WriteFile(snapFile, payload, 0o644); err != nil {
		tb.Fatal(err)
	}

	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$*\" >> %q\ncat %q\n", counter, snapFile)
	if err := os.WriteFile(filepath.Join(dir, "rex"), []byte(script), 0o755); err != nil {
		tb.Fatal(err)
	}
	tb.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return counter
}

func TestRexLook(t *testing.T) {
	counter := fakeRexSnapshotCLI(t, 3)

	look, err := (Rex{}).Look()
	if err != nil {
		t.Fatal(err)
	}

	data, _ := os.ReadFile(counter)
	calls := 0
	for _, b := range data {
		if b == '\n' {
			calls++
		}
	}
	if calls != 1 {
		t.Fatalf("Rex.Look invoked rex %d times, want 1", calls)
	}
	if _, err := os.Stat(rexAgentFile("block:stale")); !os.IsNotExist(err) {
		t.Errorf("Rex.Look did not clean up stale agent name file")
	}

	wss, err := (Rex{}).Workspaces()
	if err != nil {
		t.Fatal(err)
	}
	agents, err := (Rex{}).Agents()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(look.Workspaces, wss) {
		t.Errorf("Workspaces differ:\nLook: %+v\nWant: %+v", look.Workspaces, wss)
	}
	if !reflect.DeepEqual(look.Agents, agents) {
		t.Errorf("Agents differ:\nLook: %+v\nWant: %+v", look.Agents, agents)
	}

	// Main checkout's "review" tab is excluded by WorktreeReviewTabs; linked worktree's is included.
	rev := WorktreeReviewTabs(look.Workspaces, look.Agents, look.Tabs)
	if rev["block:main"] {
		t.Errorf("main checkout review tab was treated as a worktree reviewer: %v", rev)
	}
	if !rev["block:1-2"] || !rev["block:3-2"] || len(rev) != 2 {
		t.Errorf("WorktreeReviewTabs = %v, want block:1-2 and block:3-2", rev)
	}
}

func BenchmarkMuxLook(b *testing.B) {
	b.Run("Plain_10_worktrees", func(b *testing.B) {
		b.Setenv("XDG_STATE_HOME", b.TempDir())
		var p Plain
		repo := b.TempDir()
		for i := range 10 {
			wt := filepath.Join(repo, fmt.Sprintf("wt-%d", i+1))
			o, err := p.WorktreeOpen(repo, wt, fmt.Sprintf("wt-%d", i+1))
			if err != nil {
				b.Fatal(err)
			}
			_, err = p.TabCreate(o.Workspace.WorkspaceID, wt, "review", nil)
			if err != nil {
				b.Fatal(err)
			}
		}
		// Mark each primary tab as a finished agent so WorktreesWithAgent includes all 10.
		unlock, err := plainLock()
		if err != nil {
			b.Fatal(err)
		}
		st := loadPlainState()
		for i := range st.Tabs {
			if st.Tabs[i].Label == "shell" {
				st.Tabs[i].AgentName = "agent"
				st.Tabs[i].AgentKind = "claude"
				st.Tabs[i].Done = true
			}
		}
		if err := savePlainState(st); err != nil {
			unlock()
			b.Fatal(err)
		}
		unlock()

		b.Run("separate", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				wss, err := p.Workspaces()
				if err != nil {
					b.Fatal(err)
				}
				agents, err := p.Agents()
				if err != nil {
					b.Fatal(err)
				}
				_ = WorktreeTabs(p, wss, agents)
			}
		})

		b.Run("snapshot", func(b *testing.B) {
			b.ReportAllocs()
			var s Snapshotter
			for b.Loop() {
				if _, err := s.Look(p); err != nil {
					b.Fatal(err)
				}
			}
		})
	})

	b.Run("Rex_10_worktrees", func(b *testing.B) {
		counter := fakeRexSnapshotCLI(b, 10)
		var x Rex

		b.Run("separate", func(b *testing.B) {
			_ = os.WriteFile(counter, nil, 0o644)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				wss, err := x.Workspaces()
				if err != nil {
					b.Fatal(err)
				}
				agents, err := x.Agents()
				if err != nil {
					b.Fatal(err)
				}
				_ = WorktreeTabs(x, wss, agents)
			}
			b.StopTimer()
			data, _ := os.ReadFile(counter)
			calls := 0
			for _, c := range data {
				if c == '\n' {
					calls++
				}
			}
			b.ReportMetric(float64(calls)/float64(b.N), "rex-calls/op")
		})

		b.Run("snapshot", func(b *testing.B) {
			_ = os.WriteFile(counter, nil, 0o644)
			b.ReportAllocs()
			var s Snapshotter
			b.ResetTimer()
			for b.Loop() {
				if _, err := s.Look(x); err != nil {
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
			b.ReportMetric(float64(calls)/float64(b.N), "rex-calls/op")
		})
	})
}
