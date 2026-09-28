package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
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

func TestWriteEnv(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	os.WriteFile(path, []byte("# comment\nexport DJANGO_PORT=8002\nexport DEBUG=True\n"), 0o644)
	if err := writeEnv(path, map[string]string{"DJANGO_PORT": "8012", "VITE_PORT": "5183", "URL": "a b"}); err != nil {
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
	if cfg.BranchPrefix != "you/" || cfg.PortStride != 1 || cfg.Setup[0] != "make setup" || cfg.Agent != "claude" {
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

func TestHostName(t *testing.T) {
	if got := hostName("myapp", "/x/.worktrees/sentry-myapp-2tb"); got != "sentry-myapp-2tb.myapp.local" {
		t.Errorf("hostName = %q", got)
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
		"MYAPP-2TB":       "myapp",
		"MYAPP-JS-19E":    "myapp",
		"MYAPP-ADMIN-1A": "myapp-admin",
		"TL-12":            "tool",
		"XYZ-1":            "",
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
