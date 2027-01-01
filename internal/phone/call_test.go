package phone

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/voice"
)

// Set once, not for each test: a look for news can end after its test.
func init() { newsEvery, newsStart = 10*time.Millisecond, 2*time.Second }

// callMux has agents whose status the test changes.
type callMux struct {
	mux.Mux
	mu      sync.Mutex
	agents  []mux.Agent
	prompts []string
}

func (m *callMux) Agents() ([]mux.Agent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.agents), nil
}
func (m *callMux) Workspaces() ([]mux.Workspace, error) { return nil, nil }
func (m *callMux) ReadScreen(string, bool, bool) ([]byte, error) {
	return []byte("Allow this command?\n\n  1. Yes\n"), nil
}

func (m *callMux) AgentPrompt(pane, text string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prompts = append(m.prompts, pane+": "+text)
	return nil
}

func (m *callMux) set(pane, status string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.agents {
		if m.agents[i].PaneID == pane {
			m.agents[i].AgentStatus = status
		}
	}
}

// testVoice is a voice that the test speaks for.
type testVoice struct {
	events chan voice.Event
	said   chan string
	once   sync.Once
	setup  voice.Setup
}

func (v *testVoice) Media() string               { return "test" }
func (v *testVoice) Check(context.Context) error { return nil }
func (v *testVoice) Start(_ context.Context, _ voice.Media, s voice.Setup) (voice.Session, error) {
	v.setup = s
	return v, nil
}
func (v *testVoice) Answer() voice.Media        { return voice.Media{Type: "test"} }
func (v *testVoice) ID() string                 { return "call1" }
func (v *testVoice) Events() <-chan voice.Event { return v.events }
func (v *testVoice) Close() {
	v.once.Do(func() { v.events <- voice.Event{Kind: voice.Ended}; close(v.events) })
}
func (v *testVoice) Say(_ context.Context, _, text string) error { v.said <- text; return nil }

type callTest struct {
	t     *testing.T
	rm    *Server
	h     http.Handler
	m     *callMux
	voice *testVoice

	mu     sync.Mutex
	picks  []string // the commands the brain picks, as JSON of a tool call's function
	result string   // what the last command gave
}

// newCallTest is a hub with a voice and a brain of the test, set up as a
// person would: in config.toml.
func newCallTest(t *testing.T) *callTest {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	e := &callTest{t: t, m: &callMux{}, voice: &testVoice{events: make(chan voice.Event, 64), said: make(chan string, 16)}}
	brain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct{ Role, Content string }
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		e.mu.Lock()
		defer e.mu.Unlock()
		if last := body.Messages[len(body.Messages)-1]; last.Role == "tool" {
			e.result = last.Content
		}
		if len(e.picks) == 0 {
			fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}]}`)
			return
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"tool_calls":[{"id":"c","type":"function","function":%s}]}}]}`, e.picks[0])
		e.picks = e.picks[1:]
	}))
	t.Cleanup(brain.Close)

	voice.Providers["test"] = func(config.VoiceConfig) (voice.Provider, error) { return e.voice, nil }
	t.Cleanup(func() { delete(voice.Providers, "test") })
	path := filepath.Join(config.ConfigHome(), "config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	text := fmt.Sprintf("[voice]\nprovider = \"test\"\nlanguage = \"Norwegian\"\nbrain_url = %q\n", brain.URL)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	e.rm = New(Deps{Mux: e.m})
	m := http.NewServeMux()
	e.rm.hubRoutes(m)
	e.h = m
	return e
}

func (e *callTest) do(method, path, body string) (int, string) {
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	return rec.Code, strings.TrimSpace(rec.Body.String())
}

func (e *callTest) dial() {
	e.t.Helper()
	if code, body := e.do("POST", "/api/call", `{"type":"test"}`); code != 200 || !strings.Contains(body, `"call1"`) {
		e.t.Fatalf("call: %d %s", code, body)
	}
	e.t.Cleanup(func() {
		e.do("POST", "/api/call/call1/hangup", "{}")
		for range 500 { // it saves its minutes in the test's folder
			if _, body := e.do("GET", "/api/call/call1", ""); strings.Contains(body, `"ended"`) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		e.t.Error("the call did not end")
	})
}

func (e *callTest) heard() string {
	e.t.Helper()
	select {
	case text := <-e.voice.said:
		return text
	case <-time.After(10 * time.Second):
		e.t.Fatal("the voice got nothing to say")
		return ""
	}
}

// ask says something, has the brain run one command, and gives its result.
func (e *callTest) ask(command string, args map[string]string) string {
	e.t.Helper()
	data, _ := json.Marshal(args)
	pick, _ := json.Marshal(map[string]string{"name": command, "arguments": string(data)})
	e.mu.Lock()
	e.picks = []string{string(pick)}
	e.mu.Unlock()
	e.voice.events <- voice.Event{Kind: voice.Heard, Text: "please"}
	e.voice.events <- voice.Event{Kind: voice.Asked, Ask: "a"}
	e.voice.events <- voice.Event{Kind: voice.Said, Text: e.heard()}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.result
}

func TestCallAgents(t *testing.T) {
	e := newCallTest(t)
	dir := t.TempDir()
	for _, a := range [][2]string{{"p1", "done"}, {"p2", "working"}, {"p3", "blocked"}} {
		cwd := filepath.Join(dir, "fix-"+a[0])
		if err := os.Mkdir(cwd, 0o755); err != nil {
			t.Fatal(err)
		}
		e.m.agents = append(e.m.agents, mux.Agent{PaneID: a[0], Kind: "claude", Name: "fix-" + a[0], Cwd: cwd, AgentStatus: a[1]})
	}
	if code, body := e.do("GET", "/api/call", ""); code != 200 || !strings.Contains(body, `"on":true`) || !strings.Contains(body, `"media":"test"`) {
		t.Fatalf("ready: %d %s", code, body)
	}
	e.dial()
	if s := e.voice.setup; !strings.Contains(s.Instructions, "Speak Norwegian") || !strings.Contains(s.Instructions, "start_work") {
		t.Errorf("the voice is told %q", s.Instructions)
	}

	// First: what comes after a read needs a pause of the voice.
	if got := e.ask("read_reply", map[string]string{"agent": "p3"}); !strings.Contains(got, "Allow this command?\n1. Yes") {
		t.Errorf("read_reply of one that waits: %s", got)
	}

	got := e.ask("list_agents", nil)
	for _, want := range []string{"id p1 ", "| done", "id p2 ", "| working", "id p3 ", "| waits for the person"} {
		if !strings.Contains(got, want) {
			t.Errorf("list_agents misses %q: %s", want, got)
		}
	}

	for _, tt := range []struct{ agent, text, want string }{
		{"p2", "go on", "still works"},
		{"p3", "yes", "in the app"},
		{"p9", "go on", "no agent p9"},
		{"p1", "/hagos destroy", "must start with a word"},
		{"p1", " !rm -rf .", "must start with a word"},
		{"p1", "", "text is missing"},
	} {
		if got := e.ask("prompt_agent", map[string]string{"agent": tt.agent, "text": tt.text}); !strings.HasPrefix(got, "Error: ") || !strings.Contains(got, tt.want) {
			t.Errorf("%q to %s: %s", tt.text, tt.agent, got)
		}
	}
	if len(e.m.prompts) != 0 {
		t.Fatalf("sent %q", e.m.prompts)
	}

	if got := e.ask("prompt_agent", map[string]string{"agent": "p1", "text": "Add a test"}); !strings.HasPrefix(got, "Sent to ") {
		t.Errorf("prompt_agent: %s", got)
	}
	if !slices.Equal(e.m.prompts, []string{"p1: Add a test"}) {
		t.Errorf("sent %q", e.m.prompts)
	}
	// It tells the news by itself, once each.
	e.m.set("p1", "working")
	e.rm.agentList.changed()
	time.Sleep(5 * newsEvery) // a look must see it work
	e.m.set("p1", "blocked")
	if got := e.heard(); !strings.Contains(got, "waits for an answer") {
		t.Errorf("news: %s", got)
	}
	e.m.set("p1", "done")
	if got := e.heard(); !strings.Contains(got, "is done") {
		t.Errorf("news: %s", got)
	}

	code, body := e.do("GET", "/api/call/call1", "")
	if code != 200 || !strings.Contains(body, "Add a test") || strings.Contains(body, "rm -rf") {
		t.Errorf("the page does not show what was done: %d %s", code, body)
	}
}

func TestCallStartsWork(t *testing.T) {
	e := newCallTest(t)
	e.rm.deps.RepoChoices = func(string) (RepoChoices, error) { return RepoChoices{Reason: "Two repos fit."}, nil }
	// findRepos looks on the disk: keep what the test says.
	e.rm.repos, e.rm.reposAt = []string{"me/app", "me/api", "you/api"}, time.Now()
	var mu sync.Mutex
	var ran [][]string
	e.rm.hagosCmd = func(args []string) *exec.Cmd {
		mu.Lock()
		defer mu.Unlock()
		ran = append(ran, args)
		return exec.Command("/bin/sh", "-c", "echo 'no such branch' >&2; exit 1")
	}
	e.dial()

	for _, tt := range []struct{ repo, want string }{
		{"", "Two repos fit."}, {"web", "no repo web"}, {"api", "me/api, you/api"},
	} {
		if got := e.ask("start_work", map[string]string{"task": "Fix the login", "repo": tt.repo}); !strings.Contains(got, tt.want) {
			t.Errorf("repo %q: %s", tt.repo, got)
		}
	}
	if len(ran) != 0 {
		t.Fatalf("started %q", ran)
	}

	if got := e.ask("start_work", map[string]string{"task": "--force it", "repo": "App"}); !strings.Contains(got, "me/app") {
		t.Errorf("start_work: %s", got)
	}
	if got := e.heard(); !strings.Contains(got, "failed") {
		t.Errorf("a start that failed: %s", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ran) != 1 || !slices.Equal(ran[0], []string{"--repo", "me/app", "--work", "--", "--force it"}) {
		t.Errorf("ran %q", ran)
	}

	if got := e.ask("save_draft", map[string]string{"text": "Dark mode"}); !strings.HasPrefix(got, "Saved") {
		t.Errorf("save_draft: %s", got)
	}
	if list := listDrafts(t); len(list) != 1 || list[0].Text != "Dark mode" {
		t.Errorf("drafts %+v", list)
	}
}

// Work you start in a call tells you when it is done, and not an agent with
// the same name in another repo.
func TestCallFollowsNewWork(t *testing.T) {
	e := newCallTest(t)
	e.rm.repos, e.rm.reposAt = []string{"me/app"}, time.Now()
	dir := t.TempDir()
	for pane, repo := range map[string]string{"p1": "api", "p2": "app"} {
		primary := filepath.Join(dir, "github.com", "me", repo)
		wt := filepath.Join(primary, ".worktrees", "fix-login")
		for _, args := range [][]string{
			{"init", "-q", primary},
			{"-C", primary, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"},
			{"-C", primary, "worktree", "add", "-q", "-b", "fix", wt},
		} {
			if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %s", args, out)
			}
		}
		e.m.agents = append(e.m.agents, mux.Agent{PaneID: pane, Kind: "claude", Cwd: wt, AgentStatus: "working"})
	}
	e.rm.hagosCmd = func([]string) *exec.Cmd {
		return exec.Command("echo", "worktree   "+filepath.Join(dir, "fix-login"))
	}
	e.dial()

	e.ask("start_work", map[string]string{"task": "Fix the login", "repo": "app"})
	e.m.set("p1", "blocked")
	time.Sleep(10 * newsEvery)
	e.m.set("p2", "blocked")
	if got := e.heard(); !strings.Contains(got, "fix-login waits for an answer") {
		t.Errorf("news: %s", got)
	}
	select {
	case got := <-e.voice.said:
		t.Errorf("more news: %s", got)
	case <-time.After(10 * newsEvery):
	}
}

// The app's list of another machine's agents can be old. A call looks now: a
// message must not answer a question the agent got since.
func TestCallOtherMachine(t *testing.T) {
	e := newCallTest(t)
	var mu sync.Mutex
	status, old, prompts := "done", false, 0
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPost {
			prompts++
			fmt.Fprint(w, `{"ok":"sent"}`)
			return
		}
		if status == "" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		fmt.Fprintf(w, `{"agents":[{"pane":"w1:p1","name":"eng-1","status":%q}],"old":%t}`, status, old)
	}))
	t.Cleanup(node.Close)
	set := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		status = s
	}
	fleet.SaveAPIAddr("vm-1", strings.TrimPrefix(node.URL, "http://"))
	e.rm.deps.Remotes = func() []fleet.Machine { return []fleet.Machine{{Name: "vm-1", Target: "vm-1"}} }
	path := filepath.Join(config.ConfigHome(), "config.toml")
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text = append(text, "[machines.vm-1]\ntarget = \"vm-1\"\n[machines.vm-2]\ntarget = \"vm-2\"\n"...)
	if err := os.WriteFile(path, text, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 500 {
		if len(e.rm.remoteAgents()) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.dial()

	set("blocked")
	prompt := map[string]string{"agent": "w1:p1@vm-1", "text": "Yes, go on"}
	if got := e.ask("prompt_agent", prompt); !strings.Contains(got, "in the app") || prompts != 0 {
		t.Errorf("an agent that waits since the last look: %s (%d sent)", got, prompts)
	}
	set("done")
	if got := e.ask("prompt_agent", prompt); !strings.HasPrefix(got, "Sent to eng-1") || prompts != 1 {
		t.Errorf("prompt: %s (%d sent)", got, prompts)
	}

	// One the watch does not reach is named too, and this machine is not.
	if got := e.ask("list_agents", nil); !strings.Contains(got, "in the list: vm-2\n") {
		t.Errorf("list_agents with an offline machine: %s", got)
	}

	// A busy machine gives its last answer, where the status can be wrong.
	mu.Lock()
	old = true
	mu.Unlock()
	if got := e.ask("prompt_agent", prompt); !strings.Contains(got, "does not know what eng-1 is doing") || prompts != 1 {
		t.Errorf("an old answer: %s (%d sent)", got, prompts)
	}

	// The machine stops answering: a list says so, and so does the news.
	set("")
	if got := e.ask("list_agents", nil); !strings.Contains(got, "do not answer now") || !strings.Contains(got, "vm-1") {
		t.Errorf("list_agents: %s", got)
	}
	if got := e.heard(); !strings.Contains(got, "does not see what eng-1 does any more") {
		t.Errorf("news: %s", got)
	}
}

func TestCallRoutes(t *testing.T) {
	e := newCallTest(t)
	// The fleet's node API and the Mac key get Mux: calls are not there.
	rec := httptest.NewRecorder()
	e.rm.Mux().ServeHTTP(rec, httptest.NewRequest("POST", "/api/call", strings.NewReader(`{"type":"test"}`)))
	if rec.Code < 400 {
		t.Errorf("Mux serves calls: %d", rec.Code)
	}

	if code, _ := e.do("GET", "/api/call/call1", ""); code != http.StatusNotFound {
		t.Errorf("a call that is not there: %d", code)
	}
	if code, _ := e.do("POST", "/api/call", `{}`); code != http.StatusBadRequest {
		t.Errorf("no offer: %d", code)
	}

	// The app shows its link only when you can call.
	if code, body := e.do("GET", "/api/state", ""); code != 200 || !strings.Contains(body, `"call":true`) {
		t.Errorf("state: %d %s", code, body)
	}

	path := filepath.Join(config.ConfigHome(), "config.toml")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, body := e.do("POST", "/api/call", `{"type":"webrtc","sdp":"x"}`); code != http.StatusConflict || !strings.Contains(body, "hagos phone voice key") {
		t.Errorf("no key: %d %s", code, body)
	}
	if _, body := e.do("GET", "/api/state", ""); !strings.Contains(body, `"call":false`) {
		t.Errorf("state with no key: %s", body)
	}
	if err := os.WriteFile(path, []byte("[voice]\nsecret_key = \"sk-1\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, body := e.do("GET", "/api/call", ""); code != 200 || !strings.Contains(body, "does not load") || strings.Contains(body, "sk-1") {
		t.Errorf("a broken config: %d %s", code, body)
	}
}
