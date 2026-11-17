package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSplitAt(t *testing.T) {
	tests := []struct{ in, name, machine string }{
		{"eng-123@vm-1", "eng-123", "vm-1"},
		{"myapp/eng-123@vm-1", "myapp/eng-123", "vm-1"},
		{"eng-123", "eng-123", ""},
		{"@vm-1", "@vm-1", ""},
		{"eng-123@", "eng-123@", ""},
		{"mail bob@example.com", "mail bob@example.com", ""},
		{"https://x@y.com/a", "https://x@y.com/a", ""},
	}
	for _, tt := range tests {
		if n, m := splitAt(tt.in); n != tt.name || m != tt.machine {
			t.Errorf("splitAt(%q) = %q, %q; want %q, %q", tt.in, n, m, tt.name, tt.machine)
		}
	}
}

func TestForwardArgs(t *testing.T) {
	got := forwardArgs([]string{"--on", "vm-1", "ship", "eng-1@vm-1", "--draft", "--session=x", "--", "--on", "a@b"}, "eng-1")
	want := []string{"ship", "eng-1", "--draft", "--", "--on", "a@b"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("forwardArgs = %q, want %q", got, want)
	}
}

func TestSSHHost(t *testing.T) {
	for in, want := range map[string][2]string{
		"workbox":                   {"workbox", ""},
		"me@host":                   {"me@host", ""},
		"ssh://me@server:2222":      {"me@server", "2222"},
		"ssh://server":              {"server", ""},
		"ssh://me@[2001:db8::1]:22": {"me@2001:db8::1", "22"},
	} {
		if h, p := sshHost(in); h != want[0] || p != want[1] {
			t.Errorf("sshHost(%q) = %q %q, want %q %q", in, h, p, want[0], want[1])
		}
	}
}

func TestGoPlatform(t *testing.T) {
	for in, want := range map[string][2]string{
		"Linux x86_64\n": {"linux", "amd64"},
		"Linux aarch64":  {"linux", "arm64"},
		"Darwin arm64":   {"darwin", "arm64"},
		"":               {"linux", "amd64"},
	} {
		if os, arch := goPlatform(in); os != want[0] || arch != want[1] {
			t.Errorf("goPlatform(%q) = %s/%s", in, os, arch)
		}
	}
}

func TestPickNumbers(t *testing.T) {
	if got := pickNumbers("3, 1 9 1", 4); !reflect.DeepEqual(got, []int{0, 2}) {
		t.Errorf("pickNumbers = %v", got)
	}
	if got := pickNumbers("all", 3); !reflect.DeepEqual(got, []int{0, 1, 2}) {
		t.Errorf("pickNumbers all = %v", got)
	}
	if got := pickNumbers("", 3); len(got) != 0 {
		t.Errorf("pickNumbers empty = %v", got)
	}
}

func TestGithubHTTPS(t *testing.T) {
	if got := githubHTTPS("git@github.com:o/r.git"); got != "https://github.com/o/r.git" {
		t.Error(got)
	}
	if got := githubHTTPS("git@gitlab.com:o/r.git"); got != "git@gitlab.com:o/r.git" {
		t.Error(got)
	}
}

func TestCloneTarget(t *testing.T) {
	home, _ := os.UserHomeDir()
	if got := cloneTarget(filepath.Join(home, "dev", "github.com", "o", "r")); got != "dev/github.com/o/r" {
		t.Error(got)
	}
	if got := cloneTarget("/opt/src/r"); got != "dev/r" {
		t.Error(got)
	}
}

func TestAccepts(t *testing.T) {
	vm := Machine{Name: "vm-1", Cfg: MachineConfig{Account: "personal", Repos: []string{"hobby"}}}
	if why := accepts(vm, "hobby", Config{Account: "personal"}); why != "" {
		t.Errorf("should accept: %s", why)
	}
	if why := accepts(vm, "hobby", Config{Account: "work"}); !strings.Contains(why, "account") {
		t.Errorf("work repo on a personal machine: %q", why)
	}
	if why := accepts(vm, "other", Config{}); !strings.Contains(why, "does not take") {
		t.Errorf("repo not in repos: %q", why)
	}
}

func TestBusyLess(t *testing.T) {
	c := func(name string, agents int, load float64, sleeps bool) candidate {
		return candidate{m: Machine{Name: name, Cfg: MachineConfig{Sleeps: sleeps}}, info: &nodeInfo{Agents: agents, Load: load, CPUs: 4}}
	}
	list := []candidate{c("air", 0, 0, true), c("vm-1", 3, 1, false), c("vm-2", 1, 3, false), c("vm-3", 1, 0.5, false)}
	slices.SortStableFunc(list, func(a, b candidate) int {
		if busyLess(a, b) {
			return -1
		}
		if busyLess(b, a) {
			return 1
		}
		return 0
	})
	var names []string
	for _, x := range list {
		names = append(names, x.m.Name)
	}
	if want := []string{"vm-3", "vm-2", "vm-1", "air"}; !reflect.DeepEqual(names, want) {
		t.Errorf("order = %v, want %v", names, want)
	}
}

func TestMachinesFor(t *testing.T) {
	t.Setenv("AGENTCTL_MACHINES", `[{"id":"a1","label":"vm-1","target":"vm-1","session":"default","enabled":true},
		{"id":"a2","label":"vm-2","target":"vm-2","session":"default","enabled":true},
		{"id":"a3","label":"old","target":"old","session":"default","enabled":false},
		{"id":"a4","label":"herdr-only","target":"x","session":"default","enabled":true}]`)
	t.Setenv("AGENTCTL_PROTOCOL", "")
	cfg := defaultConfig()
	cfg.Machines = map[string]MachineConfig{"vm-1": {Group: "hetzner"}, "vm-2": {Group: "hetzner"}}
	names := func(ms []Machine) []string {
		var out []string
		for _, m := range ms {
			out = append(out, m.Name)
		}
		return out
	}
	ms, err := machinesFor(cfg, "hetzner")
	if err != nil || !reflect.DeepEqual(names(ms), []string{"vm-1", "vm-2"}) {
		t.Errorf("group: %v %v", names(ms), err)
	}
	if ms, _ := machinesFor(cfg, "any"); len(ms) != 3 || !ms[0].Local {
		t.Errorf("any: %v", names(ms))
	}
	if ms, _ := machinesFor(cfg, "a2"); len(ms) != 1 || ms[0].Name != "vm-2" {
		t.Errorf("by id: %v", names(ms))
	}
	if _, err := machinesFor(cfg, "old"); err == nil {
		t.Error("a disabled machine is not in the fleet")
	}
	if _, err := machinesFor(cfg, "herdr-only"); err == nil {
		t.Error("a machine without [machines.<label>] is not in the fleet")
	}
	if ms, _ := machinesFor(cfg, "local"); len(ms) != 1 || !ms[0].Local {
		t.Errorf("local: %v", names(ms))
	}
}

func TestMachineConfigLoads(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if err := os.MkdirAll(filepath.Join(dir, "agentctl"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The hub's config, then this machine's own, which wins.
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, "agentctl", name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(hubConfigFile, "default_machine = \"hetzner\"\npush_url = \"https://ntfy.sh/hub\"\n[machines.vm-1]\ngroup = \"hetzner\"\naccount = \"personal\"\nmax_agents = 6\n[repos.work]\naccount = \"work\"\n")
	write("config.toml", "push_url = \"https://ntfy.sh/mine\"\n")
	cfg, err := loadConfig(&Repo{Name: "work"})
	if err != nil {
		t.Fatal(err)
	}
	// push_url moved to [plugins.ntfy]: an old config still loads, and
	// doctor says what to write instead.
	if cfg.OldPushURL != "https://ntfy.sh/mine" || cfg.DefaultMachine != "hetzner" || cfg.Account != "work" {
		t.Errorf("config: push %q default %q account %q", cfg.OldPushURL, cfg.DefaultMachine, cfg.Account)
	}
	if mc := cfg.Machines["vm-1"]; mc.Group != "hetzner" || mc.MaxAgents != 6 || mc.Account != "personal" {
		t.Errorf("machines.vm-1 = %+v", mc)
	}
	write("config.toml", "")
	if cfg, _ := loadConfig(&Repo{}); cfg.OldPushURL != "" {
		t.Errorf("push_url from the hub's config: %q", cfg.OldPushURL)
	}
}

func TestSaveMachineConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "agentctl", "config.toml")
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	start := "agent = \"claude\"\n\n[machines.vm-1]\nmax_agents = 4\n\n[machines.\"10.0.0.1\"]\n\n[repos.myapp]\ndev = \"npm run dev\"\n"
	if err := os.WriteFile(path, []byte(start), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := saveMachineConfig("vm-1", map[string]string{"group": "hetzner", "account": "personal"}); err != nil {
		t.Fatal(err)
	}
	if err := saveMachineConfig("vm-2", map[string]string{"group": "hetzner"}); err != nil {
		t.Fatal(err)
	}
	for range 2 { // a dotted label, twice: one table
		if err := saveMachineConfig("10.0.0.1", map[string]string{"group": "hetzner", "target": "dev@10.0.0.1"}); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := loadConfig(&Repo{Name: "myapp"})
	if err != nil {
		t.Fatal(err)
	}
	if mc := cfg.Machines["vm-1"]; !reflect.DeepEqual(mc, MachineConfig{Group: "hetzner", Account: "personal", MaxAgents: 4}) {
		t.Errorf("vm-1 = %+v", mc)
	}
	if cfg.Machines["10.0.0.1"].Group != "hetzner" {
		t.Errorf("10.0.0.1 = %+v", cfg.Machines["10.0.0.1"])
	}
	if cfg.Machines["vm-2"].Group != "hetzner" || cfg.Dev != "npm run dev" {
		t.Errorf("vm-2 = %+v, dev %q", cfg.Machines["vm-2"], cfg.Dev)
	}
}

// --- a fake fleet: other machines are other home folders on this one ---

var (
	fleetBinOnce sync.Once
	fleetBin     string
	fleetBinErr  error
)

// fakeFleet builds agentctl, and makes ssh and herdr fakes: `ssh <host>`
// runs the command with HOME=<root>/<host>, and herdr answers with
// $HOME/agents.json. It returns the root.
func fakeFleet(t *testing.T, hosts ...string) string {
	t.Helper()
	fleetBinOnce.Do(func() {
		dir, err := os.MkdirTemp("", "agentctl-fleet-bin")
		if err != nil {
			fleetBinErr = err
			return
		}
		fleetBin = filepath.Join(dir, "agentctl")
		out, err := exec.Command("go", "build", "-o", fleetBin, ".").CombinedOutput()
		if err != nil {
			fleetBinErr = err
			t.Logf("%s", out)
		}
	})
	if fleetBinErr != nil {
		t.Fatal(fleetBinErr)
	}
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	_ = os.MkdirAll(bin, 0o755)
	ssh := `#!/bin/sh
for a; do [ "$prev" = "-W" ] && w=$a; prev=$a; done
[ -n "$w" ] && exec nc "${w%:*}" "${w##*:}"
n=$#; i=0
for a; do i=$((i+1)); [ $i -eq $((n-1)) ] && host=$a; [ $i -eq $n ] && cmd=$a; done
[ -d "$FLEET/$host" ] || { echo "ssh: Could not resolve hostname $host" >&2; exit 255; }
export HOME="$FLEET/$host"; cd "$HOME" || exit 255
exec sh -c "$cmd"
`
	herdr := `#!/bin/sh
case "$*" in
  *"workspace list"*) echo '{"result":{"workspaces":[]}}' ;;
  *"agent list"*) cat "$HOME/agents.json" 2>/dev/null || echo '{"result":{"agents":[]}}' ;;
  *"tab list"*) echo '{"result":{"tabs":[]}}' ;;
  *"machine list"*) echo '[]' ;;
  *) echo '{"result":{}}' ;;
esac
`
	// A login shell would reset PATH (path_helper on macOS) and find the
	// real herdr.
	shell := "#!/bin/sh\nwhile [ \"$1\" = -l ] || [ \"$1\" = -i ]; do shift; done\nexec /bin/sh \"$@\"\n"
	for name, text := range map[string]string{"bin/ssh": ssh, "bin/herdr": herdr, "shell/bash": shell} {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755)
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, h := range hosts {
		home := filepath.Join(root, h)
		_ = os.MkdirAll(filepath.Join(home, ".local", "bin"), 0o755)
		data, _ := os.ReadFile(fleetBin)
		if err := os.WriteFile(filepath.Join(home, ".local", "bin", "agentctl"), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("FLEET", root)
	t.Setenv("AGENTCTL_SSH", filepath.Join(bin, "ssh"))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SHELL", filepath.Join(root, "shell", "bash"))
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "hub-state"))
	t.Setenv("AGENTCTL_PROTOCOL", "")
	t.Setenv("AGENTCTL_HERDR_SESSION", "")
	var list []herdrMachine
	for _, h := range hosts {
		list = append(list, herdrMachine{ID: "id-" + h, Label: h, Target: h, Session: "default", Enabled: true})
	}
	data, _ := json.Marshal(list)
	t.Setenv("AGENTCTL_MACHINES", string(data))
	return root
}

// fakeRepo makes a repo with one worktree in a fake machine's ~/dev.
func fakeRepo(t *testing.T, home, name, worktree string) string {
	t.Helper()
	primary := filepath.Join(home, "dev", name)
	run := func(dir string, args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	_ = os.MkdirAll(primary, 0o755)
	run(primary, "init", "-q", "-b", "main")
	run(primary, "commit", "-q", "--allow-empty", "-m", "init")
	if worktree != "" {
		run(primary, "worktree", "add", "-q", "-b", "you/"+worktree, filepath.Join(primary, ".worktrees", worktree))
	}
	return primary
}

func TestFakeFleet(t *testing.T) {
	if testing.Short() {
		t.Skip("builds agentctl")
	}
	root := fakeFleet(t, "vm-1", "vm-2")
	fakeRepo(t, filepath.Join(root, "vm-1"), "myapp", "eng-1")
	fakeRepo(t, filepath.Join(root, "vm-2"), "other", "")
	cfg := defaultConfig()
	cfg.Machines = map[string]MachineConfig{"vm-1": {}, "vm-2": {}}
	vm1, err := findMachine(cfg, "vm-1")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	t.Run("info", func(t *testing.T) {
		info, err := fetchInfo(ctx, vm1)
		if err != nil {
			t.Fatal(err)
		}
		if !info.hasRepo("myapp") || info.hasRepo("other") || !info.has("herdr") {
			t.Errorf("info = %+v", info)
		}
	})

	t.Run("rows and lookup", func(t *testing.T) {
		rows, err := fetchRows(ctx, vm1)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].Name != "eng-1" || rows[0].Status != "stopped" || rows[0].Machine != "vm-1" {
			t.Fatalf("rows = %+v", rows)
		}
		if cached := cachedRows("vm-1"); len(cached) != 1 {
			t.Errorf("cached rows = %+v", cached)
		}
		m, err := findRemote(cfg, "eng-1")
		if err != nil || m.Name != "vm-1" {
			t.Errorf("findRemote = %v, %v", m.Name, err)
		}
		if _, err := findRemote(cfg, "nope"); err == nil || !strings.Contains(err.Error(), "no agent or worktree") {
			t.Errorf("findRemote(nope) = %v", err)
		}
	})

	t.Run("placement", func(t *testing.T) {
		c := cfg
		c.Machines = map[string]MachineConfig{"vm-1": {Group: "hetzner"}, "vm-2": {Group: "hetzner"}}
		a := &app{cfg: c, h: Herdr{}}
		m, err := a.place("hetzner", "myapp", Config{})
		if err != nil || m.Name != "vm-1" {
			t.Errorf("only vm-1 has myapp: %v %v", m.Name, err)
		}
		c.Machines["vm-1"] = MachineConfig{Group: "hetzner", MaxAgents: 1}
		_ = os.WriteFile(filepath.Join(root, "vm-1", "agents.json"), []byte(`{"result":{"agents":[{"name":"x","agent_status":"working"}]}}`), 0o644)
		defer os.Remove(filepath.Join(root, "vm-1", "agents.json"))
		a.cfg = c
		if _, err := a.place("hetzner", "myapp", Config{}); err == nil || !strings.Contains(err.Error(), "full") {
			t.Errorf("vm-1 is full: %v", err)
		}
		if _, err := a.place("vm-2", "myapp", Config{Account: "work"}); err == nil || !strings.Contains(err.Error(), "account") {
			t.Errorf("account: %v", err)
		}
	})

	t.Run("placement when machines are down", func(t *testing.T) {
		// vm-3 and vm-4 have no home in the fake fleet, so ssh fails.
		c := cfg
		c.Machines = map[string]MachineConfig{
			"vm-1": {Group: "mixed"},
			"vm-3": {Group: "mixed", Target: "vm-3"},
			"vm-4": {Group: "down", Target: "vm-4"},
			"vm-5": {Group: "down", Target: "vm-5"},
		}
		a := &app{cfg: c, h: Herdr{}}
		var de *downError
		var nr *noRoomError
		// None answers and none is full: the queue keeps such work waiting.
		if _, err := a.place("down", "myapp", Config{}); !errors.As(err, &de) {
			t.Errorf("all down: %T %v, want a downError", err, err)
		}
		// One is full: that wins, so the work goes in the queue.
		c.Machines["vm-1"] = MachineConfig{Group: "mixed", MaxAgents: 1}
		_ = os.WriteFile(filepath.Join(root, "vm-1", "agents.json"), []byte(`{"result":{"agents":[{"name":"x","agent_status":"working"}]}}`), 0o644)
		defer os.Remove(filepath.Join(root, "vm-1", "agents.json"))
		if _, err := a.place("mixed", "myapp", Config{}); !errors.As(err, &nr) {
			t.Errorf("one full, one down: %T %v, want a noRoomError", err, err)
		}
	})

	t.Run("loops", func(t *testing.T) {
		// The hub's config, as machine sync leaves it: the loop names vm-1,
		// so vm-1 runs it, and vm-2 only knows of it.
		hub := "[machines.vm-1]\n[machines.vm-2]\n[repos.myapp.loops.sentry]\nevery = \"2h\"\nprompt = \"x\"\nmachine = \"vm-1\"\n"
		for _, h := range []string{"vm-1", "vm-2"} {
			dir := filepath.Join(root, h, ".config", "agentctl")
			_ = os.MkdirAll(dir, 0o755)
			if err := os.WriteFile(filepath.Join(dir, hubConfigFile), []byte(hub), 0o644); err != nil {
				t.Fatal(err)
			}
			defer os.Remove(filepath.Join(dir, hubConfigFile))
		}
		rows, err := fetchLoopRows(ctx, vm1)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].Key != "myapp/sentry" || !rows[0].CanRun || !strings.HasPrefix(rows[0].Next, "in ") {
			t.Errorf("vm-1 rows = %+v", rows)
		}
		vm2, _ := findMachine(cfg, "vm-2")
		rows, err = fetchLoopRows(ctx, vm2)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].CanRun || rows[0].Next != "on vm-1" {
			t.Errorf("vm-2 rows = %+v", rows)
		}
	})

	t.Run("secrets", func(t *testing.T) {
		in := strings.NewReader("CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-abc\n")
		if _, err := vm1.output(ctx, in, "node", "secrets"); err != nil {
			t.Fatal(err)
		}
		home := filepath.Join(root, "vm-1")
		info, err := os.Stat(filepath.Join(home, ".config", "agentctl", "secrets.env"))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("secrets.env: %v %v", info, err)
		}
		if env := readEnv(filepath.Join(home, ".config", "agentctl", "secrets.env")); env["CLAUDE_CODE_OAUTH_TOKEN"] != "sk-ant-oat01-abc" {
			t.Errorf("secrets = %v", env)
		}
		rc, _ := os.ReadFile(filepath.Join(home, ".bashrc"))
		if !strings.Contains(string(rc), secretsRCLine()) {
			t.Errorf(".bashrc does not load the tokens:\n%s", rc)
		}
		claude, _ := os.ReadFile(filepath.Join(home, ".claude.json"))
		if !strings.Contains(string(claude), `"hasCompletedOnboarding": true`) {
			t.Errorf(".claude.json = %s", claude)
		}
		// A shell there gets the token.
		out, err := exec.Command("sh", "-c", `HOME="$1"; . "$1/.bashrc"; printf %s "$CLAUDE_CODE_OAUTH_TOKEN"`, "sh", home).Output()
		if err != nil || string(out) != "sk-ant-oat01-abc" {
			t.Errorf("sourced token = %q, %v", out, err)
		}
	})

	t.Run("put files", func(t *testing.T) {
		in := strings.NewReader(`{".env":"UE9SVD0zMDAwCg=="}`) // PORT=3000
		if _, err := vm1.output(ctx, in, "node", "put-files", "myapp"); err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(filepath.Join(root, "vm-1", "dev", "myapp", ".env"))
		if string(data) != "PORT=3000\n" {
			t.Errorf(".env = %q", data)
		}
	})

	t.Run("lost work", func(t *testing.T) {
		wt := filepath.Join(root, "vm-1", "dev", "myapp", ".worktrees", "eng-1")
		_ = os.WriteFile(filepath.Join(wt, "new.txt"), []byte("x"), 0o644)
		defer os.Remove(filepath.Join(wt, "new.txt"))
		out, err := vm1.output(ctx, nil, "node", "lost-work")
		if err != nil {
			t.Fatal(err)
		}
		var lost []lostWorkEntry
		if err := json.Unmarshal(out, &lost); err != nil || len(lost) != 1 || lost[0].Name != "eng-1" {
			t.Errorf("lost work = %s (%v)", out, err)
		}
	})

	t.Run("protocol", func(t *testing.T) {
		cmd := vm1.cmd(ctx, false, strings.Replace(vm1.agentctlCommand(false, []string{"node", "info"}), "AGENTCTL_PROTOCOL="+strconv.Itoa(protocolVersion), "AGENTCTL_PROTOCOL=99", 1))
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "machine sync") {
			t.Errorf("a hub with another protocol: %v %s", err, out)
		}
	})

	t.Run("watch follows", func(t *testing.T) {
		agents := filepath.Join(root, "vm-1", "agents.json")
		wt := filepath.Join(root, "vm-1", "dev", "myapp", ".worktrees", "eng-1")
		setStatus := func(status string) {
			data := `{"result":{"agents":[{"name":"eng-1","agent":"claude","agent_status":"` + status + `","pane_id":"w1:p1","workspace_id":"w1","cwd":"` + wt + `"}]}}`
			if err := os.WriteFile(agents, []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		setStatus("working")
		defer os.Remove(agents)
		var mu sync.Mutex
		var got []string
		oldAway := userAway
		userAway = func() bool { return false }
		defer func() { userAway = oldAway }()
		old := remoteNotify
		remoteNotify = func(title, body, sound, agent string) {
			mu.Lock()
			got = append(got, title+" → go "+agent)
			mu.Unlock()
		}
		defer func() { remoteNotify = old }()

		fw := newFleetWatch()
		fw.sync([]Machine{vm1})
		defer fw.sync(nil)
		rn := &remoteNotifier{}
		waitFor := func(what string, ok func([]machineState) bool) {
			t.Helper()
			for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
				states := fw.snapshot()
				rn.tick(states)
				if ok(states) {
					return
				}
			}
			t.Fatalf("timed out waiting for %s: %+v", what, fw.snapshot())
		}
		status := func(want string) func([]machineState) bool {
			return func(states []machineState) bool {
				return len(states) == 1 && states[0].online && len(states[0].ev.Agents) == 1 && states[0].ev.Agents[0].Status == want
			}
		}
		waitFor("working", status("working"))
		setStatus("blocked")
		waitFor("blocked", status("blocked"))
		mu.Lock()
		defer mu.Unlock()
		if len(got) != 1 || got[0] != "eng-1@vm-1 needs your input → go eng-1@vm-1" {
			t.Errorf("notifications = %q", got)
		}
	})

	t.Run("proxy", func(t *testing.T) {
		app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "hello from vm-1, host %s", r.Host)
		}))
		defer app.Close()
		port, _ := strconv.Atoi(app.URL[strings.LastIndex(app.URL, ":")+1:])
		// Not newRouter: it stops the dns-sd processes of the real watch service.
		rt := &router{routes: map[string]route{"eng-1.myapp.local": {host: "eng-1.myapp.local", name: "eng-1", repo: "myapp", port: port, machine: vm1}}}
		req := httptest.NewRequest("GET", "http://eng-1.myapp.local/", nil)
		req.RemoteAddr = "127.0.0.1:5555"
		rec := httptest.NewRecorder()
		rt.ServeHTTP(rec, req)
		if body := rec.Body.String(); rec.Code != 200 || body != "hello from vm-1, host eng-1.myapp.local" {
			t.Errorf("proxy through ssh: %d %q", rec.Code, body)
		}
	})

	t.Run("offline", func(t *testing.T) {
		gone := Machine{Name: "gone", Target: "gone"}
		_, err := fetchInfo(ctx, gone)
		if err == nil || !strings.Contains(err.Error(), "cannot reach gone") {
			t.Errorf("offline machine: %v", err)
		}
	})
}

func TestMachineArgsNotParsed(t *testing.T) {
	o, err := parseArgs([]string{"--session", "s", "machine", "add", "dev@vm-1", "--group", "hetzner", "--account=personal"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"machine", "add", "dev@vm-1", "--group", "hetzner", "--account=personal"}; !reflect.DeepEqual(o.args, want) || o.session != "s" {
		t.Errorf("args = %q, session %q", o.args, o.session)
	}
	if o, _ := parseArgs([]string{"machine", "tokens", "personal", "--show"}); o.show || o.args[3] != "--show" {
		t.Errorf("--show belongs to machine tokens: %+v", o)
	}
}

func TestOlderBuild(t *testing.T) {
	for _, tt := range []struct {
		a, b  string
		older bool
	}{
		{"20261013.0900-abc", "20261013.1000-def", true},
		{"20261013.1000-def", "20261013.0900-abc", false},
		{"20261013.1000-def-dirty", "20261013.1000-def", false},
		{"dev", "20261013.1000-def", false},
		{"20261013.1000-def", "", false},
	} {
		if got := olderBuild(tt.a, tt.b); got != tt.older {
			t.Errorf("olderBuild(%q, %q) = %v", tt.a, tt.b, got)
		}
	}
}

func TestHubConfigForLeavesOutOtherAccounts(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	_ = os.MkdirAll(filepath.Join(dir, "agentctl"), 0o755)
	text := "agent = \"claude\"\n\n[repos.camino]\naccount = \"work\"\ndev = \"secret work setup\"\n\n[repos.hobby]\ndev = \"npm run dev\"\n"
	if err := os.WriteFile(filepath.Join(dir, "agentctl", "config.toml"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := (&app{}).hubConfigFor(Machine{Name: "vm-1", Cfg: MachineConfig{Account: "personal"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "camino") || !strings.Contains(got, "[repos.hobby]") || !strings.HasPrefix(got, hubStamp) {
		t.Errorf("hub config for a personal machine:\n%s", got)
	}
	if err := validTOML(got); err != nil {
		t.Error(err)
	}
}

func TestMachinesFromConfigWithoutHerdr(t *testing.T) {
	t.Setenv("AGENTCTL_MACHINES", "[]") // herdr knows nothing
	t.Setenv("AGENTCTL_PROTOCOL", "")
	cfg := defaultConfig()
	cfg.Machines = map[string]MachineConfig{"vm-1": {Target: "dev@vm-1"}, "hand-written": {}, "local": {Account: "work"}}
	ms := machines(cfg)
	if len(ms) != 2 || !ms[0].Local || ms[0].Cfg.Account != "work" || ms[1].Name != "vm-1" || ms[1].Target != "dev@vm-1" {
		t.Errorf("machines = %+v", ms)
	}
}

func TestRemoteNotifier(t *testing.T) {
	var got []string
	old, oldAway := remoteNotify, userAway
	remoteNotify = func(title, body, sound, agent string) { got = append(got, title) }
	userAway = func() bool { return false }
	defer func() { remoteNotify, userAway = old, oldAway }()
	vm := Machine{Name: "vm-1"}
	state := func(herdrDown bool, agents ...remoteAgent) []machineState {
		return []machineState{{m: vm, online: true, herdrDown: herdrDown, ev: nodeEvent{Agents: agents}}}
	}
	a := func(pane, status string) remoteAgent {
		return remoteAgent{Pane: pane, Name: "wt-" + pane, Kind: "claude", Status: status}
	}
	rn := &remoteNotifier{}
	rn.tick(state(false, a("p1", "blocked")))                     // there before: not news
	rn.tick(state(false, a("p1", "blocked"), a("p2", "blocked"))) // new and stuck at startup
	rn.tick(state(false, a("p1", "blocked"), a("p2", "blocked"), a("p3", "working")))
	rn.tick(state(true)) // herdr down: nothing changes
	rn.tick(state(false, a("p1", "working"), a("p2", "blocked"), a("p3", "done")))
	want := []string{"wt-p2@vm-1 needs your input", "wt-p3@vm-1 is done"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("notifications = %q, want %q", got, want)
	}
}

// TestNoPushURL: notifications no longer go to push_url from core; the
// ntfy plugin sends them (plugins/ntfy).
func TestNoPushURL(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if err := os.MkdirAll(filepath.Join(dir, "agentctl"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agentctl", "config.toml"), []byte("push_url = \""+srv.URL+"\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadConfig(&Repo{}); err != nil {
		t.Fatalf("a config with push_url: %v", err)
	}

	// Nobody at this Mac: this is where core used to send to push_url.
	old, oldAway := remoteNotify, userAway
	remoteNotify = func(title, body, sound, agent string) {}
	userAway = func() bool { return true }
	defer func() { remoteNotify, userAway = old, oldAway }()
	vm := Machine{Name: "vm-1"}
	state := func(status string) []machineState {
		return []machineState{{m: vm, online: true, ev: nodeEvent{Agents: []remoteAgent{{Pane: "p1", Name: "wt", Kind: "claude", Status: status}}}}}
	}
	rn := &remoteNotifier{}
	rn.tick(state("working"))
	rn.tick(state("done"))
	waitForPushes(5 * time.Second)
	if n := hits.Load(); n != 0 {
		t.Errorf("core sent %d notification(s) to push_url", n)
	}
}

func TestPushBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds agentctl")
	}
	root := fakeFleet(t, "vm-1")
	vm1 := Machine{Name: "vm-1", Target: "vm-1"}
	target := filepath.Join(root, "vm-1", ".local", "bin", "agentctl")
	// What a hub would push: its dist build for the machine (this host's
	// binary under another name, since the fake machine is this host). Not
	// the host's own OS/arch: for that pushBinary sends the running binary,
	// here the test binary.
	goarch := "amd64"
	if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
		goarch = "arm64"
	}
	t.Setenv("HOME", filepath.Join(root, "hub"))
	dist := filepath.Join(distDir(), "agentctl-linux-"+goarch)
	_ = os.MkdirAll(filepath.Dir(dist), 0o755)
	writeExe := func(path string, data []byte) {
		if err := os.WriteFile(path, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	good, _ := os.ReadFile(fleetBin)
	old := version
	defer func() { version = old }()

	// A build that does not run there never replaces the one that does.
	writeExe(dist, []byte("#!/bin/sh\nexit 1\n"))
	version = "20261013.1500-new"
	if _, err := pushBinary(vm1, "linux", goarch, false); err == nil || !strings.Contains(err.Error(), "does not run") {
		t.Errorf("a broken build: %v", err)
	}
	if data, _ := os.ReadFile(target); !bytes.Equal(data, good) {
		t.Error("the broken build replaced the working one")
	}
	if left, _ := filepath.Glob(filepath.Join(root, "vm-1", ".local", "bin", ".agentctl.*")); len(left) > 0 {
		t.Errorf("temp files left: %v", left)
	}

	// A good one goes in.
	writeExe(dist, append([]byte(nil), good...))
	writeExe(target, []byte("#!/bin/sh\necho 20261013.1400-old\n"))
	if msg, err := pushBinary(vm1, "linux", goarch, false); err != nil || !strings.Contains(msg, "→") {
		t.Fatalf("push: %q %v", msg, err)
	}
	if data, _ := os.ReadFile(target); !bytes.Equal(data, good) {
		t.Error("the new build is not in place")
	}

	// Never back to an older build than the machine has, unless forced.
	writeExe(target, []byte("#!/bin/sh\necho 20991231.0000-future\n"))
	if _, err := pushBinary(vm1, "linux", goarch, false); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Errorf("an older build over a newer one: %v", err)
	}
	if _, err := pushBinary(vm1, "linux", goarch, true); err != nil {
		t.Errorf("--force: %v", err)
	}

	// The same build is not sent again.
	writeExe(target, []byte("#!/bin/sh\necho 20261013.1500-new\n"))
	if msg, err := pushBinary(vm1, "linux", goarch, false); err != nil || !strings.Contains(msg, "already") {
		t.Errorf("same build: %q %v", msg, err)
	}
}

// A shell still starting can eat typed text, so the agent is only typed
// once a probe has run; a mangled probe is cleared and typed again.
func TestWaitShellPrompt(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	herdr := `#!/bin/sh
echo "$*" >> "` + log + `"
case "$*" in
  *"wait-output"*)
    n=$(grep -c wait-output "` + log + `")
    if [ "$n" -lt 2 ]; then echo '{"error":{"code":"timeout","message":"no match"}}' >&2; exit 1; fi
    echo '{"result":{}}' ;;
  *) echo '{"result":{}}' ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "herdr"), []byte(herdr), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if !(Herdr{}).waitShellPrompt("w1:p1") {
		t.Fatal("the shell answered the second probe")
	}
	data, _ := os.ReadFile(log)
	var steps []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		f := strings.Fields(line)
		steps = append(steps, f[0]+" "+f[1])
	}
	want := []string{"pane run", "pane wait-output", "pane send-keys", "pane run", "pane wait-output"}
	if !reflect.DeepEqual(steps, want) {
		t.Errorf("calls = %q, want %q", steps, want)
	}
	if !strings.Contains(string(data), `agentctl""-ready`) || !strings.Contains(string(data), "ctrl+c") {
		t.Errorf("calls:\n%s", data)
	}
}
