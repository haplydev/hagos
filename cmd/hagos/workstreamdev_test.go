package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/devenv"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/manifest"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/workstream"
)

// serverMux is a Herdr whose dev tabs listen on the PORT of their worktree.
type serverMux struct {
	streamMux
	tabs    map[string]string // dev tabs: the workspace, and the worktree
	servers map[string]net.Listener
	envs    map[string]map[string]string // what the dev tab of a worktree got, by name
	starts  []string                     // "shop-x: serve"
	broken  string                       // the worktree whose server does not come up
	stays   bool                         // servers go on when their tab closes
	pids    map[string]int               // of the servers
	last    int
}

func (m *serverMux) pathOf(ws string) string {
	for _, w := range m.wss {
		if w.WorkspaceID == ws {
			return w.Worktree.CheckoutPath
		}
	}
	return ""
}

func (m *serverMux) Tabs(ws string) ([]mux.Tab, error) {
	if m.tabs[ws] == "" {
		return nil, nil
	}
	return []mux.Tab{{TabID: ws + ":dev", Label: "dev"}}, nil
}

func (m *serverMux) TabCreate(ws, cwd, label string, env map[string]string) (*mux.Opened, error) {
	if label != "dev" {
		return m.streamMux.TabCreate(ws, cwd, label, env)
	}
	m.tabs[ws], m.envs[filepath.Base(cwd)] = cwd, env
	o := &mux.Opened{}
	o.Tab.TabID, o.RootPane.PaneID = ws+":dev", ws+":dev"
	return o, nil
}

func (m *serverMux) TabClose(id string) error {
	ws, label, _ := strings.Cut(id, ":")
	if label != "dev" {
		return m.streamMux.TabClose(id)
	}
	if !m.stays {
		m.stop(m.tabs[ws])
	}
	delete(m.tabs, ws)
	return nil
}

func (m *serverMux) WorkspaceClose(ws string) error {
	m.stop(m.pathOf(ws))
	delete(m.tabs, ws)
	m.wss = slices.DeleteFunc(m.wss, func(w mux.Workspace) bool { return w.WorkspaceID == ws })
	return m.streamMux.WorkspaceClose(ws)
}

func (m *serverMux) PaneRun(pane, command string) error {
	ws, label, _ := strings.Cut(pane, ":")
	if label != "dev" {
		return nil
	}
	path := m.tabs[ws]
	m.starts = append(m.starts, filepath.Base(path)+": "+command)
	if filepath.Base(path) == m.broken {
		return nil
	}
	return m.serve(path)
}

// serve starts a server in path, as its dev command does.
func (m *serverMux) serve(path string) error {
	l, err := net.Listen("tcp", "localhost:"+devenv.ReadEnv(filepath.Join(path, ".env"))["PORT"])
	if err != nil {
		return err
	}
	m.servers[path] = l
	m.last++
	m.pids[path] = 1<<30 + m.last
	return nil
}

func (m *serverMux) ReadScreen(string, bool, bool) ([]byte, error) { return nil, nil }

func (m *serverMux) stop(path string) {
	if l := m.servers[path]; l != nil {
		l.Close()
	}
	delete(m.servers, path)
}

// togetherTest is a workstream with a piece in shop, api and ui: shop has the
// address of api in its env, and uses a package of ui.
type togetherTest struct {
	*streamTest
	m        *serverMux
	commands []string // "ui-x: pnpm pack"
	fail     string   // the command that fails
	says     string   // what it prints then
	during   func()   // called while pnpm has its own lockfile there
}

func newTogetherTest(t *testing.T) *togetherTest {
	t.Helper()
	st := newStreamTest(t)
	tt := &togetherTest{streamTest: st, m: &serverMux{tabs: map[string]string{}, servers: map[string]net.Listener{}, envs: map[string]map[string]string{}, pids: map[string]int{}}}
	t.Cleanup(func() {
		for path := range tt.m.servers {
			tt.m.stop(path)
		}
	})
	if err := os.Rename(filepath.Join(st.repos, "deploy"), filepath.Join(st.repos, "api")); err != nil {
		t.Fatal(err)
	}

	conf := filepath.Join(config.ConfigHome(), "config.toml")
	data, _ := os.ReadFile(conf)
	os.WriteFile(conf, fmt.Appendf(data, `
[repos.shop]
dev = "serve"
web_port = "PORT"
ports = {PORT = %d}
env = {API_URL = "{ws.api.url:https://api.local}"}
[repos.api]
dev = "serve"
web_port = "PORT"
ports = {PORT = %d}
`, freeBase(t), freeBase(t)), 0o644)

	files := map[string]map[string]string{
		"shop": {".gitignore": "node_modules\n", "package.json": `{"name":"shop","private":true,"dependencies":{"@acme/ui":"^1.0.0"}}`, pnpmLock: "published\n"},
		"ui":   {"package.json": `{"name":"@acme/ui","scripts":{"build":"tsc"}}`, "src.js": "one"},
	}
	for repo, list := range files {
		for name, text := range list {
			os.WriteFile(filepath.Join(st.repos, repo, name), []byte(text), 0o644)
		}
		st.git(repo, "add", "-A")
		st.git(repo, "commit", "-q", "-m", "files")
	}
	w := workstream.Workstream{Name: "invites", Goal: "g", Lead: filepath.Join(t.TempDir(), "gone"), Created: time.Now(), Went: time.Now(), MaxPieces: 5}
	db, err := workstream.DB()
	if err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{"shop", "api", "ui"} {
		wt := st.worktree(repo, repo+"-x")
		row := piece("invites", repo, repo+"-x", "idle")
		row.Path = wt
		st.rows = append(st.rows, row)
		w.Add(workstream.Repo{Name: repo, Path: filepath.Join(st.repos, repo)})
	}
	if err := workstream.Create(db, w); err != nil {
		t.Fatal(err)
	}
	tt.m.streamMux = *st.h
	os.MkdirAll(filepath.Join(tt.path("shop"), "node_modules", "@acme"), 0o755)
	tt.link("published")

	oldRun, oldList, oldNames, oldWait, oldPoll := runPackCommand, listenersFn, localNames, shareStartWait, shareStartPoll
	t.Cleanup(func() {
		runPackCommand, listenersFn, localNames, shareStartWait, shareStartPoll = oldRun, oldList, oldNames, oldWait, oldPoll
	})
	oldSignal := signalFn
	t.Cleanup(func() { signalFn = oldSignal })
	signalFn = func(pid int) {
		for path := range tt.m.servers {
			if tt.m.pids[path] == pid {
				tt.m.stop(path)
			}
		}
	}
	runPackCommand = tt.pnpm
	shareStartWait, shareStartPoll = 300*time.Millisecond, 10*time.Millisecond
	localNames = func() bool { return true }
	listenersFn = func() (ls []devenv.Listener, partial bool) {
		for path, l := range tt.m.servers {
			ls = append(ls, devenv.Listener{PID: tt.m.pids[path], CWD: path, Ports: []int{l.Addr().(*net.TCPAddr).Port}})
		}
		return ls, false
	}
	return tt
}

// freeBase is a base port whose first slots are free.
func freeBase(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port - 10
}

func (tt *togetherTest) path(repo string) string {
	return filepath.Join(tt.repos, repo, ".worktrees", repo+"-x")
}

// link points the package in shop's node_modules at a folder called to.
func (tt *togetherTest) link(to string) {
	dir := filepath.Join(tt.path("shop"), "node_modules")
	os.MkdirAll(filepath.Join(dir, to), 0o755)
	os.Remove(filepath.Join(dir, "@acme", "ui"))
	if err := os.Symlink(filepath.Join(dir, to), filepath.Join(dir, "@acme", "ui")); err != nil {
		tt.t.Fatal(err)
	}
}

func (tt *togetherTest) linked() string {
	to, _ := filepath.EvalSymlinks(filepath.Join(tt.path("shop"), "node_modules", "@acme", "ui"))
	return filepath.Base(to)
}

// pnpm does what the real one does to the files that matter here.
func (tt *togetherTest) pnpm(_ context.Context, t *target, _ string, args ...string) error {
	command := filepath.Base(t.path) + ": " + strings.Join(args[:min(len(args), 3)], " ")
	tt.commands = append(tt.commands, command)
	if tt.fail != "" && strings.Contains(strings.Join(args, " "), tt.fail) {
		return packCommandError{errors.New("exit status 1"), tt.says}
	}
	hook := ""
	for _, arg := range args {
		if f, ok := strings.CutPrefix(arg, "--config.global-pnpmfile="); ok {
			data, err := os.ReadFile(f)
			if err != nil {
				return err
			}
			hook = string(data)
		}
	}

	switch {
	case args[1] == "pack":
		src, err := os.ReadFile(filepath.Join(t.path, "src.js"))
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(args[3], "acme-ui-1.0.0.tgz"), src, 0o644)
	case hook != "":
		file := regexp.MustCompile(`"@acme/ui":"file:([^"]+)"`).FindStringSubmatch(hook)
		if file == nil {
			return errors.New("the hook has no @acme/ui")
		}
		if err := os.WriteFile(filepath.Join(t.path, pnpmLock), []byte("file:"+file[1]+"\n"), 0o644); err != nil {
			return err
		}
		if tt.during != nil {
			tt.during()
		}
		data, err := os.ReadFile(file[1])
		tt.link("packed-" + string(data))
		return err
	case args[1] == "install":
		tt.link("published")
		if pkg, _ := os.ReadFile(filepath.Join(t.path, "package.json")); slices.Contains(args, "--no-frozen-lockfile") && strings.Contains(string(pkg), `"new"`) {
			return os.WriteFile(filepath.Join(t.path, pnpmLock), []byte("published, new\n"), 0o644)
		}
	}
	return nil
}

func (tt *togetherTest) dev(args ...string) (string, error) {
	tt.t.Helper()
	o := startOptions(tt.t, append([]string{"ws", "dev"}, args...)...)
	cfg, err := config.Load(nil)
	if err != nil {
		tt.t.Fatal(err)
	}
	tt.commands, tt.m.starts = nil, nil
	out := captureStdout(tt.t, func() { err = (&app{o: o, cfg: cfg, h: tt.m}).workstreamCmd(o.args[1:]) })
	return out, err
}

func (tt *togetherTest) mustDev(args ...string) string {
	tt.t.Helper()
	out, err := tt.dev(args...)
	if err != nil {
		tt.t.Fatalf("hagos ws dev %q: %v\n%s", args, err, out)
	}
	return out
}

func (tt *togetherTest) apiURL() string {
	return devenv.ReadEnv(filepath.Join(tt.path("shop"), ".env"))["API_URL"]
}

// clean checks that git sees no change in the app.
func (tt *togetherTest) clean() {
	tt.t.Helper()
	tg := &target{cfg: config.Default(), path: tt.path("shop")}
	if files := changedFiles(tg); len(files) > 0 {
		tt.t.Errorf("git sees changes in shop: %q", files)
	}
	if data, _ := os.ReadFile(filepath.Join(tg.path, pnpmLock)); string(data) != "published\n" {
		tt.t.Errorf("the lockfile is %q", data)
	}
}

// nothingLeft checks that all is as before the pieces ran together.
func (tt *togetherTest) nothingLeft() {
	tt.t.Helper()
	tt.clean()
	if len(tt.m.servers) != 0 || len(tt.m.tabs) != 0 {
		tt.t.Errorf("servers still run: %v", tt.m.tabs)
	}
	if got := tt.apiURL(); got != "" && got != "https://api.local" {
		tt.t.Errorf("API_URL is still %s", got)
	}
	if got := tt.linked(); got != "published" {
		tt.t.Errorf("shop still has %s", got)
	}
	if left, _ := os.ReadDir(config.StreamDevDir()); len(left) != 0 {
		tt.t.Errorf("left in the state folder: %v", left)
	}
}

func TestWorkstreamDev(t *testing.T) {
	tt := newTogetherTest(t)

	out := tt.mustDev("invites")
	if got := tt.apiURL(); got != "http://api-x.api.local" {
		t.Errorf("API_URL = %s", got)
	}
	if tt.linked() != "packed-one" || len(tt.m.servers) != 2 {
		t.Errorf("shop has %s, servers %v", tt.linked(), tt.m.tabs)
	}
	if got := tt.m.envs["shop-x"]; got["API_URL"] != "http://api-x.api.local" || got[noDepsCheck] != "false" {
		t.Errorf("the dev tab of shop has %v", got)
	}
	tt.clean()
	commit := strings.TrimSpace(gitOut(t, tt.path("ui"), "rev-parse", "--short", "HEAD"))
	for _, want := range []string{"shop-x (shop)  http://shop-x.shop.local\n    uses api at http://api-x.api.local, @acme/ui from ui-x (ui) at " + commit + "\n", "ui-x (ui)  no dev command"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}

	// Again, with nothing new: no build, no install, no restart.
	tt.mustDev("invites")
	if len(tt.commands) != 0 || len(tt.m.starts) != 0 {
		t.Errorf("again: ran %q, started %q", tt.commands, tt.m.starts)
	}

	// A change in the library: only the app that uses it starts again.
	os.WriteFile(filepath.Join(tt.path("ui"), "src.js"), []byte("two"), 0o644)
	if out := tt.mustDev("invites"); !strings.Contains(out, "and changes that are not committed") {
		t.Errorf("does not say it is not committed:\n%s", out)
	}
	if tt.linked() != "packed-two" || !slices.Equal(tt.m.starts, []string{"shop-x: serve"}) {
		t.Errorf("shop has %s, started %q", tt.linked(), tt.m.starts)
	}
	if files, _ := filepath.Glob(filepath.Join(packsDir("invites"), "*")); len(files) != 1 {
		t.Errorf("old packed files stay: %q", files)
	}

	// Someone ran pnpm install in the app.
	tt.link("published")
	if got := tt.together(); !strings.Contains(got, "an install there put the published packages back") {
		t.Errorf("notes: %s", got)
	}
	tt.mustDev("invites")
	if tt.linked() != "packed-two" || len(tt.m.starts) != 1 {
		t.Errorf("shop has %s, started %q", tt.linked(), tt.m.starts)
	}

	tt.mustDev("invites", "--stop")
	tt.nothingLeft()
	if out := tt.mustDev("invites", "--stop"); !strings.Contains(out, "do not run together") {
		t.Errorf("stop twice:\n%s", out)
	}
}

func (tt *togetherTest) together() string {
	var notes []string
	for _, v := range (&app{h: tt.m}).together("invites") {
		notes = append(notes, v.Notes...)
	}
	return strings.Join(notes, "; ")
}

func TestWorkstreamDevFailsAndLeavesNothing(t *testing.T) {
	for _, c := range []struct{ name, fail, broken string }{
		{"build", "run build", ""},
		{"pack", "pack", ""},
		{"install", "--no-frozen-lockfile", ""},
		{"the last server", "", "shop-x"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tt := newTogetherTest(t)
			tt.fail, tt.m.broken = c.fail, c.broken

			out, err := tt.dev("invites")
			if err == nil || !strings.Contains(err.Error(), "Nothing runs together, and all is as before") {
				t.Errorf("err = %v\n%s", err, out)
			}
			tt.nothingLeft()
		})
	}
}

// What ran before goes on, and the next run does what the failed one did not.
func TestWorkstreamDevFailsWhenItRan(t *testing.T) {
	tt := newTogetherTest(t)
	tt.mustDev("invites")
	os.WriteFile(filepath.Join(tt.path("ui"), "src.js"), []byte("two"), 0o644)

	// The package is installed, but the app does not start again.
	tt.m.broken = "shop-x"
	if _, err := tt.dev("invites"); err == nil || !strings.Contains(err.Error(), "ran together before are not stopped") {
		t.Errorf("err = %v", err)
	}
	if len(tt.m.servers) != 1 || len(config.StreamDevs("invites")) != 3 {
		t.Errorf("servers %v, records %+v", tt.m.tabs, config.StreamDevs("invites"))
	}

	// The app of an older start answers on the port, so only the record says
	// that it must start again.
	tt.m.broken = ""
	if err := tt.m.PaneRun("wshop-x:dev", "by hand"); err != nil {
		t.Fatal(err)
	}
	tt.mustDev("invites")
	if !slices.Equal(tt.m.starts, []string{"shop-x: serve"}) {
		t.Errorf("started %q", tt.m.starts)
	}
	tt.mustDev("invites", "--stop")
	tt.nothingLeft()
}

// A server you started is not ours to stop: it gets its usual address again.
func TestWorkstreamDevKeepsYourServer(t *testing.T) {
	tt := newTogetherTest(t)
	cfg, _ := config.Load(nil)
	a := &app{cfg: cfg, h: tt.m}
	captureStdout(t, func() {
		tg, err := a.resolve(tt.path("shop"))
		if err == nil {
			_, err = a.startDev(tg, "")
		}
		if err != nil {
			t.Fatal(err)
		}
	})

	tt.mustDev("invites")
	if !slices.Contains(tt.m.starts, "shop-x: serve") {
		t.Errorf("shop did not start again with the address: %q", tt.m.starts)
	}
	tt.mustDev("invites", "--stop")
	if tt.m.servers[tt.path("shop")] == nil || tt.m.servers[tt.path("api")] != nil {
		t.Errorf("servers after stop: %v", tt.m.tabs)
	}
	if got := tt.m.envs["shop-x"]; got["API_URL"] != "https://api.local" || got[noDepsCheck] != "" {
		t.Errorf("the dev tab of shop has %v", got)
	}
}

func TestWorkstreamDevPieceGone(t *testing.T) {
	tt := newTogetherTest(t)
	tt.mustDev("invites")
	remove := func(repo string) string {
		cfg, _ := config.Load(nil)
		a := &app{cfg: cfg, h: tt.m}
		return captureStdout(t, func() {
			tg, err := a.resolve(tt.path(repo))
			if err == nil {
				err = a.removeWorktree(tg, false, "test")
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}

	tt.commands = nil
	if out := remove("api"); !strings.Contains(out, "api-x (api) is gone. shop-x (shop) uses the usual address of api again\n") {
		t.Errorf("printed:\n%s", out)
	}
	if tt.apiURL() != "https://api.local" || tt.m.envs["shop-x"]["API_URL"] != "https://api.local" || tt.linked() != "packed-one" {
		t.Errorf("API_URL %s, the app has %v and %s", tt.apiURL(), tt.m.envs["shop-x"], tt.linked())
	}

	// The app keeps the packages: the new version may not be out yet, and the
	// watch must not install.
	if out := remove("ui"); !strings.Contains(out, "ui-x (ui) is gone. shop-x (shop) keeps its packages until it gets another version of them, or until: hagos workstream dev invites --stop\n") {
		t.Errorf("printed:\n%s", out)
	}
	if tt.linked() != "packed-one" || tt.m.servers[tt.path("shop")] == nil || len(tt.commands) != 0 {
		t.Errorf("shop has %s, servers %v, ran %q", tt.linked(), tt.m.tabs, tt.commands)
	}
	if len(tt.told) != 2 { // nobody reads what auto gc prints
		t.Errorf("notifications: %q", tt.told)
	}
	tt.clean()

	// The server of the restart is stopped too, also when it survives its tab.
	tt.m.stays = true
	tt.mustDev("invites", "--stop")
	tt.nothingLeft()
}

// Hagos does not know the process of a server without web_port. One that still
// runs after the tab closed can be yours, so it is named and not stopped.
func TestWorkstreamDevStopLeavesUnknownServer(t *testing.T) {
	tt := newTogetherTest(t)
	conf := filepath.Join(config.ConfigHome(), "config.toml")
	data, _ := os.ReadFile(conf)
	os.WriteFile(conf, bytes.Replace(data, []byte("web_port = \"PORT\"\n"), nil, 1), 0o644) // of shop
	tt.mustDev("invites")

	tt.m.stays = true
	pid := tt.m.pids[tt.path("shop")]
	out := tt.mustDev("invites", "--stop")
	if want := fmt.Sprintf("A server still runs in shop-x (shop). If you did not start it, stop it with: kill %d\n", pid); !strings.Contains(out, want) {
		t.Errorf("the output lacks %q:\n%s", want, out)
	}
	if tt.m.servers[tt.path("shop")] == nil || tt.m.servers[tt.path("api")] != nil {
		t.Errorf("servers: %v", tt.m.servers)
	}
}

// The library is merged and its worktree gone. The published version still
// installs, but it does not have the change before the app's lockfile gets a
// newer one.
func TestWorkstreamDevKeepsPacksOfGonePiece(t *testing.T) {
	tt := newTogetherTest(t)
	tt.mustDev("invites")
	gitOut(t, filepath.Join(tt.repos, "ui"), "worktree", "remove", "--force", tt.path("ui"))
	captureStdout(t, func() {
		if err := (&app{h: tt.m}).pieceRemoved(tt.path("ui")); err != nil {
			t.Fatal(err)
		}
	})
	tt.rows = slices.DeleteFunc(tt.rows, func(row fleet.ListRow) bool { return row.Path == tt.path("ui") })

	out := tt.mustDev("invites")
	for _, want := range []string{"ui-x (ui) is gone, but shop-x (shop) keeps its packages", "(the piece is gone)"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output lacks %q:\n%s", want, out)
		}
	}
	if tt.linked() != "packed-one" || len(tt.commands) != 0 || len(tt.m.starts) != 0 {
		t.Errorf("shop has %s, ran %q, started %q", tt.linked(), tt.commands, tt.m.starts)
	}

	// An install in the app took them away: they come back from the kept file.
	tt.link("published")
	tt.mustDev("invites")
	if tt.linked() != "packed-one" || len(tt.m.starts) != 1 {
		t.Errorf("shop has %s, started %q", tt.linked(), tt.m.starts)
	}
	tt.clean()

	// The new version is out, and the app has it.
	lock := filepath.Join(tt.path("shop"), pnpmLock)
	os.WriteFile(lock, []byte("packages:\n\n  '@acme/ui@1.1.0':\n"), 0o644)
	if out := tt.mustDev("invites"); !strings.Contains(out, "has another version of @acme/ui now") {
		t.Errorf("printed:\n%s", out)
	}
	if tt.linked() != "published" || len(tt.m.starts) != 1 {
		t.Errorf("shop has %s, started %q", tt.linked(), tt.m.starts)
	}
	if files, _ := filepath.Glob(filepath.Join(packsDir("invites"), "*")); len(files) != 0 {
		t.Errorf("old packed files stay: %q", files)
	}
}

// A merged piece whose worktree is still there, as without auto_gc.
func TestWorkstreamDevKeepsPacksOfMergedPiece(t *testing.T) {
	for _, c := range []struct {
		state  string
		args   []string
		linked string
	}{
		{"merged", nil, "packed-one"},
		{"merged", []string{"--pieces", "shop-x,api-x"}, "packed-one"},
		{"closed", nil, "published"}, // its change is dropped
	} {
		t.Run(strings.Join(append([]string{c.state}, c.args...), " "), func(t *testing.T) {
			tt := newTogetherTest(t)
			tt.mustDev("invites")
			for i := range tt.rows {
				if tt.rows[i].Path == tt.path("ui") {
					tt.rows[i].PR = &fleet.ListPR{URL: "https://github.com/o/ui/pull/1", State: c.state}
				}
			}

			out := tt.mustDev(append([]string{"invites"}, c.args...)...)
			kept := c.linked == "packed-one"
			for _, want := range []string{"ui-x (ui) is merged, so it does not run with the others any more.", "ui-x (ui) is merged, but shop-x (shop) keeps its packages"} {
				if strings.Contains(out, want) != kept {
					t.Errorf("the output has %q: %t, want %t\n%s", want, !kept, kept, out)
				}
			}
			if tt.linked() != c.linked || kept && len(tt.commands) != 0 {
				t.Errorf("shop has %s, ran %q", tt.linked(), tt.commands)
			}
			tt.clean()

			tt.mustDev("invites", "--stop")
			tt.nothingLeft()
		})
	}
}

// An app that does not come up again must not hold up the removal.
func TestWorkstreamDevPieceGoneAppDown(t *testing.T) {
	tt := newTogetherTest(t)
	tt.mustDev("invites")
	old := pieceRemovedWait
	pieceRemovedWait = 200 * time.Millisecond
	shareStartWait = time.Minute
	t.Cleanup(func() { pieceRemovedWait = old })
	tt.m.broken = "shop-x"

	gitOut(t, filepath.Join(tt.repos, "api"), "worktree", "remove", "--force", tt.path("api"))
	start := time.Now()
	captureStdout(t, func() {
		cfg, _ := config.Load(nil)
		if err := (&app{cfg: cfg, h: tt.m}).pieceRemoved(tt.path("api")); err != nil {
			t.Error(err)
		}
	})
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("it waited %s", took)
	}
	if got := tt.together(); !strings.Contains(got, "its dev server does not answer") {
		t.Errorf("notes: %s", got)
	}
}

// The same when the app also uses a library whose piece is still there.
func TestInstallFromKeepsPacksOfGonePiece(t *testing.T) {
	tt := newTogetherTest(t)
	tt.mustDev("invites")
	st, _ := config.LoadStreamDev(tt.path("shop"))
	st.Packs[0].Path = filepath.Join(tt.repos, "gone")
	cfg, _ := config.Load(nil)
	tg, err := (&app{cfg: cfg, h: tt.m}).resolve(tt.path("shop"))
	if err != nil {
		t.Fatal(err)
	}

	files := []manifest.Manifest{{File: "package.json", Name: "shop", Dependencies: map[string]string{"@acme/ui": "^1", "theme": "^1"}}}
	theme := config.Pack{Name: "theme", File: st.Packs[0].File, Path: tt.path("ui"), Piece: "theme-x", Repo: "theme"}
	d := &devPiece{t: tg, name: "shop-x", files: files, st: st}
	lib := &devPiece{name: "theme-x", makes: map[string]bool{"theme": true}, packs: []config.Pack{theme}}
	captureStdout(t, func() { err = installFrom(t.Context(), d, []*devPiece{lib}, nil) })
	if err != nil {
		t.Fatal(err)
	}

	var names []string
	for _, p := range d.st.Packs {
		names = append(names, p.Name)
	}
	if !slices.Equal(names, []string{"theme", "@acme/ui"}) || tt.linked() != "packed-one" {
		t.Errorf("shop has the packs %q and %s", names, tt.linked())
	}
}

func TestLockedVersions(t *testing.T) {
	tg := &target{path: t.TempDir()}
	os.MkdirAll(filepath.Join(tg.path, "phone"), 0o755)
	os.WriteFile(filepath.Join(tg.path, pnpmLock), []byte(`importers:

  .:
    dependencies:
      '@acme/ui':
        specifier: ^1.0.0
        version: 1.0.0(react@19.0.0)

packages:

  '@acme/ui@1.0.0':
    resolution: {integrity: sha512-a==}
  '@acme/ui-kit@3.0.0':
    resolution: {integrity: sha512-b==}

snapshots:

  '@acme/ui@1.0.0(react@19.0.0)':
    dependencies:
      react: 19.0.0
`), 0o644)
	os.WriteFile(filepath.Join(tg.path, "phone", pnpmLock), []byte("packages:\n\n  '@acme/ui@1.2.0':\n"), 0o644)
	files := []manifest.Manifest{{File: "package.json"}, {File: "apps/web/package.json"}, {File: "phone/package.json"}}

	for name, want := range map[string]string{"@acme/ui": "1.0.0, 1.2.0", "@acme/ui-kit": "3.0.0", "ui": ""} {
		if got := lockedVersions(tg, files, name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

// A share that goes on must not hold up the removal of worktrees.
func TestWorkstreamDevPieceGoneWhileSharing(t *testing.T) {
	tt := newTogetherTest(t)
	tt.mustDev("invites")
	old := pieceRemovedWait
	pieceRemovedWait = 0
	t.Cleanup(func() { pieceRemovedWait = old })
	unlock, err := shareLock(0)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	gitOut(t, filepath.Join(tt.repos, "api"), "worktree", "remove", "--force", tt.path("api"))
	start := time.Now()
	err = (&app{h: tt.m}).pieceRemoved(tt.path("api"))
	if err == nil || !strings.Contains(err.Error(), "Put it right with: hagos workstream dev invites") {
		t.Errorf("err = %v", err)
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("it waited %s", took)
	}
}

func TestWorkstreamDevAllGone(t *testing.T) {
	tt := newTogetherTest(t)
	tt.mustDev("invites")

	cfg, _ := config.Load(nil)
	a := &app{cfg: cfg, h: tt.m}
	captureStdout(t, func() {
		for _, repo := range []string{"ui", "api", "shop"} {
			tg, err := a.resolve(tt.path(repo))
			if err == nil {
				err = a.removeWorktree(tg, false, "test")
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	})

	if left, _ := os.ReadDir(config.StreamDevDir()); len(left) != 0 {
		t.Errorf("left in the state folder: %v", left)
	}
}

// Only some of the pieces: the others are put back.
func TestWorkstreamDevPieces(t *testing.T) {
	tt := newTogetherTest(t)
	tt.mustDev("invites")

	tt.mustDev("invites", "--pieces", "shop-x,api-x")
	if tt.linked() != "published" || tt.apiURL() != "http://api-x.api.local" {
		t.Errorf("shop has %s and %s", tt.linked(), tt.apiURL())
	}
	tt.mustDev("invites", "--pieces=shop-x")
	if tt.apiURL() != "https://api.local" || tt.m.servers[tt.path("api")] != nil {
		t.Errorf("API_URL %s, servers %v", tt.apiURL(), tt.m.tabs)
	}

	for want, args := range map[string][]string{
		"no piece called nope (here: shop-x, api-x, ui-x)": {"invites", "--pieces", "nope"},
		"--stop stops all":                  {"invites", "--stop", "--pieces", "shop-x"},
		"--pieces needs the names":          {"invites", "--pieces", ","},
		"workstream dev does not take --go": {"invites", "--go"},
	} {
		if _, err := tt.dev(args...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", args, err, want)
		}
	}
	for _, args := range [][]string{{"dev", "--stop"}, {"ws", "show", "--pieces", "a"}} {
		o := startOptions(t, args...)
		err := o.checkWorkstreamFlags()
		if err == nil && isWorkstreamCmd(args[0]) {
			err = o.checkWorkstreamTakes(args[1])
		}
		if err == nil {
			t.Errorf("hagos %q is not refused", args)
		}
	}
}

// While another run goes on, a piece that is removed says how to put the
// others right, and the next run does it.
func TestWorkstreamDevPieceGoneWhileBusy(t *testing.T) {
	tt := newTogetherTest(t)
	tt.mustDev("invites")
	old := pieceRemovedWait
	pieceRemovedWait = 0
	t.Cleanup(func() { pieceRemovedWait = old })

	unlock, err := streamDevLock(0)
	if err != nil {
		t.Fatal(err)
	}
	gitOut(t, filepath.Join(tt.repos, "api"), "worktree", "remove", "--force", tt.path("api"))
	err = (&app{h: tt.m}).pieceRemoved(tt.path("api"))
	unlock()
	if len(tt.told) != 1 {
		t.Errorf("notifications: %q", tt.told)
	}
	if err == nil || !strings.Contains(err.Error(), "can still use api-x (api), which is gone. Put it right after with: hagos workstream dev invites") {
		t.Errorf("err = %v", err)
	}

	tt.rows = slices.DeleteFunc(tt.rows, func(row fleet.ListRow) bool { return row.Path == tt.path("api") })
	tt.mustDev("invites")
	if tt.apiURL() != "https://api.local" || len(config.StreamDevs("invites")) != 2 {
		t.Errorf("API_URL %s, records %+v", tt.apiURL(), config.StreamDevs("invites"))
	}
}

// api gets another address when it is shared.
func TestWorkstreamDevAddressChanged(t *testing.T) {
	tt := newTogetherTest(t)
	tt.mustDev("invites")
	if got := tt.together(); got != "" {
		t.Errorf("notes: %s", got)
	}

	if err := config.SaveShare(config.ShareState{Path: tt.path("api"), Port: 8443, URL: "https://mac.ts.net:8443"}); err != nil {
		t.Fatal(err)
	}
	if got := tt.together(); got != "api is at https://mac.ts.net:8443 now" {
		t.Errorf("notes: %s", got)
	}

	tt.mustDev("invites")
	if tt.apiURL() != "https://mac.ts.net:8443" || tt.together() != "" {
		t.Errorf("API_URL %s, notes %s", tt.apiURL(), tt.together())
	}
}

func TestWorkstreamDevEnds(t *testing.T) {
	tt := newTogetherTest(t)
	tt.mustDev("invites")

	o := startOptions(t, "ws", "end", "invites", "--force")
	cfg, _ := config.Load(nil)
	captureStdout(t, func() {
		if err := (&app{o: o, cfg: cfg, h: tt.m}).workstreamCmd(o.args[1:]); err != nil {
			t.Fatal(err)
		}
	})
	tt.nothingLeft()
	if _, err := tt.dev("invites"); err == nil || !strings.Contains(err.Error(), "has ended") {
		t.Errorf("err = %v", err)
	}
}

// The agent in the app has a change in package.json that its lockfile does not
// have, so pnpm refuses --frozen-lockfile.
func TestWorkstreamDevStopWithOldLockfile(t *testing.T) {
	tt := newTogetherTest(t)
	tt.mustDev("invites")

	// Another failure must not lead to an install that writes the lockfile.
	tt.fail, tt.says = "--frozen-lockfile", "ERR_PNPM_META_FETCH_FAIL"
	if _, err := tt.dev("invites", "--stop"); err == nil {
		t.Error("the failed install is not told")
	}
	if slices.ContainsFunc(tt.commands, func(c string) bool { return strings.Contains(c, "--no-frozen-lockfile") }) || len(tt.commands) != 1 {
		t.Errorf("ran %q", tt.commands)
	}

	tt.says = " ERR_PNPM_OUTDATED_LOCKFILE  Cannot install"
	out := tt.mustDev("invites", "--stop")
	if !strings.Contains(out, "pnpm-lock.yaml in shop-x does not have all of package.json, so this install updates it") {
		t.Errorf("printed:\n%s", out)
	}
	tt.nothingLeft()
}

// No install works, as when the registry is down. The workstream ends, and
// --stop can be tried again.
func TestWorkstreamDevEndsWhenInstallFails(t *testing.T) {
	tt := newTogetherTest(t)
	tt.mustDev("invites")
	tt.fail = "install"

	if _, err := tt.dev("invites", "--stop"); err == nil || !strings.Contains(err.Error(), "Try again: hagos workstream dev invites --stop") {
		t.Errorf("stop: %v", err)
	}
	if len(tt.m.servers) != 0 || tt.apiURL() != "https://api.local" || len(config.StreamDevs("invites")) != 1 {
		t.Errorf("servers %v, API_URL %s, records %+v", tt.m.tabs, tt.apiURL(), config.StreamDevs("invites"))
	}

	o := startOptions(t, "ws", "end", "invites", "--force")
	cfg, _ := config.Load(nil)
	out := captureStdout(t, func() {
		if err := (&app{o: o, cfg: cfg, h: tt.m}).workstreamCmd(o.args[1:]); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "Ended invites.") {
		t.Errorf("printed:\n%s", out)
	}

	tt.fail = ""
	tt.mustDev("invites", "--stop")
	tt.nothingLeft()
}

// The agent in the app installs something while pnpm works for us.
func TestInstallKeepsWorkOfOthers(t *testing.T) {
	for _, c := range []struct{ name, file, text, want, lock string }{
		{"its lockfile", pnpmLock, "theirs\n", "was changed by someone else during the install, so it is left as it is", "theirs\n"},
		{"its package.json", "package.json", `{"name":"shop","private":true,"dependencies":{"@acme/ui":"^1.0.0","new":"^1"}}`, "a package.json in shop-x was changed by someone else", "published, new\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			tt := newTogetherTest(t)
			file := filepath.Join(tt.path("shop"), c.file)
			tt.during = func() { os.WriteFile(file, []byte(c.text), 0o644) }

			_, err := tt.dev("invites")
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v", err)
			}
			if got, _ := os.ReadFile(file); string(got) != c.text {
				t.Errorf("%s is %q, want %q", c.file, got, c.text)
			}
			if lock, _ := os.ReadFile(filepath.Join(tt.path("shop"), pnpmLock)); string(lock) != c.lock {
				t.Errorf("the lockfile is %q, want %q", lock, c.lock)
			}
			if tt.linked() != "published" || len(config.StreamDevs("invites")) != 0 {
				t.Errorf("shop has %s, records %+v", tt.linked(), config.StreamDevs("invites"))
			}
		})
	}
}

// A server you started outside the multiplexer: only you can start it again,
// and Hagos says so until you did.
func TestWorkstreamDevServerWithoutTab(t *testing.T) {
	tt := newTogetherTest(t)
	cfg, _ := config.Load(nil)
	tg, err := (&app{cfg: cfg, h: tt.m}).resolve(tt.path("shop"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ensurePorts(tg); err != nil {
		t.Fatal(err)
	}
	if err := tt.m.WorkspaceClose(tg.ws); err != nil {
		t.Fatal(err)
	}
	if err := tt.m.serve(tt.path("shop")); err != nil {
		t.Fatal(err)
	}

	const note = "! its dev server did not start again since the last change"
	for range 2 {
		out := tt.mustDev("invites")
		if !strings.Contains(out, "Restart the dev server of shop-x yourself") || !strings.Contains(out, note) {
			t.Errorf("printed:\n%s", out)
		}
	}

	tt.m.stop(tt.path("shop"))
	if err := tt.m.serve(tt.path("shop")); err != nil {
		t.Fatal(err)
	}
	if out := tt.mustDev("invites"); strings.Contains(out, "yourself") || strings.Contains(out, note) {
		t.Errorf("after your restart:\n%s", out)
	}

	// The same when the library changes between your restart and the next run.
	os.WriteFile(filepath.Join(tt.path("ui"), "src.js"), []byte("two"), 0o644)
	tt.mustDev("invites")
	tt.m.stop(tt.path("shop"))
	if err := tt.m.serve(tt.path("shop")); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(tt.path("ui"), "src.js"), []byte("three"), 0o644)
	if out := tt.mustDev("invites"); !strings.Contains(out, "yourself") || !strings.Contains(out, note) {
		t.Errorf("after another change:\n%s", out)
	}
}

func TestChoosePieces(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	w := workstream.Workstream{Name: "s"}
	here := func(name, repo string) workstream.Piece {
		return workstream.Piece{Name: name, Repo: repo, Path: "/x/" + name, Open: true}
	}
	away := workstream.Piece{Name: "d", Repo: "deploy", Machine: "air", Open: true}
	queued := workstream.Piece{Repo: "auth", Status: "queued", Queue: 4, Open: true}
	merged := here("m", "web")
	merged.Open = false
	all := []workstream.Piece{here("a", "shop"), away, queued, merged}
	names := func(ps []workstream.Piece) (out []string) {
		for _, p := range ps {
			out = append(out, p.Name)
		}
		return out
	}

	got, skipped, err := choosePieces(w, all, "")
	text := strings.Join(skipped, "\n")
	if err != nil || !slices.Equal(names(got), []string{"a"}) || !strings.Contains(text, "d@air (deploy). It is on another machine") || !strings.Contains(text, "queued #4 (auth). It has not started yet") {
		t.Errorf("got %q, %v\n%s", names(got), err, text)
	}
	// A merged one only when you name it.
	if got, _, err := choosePieces(w, all, "a, m"); err != nil || !slices.Equal(names(got), []string{"a", "m"}) {
		t.Errorf("named: %q, %v", names(got), err)
	}
	if _, _, err := choosePieces(w, []workstream.Piece{away}, ""); err == nil || !strings.Contains(err.Error(), "another machine") || !strings.Contains(err.Error(), "no open piece on this machine") {
		t.Errorf("only away: %v", err)
	}

	// Two in one repo: you choose, and then the one that runs goes on.
	two := []workstream.Piece{here("a", "shop"), here("b", "shop")}
	if _, _, err := choosePieces(w, two, ""); err == nil || !strings.Contains(err.Error(), "hagos workstream dev s --pieces") {
		t.Errorf("two in shop: %v", err)
	}
	if err := config.SaveStreamDev(config.StreamDev{Path: "/x/b", Stream: "s", Repo: "shop"}); err != nil {
		t.Fatal(err)
	}
	got, skipped, err = choosePieces(w, two, "")
	if err != nil || !slices.Equal(names(got), []string{"b"}) || len(skipped) != 1 {
		t.Errorf("one runs: %q %q %v", names(got), skipped, err)
	}
	if _, _, err := choosePieces(w, two, "a,b"); err == nil {
		t.Error("two in shop by name are not refused")
	}
}

// A run that was killed while pnpm had its own lockfile there.
func TestPutLockBack(t *testing.T) {
	for _, c := range []struct{ name, now, want string }{
		{"as pnpm left it", "file:../state/workstream-dev/s/ui.tgz\n", "published\n"},
		{"changed since", "another\n", "another\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			tg := &target{path: t.TempDir()}
			dir := packsDir("s")
			os.MkdirAll(dir, 0o755)
			lock := filepath.Join(tg.path, pnpmLock)
			os.WriteFile(lock, []byte(c.now), 0o644)
			os.WriteFile(keptLock(tg, dir, "."), []byte("published\n"), 0o644)

			for range 2 {
				if err := putLockBack(tg, dir, "."); err != nil {
					t.Fatal(err)
				}
			}
			if got, _ := os.ReadFile(lock); string(got) != c.want {
				t.Errorf("the lockfile is %q, want %q", got, c.want)
			}
			if left, _ := os.ReadDir(dir); len(left) != 0 {
				t.Errorf("left: %v", left)
			}
		})
	}
}

func TestPackOrder(t *testing.T) {
	m := func(name string, deps ...string) manifest.Manifest {
		out := manifest.Manifest{File: "packages/" + name + "/package.json", Name: name, Dependencies: map[string]string{}}
		for _, d := range deps {
			out.Dependencies[d] = "workspace:*"
		}
		return out
	}
	files := []manifest.Manifest{m("ui", "theme", "react"), m("theme", "core"), m("core", "ui"), m("other")}

	order, dirs := packOrder(files, []string{"ui"})
	if !slices.Equal(order, []string{"core", "theme", "ui"}) || dirs["theme"] != "packages/theme" {
		t.Errorf("order %q, dirs %v", order, dirs)
	}
}

func TestPackFirst(t *testing.T) {
	d := func(name, makes, uses string) *devPiece {
		f := manifest.Manifest{File: "package.json", Name: makes, Dependencies: map[string]string{uses: "^1"}}
		return &devPiece{name: name, st: config.StreamDev{Path: "/x/" + name, Repo: name + "-repo"}, files: []manifest.Manifest{f}, makes: map[string]bool{makes: true}}
	}
	names := func(ds []*devPiece) (out []string) {
		for _, d := range ds {
			out = append(out, d.name)
		}
		return out
	}

	order, circle := packFirst([]*devPiece{d("app", "app", "ui"), d("ui", "ui", "core"), d("core", "core", "x")})
	if !slices.Equal(names(order), []string{"core", "ui", "app"}) || len(circle) != 0 {
		t.Errorf("order %q, circle %q", names(order), circle)
	}
	order, circle = packFirst([]*devPiece{d("a", "a", "b"), d("b", "b", "a")})
	if len(order) != 2 || len(circle) != 1 || !strings.Contains(circle[0], "b (b-repo) keeps the published a") {
		t.Errorf("order %q, circle %q", names(order), circle)
	}
}

func TestInstallRoots(t *testing.T) {
	tg := &target{path: t.TempDir()}
	uses := func(file string) manifest.Manifest {
		return manifest.Manifest{File: file, DevDependencies: map[string]string{"@acme/ui": "^1"}}
	}
	os.MkdirAll(filepath.Join(tg.path, "phone"), 0o755)
	os.WriteFile(filepath.Join(tg.path, "phone", pnpmLock), nil, 0o644)

	if _, _, err := installRoots(tg, []manifest.Manifest{uses("apps/web/package.json")}, []string{"@acme/ui"}); err == nil || !strings.Contains(err.Error(), "only pnpm") {
		t.Errorf("no lockfile: %v", err)
	}
	os.WriteFile(filepath.Join(tg.path, pnpmLock), nil, 0o644)
	roots, links, err := installRoots(tg, []manifest.Manifest{uses("package.json"), uses("apps/web/package.json"), uses("phone/package.json"), {File: "x/package.json"}}, []string{"@acme/ui"})
	if err != nil || !slices.Equal(roots, []string{".", "phone"}) || !slices.Equal(links, []string{"node_modules/@acme/ui", "apps/web/node_modules/@acme/ui", "phone/node_modules/@acme/ui"}) {
		t.Errorf("roots %q, links %q, %v", roots, links, err)
	}
}

func TestOutsideRefs(t *testing.T) {
	lock := `lockfileVersion: '9.0'

importers:

  .:
    dependencies:
      '@acme/ui':
        specifier: file:/Users/you/ui.tgz
        version: file:../packs/ui.tgz(react@19.0.0)
  apps/web:
    dependencies:
      '@acme/shared':
        specifier: workspace:*
        version: link:../../packages/shared
      '@acme/far':
        specifier: link:../../../far
        version: link:../../../far

packages:

  '@acme/ui@file:../packs/ui.tgz':
    resolution: {integrity: sha512-a==, tarball: file:../packs/ui.tgz}
  local@file:vendor/local.tgz:
    resolution: {integrity: sha512-b==, tarball: file:vendor/local.tgz}
`
	for _, c := range []struct {
		file, text string
		want       []string
	}{
		{"pnpm-lock.yaml", lock, []string{"../../../far", "../packs/ui.tgz", "/Users/you/ui.tgz"}},
		{"package.json", `{"dependencies":{"a":"file:../a.tgz","b":"^1","c":"file:./c"},"devDependencies":{"d":"../d"},"pnpm":{"overrides":{"e":"link:/e"}},"scripts":{"x":"cp file:../no ."}}`, []string{"../a.tgz", "../d", "/e"}},
		{"apps/web/package.json", `{"dependencies":{"a":"link:../../packages/a","b":"~/b.tgz","c":"~1.2.3"}}`, []string{"~/b.tgz"}},
		{"package.json", `not json`, nil},
		{"package-lock.json", `{"packages":{"node_modules/a":{"resolved":"file:../a.tgz"},"node_modules/b":{"resolved":"https://r/b.tgz"}}}`, []string{"../a.tgz"}},
		{"yarn.lock", "\"ui@file:../ui.tgz\":\n  version \"1.0.0\"\n  resolved \"file:../ui.tgz#abc\"\n", []string{"../ui.tgz"}},
		{"pnpm-workspace.yaml", "overrides:\n  a: file:../a.tgz\n", []string{"../a.tgz"}},
	} {
		if got := outsideRefs(c.file, c.text); !slices.Equal(got, c.want) {
			t.Errorf("%s %.40q: %q, want %q", c.file, c.text, got, c.want)
		}
	}
}

// hagos ship itself refuses it, before it asks GitHub or pushes.
func TestShipStopsAtOutsideFiles(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	a, _, _, wt, run := autoGCEnv(t, "herdr")
	writeSettings(t, wt, "self_review = false\npr_description = \"commits\"\n")
	r, err := git.Find(wt)
	if err != nil {
		t.Fatal(err)
	}
	a.r = r
	if err := os.WriteFile(filepath.Join(os.Getenv("PATH"), "gh"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	before := gitOut(t, wt, "ls-remote", "origin")
	os.WriteFile(filepath.Join(wt, "package.json"), []byte(`{"dependencies":{"ui":"file:/Users/you/ui.tgz"}}`), 0o644)
	run(wt, "add", "-A")
	run(wt, "commit", "-q", "-m", "x")

	for _, dry := range []bool{true, false} {
		a.o.dryRun = dry
		captureStdout(t, func() { err = a.ship(nil) })
		if err == nil || !strings.Contains(err.Error(), "package.json: /Users/you/ui.tgz") {
			t.Errorf("dry run %t: %v", dry, err)
		}
	}
	if after := gitOut(t, wt, "ls-remote", "origin"); after != before {
		t.Errorf("it pushed:\n%s", after)
	}
}

func TestShipRefusesOutsideFiles(t *testing.T) {
	_, wt, run := gitRepoWithOrigin(t)
	r, err := git.Find(wt)
	if err != nil {
		t.Fatal(err)
	}
	commit := func(text string) {
		os.MkdirAll(filepath.Join(wt, "web"), 0o755)
		os.WriteFile(filepath.Join(wt, "web", "package.json"), []byte(text), 0o644)
		run(wt, "add", "-A")
		run(wt, "commit", "-q", "-m", "x")
	}
	tg := &target{repo: r, cfg: config.Default(), path: r.Checkout, branch: r.Branch}

	// The base has one already, which is not the branch's doing.
	commit(`{"dependencies":{"old":"link:../../old"}}`)
	base := strings.TrimSpace(gitOut(t, wt, "rev-parse", "HEAD"))
	commit(`{"dependencies":{"old":"link:../../old","b":"^1"}}`)
	if err := checkOutsideFiles(tg, base); err != nil {
		t.Errorf("refused: %v", err)
	}

	commit(`{"dependencies":{"old":"link:../../old","ui":"file:../../ui/ui.tgz"}}`)
	err = checkOutsideFiles(tg, base)
	if err == nil || !strings.Contains(err.Error(), "  web/package.json: ../../ui/ui.tgz\n") || strings.Contains(err.Error(), "old") {
		t.Errorf("err = %v", err)
	}

	commit(`{"dependencies":{"ui":"^2"}}`)
	if err := checkOutsideFiles(tg, base); err != nil {
		t.Errorf("refused after the fix: %v", err)
	}
}

// realPnpmTest is an app that has acme-ui from a registry of our own, and a
// library acme-ui packed with the real pnpm.
type realPnpmTest struct {
	t    *testing.T
	app  string
	tg   *target
	st   config.StreamDev
	pack config.Pack
}

func newRealPnpmTest(t *testing.T) *realPnpmTest {
	t.Helper()
	if _, err := exec.LookPath("pnpm"); err != nil {
		t.Skip("no pnpm")
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	app := filepath.Join(t.TempDir(), "shop-x")
	os.MkdirAll(app, 0o755)
	r := &git.Repo{Primary: app, Name: "shop", Checkout: app}
	p := &realPnpmTest{t: t, app: app, tg: &target{repo: r, cfg: config.Default(), path: app}, st: config.StreamDev{Path: app, Stream: "s", Repo: "shop"}}

	registry, store := newFakeRegistry(t), t.TempDir()
	gitOut(t, app, "init", "-q")
	p.write(app, ".npmrc", "registry="+registry+"/\nstore-dir="+store+"\n")
	p.write(app, "pnpm-workspace.yaml", "storeDir: "+store+"\n")
	p.write(app, "package.json", `{"name":"shop","private":true,"dependencies":{"acme-ui":"1.0.0"}}`)
	gitOut(t, app, "add", "-A")
	if err := runPackCommand(t.Context(), p.tg, ".", "pnpm", "install", "--no-frozen-lockfile"); err != nil {
		t.Fatal(err)
	}
	if p.has() != "published" || p.lockfile() == "" {
		t.Fatalf("the app has %q, and the lockfile %q", p.has(), p.lockfile())
	}

	lib := t.TempDir()
	p.write(lib, "package.json", `{"name":"acme-ui","version":"1.0.0"}`)
	p.write(lib, "index.js", "packed")
	dir := packsDir("s")
	os.MkdirAll(dir, 0o755)
	file, err := packOne(t.Context(), &target{repo: r, cfg: config.Default(), path: lib}, "acme-ui", ".", dir)
	if err != nil {
		t.Fatal(err)
	}
	p.pack = config.Pack{Name: "acme-ui", File: file, Direct: true}
	return p
}

func (p *realPnpmTest) write(dir, name, text string) {
	p.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
		p.t.Fatal(err)
	}
}

func (p *realPnpmTest) has() string {
	data, _ := os.ReadFile(filepath.Join(p.app, "node_modules", "acme-ui", "index.js"))
	return string(data)
}

func (p *realPnpmTest) lockfile() string {
	data, _ := os.ReadFile(filepath.Join(p.app, pnpmLock))
	return string(data)
}

func (p *realPnpmTest) install() error {
	files, err := packageFiles(p.t.Context(), p.app)
	if err != nil {
		return err
	}
	return installPacks(p.t.Context(), p.tg, &p.st, files, []config.Pack{p.pack})
}

// The real pnpm: the hook, the lockfile, and the way back, also when
// package.json has a change the lockfile does not have.
func TestPacksWithRealPnpm(t *testing.T) {
	p := newRealPnpmTest(t)
	lock := p.lockfile()
	if got := lockedVersions(p.tg, []manifest.Manifest{{File: "package.json"}}, "acme-ui"); got != "1.0.0" {
		t.Errorf("the version in the lockfile is %q:\n%s", got, lock)
	}
	install := func() {
		t.Helper()
		if err := p.install(); err != nil {
			t.Fatal(err)
		}
		if p.has() != "packed" || p.lockfile() != lock || packsReplaced(p.st) {
			t.Fatalf("after the install the app has %q, and the lockfile:\n%s", p.has(), p.lockfile())
		}
	}

	install()
	if err := uninstallPacks(t.Context(), p.tg, &p.st); err != nil {
		t.Fatal(err)
	}
	if p.has() != "published" || p.lockfile() != lock {
		t.Errorf("after the way back the app has %q, and the lockfile:\n%s", p.has(), p.lockfile())
	}

	install()
	p.write(p.app, "package.json", `{"name":"shop","private":true,"dependencies":{"acme-ui":"1.0.0","acme-new":"1.0.0"}}`)
	if err := uninstallPacks(t.Context(), p.tg, &p.st); err != nil {
		t.Fatal(err)
	}
	if got := p.lockfile(); p.has() != "published" || hasPackedFile([]byte(got)) || !strings.Contains(got, "acme-new") {
		t.Errorf("with a new package the app has %q, and the lockfile:\n%s", p.has(), got)
	}
}

// pnpm add by the agent, while the real pnpm installs for us.
func TestRealPnpmAddMeanwhile(t *testing.T) {
	p := newRealPnpmTest(t)
	old := runPackCommand
	t.Cleanup(func() { runPackCommand = old })
	runPackCommand = func(ctx context.Context, tg *target, dir string, args ...string) error {
		err := old(ctx, tg, dir, args...)
		if slices.ContainsFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "--config.global-pnpmfile=") }) {
			p.write(p.app, "package.json", `{"name":"shop","private":true,"dependencies":{"acme-ui":"1.0.0","acme-new":"1.0.0"}}`)
		}
		return err
	}

	if err := p.install(); err == nil || !strings.Contains(err.Error(), "was changed by someone else") {
		t.Errorf("err = %v", err)
	}
	if got := p.lockfile(); hasPackedFile([]byte(got)) || !strings.Contains(got, "acme-new") {
		t.Errorf("the lockfile:\n%s", got)
	}
}

// newFakeRegistry is an npm registry where every package has a version 1.0.0
// with an index.js that says "published".
func newFakeRegistry(t *testing.T) string {
	t.Helper()
	tarball := func(name string) []byte {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		tw := tar.NewWriter(zw)
		for _, f := range [][2]string{{"package.json", `{"name":"` + name + `","version":"1.0.0"}`}, {"index.js", "published"}} {
			if err := tw.WriteHeader(&tar.Header{Name: "package/" + f[0], Mode: 0o644, Size: int64(len(f[1]))}); err != nil {
				t.Error(err)
			}
			tw.Write([]byte(f[1]))
		}
		tw.Close()
		zw.Close()
		return buf.Bytes()
	}

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		name := strings.Trim(req.URL.Path, "/")
		if tgz, ok := strings.CutSuffix(name, ".tgz"); ok {
			w.Write(tarball(tgz))
			return
		}
		if !strings.HasPrefix(name, "acme-") {
			http.NotFound(w, req)
			return
		}
		sum := sha512.Sum512(tarball(name))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"name":%q,"dist-tags":{"latest":"1.0.0"},"modified":"2020-01-01T00:00:00.000Z","time":{"1.0.0":"2020-01-01T00:00:00.000Z"},"versions":{"1.0.0":{"name":%q,"version":"1.0.0","dist":{"tarball":"%s/%s.tgz","integrity":"sha512-%s"}}}}`,
			name, name, srv.URL, name, base64.StdEncoding.EncodeToString(sum[:]))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}
