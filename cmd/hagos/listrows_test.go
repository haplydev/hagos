package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/usage"
)

// listMux is a variantsMux where tab rev is a reviewer's.
type listMux struct{ variantsMux }

func (m *listMux) Tabs(string) ([]mux.Tab, error) {
	return []mux.Tab{{TabID: "main", Label: "claude"}, {TabID: "rev", Label: "review"}}, nil
}

// listEnv is an app that knows two repos: first with the worktrees feat, two and
// three, and lib with feat. Only the first two have an agent.
func listEnv(t *testing.T) (a *app, m *listMux, first, lib string) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	first, _, run := gitRepoWithOrigin(t)
	lib, _, _ = gitRepoWithOrigin(t)
	for _, p := range []*string{&first, &lib} { // as git names them
		r, err := git.Find(*p)
		if err != nil {
			t.Fatal(err)
		}
		*p = r.Primary
	}
	run(first, "remote", "set-url", "origin", "git@github.com:you/app.git")
	run(lib, "remote", "set-url", "origin", "git@github.com:you/lib.git")
	run(first, "worktree", "add", "-q", "-b", "you/two", filepath.Join(first, ".worktrees", "two"))
	run(first, "worktree", "add", "-q", "-b", "you/three", filepath.Join(first, ".worktrees", "three"))

	cfg := config.Default()
	cfg.RepoPaths, cfg.ReposDirs = []string{first, lib}, nil // not your own repos
	m = &listMux{}
	for i, name := range []string{"feat", "two"} {
		ws := fmt.Sprintf("w%d", i+1)
		m.wss = append(m.wss, mux.Workspace{WorkspaceID: ws,
			Worktree: &mux.WorkspaceWorktree{RepoRoot: first, CheckoutPath: filepath.Join(first, ".worktrees", name), IsLinked: true}})
		m.agents = append(m.agents, mux.Agent{WorkspaceID: ws, TabID: "main", PaneID: ws + ":p1", Name: name, Kind: "claude", AgentStatus: "working"})
	}
	return &app{cfg: cfg, h: m}, m, first, lib
}

func TestListRows(t *testing.T) {
	a, m, first, lib := listEnv(t)
	feat, two := filepath.Join(first, ".worktrees", "feat"), filepath.Join(first, ".worktrees", "two")
	outside := t.TempDir()

	// A second agent in feat, a reviewer in two, one in the main checkout
	// and one outside any repo.
	m.agents = append(m.agents,
		mux.Agent{WorkspaceID: "w1", TabID: "main", PaneID: "w1:p2", Name: "helper", Kind: "codex", AgentStatus: "idle"},
		mux.Agent{WorkspaceID: "w2", TabID: "rev", PaneID: "w2:p2", Name: "reviewer", Kind: "codex", AgentStatus: "working"},
		mux.Agent{WorkspaceID: "w3", PaneID: "w3:p1", Name: "me", Kind: "claude", AgentStatus: "idle", Cwd: first},
		mux.Agent{WorkspaceID: "w4", PaneID: "w4:p1", Name: "out", Kind: "claude", AgentStatus: "idle", Cwd: outside})

	// feat has work to review, and a session that cost something.
	os.WriteFile(filepath.Join(feat, "new.txt"), []byte("new\n"), 0o644)
	writeLines(t, filepath.Join(usage.ClaudeLogDir(feat), "s.jsonl"),
		`{"type":"assistant","timestamp":"2026-12-01T10:00:00Z","requestId":"r1","message":{"id":"m1","model":"claude-opus-4-5","usage":{"input_tokens":1000000,"output_tokens":0}}}`)

	rows, err := a.listRows(true)
	if err != nil {
		t.Fatal(err)
	}

	var got []string
	for _, r := range rows {
		got = append(got, fmt.Sprintf("%s|%s|%s|%s|%s|%s|cost %t, counted %t", r.Agent, r.Status, r.Path, r.Branch, r.Review, r.GitHub, r.Cost != "-", r.CostUSD > 0))
	}
	want := []string{
		"feat|working|" + feat + "|you/feat|needed|you/app|cost true, counted true",
		"two|working|" + two + "|you/two|reviewing|you/app|cost false, counted false",
		// The same worktree again: its cost shows, but counts once.
		"helper|idle|" + feat + "|you/feat|needed|you/app|cost true, counted false",
		"me|idle|" + first + "|main|-|you/app|cost false, counted false",
		"out|idle|" + outside + "|-|-||cost false, counted false",
		"-|stopped|" + filepath.Join(first, ".worktrees", "three") + "|you/three|-|you/app|cost false, counted false",
		"-|stopped|" + filepath.Join(lib, ".worktrees", "feat") + "|you/feat|-|you/lib|cost false, counted false",
	}
	if g, w := strings.Join(got, "\n"), strings.Join(want, "\n"); g != w {
		t.Errorf("rows:\n%s\nwant:\n%s", g, w)
	}

	// Without all, only the worktrees of the repo you are in.
	r, err := git.Find(lib)
	if err != nil {
		t.Fatal(err)
	}
	m.agents = nil

	rows, err = (&app{cfg: a.cfg, h: m, r: r}).listRows(false)
	if err != nil || len(rows) != 1 || rows[0].Path != filepath.Join(lib, ".worktrees", "feat") {
		t.Errorf("in lib: %+v, %v", rows, err)
	}
}

// The path of a repo in the config can be a worktree of it, or a folder in it.
func TestListRowsRepoPath(t *testing.T) {
	a, m, first, _ := listEnv(t)
	m.agents = nil
	sub := filepath.Join(first, "docs")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, name := range []string{"feat", "three", "two"} {
		want = append(want, filepath.Join(first, ".worktrees", name))
	}

	for _, path := range []string{first, filepath.Join(first, ".worktrees", "three"), sub} {
		a.cfg.RepoPaths = []string{path}

		rows, err := a.listRows(true)
		if err != nil {
			t.Fatal(err)
		}

		var got []string
		for _, r := range rows {
			got = append(got, r.Path)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("path %s: rows %v, want %v", path, got, want)
		}
	}
}

// Each row starts several git processes, so the rows must not wait for each
// other: here git status waits until two run at the same time.
func TestListRowsSideBySide(t *testing.T) {
	a, _, _, _ := listEnv(t)
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	script := `#!/bin/sh
case " $* " in *" status "*)
	touch "$DIR/run.$$"
	i=0
	while [ "$(ls "$DIR" | grep -c '^run\.')" -lt 2 ]; do
		i=$((i+1))
		if [ $i -gt 60 ]; then touch "$DIR/alone"; break; fi
		sleep 0.05
	done
esac
exec "$GIT" "$@"
`
	script = strings.NewReplacer("$DIR", dir, `"$GIT"`, config.ShellQuote(gitPath)).Replace(script)
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	rows, err := a.listRows(true)
	if err != nil || len(rows) != 4 {
		t.Fatalf("%d rows, %v", len(rows), err)
	}
	if _, err := os.Stat(filepath.Join(dir, "alone")); err == nil {
		t.Error("git status of one worktree waited for the others to start, and none did")
	}
}

type countingLookMux struct {
	mux.Mux
	calls  map[string]int
	wss    []mux.Workspace
	agents []mux.Agent
	tabs   []mux.Tab
}

func (m *countingLookMux) Name() string { return "herdr" }

func (m *countingLookMux) Look() (mux.Look, error) {
	m.calls["look"]++
	return mux.Look{Workspaces: m.wss, Agents: m.agents, Tabs: m.tabs}, nil
}

func (m *countingLookMux) Workspaces() ([]mux.Workspace, error) {
	m.calls["workspaces"]++
	return m.wss, nil
}

func (m *countingLookMux) Agents() ([]mux.Agent, error) {
	m.calls["agents"]++
	return m.agents, nil
}

func (m *countingLookMux) Tabs(ws string) ([]mux.Tab, error) {
	m.calls["tabs:"+ws]++
	var out []mux.Tab
	for _, tab := range m.tabs {
		if tab.WorkspaceID == ws {
			out = append(out, tab)
		}
	}
	return out, nil
}

func TestSingleMuxLookCallers(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	root := t.TempDir()
	wt1 := filepath.Join(root, "wt-1")
	wt2 := filepath.Join(root, "wt-2")

	m := &countingLookMux{
		calls: map[string]int{},
		wss: []mux.Workspace{
			{WorkspaceID: "w1", Label: "wt-1", Worktree: &mux.WorkspaceWorktree{RepoRoot: root, CheckoutPath: wt1, IsLinked: true}},
			{WorkspaceID: "w2", Label: "wt-2", Worktree: &mux.WorkspaceWorktree{RepoRoot: root, CheckoutPath: wt2, IsLinked: true}},
		},
		agents: []mux.Agent{
			{WorkspaceID: "w1", TabID: "w1:t1", PaneID: "w1:p1", Name: "wt-1", Kind: "claude", AgentStatus: "idle", Cwd: wt1},
			{WorkspaceID: "w1", TabID: "w1:t2", PaneID: "w1:p2", Name: "review", Kind: "codex", AgentStatus: "working", Cwd: wt1},
			{WorkspaceID: "w2", TabID: "w2:t1", PaneID: "w2:p1", Name: "wt-2", Kind: "claude", AgentStatus: "working", Cwd: wt2},
		},
		tabs: []mux.Tab{
			{TabID: "w1:t1", WorkspaceID: "w1", Label: "claude"},
			{TabID: "w1:t2", WorkspaceID: "w1", Label: "review"},
			{TabID: "w2:t1", WorkspaceID: "w2", Label: "claude"},
		},
	}

	cfg := config.Default()
	cfg.RepoPaths, cfg.ReposDirs = nil, nil
	a := &app{cfg: cfg, h: m, looker: &mux.Snapshotter{}}

	rows, err := a.listRows(true)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Pane != "w1:p1" || rows[1].Pane != "w2:p1" {
		t.Fatalf("listRows = %+v, want 2 author rows (reviewer hidden)", rows)
	}
	if m.calls["look"] != 1 || len(m.calls) != 1 {
		t.Fatalf("listRows calls = %v, want only 1 look", m.calls)
	}

	m.calls = map[string]int{}
	if _, err := a.streamRows(nil); err != nil {
		t.Fatal(err)
	}
	if m.calls["look"] != 1 || len(m.calls) != 1 {
		t.Fatalf("streamRows calls = %v, want only 1 look", m.calls)
	}

	m.calls = map[string]int{}
	vl := a.lookNow()
	if !vl.reviewTabs["w1:t2"] || len(vl.reviewTabs) != 1 {
		t.Fatalf("lookNow reviewTabs = %v, want only w1:t2", vl.reviewTabs)
	}
	if m.calls["look"] != 1 || len(m.calls) != 1 {
		t.Fatalf("lookNow calls = %v, want only 1 look", m.calls)
	}

	m.calls = map[string]int{}
	if !a.hasLocal("wt-1") {
		t.Fatal("hasLocal(wt-1) = false, want true")
	}
	if m.calls["look"] != 1 || len(m.calls) != 1 {
		t.Fatalf("hasLocal calls = %v, want only 1 look", m.calls)
	}
}
