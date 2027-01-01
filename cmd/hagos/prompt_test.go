package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/usage"
)

// promptMux is a Mux with one workspace: an author agent and a reviewer in
// a "review" tab. The methods prompt does not use are left nil.
type promptMux struct {
	mux.Mux
	author, reviewer mux.Agent
	here             string   // PaneHere
	waits            []string // the states AgentWait returns, in turn
	prompts          []string // pane: text, as AgentPrompt got them
	writeLog         func()   // runs when the agent is done, like the harness writing its log
}

func (m *promptMux) PaneHere() string { return m.here }

func (m *promptMux) Agents() ([]mux.Agent, error) { return []mux.Agent{m.reviewer, m.author}, nil }

func (m *promptMux) Tabs(string) ([]mux.Tab, error) {
	return []mux.Tab{{TabID: "t1", WorkspaceID: "w1"}, {TabID: "t2", WorkspaceID: "w1", Label: "review"}}, nil
}

func (m *promptMux) AgentPrompt(target, text string) error {
	m.prompts = append(m.prompts, target+": "+text)
	return nil
}

func (m *promptMux) AgentWait(target string, _ time.Duration, until ...string) (mux.Agent, error) {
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
		author:   mux.Agent{Kind: "claude", PaneID: "w1:p1", TabID: "t1", WorkspaceID: "w1", AgentStatus: status},
		reviewer: mux.Agent{Kind: "codex", PaneID: "w1:p2", TabID: "t2", WorkspaceID: "w1", AgentStatus: "idle"},
	}
}

// A prompt goes to the author, never the reviewer, and only when it can
// take one.
func TestPromptRefuses(t *testing.T) {
	wt := t.TempDir()
	tg := &target{path: filepath.Join(wt, "eng-1"), branch: "you/eng-1", ws: "w1", repo: &git.Repo{Name: "myapp"}}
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
	if err := none.promptAgent(tg, "explain it", false); err == nil || !strings.Contains(err.Error(), "no agent runs in eng-1; start one with: hagos -r myapp -b you/eng-1") {
		t.Errorf("no agent: err = %v", err)
	}
}

// --wait waits for the turn to start and end, also when the agent stops to
// ask something in between, then prints its last reply.
func TestPromptWait(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	wt := filepath.Join(home, "dev", "myapp", ".worktrees", "eng-1")
	tg := &target{path: wt, branch: "you/eng-1", ws: "w1", repo: &git.Repo{}}
	logDir := usage.ClaudeLogDir(wt)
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
	if got, ok := logReply(path, "do more\nwith details"); !ok || got.reply != "done" || got.first != "start" {
		t.Errorf("logReply = %+v, %v; want done", got, ok)
	}
	if got, ok := logReply(path, "something else"); ok || got.reply != "" {
		t.Errorf("a log without the prompt gave %q", got.reply)
	}
}

// Most of a session log has no text to read: what the tools answered, and
// copies of what went to the API. Which messages count is the same however
// long those lines are, and however the JSON is spaced.
func TestReadLogText(t *testing.T) {
	image := strings.Repeat("iVBORw0KGgo", 100)
	tests := []struct{ name, line, want string }{
		{"text block", `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"hi"}]}}`, "user: hi"},
		{"string", `{"type":"user","message":{"role":"user","content":"hi"}}`, "user: hi"},
		{"string, spaced", `{"type": "user", "message": {"role": "user", "content" :` + "\t" + `"hi"}}`, "user: hi"},
		{"text block, spaced", `{ "type": "assistant", "message": { "role": "assistant", "content": [ { "type": "text", "text": "hi" } ] } }`, "assistant: hi"},
		{"string after an answer with blocks", `{"type":"user","toolUseResult":{"content":[1]},"message":{"role":"user","content":"hi"}}`, "user: hi"},
		{"Pi", `{"type":"message","message":{"role":"user","content":[{"type":"text","text":"hi"}]}}`, "user: hi"},
		{"text beside an image", `{"type":"user","message":{"role":"user","content":[{"type":"image","source":{"type":"base64","data":"` + image + `"}},{"type":"text","text":"look"}]}}`, "user: look"},
		{"quotes an API copy", `{"type":"user","message":{"role":"user","content":"{\"type\":\"api-request-blob\"}"}}`, `user: {"type":"api-request-blob"}`},

		{"image from a tool", `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":[{"type":"image","source":{"type":"base64","data":"` + image + `"}}]}]},"toolUseResult":{"type":"image","file":{"base64":"` + image + `"}}}`, ""},
		{"text from a tool", `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":[{"type":"text","text":"ok"}]}]}}`, ""},
		{"string from a tool", `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"ok"}]}}`, ""},
		{"tool call", `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","name":"Write","input":{"content":"hi"}}]}}`, ""},
		{"API copy", `{"type":"api-request-blob","hash":"1","message":{"role":"user","content":"hi"}}`, ""},
		{"API copy, type last", `{"hash":"1","message":{"role":"user","content":"hi"},"type":"api-request-blob"}`, ""},
		{"no content", `{"type":"user","message":{"role":"user","content":null}}`, ""},
		{"cut short", `{"type":"user","message":{"role":"user","content":"hi"`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ""
			readLogLine([]byte(tt.line+"\n"), func(m logMessage, _ bool) { got += m.role + ": " + m.text })

			if got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// Lines that are big and have no text are skipped without reading their JSON,
// which allocates.
func TestReadLogSkipsBigLines(t *testing.T) {
	image := `{"type":"image","source":{"type":"base64","data":"` + strings.Repeat("iVBORw0KGgo", 100) + `"}}`
	message := `"message":{"role":"user","content":[{"type":"tool_result","content":[` + image + `]}]}}`
	for name, line := range map[string]string{
		"image from a tool": `{"type":"user",` + message,
		"API copy":          `{"type":"api-request-blob","hash":"1",` + message,
	} {
		t.Run(name, func(t *testing.T) {
			data := []byte(line)

			allocs := testing.AllocsPerRun(10, func() {
				readLogLine(data, func(logMessage, bool) { t.Error("the line gave a message") })
			})

			if allocs != 0 {
				t.Errorf("%v allocations, want 0: the line was parsed", allocs)
			}
		})
	}
}

// BenchmarkReadLog reads a session log in which the agent looked at many
// screenshots: 40 of them, 300 kB each.
func BenchmarkReadLog(b *testing.B) {
	image := strings.Repeat("iVBORw0KGgoAAAANSUhEUgAA", 300_000/24)
	result := `[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image","source":{"type":"base64","data":"` + image + `"}}]}]`
	turn := chatLine("user", "", "make the button blue") +
		`{"type":"user","message":{"role":"user","content":` + result + `},"toolUseResult":{"type":"image","file":{"base64":"` + image + `"}}}` + "\n" +
		`{"type":"api-request-blob","hash":"1","message":{"role":"user","content":` + result + `}}` + "\n" +
		chatLine("assistant", "m1", "It is blue now.")
	log := strings.Repeat(turn, 40)

	path := filepath.Join(b.TempDir(), "s1.jsonl")
	if err := os.WriteFile(path, []byte(log), 0o644); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(log)))

	for b.Loop() {
		n := 0
		claudeReadLogFrom(path, 0, func(logMessage) { n++ })
		if n != 80 {
			b.Fatalf("read %d messages, want 80", n)
		}
	}
}

// Only the text is a worktree: prompt "<text>" must not look for a
// worktree called like the text on other machines.
func TestPromptRoute(t *testing.T) {
	a := &app{o: options{args: []string{"prompt", "fix the test"}}, cfg: config.Default()}
	a.cfg.Machines = map[string]config.MachineConfig{"vm-1": {Target: "vm-1"}}
	if routed, err := a.route([]string{"prompt", "fix the test"}); routed || err != nil {
		t.Errorf("route = %v, %v; want it to run here", routed, err)
	}
}

func (m *promptMux) Workspaces() ([]mux.Workspace, error) {
	return []mux.Workspace{{WorkspaceID: "w1", Label: "feat", Worktree: &mux.WorkspaceWorktree{CheckoutPath: m.author.Cwd, IsLinked: true}}}, nil
}

// info -o json is what the Whiteboard plugin knows a worktree by.
func TestInfoJSON(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HAGOS_MACHINE", "mac")
	primary, wt, run := gitRepoWithOrigin(t)
	t.Setenv("HOME", t.TempDir())
	real, _ := filepath.EvalSymlinks(wt)
	for _, dir := range []string{usage.ClaudeLogDir(wt), usage.ClaudeLogDir(real)} {
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "s1.jsonl"), []byte(`{"type":"user","message":{"role":"user","content":"go"}}`+"\n"+
			`{"type":"assistant","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"Done. Open a PR?"}]}}`+"\n"), 0o644)
	}
	os.WriteFile(filepath.Join(primary, ".hagos.toml"), []byte("autonomy = \"draft\"\nplan_gate = \"unattended\"\nauto_pr_feedback = true\nauto_review = true\n[prompts]\nboard = \"Draw {branch}\"\n"), 0o644)
	// What the agent was started with (-c) wins over the repo.
	if _, err := config.SaveWorktreeSettings(wt, map[string]any{"auto_review_rounds": 5, "pr_feedback_bots": []string{"coderabbitai"}}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(wt, "b.txt"), []byte("b\n"), 0o644)
	run(wt, "add", ".")
	run(wt, "commit", "-qm", "work")
	os.MkdirAll(filepath.Join(wt, ".hagos"), 0o755)
	os.WriteFile(filepath.Join(wt, planFile), []byte("Change b.txt.\nconfidence: 3/5\n"), 0o644)
	saveAuto(wt, autoState{SendWaiting: true})                  // auto_review is on: they go first
	planAt := time.Now().Add(time.Minute).Truncate(time.Second) // after the commit
	os.Chtimes(filepath.Join(wt, planFile), planAt, planAt)
	base := strings.TrimSpace(gitOut(t, primary, "rev-parse", "main"))

	h := newPromptMux("idle")
	h.author.Cwd = wt
	a := &app{h: h, o: options{output: "json"}, cfg: config.Default()}
	out := captureStdout(t, func() {
		if err := a.info([]string{wt}); err != nil {
			t.Fatal(err)
		}
	})
	var in worktreeInfo
	if err := json.Unmarshal([]byte(out), &in); err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
	if in.Name != "feat" || in.Machine != "mac" || in.Branch != "you/feat" || in.Base != base || !config.SamePath(in.Path, wt) {
		t.Errorf("info = %+v, want base %s", in, base)
	}
	if in.Agent == nil || in.Agent.Kind != "claude" || in.Agent.Pane != "w1:p1" {
		t.Errorf("agent = %+v, want the author", in.Agent)
	}
	if in.LastReply == nil || in.LastReply.Text != "Done. Open a PR?" || in.LastReply.Truncated {
		t.Errorf("last_reply = %+v, want the agent's answer", in.LastReply)
	}
	if in.Autonomy != "draft" {
		t.Errorf("autonomy = %q, want the repo's draft", in.Autonomy)
	}
	if in.PlanGate != "unattended" {
		t.Errorf("plan_gate = %q, want the repo's unattended", in.PlanGate)
	}
	// auto_pr_feedback is on in the repo, but draft is below pr: the watch does not run it.
	if in.AutoPRFeedback || !in.AutoReview || in.AutoReviewRounds != 5 || !slices.Equal(in.PRFeedbackBots, []string{"coderabbitai"}) {
		t.Errorf("settings: auto_pr_feedback %v, auto_review %v, rounds %d, bots %v; want false, true, 5 (-c), [coderabbitai] (-c)",
			in.AutoPRFeedback, in.AutoReview, in.AutoReviewRounds, in.PRFeedbackBots)
	}
	if in.Reviewing || !in.ReviewWaiting {
		t.Errorf("reviewing %v, review_waiting %v; want false (the reviewer is idle), true", in.Reviewing, in.ReviewWaiting)
	}
	if p := in.Plan; p == nil || p.Text != "Change b.txt.\nconfidence: 3/5" || p.Confidence != 3 || !p.At.Equal(planAt) || !p.Ready {
		t.Errorf("plan = %+v", p)
	}
	if in.Prompts["board"] != "Draw {branch}" || in.Vars["branch"] != "you/feat" || in.Vars["repo"] == "" {
		t.Errorf("prompts = %v, vars = %v", in.Prompts, in.Vars)
	}
}

// info -o json gives [] for no bots, the repo's settings with no -c, and
// says when a reviewer works or waits for input.
func TestInfoJSONReviewing(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	primary, wt, _ := gitRepoWithOrigin(t)
	t.Setenv("HOME", t.TempDir())
	os.WriteFile(filepath.Join(primary, ".hagos.toml"), []byte("autonomy = \"pr\"\nauto_pr_feedback = true\nauto_fix_checks = true\n"), 0o644)
	os.MkdirAll(filepath.Join(wt, ".hagos"), 0o755)
	saveAuto(wt, autoState{SendWaiting: true}) // with auto_review off, the watch never sends them
	for _, c := range []struct {
		status string
		want   bool
	}{{"working", true}, {"blocked", true}, {"idle", false}, {"done", false}} {
		h := newPromptMux("idle")
		h.author.Cwd = wt
		h.reviewer.AgentStatus = c.status
		a := &app{h: h, o: options{output: "json"}, cfg: config.Default()}
		out := captureStdout(t, func() {
			if err := a.info([]string{wt}); err != nil {
				t.Fatal(err)
			}
		})
		var raw map[string]any
		if err := json.Unmarshal([]byte(out), &raw); err != nil {
			t.Fatalf("%v:\n%s", err, out)
		}
		if raw["reviewing"] != c.want {
			t.Errorf("reviewer %s: reviewing = %v, want %v", c.status, raw["reviewing"], c.want)
		}
		if bots, ok := raw["pr_feedback_bots"].([]any); !ok || len(bots) != 0 {
			t.Errorf("pr_feedback_bots = %#v, want []", raw["pr_feedback_bots"])
		}
		if raw["review_waiting"] != false {
			t.Errorf("review_waiting = %v with auto_review off", raw["review_waiting"])
		}
		if raw["auto_fix_checks"] != true {
			t.Errorf("auto_fix_checks = %v, want true", raw["auto_fix_checks"])
		}
		if raw["auto_pr_feedback"] != true || raw["auto_review"] != false || raw["auto_review_rounds"] != 2.0 {
			t.Errorf("settings = %v %v %v, want true false 2", raw["auto_pr_feedback"], raw["auto_review"], raw["auto_review_rounds"])
		}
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

// info -o json has the author's answer to its last prompt: not a
// reviewer's, not an older one, and the end of it when it is long.
func TestLatestReply(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	wt := filepath.Join(home, "dev", "myapp", ".worktrees", "eng-1")
	logDir := usage.ClaudeLogDir(wt)
	os.MkdirAll(logDir, 0o755)
	write := func(name string, age time.Duration, lines ...string) {
		path := filepath.Join(logDir, name)
		os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
		os.Chtimes(path, time.Now().Add(-age), time.Now().Add(-age))
	}
	review := reviewMark(config.Default())

	if got := latestReply("claude", wt, review); got != nil {
		t.Errorf("no logs: %+v, want nil", got)
	}
	if got := latestReply("codex", wt, review); got != nil {
		t.Errorf("codex has no last_reply: %+v, want nil", got)
	}

	write("old.jsonl", time.Hour,
		`{"type":"user","message":{"role":"user","content":"an old session"}}`,
		`{"type":"assistant","message":{"id":"m0","role":"assistant","content":[{"type":"text","text":"an old answer"}]}}`)
	write("s1.jsonl", time.Minute,
		`{"type":"user","message":{"role":"user","content":"fix the login"}}`,
		`{"type":"assistant","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"Fixed it."}]}}`,
		`{"type":"user","message":{"role":"user","content":"and open a PR"}}`,
		`{"type":"assistant","timestamp":"2026-11-30T10:00:00Z","message":{"id":"m2","role":"assistant","content":[{"type":"text","text":"Tests pass."}]}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"ok"}]}}`,
		`{"type":"assistant","timestamp":"2026-11-30T10:01:00Z","message":{"id":"m3","role":"assistant","content":[{"type":"text","text":"Should I open the PR?"}]}}`,
		`{"type":"user","isMeta":true,"message":{"role":"user","content":"<local-command-caveat>Caveat</local-command-caveat>"}}`,
		`{"type":"user","message":{"role":"user","content":"<command-name>/cost</command-name>"}}`,
		`{"type":"user","message":{"role":"user","content":"<local-command-stdout>$1.20</local-command-stdout>"}}`,
		`{"type":"user","message":{"role":"user","content":"<bash-input>git status</bash-input>"}}`,
		`{"type":"user","message":{"role":"user","content":"<bash-stdout>clean</bash-stdout><bash-stderr></bash-stderr>"}}`)
	// A reviewer of the same harness, started later: same folder, newer log.
	write("review.jsonl", 0,
		`{"type":"user","message":{"role":"user","content":"Review the changes on branch you/eng-1 like a careful senior engineer.\n\nMore"}}`,
		`{"type":"assistant","message":{"id":"r1","role":"assistant","content":[{"type":"text","text":"No findings."}]}}`)

	// A reviewer with the default prompt, too long to type: the short line.
	write("review-long.jsonl", 0,
		`{"type":"user","message":{"role":"user","content":"Your task is in .hagos/prompt-review-eng-1-0a1b2c3d.md. Read it and do what it says."}}`,
		`{"type":"assistant","message":{"id":"r2","role":"assistant","content":[{"type":"text","text":"Findings in review.md."}]}}`)

	got := latestReply("claude", wt, review)
	if got == nil || got.Text != "Should I open the PR?" || got.Truncated || got.At == nil || !got.At.Equal(time.Date(2026, 11, 30, 10, 1, 0, 0, time.UTC)) {
		t.Errorf("latestReply = %+v, want the answer to the last prompt", got)
	}

	// Very long: the end, where the question is, and it says so.
	long := strings.Repeat("ø", replyMax) + " Go on?"
	write("s1.jsonl", time.Minute,
		`{"type":"user","message":{"role":"user","content":"go"}}`,
		`{"type":"assistant","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"`+long+`"}]}}`)
	got = latestReply("claude", wt, review)
	if got == nil || !got.Truncated || len([]rune(got.Text)) != replyMax || !strings.HasSuffix(got.Text, " Go on?") || got.At != nil {
		t.Errorf("long reply: %+v, want the last %d characters, truncated", got, replyMax)
	}

	// A new prompt with no answer yet: no reply, not the one before it.
	write("s1.jsonl", time.Minute,
		`{"type":"user","message":{"role":"user","content":"go"}}`,
		`{"type":"assistant","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"Done."}]}}`,
		`{"type":"user","message":{"role":"user","content":"now the tests"}}`,
		`{"type":"assistant","message":{"id":"m2","role":"assistant","content":[{"type":"tool_use","name":"Bash"}]}}`)
	if got := latestReply("claude", wt, review); got != nil {
		t.Errorf("no answer yet: %+v, want nil", got)
	}
}

// reviewMark is the review prompt up to its first placeholder, or "" when
// that is too short to tell a reviewer by.
func TestReviewMark(t *testing.T) {
	cfg := config.Default()
	if got := reviewMark(cfg); got != "Review the changes on branch" {
		t.Errorf("default: %q", got)
	}
	cfg.Prompts = map[string]string{"review": "{branch}: review it"}
	if got := reviewMark(cfg); got != "" {
		t.Errorf("starts with a placeholder: %q, want empty", got)
	}
	cfg.Prompts = map[string]string{"review": "Check this branch carefully\nfor {branch}"}
	if got := reviewMark(cfg); got != "Check this branch carefully" {
		t.Errorf("custom: %q", got)
	}
}

// The hint starts the agent in the same worktree: -b keeps a name without a
// slash as it is only with --base origin/<name>.
func TestRestartCommand(t *testing.T) {
	for branch, want := range map[string]string{
		"you/eng-1": "hagos -r myapp -b you/eng-1",
		"fix-login": "hagos -r myapp -b fix-login --base origin/fix-login",
	} {
		tg := &target{branch: branch, repo: &git.Repo{Name: "myapp"}}
		if got := restartCommand(tg); got != want {
			t.Errorf("%s: %q, want %q", branch, got, want)
		}
		a := &app{o: options{branch: branch}, cfg: config.Config{BranchPrefix: "you/"}}
		if got := strings.Fields(restartCommand(tg)); len(got) == 7 && got[5] == "--base" {
			a.o.base = got[6]
		}
		if got := a.branchName(); got != branch {
			t.Errorf("%s: -b gives branch %q", branch, got)
		}
	}
}
