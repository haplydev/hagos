package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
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

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/harness"
	"github.com/haplydev/hagos/internal/mux"
)

// realHome is the user's HOME, for go build in fakeFleet only: Go's caches
// and settings are there. A package var is set before TestMain runs.
var realHome = os.Getenv("HOME")

var errNoGitHubInTests = errors.New("tests do not ask GitHub")

// TestMain points state writes to a temp folder so tests never touch the
// real ~/.local/state/hagos or push to the user's real phone subscriptions.
// HOME and XDG_CONFIG_HOME are temp folders too: code like the rename
// migration and the watch install writes ~/Library/LaunchAgents with
// os.Executable() as the program, and from a test that is the test binary,
// so the user's real watch service would run a file that is gone after the
// test.
func TestMain(m *testing.M) {
	if mode := os.Getenv(fakeProcEnv); mode != "" {
		runFakeProc(mode) // a stand-in process for TestStopProcessesIn...
		return
	}
	dir, err := os.MkdirTemp("", "hagos-test-state")
	if err != nil {
		panic(err)
	}
	home, err := os.MkdirTemp("", "hagos-test-home")
	if err != nil {
		panic(err)
	}
	// Run inside a Hagos agent, the shell has HAGOS_WORKTREE,
	// HAGOS_PARENT and so on (or AGENTCTL_ from before the rename). Tests
	// must not see them, or they act as a child agent would.
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(name, "HAGOS_") || strings.HasPrefix(name, "AGENTCTL_") {
			os.Unsetenv(name)
		}
	}
	// The harnesses' own folders follow HOME too: transcripts.Sync must
	// not copy the real session logs.
	os.Unsetenv("CLAUDE_CONFIG_DIR")
	os.Unsetenv("CODEX_HOME")
	os.Setenv("XDG_STATE_HOME", dir)
	os.Setenv("HOME", home)
	os.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	// A merged event reads the PR's text on GitHub; tests that want one
	// set their own.
	lookupPRBody = func(string, int) (string, error) { return "", errNoGitHubInTests }
	code := m.Run()
	os.RemoveAll(dir)
	os.RemoveAll(home)
	os.Exit(code)
}

func TestParseTask(t *testing.T) {
	cfg := config.Default()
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
	cfg := config.Default()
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
	os.MkdirAll(filepath.Join(home, "hagos"), 0o755)
	os.WriteFile(filepath.Join(home, "hagos", "config.toml"), []byte("auto_ship = true\n[repos.myrepo]\nauto_ship = \"draft\"\n"), 0o644)
	repo := t.TempDir()
	load := func(name string) config.Config {
		t.Helper()
		cfg, err := config.Load(&git.Repo{Primary: repo, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	if got := load("other").ShipCommand(); got != "hagos ship" {
		t.Errorf("top level: %q", got)
	}
	cfg := load("myrepo")
	if got := cfg.ShipCommand(); got != "hagos ship --draft" {
		t.Errorf("repo: %q", got)
	}
	if out := config.Format(cfg); !strings.Contains(out, "auto_ship = \"draft\"\n") {
		t.Errorf("formatConfig:\n%s", out)
	}
	task := parseTask([]string{"ENG-1"}, "linear", cfg)
	if p := task.Prompt(cfg, nil, nil); !strings.Contains(p, "run `hagos ship --draft`") || !strings.Contains(p, "first run `hagos feedback`") {
		t.Errorf("prompt does not say to ship and to look for PR comments:\n%s", p)
	}

	os.WriteFile(filepath.Join(repo, ".hagos.toml"), []byte("auto_ship = false\n"), 0o644)
	cfg = load("myrepo")
	if p := task.Prompt(cfg, nil, nil); strings.Contains(p, "hagos ship") {
		t.Errorf("auto_ship = false still ships:\n%s", p)
	}
	if out := config.Format(cfg); !strings.Contains(out, "auto_ship = false\n") {
		t.Errorf("formatConfig:\n%s", out)
	}

	os.WriteFile(filepath.Join(repo, ".hagos.toml"), []byte("auto_ship = \"yes\"\n"), 0o644)
	if _, err := config.Load(&git.Repo{Primary: repo, Name: "myrepo"}); err == nil {
		t.Error("want an error for auto_ship = \"yes\"")
	}
}

func TestAutoMerge(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "hagos"), 0o755)
	os.WriteFile(filepath.Join(home, "hagos", "config.toml"), []byte("[repos.myrepo]\nauto_merge = true\n"), 0o644)
	repo := t.TempDir()
	cfg, err := config.Load(&git.Repo{Primary: repo, Name: "myrepo"})
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.AutoMerge || !strings.Contains(config.Format(cfg), "auto_merge = true\n") {
		t.Errorf("auto_merge not read:\n%s", config.Format(cfg))
	}
	os.WriteFile(filepath.Join(repo, ".hagos.toml"), []byte("auto_merge = false\n"), 0o644)
	if cfg, _ := config.Load(&git.Repo{Primary: repo, Name: "myrepo"}); cfg.AutoMerge {
		t.Error(".hagos.toml auto_merge = false did not win")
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
	want := "# comment\nexport DJANGO_PORT=8012\nexport DEBUG=True\n\n# Set by Hagos for this worktree\nexport URL=\"a b\"\nexport VITE_PORT=5183\n"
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
	got := detectPorts(&git.Repo{Primary: dir}, config.Default())
	if len(got) != 2 || got["DJANGO_PORT"] != 8002 || got["PORT"] != 3000 {
		t.Errorf("detectPorts = %v", got)
	}
}

func TestConfigLayers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "hagos"), 0o755)
	os.WriteFile(filepath.Join(home, "hagos", "config.toml"), []byte(`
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
	os.WriteFile(filepath.Join(repo, ".hagos.toml"), []byte("worktree_dir = \"~/wt/{repo}\"\n[env]\nX = \"{n}\"\n"), 0o644)

	cfg, err := config.Load(&git.Repo{Primary: repo, Name: "myrepo"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BranchPrefix != "you/" || cfg.PortStride != 1 || cfg.Setup[0] != "make setup" || cfg.Harness != "claude-code" {
		t.Errorf("cfg = %+v", cfg)
	}
	if !cfg.PortsSet || cfg.Ports["WEB_PORT"] != 8000 || cfg.Ports["GLOBAL_PORT"] != 1 || cfg.Env["X"] != "{n}" {
		t.Errorf("maps = %v %v", cfg.Ports, cfg.Env)
	}
	userHome, _ := os.UserHomeDir()
	if got := cfg.WorktreeRoot(&git.Repo{Primary: repo, Name: "myrepo"}); got != filepath.Join(userHome, "wt", "myrepo") {
		t.Errorf("worktreeRoot = %s", got)
	}

	os.WriteFile(filepath.Join(repo, ".hagos.toml"), []byte("typo_key = 1\n"), 0o644)
	if _, err := config.Load(&git.Repo{Primary: repo, Name: "myrepo"}); err == nil {
		t.Error("expected error for unknown key")
	}
}

func TestTemplateVarsEnv(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, ".env"), []byte("export REGION=eu\n"), 0o644)
	vars := config.TemplateVars(&git.Repo{Primary: dir, Name: "myapp"}, config.Default(), "/wt", "b", "b")
	vars["n"] = "3"
	if got := config.Expand("myapp_{env.REGION}_wt{n}", vars); got != "myapp_eu_wt3" {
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
		got, _, ok := fleet.Notification(tt.old, tt.cur)
		if got != tt.want || ok != (tt.want != "") {
			t.Errorf("notification(%s -> %s) = %q, %v; want %q", tt.old, tt.cur, got, ok, tt.want)
		}
	}
}

func TestDefaultBranchPrefix(t *testing.T) {
	p := config.Default().BranchPrefix
	if p == "" || !strings.HasSuffix(p, "/") || strings.Count(p, "/") != 1 {
		t.Errorf("BranchPrefix = %q, want \"<user>/\"", p)
	}
}

func TestHostName(t *testing.T) {
	if got := config.HostName("myapp", "/x/.worktrees/sentry-myapp-2tb"); got != "sentry-myapp-2tb.myapp.local" {
		t.Errorf("hostName = %q", got)
	}
	r := &git.Repo{Name: "myapp", Primary: "/x/myapp"}
	if v := config.TemplateVars(r, config.Default(), "/x/myapp", "main", "myapp"); v["host"] != "main.myapp.local" || v["url"] != "http://main.myapp.local" {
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

	cfg := config.Default()
	cfg.ReposDirs = []string{root}
	repos := config.KnownRepos(cfg)
	var names []string
	for _, kr := range repos {
		names = append(names, kr.Name)
	}
	if strings.Join(names, ",") != "myapp,myapp-admin,tool" {
		t.Fatalf("knownRepos = %v", names)
	}

	os.WriteFile(filepath.Join(root, "github.com/me/tool/.hagos.toml"), []byte(`linear_teams = ["TL"]`), 0o644)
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

	// A plugin's link: the repo of the issue it found wins over its hint
	// (a Slack channel's repo); without one the hint counts.
	slack := resolved{URL: "https://oda.slack.com/archives/C1/p1", Plugin: "slack", Repo: "myapp-admin"}
	for task, want := range map[string]string{
		"TL-12":     "tool",
		"XYZ-1":     "myapp-admin", // no repo has it
		"MYAPP-2TB": "myapp",
		"":          "myapp-admin",
	} {
		slack.Task = task
		if got := slack.repo(repos, slack.task("", cfg, nil)); got != want {
			t.Errorf("resolved repo for %q = %q, want %q", task, got, want)
		}
	}
	slack.Repo, slack.Task = "", "TL-12"
	if got := slack.repo(repos, slack.task("", cfg, nil)); got != "" {
		t.Errorf("no hint: repo = %q, want pickRepo to choose", got)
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

	r, err := git.Find(wt)
	if err != nil {
		t.Fatal(err)
	}
	tg := &target{repo: r, cfg: config.Default(), path: r.Checkout, branch: r.Branch}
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
	os.MkdirAll(filepath.Join(wt, ".hagos"), 0o755)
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
	claude, _ := harness.For("claude")
	pi, _ := harness.For("pi")
	for title, want := range map[string]string{"Claude Code": "", "Claude Code plugin hooks": "Claude Code plugin hooks", "Claude Codex setup": "Claude Codex setup"} {
		if got := claude.CleanTitle(title); got != want {
			t.Errorf("cleanTitle(%q) = %q, want %q", title, got, want)
		}
	}
	if got := pi.CleanTitle("π - fix login"); got != "fix login" {
		t.Errorf("pi cleanTitle = %q", got)
	}
	os.MkdirAll(filepath.Join(wt, ".hagos"), 0o755)
	os.WriteFile(filepath.Join(wt, taskFile), []byte("Linear ENG-1 backend only\n"), 0o644)
	if got := describeWork("claude", "Claude Code", wt); got != "Linear ENG-1 backend only" {
		t.Errorf("fallback to task file: %q", got)
	}
	if got := (Task{Kind: "prompt", Notes: "fix  the\nflaky test"}).Summary(); got != "fix the flaky test" {
		t.Errorf("Summary = %q", got)
	}
	if got := config.Truncate("abcdefghij", 5); got != "abcd…" {
		t.Errorf("truncate = %q", got)
	}
}

func TestDescribeWorkUniqueSuffix(t *testing.T) {
	const task = "Make it possible to view the agent log"
	const name = "make-it-possible-to-view-the-fw19"
	for _, c := range []struct{ name, title, task, want string }{
		{name, "Enable FW19 viewing", task, task},
		{name, "View (fW19) logs | " + name, task, task},
		{name, "Open .hagos/prompt-view-the-fw19-abc12345.md", task, task},
		{name, "View agent logs | " + name, task, "View agent logs"},
		{name, "Enable FW20 viewing", task, "Enable FW20 viewing"},
		{name, "View XFW19 and FW190", task, "View XFW19 and FW190"},
		{"fix-login-19", "Fix iOS 19 login", task, "Fix iOS 19 login"},
		{"sentry-app-fw19", "Fix APP-FW19 crash", "Sentry APP-FW19", "Fix APP-FW19 crash"},
		{"agent-1117-0937-ab12", "Handle AB12", "", ""},
	} {
		wt := filepath.Join(t.TempDir(), c.name)
		if err := os.Mkdir(wt, 0o755); err != nil {
			t.Fatal(err)
		}
		if c.task != "" {
			if err := git.WriteIn(wt, taskFile, []byte(c.task+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if got := describeWork("codex", c.title, wt); got != c.want {
			t.Errorf("describeWork(%q, %q) = %q, want %q", c.title, c.name, got, c.want)
		}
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
	if config.Plural(1, "finding") != "1 finding" || config.Plural(3, "finding") != "3 findings" {
		t.Error("plural")
	}
}

func TestFormatConfigRoundTrip(t *testing.T) {
	cfg := config.Default()
	cfg.Prepare = []string{"a 'quoted' cmd", `b "x"`}
	cfg.Files = map[string]string{"local.toml": "[env]\nX = \"{host}\"\n"}
	cfg.Ports = map[string]int{"PORT": 3000}
	out := config.Format(cfg)
	var back config.Config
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
	if got := config.SectionNames(homeSample); strings.Join(got, ",") != "shop,other" {
		t.Errorf("sectionNames = %v", got)
	}
	want := "# the shop app\n[repos.shop]\ndev = \"npm run dev\"\n\n[repos.shop.ports]\nPORT = 3000"
	if got := config.RepoSection(homeSample, "shop"); got != want {
		t.Errorf("repoSection:\n%q\nwant\n%q", got, want)
	}
	replaced := config.ReplaceSection(homeSample, "shop", "[repos.shop]\ndev = \"pnpm dev\"\n")
	if strings.Contains(replaced, "npm run dev") || !strings.Contains(replaced, `dev = "pnpm dev"`) ||
		!strings.Contains(replaced, "# next one\n[repos.other]") || !strings.HasPrefix(replaced, "# my config") {
		t.Errorf("replaceSection:\n%s", replaced)
	}
	added := config.ReplaceSection(homeSample, "new", "[repos.new]\ndev = \"x\"\n")
	if !strings.HasSuffix(added, "dev = \"make run\"\n\n[repos.new]\ndev = \"x\"\n") {
		t.Errorf("append:\n%s", added)
	}
	if got := config.ToLocal("[repos.shop]\ndev = \"x\"\n[repos.shop.ports]\nPORT = 1\n", "shop"); got != "# hagos config for shop\ndev = \"x\"\n[ports]\nPORT = 1\n" {
		t.Errorf("toLocal = %q", got)
	}
	if got := config.RemoveSection(homeSample, "shop"); strings.Contains(got, "shop") || !strings.HasPrefix(got, "# my config") ||
		!strings.HasSuffix(got, "\n\n# next one\n[repos.other]\ndev = \"make run\"\n") {
		t.Errorf("removeSection:\n%s", got)
	}
	if got := config.RemoveSection(homeSample, "other"); strings.Contains(got, "other") || !strings.HasSuffix(got, "PORT = 3000\n") {
		t.Errorf("removeSection last:\n%q", got)
	}
	if got := config.ReplaceSection("a = 1\n\n[repos.shop]\ndev = \"x\"\n", "shop", "[repos.shop]\ndev = \"y\"\n"); got != "a = 1\n\n[repos.shop]\ndev = \"y\"\n" {
		t.Errorf("replaceSection lost the blank line: %q", got)
	}
	section := "[repos.shop]\ndev = \"x\"\n\n[repos.shop.ports]\nPORT = 1\n"
	if got := config.FromLocal(config.ToLocal(section, "shop"), "shop"); got != section {
		t.Errorf("fromLocal(toLocal) = %q", got)
	}
	if got := config.FromLocal("# team config\n[env]\nA = \"b\"\n", "shop"); got != "[repos.shop]\n# team config\n[repos.shop.env]\nA = \"b\"\n" {
		t.Errorf("fromLocal = %q", got)
	}
	rest, path := splitPath("[repos.shop]\npath = \"~/x/shop\"\ndev = \"x\"\n[repos.shop.files]\npath = \"keep\"\n")
	if path != `path = "~/x/shop"` || rest != "[repos.shop]\ndev = \"x\"\n[repos.shop.files]\npath = \"keep\"\n" {
		t.Errorf("splitPath = %q, %q", rest, path)
	}
	if _, path := splitPath("[repos.shop]\ndev = \"x\"\n"); path != "" {
		t.Errorf("splitPath found %q", path)
	}
	r := &git.Repo{Name: "shop", Primary: "/x/shop"}
	if p := initPrompt(r, ".hagos.toml", homeSample, "dev = \"local\"\n"); !strings.Contains(p, "starting point") || !strings.Contains(p, "From .hagos.toml in the repo") ||
		!strings.Contains(p, `dev = "npm run dev"`) || !strings.Contains(p, `dev = "local"`) {
		t.Error("initPrompt leaves out the existing config")
	}
	if p := initPrompt(&git.Repo{Name: "new", Primary: "/x/new"}, "hagos.toml", homeSample, ""); strings.Contains(p, "starting point") {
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
# made by Hagos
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
	if got := config.SectionNames(homeWithFiles); strings.Join(got, ",") != "shop,next" {
		t.Errorf("sectionNames = %v", got)
	}
	section := config.RepoSection(homeWithFiles, "shop")
	if !strings.HasSuffix(section, "other = '''\n[tools]\n'''") {
		t.Errorf("repoSection stops early:\n%s", section)
	}
	if got := config.RemoveSection(homeWithFiles, "shop"); got != "a = 1\n\n[repos.next]\ndev = \"y\"\n" {
		t.Errorf("removeSection = %q", got)
	}
	local := config.ToLocal(section, "shop")
	if !strings.Contains(local, "\n[files]\n") || !strings.Contains(local, "\n[env]\nURL") || !strings.Contains(local, "\n[tools]\n") {
		t.Errorf("toLocal changed the file contents:\n%s", local)
	}
	if got := config.FromLocal(local, "shop"); got != section {
		t.Errorf("fromLocal(toLocal) =\n%s\nwant\n%s", got, section)
	}
	if _, path := splitPath("[repos.shop]\nx = \"\"\"\npath = 1\n\"\"\"\n"); path != "" {
		t.Errorf("splitPath found %q inside a string", path)
	}
	for _, text := range []string{homeWithFiles, local, config.RemoveSection(homeWithFiles, "shop")} {
		var v map[string]any
		if _, err := toml.Decode(text, &v); err != nil {
			t.Errorf("not valid TOML: %v\n%s", err, text)
		}
	}
	if err := config.WriteTOML(filepath.Join(t.TempDir(), "c.toml"), "x = \"\"\"\n"); err == nil {
		t.Error("writeTOML wrote broken TOML")
	}
}

func TestExtractAndCheck(t *testing.T) {
	out := "Here it is:\n\n```toml\n[repos.shop]\ndev = \"npm run dev\"\nweb_port = \"PORT\"\n[repos.shop.ports]\nPORT = 3000\n```\nDone."
	section := extractTOML(out)
	r := &git.Repo{Name: "shop", Primary: t.TempDir()}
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
// branch feat, like Hagos would.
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
	r, _ := git.Find(wt)
	tg := &target{repo: r, cfg: config.Default(), path: r.Checkout, branch: r.Branch}

	if got := gcReason(tg, false, true); got != "" {
		t.Errorf("fresh worktree with an agent: %q", got)
	}
	if got := gcReason(tg, false, false); !strings.Contains(got, "nothing was done") {
		t.Errorf("empty worktree without agent: %q", got)
	}
	// An early build of the rename left the .agentctl link out of
	// .git/info/exclude: still nothing done, so gc must see it as empty.
	os.MkdirAll(filepath.Join(wt, ".hagos"), 0o755)
	os.Symlink(".hagos", filepath.Join(wt, ".agentctl"))
	if got := gcReason(tg, false, false); got != gcEmpty {
		t.Errorf("empty worktree with the .agentctl link: %q", got)
	}
	os.Remove(filepath.Join(wt, ".agentctl"))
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
	r, _ := git.Find(wt)
	tg := &target{repo: r, cfg: config.Default(), path: r.Checkout, branch: r.Branch}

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
	os.MkdirAll(filepath.Join(wt, ".hagos"), 0o755)
	os.WriteFile(filepath.Join(wt, taskFile), []byte("Linear ENG-42 backend only\n"), 0o644)
	r, _ := git.Find(wt)
	tg := &target{repo: r, cfg: config.Default(), path: r.Checkout, branch: r.Branch}
	a := &app{cfg: config.Default()}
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

// Work a plugin started links back to where it came from (a Slack thread),
// also when the work is an issue found there.
func TestPRTextLinksPluginSource(t *testing.T) {
	_, wt, run := gitRepoWithOrigin(t)
	os.WriteFile(filepath.Join(wt, "a.txt"), []byte("a"), 0o644)
	run(wt, "add", ".")
	run(wt, "commit", "-qm", "Fix the zoom level")
	r, _ := git.Find(wt)
	tg := &target{repo: r, cfg: config.Default(), path: r.Checkout, branch: r.Branch}
	a := &app{cfg: config.Default()}
	run(r.Primary, "remote", "set-url", "origin", "git@github.com:acme/app.git")
	vis, visErr := "private", error(nil)
	old := askVisibility
	askVisibility = func(slug string) (string, error) {
		if slug != "acme/app" {
			t.Errorf("asked about %q", slug)
		}
		return vis, visErr
	}
	resetVisibilities := func() {
		visibilities.Lock()
		visibilities.m = map[string]visibilityAt{}
		visibilities.Unlock()
	}
	resetVisibilities()
	t.Cleanup(func() { askVisibility = old; resetVisibilities() })
	const thread = "https://acme.slack.com/archives/C123/p1700000000123456?thread_ts=1700000000.000100&cid=C123"
	body := func(task Task) string {
		t.Helper()
		saveTask(r, wt, task)
		_, b := a.prText(tg, reviewBase(tg))
		return b
	}

	b := body(Task{Kind: "plugin", Plugin: "slack", ID: thread, Title: "zoom resets"})
	if !strings.HasPrefix(b, "Started from Slack: <"+thread+">\n\n## Changes") {
		t.Errorf("Slack thread:\n%s", b)
	}
	b = body(Task{Kind: "linear", ID: "ENG-42", Plugin: "slack", Link: thread})
	if !strings.HasPrefix(b, "Fixes ENG-42\n\nStarted from Slack: <"+thread+">\n\n") {
		t.Errorf("issue found in Slack:\n%s", b)
	}
	for _, task := range []Task{
		{Kind: "plugin", Plugin: "smoke", ID: "https://hagos.invalid/smoke/x-1"}, // goes nowhere
		{Kind: "plugin", Plugin: "slack", ID: "https://acme.slack.com/archives/C1/p1> [x](https://evil)"},
		{Kind: "plugin", Plugin: "slack", ID: "javascript:alert(1)"},
		{Kind: "link", ID: thread}, // no plugin read it
		{Kind: "prompt", Notes: "fix the zoom"},
	} {
		if b := body(task); strings.Contains(b, "Started from") {
			t.Errorf("%+v linked:\n%s", task, b)
		}
	}
	if got := sourceLine(nil); got != "" {
		t.Errorf("no task.json: %q", got)
	}

	// Only in private repos: the link names the workspace, channel and
	// thread. Not when GitHub cannot tell either.
	slack := Task{Kind: "plugin", Plugin: "slack", ID: thread}
	for _, c := range []struct {
		vis string
		err error
	}{{"public", nil}, {"internal", nil}, {"", errors.New("gh: could not resolve to a Repository")}} {
		vis, visErr = c.vis, c.err
		resetVisibilities()
		if b := body(slack); strings.Contains(b, "Started from") {
			t.Errorf("%s repo (err %v) linked:\n%s", c.vis, c.err, b)
		}
	}
	vis, visErr = "private", nil
	resetVisibilities()
	run(r.Primary, "remote", "set-url", "origin", "/somewhere/app.git") // not on GitHub
	if b := body(slack); strings.Contains(b, "Started from") {
		t.Errorf("origin not on GitHub linked:\n%s", b)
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

// Captured on macOS: lsof -nP -iTCP -sTCP:LISTEN -Fpn
const lsofListenOut = `p71362
f5
n127.0.0.1:631
f6
n[::1]:631
p4242
f9
n*:4050
f10
n*:4050
f11
n[::]:5174
pbad
n*:1
`

func TestParseLsofListen(t *testing.T) {
	got := parseLsofListen([]byte(lsofListenOut))
	want := portsByPID{"71362": {631: true}, "4242": {4050: true, 5174: true}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("parseLsofListen = %v, want %v", got, want)
	}
	for _, out := range []string{"", "n*:80\n", "p1\nn*\nn*:x\nn*:0\n", "p1\nn10.0.0.1:5000->10.0.0.2:80\n"} {
		if got := parseLsofListen([]byte(out)); len(got) != 0 {
			t.Errorf("parseLsofListen(%q) = %v, want none", out, got)
		}
	}
}

// fakeCommands makes runOutput answer from outs, keyed by the command name,
// and records the calls.
func fakeCommands(t *testing.T, outs map[string]string, errs map[string]error) *[]string {
	t.Helper()
	var calls []string
	old := runOutput
	runOutput = func(name string, args ...string) ([]byte, error) {
		line := name + " " + strings.Join(args, " ")
		calls = append(calls, line)
		key := name
		if name == "lsof" && slices.Contains(args, "cwd") {
			key = "lsof cwd"
		}
		if name == "lsof" && slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "-iTCP@") }) {
			key = "lsof @"
		}
		return []byte(outs[key]), errs[key]
	}
	t.Cleanup(func() { runOutput = old })
	return &calls
}

func TestMacListeners(t *testing.T) {
	cwds := "p4242\nfcwd\nn/r/.worktrees/a\np71362\nfcwd\nn/\n"
	// macOS 27: netstat runs but lists no sockets; lsof finds them.
	for _, netstatErr := range []error{nil, errors.New("exit status 1")} {
		calls := fakeCommands(t, map[string]string{"netstat": "Active Internet connections\n", "lsof": lsofListenOut, "lsof cwd": cwds},
			map[string]error{"netstat": netstatErr})
		got, partial := macListeners()
		want := []listener{{4242, "/r/.worktrees/a", []int{4050, 5174}}, {71362, "/", []int{631}}}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("netstat err %v: macListeners = %v, want %v", netstatErr, got, want)
		}
		// Without root, lsof leaves out other users' and root's listeners.
		if partial != (os.Geteuid() != 0) {
			t.Errorf("partial = %v", partial)
		}
		if len(*calls) != 3 || !strings.HasSuffix((*calls)[2], "-p 4242,71362 -Fpn") {
			t.Errorf("calls = %q", *calls)
		}
		if !appOwnsPort(got, "/r/.worktrees/a", nil, 4050) {
			t.Error("share would refuse the worktree's own dev server")
		}
	}
	// netstat works: lsof only looks up the folders.
	netstat := "tcp46      0      0  *.8081                 *.*                    LISTEN                 0            0  131072  131072           caddy:4242   00100 00000006 0000000000610ef9 00000001 00000800      1      0 000000\n"
	calls := fakeCommands(t, map[string]string{"netstat": netstat, "lsof": lsofListenOut, "lsof cwd": cwds}, nil)
	if got, partial := macListeners(); fmt.Sprint(got) != fmt.Sprint([]listener{{4242, "/r/.worktrees/a", []int{8081}}}) || partial || len(*calls) != 2 {
		t.Errorf("with netstat: %v, partial %v, calls %q", got, partial, *calls)
	}
	// Nothing listens: no cwd lookup.
	calls = fakeCommands(t, map[string]string{}, map[string]error{"lsof": errors.New("exit status 1")})
	if got, _ := macListeners(); got != nil || len(*calls) != 2 {
		t.Errorf("nothing listens: %v, calls %q", got, *calls)
	}
}

func TestWhoAnswers(t *testing.T) {
	cases := []struct{ listen, dial string }{
		{"127.0.0.1", "127.0.0.1"},
		{"::1", "::1"},
		{"::1", "localhost"}, // Vite on ::1 only, behind the watch proxy
	}
	ran := 0
	for _, c := range cases {
		if c.dial == "localhost" {
			if ips, _ := net.LookupHost("localhost"); !slices.Contains(ips, "::1") {
				t.Logf("skip localhost: it does not resolve to ::1 here (%v)", ips)
				continue
			}
		}
		ln, err := net.Listen("tcp", net.JoinHostPort(c.listen, "0"))
		if err != nil {
			t.Logf("skip %s: %v", c.listen, err)
			continue
		}
		ran++
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
			}
		}()
		port := ln.Addr().(*net.TCPAddr).Port
		server := net.JoinHostPort(c.listen, strconv.Itoa(port))
		// lsof as it answers on a real system: our side, then the server's.
		answer := func(pid string) {
			old := runOutput
			runOutput = func(name string, args ...string) ([]byte, error) {
				if slices.Contains(args, "cwd") {
					return []byte("p4242\nfcwd\nn/r/.worktrees/a\n"), nil
				}
				ours := strings.TrimPrefix(args[len(args)-2], "-iTCP@")
				out := fmt.Sprintf("p%d\nf3\nn%s->%s\n", os.Getpid(), ours, server)
				if pid != "" {
					out += fmt.Sprintf("p%s\nf7\nn%s->%s\n", pid, server, ours)
				}
				return []byte(out), nil
			}
			t.Cleanup(func() { runOutput = old })
		}
		answer("4242")
		if l, ok := whoAnswers(c.dial, port); !ok || fmt.Sprint(l) != fmt.Sprint(listener{4242, "/r/.worktrees/a", []int{port}}) {
			t.Errorf("%s on %s: whoAnswers = %v, %v", c.dial, c.listen, l, ok)
		}
		// The process that accepted is hidden (root's): only our side shows.
		answer("")
		if l, ok := whoAnswers(c.dial, port); ok {
			t.Errorf("%s on %s, hidden answerer: whoAnswers = %v, want not ok", c.dial, c.listen, l)
		}
		ln.Close()
		if l, ok := whoAnswers(c.dial, port); ok {
			t.Errorf("%s, nothing listens: whoAnswers = %v, want not ok", c.dial, l)
		}
	}
	if ran == 0 {
		t.Skip("could not listen on a local port")
	}
}

func TestAppAnswers(t *testing.T) {
	wt := "/r/.worktrees/a"
	ls := []listener{{4242, wt, []int{4050}}} // the app on ::1, say
	var asked []string
	answers := func(l listener, ok bool) {
		old := whoAnswersFn
		whoAnswersFn = func(host string, port int) (listener, bool) {
			asked = append(asked, fmt.Sprintf("%s:%d", host, port))
			return l, ok
		}
		t.Cleanup(func() { whoAnswersFn = old })
	}
	check := func(what string, partial bool, port int, wantOwns bool, wantErr error) {
		t.Helper()
		owns, err := appAnswers(ls, partial, wt, nil, "localhost", port)
		if owns != wantOwns || err != wantErr {
			t.Errorf("%s: appAnswers = %v, %v, want %v, %v", what, owns, err, wantOwns, wantErr)
		}
	}
	answers(listener{}, false) // a hidden process holds 127.0.0.1:4050
	check("full list", false, 4050, true, nil)
	if len(asked) != 0 {
		t.Errorf("a full list should be enough, asked %v", asked)
	}
	check("partial list, hidden answer", true, 4050, false, errHiddenAnswer)
	if fmt.Sprint(asked) != "[localhost:4050]" {
		t.Errorf("asked %v, want the share's upstream host", asked)
	}
	answers(listener{99, "/usr/local", []int{4050}}, true)
	check("partial list, another program answers", true, 4050, false, errHiddenAnswer)
	answers(listener{4242, wt, []int{4050}}, true)
	check("partial list, the app answers", true, 4050, true, nil)
	check("nothing in the list listens", true, 5000, false, nil)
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
	cfg := config.Default()
	cfg.Files = map[string]string{"local.toml": "url = \"http://{host}\"\n"}
	cfg.Ports = map[string]int{"PORT": 3000}
	pr, _ := git.Find(primary)
	if err := config.WriteFiles(pr, cfg, primary, map[string]string{"host": "x.repo.local"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(primary, "local.toml")); err == nil {
		t.Error("[files] written into the main checkout")
	}
	if env, _ := ensurePorts(&target{repo: pr, cfg: cfg, path: pr.Checkout}); env["PORT"] != "" {
		t.Errorf("main checkout got ports: %v", env)
	}
	wr, _ := git.Find(wt)
	if err := config.WriteFiles(wr, cfg, wr.Checkout, map[string]string{"host": "x.repo.local"}); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(wt, "local.toml")); !strings.Contains(string(data), "http://x.repo.local") {
		t.Errorf("worktree file = %q", data)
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
	cfg := config.Default()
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
	a.r, _ = git.Find(filepath.Join(root, "shop"))
	if p, err := resolve("browser-test"); err != nil || p != paths["shop"] {
		t.Errorf("inside shop: %q %v", p, err)
	}
	if p, err := resolve("lib/browser-test"); err != nil || p != paths["lib"] {
		t.Errorf("repo/name from inside another repo: %q %v", p, err)
	}

	// A repo not in the config, with a worktree Herdr shows: repo/name
	// finds it, as the Mac app names it so.
	a.r = nil
	other := filepath.Join(t.TempDir(), "other")
	os.MkdirAll(other, 0o755)
	run(other, "init", "-q", "-b", "main")
	run(other, "commit", "-q", "--allow-empty", "-m", "init")
	otherWt := filepath.Join(other, ".worktrees", "browser-test")
	run(other, "worktree", "add", "-q", "-b", "you/browser-test", otherWt)
	otherWt, _ = filepath.EvalSymlinks(otherWt)
	wss := []mux.Workspace{{Label: "browser-test", Worktree: &mux.WorkspaceWorktree{CheckoutPath: otherWt, IsLinked: true}}}
	if p, err := a.resolvePath("other/browser-test", wss, nil, none); err != nil || p != otherWt {
		t.Errorf("repo/name in a repo not in the config: %q %v", p, err)
	}
	if _, err := a.resolvePath("nope/browser-test", wss, nil, none); err == nil {
		t.Error("repo/name with the wrong repo found something")
	}
}

func TestArchiveReview(t *testing.T) {
	wt := t.TempDir()
	tg := &target{path: wt}
	if n := archiveReview(tg); n != 0 {
		t.Errorf("nothing to archive: %d", n)
	}
	os.MkdirAll(filepath.Join(wt, ".hagos"), 0o755)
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
	r, _ := git.Find(wt)
	cfg := config.Default()
	cfg.HTTPS = true
	cfg.Ports = map[string]int{"PORT": 3000}
	cfg.Env = map[string]string{"PUBLIC_URL": "{url}", "OTHER": "x"}
	cfg.Files = map[string]string{"local.toml": "base = \"{url}\"\n"}
	tg := &target{repo: r, cfg: cfg, path: r.Checkout, branch: r.Branch}
	os.WriteFile(filepath.Join(wt, ".env"), []byte("PORT=3001\nPUBLIC_URL=https://feat.repo.local\nOTHER=x\nHAGOS_SLOT=1\n"), 0o644)

	if v := config.TemplateVars(r, cfg, wt, "b", "feat"); v["url"] != "https://feat.repo.local" {
		t.Errorf("unshared url = %q", v["url"])
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	// A share.json the worktree writes itself does not count.
	os.MkdirAll(filepath.Join(wt, ".hagos"), 0o755)
	os.WriteFile(filepath.Join(wt, config.ShareFile), []byte(`{"url":"https://evil.example:8443","port":8443}`), 0o644)
	if v := config.TemplateVars(r, cfg, wt, "b", "feat"); v["url"] != "https://feat.repo.local" {
		t.Errorf("url from the worktree's own share.json = %q", v["url"])
	}
	if err := config.SaveShare(config.ShareState{Path: wt, URL: "https://mac.tail1.ts.net:8443", Port: 8443, Backend: 3001}); err != nil {
		t.Fatal(err)
	}
	if v := config.TemplateVars(r, cfg, wt, "b", "feat"); v["url"] != "https://mac.tail1.ts.net:8443" {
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
	_ = config.ForgetShare(wt)
	if err := applyURL(tg, cfg.WebURL(config.HostName(r.Name, wt))); err != nil {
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

// The harnesses have the old names claude, pi and agy.
func TestHarnessOldNames(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("HOME", home)
	file := filepath.Join(home, "hagos", "config.toml")
	os.MkdirAll(filepath.Dir(file), 0o755)
	for text, want := range map[string][2]string{
		"": {"claude-code", ""},
		"harness = \"pi\"\nreview_harness = \"claude\"\n":                   {"pi-coding-agent", "claude-code"},
		"harness = \"pi-coding-agent\"\nreview_harness = \"antigravity\"\n": {"pi-coding-agent", "antigravity"},
		"harness = \"pi\"\n[repos.myrepo]\nharness = \"cursor\"\n":          {"cursor", ""},
		"harness = \"codex\"\n[repos.myrepo]\nharness = \"agy\"\n":          {"antigravity", ""},
	} {
		os.WriteFile(file, []byte(text), 0o644)
		cfg, err := config.Load(&git.Repo{Primary: t.TempDir(), Name: "myrepo"})
		if err != nil {
			t.Fatalf("%q: %v", text, err)
		}
		if cfg.Harness != want[0] || cfg.ReviewHarness != want[1] {
			t.Errorf("%q: harness %q, review %q, want %v", text, cfg.Harness, cfg.ReviewHarness, want)
		}
	}
	if k := (config.Config{Harness: "pi-coding-agent"}).Kind(); k != "pi" {
		t.Errorf("kind = %q", k)
	}
	o, err := parseArgs([]string{"--agent", "claude", "x"})
	if err != nil || o.harness != "claude-code" {
		t.Errorf("--agent claude: %q %v", o.harness, err)
	}
	if got := strings.Join(config.LoopConfig{Harness: "pi", Model: "anthropic/opus"}.AgentArgs(), " "); got != "--harness pi-coding-agent --model anthropic/opus" {
		t.Errorf("loop args = %q", got)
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
	r, _ := git.Find(wt)
	tg := &target{repo: r, cfg: config.Default(), path: wt, branch: "you/feat"}
	os.WriteFile(filepath.Join(wt, "b.txt"), []byte("b\n"), 0o644)
	run(wt, "add", "b.txt")
	run(wt, "commit", "-qm", "unpushed")
	os.WriteFile(filepath.Join(wt, "a.txt"), []byte("changed\n"), 0o644)
	os.WriteFile(filepath.Join(wt, "new.txt"), []byte("new\n"), 0o644)
	os.WriteFile(filepath.Join(wt, ".gitignore"), []byte("ignored.txt\n"), 0o644)
	os.WriteFile(filepath.Join(wt, "ignored.txt"), []byte("x\n"), 0o644)
	git.WriteIn(wt, destroyRequestFile, []byte("{}"), 0o644)
	before := changedFiles(tg)

	ref, err := saveWork(tg)
	if err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{"a.txt": "changed", "b.txt": "b", "new.txt": "new"} {
		if got, err := git.Run(primary, "show", ref+":"+file); err != nil || got != want {
			t.Errorf("%s in %s: %q %v", file, ref, got, err)
		}
	}
	for _, file := range []string{"ignored.txt", destroyRequestFile} {
		if _, err := git.Run(primary, "show", ref+":"+file); err == nil {
			t.Errorf("%s was saved", file)
		}
	}
	if _, err := git.Run(primary, "merge-base", "--is-ancestor", "you/feat", ref); err != nil {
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
	if _, err := git.Run(primary, "rev-parse", "--verify", old); err == nil {
		t.Error("old saved work was kept")
	}
	if _, err := git.Run(primary, "rev-parse", "--verify", ref); err != nil {
		t.Error("new saved work was deleted")
	}
}

// Values from a worktree's env file go into teardown shell commands.
func TestTeardownVarsInjection(t *testing.T) {
	primary, wt, _ := gitRepoWithOrigin(t)
	r, _ := git.Find(primary)
	cfg := config.Default()
	cfg.Ports = map[string]int{"PORT": 8000}
	os.WriteFile(filepath.Join(primary, ".env"), []byte("DB=main_db\n"), 0o644)
	os.WriteFile(filepath.Join(wt, ".env"), []byte(
		"HAGOS_SLOT=1; printf INJECTED #\nPORT=$(printf INJECTED)\nDB=\"x`printf INJECTED`\"\nNAME=myapp_wt1\n"), 0o644)
	vars := teardownVars(&target{repo: r, cfg: cfg, path: wt, branch: "you/feat"})
	out, err := exec.Command("sh", "-c", config.Expand("printf '%s\\n' db{n} {PORT} {env.DB} {env.NAME}", vars)).CombinedOutput()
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

// Symlinks checked in to a worktree must not lead Hagos' writes outside.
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
	r := &git.Repo{Primary: filepath.Join(dir, "primary")}
	if err := config.WriteFiles(r, config.Config{Files: map[string]string{"local.conf": "X\n"}}, wt, nil); err == nil {
		t.Error("writeFiles followed a link out of the worktree")
	}
	if err := config.WriteFiles(r, config.Config{Files: map[string]string{"up/outside": "X\n"}}, wt, nil); err == nil {
		t.Error("writeFiles followed a parent link out of the worktree")
	}
	if err := config.WriteFiles(r, config.Config{Files: map[string]string{"../outside": "X\n"}}, wt, nil); err == nil {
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
	os.WriteFile(filepath.Join(dir, "probe"), []byte("#!/bin/sh\ntouch "+config.ShellQuote(marker)+"\n"), 0o755)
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

// doctor warns about a repo config file that is not read, and about the
// name from before Hagos.
func TestDoctorRepoConfigNames(t *testing.T) {
	dir := t.TempDir()
	warns := func() int {
		d := &doctorReport{}
		d.checkRepoConfigNames(dir)
		return d.warns
	}
	if n := warns(); n != 0 {
		t.Errorf("no file: %d warnings", n)
	}
	os.WriteFile(filepath.Join(dir, ".hagos.toml"), []byte(""), 0o644)
	if n := warns(); n != 0 {
		t.Errorf("only .hagos.toml: %d warnings", n)
	}
	os.WriteFile(filepath.Join(dir, "hagos.toml"), []byte(""), 0o644)
	if n := warns(); n != 1 {
		t.Errorf("hagos.toml and .hagos.toml: %d warnings, want 1 (.hagos.toml is not read)", n)
	}
	os.Remove(filepath.Join(dir, "hagos.toml"))
	os.Remove(filepath.Join(dir, ".hagos.toml"))
	os.WriteFile(filepath.Join(dir, ".agentctl.toml"), []byte(""), 0o644)
	if n := warns(); n != 1 {
		t.Errorf("only .agentctl.toml: %d warnings, want 1 (the old name)", n)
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

	r, err := git.Find(repo)
	if err != nil {
		t.Fatal(err)
	}
	tg := &target{repo: r, cfg: config.Default(), path: r.Checkout, branch: "feat"}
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
	r, err := git.Find(wt)
	if err != nil {
		t.Fatal(err)
	}
	tg := &target{repo: r, path: r.Checkout, branch: r.Branch}
	ref := func() string { out, _ := git.Run(wt, "rev-parse", "--verify", "--quiet", diffBaseRef); return out }

	setDiffBase(tg, false)
	if ref() != "" {
		t.Errorf("made a ref without create")
	}
	setDiffBase(tg, true)
	if base := run(primary, "rev-parse", "main"); ref() != base {
		t.Errorf("base = %q, want main %q", ref(), base)
	}
	if _, err := git.Run(primary, "rev-parse", "--verify", "--quiet", diffBaseRef); err == nil {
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
	cfg := config.Default()
	for _, tt := range []struct {
		args              []string
		kind, id, repo    string
		notes, branchPart string
	}{
		{args: []string{"github", "30"}, kind: "github", id: "#30", branchPart: "gh-30"},
		{args: []string{"gh", "30", "only", "the", "API"}, kind: "github", id: "#30", notes: "only the API"},
		{args: []string{"github 30 keep it small"}, kind: "github", id: "#30", notes: "keep it small"}, // the phone app
		{args: []string{"GH\u00a0#30\ncheck:\n  - one\n  - two"}, kind: "github", id: "#30", notes: "check:\n  - one\n  - two"},
		{args: []string{"issue", "30", "check:\n\ta  b"}, kind: "github", id: "#30", notes: "check:\n\ta  b"},
		{args: []string{"issue", "30"}, kind: "github", id: "#30"},
		{args: []string{"issue-30"}, kind: "github", id: "#30"},
		{args: []string{"gh-30"}, kind: "github", id: "#30"},
		{args: []string{"GH30"}, kind: "github", id: "#30"},
		{args: []string{"#30", "and", "the", "docs"}, kind: "github", id: "#30", notes: "and the docs"},
		{args: []string{"30"}, kind: "github", id: "#30"},
		{args: []string{"kolonialno/navegante#1437"}, kind: "github", id: "kolonialno/navegante#1437", repo: "kolonialno/navegante"},
		{args: []string{"https://github.com/haplydev/hagos/issues/12"}, kind: "github", id: "haplydev/hagos#12", repo: "haplydev/hagos"},
		{args: []string{"https://github.com/haplydev/hagos/pull/12"}, kind: "link"}, // a PR is not an issue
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
	if p := gh.Prompt(config.Default(), nil, nil); !strings.Contains(p, "gh issue view 30 --comments -R o/r") {
		t.Errorf("prompt:\n%s", p)
	}
	if s := gh.Summary(); s != "GitHub o/r#30 Login fails on Safari" {
		t.Errorf("summary = %q", s)
	}
}

func TestGitHubOwners(t *testing.T) {
	dir := t.TempDir()
	repos := []config.KnownRepo{}
	for name, origin := range map[string]string{"navegante": "git@github.com:kolonialno/navegante.git", "other": "https://github.com/someone/navegante"} {
		p := filepath.Join(dir, name)
		_ = os.MkdirAll(p, 0o755)
		for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", origin}} {
			if out, err := exec.Command("git", append([]string{"-C", p}, args...)...).CombinedOutput(); err != nil {
				t.Fatalf("%v %s", err, out)
			}
		}
		repos = append(repos, config.KnownRepo{Name: name, Path: p})
	}
	if got := githubOwners(repos, "KolonialNO/navegante"); len(got) != 1 || got[0].Name != "navegante" {
		t.Errorf("githubOwners = %+v", got)
	}
}

// The same task has a one-line summary and a formatted prompt, even
// when the whole prompt would fit on a terminal line.
func TestMultilineTaskPrompt(t *testing.T) {
	dir := t.TempDir()
	a := &app{h: newPromptMux("idle")}
	const notes = "Check this example:\n\nif ready:\n    print('a  b')"
	for _, tc := range []struct{ prefix, summary string }{
		{"", "Check this example: if ready: print('a b')"},
		{"ENG-123 ", "ENG-123 Check this example: if ready: print('a b')"},
		{"github 30\n", "GitHub #30 Check this example: if ready: print('a b')"},
		{"https://example.com/\n", "https://example.com/ Check this example: if ready: print('a b')"},
	} {
		args, err := pluginStartArgs("test", pluginStart{Start: tc.prefix + notes}, "")
		if err != nil {
			t.Fatal(err)
		}
		o, err := parseArgs(args)
		if err != nil {
			t.Fatal(err)
		}
		cfg := config.Config{}
		task := parseTask(o.args, "", cfg)
		if got := task.Summary(); got != tc.summary {
			t.Errorf("summary = %q, want %q", got, tc.summary)
		}
		_, args, typed, err := a.agentStart("claude", nil, dir, "example", task.Prompt(cfg, nil, nil))
		if err != nil {
			t.Fatal(err)
		}
		path := regexp.MustCompile(`\.hagos/prompt-\S+\.md`).FindString(typed)
		if path == "" || strings.ContainsAny(typed, "\r\n\t") || !slices.Equal(args, []string{typed}) {
			t.Errorf("%q: expected the prompt file, got %q", tc.prefix, args)
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, path))
		if err != nil || !strings.HasSuffix(string(data), notes+"\n") {
			t.Errorf("%q: prompt file = %q, %v", tc.prefix, data, err)
		}
	}
}

func TestCannotSaveTaskPrompt(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".hagos"), []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &startMux{promptMux: newPromptMux("idle")}
	a := &app{h: h}
	for _, prompt := range []string{"a\nb", "a\tb", strings.Repeat("x", maxTypedPrompt+1)} {
		_, _, err := a.startAgentKind(dir, "claude", nil, "w1:p1", "example", prompt)
		if err == nil || !strings.Contains(err.Error(), "prompt") || h.args != nil {
			t.Fatalf("could not write the prompt file, got args %q, err %v", h.args, err)
		}
	}
	// Ordinary one-line prompts still work and keep the spaces in a literal.
	const short = "Find 'a  b'."
	if _, _, err := a.startAgentKind(dir, "claude", nil, "w1:p1", "example", short); err != nil || !slices.Equal(h.args, []string{short}) {
		t.Errorf("short prompt: args %q, err %v", h.args, err)
	}
}

// A long prompt typed into a shell that is not reading yet loses all past
// 1024 bytes, so it goes in a file and the agent gets a short line.
func TestLongPromptGoesInAFile(t *testing.T) {
	dir := t.TempDir()
	wt := filepath.Join(dir, "wt")
	_ = os.MkdirAll(wt, 0o755)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	a := &app{h: newPromptMux("idle")}

	_, args, typed, err := a.agentStart("claude", nil, wt, "eng-1", "Fix the bug.")
	if err != nil || len(args) != 1 || args[0] != "Fix the bug." || typed != "Fix the bug." {
		t.Errorf("a short prompt is typed as it is: %q, %v", args, err)
	}
	// Antigravity takes the prompt after -i.
	if _, args, _, err := a.agentStart("agy", nil, wt, "eng-1", "Fix the bug."); err != nil || strings.Join(args, " ") != "-i Fix the bug." {
		t.Errorf("agy: %q, %v", args, err)
	}
	// Codex gets its own arguments first (a Codex that knows the setting).
	if err := os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, args, _, err := a.agentStart("codex", []string{"--model", "gpt-6"}, wt, "eng-1", "Fix the bug."); err != nil || strings.Join(args, " ") != "-c tui.collapse_turn_details=false --model gpt-6 Fix the bug." {
		t.Errorf("codex: %q, %v", args, err)
	}
	long := strings.Repeat("Some context about ports and the review. ", 40)
	name, args, typed, err := a.agentStart("claude", []string{"--permission-mode", "acceptEdits"}, wt, "eng-1", long)
	if err != nil {
		t.Fatal(err)
	}
	if typed != args[len(args)-1] {
		t.Errorf("typed is the short line the agent gets: %q", typed)
	}
	m := regexp.MustCompile(`\.hagos/prompt-` + name + `-[0-9a-f]{8}\.md`).FindString(args[len(args)-1])
	if len(args) != 3 || len(args[2]) > 100 || m == "" {
		t.Fatalf("args = %q", args)
	}
	data, err := os.ReadFile(filepath.Join(wt, m))
	if err != nil || strings.TrimSpace(string(data)) != strings.TrimSpace(long) {
		t.Errorf("prompt file (line breaks kept): %q, %v", data, err)
	}
}

func TestConfigWhere(t *testing.T) {
	home := "/h/.config/hagos/config.toml"
	local := "/r/myapp/.hagos.toml"
	for _, c := range []struct {
		sources []string
		want    string
	}{
		{nil, "-"},
		{[]string{home}, "-"},
		{[]string{home, home + " [repos.myapp]"}, "home"},
		{[]string{home, local}, "local"},
		{[]string{home, home + " [repos.myapp]", local}, "home+local"},
		{[]string{home, "/r/myapp/hagos.toml"}, "local"},
		{[]string{home, "/r/myapp/.agentctl.toml"}, "local"},
	} {
		if got := configWhere(c.sources); got != c.want {
			t.Errorf("configWhere(%q) = %q, want %q", c.sources, got, c.want)
		}
	}
}

func TestPromptFileKeepsEachPrompt(t *testing.T) {
	dir := t.TempDir()
	first, err := promptFile(dir, "claude", "First task.")
	if err != nil {
		t.Fatal(err)
	}
	second, _ := promptFile(dir, "claude", "Second task.")
	if first == second {
		t.Fatalf("two prompts point at the same file: %q", first)
	}
	path := regexp.MustCompile(`\.hagos/\S+\.md`).FindString(first)
	if data, err := os.ReadFile(filepath.Join(dir, path)); err != nil || string(data) != "First task.\n" {
		t.Errorf("the first prompt's file changed: %q, %v", data, err)
	}
}

func TestSnapshotReviewKeepsTheSentReview(t *testing.T) {
	wt := t.TempDir()
	_ = os.MkdirAll(filepath.Join(wt, ".hagos"), 0o755)
	os.WriteFile(filepath.Join(wt, reviewFile), []byte("# Review of b\n\n## 1. First\n"), 0o644)
	first, err := snapshotReview(wt)
	if err != nil || !regexp.MustCompile(`^\.hagos/review-[0-9a-f]{8}\.md$`).MatchString(first) {
		t.Fatalf("snapshot = %q, %v", first, err)
	}
	if p := defaultFixPrompt(first); !strings.Contains(p, "The findings are in "+first+".") {
		t.Errorf("the fix prompt does not name the copy: %q", p)
	}
	if !strings.Contains(defaultFixPrompt(first), "update "+prFile) || !strings.Contains(defaultFeedbackPrompt, "update "+prFile) {
		t.Error("the fix and feedback prompts do not ask for a PR text that matches the change")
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
	run(lib, "worktree", "add", "-q", "-b", long, filepath.Join(lib, ".worktrees", config.Slugify(long, 60)))

	cfg := config.Default()
	cfg.ReposDirs = []string{root}
	a := &app{cfg: cfg}
	a.r, _ = git.Find(shop)
	wtRoot := cfg.WorktreeRoot(a.r)

	if got := a.freeBranch("you/fresh", wtRoot, true); got != "you/fresh" {
		t.Errorf("free name: %q", got)
	}
	// A fresh run always gets a unique string, also when the name is free,
	// and two runs get two names.
	f1, f2 := a.freeBranch("you/fresh", wtRoot, false), a.freeBranch("you/fresh", wtRoot, false)
	if !suffixed(f1, "you/fresh") || f1 == f2 {
		t.Errorf("fresh names: %q, %q", f1, f2)
	}
	if got := a.freeBranch(long, wtRoot, false); config.Slugify(got, 60) != got || !strings.HasPrefix(got, "hans-kristian-eng-1234") || !uniqueTail.MatchString(got) {
		t.Errorf("long fresh name: %q", got)
	}
	// Taken in lib, and origin has an old branch -2: skip both.
	if got := a.freeBranch("you/browser-test", wtRoot, true); got != "you/browser-test-3" {
		t.Errorf("taken in another repo: %q", got)
	}
	// A branch here without a worktree is reopened for issues, renamed for prompts.
	if got := a.freeBranch("you/old-work", wtRoot, true); got != "you/old-work" {
		t.Errorf("old branch (reopen): %q", got)
	}
	if got := a.freeBranch("you/old-work", wtRoot, false); !suffixed(got, "you/old-work") {
		t.Errorf("old branch (fresh): %q", got)
	}
	if got := a.freeBranch("you/remote-work", wtRoot, true); got != "you/remote-work" {
		t.Errorf("branch on origin (reopen): %q", got)
	}
	if got := a.freeBranch("you/remote-work", wtRoot, false); !suffixed(got, "you/remote-work") {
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
	run(shop, "worktree", "add", "-q", "-b", first, filepath.Join(wtRoot, config.Slugify(first[4:], 60)))
	if got := a.freeBranch("you/browser-test", wtRoot, true); got != first {
		t.Errorf("second run (reopen): %q, want %q", got, first)
	}
	if got := a.freeBranch("you/browser-test", wtRoot, false); !suffixed(got, "you/browser-test") {
		t.Errorf("second run (fresh): %q, want a unique suffix", got)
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

func suffixed(got, base string) bool {
	return strings.HasPrefix(got, base+"-") && len(got) == len(base)+5 && uniqueTail.MatchString(got)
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

	r, err := git.Find(repo)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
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

	// Running the same prompt twice sequentially makes two distinct worktrees,
	// each with a unique string on the name.
	seen := map[string]bool{}
	for range 2 {
		_, err := launch(false, "fix the flaky test")
		if !errors.Is(err, stop) {
			t.Fatalf("launch: %v", err)
		}
		m := regexp.MustCompile(`hagos destroy (fix-the-flaky-test-[a-z]{2}[0-9]{2})`).FindStringSubmatch(err.Error())
		if m == nil {
			t.Fatalf("error after worktree creation missing destroy hint: %v", err)
		}
		want := "you/" + m[1]
		if seen[want] {
			t.Fatalf("name %s used twice", want)
		}
		seen[want] = true
		if wt := r.FindWorktree(want); wt == nil || !config.DirExists(wt.Path) {
			t.Fatalf("expected worktree for %s", want)
		}
	}
	// Dry run shows a new name instead of reopening.
	if out, err := launch(true, "fix the flaky test"); err != nil || !regexp.MustCompile(`you/fix-the-flaky-test-[a-z]{2}[0-9]{2} `).MatchString(out) {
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
	wts, _ := r.Worktrees()
	count := 0
	for _, wt := range wts {
		if regexp.MustCompile(`/same-concurrent-prompt-[a-z]{2}[0-9]{2}$`).MatchString(wt.Path) && config.DirExists(wt.Path) {
			count++
		}
	}
	if count != n {
		t.Errorf("concurrent worktrees = %d, want %d", count, n)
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

// Every harness hook in package main pairs its logs and reply callbacks.
func TestHarnessHooksTable(t *testing.T) {
	for _, h := range harness.All() {
		hooks := hooksFor(h.Kind)
		if (hooks.logs == nil) != (hooks.reply == nil) {
			t.Errorf("%s: logs and reply go together", h.Name)
		}
		// Tier 1 promises cost and last_reply from the session logs.
		if h.Tier == harness.Tier1 && hooks.logs == nil {
			t.Errorf("%s is tier 1, but Hagos reads no logs of it", h.Name)
		}
	}
}

func TestSkillPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	os.MkdirAll(filepath.Join(home, ".pi", "agent"), 0o755)
	got := strings.Join(skillPaths(), "\n")
	for _, want := range []string{".claude/skills/hagos/SKILL.md", ".pi/agent/skills/hagos/SKILL.md"} {
		if !strings.Contains(got, filepath.Join(home, want)) {
			t.Errorf("no %s in\n%s", want, got)
		}
	}
	if strings.Contains(got, ".codex") {
		t.Errorf("codex is not set up, but got\n%s", got)
	}
}

// pi gets the Hagos extension (/destroy) once it is set up; harnesses
// without extensions get none, and a second run changes nothing.
func TestEnsureExtension(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if got := extensionPaths(); len(got) != 0 {
		t.Errorf("pi is not set up, but got %v", got)
	}
	os.MkdirAll(filepath.Join(home, ".pi", "agent"), 0o755)
	os.MkdirAll(filepath.Join(home, ".codex"), 0o755)
	want := filepath.Join(home, ".pi", "agent", "extensions", "hagos.ts")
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
	r := &git.Repo{Primary: primary}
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
	if _, err := git.Run(primary, "rev-parse", "--verify", "--quiet", "refs/heads/you/feat"); err != nil {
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

func TestIgnoredKeysQuotesControlCharacters(t *testing.T) {
	got := ignoredKeys([]string{"auto_new", "repos.app.x", "evil\x1b[2J"})
	if !strings.Contains(got, ": auto_new, repos.app.x, \"evil\\x1b[2J\"") || strings.Contains(got, "\x1b") {
		t.Errorf("ignoredKeys = %q", got)
	}
}

// A missing reviewer fails doctor only when reviews start by themselves;
// else hagos review is all that needs it, a warning (#180).
func TestDoctorReviewHarness(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\necho '2.1.0 (Claude Code)'\n"), 0o755)
	t.Setenv("PATH", dir)
	t.Setenv("HOME", t.TempDir())
	cfg := config.Config{Harness: "claude-code", ReviewHarness: "codex"}

	d := &doctorReport{}
	var kinds []string
	out := captureStdout(t, func() { kinds = d.checkHarnesses(cfg) })
	if d.fails != 0 || !strings.Contains(out, "hagos review uses it") || !slices.Equal(kinds, []string{"claude"}) {
		t.Errorf("auto_review off: fails %d, kinds %v\n%s", d.fails, kinds, out)
	}

	cfg.AutoReview = true
	d = &doctorReport{}
	out = captureStdout(t, func() { kinds = d.checkHarnesses(cfg) })
	if d.fails != 1 || !slices.Equal(kinds, []string{"claude", "codex"}) {
		t.Errorf("auto_review on: fails %d, kinds %v\n%s", d.fails, kinds, out)
	}
}

// A long name that ends in a 4-letter word is cut as before; only the
// unique suffix is kept.
func TestAgentBaseNameKeepsOnlyUniqueSuffix(t *testing.T) {
	word := agentBaseName("hans-kristian-eng-1234-fix-the-checkout-flow-when-the-cart-page")
	if word != "hans-kristian-eng-1234-fix" {
		t.Errorf("a word was kept as a suffix: %q", word)
	}
	a := agentBaseName("two-equal-prompts-started-from-the-ab12")
	if !strings.HasSuffix(a, "-ab12") || len(a) > 28 {
		t.Errorf("unique suffix lost: %q", a)
	}
}
