package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/devenv"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/loop"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/proxy"
)

func TestMachineConfigLoads(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	if err := os.MkdirAll(filepath.Join(dir, "hagos"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The hub's config, then this machine's own, which wins.
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, "hagos", name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(config.HubConfigFile, "default_machine = \"hetzner\"\npush_url = \"https://ntfy.sh/hub\"\n[machines.vm-1]\ngroup = \"hetzner\"\naccount = \"personal\"\nmax_agents = 6\n[repos.work]\naccount = \"work\"\n")
	write("config.toml", "branch_prefix = \"me/\"\n")
	cfg, err := config.Load(&git.Repo{Name: "work"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BranchPrefix != "me/" || cfg.DefaultMachine != "hetzner" || cfg.Account != "work" {
		t.Errorf("config: prefix %q default %q account %q", cfg.BranchPrefix, cfg.DefaultMachine, cfg.Account)
	}
	if mc := cfg.Machines["vm-1"]; mc.Group != "hetzner" || mc.MaxAgents != 6 || mc.Account != "personal" {
		t.Errorf("machines.vm-1 = %+v", mc)
	}
}

func TestSaveMachineConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(dir, "hagos", "config.toml")
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	start := "harness = \"claude\"\n\n[machines.vm-1]\nmax_agents = 4\n\n[machines.\"10.0.0.1\"]\n\n[repos.myapp]\ndev = \"npm run dev\"\n"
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
	cfg, err := config.Load(&git.Repo{Name: "myapp"})
	if err != nil {
		t.Fatal(err)
	}
	if mc := cfg.Machines["vm-1"]; !reflect.DeepEqual(mc, config.MachineConfig{Group: "hetzner", Account: "personal", MaxAgents: 4}) {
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
	fleetBinDir  string // set by TestMain
	fleetBinOnce sync.Once
	fleetBin     string
	fleetBinErr  error
)

// buildFleetBin builds Hagos, once for all processes that run these tests.
func buildFleetBin() (string, error) {
	bin := filepath.Join(fleetBinDir, "fleet-hagos")
	if _, err := os.Stat(bin); err == nil {
		return bin, nil
	}

	// Under another name first: another process may look for it now.
	tmp := fmt.Sprintf("%s-%d", bin, os.Getpid())
	cmd := exec.Command("go", "build", "-ldflags=-w", "-o", tmp, ".")
	cmd.Env = append(os.Environ(), "HOME="+realHome) // Go's caches are there
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go build: %w\n%s", err, out)
	}
	return bin, os.Rename(tmp, bin)
}

// fakeFleet builds Hagos, and makes ssh and herdr fakes: `ssh <host>`
// runs the command with HOME=<root>/<host>, and herdr answers with
// $HOME/agents.json. It returns the root.
func fakeFleet(t *testing.T, hosts ...string) string {
	t.Helper()
	fleetBinOnce.Do(func() { fleetBin, fleetBinErr = buildFleetBin() })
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
		if err := os.WriteFile(filepath.Join(home, ".local", "bin", "hagos"), data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("FLEET", root)
	t.Setenv("HAGOS_SSH", filepath.Join(bin, "ssh"))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SHELL", filepath.Join(root, "shell", "bash"))
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "hub-state"))
	t.Setenv("HAGOS_PROTOCOL", "")
	t.Setenv("HAGOS_HERDR_SESSION", "")
	var list []fleet.HerdrMachine
	for _, h := range hosts {
		list = append(list, fleet.HerdrMachine{ID: "id-" + h, Label: h, Target: h, Session: "default", Enabled: true})
	}
	data, _ := json.Marshal(list)
	t.Setenv("HAGOS_MACHINES", string(data))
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
		t.Skip("builds Hagos")
	}
	root := fakeFleet(t, "vm-1", "vm-2")
	fakeRepo(t, filepath.Join(root, "vm-1"), "myapp", "eng-1")
	fakeRepo(t, filepath.Join(root, "vm-2"), "other", "")
	cfg := config.Default()
	cfg.Machines = map[string]config.MachineConfig{"vm-1": {}, "vm-2": {}}
	vm1, err := fleet.FindMachine(cfg, "vm-1")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	t.Run("info", func(t *testing.T) {
		info, err := fleet.FetchInfo(ctx, vm1, version)
		if err != nil {
			t.Fatal(err)
		}
		if !info.HasRepo("myapp") || info.HasRepo("other") || !info.Has("herdr") {
			t.Errorf("info = %+v", info)
		}
	})

	t.Run("rows and lookup", func(t *testing.T) {
		rows, err := fleet.FetchRows(ctx, vm1)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].Name != "eng-1" || rows[0].Status != "stopped" || rows[0].Machine != "vm-1" {
			t.Fatalf("rows = %+v", rows)
		}
		if cached := fleet.CachedRows("vm-1"); len(cached) != 1 {
			t.Errorf("cached rows = %+v", cached)
		}
		m, err := fleet.FindRemote(cfg, "eng-1")
		if err != nil || m.Name != "vm-1" {
			t.Errorf("findRemote = %v, %v", m.Name, err)
		}
		if _, err := fleet.FindRemote(cfg, "nope"); err == nil || !strings.Contains(err.Error(), "no agent or worktree") {
			t.Errorf("findRemote(nope) = %v", err)
		}
	})

	t.Run("placement", func(t *testing.T) {
		c := cfg
		// The machines run the real Hagos, which reads the real load.
		var noLimit float64
		c.Machines = map[string]config.MachineConfig{"vm-1": {Group: "hetzner", MaxLoad: &noLimit}, "vm-2": {Group: "hetzner", MaxLoad: &noLimit}}
		a := &app{cfg: c, h: mux.Herdr{}}
		m, err := testPlace(a, "hetzner", "myapp", config.Config{})
		if err != nil || m.Name != "vm-1" {
			t.Errorf("only vm-1 has myapp: %v %v", m.Name, err)
		}
		c.Machines["vm-1"] = config.MachineConfig{Group: "hetzner", MaxAgents: 1}
		_ = os.WriteFile(filepath.Join(root, "vm-1", "agents.json"), []byte(`{"result":{"agents":[{"name":"x","agent_status":"working"}]}}`), 0o644)
		defer os.Remove(filepath.Join(root, "vm-1", "agents.json"))
		a.cfg = c
		if _, err := testPlace(a, "hetzner", "myapp", config.Config{}); err == nil || !strings.Contains(err.Error(), "full") {
			t.Errorf("vm-1 is full: %v", err)
		}
		if _, err := testPlace(a, "vm-2", "myapp", config.Config{Account: "work"}); err == nil || !strings.Contains(err.Error(), "account") {
			t.Errorf("account: %v", err)
		}
	})

	t.Run("placement when machines are down", func(t *testing.T) {
		// vm-3 and vm-4 have no home in the fake fleet, so ssh fails.
		c := cfg
		c.Machines = map[string]config.MachineConfig{
			"vm-1": {Group: "mixed"},
			"vm-3": {Group: "mixed", Target: "vm-3"},
			"vm-4": {Group: "down", Target: "vm-4"},
			"vm-5": {Group: "down", Target: "vm-5"},
		}
		a := &app{cfg: c, h: mux.Herdr{}}
		var de *fleet.DownError
		var nr *fleet.NoRoomError
		// None answers and none is full: the queue keeps such work waiting.
		if _, err := testPlace(a, "down", "myapp", config.Config{}); !errors.As(err, &de) {
			t.Errorf("all down: %T %v, want a DownError", err, err)
		}
		// One is full: that wins, so the work goes in the queue.
		c.Machines["vm-1"] = config.MachineConfig{Group: "mixed", MaxAgents: 1}
		_ = os.WriteFile(filepath.Join(root, "vm-1", "agents.json"), []byte(`{"result":{"agents":[{"name":"x","agent_status":"working"}]}}`), 0o644)
		defer os.Remove(filepath.Join(root, "vm-1", "agents.json"))
		if _, err := testPlace(a, "mixed", "myapp", config.Config{}); !errors.As(err, &nr) {
			t.Errorf("one full, one down: %T %v, want a NoRoomError", err, err)
		}
	})

	t.Run("loops", func(t *testing.T) {
		// The hub's config, as machine sync leaves it: the loop names vm-1,
		// so vm-1 runs it, and vm-2 only knows of it.
		hub := "[machines.vm-1]\n[machines.vm-2]\n[repos.myapp.loops.sentry]\nevery = \"2h\"\nprompt = \"x\"\nmachine = \"vm-1\"\n"
		for _, h := range []string{"vm-1", "vm-2"} {
			dir := filepath.Join(root, h, ".config", "hagos")
			_ = os.MkdirAll(dir, 0o755)
			if err := os.WriteFile(filepath.Join(dir, config.HubConfigFile), []byte(hub), 0o644); err != nil {
				t.Fatal(err)
			}
			defer os.Remove(filepath.Join(dir, config.HubConfigFile))
		}
		rows, err := loop.FetchRows(ctx, vm1)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].Key != "myapp/sentry" || !rows[0].CanRun || !strings.HasPrefix(rows[0].Next, "in ") {
			t.Errorf("vm-1 rows = %+v", rows)
		}
		vm2, _ := fleet.FindMachine(cfg, "vm-2")
		rows, err = loop.FetchRows(ctx, vm2)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].CanRun || rows[0].Next != "on vm-1" {
			t.Errorf("vm-2 rows = %+v", rows)
		}
	})

	t.Run("secrets", func(t *testing.T) {
		in := strings.NewReader("CLAUDE_CODE_OAUTH_TOKEN=sk-ant-oat01-abc\n")
		if _, err := vm1.Output(ctx, in, "node", "secrets"); err != nil {
			t.Fatal(err)
		}
		home := filepath.Join(root, "vm-1")
		info, err := os.Stat(filepath.Join(home, ".config", "hagos", "secrets.env"))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("secrets.env: %v %v", info, err)
		}
		if env := devenv.ReadEnv(filepath.Join(home, ".config", "hagos", "secrets.env")); env["CLAUDE_CODE_OAUTH_TOKEN"] != "sk-ant-oat01-abc" {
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
		if _, err := vm1.Output(ctx, in, "node", "put-files", "myapp"); err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(filepath.Join(root, "vm-1", "dev", "myapp", ".env"))
		if string(data) != "PORT=3000\n" {
			t.Errorf(".env = %q", data)
		}
	})

	t.Run("attach", func(t *testing.T) {
		// --attach names a file on this machine; vm-1 gets a copy, and the
		// start there names that copy.
		shot := filepath.Join(t.TempDir(), "shot.png")
		_ = os.WriteFile(shot, []byte("png bytes"), 0o644)
		a := &app{o: options{attach: []string{shot, filepath.Join(t.TempDir(), "gone.png")}}}
		args := a.sendAttachments(vm1, []string{"--attach", "shot.png", "--attach=gone.png", "-m", "opus", "--", "fix it", "--attach", "x"})
		if len(args) != 8 || args[0] != "--attach" || strings.Join(args[2:], " ") != "-m opus -- fix it --attach x" {
			t.Fatalf("args = %q", args)
		}
		if data, err := os.ReadFile(args[1]); err != nil || string(data) != "png bytes" || args[1] == shot || filepath.Ext(args[1]) != ".png" {
			t.Errorf("the copy on vm-1 %s: %q %v", args[1], data, err)
		}
		// Unreachable: the work starts without the files, and says so.
		gone := fleet.Machine{Name: "gone", Target: "gone"}
		if args := a.sendAttachments(gone, []string{"--attach", "shot.png", "--", "x"}); strings.Join(args, " ") != "-- x" {
			t.Errorf("unreachable: %q", args)
		}
	})

	t.Run("lost work", func(t *testing.T) {
		wt := filepath.Join(root, "vm-1", "dev", "myapp", ".worktrees", "eng-1")
		_ = os.WriteFile(filepath.Join(wt, "new.txt"), []byte("x"), 0o644)
		defer os.Remove(filepath.Join(wt, "new.txt"))
		out, err := vm1.Output(ctx, nil, "node", "lost-work")
		if err != nil {
			t.Fatal(err)
		}
		var lost []lostWorkEntry
		if err := json.Unmarshal(out, &lost); err != nil || len(lost) != 1 || lost[0].Name != "eng-1" {
			t.Errorf("lost work = %s (%v)", out, err)
		}
	})

	t.Run("protocol", func(t *testing.T) {
		cmd := vm1.Cmd(ctx, false, strings.Replace(vm1.HagosCommand(false, []string{"node", "info"}), "HAGOS_PROTOCOL="+strconv.Itoa(fleet.ProtocolVersion), "HAGOS_PROTOCOL=99", 1))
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

		fw := fleet.NewWatch()
		fw.Sync([]fleet.Machine{vm1})
		defer fw.Stop()
		rn := fleet.NewRemoteNotifier(fleet.NotifyCallbacks{
			UserAway: func() bool { return false },
			Notify: func(title, body, sound, agent string) {
				mu.Lock()
				got = append(got, title+" → go "+agent)
				mu.Unlock()
			},
		})
		waitFor := func(what string, ok func([]fleet.MachineState) bool) {
			t.Helper()
			for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
				states := fw.Snapshot()
				rn.Tick(states)
				if ok(states) {
					return
				}
			}
			t.Fatalf("timed out waiting for %s: %+v", what, fw.Snapshot())
		}
		status := func(want string) func([]fleet.MachineState) bool {
			return func(states []fleet.MachineState) bool {
				return len(states) == 1 && states[0].Online && len(states[0].Event.Agents) == 1 && states[0].Event.Agents[0].Status == want
			}
		}
		waitFor("working", status("working"))
		// The stream brings the rows of list and the room, for the view.
		waitFor("rows", func(states []fleet.MachineState) bool {
			ev := states[0].Event
			// (A second row of eng-1 can come too: the fake herdr's path has
			// /var where git has /private/var.)
			return ev.Rows != nil && len(*ev.Rows) > 0 && (*ev.Rows)[0].Name == "eng-1" && (*ev.Rows)[0].Status == "working" &&
				ev.Info != nil && ev.Info.Agents == 1 && ev.Info.Working == 1 && ev.Info.HasRepo("myapp")
		})
		setStatus("blocked")
		waitFor("blocked", status("blocked"))
		mu.Lock()
		defer mu.Unlock()
		if len(got) != 1 || got[0] != "eng-1@vm-1 needs your input → go eng-1@vm-1" {
			t.Errorf("notifications = %q", got)
		}

		// Stop ends the ssh to vm-1 and returns when it is gone; a Sync
		// after it (the minute loop) follows nothing again.
		stopped := make(chan struct{})
		go func() { fw.Stop(); close(stopped) }()
		select {
		case <-stopped:
		case <-time.After(10 * time.Second):
			t.Fatal("Stop did not return")
		}
		fw.Sync([]fleet.Machine{vm1})
		if states := fw.Snapshot(); len(states) != 0 {
			t.Errorf("after Stop: %+v", states)
		}
	})

	t.Run("proxy", func(t *testing.T) {
		app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, "hello from vm-1, host %s", r.Host)
		}))
		defer app.Close()
		port, _ := strconv.Atoi(app.URL[strings.LastIndex(app.URL, ":")+1:])
		// Not NewRouter: it stops the dns-sd processes of the real watch service.
		rt := proxy.NewStaticRouter(map[string]proxy.Route{
			"eng-1.myapp.local": {
				Host: "eng-1.myapp.local", Name: "eng-1", Repo: "myapp", Port: port, Machine: vm1.Name,
				DialRemote: func(ctx context.Context, port int) (net.Conn, error) { return fleet.DialSSH(ctx, vm1, port) },
			},
		}, nil)
		req := httptest.NewRequest("GET", "http://eng-1.myapp.local/", nil)
		req.RemoteAddr = "127.0.0.1:5555"
		rec := httptest.NewRecorder()
		rt.ServeHTTP(rec, req)
		if body := rec.Body.String(); rec.Code != 200 || body != "hello from vm-1, host eng-1.myapp.local" {
			t.Errorf("proxy through ssh: %d %q", rec.Code, body)
		}
	})

	t.Run("claim", func(t *testing.T) {
		// vm-1 counts its agents and the room it gave, and says no when
		// that is its max_agents.
		agents := filepath.Join(root, "vm-1", "agents.json")
		_ = os.WriteFile(agents, []byte(`{"result":{"agents":[{"name":"x","agent_status":"working"}]}}`), 0o644)
		defer os.Remove(agents)
		first, err := fleet.ClaimRoom(ctx, vm1, fleet.Limits{MaxAgents: 2})
		if err != nil || first.ID == "" {
			t.Fatalf("room for one: %+v %v", first, err)
		}
		if ans, err := fleet.ClaimRoom(ctx, vm1, fleet.Limits{MaxAgents: 2}); err != nil || ans.Full != "full (2/2 agents)" {
			t.Errorf("full: %+v %v", ans, err)
		}
		fleet.ReleaseClaim(vm1, first.ID)
		if ans, err := fleet.ClaimRoom(ctx, vm1, fleet.Limits{MaxAgents: 2}); err != nil || ans.ID == "" {
			t.Errorf("after the release: %+v %v", ans, err)
		} else {
			fleet.ReleaseClaim(vm1, ans.ID)
		}
	})

	t.Run("offline", func(t *testing.T) {
		gone := fleet.Machine{Name: "gone", Target: "gone"}
		_, err := fleet.FetchInfo(ctx, gone, version)
		if err == nil || !strings.Contains(err.Error(), "cannot reach gone") {
			t.Errorf("offline machine: %v", err)
		}
	})
}

func TestWithoutAttach(t *testing.T) {
	got := withoutAttach([]string{"--attach", "a", "-m", "x", "--attach=b", "--", "--attach", "c"})
	if strings.Join(got, " ") != "-m x -- --attach c" {
		t.Errorf("withoutAttach = %q", got)
	}
	if got := withoutAttach([]string{"task", "--attach"}); strings.Join(got, " ") != "task" {
		t.Errorf("a last --attach without a file: %q", got)
	}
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

func TestHubConfigForLeavesOutOtherAccounts(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	_ = os.MkdirAll(filepath.Join(dir, "hagos"), 0o755)
	text := "harness = \"claude\"\n\n[repos.camino]\naccount = \"work\"\ndev = \"secret work setup\"\n\n[repos.hobby]\ndev = \"npm run dev\"\n\n" +
		"[pools.cloud]\ncreate = \"HCLOUD_TOKEN=secret hcloud server create\"\ndestroy = \"d\"\nmax = 1\n"
	if err := os.WriteFile(filepath.Join(dir, "hagos", "config.toml"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := (&app{}).hubConfigFor(fleet.Machine{Name: "vm-1", Cfg: config.MachineConfig{Account: "personal"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "camino") || strings.Contains(got, "pools") || !strings.Contains(got, "[repos.hobby]") || !strings.HasPrefix(got, hubStamp) {
		t.Errorf("hub config for a personal machine:\n%s", got)
	}
	if err := config.ValidTOML(got); err != nil {
		t.Error(err)
	}
}

func TestPushBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds Hagos")
	}
	root := fakeFleet(t, "vm-1")
	vm1 := fleet.Machine{Name: "vm-1", Target: "vm-1"}
	target := filepath.Join(root, "vm-1", ".local", "bin", "hagos")
	// What a hub would push: its dist build for the machine (this host's
	// binary under another name, since the fake machine is this host). Not
	// the host's own OS/arch: for that pushBinary sends the running binary,
	// here the test binary.
	goarch := "amd64"
	if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
		goarch = "arm64"
	}
	t.Setenv("HOME", filepath.Join(root, "hub"))
	dist := filepath.Join(distDir(), "hagos-linux-"+goarch)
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
	if left, _ := filepath.Glob(filepath.Join(root, "vm-1", ".local", "bin", ".hagos.*")); len(left) > 0 {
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

// A pool's machine gets the repo without a question: the queue that starts
// work there has no terminal. Another machine still asks, so without a
// terminal it says how.
func TestCloneOnPoolMachine(t *testing.T) {
	root := fakeFleet(t, "cloud-abc", "vm-1")
	origin := fakeRepo(t, t.TempDir(), "myapp", "")
	primary := fakeRepo(t, t.TempDir(), "myapp", "")
	cmd := exec.Command("git", "remote", "add", "origin", origin)
	cmd.Dir = primary
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	a := &app{}
	r := &git.Repo{Name: "myapp", Primary: primary}
	rel := fleet.CloneTarget(primary)

	if err := a.cloneOn(fleet.Machine{Name: "vm-1", Target: "vm-1"}, r); err == nil || !strings.Contains(err.Error(), "machine add") {
		t.Errorf("clone on a machine of yours, without a terminal: %v, want how to do it", err)
	}
	if err := a.cloneOn(fleet.Machine{Name: "cloud-abc", Target: "cloud-abc", Pool: "cloud"}, r); err != nil {
		t.Fatalf("clone on a pool's machine: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "cloud-abc", rel, ".git")); err != nil {
		t.Errorf("not cloned to ~/%s on the pool's machine: %v", rel, err)
	}
}
