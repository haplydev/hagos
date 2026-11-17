package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// promptMux is a Mux with one workspace: an author agent and a reviewer in
// a "review" tab. The methods prompt does not use are left nil.
type promptMux struct {
	Mux
	author, reviewer Agent
	here             string   // PaneHere
	waits            []string // the states AgentWait returns, in turn
	prompts          []string // pane: text, as AgentPrompt got them
	writeLog         func()   // runs when the agent is done, like the harness writing its log
}

func (m *promptMux) PaneHere() string { return m.here }

func (m *promptMux) Agents() ([]Agent, error) { return []Agent{m.reviewer, m.author}, nil }

func (m *promptMux) Tabs(string) ([]Tab, error) {
	return []Tab{{TabID: "t1", WorkspaceID: "w1"}, {TabID: "t2", WorkspaceID: "w1", Label: "review"}}, nil
}

func (m *promptMux) AgentPrompt(target, text string) error {
	m.prompts = append(m.prompts, target+": "+text)
	return nil
}

func (m *promptMux) AgentWait(target string, _ time.Duration, until ...string) (Agent, error) {
	ag := m.author
	if len(m.waits) > 0 {
		ag.AgentStatus, m.waits = m.waits[0], m.waits[1:]
	}
	if ag.AgentStatus == "idle" && m.writeLog != nil {
		m.writeLog()
	}
	return ag, nil
}

func newPromptMux(status string) *promptMux {
	return &promptMux{
		author:   Agent{Kind: "claude", PaneID: "w1:p1", TabID: "t1", WorkspaceID: "w1", AgentStatus: status},
		reviewer: Agent{Kind: "codex", PaneID: "w1:p2", TabID: "t2", WorkspaceID: "w1", AgentStatus: "idle"},
	}
}

// A prompt goes to the author, never the reviewer, and only when it can
// take one.
func TestPromptRefuses(t *testing.T) {
	wt := t.TempDir()
	tg := &target{path: filepath.Join(wt, "eng-1"), branch: "you/eng-1", ws: "w1", repo: &Repo{}}
	for _, c := range []struct {
		status, here, want string
	}{
		{"working", "", "the agent in eng-1 is still working; run this when it is done"},
		{"blocked", "", "the agent in eng-1 is waiting for your input; answer it first"},
		{"idle", "w1:p1", "you are the agent in eng-1"},
	} {
		h := newPromptMux(c.status)
		h.here = c.here
		err := (&app{h: h}).promptAgent(tg, "explain it", false)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want %q", c.status, err, c.want)
		}
		if len(h.prompts) > 0 {
			t.Errorf("%s: a prompt was sent: %v", c.status, h.prompts)
		}
	}
	none := &app{h: &promptMux{}}
	if err := none.promptAgent(tg, "explain it", false); err == nil || !strings.Contains(err.Error(), "no agent runs in eng-1") {
		t.Errorf("no agent: err = %v", err)
	}
}

// --wait waits for the turn to start and end, also when the agent stops to
// ask something in between, then prints its last reply.
func TestPromptWait(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	wt := filepath.Join(home, "dev", "myapp", ".worktrees", "eng-1")
	tg := &target{path: wt, branch: "you/eng-1", ws: "w1", repo: &Repo{}}
	logDir := claudeLogDir(wt)
	if err := os.MkdirAll(filepath.Join(logDir, "s1", "subagents"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(logDir, "old.jsonl")
	os.WriteFile(old, []byte(`{"type":"assistant","message":{"id":"m0","role":"assistant","content":[{"type":"text","text":"an old answer"}]}}`+"\n"), 0o644)
	os.Chtimes(old, time.Now().Add(-time.Hour), time.Now().Add(-time.Hour))

	h := newPromptMux("idle")
	h.waits = []string{"working", "blocked", "working", "idle"}
	h.writeLog = func() {
		log := strings.Join([]string{
			`{"type":"user","message":{"role":"user","content":"explain it"}}`,
			`{"type":"assistant","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"Let me look."}]}}`,
			`{"type":"assistant","message":{"id":"m1","role":"assistant","content":[{"type":"tool_use","name":"Read"}]}}`,
			`{"type":"assistant","isSidechain":true,"message":{"id":"m9","role":"assistant","content":[{"type":"text","text":"a subagent"}]}}`,
			`{"type":"assistant","message":{"id":"m2","role":"assistant","content":[{"type":"thinking","thinking":"hmm"}]}}`,
			`{"type":"assistant","message":{"id":"m2","role":"assistant","content":[{"type":"text","text":"Made the review \"Checkout\"."}]}}`,
			`{"type":"assistant","message":{"id":"m2","role":"assistant","content":[{"type":"text","text":"It is open."}]}}`,
		}, "\n") + "\n"
		os.WriteFile(filepath.Join(logDir, "s1.jsonl"), []byte(log), 0o644)
		// A reviewer started after the commit: same folder, newer log.
		review := filepath.Join(logDir, "review.jsonl")
		os.WriteFile(review, []byte(`{"type":"user","message":{"role":"user","content":"Review the branch"}}`+"\n"+
			`{"type":"assistant","message":{"id":"r1","role":"assistant","content":[{"type":"text","text":"No findings."}]}}`+"\n"), 0o644)
		os.Chtimes(review, time.Now().Add(time.Minute), time.Now().Add(time.Minute))
		os.WriteFile(filepath.Join(logDir, "s1", "subagents", "a.jsonl"), []byte(`{"type":"assistant","message":{"role":"assistant","content":"sub"}}`+"\n"), 0o644)
	}
	out := captureStdout(t, func() {
		if err := (&app{h: h}).promptAgent(tg, "explain it", true); err != nil {
			t.Fatal(err)
		}
	})
	if len(h.prompts) != 1 || h.prompts[0] != "w1:p1: explain it" {
		t.Errorf("prompts = %q, want one to the author", h.prompts)
	}
	if len(h.waits) != 0 {
		t.Errorf("did not wait until the agent was done: %v left", h.waits)
	}
	if want := "Made the review \"Checkout\".\n\nIt is open.\n"; out != want {
		t.Errorf("reply = %q, want %q", out, want)
	}

	// No log written since the prompt: no old answer either.
	h = newPromptMux("idle")
	h.waits = []string{"working", "idle"}
	os.Remove(filepath.Join(logDir, "s1.jsonl"))
	out = captureStdout(t, func() {
		if err := (&app{h: h}).promptAgent(tg, "again", true); err != nil {
			t.Fatal(err)
		}
	})
	if out != "" {
		t.Errorf("printed %q, from a log older than the prompt", out)
	}
}

// Pi's log is {"type":"message","message":{"role":...}}.
func TestLogReplyPi(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	os.WriteFile(path, []byte(strings.Join([]string{
		`{"type":"message","message":{"role":"user","content":[{"type":"text","text":"start"}]}}`,
		`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"first"}]}}`,
		`{"type":"message","message":{"role":"user","content":[{"type":"text","text":"do more\nwith details"}]}}`,
		`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`,
	}, "\n")), 0o644)
	if got, ok := logReply(path, "do more\nwith details"); !ok || got != "done" {
		t.Errorf("logReply = %q, %v; want done", got, ok)
	}
	if got, ok := logReply(path, "something else"); ok || got != "" {
		t.Errorf("a log without the prompt gave %q", got)
	}
}

// Only the text is a worktree: prompt "<text>" must not look for a
// worktree called like the text on other machines.
func TestPromptRoute(t *testing.T) {
	a := &app{o: options{args: []string{"prompt", "fix the test"}}, cfg: defaultConfig()}
	a.cfg.Machines = map[string]MachineConfig{"vm-1": {Target: "vm-1"}}
	if routed, err := a.route([]string{"prompt", "fix the test"}); routed || err != nil {
		t.Errorf("route = %v, %v; want it to run here", routed, err)
	}
}

func (m *promptMux) Workspaces() ([]Workspace, error) {
	return []Workspace{{WorkspaceID: "w1", Label: "feat", Worktree: &WorkspaceWorktree{CheckoutPath: m.author.Cwd, IsLinked: true}}}, nil
}

// info -o json is what the Whiteboard plugin knows a worktree by.
func TestInfoJSON(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("AGENTCTL_MACHINE", "mac")
	primary, wt, run := gitRepoWithOrigin(t)
	os.WriteFile(filepath.Join(primary, ".agentctl.toml"), []byte("[prompts]\nboard = \"Draw {branch}\"\n"), 0o644)
	os.WriteFile(filepath.Join(wt, "b.txt"), []byte("b\n"), 0o644)
	run(wt, "add", ".")
	run(wt, "commit", "-qm", "work")
	base := strings.TrimSpace(gitOut(t, primary, "rev-parse", "main"))

	h := newPromptMux("idle")
	h.author.Cwd = wt
	a := &app{h: h, o: options{output: "json"}, cfg: defaultConfig()}
	out := captureStdout(t, func() {
		if err := a.info([]string{wt}); err != nil {
			t.Fatal(err)
		}
	})
	var in worktreeInfo
	if err := json.Unmarshal([]byte(out), &in); err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
	if in.Name != "feat" || in.Machine != "mac" || in.Branch != "you/feat" || in.Base != base || !samePath(in.Path, wt) {
		t.Errorf("info = %+v, want base %s", in, base)
	}
	if in.Agent == nil || in.Agent.Kind != "claude" || in.Agent.Pane != "w1:p1" {
		t.Errorf("agent = %+v, want the author", in.Agent)
	}
	if in.Prompts["board"] != "Draw {branch}" || in.Vars["branch"] != "you/feat" || in.Vars["repo"] == "" {
		t.Errorf("prompts = %v, vars = %v", in.Prompts, in.Vars)
	}
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}
