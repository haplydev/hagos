package phone

import (
	"encoding/json"
	"net"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

// appMux has one agent, p1, in cwd.
type appMux struct {
	mux.Mux
	cwd, status string
}

func (m *appMux) Agents() ([]mux.Agent, error) {
	return []mux.Agent{{PaneID: "p1", WorkspaceID: "ws1", Cwd: m.cwd, AgentStatus: m.status}}, nil
}
func (m *appMux) Workspaces() ([]mux.Workspace, error) { return nil, nil }

type appTest struct {
	t    *testing.T
	rm   *Server
	m    *appMux
	wt   string
	look AppLook
	cfg  config.Config

	ran    [][]string
	script string // what the fake hagos runs
}

func newAppTest(t *testing.T) *appTest {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	primary := filepath.Join(t.TempDir(), "myapp")
	wt := filepath.Join(primary, ".worktrees", "feat")
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", primary},
		{"-C", primary, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"},
		{"-C", primary, "worktree", "add", "-q", "-b", "you/feat", wt},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	r, err := git.Find(wt)
	if err != nil {
		t.Fatal(err)
	}

	e := &appTest{t: t, wt: r.Checkout, m: &appMux{cwd: r.Checkout, status: "done"}, script: "true"}
	e.cfg = config.Config{Dev: "pnpm dev", WebPort: "PORT"}
	e.rm = New(Deps{
		Mux:     e.m,
		Session: "s1",
		CfgFor:  func(*git.Repo) config.Config { return e.cfg },
		AppLook: func(mux.Agent, *git.Repo) AppLook { return e.look },
	})
	e.rm.hagosCmd = func(args []string) *exec.Cmd {
		e.ran = append(e.ran, args)
		return exec.Command("/bin/sh", "-c", e.script)
	}
	return e
}

func (e *appTest) do(method, path, body string) (int, string) {
	rec := httptest.NewRecorder()
	e.rm.Mux().ServeHTTP(rec, httptest.NewRequest(method, "/api/agents/"+path, strings.NewReader(body)))
	return rec.Code, strings.TrimSpace(rec.Body.String())
}

func (e *appTest) state() AppState {
	e.t.Helper()
	code, body := e.do("GET", "p1/app", "")
	var st AppState
	if err := json.Unmarshal([]byte(body), &st); code != 200 || err != nil {
		e.t.Fatalf("GET app: %d %s", code, body)
	}
	return st
}

// ended waits for the command that runs.
func (e *appTest) ended() AppState {
	e.t.Helper()
	for range 500 {
		if st := e.state(); st.State != "starting" && st.State != "stopping" {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.t.Fatal("it still runs after 5 s")
	return AppState{}
}

func TestOpenAndStopApp(t *testing.T) {
	e := newAppTest(t)
	hold := filepath.Join(t.TempDir(), "go")
	e.script = "while [ ! -e " + hold + " ]; do sleep 0.01; done"

	for range 2 { // a second tap starts nothing more
		if code, body := e.do("POST", "p1/app", "{}"); code != 200 || !strings.Contains(body, `"starting"`) {
			t.Fatalf("open: %d %s", code, body)
		}
	}
	// It does not hold back a start of new work.
	if !e.rm.startMu.TryLock() {
		t.Fatal("it holds startMu")
	}
	e.rm.startMu.Unlock()

	app, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	url := "https://mac.tail1.ts.net:8443"
	config.SaveShare(config.ShareState{Path: e.wt, URL: url, Port: 8443, Backend: app.Addr().(*net.TCPAddr).Port})
	if out, err := exec.Command("touch", hold).CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	if st := e.ended(); st != (AppState{State: "on", URL: url}) {
		t.Errorf("open: %+v", st)
	}

	app.Close() // its dev server stopped, and the share is there
	if st := e.state(); st != (AppState{State: "off", URL: url}) {
		t.Errorf("a dead server: %+v", st)
	}

	config.ForgetShare(e.wt)
	if code, body := e.do("POST", "p1/app/stop", "{}"); code != 200 {
		t.Fatalf("stop: %d %s", code, body)
	}
	if st := e.ended(); st != (AppState{State: "off"}) {
		t.Errorf("stop: %+v", st)
	}
	want := [][]string{{"share", e.wt, "--stop-idle", "--session", "s1"}, {"unshare", e.wt, "--session", "s1"}}
	if !slices.EqualFunc(e.ran, want, slices.Equal) {
		t.Errorf("ran %q, want %q", e.ran, want)
	}
}

func TestOpenAppSaysWhyItFailed(t *testing.T) {
	e := newAppTest(t)
	e.script = `echo "Started it"; echo "` + ServerSaid + `"; echo "  Error: no DATABASE_URL"; echo "hagos: the dev server did not answer" >&2; exit 1`

	e.do("POST", "p1/app", "{}")
	st := e.ended()

	want := "the dev server did not answer\n" + ServerSaid + "\n  Error: no DATABASE_URL"
	if st.State != "off" || st.Error != want {
		t.Errorf("state = %q, error = %q, want %q", st.State, st.Error, want)
	}
	// A new try that works takes the error away.
	e.script = "true"
	e.do("POST", "p1/app", "{}")
	if st := e.ended(); st.Error != "" {
		t.Errorf("error after a good try: %q", st.Error)
	}
}

// While the agent works, a restart of its dev server needs your yes.
func TestOpenAppAsksBeforeARestart(t *testing.T) {
	for _, c := range []struct {
		name   string
		path   string
		look   AppLook
		status string
		body   string
		asks   bool
	}{
		{"open restarts", "p1/app", AppLook{OpenRestarts: true}, "working", "{}", true},
		{"stop restarts", "p1/app/stop", AppLook{StopRestarts: true}, "working", "{}", true},
		{"you said yes", "p1/app", AppLook{OpenRestarts: true}, "working", `{"restart":true}`, false},
		{"the agent is done", "p1/app", AppLook{OpenRestarts: true}, "done", "{}", false},
		{"open does not restart", "p1/app", AppLook{StopRestarts: true}, "working", "{}", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newAppTest(t)
			e.look, e.m.status = c.look, c.status

			code, body := e.do("POST", c.path, c.body)
			e.ended()

			if asks := code == 409 && body == `{"restart":true}`; asks != c.asks || len(e.ran) == 0 != c.asks {
				t.Errorf("%d %s, ran %q", code, body, e.ran)
			}
		})
	}
}

func TestOpenAppRefuses(t *testing.T) {
	e := newAppTest(t)
	refused := func(path, body, want string, code int) {
		t.Helper()
		if got, text := e.do("POST", path, body); got != code || !strings.Contains(text, want) {
			t.Errorf("%s %s: %d %s", path, body, got, text)
		}
	}
	refused("gone/app", "{}", "gone", 404)
	refused("p1@vm-1/app", "{}", "gone", 404)
	refused("p1/app", "", "send {}", 400)

	e.cfg.Dev = ""
	refused("p1/app", "{}", "no dev command", 400)
	e.cfg.WebPort = ""
	refused("p1/app", "{}", "no web_port", 400)
	e.cfg = config.Config{Dev: "pnpm dev", WebPort: "PORT"}
	e.m.cwd = filepath.Dir(filepath.Dir(e.wt))
	refused("p1/app", "{}", "main checkout", 400)
	if len(e.ran) != 0 {
		t.Errorf("ran %q", e.ran)
	}
}

// The button shows only where it works.
func TestCanOpenInTheAgentRow(t *testing.T) {
	e := newAppTest(t)
	row := func(path string) bool { return e.rm.agentRow(mux.Agent{PaneID: "p1"}, path, false).CanOpen }

	if !row(e.wt) {
		t.Error("no button in a worktree")
	}
	if row(filepath.Dir(filepath.Dir(e.wt))) {
		t.Error("a button in the main checkout")
	}
	e.cfg.Dev = ""
	if row(e.wt) {
		t.Error("a button without a dev command")
	}
}
