package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/git"
)

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "hagos-config-test-state")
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
	os.Setenv("XDG_STATE_HOME", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func TestConfigLayers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "hagos"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(home, "hagos", name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(HubConfigFile, "default_machine = \"hetzner\"\npush_url = \"https://ntfy.sh/hub\"\n[machines.vm-1]\ngroup = \"hetzner\"\naccount = \"personal\"\nmax_agents = 6\n[repos.myrepo]\naccount = \"work\"\n")
	write("config.toml", `
branch_prefix = "you/"
[ports]
GLOBAL_PORT = 1
[repos.myrepo]
port_stride = 1
setup = ["make setup"]
[repos.myrepo.ports]
PORT = 3000
`)
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, ".hagos.toml"), []byte("auto_ship = \"draft\"\n[ports]\nEXTRA = 4000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(&git.Repo{Primary: repo, Checkout: repo, Name: "myrepo"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BranchPrefix != "you/" || cfg.DefaultMachine != "hetzner" || cfg.Account != "work" {
		t.Errorf("layering: %+v", cfg)
	}
	if cfg.PortStride != 1 || cfg.AutoShip != "draft" || cfg.ShipCommand() != "hagos ship --draft" {
		t.Errorf("repo/local layer: stride=%d ship=%q", cfg.PortStride, cfg.AutoShip)
	}
	if cfg.Ports["GLOBAL_PORT"] != 1 || cfg.Ports["PORT"] != 3000 || cfg.Ports["EXTRA"] != 4000 || !cfg.PortsSet {
		t.Errorf("merged ports: %v set=%v", cfg.Ports, cfg.PortsSet)
	}
	if out := Format(cfg); !strings.Contains(out, "auto_ship = \"draft\"\n") || strings.Contains(out, "mise") || strings.Contains(out, "pull_on_merge") || strings.Contains(out, "auto_review_fixes") {
		t.Errorf("Format (mise, pull_on_merge and auto_review_fixes are on, so not shown):\n%s", out)
	}
	cfg.Mise, cfg.PullOnMerge, cfg.AutoCheckFixes = false, false, false
	if out := Format(cfg); !strings.Contains(out, "mise = false\n") || !strings.Contains(out, "pull_on_merge = false\n") || !strings.Contains(out, "auto_review_fixes = false\n") {
		t.Errorf("Format with mise, pull_on_merge and auto_review_fixes = false:\n%s", out)
	}
}

// hagos.toml wins over .hagos.toml when a repo has both; .hagos.toml alone
// is still read. Messages name the file that is read.
func TestRepoConfigNames(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	repo := t.TempDir()
	r := &git.Repo{Primary: repo, Checkout: repo, Name: "myrepo"}
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A folder called hagos.toml is not a config file.
	if err := os.Mkdir(filepath.Join(repo, "hagos.toml"), 0o755); err != nil {
		t.Fatal(err)
	}
	if cfg, err := Load(r); err != nil || len(cfg.Sources) != 0 {
		t.Errorf("only a hagos.toml folder: %v %v", cfg.Sources, err)
	}
	write(".hagos.toml", "branch_prefix = \"dot/\"\n")
	cfg, err := Load(r)
	if err != nil || cfg.BranchPrefix != "dot/" {
		t.Errorf("a hagos.toml folder and .hagos.toml: %q %v", cfg.BranchPrefix, err)
	}
	os.Remove(filepath.Join(repo, "hagos.toml"))
	cfg, err = Load(r)
	if err != nil || cfg.BranchPrefix != "dot/" || !slices.Contains(cfg.Sources, filepath.Join(repo, ".hagos.toml")) {
		t.Errorf("only .hagos.toml: %q %v %v", cfg.BranchPrefix, cfg.Sources, err)
	}
	write("hagos.toml", "branch_prefix = \"plain/\"\n")
	cfg, err = Load(r)
	if err != nil || cfg.BranchPrefix != "plain/" || slices.Contains(cfg.Sources, filepath.Join(repo, ".hagos.toml")) {
		t.Errorf("both: %q %v %v, want hagos.toml only", cfg.BranchPrefix, cfg.Sources, err)
	}
	// .hagos.toml is not read at all, so an error in it does not count.
	write(".hagos.toml", "not toml\n")
	if _, err := Load(r); err != nil {
		t.Errorf("a broken .hagos.toml next to hagos.toml: %v", err)
	}
	write("hagos.toml", "[plugins.x]\ncommand = \"/bin/sh\"\n")
	if _, err := Load(r); err == nil || !strings.Contains(err.Error(), "not in hagos.toml") {
		t.Errorf("message names hagos.toml: %v", err)
	}
	os.Remove(filepath.Join(repo, "hagos.toml"))
	write(".hagos.toml", "[plugins.x]\ncommand = \"/bin/sh\"\n")
	if _, err := Load(r); err == nil || !strings.Contains(err.Error(), "not in .hagos.toml") {
		t.Errorf("message names .hagos.toml: %v", err)
	}
	write("hagos.toml", "autonomy = \"local\"\n")
	if cfg, err := Load(r); err != nil || cfg.AutonomyFrom != "hagos.toml" {
		t.Errorf("AutonomyFrom = %q, %v", cfg.AutonomyFrom, err)
	}
	// A hagos.toml that cannot be read is an error, not a reason to read
	// .hagos.toml instead.
	if os.Getuid() != 0 {
		os.Chmod(filepath.Join(repo, "hagos.toml"), 0)
		if _, err := Load(r); err == nil || !strings.Contains(err.Error(), "hagos.toml") {
			t.Errorf("unreadable hagos.toml: %v", err)
		}
	}
}

func TestConfigValidationErrors(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	_ = os.MkdirAll(filepath.Join(home, "hagos"), 0o755)
	repo := t.TempDir()
	for _, bad := range []string{
		"unknown_key = 1\n",
		"auto_ship = \"yes\"\n",
		"[digest]\nat = [\"07:00\"]\n",
		"[plugins.slack]\non = true\n",
	} {
		_ = os.WriteFile(filepath.Join(repo, ".hagos.toml"), []byte(bad), 0o644)
		if _, err := Load(&git.Repo{Primary: repo, Checkout: repo, Name: "myrepo"}); err == nil {
			t.Errorf("expected error for %q", bad)
		}
	}
}

// The old names went in #146: each is an unknown key, and the error says
// what it is now. hub.toml skips them like any key it does not know.
func TestRemovedNames(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "hagos"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(path, text string) {
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	own, hub := filepath.Join(home, "hagos", "config.toml"), filepath.Join(home, "hagos", HubConfigFile)
	repo := t.TempDir()
	local := filepath.Join(repo, ".hagos.toml")
	r := &git.Repo{Primary: repo, Checkout: repo, Name: "myrepo"}
	for _, tc := range []struct{ file, text, want string }{
		{own, "agent = \"codex\"\n", `unknown key "agent" (it is harness now)`},
		{own, "review_agent = \"codex\"\n", `unknown key "review_agent" (it is review_harness now)`},
		{own, "pr_feedback = true\n", `unknown key "pr_feedback" (it is auto_pr_feedback now)`},
		{own, "push_url = \"https://ntfy.sh/x\"\n", `unknown key "push_url" (it is topic_url in [plugins.ntfy] now)`},
		{own, "[digest]\nat = [\"07:00\"]\n", `unknown key "digest" (it is [plugins.digest] now)`},
		{own, "[repos.myrepo]\npr_feedback = true\n", `repos.myrepo: unknown key "pr_feedback"`},
		{own, "[repos.myrepo.loops.x]\nprompt = \"x\"\nagent = \"codex\"\n", `unknown key "agent" (it is harness now)`},
		{local, "pr_feedback = true\n", `unknown key "pr_feedback" (it is auto_pr_feedback now)`},
		{local, "[digest]\n", `unknown key "digest"`},
	} {
		write(own, "")
		write(local, "")
		write(tc.file, tc.text)
		if _, err := Load(r); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s %q: err = %v, want %q", filepath.Base(tc.file), tc.text, err, tc.want)
		}
	}
	// A loop's prompt file with agent in its defaults.
	write(local, "")
	write(filepath.Join(repo, "x.md"), "+++\nagent = \"codex\"\n+++\nlook\n")
	write(own, "[repos.myrepo.loops.x]\nprompt_file = "+TOMLString(filepath.Join(repo, "x.md"))+"\n")
	if cfg, err := Load(r); err != nil || !strings.Contains(cfg.Loops["x"].Problem(), `unknown key "agent" (it is harness now)`) {
		t.Errorf("agent in a prompt file: %v, problem %q", err, cfg.Loops["x"].Problem())
	}

	write(own, "")
	write(hub, "agent = \"codex\"\npush_url = \"x\"\n[digest]\n[repos.myrepo]\npr_feedback = true\n")
	cfg, err := Load(r)
	if err != nil {
		t.Fatalf("hub.toml with old names: %v", err)
	}
	if want := []string{"agent", "digest", "push_url", "repos.myrepo.pr_feedback"}; !reflect.DeepEqual(cfg.Ignored, want) || cfg.Harness != "claude-code" || cfg.AutoPRFeedback || cfg.Plugins != nil {
		t.Errorf("hub.toml: Ignored %q, harness %q, feedback %v, plugins %v", cfg.Ignored, cfg.Harness, cfg.AutoPRFeedback, cfg.Plugins)
	}
}

// A hub with a newer Hagos may write keys this one does not know into
// hub.toml. They are skipped and listed, so the machine keeps working. In the
// machine's own files they are still an error.
func TestHubConfigSkipsUnknownKeys(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "hagos"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(home, "hagos", name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(HubConfigFile, `
default_machine = "vm-1"
new_top = true
[repos.myrepo]
dev = "make dev"
new_repo_key = "x"
[repos.myrepo.loops.nightly]
every = "24h"
prompt = "look around"
new_loop_key = 2
[repos.other]
other_key = 1
`)
	repo := t.TempDir()
	cfg, err := Load(&git.Repo{Primary: repo, Checkout: repo, Name: "myrepo"})
	if err != nil {
		t.Fatalf("hub.toml with unknown keys: %v", err)
	}
	want := []string{"new_top", "repos.myrepo.loops.nightly.new_loop_key", "repos.myrepo.new_repo_key"}
	if !reflect.DeepEqual(cfg.Ignored, want) {
		t.Errorf("Ignored = %q, want %q", cfg.Ignored, want)
	}
	if cfg.DefaultMachine != "vm-1" || cfg.Dev != "make dev" || cfg.Loops["nightly"].Every != "24h" {
		t.Errorf("the known keys are not applied: %+v", cfg)
	}
	// The key may limit the loop, so the loop does not run without it.
	if p := cfg.Loops["nightly"].Problem(); !strings.Contains(p, "new_loop_key") {
		t.Errorf("Problem() = %q, want it to name new_loop_key", p)
	}
	if cfg, err := Load(&git.Repo{}); err != nil || !reflect.DeepEqual(cfg.Ignored, []string{"new_top"}) {
		t.Errorf("outside a repo: Ignored = %q, err = %v", cfg.Ignored, err)
	}

	// The machine's own config.toml is checked as before.
	for _, bad := range []string{
		"new_top = true\n",
		"[repos.myrepo]\nnew_repo_key = 1\n",
		"[repos.myrepo.loops.nightly]\nnew_loop_key = 2\n",
	} {
		write("config.toml", bad)
		if _, err := Load(&git.Repo{Primary: repo, Checkout: repo, Name: "myrepo"}); err == nil || !strings.Contains(err.Error(), "unknown key") {
			t.Errorf("config.toml %q: err = %v, want unknown key", bad, err)
		}
	}
	// And a broken value in hub.toml is still an error: only keys are skipped.
	write("config.toml", "")
	write(HubConfigFile, "auto_ship = \"yes\"\nnew_top = 1\n")
	if _, err := Load(&git.Repo{}); err == nil {
		t.Error("auto_ship = \"yes\" in hub.toml loads")
	}
}

// A loop key from hub.toml may hold control characters: Problem() quotes it
// before it reaches loop list or the watch log.
func TestSkippedLoopKeyIsQuoted(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "hagos"), 0o755); err != nil {
		t.Fatal(err)
	}
	text := "[repos.myrepo.loops.nightly]\nevery = \"24h\"\nprompt = \"x\"\n\"evil\\u001b[2J\" = 1\n"
	if err := os.WriteFile(filepath.Join(home, "hagos", HubConfigFile), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(&git.Repo{Name: "myrepo"})
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Loops["nightly"].Problem()
	if !strings.Contains(p, `"evil\x1b[2J"`) || strings.Contains(p, "\x1b") {
		t.Errorf("Problem() = %q", p)
	}
}

func TestParseSettingAndWorktreeLayer(t *testing.T) {
	vals := map[string]any{}
	for _, arg := range []string{
		"auto_review=false", "auto_review_rounds=2", `auto_ship="draft"`,
		`pr_feedback_bots=["coderabbitai"]`, "review_harness=codex", "copy=[]",
		`env.A="x=y"`, "env.B='1'", "base=origin/main",
	} {
		if err := ParseSetting(arg, vals); err != nil {
			t.Fatalf("ParseSetting(%q): %v", arg, err)
		}
	}
	want := map[string]any{
		"auto_review": false, "auto_review_rounds": int64(2), "auto_ship": "draft",
		"pr_feedback_bots": []any{"coderabbitai"}, "review_harness": "codex", "copy": []any{},
		"env": map[string]any{"A": "x=y", "B": "1"}, "base": "origin/main",
	}
	if !reflect.DeepEqual(vals, want) {
		t.Errorf("vals = %#v\nwant  %#v", vals, want)
	}
	for _, bad := range []string{"auto_review", "=x", "Auto=1", "copy=[", "env.A=two words", "base=", "auto_review=false\nplugins.x.on=true"} {
		if err := ParseSetting(bad, map[string]any{}); err == nil {
			t.Errorf("ParseSetting(%q) succeeded, want error", bad)
		}
	}

	// Per-worktree refusal for machine/home-only keys
	cfg := Default()
	if err := cfg.ApplyWorktree("proxy_port = 8080\n"); err == nil || !strings.Contains(err.Error(), "proxy_port belongs in the home config") {
		t.Errorf("proxy_port in worktree: %v", err)
	}

	// Linked worktree layer roundtrip and broken-file error
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	primary := t.TempDir()
	wt := t.TempDir()
	if _, err := SaveWorktreeSettings(wt, map[string]any{"auto_review": false, "auto_review_rounds": int64(3)}); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(&git.Repo{Primary: primary, Checkout: wt, Name: "myrepo"})
	if err != nil {
		t.Fatal(err)
	}
	if loaded.AutoReview || loaded.AutoRounds != 3 {
		t.Errorf("worktree layer not applied: %+v", loaded)
	}
	// Broken worktree config returns repo's base config + WorktreeConfigError
	if err := os.WriteFile(WorktreeConfigFile(wt), []byte("not = [valid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base, err := Load(&git.Repo{Primary: primary, Checkout: wt, Name: "myrepo"})
	if !IsWorktreeConfigError(err) {
		t.Fatalf("want WorktreeConfigError, got %v", err)
	}
	if base.AutoRounds != Default().AutoRounds {
		t.Errorf("base fallback not restored: %+v", base)
	}
	if err := ForgetSettings(wt); err != nil {
		t.Fatal(err)
	}
}

func TestLoopConfigScheduleAndValidation(t *testing.T) {
	now := time.Date(2026, 10, 24, 10, 30, 0, 0, time.Local)
	every := LoopConfig{Every: "2h", Backoff: true}
	for nothing, want := range []time.Duration{2, 4, 8, 16, 16} {
		if got := every.Next(now, nothing).Sub(now); got != want*time.Hour {
			t.Errorf("backoff after %d nothing: %s, want %dh", nothing, got, want)
		}
	}
	at := LoopConfig{At: []string{"09:00", "14:00"}}
	if got := at.Next(now, 0); !got.Equal(time.Date(2026, 10, 24, 14, 0, 0, 0, time.Local)) {
		t.Errorf("at same day: %s", got)
	}
	if got := at.Next(time.Date(2026, 10, 24, 14, 0, 0, 0, time.Local), 0); !got.Equal(time.Date(2026, 10, 25, 9, 0, 0, 0, time.Local)) {
		t.Errorf("at next day: %s", got)
	}
}

func TestKnownRepos(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"github.com/org/myapp", "github.com/org/myapp-admin", "github.com/me/tool"} {
		_ = os.MkdirAll(filepath.Join(root, p, ".git"), 0o755)
	}
	_ = os.MkdirAll(filepath.Join(root, "github.com/org/myapp/.worktrees/x"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "github.com/org/myapp/.worktrees/x/.git"), []byte("gitdir: ..."), 0o644)
	cfg := Default()
	cfg.ReposDirs = []string{root}
	repos := KnownRepos(cfg)
	var names []string
	for _, kr := range repos {
		names = append(names, kr.Name)
	}
	if want := []string{"myapp", "myapp-admin", "tool"}; !reflect.DeepEqual(names, want) {
		t.Errorf("KnownRepos = %v, want %v", names, want)
	}
}

func TestTOMLTableEditing(t *testing.T) {
	text := "# top\nbranch_prefix = \"me/\"\n\n[repos.a]\n# comment\ndev = \"npm run dev\"\n\n[repos.a.files]\n\"x\" = '''\n[repos.b]\nnot a header\n'''\n\n[repos.b]\ndev = \"go run .\"\n"
	if got := SectionNames(text); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("SectionNames = %v", got)
	}
	removed := RemoveSection(text, "a")
	if strings.Contains(removed, "npm run dev") || !strings.Contains(removed, "[repos.b]") {
		t.Errorf("RemoveSection:\n%s", removed)
	}
	if err := ValidTOML(removed); err != nil {
		t.Errorf("RemoveSection invalid TOML: %v", err)
	}
}

// autonomy: the home config sets it, a repo's section can raise it, and the
// repo's own .hagos.toml and -c can only lower it.
func TestAutonomyLayers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	_ = os.MkdirAll(filepath.Join(home, "hagos"), 0o755)
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(home, "hagos", "config.toml"), "autonomy = \"draft\"\n[repos.app]\nautonomy = \"pr\"\n")
	repo := t.TempDir()
	load := func(name string) Config {
		t.Helper()
		cfg, err := Load(&git.Repo{Primary: repo, Checkout: repo, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	if cfg := load("other"); cfg.AutonomyLevel() != "draft" || cfg.AutonomyFrom != "config.toml" {
		t.Errorf("top level: %q from %q", cfg.AutonomyLevel(), cfg.AutonomyFrom)
	}
	if cfg := load("app"); cfg.AutonomyLevel() != "pr" || cfg.AutonomyFrom != "config.toml [repos.app]" {
		t.Errorf("repo section: %q from %q", cfg.AutonomyLevel(), cfg.AutonomyFrom)
	}

	write(filepath.Join(repo, ".hagos.toml"), "autonomy = \"automerge\"\n")
	cfg := load("app")
	if cfg.AutonomyLevel() != "pr" || len(cfg.AutonomyRaise) != 1 || !strings.Contains(cfg.AutonomyLine(), ".hagos.toml asks for automerge") {
		t.Errorf(".hagos.toml raised it: %q %v", cfg.AutonomyLevel(), cfg.AutonomyRaise)
	}
	write(filepath.Join(repo, ".hagos.toml"), "autonomy = \"local\"\n")
	if cfg := load("app"); cfg.AutonomyLevel() != "local" || cfg.AutonomyFrom != ".hagos.toml" {
		t.Errorf(".hagos.toml did not lower it: %q from %q", cfg.AutonomyLevel(), cfg.AutonomyFrom)
	}

	os.Remove(filepath.Join(repo, ".hagos.toml"))
	cfg = load("app")
	if err := cfg.ApplyWorktree("autonomy = \"automerge\"\n"); err != nil || cfg.AutonomyLevel() != "pr" {
		t.Errorf("-c raised it: %q, %v", cfg.AutonomyLevel(), err)
	}
	if err := cfg.ApplyWorktree("autonomy = \"draft\"\n"); err != nil || cfg.AutonomyLevel() != "draft" || cfg.AutonomyFrom != "-c" {
		t.Errorf("-c did not lower it: %q, %v", cfg.AutonomyLevel(), err)
	}

	// Without autonomy, nothing changes: the default is the top.
	os.Remove(filepath.Join(home, "hagos", "config.toml"))
	if cfg := load("app"); cfg.AutonomyLevel() != "automerge" || cfg.Autonomy != "" || !strings.HasPrefix(cfg.AutonomyLine(), "automerge (from the default)") {
		t.Errorf("default: %q, line %q", cfg.AutonomyLevel(), cfg.AutonomyLine())
	}
	for _, bad := range []string{"autonomy = \"yolo\"\n", "autonomy = \"\"\n", "autonomy = 3\n"} {
		write(filepath.Join(repo, ".hagos.toml"), bad)
		if _, err := Load(&git.Repo{Primary: repo, Checkout: repo, Name: "app"}); err == nil || !strings.Contains(err.Error(), "autonomy") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// Each level caps shipping, merging, PR feedback and check fixes.
func TestAutonomyCaps(t *testing.T) {
	type want struct{ ship, draftShip, merge, feedback string }
	cases := map[string]want{
		"":          {"hagos ship", "hagos ship --draft", "on", "on"},
		"automerge": {"hagos ship", "hagos ship --draft", "on", "on"},
		"pr":        {"hagos ship", "hagos ship --draft", "off", "on"},
		"draft":     {"hagos ship --draft", "hagos ship --draft", "off", "off"},
		"local":     {"", "", "off", "off"},
	}
	onOff := func(b bool) string {
		if b {
			return "on"
		}
		return "off"
	}
	for level, w := range cases {
		cfg := Config{Autonomy: level, AutoShip: "true", AutoMerge: true, AutoPRFeedback: true, AutoFixChecks: true, AutoFixMain: true}
		if onOff(cfg.FixChecksOn()) != w.feedback {
			t.Errorf("autonomy %q: check fixes should be %s", level, w.feedback)
		}
		if onOff(cfg.FixMainOn()) != w.feedback {
			t.Errorf("autonomy %q: fixes of the default branch should be %s", level, w.feedback)
		}
		draft := cfg
		draft.AutoShip = "draft"
		got := want{cfg.ShipCommand(), draft.ShipCommand(), onOff(cfg.AutoMergeOn()), onOff(cfg.PRFeedbackOn())}
		if got != w {
			t.Errorf("autonomy %q: got %+v, want %+v", level, got, w)
		}
		if over := cfg.OverAutonomy(); (level == "" || level == "automerge") != (len(over) == 0) {
			t.Errorf("autonomy %q: over = %v", level, over)
		}
	}
	cfg := Config{Autonomy: "local", AutoShip: "false", Loops: map[string]LoopConfig{"nightly": {Ship: "draft"}}}
	if over := cfg.OverAutonomy(); len(over) != 1 || !strings.Contains(over[0], "loop nightly: ship = draft works as false") {
		t.Errorf("over = %v", over)
	}
	if l := (LoopConfig{}); l.FreeAtFor(cfg.CapShip(l.ShipMode())) != "idle" || l.FreeAtMode() != "pr" {
		t.Errorf("free_at under local: %q", l.FreeAtFor(cfg.CapShip(l.ShipMode())))
	}
	// Nothing to cap.
	if over := (Config{Autonomy: "local"}).OverAutonomy(); len(over) != 0 {
		t.Errorf("nothing set: %v", over)
	}
}

// What interactive shells print without a terminal (launchd, systemd, CI)
// is not the output of the command they run.
func TestShellNoise(t *testing.T) {
	in := "zsh: can't change option: zle\n" +
		"bash: cannot set terminal process group (-1): Inappropriate ioctl for device\n" +
		"bash: no job control in this shell\n" +
		"gh: not logged in\n" +
		"echo 0 | grep -qv '^0$': 0: can't access tty; job control turned off"
	if got := ShellNoise.ReplaceAllString(in, ""); got != "gh: not logged in\n" {
		t.Errorf("ShellNoise left %q", got)
	}
}

// Only you choose what an agent's PR must pass: not the repo's file, which it
// can change, and not a worktree's own settings.
func TestOwnMergeRuleIsYours(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	dir := filepath.Join(home, ".config", "hagos")
	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "repos"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	load := func() (Config, error) { return Load(&git.Repo{Name: "app", Primary: repo, Checkout: repo}) }

	write(filepath.Join(dir, "config.toml"), "merge_command = \"make check\"\n")
	write(filepath.Join(dir, "repos", "app.toml"), "merge_checks = [\"reviewplease\"]\nmerge_command = \" \"\n")
	cfg, err := load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.MergeChecks) != 1 || cfg.MergeCommand != "" || !cfg.OwnMergeRule() {
		t.Errorf("checks %q, command %q: want the repo's own, with the command off", cfg.MergeChecks, cfg.MergeCommand)
	}

	for _, line := range []string{"merge_command = \"true\"", "merge_checks = []"} {
		key, _, _ := strings.Cut(line, " ")
		if err := cfg.ApplyWorktree(line + "\n"); err == nil || !strings.Contains(err.Error(), key+" belongs in the home config") {
			t.Errorf("-c %s: %v", line, err)
		}
		write(filepath.Join(repo, "hagos.toml"), line+"\n")
		if _, err := load(); err == nil || !strings.Contains(err.Error(), key+" belongs in the home config") {
			t.Errorf("hagos.toml with %s: %v", line, err)
		}
	}
	os.Remove(filepath.Join(repo, "hagos.toml"))

	write(filepath.Join(dir, "config.toml"), "merge_checks = [\"\"]\n")
	os.Remove(filepath.Join(dir, "repos", "app.toml"))
	if _, err := load(); err == nil || !strings.Contains(err.Error(), "merge_checks: a check has no name") {
		t.Errorf("a check without a name: %v", err)
	}
}

func TestGitHubAppOnlyOnHub(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const settings = "[github_app]\nid = 17\nslug = \"my-app\"\n"
	home := filepath.Join(ConfigHome(), "config.toml")
	write(filepath.Join(ConfigHome(), HubConfigFile), settings)
	if cfg, err := Load(nil); err != nil || cfg.GitHubApp.ID != 0 {
		t.Fatalf("imported hub settings: %+v, %v", cfg.GitHubApp, err)
	}

	write(home, settings)
	cfg, err := Load(nil)
	if err != nil || cfg.GitHubApp.ID != 17 || cfg.GitHubApp.Slug != "my-app" ||
		cfg.GitHubApp.KeyFile != filepath.Join(ConfigHome(), "github-apps", "my-app.pem") || !strings.Contains(Format(cfg), settings) {
		t.Fatalf("home: %+v, %v", cfg.GitHubApp, err)
	}
	if text, err := ExportText(settings, nil); err != nil || strings.Contains(text, "github_app") {
		t.Fatalf("exported App: %q, %v", text, err)
	}
	if err := cfg.ApplyWorktree(settings); err == nil {
		t.Error("worktree chose the App")
	}

	for _, bad := range []string{"[github_app]", "github_app = 1", settings + "private_key = 'secret'", "github_app = { id = -1, slug = 'app' }",
		"github_app = { id = 1, slug = '../app' }", strings.Replace(settings, "github_app", "repos.app.github_app", 1)} {
		write(home, bad)
		if _, err := Load(nil); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("bad home settings %q: %v", bad, err)
		}
	}

	write(home, "")
	repo := &git.Repo{Name: "app", Primary: t.TempDir()}
	write(filepath.Join(repo.Primary, "hagos.toml"), settings)
	if _, err := Load(repo); err == nil || !strings.Contains(err.Error(), "github_app") {
		t.Errorf("repo chose the App: %v", err)
	}
	write(RepoFile("other"), settings)
	if _, err := Load(nil); err == nil || !strings.Contains(err.Error(), "github_app") {
		t.Errorf("repo file chose the App: %v", err)
	}
}
