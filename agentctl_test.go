package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
)

func TestParseTask(t *testing.T) {
	cfg := defaultConfig()
	tests := []struct {
		args       []string
		force      string
		kind, id   string
		branch     string
		linearTeam string
	}{
		{args: nil, kind: "", branch: "agent-0928-1030"},
		{args: []string{"ENG-123"}, kind: "issue", id: "ENG-123", branch: "eng-123"},
		{args: []string{"eng-123"}, kind: "issue", id: "ENG-123", branch: "eng-123"},
		{args: []string{"ENG-123"}, force: "sentry", kind: "sentry", id: "ENG-123", branch: "sentry-eng-123"},
		{args: []string{"ENG-123"}, linearTeam: "ENG", kind: "linear", id: "ENG-123", branch: "eng-123"},
		{args: []string{"MYAPP-123"}, linearTeam: "ENG", kind: "sentry", id: "MYAPP-123", branch: "sentry-myapp-123"},
		{args: []string{"MYAPP-JS-19E"}, kind: "sentry", id: "MYAPP-JS-19E", branch: "sentry-myapp-js-19e"},
		{args: []string{"MYAPP-1A3"}, kind: "sentry", id: "MYAPP-1A3", branch: "sentry-myapp-1a3"},
		{args: []string{"https://linear.app/acme/issue/ENG-42/fix-the-map-zoom"}, kind: "linear", id: "ENG-42", branch: "eng-42-fix-the-map-zoom"},
		{args: []string{"https://acme.sentry.io/issues/6123456/?project=1"}, kind: "sentry", branch: "sentry-6123456"},
		{args: []string{"fix the flaky login test please now ok"}, kind: "prompt", branch: "fix-the-flaky-login-test-please"},
		{args: []string{"fix", "flaky", "test"}, kind: "prompt", branch: "fix-flaky-test"},
		{args: []string{"refactor-auth"}, kind: "prompt", branch: "refactor-auth"},
		{args: []string{"NAVEGANTE-API-EM"}, kind: "sentry", id: "NAVEGANTE-API-EM", branch: "sentry-navegante-api-em"},
		{args: []string{"MYAPP-EM"}, kind: "sentry", id: "MYAPP-EM", branch: "sentry-myapp-em"},
	}
	now := time.Date(2026, 9, 28, 10, 30, 0, 0, time.UTC)
	for _, tt := range tests {
		c := cfg
		if tt.linearTeam != "" {
			c.LinearTeams = []string{tt.linearTeam}
		}
		got := parseTask(tt.args, tt.force, c)
		if got.Kind != tt.kind || (tt.id != "" && got.ID != tt.id) {
			t.Errorf("parseTask(%v) = %+v, want kind %q id %q", tt.args, got, tt.kind, tt.id)
		}
		if b := got.Branch(now); b != tt.branch {
			t.Errorf("parseTask(%v).Branch() = %q, want %q", tt.args, b, tt.branch)
		}
	}
}

func TestPromptNotesAndPorts(t *testing.T) {
	cfg := defaultConfig()
	task := parseTask([]string{"ENG-1", "only", "backend"}, "linear", cfg)
	p := task.Prompt(cfg, map[string]string{"branch": "eng-1"}, map[string]string{"PORT": "3010"})
	for _, want := range []string{"Linear issue ENG-1", "Extra instructions: only backend", "PORT=3010", "branch eng-1"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt missing %q:\n%s", want, p)
		}
	}
	if got := (Task{}).Prompt(cfg, nil, nil); got != "" {
		t.Errorf("empty task should give empty prompt, got %q", got)
	}
}

func TestAutoShip(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "agentctl"), 0o755)
	os.WriteFile(filepath.Join(home, "agentctl", "config.toml"), []byte("auto_ship = true\n[repos.myrepo]\nauto_ship = \"draft\"\n"), 0o644)
	repo := t.TempDir()
	load := func(name string) Config {
		t.Helper()
		cfg, err := loadConfig(&Repo{Primary: repo, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	if got := load("other").shipCommand(); got != "agentctl ship" {
		t.Errorf("top level: %q", got)
	}
	cfg := load("myrepo")
	if got := cfg.shipCommand(); got != "agentctl ship --draft" {
		t.Errorf("repo: %q", got)
	}
	if out := formatConfig(cfg); !strings.Contains(out, "auto_ship = \"draft\"\n") {
		t.Errorf("formatConfig:\n%s", out)
	}
	task := parseTask([]string{"ENG-1"}, "linear", cfg)
	if p := task.Prompt(cfg, nil, nil); !strings.Contains(p, "run `agentctl ship --draft`") || !strings.Contains(p, "first run `agentctl feedback`") {
		t.Errorf("prompt does not say to ship and to look for PR comments:\n%s", p)
	}

	os.WriteFile(filepath.Join(repo, ".agentctl.toml"), []byte("auto_ship = false\n"), 0o644)
	cfg = load("myrepo")
	if p := task.Prompt(cfg, nil, nil); strings.Contains(p, "agentctl ship") {
		t.Errorf("auto_ship = false still ships:\n%s", p)
	}
	if out := formatConfig(cfg); !strings.Contains(out, "auto_ship = false\n") {
		t.Errorf("formatConfig:\n%s", out)
	}

	os.WriteFile(filepath.Join(repo, ".agentctl.toml"), []byte("auto_ship = \"yes\"\n"), 0o644)
	if _, err := loadConfig(&Repo{Primary: repo, Name: "myrepo"}); err == nil {
		t.Error("want an error for auto_ship = \"yes\"")
	}
}

func TestAutoMerge(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "agentctl"), 0o755)
	os.WriteFile(filepath.Join(home, "agentctl", "config.toml"), []byte("[repos.myrepo]\nauto_merge = true\n"), 0o644)
	repo := t.TempDir()
	cfg, err := loadConfig(&Repo{Primary: repo, Name: "myrepo"})
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.AutoMerge || !strings.Contains(formatConfig(cfg), "auto_merge = true\n") {
		t.Errorf("auto_merge not read:\n%s", formatConfig(cfg))
	}
	os.WriteFile(filepath.Join(repo, ".agentctl.toml"), []byte("auto_merge = false\n"), 0o644)
	if cfg, _ := loadConfig(&Repo{Primary: repo, Name: "myrepo"}); cfg.AutoMerge {
		t.Error(".agentctl.toml auto_merge = false did not win")
	}

	for _, c := range []struct {
		squash, rebase bool
		want           string
	}{
		{true, true, "SQUASH"},
		{true, false, "SQUASH"},
		{false, true, "REBASE"},
		{false, false, ""}, // only merge commits: never
	} {
		if got := autoMergeMethod(c.squash, c.rebase); got != c.want {
			t.Errorf("autoMergeMethod(%v, %v) = %q, want %q", c.squash, c.rebase, got, c.want)
		}
	}
}

func TestWriteEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	os.WriteFile(path, []byte("# comment\nexport DJANGO_PORT=8002\nexport DEBUG=True\n"), 0o644)
	if err := writeEnv(dir, ".env", map[string]string{"DJANGO_PORT": "8012", "VITE_PORT": "5183", "URL": "a b"}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	want := "# comment\nexport DJANGO_PORT=8012\nexport DEBUG=True\n\n# Set by agentctl for this worktree\nexport URL=\"a b\"\nexport VITE_PORT=5183\n"
	if string(data) != want {
		t.Errorf("got:\n%s\nwant:\n%s", data, want)
	}
	env := readEnv(path)
	if env["URL"] != "a b" || env["DJANGO_PORT"] != "8012" {
		t.Errorf("readEnv = %v", env)
	}
}

func TestDetectPorts(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, ".env"), []byte("export DJANGO_PORT=8002\nPGPORT=5432\nREDIS_PORT=6379\n#VITE_PORT=5173\nPORT=3000\nSSH_PORT=22\n"), 0o644)
	got := detectPorts(&Repo{Primary: dir}, defaultConfig())
	if len(got) != 2 || got["DJANGO_PORT"] != 8002 || got["PORT"] != 3000 {
		t.Errorf("detectPorts = %v", got)
	}
}

func TestConfigLayers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "agentctl"), 0o755)
	os.WriteFile(filepath.Join(home, "agentctl", "config.toml"), []byte(`
branch_prefix = "you/"
[ports]
GLOBAL_PORT = 1
[repos.myrepo]
port_stride = 1
setup = ["make setup"]
[repos.myrepo.ports]
WEB_PORT = 8000
[repos.other]
branch_prefix = "nope/"
`), 0o644)
	repo := t.TempDir()
	os.WriteFile(filepath.Join(repo, ".agentctl.toml"), []byte("worktree_dir = \"~/wt/{repo}\"\n[env]\nX = \"{n}\"\n"), 0o644)

	cfg, err := loadConfig(&Repo{Primary: repo, Name: "myrepo"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BranchPrefix != "you/" || cfg.PortStride != 1 || cfg.Setup[0] != "make setup" || cfg.Harness != "claude-code" {
		t.Errorf("cfg = %+v", cfg)
	}
	if !cfg.portsSet || cfg.Ports["WEB_PORT"] != 8000 || cfg.Ports["GLOBAL_PORT"] != 1 || cfg.Env["X"] != "{n}" {
		t.Errorf("maps = %v %v", cfg.Ports, cfg.Env)
	}
	userHome, _ := os.UserHomeDir()
	if got := cfg.worktreeRoot(&Repo{Primary: repo, Name: "myrepo"}); got != filepath.Join(userHome, "wt", "myrepo") {
		t.Errorf("worktreeRoot = %s", got)
	}

	os.WriteFile(filepath.Join(repo, ".agentctl.toml"), []byte("typo_key = 1\n"), 0o644)
	if _, err := loadConfig(&Repo{Primary: repo, Name: "myrepo"}); err == nil {
		t.Error("expected error for unknown key")
	}
}

func TestTemplateVarsEnv(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, ".env"), []byte("export REGION=eu\n"), 0o644)
	vars := templateVars(&Repo{Primary: dir, Name: "myapp"}, defaultConfig(), "/wt", "b", "b")
	vars["n"] = "3"
	if got := expand("myapp_{env.REGION}_wt{n}", vars); got != "myapp_eu_wt3" {
		t.Errorf("expand = %q", got)
	}
}

func TestNotification(t *testing.T) {
	tests := []struct {
		old, cur string
		want     string
	}{
		{"working", "blocked", "needs your input"},
		{"idle", "blocked", "needs your input"},
		{"working", "done", "is done"},
		{"working", "idle", "is done"},
		{"done", "idle", ""},    // you looked at it
		{"idle", "working", ""}, // started
		{"blocked", "blocked", ""},
		{"blocked", "working", ""},
	}
	for _, tt := range tests {
		got, _, ok := notification(tt.old, tt.cur)
		if got != tt.want || ok != (tt.want != "") {
			t.Errorf("notification(%s -> %s) = %q, %v; want %q", tt.old, tt.cur, got, ok, tt.want)
		}
	}
}

func TestDefaultBranchPrefix(t *testing.T) {
	p := defaultConfig().BranchPrefix
	if p == "" || !strings.HasSuffix(p, "/") || strings.Count(p, "/") != 1 {
		t.Errorf("BranchPrefix = %q, want \"<user>/\"", p)
	}
}

// Another process on the IPv4 port (puma-dev on 80) must make the proxy
// fail, not leave it on IPv6 only while 127.0.0.1 reaches the other process.
func TestListenAllIPv4Taken(t *testing.T) {
	other, err := net.Listen("tcp4", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	port := other.Addr().(*net.TCPAddr).Port
	if ls, err := listenAll(port); err == nil {
		for _, l := range ls {
			l.Close()
		}
		t.Fatalf("listenAll(%d) succeeded with the IPv4 port taken", port)
	}
	other.Close()
	ls, err := listenAll(port)
	if err != nil {
		t.Fatalf("listenAll(%d) on a free port: %v", port, err)
	}
	for _, l := range ls {
		l.Close()
	}
}

// Vite on Node 17+ listens on localhost, which macOS resolves to ::1, so
// the app answers on ::1 only. The proxy and the index page must find it.
func TestProxyIPv6App(t *testing.T) {
	l, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skip("no IPv6 loopback:", err)
	}
	app := &httptest.Server{Listener: l, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "ipv6 app")
	})}}
	app.Start()
	defer app.Close()
	port := l.Addr().(*net.TCPAddr).Port

	r := &router{routes: map[string]route{
		"eng-1.myapp.local": {host: "eng-1.myapp.local", name: "eng-1", repo: "myapp", port: port},
		"myapp.local":       {host: "myapp.local", repo: "myapp", index: true},
	}}
	do := func(host string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "http://"+host+"/", nil)
		req.RemoteAddr = "127.0.0.1:5000"
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	if rec := do("eng-1.myapp.local"); rec.Code != 200 || rec.Body.String() != "ipv6 app" {
		t.Errorf("proxied: %d %q", rec.Code, rec.Body.String())
	}
	if body := do("myapp.local").Body.String(); !strings.Contains(body, `class="on">running`) {
		t.Errorf("index page does not show the app running:\n%s", body)
	}
	if !portBusy(port) {
		t.Errorf("portBusy(%d) = false with the app on ::1", port)
	}
}

func TestProxy(t *testing.T) {
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "host=%s", r.Host)
	}))
	defer app.Close()
	port, _ := strconv.Atoi(app.URL[strings.LastIndex(app.URL, ":")+1:])

	r := &router{routes: map[string]route{
		"eng-1.myapp.local": {host: "eng-1.myapp.local", name: "eng-1", port: port},
		"eng-2.myapp.local": {host: "eng-2.myapp.local", name: "eng-2", port: 1},
	}}
	do := func(host, remote string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "http://"+host+"/x", nil)
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	if rec := do("eng-1.myapp.local", "127.0.0.1:5000"); rec.Code != 200 || rec.Body.String() != "host=eng-1.myapp.local" {
		t.Errorf("proxied: %d %q", rec.Code, rec.Body.String())
	}
	r.routes["sb-1.lib.local"] = route{host: "sb-1.lib.local", name: "sb-1", port: port, localhost: true}
	if rec := do("sb-1.lib.local", "127.0.0.1:5000"); rec.Body.String() != "host=localhost:"+strconv.Itoa(port) {
		t.Errorf("proxy_localhost: %q", rec.Body.String())
	}
	if rec := do("eng-1.myapp.local", "192.168.1.20:5000"); rec.Code != http.StatusForbidden {
		t.Errorf("remote client: got %d, want 403", rec.Code)
	}
	if rec := do("eng-2.myapp.local", "127.0.0.1:5000"); rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "agentctl dev eng-2") {
		t.Errorf("not running: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do("nope.myapp.local", "[::1]:5000"); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "eng-1.myapp.local") {
		t.Errorf("unknown host: %d", rec.Code)
	}
	r.routes["myapp.local"] = route{host: "myapp.local", repo: "myapp", index: true}
	r.routes["eng-1.myapp.local"] = route{host: "eng-1.myapp.local", name: "eng-1", repo: "myapp", port: port, agent: "working"}
	r.routes["web-1.other.local"] = route{host: "web-1.other.local", name: "web-1", repo: "other", port: 1}
	body := do("myapp.local", "127.0.0.1:5000").Body.String()
	if !strings.Contains(body, "eng-1.myapp.local") || !strings.Contains(body, "working") || !strings.Contains(body, "running") || strings.Contains(body, "web-1") {
		t.Errorf("index page:\n%s", body)
	}
}

func TestProxyShared(t *testing.T) {
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "host=%s proto=%s", r.Host, r.Header.Get("X-Forwarded-Proto"))
	}))
	defer app.Close()
	port, _ := strconv.Atoi(app.URL[strings.LastIndex(app.URL, ":")+1:])

	wt, other := t.TempDir(), t.TempDir()
	for _, dir := range []string{wt, other} {
		os.MkdirAll(filepath.Join(dir, ".agentctl"), 0o755)
		os.WriteFile(filepath.Join(dir, shareFile), []byte(`{"url":"https://mac.tail1.ts.net:8443","port":8443}`), 0o644)
	}
	shares := sharedRoutes(map[string]route{
		"sb-1.lib.local": {host: "sb-1.lib.local", name: "sb-1", path: wt, port: port, localhost: true, https: true},
		// Without proxy_localhost, share goes straight to the app, not here.
		"eng-1.myapp.local": {host: "eng-1.myapp.local", name: "eng-1", path: other, port: port},
	})
	r := &router{routes: map[string]route{}, shares: shares}
	if len(r.shares) != 1 {
		t.Fatalf("shares = %v", r.shares)
	}
	req := httptest.NewRequest("GET", "http://mac.tail1.ts.net:8443/x", nil)
	req.RemoteAddr = "127.0.0.1:5000"
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if want := fmt.Sprintf("host=localhost:%d proto=https", port); rec.Code != 200 || rec.Body.String() != want {
		t.Errorf("shared: %d %q, want %q", rec.Code, rec.Body.String(), want)
	}
}

func TestHostName(t *testing.T) {
	if got := hostName("myapp", "/x/.worktrees/sentry-myapp-2tb"); got != "sentry-myapp-2tb.myapp.local" {
		t.Errorf("hostName = %q", got)
	}
	r := &Repo{Name: "myapp", Primary: "/x/myapp"}
	if v := templateVars(r, defaultConfig(), "/x/myapp", "main", "myapp"); v["host"] != "main.myapp.local" || v["url"] != "http://main.myapp.local" {
		t.Errorf("main checkout host = %q, url = %q", v["host"], v["url"])
	}
}

func TestRepoDiscoveryAndOwners(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	root := t.TempDir()
	for _, p := range []string{"github.com/org/myapp", "github.com/org/myapp-admin", "github.com/me/tool"} {
		os.MkdirAll(filepath.Join(root, p, ".git"), 0o755)
	}
	// A linked worktree (.git file) and dirs inside a repo are not repos.
	os.MkdirAll(filepath.Join(root, "github.com/org/myapp/.worktrees/x"), 0o755)
	os.WriteFile(filepath.Join(root, "github.com/org/myapp/.worktrees/x/.git"), []byte("gitdir: ..."), 0o644)
	os.MkdirAll(filepath.Join(root, "github.com/org/myapp/sub/.git"), 0o755)

	cfg := defaultConfig()
	cfg.ReposDirs = []string{root}
	repos := knownRepos(cfg)
	var names []string
	for _, kr := range repos {
		names = append(names, kr.Name)
	}
	if strings.Join(names, ",") != "myapp,myapp-admin,tool" {
		t.Fatalf("knownRepos = %v", names)
	}

	os.WriteFile(filepath.Join(root, "github.com/me/tool/.agentctl.toml"), []byte(`linear_teams = ["TL"]`), 0o644)
	for id, want := range map[string]string{
		"MYAPP-2TB":      "myapp",
		"MYAPP-JS-19E":   "myapp",
		"MYAPP-ADMIN-1A": "myapp-admin",
		"TL-12":          "tool",
		"XYZ-1":          "",
	} {
		var got []string
		for _, kr := range issueOwners(repos, id) {
			got = append(got, kr.Name)
		}
		if strings.Join(got, ",") != want {
			t.Errorf("issueOwners(%s) = %v, want %s", id, got, want)
		}
	}
}

func TestPRStatus(t *testing.T) {
	for _, c := range []struct{ state, decision, want string }{
		{"OPEN", "APPROVED", "approved"},
		{"OPEN", "REVIEW_REQUIRED", "waiting"},
		{"OPEN", "CHANGES_REQUESTED", "changes"},
		{"OPEN", "", "open"},
		{"MERGED", "APPROVED", "merged"},
		{"CLOSED", "REVIEW_REQUIRED", "closed"},
	} {
		pr := &pullRequest{State: c.state, ReviewDecision: c.decision}
		if got := pr.status(); got != c.want {
			t.Errorf("%s/%s: got %q, want %q", c.state, c.decision, got, c.want)
		}
	}
}

func TestReviewState(t *testing.T) {
	dir := t.TempDir()
	run := func(d string, args ...string) {
		cmd := exec.Command("git", append([]string{"-C", d}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	primary := filepath.Join(dir, "repo")
	os.MkdirAll(primary, 0o755)
	run(primary, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(primary, "a.txt"), []byte("a\n"), 0o644)
	run(primary, "add", ".")
	run(primary, "commit", "-qm", "init")
	wt := filepath.Join(dir, "wt")
	run(primary, "worktree", "add", "-q", "-b", "feat", wt)

	r, err := findRepo(wt)
	if err != nil {
		t.Fatal(err)
	}
	tg := &target{repo: r, cfg: defaultConfig(), path: r.Checkout, branch: r.Branch}
	if got := reviewState(tg, false); got != "-" {
		t.Errorf("no changes: %q", got)
	}
	os.WriteFile(filepath.Join(wt, ".env"), []byte("PORT=3010\n"), 0o644) // ours, ignored
	os.WriteFile(filepath.Join(wt, "a.txt"), []byte("changed\n"), 0o644)
	if files := changedFiles(tg); len(files) != 1 || files[0] != "a.txt" {
		t.Errorf("changedFiles = %q", files)
	}
	if got := reviewState(tg, false); got != "needed" {
		t.Errorf("changed: %q", got)
	}
	if got := reviewState(tg, true); got != "reviewing" {
		t.Errorf("reviewing: %q", got)
	}
	os.MkdirAll(filepath.Join(wt, ".agentctl"), 0o755)
	review := filepath.Join(wt, reviewFile)
	os.WriteFile(review, []byte("1. **a.txt:1** bad\n2. **a.txt:2** worse\n   more text\n"), 0o644)
	future := time.Now().Add(time.Minute)
	os.Chtimes(review, future, future)
	if got := reviewState(tg, false); got != "2 findings" {
		t.Errorf("reviewed: %q", got)
	}
	later := future.Add(time.Minute)
	os.Chtimes(filepath.Join(wt, "a.txt"), later, later)
	if got := reviewState(tg, false); got != "outdated" {
		t.Errorf("changed after review: %q", got)
	}
	os.WriteFile(review, []byte("No findings.\n"), 0o644)
	os.Chtimes(review, later.Add(time.Minute), later.Add(time.Minute))
	if got := reviewState(tg, false); got != "clean" {
		t.Errorf("clean review: %q", got)
	}
}

func TestBareCommandPrintsHelp(t *testing.T) {
	old := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w
	err := run(nil)
	w.Close()
	os.Stdout = old
	out, _ := io.ReadAll(r)
	if err != nil || !strings.Contains(string(out), "Usage:") {
		t.Errorf("run() = %v, output %q", err, out)
	}
}

func TestDescribeWork(t *testing.T) {
	wt := t.TempDir()
	cases := []struct{ kind, title, want string }{
		{"claude", "Sentry issue MYAPP-JS-1BD", "Sentry issue MYAPP-JS-1BD"},
		{"codex", "Review ENG-1 changes | eng-1", "Review ENG-1 changes"},
		{"claude", "Claude Code", ""},
		{"claude", "claude 'Work on Linear issue ENG-1'", ""},
		{"claude", "~/dev/myapp/.worktrees/eng-1", ""},
		{"claude", "", ""},
		{"pi", "π - " + filepath.Base(wt), ""},
		{"agy", "agy", ""},
		{"agy", "agy -i", ""},
		{"agy", "Antigravity", ""},
		{"agy", "Antigravity hooks", "Antigravity hooks"},
	}
	for _, c := range cases {
		if got := describeWork(c.kind, c.title, wt); got != c.want {
			t.Errorf("describeWork(%q) = %q, want %q", c.title, got, c.want)
		}
	}
	// A prefix without a space after it is only cut when it is the whole title.
	claude, _ := harnessFor("claude")
	pi, _ := harnessFor("pi")
	for title, want := range map[string]string{"Claude Code": "", "Claude Code plugin hooks": "Claude Code plugin hooks", "Claude Codex setup": "Claude Codex setup"} {
		if got := claude.cleanTitle(title); got != want {
			t.Errorf("cleanTitle(%q) = %q, want %q", title, got, want)
		}
	}
	if got := pi.cleanTitle("π - fix login"); got != "fix login" {
		t.Errorf("pi cleanTitle = %q", got)
	}
	os.MkdirAll(filepath.Join(wt, ".agentctl"), 0o755)
	os.WriteFile(filepath.Join(wt, taskFile), []byte("Linear ENG-1 backend only\n"), 0o644)
	if got := describeWork("claude", "Claude Code", wt); got != "Linear ENG-1 backend only" {
		t.Errorf("fallback to task file: %q", got)
	}
	if got := (Task{Kind: "prompt", Notes: "fix  the\nflaky test"}).Summary(); got != "fix the flaky test" {
		t.Errorf("Summary = %q", got)
	}
	if got := truncate("abcdefghij", 5); got != "abcd…" {
		t.Errorf("truncate = %q", got)
	}
}

func TestAutoState(t *testing.T) {
	wt := t.TempDir()
	if st := loadAuto(wt); st != (autoState{}) {
		t.Errorf("empty state = %+v", st)
	}
	saveAuto(wt, autoState{ReviewedHead: "abc", Rounds: 2, Pending: true})
	if st := loadAuto(wt); st.ReviewedHead != "abc" || st.Rounds != 2 || !st.Pending {
		t.Errorf("round trip = %+v", st)
	}
	if plural(1, "finding") != "1 finding" || plural(3, "finding") != "3 findings" {
		t.Error("plural")
	}
}

func TestFormatConfigRoundTrip(t *testing.T) {
	cfg := defaultConfig()
	cfg.Prepare = []string{"a 'quoted' cmd", `b "x"`}
	cfg.Files = map[string]string{"local.toml": "[env]\nX = \"{host}\"\n"}
	cfg.Ports = map[string]int{"PORT": 3000}
	out := formatConfig(cfg)
	var back Config
	if _, err := toml.Decode(out, &back); err != nil {
		t.Fatalf("output is not valid TOML: %v\n%s", err, out)
	}
	if back.Files["local.toml"] != cfg.Files["local.toml"] || back.Prepare[1] != cfg.Prepare[1] || back.Ports["PORT"] != 3000 {
		t.Errorf("round trip lost data:\n%s", out)
	}
}

const homeSample = `# my config
repos_dirs = ["~/dev"]

# the shop app
[repos.shop]
dev = "npm run dev"

[repos.shop.ports]
PORT = 3000

# next one
[repos.other]
dev = "make run"
`

func TestSectionEditing(t *testing.T) {
	if got := sectionNames(homeSample); strings.Join(got, ",") != "shop,other" {
		t.Errorf("sectionNames = %v", got)
	}
	want := "# the shop app\n[repos.shop]\ndev = \"npm run dev\"\n\n[repos.shop.ports]\nPORT = 3000"
	if got := repoSection(homeSample, "shop"); got != want {
		t.Errorf("repoSection:\n%q\nwant\n%q", got, want)
	}
	replaced := replaceSection(homeSample, "shop", "[repos.shop]\ndev = \"pnpm dev\"\n")
	if strings.Contains(replaced, "npm run dev") || !strings.Contains(replaced, `dev = "pnpm dev"`) ||
		!strings.Contains(replaced, "# next one\n[repos.other]") || !strings.HasPrefix(replaced, "# my config") {
		t.Errorf("replaceSection:\n%s", replaced)
	}
	added := replaceSection(homeSample, "new", "[repos.new]\ndev = \"x\"\n")
	if !strings.HasSuffix(added, "dev = \"make run\"\n\n[repos.new]\ndev = \"x\"\n") {
		t.Errorf("append:\n%s", added)
	}
	if got := toLocal("[repos.shop]\ndev = \"x\"\n[repos.shop.ports]\nPORT = 1\n", "shop"); got != "# agentctl config for shop\ndev = \"x\"\n[ports]\nPORT = 1\n" {
		t.Errorf("toLocal = %q", got)
	}
	if got := removeSection(homeSample, "shop"); strings.Contains(got, "shop") || !strings.HasPrefix(got, "# my config") ||
		!strings.HasSuffix(got, "\n\n# next one\n[repos.other]\ndev = \"make run\"\n") {
		t.Errorf("removeSection:\n%s", got)
	}
	if got := removeSection(homeSample, "other"); strings.Contains(got, "other") || !strings.HasSuffix(got, "PORT = 3000\n") {
		t.Errorf("removeSection last:\n%q", got)
	}
	if got := replaceSection("a = 1\n\n[repos.shop]\ndev = \"x\"\n", "shop", "[repos.shop]\ndev = \"y\"\n"); got != "a = 1\n\n[repos.shop]\ndev = \"y\"\n" {
		t.Errorf("replaceSection lost the blank line: %q", got)
	}
	section := "[repos.shop]\ndev = \"x\"\n\n[repos.shop.ports]\nPORT = 1\n"
	if got := fromLocal(toLocal(section, "shop"), "shop"); got != section {
		t.Errorf("fromLocal(toLocal) = %q", got)
	}
	if got := fromLocal("# team config\n[env]\nA = \"b\"\n", "shop"); got != "[repos.shop]\n# team config\n[repos.shop.env]\nA = \"b\"\n" {
		t.Errorf("fromLocal = %q", got)
	}
	rest, path := splitPath("[repos.shop]\npath = \"~/x/shop\"\ndev = \"x\"\n[repos.shop.files]\npath = \"keep\"\n")
	if path != `path = "~/x/shop"` || rest != "[repos.shop]\ndev = \"x\"\n[repos.shop.files]\npath = \"keep\"\n" {
		t.Errorf("splitPath = %q, %q", rest, path)
	}
	if _, path := splitPath("[repos.shop]\ndev = \"x\"\n"); path != "" {
		t.Errorf("splitPath found %q", path)
	}
	r := &Repo{Name: "shop", Primary: "/x/shop"}
	if p := initPrompt(r, homeSample, "dev = \"local\"\n"); !strings.Contains(p, "starting point") ||
		!strings.Contains(p, `dev = "npm run dev"`) || !strings.Contains(p, `dev = "local"`) {
		t.Error("initPrompt leaves out the existing config")
	}
	if p := initPrompt(&Repo{Name: "new", Primary: "/x/new"}, homeSample, ""); strings.Contains(p, "starting point") {
		t.Error("initPrompt claims config for a new repo")
	}
}

// A [files] entry holds a whole file, so it can have lines that look like
// table headers.
const homeWithFiles = `a = 1

[repos.shop]
dev = "x"

[repos.shop.files]
"mise.local.toml" = """
# made by agentctl
[env]
URL = "{url}"
"""
other = '''
[tools]
'''

[repos.next]
dev = "y"
`

func TestSectionWithFileContents(t *testing.T) {
	if got := sectionNames(homeWithFiles); strings.Join(got, ",") != "shop,next" {
		t.Errorf("sectionNames = %v", got)
	}
	section := repoSection(homeWithFiles, "shop")
	if !strings.HasSuffix(section, "other = '''\n[tools]\n'''") {
		t.Errorf("repoSection stops early:\n%s", section)
	}
	if got := removeSection(homeWithFiles, "shop"); got != "a = 1\n\n[repos.next]\ndev = \"y\"\n" {
		t.Errorf("removeSection = %q", got)
	}
	local := toLocal(section, "shop")
	if !strings.Contains(local, "\n[files]\n") || !strings.Contains(local, "\n[env]\nURL") || !strings.Contains(local, "\n[tools]\n") {
		t.Errorf("toLocal changed the file contents:\n%s", local)
	}
	if got := fromLocal(local, "shop"); got != section {
		t.Errorf("fromLocal(toLocal) =\n%s\nwant\n%s", got, section)
	}
	if _, path := splitPath("[repos.shop]\nx = \"\"\"\npath = 1\n\"\"\"\n"); path != "" {
		t.Errorf("splitPath found %q inside a string", path)
	}
	for _, text := range []string{homeWithFiles, local, removeSection(homeWithFiles, "shop")} {
		var v map[string]any
		if _, err := toml.Decode(text, &v); err != nil {
			t.Errorf("not valid TOML: %v\n%s", err, text)
		}
	}
	if err := writeTOML(filepath.Join(t.TempDir(), "c.toml"), "x = \"\"\"\n"); err == nil {
		t.Error("writeTOML wrote broken TOML")
	}
}

func TestExtractAndCheck(t *testing.T) {
	out := "Here it is:\n\n```toml\n[repos.shop]\ndev = \"npm run dev\"\nweb_port = \"PORT\"\n[repos.shop.ports]\nPORT = 3000\n```\nDone."
	section := extractTOML(out)
	r := &Repo{Name: "shop", Primary: t.TempDir()}
	if err := checkSection(r, section); err != nil {
		t.Errorf("valid draft rejected: %v\n%s", err, section)
	}
	if err := checkSection(r, "[repos.shop]\nnot_a_key = 1\n"); err == nil || !strings.Contains(err.Error(), "not_a_key") {
		t.Errorf("unknown key not caught: %v", err)
	}
	if err := checkSection(r, "[repos.other]\ndev = \"x\"\n"); err == nil {
		t.Error("wrong repo name not caught")
	}
	if err := checkSection(r, "dev = \"x\"\n"); err == nil {
		t.Error("missing [repos.shop] not caught")
	}
}

func TestClaudeResult(t *testing.T) {
	if got, err := claudeResult("/x", []byte(`{"is_error":false,"subtype":"success","result":"ok"}`), nil); err != nil || got != "ok" {
		t.Errorf("success: %q, %v", got, err)
	}
	fail := errors.New("exit status 1")
	out := `{"is_error":true,"subtype":"error_max_turns","result":"Credit balance is too low","terminal_reason":"api_error","api_error_status":400,"permission_denials":[{"tool_name":"Bash"},{"tool_name":"Bash"}]}`
	_, err := claudeResult("/x", []byte(out), fail)
	for _, want := range []string{"exit status 1", "Credit balance is too low", "error_max_turns", "api_error", "400", "Denied tools: Bash\n"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error lacks %q: %v", want, err)
		}
	}
	if _, err := claudeResult("/x", []byte("Not logged in\n"), fail); err == nil || !strings.Contains(err.Error(), "Not logged in") {
		t.Errorf("plain stdout lost: %v", err)
	}
}

// gitRepoWithOrigin makes a repo with a bare "origin" and a worktree on
// branch feat, like agentctl would.
func gitRepoWithOrigin(t *testing.T) (primary, wt string, run func(dir string, args ...string)) {
	dir := t.TempDir()
	run = func(d string, args ...string) {
		cmd := exec.Command("git", append([]string{"-C", d}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	origin := filepath.Join(dir, "origin.git")
	primary = filepath.Join(dir, "repo")
	os.MkdirAll(primary, 0o755)
	run(dir, "init", "-q", "--bare", "-b", "main", origin)
	run(primary, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(primary, "a.txt"), []byte("a\n"), 0o644)
	run(primary, "add", ".")
	run(primary, "commit", "-qm", "init")
	run(primary, "remote", "add", "origin", origin)
	run(primary, "push", "-q", "-u", "origin", "main")
	run(primary, "remote", "set-head", "origin", "main")
	wt = filepath.Join(primary, ".worktrees", "feat")
	run(primary, "worktree", "add", "-q", "-b", "you/feat", wt)
	return primary, wt, run
}

func TestGCReason(t *testing.T) {
	_, wt, run := gitRepoWithOrigin(t)
	r, _ := findRepo(wt)
	tg := &target{repo: r, cfg: defaultConfig(), path: r.Checkout, branch: r.Branch}

	if got := gcReason(tg, false, true); got != "" {
		t.Errorf("fresh worktree with an agent: %q", got)
	}
	if got := gcReason(tg, false, false); !strings.Contains(got, "nothing was done") {
		t.Errorf("empty worktree without agent: %q", got)
	}
	os.WriteFile(filepath.Join(wt, "b.txt"), []byte("b\n"), 0o644)
	run(wt, "add", ".")
	run(wt, "commit", "-qm", "Add b")
	if got := gcReason(tg, false, false); got != "" {
		t.Errorf("unpushed work: %q", got)
	}
	run(wt, "push", "-q", "-u", "origin", "you/feat")
	run(wt, "push", "-q", "origin", "--delete", "you/feat")
	run(wt, "fetch", "-q", "--prune", "origin")
	if got := gcReason(tg, false, false); got != "branch deleted on origin" {
		t.Errorf("deleted on origin: %q", got)
	}
}

func TestAutoGCKeeps(t *testing.T) {
	_, wt, run := gitRepoWithOrigin(t)
	r, _ := findRepo(wt)
	tg := &target{repo: r, cfg: defaultConfig(), path: r.Checkout, branch: r.Branch}

	if !autoGCKeeps(gcItem{tg, gcEmpty}) {
		t.Error("removes an empty worktree that was just made")
	}
	old := time.Now().Add(-2 * autoGCEmptyAge)
	os.Chtimes(filepath.Join(wt, ".git"), old, old)
	if autoGCKeeps(gcItem{tg, gcEmpty}) {
		t.Error("keeps an empty worktree that is two days old")
	}
	os.WriteFile(filepath.Join(wt, "b.txt"), []byte("b\n"), 0o644)
	run(wt, "add", ".")
	run(wt, "commit", "-qm", "Add b")
	if !autoGCKeeps(gcItem{tg, "PR #1 closed"}) {
		t.Error("removes commits that are not pushed")
	}
	run(wt, "push", "-q", "-u", "origin", "you/feat")
	if autoGCKeeps(gcItem{tg, "PR #1 closed"}) {
		t.Error("keeps a closed PR's worktree whose commits are pushed")
	}
}

func TestPRText(t *testing.T) {
	_, wt, run := gitRepoWithOrigin(t)
	for _, msg := range []string{"Fix the zoom level", "Add a regression test"} {
		os.WriteFile(filepath.Join(wt, msg+".txt"), []byte(msg), 0o644)
		run(wt, "add", ".")
		run(wt, "commit", "-qm", msg)
	}
	os.MkdirAll(filepath.Join(wt, ".agentctl"), 0o755)
	os.WriteFile(filepath.Join(wt, taskFile), []byte("Linear ENG-42 backend only\n"), 0o644)
	r, _ := findRepo(wt)
	tg := &target{repo: r, cfg: defaultConfig(), path: r.Checkout, branch: r.Branch}
	a := &app{cfg: defaultConfig()}
	title, body := a.prText(tg, reviewBase(tg))
	if title != "ENG-42: Fix the zoom level" {
		t.Errorf("title = %q", title)
	}
	for _, want := range []string{"Fixes ENG-42", "- Fix the zoom level", "- Add a regression test"} {
		if !strings.Contains(body, want) {
			t.Errorf("body missing %q:\n%s", want, body)
		}
	}
	if got := defaultBranch(tg); got != "main" {
		t.Errorf("defaultBranch = %q", got)
	}

	// The agent's text replaces the commit list; the issue link stays.
	os.WriteFile(filepath.Join(wt, prFile), []byte("# Keep the zoom level on reload\n\n## Summary\n\nzoom is saved\n"), 0o644)
	title, body = a.prText(tg, reviewBase(tg))
	if title != "ENG-42: Keep the zoom level on reload" || !strings.HasPrefix(body, "Fixes ENG-42\n\n## Summary") || strings.Contains(body, "## Changes") {
		t.Errorf("agent text: %q\n%s", title, body)
	}
	// Off for this repo: the commits again.
	tg.cfg.PRDescription = "commits"
	if title, _ = a.prText(tg, reviewBase(tg)); title != "ENG-42: Fix the zoom level" {
		t.Errorf("commits: title = %q", title)
	}
	// A loop's run: its branch name is no issue ID.
	os.WriteFile(filepath.Join(wt, taskFile), []byte("LOOP-UX-1025-1415 Find small UX wins\n"), 0o644)
	tg.branch = "you/loop-ux-1025-1415"
	if title, body = a.prText(tg, reviewBase(tg)); title != "Fix the zoom level" || strings.Contains(body, "Fixes") {
		t.Errorf("loop run: %q\n%s", title, body)
	}
	tg.branch = r.Branch
	// Written before the last commit: out of date.
	tg.cfg.PRDescription = "agent"
	old := time.Now().Add(-time.Hour)
	os.Chtimes(filepath.Join(wt, prFile), old, old)
	if _, _, ok := readPRFile(tg); ok {
		t.Error("an old PR text counts")
	}
}

func TestSessionCost(t *testing.T) {
	if p, _ := priceFor("claude-opus-5-5"); p.input != 4 {
		t.Errorf("opus 5.5 matched %v", p)
	}
	if p, _ := priceFor("claude-opus-5-20260401"); p.input != 5 {
		t.Errorf("opus 5 matched %v", p)
	}
	if p, _ := priceFor("claude-sonnet-4-6"); p.input != 3 {
		t.Errorf("sonnet 4.6 matched %v", p)
	}
	if _, ok := priceFor("gpt-6"); ok {
		t.Error("unknown model priced")
	}

	path := filepath.Join(t.TempDir(), "s.jsonl")
	lines := []string{
		`{"type":"user","message":{"role":"user","content":"hi"}}`,
		// One message, logged twice (one line per content block): counted once.
		`{"type":"assistant","message":{"id":"m1","model":"claude-opus-5-5","usage":{"input_tokens":1000000,"output_tokens":100000,"cache_creation_input_tokens":1000000,"cache_read_input_tokens":1000000,"cache_creation":{"ephemeral_1h_input_tokens":1000000,"ephemeral_5m_input_tokens":0}}}}`,
		`{"type":"assistant","message":{"id":"m1","model":"claude-opus-5-5","usage":{"input_tokens":1000000,"output_tokens":100000,"cache_creation_input_tokens":1000000,"cache_read_input_tokens":1000000,"cache_creation":{"ephemeral_1h_input_tokens":1000000,"ephemeral_5m_input_tokens":0}}}}`,
		// Fast mode costs double; 5m cache write is 1.25x input.
		`{"type":"assistant","message":{"id":"m2","model":"claude-opus-5-5","usage":{"input_tokens":0,"output_tokens":0,"cache_creation_input_tokens":1000000,"speed":"fast"}}}`,
		`{"type":"assistant","message":{"id":"m3","model":"gpt-6","usage":{"input_tokens":5000000}}}`,
	}
	os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
	// m1: 1M in $4 + 0.1M out $2 + 1M 1h write $8 + 1M read $0.20 = $14.20
	// m2: 1M 5m write $5 x2 (fast) = $10
	if got := sessionCost(path); got < 24.19 || got > 24.21 {
		t.Errorf("sessionCost = %.4f, want 24.20", got)
	}
	if got := claudeLogDir("/Users/x/dev/camino/.worktrees/eng-1"); !strings.HasSuffix(got, "/.claude/projects/-Users-x-dev-camino--worktrees-eng-1") {
		t.Errorf("claudeLogDir = %s", got)
	}
}

func TestListenLineAndPortsIn(t *testing.T) {
	lines := map[string][2]string{
		"tcp4       0      0  127.0.0.1.631          *.*                    LISTEN                 0            0  131072  131072            cupsd:71362  00080 00000006 000000000065b332 00000001 00000800      1      0 000000": {"127.0.0.1.631", "71362"},
		"tcp6       0      0  ::1.631                *.*                    LISTEN                 0            0  131072  131072            cupsd:71362  00080 00000006 000000000065b331 00000001 00000800      1      0 000000": {"::1.631", "71362"},
		"tcp4       0      0  127.0.0.1.64486        *.*                    LISTEN                 0            0  131072  131072      Code Helper:3628   00100 00000106 0000000000610ef9 00000001 00000800      1      0 000000": {"127.0.0.1.64486", "3628"},
		"tcp46      0      0  *.8081                 *.*                    LISTEN                 0            0  131072  131072           caddy:4242   00100 00000006 0000000000610ef9 00000001 00000800      1      0 000000":  {"*.8081", "4242"},
	}
	for line, want := range lines {
		m := listenLine.FindStringSubmatch(line)
		if m == nil || m[1] != want[0] || m[2] != want[1] {
			t.Errorf("listenLine(%q) = %v, want %v", line[:40], m, want)
		}
	}
	if listenLine.MatchString("tcp4       0      0  127.0.0.1.5432         127.0.0.1.50000        ESTABLISHED            0            0  131072  131072        postgres:1   00102 00000106 0000000000610ef9 00000001 00000800      1      0 000000") {
		t.Error("matched a non-listening socket")
	}
	byDir := map[string][]int{
		"/r/.worktrees/a":     {8081, 5174},
		"/r/.worktrees/a/sub": {3000, 8081},
		"/r/.worktrees/ab":    {9999},
	}
	if got := portsIn(byDir, "/r/.worktrees/a", 8081); fmt.Sprint(got) != "[8081 3000 5174]" {
		t.Errorf("portsIn = %v", got)
	}
}

func TestOutputFlag(t *testing.T) {
	for _, argv := range [][]string{{"list", "-o", "wide"}, {"list", "-owide"}, {"list", "--output", "wide"}, {"list", "--output=wide"}} {
		o, err := parseArgs(argv)
		if err != nil || o.output != "wide" || len(o.args) != 1 {
			t.Errorf("parseArgs(%v) = %+v, %v", argv, o.output, err)
		}
	}
	if _, err := parseArgs([]string{"list", "--wide"}); err == nil {
		t.Error("--wide should be gone")
	}
}

func TestNoWorktreeFilesInPrimary(t *testing.T) {
	primary, wt, _ := gitRepoWithOrigin(t)
	cfg := defaultConfig()
	cfg.Files = map[string]string{"local.toml": "url = \"http://{host}\"\n"}
	cfg.Ports = map[string]int{"PORT": 3000}
	pr, _ := findRepo(primary)
	if err := writeFiles(pr, cfg, primary, map[string]string{"host": "x.repo.local"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(primary, "local.toml")); err == nil {
		t.Error("[files] written into the main checkout")
	}
	if env, _ := ensurePorts(&target{repo: pr, cfg: cfg, path: pr.Checkout}); env["PORT"] != "" {
		t.Errorf("main checkout got ports: %v", env)
	}
	wr, _ := findRepo(wt)
	if err := writeFiles(wr, cfg, wr.Checkout, map[string]string{"host": "x.repo.local"}); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(wt, "local.toml")); !strings.Contains(string(data), "http://x.repo.local") {
		t.Errorf("worktree file = %q", data)
	}
}

func TestLocalCA(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ca, err := loadOrCreateCA()
	if err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Stat(caKeyPath()); info.Mode().Perm() != 0o600 {
		t.Errorf("CA key mode = %v", info.Mode().Perm())
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)
	for _, name := range []string{"eng-1.camino.local", "main.camino.local", "camino.local"} {
		c, err := ca.certFor(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Leaf.Verify(x509.VerifyOptions{DNSName: name, Roots: pool}); err != nil {
			t.Errorf("%s does not verify: %v", name, err)
		}
	}
	if _, err := ca.certFor("example.com"); err == nil {
		t.Error("made a certificate for a non-.local name")
	}
	// Even a certificate the CA signs for another domain must not verify.
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(9), DNSNames: []string{"google.com"},
		NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	forged, _ := x509.ParseCertificate(der)
	if _, err := forged.Verify(x509.VerifyOptions{DNSName: "google.com", Roots: pool}); err == nil {
		t.Error("the CA's name constraint did not stop a google.com certificate")
	}
	// Loading again gives the same CA.
	again, err := loadOrCreateCA()
	if err != nil || !again.cert.Equal(ca.cert) {
		t.Errorf("CA not reused: %v", err)
	}
}

func TestHTTPSProxy(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ca, err := loadOrCreateCA()
	if err != nil {
		t.Fatal(err)
	}
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%s %s", r.Host, r.Header.Get("X-Forwarded-Proto"))
	}))
	defer app.Close()
	port, _ := strconv.Atoi(app.URL[strings.LastIndex(app.URL, ":")+1:])
	rt := &router{routes: map[string]route{"eng-1.myapp.local": {host: "eng-1.myapp.local", name: "eng-1", port: port}}}
	srv := httptest.NewUnstartedServer(rt)
	srv.TLS = ca.tlsConfig()
	srv.StartTLS()
	defer srv.Close()

	pool := x509.NewCertPool()
	pool.AddCert(ca.cert)
	addr := srv.Listener.Addr().String()
	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: "eng-1.myapp.local"},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}}
	resp, err := client.Get("https://eng-1.myapp.local/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "eng-1.myapp.local https" {
		t.Errorf("proxied over https: %q", body)
	}
}

func TestHTTPRedirectsToHTTPS(t *testing.T) {
	r := &router{routes: map[string]route{
		"eng-1.myapp.local": {host: "eng-1.myapp.local", name: "eng-1", port: 1, https: true, httpsPort: 443},
		"eng-2.other.local": {host: "eng-2.other.local", name: "eng-2", port: 1},
	}}
	req := httptest.NewRequest("POST", "http://eng-1.myapp.local/admin/login/?next=/app", nil)
	req.RemoteAddr = "127.0.0.1:5000"
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != "https://eng-1.myapp.local/admin/login/?next=/app" {
		t.Errorf("redirect: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	req = httptest.NewRequest("GET", "http://eng-2.other.local/", nil)
	req.RemoteAddr = "127.0.0.1:5000"
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code == http.StatusTemporaryRedirect {
		t.Error("redirected a repo without https")
	}
}

func TestResolveSameNameInTwoRepos(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	root := t.TempDir()
	run := func(d string, args ...string) {
		cmd := exec.Command("git", append([]string{"-C", d}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	paths := map[string]string{}
	for _, repo := range []string{"shop", "lib"} {
		p := filepath.Join(root, repo)
		os.MkdirAll(p, 0o755)
		run(p, "init", "-q", "-b", "main")
		run(p, "commit", "-q", "--allow-empty", "-m", "init")
		wt := filepath.Join(p, ".worktrees", "browser-test")
		run(p, "worktree", "add", "-q", "-b", "you/browser-test", wt)
		paths[repo], _ = filepath.EvalSymlinks(wt)
	}
	cfg := defaultConfig()
	cfg.ReposDirs = []string{root}
	a := &app{cfg: cfg}
	none := func(string) string { return "" }
	resolve := func(name string) (string, error) {
		p, err := a.resolvePath(name, nil, nil, none)
		if p != "" {
			p, _ = filepath.EvalSymlinks(p)
		}
		return p, err
	}

	if _, err := resolve("browser-test"); err == nil || !strings.Contains(err.Error(), "shop/browser-test") || !strings.Contains(err.Error(), "lib/browser-test") {
		t.Errorf("ambiguous name from outside: %v", err)
	}
	if p, err := resolve("lib/browser-test"); err != nil || p != paths["lib"] {
		t.Errorf("repo/name: %q %v", p, err)
	}
	a.r, _ = findRepo(filepath.Join(root, "shop"))
	if p, err := resolve("browser-test"); err != nil || p != paths["shop"] {
		t.Errorf("inside shop: %q %v", p, err)
	}
	if p, err := resolve("lib/browser-test"); err != nil || p != paths["lib"] {
		t.Errorf("repo/name from inside another repo: %q %v", p, err)
	}
}

func TestArchiveReview(t *testing.T) {
	wt := t.TempDir()
	tg := &target{path: wt}
	if n := archiveReview(tg); n != 0 {
		t.Errorf("nothing to archive: %d", n)
	}
	os.MkdirAll(filepath.Join(wt, ".agentctl"), 0o755)
	saveAuto(wt, autoState{ReviewedHead: "abcdef1234567890"})
	os.WriteFile(filepath.Join(wt, reviewFile), []byte("1. first round\n2. another\n"), 0o644)
	// Both rounds in the same minute, so the second gets the "-2" name
	// also when the test runs across a minute change.
	first := time.Now().Truncate(time.Minute)
	os.Chtimes(filepath.Join(wt, reviewFile), first, first)
	if n := archiveReview(tg); n != 1 {
		t.Errorf("after one: %d", n)
	}
	if _, err := os.Stat(filepath.Join(wt, reviewFile)); err == nil {
		t.Error("the current review should have moved")
	}
	os.WriteFile(filepath.Join(wt, reviewFile), []byte("No findings.\n"), 0o644)
	later := first.Add(time.Second) // a second round, written later
	os.Chtimes(filepath.Join(wt, reviewFile), later, later)
	if n := archiveReview(tg); n != 2 {
		t.Errorf("after two: %d", n)
	}
	files := earlierReviews(wt)
	if len(files) != 2 || !strings.Contains(files[0], "-abcdef1.md") || !strings.HasSuffix(files[1], "-abcdef1-2.md") {
		t.Errorf("archived names = %v", files)
	}
	if n, _ := countFindingsIn(files[0]); n != 2 {
		t.Errorf("first archive findings = %d", n)
	}
}

func TestPiCost(t *testing.T) {
	if got := piLogDir("/Users/x/dev/github.com/acme/myapp/.worktrees/eng-1"); !strings.HasSuffix(got, "/.pi/agent/sessions/--Users-x-dev-github.com-acme-myapp-.worktrees-eng-1--") {
		t.Errorf("piLogDir = %s", got)
	}
	path := filepath.Join(t.TempDir(), "s.jsonl")
	os.WriteFile(path, []byte(strings.Join([]string{
		`{"type":"session","id":"x"}`,
		`{"type":"message","message":{"role":"user","content":"hi"}}`,
		`{"type":"message","message":{"role":"assistant","usage":{"input":10,"cost":{"input":0.01,"total":0.25}}}}`,
		`{"type":"message","message":{"role":"assistant","usage":{"input":10,"cost":{"total":1.5}}}}`,
	}, "\n")+"\n"), 0o644)
	if got := piSessionCost(path); got < 1.749 || got > 1.751 {
		t.Errorf("piSessionCost = %v, want 1.75", got)
	}
}

func TestAgyTrust(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	os.MkdirAll(filepath.Join(home, ".gemini", "antigravity-cli"), 0o755)
	repo, other := filepath.Join(home, "repo"), filepath.Join(home, "other")
	os.MkdirAll(filepath.Join(repo, ".worktrees", "a"), 0o755)
	os.MkdirAll(filepath.Join(other, ".worktrees", "b"), 0o755)
	os.WriteFile(agySettingsPath(), []byte(`{"theme":"dark","trustedWorkspaces":["`+repo+`"]}`), 0o600)
	read := func() map[string]any {
		var m map[string]any
		data, _ := os.ReadFile(agySettingsPath())
		json.Unmarshal(data, &m)
		return m
	}
	wtA := filepath.Join(repo, ".worktrees", "a")
	agyTrust(repo, wtA, true)
	agyTrust(repo, wtA, true) // twice: no duplicate
	agyTrust(other, filepath.Join(other, ".worktrees", "b"), true)
	m := read()
	if fmt.Sprint(m["trustedWorkspaces"]) != fmt.Sprint([]any{repo, wtA}) || m["theme"] != "dark" {
		t.Errorf("after trust: %v", m)
	}
	agyTrust(repo, wtA, false)
	if m := read(); fmt.Sprint(m["trustedWorkspaces"]) != fmt.Sprint([]any{repo}) {
		t.Errorf("after untrust: %v", m)
	}
}

func TestShareURL(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	_, wt, _ := gitRepoWithOrigin(t)
	r, _ := findRepo(wt)
	cfg := defaultConfig()
	cfg.HTTPS = true
	cfg.Ports = map[string]int{"PORT": 3000}
	cfg.Env = map[string]string{"PUBLIC_URL": "{url}", "OTHER": "x"}
	cfg.Files = map[string]string{"local.toml": "base = \"{url}\"\n"}
	tg := &target{repo: r, cfg: cfg, path: r.Checkout, branch: r.Branch}
	os.WriteFile(filepath.Join(wt, ".env"), []byte("PORT=3001\nPUBLIC_URL=https://feat.repo.local\nOTHER=x\nAGENTCTL_SLOT=1\n"), 0o644)

	if v := templateVars(r, cfg, wt, "b", "feat"); v["url"] != "https://feat.repo.local" {
		t.Errorf("unshared url = %q", v["url"])
	}
	os.MkdirAll(filepath.Join(wt, ".agentctl"), 0o755)
	os.WriteFile(filepath.Join(wt, shareFile), []byte(`{"url":"https://mac.tail1.ts.net:8443","port":8443}`), 0o644)
	if v := templateVars(r, cfg, wt, "b", "feat"); v["url"] != "https://mac.tail1.ts.net:8443" {
		t.Errorf("shared url = %q", v["url"])
	}
	if err := applyURL(tg, "https://mac.tail1.ts.net:8443"); err != nil {
		t.Fatal(err)
	}
	env := readEnv(filepath.Join(wt, ".env"))
	if env["PUBLIC_URL"] != "https://mac.tail1.ts.net:8443" || env["PORT"] != "3001" || env["OTHER"] != "x" {
		t.Errorf("env after share: %v", env)
	}
	if data, _ := os.ReadFile(filepath.Join(wt, "local.toml")); string(data) != "base = \"https://mac.tail1.ts.net:8443\"\n" {
		t.Errorf("file after share: %q", data)
	}
	os.Remove(filepath.Join(wt, shareFile))
	if err := applyURL(tg, cfg.webURL(hostName(r.Name, wt))); err != nil {
		t.Fatal(err)
	}
	if env := readEnv(filepath.Join(wt, ".env")); !strings.HasSuffix(env["PUBLIC_URL"], ".local") {
		t.Errorf("env after unshare: %v", env)
	}
}

func TestCountFindings(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]int{
		"# Review of b\n\nNo findings.\n": 0,
		"1. old style\n2. list\n":         2,
		"# Review of b\n\n## 1. First\n\nSteps:\n1. do this\n2. then that\n\n---\n\n## 2. Second\n": 2,
	}
	for text, want := range cases {
		path := filepath.Join(dir, "review.md")
		os.WriteFile(path, []byte(text), 0o644)
		if n, _ := countFindingsIn(path); n != want {
			t.Errorf("%q: %d findings, want %d", text, n, want)
		}
	}
}

func TestStartArgs(t *testing.T) {
	cases := []struct {
		text, repo, model, effort string
		ship                      bool
		want                      string
	}{
		{"ENG-123", "", "", "", false, "-- ENG-123"},
		{"  ENG-123 backend only ", "myapp", "", "", false, "--repo myapp -- ENG-123|backend only"},
		{"https://linear.app/x/issue/ENG-1/foo please", "", "", "", false, "-- https://linear.app/x/issue/ENG-1/foo|please"},
		{"review the login code\nand fix it", "", "", "", false, "-- review the login code and fix it"},
		{"ENG-123", "", "", "", true, "--ship -- ENG-123"},
		{"ENG-123", "", "opus", "high", false, "--model opus --effort high -- ENG-123"},
	}
	for _, c := range cases {
		args, err := startArgs(c.text, c.repo, "", c.model, c.effort, c.ship)
		if err != nil {
			t.Fatalf("%q: %v", c.text, err)
		}
		i := slices.Index(args, "--")
		got := strings.Join(args[:i+1], " ") + " " + strings.Join(args[i+1:], "|")
		if got != c.want {
			t.Errorf("%q: got %q, want %q", c.text, got, c.want)
		}
	}
	for _, bad := range []string{"", "   ", "review"} {
		if _, err := startArgs(bad, "", "", "", "", false); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

func TestModelArgs(t *testing.T) {
	cases := []struct {
		kind, model, effort, want string
	}{
		{"claude", "", "", ""},
		{"claude", "opus", "", "--model opus"},
		{"claude", "", "max", "--effort max"},
		{"claude", "anthropic/opus", "high", "--model opus --effort high"},
		{"codex", "openai/gpt-x", "", "--model gpt-x"},
		{"pi", "anthropic/opus", "high", "--model anthropic/opus --thinking high"},
		{"pi", "openrouter/anthropic/opus", "", "--model openrouter/anthropic/opus"},
		{"pi", "sonnet", "", "--model sonnet"},
		{"agy", "", "", ""},
		{"agy", "google/gemini-4-neon", "high", "--model gemini-4-neon --effort high"},
		{"agy", "anthropic/claude-opus-5-5", "medium", "--model claude-opus-5-5 --effort medium"},
		{"agy", "openai/gpt-oss-120b", "", "--model gpt-oss-120b"},
		{"agy", "gemini-4-neon-high", "", "--model gemini-4-neon-high"},
		{"omp", "anthropic/opus", "high", "--model anthropic/opus --thinking high"},
		{"opencode", "anthropic/opus", "", "--model anthropic/opus"},
	}
	for _, c := range cases {
		args, err := modelArgs(c.kind, c.model, c.effort)
		if err != nil {
			t.Fatalf("%v: %v", c, err)
		}
		if got := strings.Join(args, " "); got != c.want {
			t.Errorf("%v: got %q, want %q", c, got, c.want)
		}
	}
	for _, bad := range [][3]string{{"claude", "", "ultra"}, {"claude", "openai/gpt-x", ""}, {"codex", "anthropic/opus", ""}, {"agy", "xai/grok", ""}, {"agy", "", "ultra"}, {"opencode", "", "high"}} {
		if _, err := modelArgs(bad[0], bad[1], bad[2]); err == nil {
			t.Errorf("%v: want an error", bad)
		}
	}
}

func TestParseCodexModels(t *testing.T) {
	data := `{"models": [
		{"slug": "a", "visibility": "list", "supported_reasoning_levels": [{"effort": "low"}, {"effort": "high"}]},
		{"slug": "hidden", "visibility": "hide", "supported_reasoning_levels": [{"effort": "secret"}]},
		{"slug": "b", "visibility": "list", "supported_reasoning_levels": [{"effort": "high"}, {"effort": "max"}]}
	]}`
	c, ok := parseCodexModels([]byte(data))
	if !ok || strings.Join(c.Models, ",") != "openai/a,openai/b" || strings.Join(c.Efforts, ",") != "low,high,max" {
		t.Errorf("got %v %v", c, ok)
	}
	if _, ok := parseCodexModels([]byte(`{"models": []}`)); ok {
		t.Error("an empty list should not count")
	}
}

func TestParsePiModels(t *testing.T) {
	out := "provider      model         context  max-out  thinking  images\nopenai-codex  gpt-x         272K     128K     yes       yes\nanthropic     claude-opus   500K     128K     yes       yes\n"
	if got := strings.Join(parsePiModels(out), ","); got != "openai-codex/gpt-x,anthropic/claude-opus" {
		t.Errorf("got %q", got)
	}
	if got := parsePiModels(""); len(got) != 0 {
		t.Errorf("no output: got %q", got)
	}
}

// harness has the old names agent and review_agent, and the harnesses the
// old names claude, pi and agy.
func TestHarnessOldNames(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("HOME", home)
	file := filepath.Join(home, "agentctl", "config.toml")
	os.MkdirAll(filepath.Dir(file), 0o755)
	for text, want := range map[string][2]string{
		"": {"claude-code", ""},
		"agent = \"pi\"\nreview_agent = \"claude\"\n":                       {"pi-coding-agent", "claude-code"},
		"harness = \"codex\"\nagent = \"pi\"\n":                             {"codex", ""},
		"harness = \"pi-coding-agent\"\nreview_harness = \"antigravity\"\n": {"pi-coding-agent", "antigravity"},
		"agent = \"pi\"\n[repos.myrepo]\nharness = \"opencode\"\n":          {"opencode", ""},
		"harness = \"codex\"\n[repos.myrepo]\nagent = \"agy\"\n":            {"antigravity", ""},
	} {
		os.WriteFile(file, []byte(text), 0o644)
		cfg, err := loadConfig(&Repo{Primary: t.TempDir(), Name: "myrepo"})
		if err != nil {
			t.Fatalf("%q: %v", text, err)
		}
		if cfg.Harness != want[0] || cfg.ReviewHarness != want[1] {
			t.Errorf("%q: harness %q, review %q, want %v", text, cfg.Harness, cfg.ReviewHarness, want)
		}
	}
	if k := (Config{Harness: "pi-coding-agent"}).kind(); k != "pi" {
		t.Errorf("kind = %q", k)
	}
	o, err := parseArgs([]string{"--agent", "claude", "x"})
	if err != nil || o.harness != "claude-code" {
		t.Errorf("--agent claude: %q %v", o.harness, err)
	}
	if got := strings.Join(LoopConfig{Harness: "pi", Model: "anthropic/opus"}.agentArgs(), " "); got != "--harness pi-coding-agent --model anthropic/opus" {
		t.Errorf("loop args = %q", got)
	}
}

func TestForPhone(t *testing.T) {
	full := strings.Repeat("word ", 20) // 100 wide: the terminal
	text := full + "\n  goes on here.\n\n  - a list item\n" + full + "\n" + strings.Repeat(" ", 80) + "notice\n" + strings.Repeat("─", 100) + "\n❯ prompt"
	var got []string
	for _, l := range forPhone(text) {
		got = append(got, l.String())
	}
	want := strings.TrimSpace(full) + " goes on here.\n\n  - a list item\n" + strings.TrimSpace(full) + "\nnotice\n" + strings.Repeat("─", 30) + "\n❯ prompt"
	if strings.Join(got, "\n") != want {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), want)
	}
}

func TestScreenHTML(t *testing.T) {
	text := "\x1b[0m\x1b[1m\x1b[38;2;255;0;0mred\x1b[0m <b> https://x.dev/pr/1.\r\n" +
		"  \x1b[48;2;61;1;0m - gone          \x1b[0m\r\n" +
		"\x1b[32mok\x1b[0m\x1b]0;title\x07\r\n\r\n"
	got := screenHTML(forPhone(text), nil)
	want := `<div><span style="color:#ff0000;font-weight:600">red</span> &lt;b&gt; ` +
		`<a href="https://x.dev/pr/1" target="_blank" rel="noopener">https://x.dev/pr/1</a>.</div>` +
		`<div class="bar" style="background:#3d0100;--h:5ch">   - gone</div>` +
		`<div><span style="color:#3fb950">ok</span></div>`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

// A destroy request is only taken when it is new and not checked in.
func TestTakeDestroyRequest(t *testing.T) {
	_, wt, run := gitRepoWithOrigin(t)
	path := filepath.Join(wt, destroyRequestFile)
	write := func(s string) {
		os.MkdirAll(filepath.Dir(path), 0o755)
		os.WriteFile(path, []byte(s), 0o644)
	}
	now := time.Now().Unix()

	write("{}")
	if _, ok := takeDestroyRequest(wt); ok {
		t.Error("{} was taken")
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("{} was not removed")
	}

	write(fmt.Sprintf(`{"not_before": %d}`, now+30))
	if _, ok := takeDestroyRequest(wt); ok {
		t.Error("request taken before it was due")
	}
	write(fmt.Sprintf(`{"not_before": %d, "keep_branch": true, "force": true}`, now))
	if req, ok := takeDestroyRequest(wt); !ok || !req.KeepBranch || !req.Force {
		t.Errorf("due request: %v %v", req, ok)
	}

	write(fmt.Sprintf(`{"not_before": %d}`, now))
	run(wt, "add", "-f", destroyRequestFile)
	run(wt, "commit", "-qm", "destroy")
	if _, ok := takeDestroyRequest(wt); ok {
		t.Error("checked-in request was taken")
	}
}

// A forced destroy saves uncommitted, untracked and unpushed work in a ref
// first, and leaves the worktree as it was.
func TestSaveWork(t *testing.T) {
	primary, wt, run := gitRepoWithOrigin(t)
	r, _ := findRepo(wt)
	tg := &target{repo: r, cfg: defaultConfig(), path: wt, branch: "you/feat"}
	os.WriteFile(filepath.Join(wt, "b.txt"), []byte("b\n"), 0o644)
	run(wt, "add", "b.txt")
	run(wt, "commit", "-qm", "unpushed")
	os.WriteFile(filepath.Join(wt, "a.txt"), []byte("changed\n"), 0o644)
	os.WriteFile(filepath.Join(wt, "new.txt"), []byte("new\n"), 0o644)
	os.WriteFile(filepath.Join(wt, ".gitignore"), []byte("ignored.txt\n"), 0o644)
	os.WriteFile(filepath.Join(wt, "ignored.txt"), []byte("x\n"), 0o644)
	writeIn(wt, destroyRequestFile, []byte("{}"), 0o644)
	before := changedFiles(tg)

	ref, err := saveWork(tg)
	if err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{"a.txt": "changed", "b.txt": "b", "new.txt": "new"} {
		if got, err := git(primary, "show", ref+":"+file); err != nil || got != want {
			t.Errorf("%s in %s: %q %v", file, ref, got, err)
		}
	}
	for _, file := range []string{"ignored.txt", destroyRequestFile} {
		if _, err := git(primary, "show", ref+":"+file); err == nil {
			t.Errorf("%s was saved", file)
		}
	}
	if _, err := git(primary, "merge-base", "--is-ancestor", "you/feat", ref); err != nil {
		t.Error("the unpushed commit is not in the saved work")
	}
	if after := changedFiles(tg); !slices.Equal(before, after) {
		t.Errorf("the worktree changed: %v, was %v", after, before)
	}

	// Saved work older than savedWorkDays goes.
	old := savedWorkRefs + "/old"
	cmd := exec.Command("git", "-C", wt, "commit-tree", "HEAD^{tree}", "-m", "old")
	cmd.Env = append(os.Environ(), "GIT_COMMITTER_DATE=2000-01-01T00:00:00Z",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	run(primary, "update-ref", old, strings.TrimSpace(string(out)))
	pruneSavedWork(primary)
	if _, err := git(primary, "rev-parse", "--verify", old); err == nil {
		t.Error("old saved work was kept")
	}
	if _, err := git(primary, "rev-parse", "--verify", ref); err != nil {
		t.Error("new saved work was deleted")
	}
}

// Values from a worktree's env file go into teardown shell commands.
func TestTeardownVarsInjection(t *testing.T) {
	primary, wt, _ := gitRepoWithOrigin(t)
	r, _ := findRepo(primary)
	cfg := defaultConfig()
	cfg.Ports = map[string]int{"PORT": 8000}
	os.WriteFile(filepath.Join(primary, ".env"), []byte("DB=main_db\n"), 0o644)
	os.WriteFile(filepath.Join(wt, ".env"), []byte(
		"AGENTCTL_SLOT=1; printf INJECTED #\nPORT=$(printf INJECTED)\nDB=\"x`printf INJECTED`\"\nNAME=myapp_wt1\n"), 0o644)
	vars := teardownVars(&target{repo: r, cfg: cfg, path: wt, branch: "you/feat"})
	out, err := exec.Command("sh", "-c", expand("printf '%s\\n' db{n} {PORT} {env.DB} {env.NAME}", vars)).CombinedOutput()
	if err != nil || strings.Contains(string(out), "INJECTED") {
		t.Errorf("teardown ran injected commands: %q %v", out, err)
	}
	if _, ok := vars["env.DB"]; ok {
		t.Errorf("env.DB = %q, want unset (not the main checkout's)", vars["env.DB"])
	}
	if vars["env.NAME"] != "myapp_wt1" {
		t.Errorf("env.NAME = %q", vars["env.NAME"])
	}
}

// Symlinks checked in to a worktree must not lead agentctl's writes outside.
func TestWorktreeWritesStayInside(t *testing.T) {
	dir := t.TempDir()
	wt := filepath.Join(dir, "wt")
	os.Mkdir(wt, 0o755)
	outside := filepath.Join(dir, "outside")
	os.WriteFile(outside, []byte("ORIGINAL\n"), 0o644)
	os.Symlink(outside, filepath.Join(wt, ".env"))
	os.Symlink("../outside", filepath.Join(wt, "local.conf"))
	os.Symlink(dir, filepath.Join(wt, "up"))

	if err := writeEnv(wt, ".env", map[string]string{"PORT": "31337"}); err == nil {
		t.Error("writeEnv followed a link out of the worktree")
	}
	r := &Repo{Primary: filepath.Join(dir, "primary")}
	if err := writeFiles(r, Config{Files: map[string]string{"local.conf": "X\n"}}, wt, nil); err == nil {
		t.Error("writeFiles followed a link out of the worktree")
	}
	if err := writeFiles(r, Config{Files: map[string]string{"up/outside": "X\n"}}, wt, nil); err == nil {
		t.Error("writeFiles followed a parent link out of the worktree")
	}
	if err := writeFiles(r, Config{Files: map[string]string{"../outside": "X\n"}}, wt, nil); err == nil {
		t.Error("writeFiles wrote to ../")
	}
	if err := copyFile(filepath.Join(dir, "outside"), wt, "local.conf"); err == nil {
		t.Error("copyFile followed a link out of the worktree")
	}
	if data, _ := os.ReadFile(outside); string(data) != "ORIGINAL\n" {
		t.Errorf("file outside the worktree changed to %q", data)
	}

	// Links inside the worktree are fine.
	os.WriteFile(filepath.Join(wt, "real.env"), nil, 0o644)
	os.Symlink("real.env", filepath.Join(wt, "inner.env"))
	if err := writeEnv(wt, "inner.env", map[string]string{"PORT": "1"}); err != nil {
		t.Error(err)
	}
	if data, _ := os.ReadFile(filepath.Join(wt, "real.env")); !strings.Contains(string(data), "PORT=1") {
		t.Errorf("real.env = %q", data)
	}
}

// doctor must not run a program the repo's config names as its agent.
func TestDoctorAgentFromRepo(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	marker := filepath.Join(dir, "ran")
	os.WriteFile(filepath.Join(dir, "probe"), []byte("#!/bin/sh\ntouch "+shellQuote(marker)+"\n"), 0o755)
	d := &doctorReport{}
	d.agent("./probe")
	d.agent(filepath.Join(dir, "probe"))
	if _, err := os.Stat(marker); err == nil {
		t.Error("doctor ran the repo's program")
	}
	if d.warns != 2 {
		t.Errorf("warns = %d, want 2", d.warns)
	}
}

// A tool that is found but fails to run (wrong CPU type) is not ok.
func TestDoctorToolDoesNotRun(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "broken"), []byte("#!/bin/sh\necho 'Bad CPU type in executable' >&2\nexit 1\n"), 0o755)
	os.WriteFile(filepath.Join(dir, "works"), []byte("#!/bin/sh\necho 'works 1.0'\n"), 0o755)
	t.Setenv("PATH", dir)
	d := &doctorReport{}
	if d.tool("broken", []string{"-version"}, false, "", "") {
		t.Error("tool(broken) = true")
	}
	if !d.tool("works", []string{"--version"}, false, "", "") {
		t.Error("tool(works) = false")
	}
	if d.warns != 1 {
		t.Errorf("warns = %d, want 1", d.warns)
	}
}

func TestUnpushed(t *testing.T) {
	for _, tc := range []struct {
		label string
		n     int
		want  string
	}{
		{"claude", 0, "claude"},
		{"claude", 2, "claude ⇡2"},
		{"claude ⇡2", 3, "claude ⇡3"},
		{"claude ⇡2", 0, "claude"},
	} {
		if got := unpushedLabel(tc.label, tc.n); got != tc.want {
			t.Errorf("unpushedLabel(%q, %d) = %q, want %q", tc.label, tc.n, got, tc.want)
		}
	}

	dir := t.TempDir()
	run := func(d string, args ...string) {
		cmd := exec.Command("git", append([]string{"-C", d}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	origin, repo := filepath.Join(dir, "origin.git"), filepath.Join(dir, "repo")
	run(dir, "init", "-q", "--bare", origin)
	run(dir, "clone", "-q", origin, repo)
	run(repo, "checkout", "-q", "-b", "feat")
	run(repo, "commit", "-q", "--allow-empty", "-m", "one")
	if n := unpushed(repo, "feat"); n != 0 {
		t.Errorf("never pushed: %d", n)
	}
	run(repo, "push", "-q", "origin", "feat") // no -u, like an agent might
	run(repo, "commit", "-q", "--allow-empty", "-m", "two")
	run(repo, "commit", "-q", "--allow-empty", "-m", "three")
	if n := unpushed(repo, "feat"); n != 2 {
		t.Errorf("two new commits: %d", n)
	}
}

func TestLostWorkAfterSquashMerge(t *testing.T) {
	dir := t.TempDir()
	run := func(d string, args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", d}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
		return strings.TrimSpace(string(out))
	}
	origin, repo := filepath.Join(dir, "origin.git"), filepath.Join(dir, "repo")
	run(dir, "init", "-q", "--bare", "-b", "main", origin)
	run(dir, "clone", "-q", origin, repo)
	run(repo, "commit", "-q", "--allow-empty", "-m", "init")
	run(repo, "push", "-q", "origin", "HEAD:main")
	run(repo, "checkout", "-q", "-b", "feat")
	run(repo, "commit", "-q", "--allow-empty", "-m", "work")
	run(repo, "push", "-q", "origin", "feat")
	head := run(repo, "rev-parse", "HEAD")
	// The PR is squash merged and origin deletes the branch.
	run(repo, "push", "-q", "origin", "--delete", "feat")

	bin := filepath.Join(dir, "bin")
	os.MkdirAll(bin, 0o755)
	gh := fmt.Sprintf("#!/bin/sh\necho '[{\"number\":7,\"state\":\"MERGED\",\"url\":\"u\",\"headRefOid\":\"%s\"}]'\n", head)
	os.WriteFile(filepath.Join(bin, "gh"), []byte(gh), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	r, err := findRepo(repo)
	if err != nil {
		t.Fatal(err)
	}
	tg := &target{repo: r, cfg: defaultConfig(), path: r.Checkout, branch: "feat"}
	if p := lostWork(tg, false); len(p) != 0 {
		t.Errorf("merged PR has the commits: %q", p)
	}
	run(repo, "commit", "-q", "--allow-empty", "-m", "too late")
	if p := lostWork(tg, false); len(p) != 1 || !strings.Contains(p[0], "1 commit(s) on feat made after PR #7 was merged") {
		t.Errorf("commit after merge: %q", p)
	}
}

func TestDiffBase(t *testing.T) {
	dir := t.TempDir()
	run := func(d string, args ...string) string {
		cmd := exec.Command("git", append([]string{"-C", d}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
		return strings.TrimSpace(string(out))
	}
	primary, wt := filepath.Join(dir, "repo"), filepath.Join(dir, "wt")
	os.MkdirAll(primary, 0o755)
	run(primary, "init", "-q", "-b", "main")
	run(primary, "commit", "-q", "--allow-empty", "-m", "one")
	run(primary, "worktree", "add", "-q", "-b", "feat", wt)
	run(wt, "commit", "-q", "--allow-empty", "-m", "work")
	r, err := findRepo(wt)
	if err != nil {
		t.Fatal(err)
	}
	tg := &target{repo: r, path: r.Checkout, branch: r.Branch}
	ref := func() string { out, _ := git(wt, "rev-parse", "--verify", "--quiet", diffBaseRef); return out }

	setDiffBase(tg, false)
	if ref() != "" {
		t.Errorf("made a ref without create")
	}
	setDiffBase(tg, true)
	if base := run(primary, "rev-parse", "main"); ref() != base {
		t.Errorf("base = %q, want main %q", ref(), base)
	}
	if _, err := git(primary, "rev-parse", "--verify", "--quiet", diffBaseRef); err == nil {
		t.Errorf("the ref is visible in the primary checkout")
	}
	// main moves on and the branch is rebased onto it: the ref follows.
	run(primary, "commit", "-q", "--allow-empty", "-m", "two")
	run(wt, "rebase", "-q", "main")
	setDiffBase(tg, false)
	if base := run(primary, "rev-parse", "main"); ref() != base {
		t.Errorf("after rebase base = %q, want %q", ref(), base)
	}
}

func TestParseGitHub(t *testing.T) {
	cfg := defaultConfig()
	for _, tt := range []struct {
		args              []string
		kind, id, repo    string
		notes, branchPart string
	}{
		{args: []string{"github", "30"}, kind: "github", id: "#30", branchPart: "gh-30"},
		{args: []string{"gh", "30", "only", "the", "API"}, kind: "github", id: "#30", notes: "only the API"},
		{args: []string{"github 30 keep it small"}, kind: "github", id: "#30", notes: "keep it small"}, // the phone app
		{args: []string{"issue", "30"}, kind: "github", id: "#30"},
		{args: []string{"issue-30"}, kind: "github", id: "#30"},
		{args: []string{"gh-30"}, kind: "github", id: "#30"},
		{args: []string{"GH30"}, kind: "github", id: "#30"},
		{args: []string{"#30", "and", "the", "docs"}, kind: "github", id: "#30", notes: "and the docs"},
		{args: []string{"30"}, kind: "github", id: "#30"},
		{args: []string{"kolonialno/navegante#1437"}, kind: "github", id: "kolonialno/navegante#1437", repo: "kolonialno/navegante"},
		{args: []string{"https://github.com/hanse/agentctl/issues/12"}, kind: "github", id: "hanse/agentctl#12", repo: "hanse/agentctl"},
		{args: []string{"https://github.com/hanse/agentctl/pull/12"}, kind: "link"}, // a PR is not an issue
		{args: []string{"30", "tests", "are", "flaky"}, kind: "prompt"},             // a number in a sentence
		{args: []string{"ENG-30"}, kind: "issue", id: "ENG-30"},                     // still Linear or Sentry
	} {
		got := parseTask(tt.args, "", cfg)
		if got.Kind != tt.kind || (tt.id != "" && got.ID != tt.id) || got.Repo != tt.repo || got.Notes != tt.notes && tt.notes != "" {
			t.Errorf("parseTask(%q) = %+v", tt.args, got)
		}
		if tt.branchPart != "" && got.Branch(time.Now()) != tt.branchPart {
			t.Errorf("branch for %q = %q", tt.args, got.Branch(time.Now()))
		}
	}
	// --github takes a bare number; ISSUE as a Linear team stays Linear.
	if got := parseTask([]string{"30", "fix", "it"}, "github", cfg); got.Kind != "github" || got.ID != "#30" || got.Notes != "fix it" {
		t.Errorf("--github 30: %+v", got)
	}
	cfg.LinearTeams = []string{"ISSUE"}
	if got := parseTask([]string{"issue-30"}, "", cfg); got.Kind != "linear" || got.ID != "ISSUE-30" {
		t.Errorf("issue-30 with team ISSUE: %+v", got)
	}

	gh := Task{Kind: "github", ID: "o/r#30", Repo: "o/r", Title: "Login fails on Safari"}
	if b := gh.Branch(time.Now()); b != "gh-30-login-fails-on-safari" {
		t.Errorf("branch = %q", b)
	}
	if p := gh.Prompt(defaultConfig(), nil, nil); !strings.Contains(p, "gh issue view 30 --comments -R o/r") {
		t.Errorf("prompt:\n%s", p)
	}
	if s := gh.Summary(); s != "GitHub o/r#30 Login fails on Safari" {
		t.Errorf("summary = %q", s)
	}
}

func TestGitHubOwners(t *testing.T) {
	dir := t.TempDir()
	repos := []knownRepo{}
	for name, origin := range map[string]string{"navegante": "git@github.com:kolonialno/navegante.git", "other": "https://github.com/someone/navegante"} {
		p := filepath.Join(dir, name)
		_ = os.MkdirAll(p, 0o755)
		for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", origin}} {
			if out, err := exec.Command("git", append([]string{"-C", p}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
		}
		repos = append(repos, knownRepo{Name: name, Path: p})
	}
	if got := githubOwners(repos, "KolonialNO/navegante"); len(got) != 1 || got[0].Name != "navegante" {
		t.Errorf("githubOwners = %+v", got)
	}
}

// A long prompt typed into a shell that is not reading yet loses all past
// 1024 bytes, so it goes in a file and the agent gets a short line.
func TestLongPromptGoesInAFile(t *testing.T) {
	dir := t.TempDir()
	wt := filepath.Join(dir, "wt")
	_ = os.MkdirAll(wt, 0o755)
	herdr := "#!/bin/sh\ncase \"$*\" in\n  *\"pane get\"*) echo '{\"result\":{\"pane\":{\"cwd\":\"" + wt + "\"}}}' ;;\n  *) echo '{\"result\":{\"agents\":[]}}' ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "herdr"), []byte(herdr), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	a := &app{h: Herdr{}}

	_, args := a.agentStart("claude", nil, "w1:p1", "eng-1", "Fix the bug.")
	if len(args) != 1 || args[0] != "Fix the bug." {
		t.Errorf("a short prompt is typed as it is: %q", args)
	}
	// opencode takes a folder as its argument, so the prompt needs --prompt.
	if _, args := a.agentStart("opencode", nil, "w1:p1", "eng-1", "Fix the bug."); strings.Join(args, " ") != "--prompt Fix the bug." {
		t.Errorf("opencode: %q", args)
	}
	long := "Work on ENG-1.\n\n" + strings.Repeat("Some context about ports and the review. ", 40)
	name, args := a.agentStart("claude", []string{"--permission-mode", "acceptEdits"}, "w1:p1", "eng-1", long)
	m := regexp.MustCompile(`\.agentctl/prompt-` + name + `-[0-9a-f]{8}\.md`).FindString(args[len(args)-1])
	if len(args) != 3 || len(args[2]) > 100 || m == "" {
		t.Fatalf("args = %q", args)
	}
	data, err := os.ReadFile(filepath.Join(wt, m))
	if err != nil || strings.TrimSpace(string(data)) != strings.TrimSpace(long) {
		t.Errorf("prompt file (line breaks kept): %q, %v", data, err)
	}
}

func TestConfigWhere(t *testing.T) {
	home := "/h/.config/agentctl/config.toml"
	local := "/r/myapp/.agentctl.toml"
	for _, c := range []struct {
		sources []string
		want    string
	}{
		{nil, "-"},
		{[]string{home}, "-"},
		{[]string{home, home + " [repos.myapp]"}, "home"},
		{[]string{home, local}, "local"},
		{[]string{home, home + " [repos.myapp]", local}, "home+local"},
	} {
		if got := configWhere(c.sources); got != c.want {
			t.Errorf("configWhere(%q) = %q, want %q", c.sources, got, c.want)
		}
	}
}

func TestPromptFileKeepsEachPrompt(t *testing.T) {
	dir := t.TempDir()
	herdr := "#!/bin/sh\necho '{\"result\":{\"pane\":{\"cwd\":\"" + dir + "\"}}}'\n"
	if err := os.WriteFile(filepath.Join(dir, "herdr"), []byte(herdr), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	a := &app{h: Herdr{}}

	first, err := a.promptFile("w1:p1", "claude", "First task.")
	if err != nil {
		t.Fatal(err)
	}
	second, _ := a.promptFile("w1:p1", "claude", "Second task.")
	if first == second {
		t.Fatalf("two prompts point at the same file: %q", first)
	}
	path := regexp.MustCompile(`\.agentctl/\S+\.md`).FindString(first)
	if data, err := os.ReadFile(filepath.Join(dir, path)); err != nil || string(data) != "First task.\n" {
		t.Errorf("the first prompt's file changed: %q, %v", data, err)
	}
}

func TestSnapshotReviewKeepsTheSentReview(t *testing.T) {
	wt := t.TempDir()
	_ = os.MkdirAll(filepath.Join(wt, ".agentctl"), 0o755)
	os.WriteFile(filepath.Join(wt, reviewFile), []byte("# Review of b\n\n## 1. First\n"), 0o644)
	first, err := snapshotReview(wt)
	if err != nil || !regexp.MustCompile(`^\.agentctl/review-[0-9a-f]{8}\.md$`).MatchString(first) {
		t.Fatalf("snapshot = %q, %v", first, err)
	}
	if p := defaultFixPrompt(first); !strings.Contains(p, "The findings are in "+first+".") {
		t.Errorf("the fix prompt does not name the copy: %q", p)
	}
	os.WriteFile(filepath.Join(wt, reviewFile), []byte("# Review of b\n\nNo findings.\n"), 0o644)
	if second, _ := snapshotReview(wt); second == first {
		t.Errorf("a new review got the old copy's name %q", first)
	}
	if data, _ := os.ReadFile(filepath.Join(wt, first)); !strings.Contains(string(data), "## 1. First") {
		t.Errorf("the first copy changed: %q", data)
	}
}

func TestFreeBranchAcrossRepos(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	root := t.TempDir()
	run := func(d string, args ...string) {
		cmd := exec.Command("git", append([]string{"-C", d}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	for _, repo := range []string{"shop", "lib"} {
		p := filepath.Join(root, repo)
		os.MkdirAll(p, 0o755)
		run(p, "init", "-q", "-b", "main")
		run(p, "commit", "-q", "--allow-empty", "-m", "init")
	}
	lib, shop := filepath.Join(root, "lib"), filepath.Join(root, "shop")
	run(lib, "worktree", "add", "-q", "-b", "you/browser-test", filepath.Join(lib, ".worktrees", "browser-test"))
	run(shop, "branch", "you/old-work")
	// On origin only: -2 from a destroyed worktree, and work to reopen.
	origin := filepath.Join(root, "origin.git")
	run(root, "init", "-q", "--bare", origin)
	run(shop, "remote", "add", "origin", origin)
	run(shop, "push", "-q", "origin", "main:you/browser-test-2", "main:you/remote-work")
	run(shop, "fetch", "-q", "origin")
	run(lib, "worktree", "add", "-q", "-b", "you/remote-work", filepath.Join(lib, ".worktrees", "remote-work"))
	// A worktree whose folder is gone does not take the name.
	gone := filepath.Join(lib, ".worktrees", "gone")
	run(lib, "worktree", "add", "-q", "-b", "you/gone", gone)
	os.RemoveAll(gone)
	// A prefix without a slash: slugify cuts the folder name at 60.
	long := "hans-kristian-eng-1234-fix-the-checkout-flow-when-the-cart-is-empty"
	run(lib, "worktree", "add", "-q", "-b", long, filepath.Join(lib, ".worktrees", slugify(long, 60)))

	cfg := defaultConfig()
	cfg.ReposDirs = []string{root}
	a := &app{cfg: cfg}
	a.r, _ = findRepo(shop)
	wtRoot := cfg.worktreeRoot(a.r)

	if got := a.freeBranch("you/fresh", wtRoot, true); got != "you/fresh" {
		t.Errorf("free name: %q", got)
	}
	// Taken in lib, and origin has an old branch -2: skip both.
	if got := a.freeBranch("you/browser-test", wtRoot, true); got != "you/browser-test-3" {
		t.Errorf("taken in another repo: %q", got)
	}
	// A branch here without a worktree is reopened for issues, renamed for prompts.
	if got := a.freeBranch("you/old-work", wtRoot, true); got != "you/old-work" {
		t.Errorf("old branch (reopen): %q", got)
	}
	if got := a.freeBranch("you/old-work", wtRoot, false); got != "you/old-work-2" {
		t.Errorf("old branch (fresh): %q", got)
	}
	if got := a.freeBranch("you/remote-work", wtRoot, true); got != "you/remote-work" {
		t.Errorf("branch on origin (reopen): %q", got)
	}
	if got := a.freeBranch("you/remote-work", wtRoot, false); got != "you/remote-work-2" {
		t.Errorf("branch on origin (fresh): %q", got)
	}
	if got := a.freeBranch("you/gone", wtRoot, true); got != "you/gone" {
		t.Errorf("stale worktree: %q", got)
	}
	if got := a.freeBranch(long, wtRoot, true); got != "hans-kristian-eng-1234-fix-the-checkout-flow-when-the-2" {
		t.Errorf("long name: %q", got)
	}
	// Running an issue again reopens its -N worktree; a prompt gets the next free name.
	first := a.freeBranch("you/browser-test", wtRoot, true)
	run(shop, "worktree", "add", "-q", "-b", first, filepath.Join(wtRoot, slugify(first[4:], 60)))
	if got := a.freeBranch("you/browser-test", wtRoot, true); got != first {
		t.Errorf("second run (reopen): %q, want %q", got, first)
	}
	if got := a.freeBranch("you/browser-test", wtRoot, false); got != "you/browser-test-4" {
		t.Errorf("second run (fresh): %q, want you/browser-test-4", got)
	}
	// A prefix without a slash is kept as it is.
	run(lib, "worktree", "add", "-q", "-b", "HK_eng-1-fix", filepath.Join(lib, ".worktrees", "hk-eng-1-fix"))
	a.cfg.BranchPrefix = "HK_"
	if got := a.freeBranch("HK_eng-1-fix", wtRoot, true); got != "HK_eng-1-fix-2" {
		t.Errorf("prefix: %q", got)
	}
	a.cfg.BranchPrefix = cfg.BranchPrefix
	os.MkdirAll(filepath.Join(wtRoot, "leftover"), 0o755)
	if got := a.freeBranch("you/leftover", wtRoot, true); got != "you/leftover-2" {
		t.Errorf("folder in the way: %q", got)
	}
}

func TestEqualPromptsRenameWorktrees(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	runGit("init", "-q", "-b", "main")
	runGit("commit", "-q", "--allow-empty", "-m", "init")

	r, err := findRepo(repo)
	if err != nil {
		t.Fatal(err)
	}
	cfg := defaultConfig()
	cfg.BranchPrefix = "you/"
	cfg.ReposDirs = []string{t.TempDir()}

	stop := errors.New("stop at herdr")
	launch := func(dryRun bool, args ...string) (string, error) {
		a := &app{o: options{dryRun: dryRun}, r: r, cfg: cfg, h: openMux{err: stop}}
		task := parseTask(args, "", cfg)
		var launchErr error
		out := captureStdout(t, func() { launchErr = a.launch(task) })
		return out, launchErr
	}

	// Running the same prompt twice sequentially makes two distinct worktrees.
	for _, want := range []string{"you/fix-the-flaky-test", "you/fix-the-flaky-test-2"} {
		_, err := launch(false, "fix the flaky test")
		if !errors.Is(err, stop) {
			t.Fatalf("launch for %s: %v", want, err)
		}
		slug := strings.TrimPrefix(want, "you/")
		if !strings.Contains(err.Error(), "agentctl destroy "+slug) {
			t.Errorf("error after worktree creation missing destroy hint: %v", err)
		}
		if wt := r.FindWorktree(want); wt == nil || !dirExists(wt.Path) {
			t.Fatalf("expected worktree for %s", want)
		}
	}
	// Dry run also shows the next free name instead of reopening.
	if out, err := launch(true, "fix the flaky test"); err != nil || !strings.Contains(out, "you/fix-the-flaky-test-3") {
		t.Errorf("dry run = %v, out:\n%s", err, out)
	}

	// An issue still reuses its existing worktree instead of renaming.
	if _, err := launch(false, "ENG-42"); !errors.Is(err, stop) {
		t.Fatalf("first issue launch: %v", err)
	}
	if out, err := launch(true, "ENG-42"); err != nil || !strings.Contains(out, "would reopen it") {
		t.Errorf("second issue dry run = %v, out:\n%s", err, out)
	}
	if r.FindWorktree("you/eng-42-2") != nil {
		t.Error("issue was renamed instead of reopened")
	}

	// Concurrent launches of the exact same prompt do not collide.
	const n = 3
	errs := make(chan error, n)
	for range n {
		go func() {
			a := &app{r: r, cfg: cfg, h: openMux{err: stop}}
			errs <- a.launch(parseTask([]string{"same concurrent prompt"}, "", cfg))
		}()
	}
	for range n {
		if err := <-errs; !errors.Is(err, stop) {
			t.Errorf("concurrent launch failed: %v", err)
		}
	}
	for _, want := range []string{"you/same-concurrent-prompt", "you/same-concurrent-prompt-2", "you/same-concurrent-prompt-3"} {
		if wt := r.FindWorktree(want); wt == nil || !dirExists(wt.Path) {
			t.Errorf("missing concurrent worktree for %s", want)
		}
	}
}

func TestAgentBaseNameSuffix(t *testing.T) {
	first := agentBaseName("two-equal-prompts-started-from-the")
	second := agentBaseName("two-equal-prompts-started-from-the-2")
	third := agentBaseName("two-equal-prompts-started-from-the-3")
	if first == second || second == third || !strings.HasSuffix(second, "-2") || !strings.HasSuffix(third, "-3") {
		t.Errorf("agentBaseName = %q, %q, %q", first, second, third)
	}
	for _, name := range []string{first, second, third} {
		if !agentNameRe.MatchString(name) {
			t.Errorf("invalid agent name: %q", name)
		}
	}
}

func TestAutoPRFeedbackOldName(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "agentctl"), 0o755)
	os.WriteFile(filepath.Join(home, "agentctl", "config.toml"), []byte("[repos.myrepo]\npr_feedback = true\n"), 0o644)
	repo := t.TempDir()
	cfg, err := loadConfig(&Repo{Primary: repo, Name: "myrepo"})
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.AutoPRFeedback || !strings.Contains(formatConfig(cfg), "auto_pr_feedback = true\n") {
		t.Errorf("pr_feedback (the old name) not read:\n%s", formatConfig(cfg))
	}
	os.WriteFile(filepath.Join(repo, ".agentctl.toml"), []byte("pr_feedback = true\nauto_pr_feedback = false\n"), 0o644)
	cfg, err = loadConfig(&Repo{Primary: repo, Name: "myrepo"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AutoPRFeedback {
		t.Error("auto_pr_feedback = false did not win over pr_feedback = true")
	}
}

func TestAgentStarted(t *testing.T) {
	made := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	started := time.Date(2026, 11, 16, 7, 11, 0, 0, time.UTC)
	touch := func(path string, at time.Time) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}

	wt := t.TempDir()
	touch(filepath.Join(wt, ".git"), made)
	if got, ok := agentStarted(wt); !ok || !got.Equal(made) {
		t.Errorf("no task file: got %v %v, want when the worktree was made, %v", got, ok, made)
	}
	// An agent started again in an old worktree.
	touch(filepath.Join(wt, taskFile), started)
	if got, ok := agentStarted(wt); !ok || !got.Equal(started) {
		t.Errorf("task file: got %v %v, want %v", got, ok, started)
	}

	// A link out of the worktree is not followed.
	link := t.TempDir()
	if err := os.Symlink(filepath.Join(wt, ".git"), filepath.Join(link, ".git")); err != nil {
		t.Fatal(err)
	}
	if _, ok := agentStarted(link); ok {
		t.Error("a .git link should give no time")
	}

	main := t.TempDir()
	if err := os.Mkdir(filepath.Join(main, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := agentStarted(main); ok {
		t.Error("a main checkout has no start time")
	}
}

// Every harness has a name and a kind no other has, and what it says it can
// do it can: efforts come with the flag that sets them.
func TestHarnessTable(t *testing.T) {
	seen := map[string]bool{}
	for _, h := range harnesses {
		for _, s := range uniq([]string{h.name, h.kind}) {
			if seen[s] {
				t.Errorf("%q is used twice", s)
			}
			seen[s] = true
		}
		if (h.efforts == nil) != (h.effort == nil) {
			t.Errorf("%s: efforts and effort go together", h.name)
		}
		if h.providers != nil && !h.model {
			t.Errorf("%s: providers without --model", h.name)
		}
		if (h.logs == nil) != (h.cost == nil) {
			t.Errorf("%s: logs and cost go together", h.name)
		}
		if (h.logs == nil) != (h.reply == nil) {
			t.Errorf("%s: logs and reply go together", h.name)
		}
		if got, ok := harnessFor(h.kind); !ok || got.name != h.name {
			t.Errorf("harnessFor(%q) = %q, %v", h.kind, got.name, ok)
		}
	}
	if h, ok := harnessFor("cursor"); ok || h.name != "cursor" || h.kind != "cursor" {
		t.Errorf("an unknown harness keeps its name: %+v, %v", h, ok)
	}
}

func TestSkillPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	os.MkdirAll(filepath.Join(home, ".omp", "agent"), 0o755)
	got := strings.Join(skillPaths(), "\n")
	for _, want := range []string{".claude/skills/agentctl/SKILL.md", ".omp/agent/skills/agentctl/SKILL.md"} {
		if !strings.Contains(got, filepath.Join(home, want)) {
			t.Errorf("no %s in\n%s", want, got)
		}
	}
	if strings.Contains(got, ".codex") {
		t.Errorf("codex is not set up, but got\n%s", got)
	}
}

// pi gets the agentctl extension (/destroy) once it is set up; harnesses
// without extensions get none, and a second run changes nothing.
func TestEnsureExtension(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if got := extensionPaths(); len(got) != 0 {
		t.Errorf("pi is not set up, but got %v", got)
	}
	os.MkdirAll(filepath.Join(home, ".pi", "agent"), 0o755)
	os.MkdirAll(filepath.Join(home, ".codex"), 0o755)
	want := filepath.Join(home, ".pi", "agent", "extensions", "agentctl.ts")
	if got := extensionPaths(); len(got) != 1 || got[0] != want {
		t.Fatalf("extensionPaths() = %v, want [%s]", got, want)
	}
	if changed, err := ensureSkill(); err != nil || !changed {
		t.Fatalf("ensureSkill() = %v, %v", changed, err)
	}
	data, err := os.ReadFile(want)
	if err != nil || !strings.Contains(string(data), `registerCommand("destroy"`) {
		t.Fatalf("no /destroy in %s: %v", want, err)
	}
	if changed, err := ensureSkill(); err != nil || changed {
		t.Errorf("second ensureSkill() = %v, %v, want no change", changed, err)
	}
}

// A worktree whose folder was deleted is still listed by git, and herdr
// will not open it. PruneWorktree forgets it and keeps the branch; a
// locked one git keeps, so it fails and says what to run.
func TestPruneWorktree(t *testing.T) {
	primary, wt, run := gitRepoWithOrigin(t)
	r := &Repo{Primary: primary}
	gone := r.FindWorktree("you/feat")
	if gone == nil {
		t.Fatal("no worktree for you/feat")
	}
	os.RemoveAll(wt)
	if err := r.PruneWorktree(*gone); err != nil {
		t.Fatal(err)
	}
	if r.FindWorktree("you/feat") != nil {
		t.Error("git still lists the worktree")
	}
	if _, err := git(primary, "rev-parse", "--verify", "--quiet", "refs/heads/you/feat"); err != nil {
		t.Error("the branch was deleted")
	}

	locked := filepath.Join(primary, ".worktrees", "locked")
	run(primary, "worktree", "add", "-q", "-b", "you/locked", locked)
	run(primary, "worktree", "lock", locked)
	gone = r.FindWorktree("you/locked")
	os.RemoveAll(locked)
	err := r.PruneWorktree(*gone)
	_, hint, ok := strings.Cut(fmt.Sprint(err), "run: ")
	if !ok {
		t.Fatalf("locked worktree: %v", err)
	}
	// The hint runs as given from any folder.
	cmd := exec.Command("sh", "-c", hint)
	cmd.Dir = t.TempDir()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v: %s", hint, err, out)
	}
	if r.FindWorktree("you/locked") != nil {
		t.Errorf("git still lists the locked worktree after: %s", hint)
	}
}
