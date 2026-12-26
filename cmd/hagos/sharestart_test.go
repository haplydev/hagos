package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/devenv"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/proxy"
)

// devMux is a mux with one workspace, ws1 on path. Its dev command listens on
// port until its tab is closed, unless broken.
type devMux struct {
	mux.Mux
	path   string
	port   int
	broken bool
	late   time.Duration // how long the dev command boots before it listens
	slow   time.Duration // how long the server runs on after its tab is closed
	noWS   bool          // no workspace is open
	onRun  func()        // called when the dev command starts

	tabs     []mux.Tab
	ran      []string
	closedWS []string
	cwd      string // the folder of pane p1

	mu     sync.Mutex // a late server listens from another goroutine
	listen net.Listener
	runs   int // the number of the server that runs, so a stopped one does not come up late
}

func (m *devMux) Workspaces() ([]mux.Workspace, error) {
	if m.noWS {
		return nil, nil
	}
	return []mux.Workspace{{WorkspaceID: "ws1", Worktree: &mux.WorkspaceWorktree{CheckoutPath: m.path}}}, nil
}
func (m *devMux) Agents() ([]mux.Agent, error)          { return nil, nil }
func (m *devMux) Tabs(string) ([]mux.Tab, error)        { return m.tabs, nil }
func (m *devMux) Name() string                          { return "herdr" }
func (m *devMux) Focus(workspaceID, tabID string) error { return nil }
func (m *devMux) PaneCwd(string) (string, error)        { return m.cwd, nil }

func (m *devMux) WorktreeOpen(_, _, _ string) (*mux.Opened, error) {
	opened := &mux.Opened{}
	opened.Workspace.WorkspaceID = "ws2"
	return opened, nil
}

func (m *devMux) WorkspaceClose(id string) error {
	m.closedWS = append(m.closedWS, id)
	m.tabs = nil
	m.stop()
	return nil
}

func (m *devMux) TabCreate(_, _, label string, _ map[string]string) (*mux.Opened, error) {
	opened := &mux.Opened{}
	opened.Tab.TabID, opened.Tab.Label, opened.RootPane.PaneID = "t1", label, "p1"
	m.tabs = append(m.tabs, mux.Tab{TabID: "t1", Label: label})
	return opened, nil
}

func (m *devMux) TabClose(id string) error {
	m.tabs = slices.DeleteFunc(m.tabs, func(t mux.Tab) bool { return t.TabID == id })
	if m.slow > 0 {
		time.AfterFunc(m.slow, m.stop)
		return nil
	}
	m.stop()
	return nil
}

func (m *devMux) PaneRun(_, command string) error {
	m.ran = append(m.ran, command)
	if m.onRun != nil {
		m.onRun()
	}
	if m.broken {
		return nil
	}
	if m.late == 0 {
		return m.serve()
	}
	m.mu.Lock()
	run := m.runs
	m.mu.Unlock()
	time.AfterFunc(m.late, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.runs == run {
			m.listen, _ = net.Listen("tcp", "localhost:"+strconv.Itoa(m.port))
		}
	})
	return nil
}

func (m *devMux) ReadScreen(string, bool, bool) ([]byte, error) {
	return []byte("$ pnpm dev\n\nError: DATABASE_URL is not set\n"), nil
}

func (m *devMux) serve() (err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.listen, err = net.Listen("tcp", "localhost:"+strconv.Itoa(m.port))
	return err
}

func (m *devMux) running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.listen != nil
}

func (m *devMux) stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.runs++
	if m.listen != nil {
		m.listen.Close()
		m.listen = nil
	}
}

// shareTest is a worktree with a dev server that does not run yet, and a
// Tailscale that serves nothing.
type shareTest struct {
	a         *app
	tg        *target
	m         *devMux
	tailscale string
}

func newShareTest(t *testing.T) *shareTest {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HAGOS_WORKTREE", "")
	dir := fakeTailscale(t)
	_, wt, _ := gitRepoWithOrigin(t)
	r, err := git.Find(wt)
	if err != nil {
		t.Fatal(err)
	}

	l, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()

	cfg := config.Default()
	cfg.EnvFile, cfg.Dev, cfg.WebPort = ".env", "serve {url}", "PORT"
	cfg.Ports = map[string]int{"PORT": port}
	cfg.Env = map[string]string{"PUBLIC_URL": "{url}"}
	cfg.ProxyPort = 1 // no proxy there
	if err := devenv.WriteEnv(r.Checkout, ".env", map[string]string{"PORT": strconv.Itoa(port)}); err != nil {
		t.Fatal(err)
	}

	m := &devMux{path: r.Checkout, port: port}
	t.Cleanup(m.stop)
	oldList, oldWait, oldPoll, oldStop := listenersFn, shareStartWait, shareStartPoll, devStopWait
	t.Cleanup(func() {
		listenersFn, shareStartWait, shareStartPoll, devStopWait = oldList, oldWait, oldPoll, oldStop
	})
	shareStartWait, shareStartPoll = 300*time.Millisecond, 10*time.Millisecond
	listenersFn = func() ([]devenv.Listener, bool) {
		if !m.running() {
			return nil, false
		}
		// No process of this number: stopServers may signal it.
		return []devenv.Listener{{PID: 1 << 30, CWD: r.Checkout, Ports: []int{port}}}, false
	}
	return &shareTest{
		a: &app{h: m}, m: m, tailscale: dir,
		tg: &target{repo: r, cfg: cfg, path: r.Checkout, branch: r.Branch, ws: "ws1"},
	}
}

func (s *shareTest) publicURL() string {
	return devenv.ReadEnv(filepath.Join(s.tg.path, ".env"))["PUBLIC_URL"]
}

// nothingLeft checks that a failed share undid all it did.
func (s *shareTest) nothingLeft(t *testing.T) {
	t.Helper()
	if _, ok := config.LoadShare(s.tg.path); ok {
		t.Error("a share is recorded")
	}
	if served := servedPorts(); len(served) != 0 {
		t.Errorf("Tailscale serves %v", served)
	}
	if len(s.m.tabs) != 0 || s.m.running() {
		t.Errorf("the dev server still runs: %v", s.m.tabs)
	}
	if got := s.publicURL(); strings.Contains(got, "ts.net") {
		t.Errorf("PUBLIC_URL is still %s", got)
	}
}

func TestShareStartsTheDevServer(t *testing.T) {
	s := newShareTest(t)

	out := captureStdout(t, func() {
		if err := s.a.shareOn(s.tg); err != nil {
			t.Fatal(err)
		}
	})
	st, ok := config.LoadShare(s.tg.path)
	if !ok || !st.Started || st.StopIdle || st.Backend != s.m.port || !servedPorts()[st.Port] {
		t.Fatalf("share = %+v %v", st, ok)
	}
	// One start, with the new address: no restart after it.
	if len(s.m.ran) != 1 || s.m.ran[0] != "serve "+st.URL || s.publicURL() != st.URL {
		t.Errorf("ran %q, PUBLIC_URL %s, want %s", s.m.ran, s.publicURL(), st.URL)
	}
	if !strings.Contains(out, "Stop it and its dev server with: hagos unshare") {
		t.Errorf("printed:\n%s", out)
	}

	out = captureStdout(t, func() {
		if err := s.a.unshare(s.tg); err != nil {
			t.Fatal(err)
		}
	})
	s.nothingLeft(t)
	if len(s.m.ran) != 1 || !strings.Contains(out, "the dev server that share started is stopped") {
		t.Errorf("ran %q, printed:\n%s", s.m.ran, out)
	}
}

func TestShareUndoesAFailedStart(t *testing.T) {
	s := newShareTest(t)
	s.m.broken = true

	var err error
	out := captureStdout(t, func() { err = s.a.shareOn(s.tg) })

	if err == nil || !strings.Contains(err.Error(), "did not answer on port") {
		t.Errorf("err = %v", err)
	}
	if !strings.Contains(out, "The dev server said:\n  $ pnpm dev\n  Error: DATABASE_URL is not set\n") {
		t.Errorf("printed:\n%s", out)
	}
	s.nothingLeft(t)
}

func TestShareUndoesWhenTailscaleFails(t *testing.T) {
	s := newShareTest(t)
	os.WriteFile(filepath.Join(s.tailscale, "noserve"), nil, 0o644)

	var err error
	captureStdout(t, func() { err = s.a.shareOn(s.tg) })

	if err == nil || !strings.Contains(err.Error(), "Serve is not enabled") {
		t.Errorf("err = %v", err)
	}
	s.nothingLeft(t)
}

// Ctrl-C, or the phone app that gives up, while it waits for the dev server.
func TestShareStoppedWhileItWaits(t *testing.T) {
	s := newShareTest(t)
	s.m.broken = true
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	var err error
	captureStdout(t, func() {
		_, err = s.a.startForShare(ctx, s.tg, "https://mac.tail1.ts.net:8443", "127.0.0.1", s.m.port)
	})

	if err == nil || !strings.Contains(err.Error(), "stopped again") {
		t.Errorf("err = %v", err)
	}
	s.nothingLeft(t)
}

// A dev server that runs is only restarted when its address is in its
// settings, and unshare leaves it running.
func TestShareOfARunningServer(t *testing.T) {
	for _, c := range []struct {
		name  string
		usage string
		runs  int // starts after share, and again after unshare
	}{
		{"uses {url}", "{url}", 1},
		{"no {url}", "x", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newShareTest(t)
			s.tg.cfg.Dev, s.tg.cfg.Env = "serve", map[string]string{"PUBLIC_URL": c.usage}
			s.m.tabs = []mux.Tab{{TabID: "t0", Label: "dev"}}
			if err := s.m.serve(); err != nil {
				t.Fatal(err)
			}

			captureStdout(t, func() {
				if err := s.a.shareOn(s.tg); err != nil {
					t.Fatal(err)
				}
			})
			if st, _ := config.LoadShare(s.tg.path); st.Started || len(s.m.ran) != c.runs {
				t.Errorf("after share: started %v, ran %q", st.Started, s.m.ran)
			}

			captureStdout(t, func() {
				if err := s.a.unshare(s.tg); err != nil {
					t.Fatal(err)
				}
			})
			if !s.m.running() || len(s.m.ran) != 2*c.runs {
				t.Errorf("after unshare: running %v, ran %q", s.m.running(), s.m.ran)
			}
		})
	}
}

func TestShareRefuses(t *testing.T) {
	s := newShareTest(t)
	s.tg.cfg.Dev = ""
	if err := s.a.shareOn(s.tg); err == nil || !strings.Contains(err.Error(), "no dev command") {
		t.Errorf("no dev command: %v", err)
	}

	// Another program has the port: it is not served, and nothing starts.
	s.tg.cfg.Dev = "serve"
	if err := s.m.serve(); err != nil {
		t.Fatal(err)
	}
	listenersFn = func() ([]devenv.Listener, bool) {
		return []devenv.Listener{{PID: 1 << 30, CWD: "/elsewhere", Ports: []int{s.m.port}}}, false
	}
	if err := s.a.shareOn(s.tg); err == nil || !strings.Contains(err.Error(), "a program that is not in") {
		t.Errorf("another program: %v", err)
	}
	if len(s.m.ran) != 0 || len(servedPorts()) != 0 {
		t.Errorf("ran %q, served %v", s.m.ran, servedPorts())
	}
}

// Shared, but the dev server has stopped since: share starts it again.
func TestShareAgainStartsAStoppedServer(t *testing.T) {
	s := newShareTest(t)
	share := func() {
		captureStdout(t, func() {
			if err := s.a.shareOn(s.tg); err != nil {
				t.Fatal(err)
			}
		})
	}
	share()
	first, _ := config.LoadShare(s.tg.path)
	share() // it runs: nothing to do
	if len(s.m.ran) != 1 {
		t.Fatalf("ran %q", s.m.ran)
	}

	s.m.stop()
	share()

	st, _ := config.LoadShare(s.tg.path)
	if len(s.m.ran) != 2 || st.URL != first.URL || st.Port != first.Port || !st.Started {
		t.Errorf("ran %q, share %+v", s.m.ran, st)
	}
}

// hagos dev makes the server yours: unshare restarts it, and the watch does
// not stop it.
func TestDevKeepsTheServer(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	wt := t.TempDir()
	st := config.ShareState{Path: wt, URL: "https://mac.tail1.ts.net:8443", Port: 8443, Started: true, StopIdle: true}
	if err := config.SaveShare(st); err != nil {
		t.Fatal(err)
	}

	if err := keepServer(wt); err != nil {
		t.Fatal(err)
	}

	if st, ok := config.LoadShare(wt); !ok || st.Started || st.StopIdle || st.Port != 8443 {
		t.Errorf("share = %+v %v", st, ok)
	}
	if err := keepServer(t.TempDir()); err != nil || len(config.Shares()) != 1 {
		t.Errorf("not shared: %v, %d records", err, len(config.Shares()))
	}
}

func TestShareLock(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	unlock, err := shareLock(0)
	if err != nil {
		t.Fatal(err)
	}
	captureStdout(t, func() {
		if _, err := shareLock(0); !errors.Is(err, errShareBusy) {
			t.Errorf("a second lock: %v", err)
		}
	})

	unlock()
	if unlock, err = shareLock(0); err != nil {
		t.Fatal(err)
	}
	unlock()
}

func TestStopIdleOnlyForShare(t *testing.T) {
	for _, argv := range [][]string{{"--stop-idle", "fix it"}, {"unshare", "--stop-idle"}, {"dev", "--stop-idle"}} {
		o, err := parseArgs(argv)
		if err != nil {
			t.Fatal(err)
		}
		if err := o.checkShare(); err == nil {
			t.Errorf("%q is not refused", argv)
		}
	}
	if o, _ := parseArgs([]string{"share", "eng-1", "--stop-idle"}); o.checkShare() != nil || !o.stopIdle {
		t.Errorf("share --stop-idle: %+v", o)
	}
}

// --stop-idle needs a server share started, and the proxy to see its use.
func TestStopsIdle(t *testing.T) {
	a := &app{o: options{stopIdle: true}}
	for _, c := range []struct {
		st   config.ShareState
		want bool
	}{
		{config.ShareState{Started: true, Proxy: true}, true},
		{config.ShareState{Proxy: true}, false},
		{config.ShareState{Started: true}, false},
	} {
		var got bool
		out := captureStdout(t, func() { got = a.stopsIdle(c.st) })
		if got != c.want || (out == "") != c.want {
			t.Errorf("%+v: %v, printed %q", c.st, got, out)
		}
	}
	if (&app{}).stopsIdle(config.ShareState{Started: true, Proxy: true}) {
		t.Error("without --stop-idle it stops by itself")
	}
}

func TestIdleSharesStop(t *testing.T) {
	s := newShareTest(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Header().Set(proxy.ProxyHeader, "1") }))
	defer srv.Close()
	s.tg.cfg.ProxyLocalhost = true
	s.tg.cfg.ProxyPort = srv.Listener.Addr().(*net.TCPAddr).Port
	s.a.o.stopIdle = true
	// The watch reads the config from the repo.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	local := "web_port = \"PORT\"\ndev = \"serve {url}\"\n[env]\nPUBLIC_URL = \"{url}\"\n[ports]\nPORT = " + strconv.Itoa(s.m.port) + "\n"
	if err := os.WriteFile(filepath.Join(s.tg.repo.Primary, "hagos.toml"), []byte(local), 0o644); err != nil {
		t.Fatal(err)
	}
	captureStdout(t, func() {
		if err := s.a.shareOn(s.tg); err != nil {
			t.Fatal(err)
		}
	})
	st, _ := config.LoadShare(s.tg.path)
	if !st.StopIdle {
		t.Fatalf("share = %+v", st)
	}

	now := time.Now()
	open, last := 0, time.Time{}
	w := &idleShares{a: s.a, start: now, used: func(string) (int, time.Time) { return open, last }}
	wss, _ := s.m.Workspaces()
	idle := &watchLook{wss: wss}
	working := &watchLook{wss: wss, agents: []mux.Agent{{WorkspaceID: "ws1", AgentStatus: "working"}}}
	tick := func(l *watchLook, after time.Duration) (shared bool) {
		captureStdout(t, func() { w.tick(l, now.Add(after)) })
		_, shared = config.LoadShare(s.tg.path)
		return shared
	}

	if !tick(idle, 29*time.Minute) {
		t.Fatal("stopped too early")
	}
	last = now.Add(20 * time.Minute)
	if !tick(idle, 45*time.Minute) {
		t.Fatal("stopped 25 minutes after the last use")
	}
	open = 1
	if !tick(idle, 2*time.Hour) {
		t.Fatal("stopped with a page open")
	}
	open = 0
	if !tick(working, 2*time.Hour) {
		t.Fatal("stopped while the agent works")
	}

	// Tailscale does not answer: the share stays, for the next try.
	fail := filepath.Join(s.tailscale, "fail")
	os.WriteFile(fail, nil, 0o644)
	if !tick(idle, 2*time.Hour) || w.told[st.Path] == "" {
		t.Fatal("the share went while it is served")
	}
	os.Remove(fail)

	if tick(idle, 2*time.Hour) {
		t.Fatal("still shared after 100 minutes without use")
	}
	s.nothingLeft(t)
}

// A connection a phone left behind does not keep the app for good.
func TestIdleWithADeadConnection(t *testing.T) {
	now := time.Now()
	w := &idleShares{used: func(string) (int, time.Time) { return 1, now }}

	if w.idle(config.ShareState{}, now.Add(shareIdleOpen-time.Minute)) {
		t.Error("idle too early")
	}
	if !w.idle(config.ShareState{}, now.Add(shareIdleOpen)) {
		t.Error("not idle after shareIdleOpen")
	}
}

func TestAppLook(t *testing.T) {
	s := newShareTest(t)
	if got := appLook(s.tg); got.OpenRestarts || got.StopRestarts {
		t.Errorf("no server: %+v", got)
	}
	if err := s.m.serve(); err != nil {
		t.Fatal(err)
	}
	if got := appLook(s.tg); !got.OpenRestarts || got.StopRestarts {
		t.Errorf("a server runs: %+v", got)
	}

	st := config.ShareState{Path: s.tg.path, URL: "https://mac.tail1.ts.net:8443", Port: 8443, Backend: s.m.port}
	config.SaveShare(st)
	if got := appLook(s.tg); got.OpenRestarts || !got.StopRestarts {
		t.Errorf("shared: %+v", got)
	}
	st.Started = true
	config.SaveShare(st)
	if got := appLook(s.tg); got.StopRestarts {
		t.Errorf("share started it, so stop only stops: %+v", got)
	}

	s.tg.cfg.Dev, s.tg.cfg.Env = "serve", nil
	config.ForgetShare(s.tg.path)
	if got := appLook(s.tg); got.OpenRestarts {
		t.Errorf("no {url} in the config: %+v", got)
	}
}

// The proxy reads the shares every few seconds: share waits for that, so its
// address never opens on a 404. The app's own 404 is an answer.
func TestProxyServes(t *testing.T) {
	old := proxyServesWait
	t.Cleanup(func() { proxyServesWait = old })
	proxyServesWait = time.Second
	asked, knows := 0, 3
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if asked++; asked < knows {
			w.Header().Set(proxy.ProxyHeader, "1")
		}
		http.NotFound(w, nil)
	}))
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port

	if !proxyServes(port, "k") || asked != 3 {
		t.Errorf("asked %d times", asked)
	}

	asked, knows, proxyServesWait = 0, 1<<30, 0
	if proxyServes(port, "k") {
		t.Error("it says that a proxy serves a share it does not know")
	}
}

// The env file cannot be written: the server that share started stops anyway,
// as no record tells of it any more.
func TestUnshareStopsTheServerFirst(t *testing.T) {
	s := newShareTest(t)
	captureStdout(t, func() {
		if err := s.a.shareOn(s.tg); err != nil {
			t.Fatal(err)
		}
	})
	env := filepath.Join(s.tg.path, ".env")
	if err := os.Remove(env); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(env, 0o755); err != nil {
		t.Fatal(err)
	}

	var err error
	captureStdout(t, func() { err = s.a.unshare(s.tg) })

	if err == nil || !strings.Contains(err.Error(), "could not be put back") {
		t.Errorf("err = %v", err)
	}
	if s.m.running() || len(s.m.tabs) != 0 {
		t.Error("the dev server still runs")
	}
}

// A workspace ID can be another worktree's by now: its dev tab stays.
func TestSharedWorkspace(t *testing.T) {
	s := newShareTest(t)

	if got := s.a.sharedWorkspace(config.ShareState{Path: s.tg.path, Workspace: "ws1"}); got != "ws1" {
		t.Errorf("its own workspace: %q", got)
	}
	if got := s.a.sharedWorkspace(config.ShareState{Path: t.TempDir(), Workspace: "ws1"}); got != "" {
		t.Errorf("the workspace of another worktree: %q", got)
	}
	if got := s.a.sharedWorkspace(config.ShareState{Path: s.tg.path}); got != "" {
		t.Errorf("none recorded: %q", got)
	}
}

// sharesRunning starts a dev server in a dev tab of its own, as you or the
// agent would, and shares it.
func (s *shareTest) sharesRunning(t *testing.T) (out string, err error) {
	t.Helper()
	s.m.tabs = []mux.Tab{{TabID: "t0", Label: "dev"}}
	if err := s.m.serve(); err != nil {
		t.Fatal(err)
	}
	out = captureStdout(t, func() { err = s.a.shareOn(s.tg) })
	return out, err
}

// A server that takes time to boot after the restart: share waits for it, so
// a second share finds it, does not start it again and does not take it over.
func TestShareWaitsForARestart(t *testing.T) {
	s := newShareTest(t)
	s.m.late, shareStartWait = 150*time.Millisecond, 5*time.Second
	s.a.o.stopIdle = true

	if _, err := s.sharesRunning(t); err != nil {
		t.Fatal(err)
	}
	if !s.m.running() {
		t.Fatal("share ended before the app answered")
	}
	captureStdout(t, func() {
		if err := s.a.shareOn(s.tg); err != nil {
			t.Fatal(err)
		}
	})
	if st, _ := config.LoadShare(s.tg.path); st.Started || st.StopIdle || len(s.m.ran) != 1 {
		t.Errorf("ran %q, share %+v", s.m.ran, st)
	}

	captureStdout(t, func() {
		if err := s.a.unshare(s.tg); err != nil {
			t.Fatal(err)
		}
	})
	if !s.m.running() || len(s.m.ran) != 2 {
		t.Errorf("after unshare: running %v, ran %q", s.m.running(), s.m.ran)
	}
}

// The server does not come up with the new address: no share stays, and the
// server starts again with the old one.
func TestShareTakesBackAFailedRestart(t *testing.T) {
	s := newShareTest(t)
	s.m.broken = true

	out, err := s.sharesRunning(t)

	if err == nil || !strings.Contains(err.Error(), "starts again with its old address") {
		t.Errorf("err = %v", err)
	}
	if !strings.Contains(out, "DATABASE_URL is not set") || strings.Contains(out, "is shared on your tailnet") {
		t.Errorf("printed:\n%s", out)
	}
	if _, ok := config.LoadShare(s.tg.path); ok || len(servedPorts()) != 0 {
		t.Error("it is still shared")
	}
	if len(s.m.ran) != 2 || strings.Contains(s.m.ran[1], "ts.net") || strings.Contains(s.publicURL(), "ts.net") {
		t.Errorf("ran %q, PUBLIC_URL %s", s.m.ran, s.publicURL())
	}
}

// unshare stops what share started, also when it survives its tab or you
// closed that, and leaves a server someone started by hand after it died.
func TestUnshareStopsOnlyItsOwnServer(t *testing.T) {
	for _, c := range []struct {
		name    string
		pid     int
		noTab   bool
		stopped bool
	}{
		{"share's own", 1 << 30, false, true},
		{"share's own, its tab closed", 1 << 30, true, true},
		{"started by hand", 1<<30 + 1, false, false},
		{"started by hand, the tab closed", 1<<30 + 1, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newShareTest(t)
			captureStdout(t, func() {
				if err := s.a.shareOn(s.tg); err != nil {
					t.Fatal(err)
				}
			})
			if c.noTab {
				s.m.tabs = nil
			}
			listens := true
			listenersFn = func() ([]devenv.Listener, bool) {
				if !listens {
					return nil, false
				}
				return []devenv.Listener{{PID: c.pid, CWD: s.tg.path, Ports: []int{s.m.port}}}, false
			}
			old := signalFn
			t.Cleanup(func() { signalFn = old })
			var signaled []int
			signalFn = func(pid int) { signaled, listens = append(signaled, pid), false }

			out := captureStdout(t, func() {
				if err := s.a.unshare(s.tg); err != nil {
					t.Fatal(err)
				}
			})

			if (len(signaled) == 1) != c.stopped {
				t.Errorf("stopped %v", signaled)
			}
			if strings.Contains(out, "was left running") == c.stopped || strings.Contains(out, "had stopped already") != (c.noTab && !c.stopped) {
				t.Errorf("printed:\n%s", out)
			}
		})
	}
}

// A dev tab that was there is yours, also when its server is down: share
// starts it again, but does not stop it by itself.
func TestShareDoesNotOwnYourDevTab(t *testing.T) {
	s := newShareTest(t)
	s.m.tabs = []mux.Tab{{TabID: "t0", Label: "dev"}}

	captureStdout(t, func() {
		if err := s.a.shareOn(s.tg); err != nil {
			t.Fatal(err)
		}
	})

	if st, ok := config.LoadShare(s.tg.path); !ok || st.Started || len(s.m.ran) != 1 {
		t.Errorf("ran %q, share %+v", s.m.ran, st)
	}
}

// No workspace was open: a start that fails closes the one it opened.
func TestShareClosesTheWorkspaceItOpened(t *testing.T) {
	s := newShareTest(t)
	s.m.noWS, s.m.broken, s.tg.ws = true, true, ""

	captureStdout(t, func() {
		if err := s.a.shareOn(s.tg); err == nil {
			t.Error("no error")
		}
	})

	if !slices.Equal(s.m.closedWS, []string{"ws2"}) {
		t.Errorf("closed %q", s.m.closedWS)
	}
	s.nothingLeft(t)
}

// The worktree is destroyed while share waits for its server: share does not
// make the folder again, and shares nothing.
func TestDestroyWhileShareStarts(t *testing.T) {
	s := newShareTest(t)
	s.m.broken = true
	timer := time.AfterFunc(100*time.Millisecond, func() { os.RemoveAll(s.tg.path) })
	defer timer.Stop()

	captureStdout(t, func() {
		if err := s.a.shareOn(s.tg); err == nil {
			t.Error("no error")
		}
	})

	if config.DirExists(s.tg.path) {
		t.Error("the folder is back")
	}
	if _, ok := config.LoadShare(s.tg.path); ok || len(servedPorts()) != 0 {
		t.Error("it is shared")
	}
}

// A workspace that names no worktree counts only when the pane share opened
// is still in the folder.
func TestSharedWorkspaceWithoutWorktree(t *testing.T) {
	s := newShareTest(t)
	st := config.ShareState{Path: s.tg.path, Workspace: "ws1", Pane: "p1"}
	s.a.h = plainWorkspace{s.m}

	s.m.cwd = t.TempDir()
	if got := s.a.sharedWorkspace(st); got != "" {
		t.Errorf("a reused ID: %q", got)
	}

	s.m.cwd = s.tg.path
	if got := s.a.sharedWorkspace(st); got != "ws1" {
		t.Errorf("its own: %q", got)
	}
}

// plainWorkspace is devMux with a workspace that names no worktree.
type plainWorkspace struct{ *devMux }

func (plainWorkspace) Workspaces() ([]mux.Workspace, error) {
	return []mux.Workspace{{WorkspaceID: "ws1"}}, nil
}

// The old server took longer to stop than share waited, and is gone, with its
// tab, when share takes itself back: it is started again, not only said to be.
func TestTakeBackStartsAStoppedServer(t *testing.T) {
	s := newShareTest(t)
	st := config.ShareState{Path: s.tg.path, URL: "https://mac.tail1.ts.net:8443", Port: 8443, Backend: s.m.port}
	if err := config.SaveShare(st); err != nil {
		t.Fatal(err)
	}

	var err error
	captureStdout(t, func() { err = s.a.takeBack(s.tg, errors.New("too slow")) })

	if err == nil || !strings.Contains(err.Error(), "too slow; it is not shared, and its dev server starts again") {
		t.Errorf("err = %v", err)
	}
	if !s.m.running() || len(s.m.ran) != 1 || strings.Contains(s.m.ran[0], "ts.net") {
		t.Errorf("running %v, ran %q", s.m.running(), s.m.ran)
	}
}

// It does not stop at all: share and unshare do not say that it starts again.
func TestServerThatDoesNotStop(t *testing.T) {
	s := newShareTest(t)
	devStopWait, s.m.slow = 50*time.Millisecond, time.Hour

	_, err := s.sharesRunning(t)

	if err == nil || !strings.Contains(err.Error(), "did not start again") || strings.Count(err.Error(), "when it has stopped, run: hagos dev") != 1 {
		t.Errorf("share: %v", err)
	}

	st := config.ShareState{Path: s.tg.path, URL: "https://mac.tail1.ts.net:8443", Port: 8443, Backend: s.m.port}
	if err := config.SaveShare(st); err != nil {
		t.Fatal(err)
	}
	captureStdout(t, func() { err = s.a.unshare(s.tg) })
	if err == nil || !strings.Contains(err.Error(), "is no longer shared, but the old dev server") || !strings.Contains(err.Error(), "run: hagos dev") || len(s.m.ran) != 0 {
		t.Errorf("unshare: %v, ran %q", err, s.m.ran)
	}
}

// The app has an API on a port of its own, which stops after the web server:
// the new ones start when both are gone.
func TestRestartWaitsForEveryPort(t *testing.T) {
	s := newShareTest(t)
	const api = 1<<30 + 1
	s.tg.cfg.Ports["API_PORT"] = 1
	if err := devenv.WriteEnv(s.tg.path, ".env", map[string]string{"PORT": strconv.Itoa(s.m.port), "API_PORT": "1"}); err != nil {
		t.Fatal(err)
	}
	web, gone := listenersFn, time.Time{}
	listenersFn = func() ([]devenv.Listener, bool) {
		ls, partial := web()
		if gone.IsZero() || time.Now().Before(gone) {
			ls = append(ls, devenv.Listener{PID: api, CWD: s.tg.path, Ports: []int{1}})
		}
		return ls, partial
	}
	old := signalFn
	t.Cleanup(func() { signalFn = old })
	signalFn = func(pid int) {
		if pid == api {
			gone = time.Now().Add(200 * time.Millisecond)
		}
	}
	early := false
	s.m.onRun = func() { early = early || slices.Contains(serversOf(s.tg), api) }

	if _, err := s.sharesRunning(t); err != nil {
		t.Fatal(err)
	}

	if early || gone.IsZero() || len(s.m.ran) != 1 {
		t.Errorf("started while the API still ran: %v, API stopped: %v, ran %q", early, !gone.IsZero(), s.m.ran)
	}
}

// The app was shared, and its server does not come back: the share stays, and
// the error says so.
func TestShareAgainFails(t *testing.T) {
	s := newShareTest(t)
	captureStdout(t, func() {
		if err := s.a.shareOn(s.tg); err != nil {
			t.Fatal(err)
		}
	})
	s.m.stop()
	s.m.broken = true

	var err error
	captureStdout(t, func() { err = s.a.shareOn(s.tg) })

	st, ok := config.LoadShare(s.tg.path)
	if !ok || !servedPorts()[st.Port] || s.publicURL() != st.URL {
		t.Fatalf("share = %+v %v, PUBLIC_URL %s", st, ok, s.publicURL())
	}
	if err == nil || !strings.Contains(err.Error(), st.URL+" is still shared") || strings.Contains(err.Error(), "not shared") {
		t.Errorf("err = %v", err)
	}
}

// The old server stops after the first wait, while share takes itself back:
// the server starts again, so the error does not tell you to start it.
func TestShareWithASlowServer(t *testing.T) {
	s := newShareTest(t)
	devStopWait, s.m.slow = time.Second, time.Hour
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, shared := config.LoadShare(s.tg.path); !shared && t.Context().Err() == nil; _, shared = config.LoadShare(s.tg.path) {
			time.Sleep(5 * time.Millisecond)
		}
		for _, shared := config.LoadShare(s.tg.path); shared && t.Context().Err() == nil; _, shared = config.LoadShare(s.tg.path) {
			time.Sleep(5 * time.Millisecond)
		}
		s.m.stop()
	}()

	_, err := s.sharesRunning(t)
	<-done

	if err == nil || !strings.Contains(err.Error(), "did not stop within 1s; it is not shared, and its dev server starts again") || strings.Contains(err.Error(), "hagos dev") {
		t.Errorf("err = %v", err)
	}
	if !s.m.running() || len(s.m.ran) != 1 {
		t.Errorf("running %v, ran %q", s.m.running(), s.m.ran)
	}
}

// Share's own server needs time to stop: unshare waits for it, and does not
// call it a program it does not know.
func TestUnshareASlowServer(t *testing.T) {
	for _, c := range []struct {
		name  string
		stops time.Duration
		want  string
	}{
		{"stops in time", 300 * time.Millisecond, "share started is stopped"},
		{"does not", time.Hour, "is still stopping (process 1073741824)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newShareTest(t)
			devStopWait = time.Second
			captureStdout(t, func() {
				if err := s.a.shareOn(s.tg); err != nil {
					t.Fatal(err)
				}
			})
			gone := time.Now().Add(time.Hour)
			listenersFn = func() ([]devenv.Listener, bool) {
				if time.Now().After(gone) {
					return nil, false
				}
				return []devenv.Listener{{PID: 1 << 30, CWD: s.tg.path, Ports: []int{s.m.port}}}, false
			}
			old := signalFn
			t.Cleanup(func() { signalFn = old })
			signalFn = func(int) { gone = time.Now().Add(c.stops) }

			out := captureStdout(t, func() {
				if err := s.a.unshare(s.tg); err != nil {
					t.Fatal(err)
				}
			})

			if !strings.Contains(out, c.want) || strings.Contains(out, "does not know") {
				t.Errorf("printed:\n%s", out)
			}
		})
	}
}

// The start fails, and what it started does not stop: the error says so.
func TestFailedStartThatDoesNotStop(t *testing.T) {
	for _, noWS := range []bool{false, true} {
		t.Run(fmt.Sprintf("opens a workspace %v", noWS), func(t *testing.T) {
			s := newShareTest(t)
			s.m.broken, s.m.noWS = true, noWS
			if noWS {
				s.tg.ws = ""
			}
			devStopWait = 200 * time.Millisecond
			// Its API listens, and the app does not.
			s.tg.cfg.Ports["API_PORT"] = 1
			if err := devenv.WriteEnv(s.tg.path, ".env", map[string]string{"PORT": strconv.Itoa(s.m.port), "API_PORT": "1"}); err != nil {
				t.Fatal(err)
			}
			listenersFn = func() ([]devenv.Listener, bool) {
				if len(s.m.ran) == 0 {
					return nil, false
				}
				return []devenv.Listener{{PID: 1 << 30, CWD: s.tg.path, Ports: []int{1}}}, false
			}

			var err error
			captureStdout(t, func() { err = s.a.shareOn(s.tg) })

			if err == nil || !strings.Contains(err.Error(), "did not stop yet (process 1073741824); it is not shared; when it has stopped, run: hagos dev") || strings.Contains(err.Error(), "stopped again") {
				t.Errorf("err = %v", err)
			}
		})
	}
}
