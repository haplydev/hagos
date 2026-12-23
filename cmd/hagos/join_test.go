package main

import (
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
)

func TestParseInviteArgs(t *testing.T) {
	o, err := parseInviteArgs([]string{"--group", "pool", "--account=personal", "--max-agents", "2", "--max-load", "0", "--repos", "app,,api", "--uses", "any", "--ttl", "7d", "--forget", "10m"})
	if err != nil {
		t.Fatal(err)
	}
	in := o.invite
	if in.Group != "pool" || in.Account != "personal" || in.MaxAgents != 2 || in.MaxLoad == nil || *in.MaxLoad != 0 || strings.Join(in.Repos, " ") != "app api" ||
		in.Uses != -1 || o.ttl != 7*24*time.Hour || in.Forget != 600 {
		t.Errorf("invite = %+v, ttl %s", in, o.ttl)
	}
	if o, err := parseInviteArgs(nil); err != nil || o.invite.Uses != 1 || o.ttl != time.Hour || o.invite.Forget != 0 || o.invite.MaxLoad != nil {
		t.Errorf("defaults = %+v, %v", o, err)
	}
	for _, bad := range [][]string{
		{"--uses", "0"}, {"--uses", "-3"}, {"--uses", "x"}, {"--ttl", "10s"}, {"--ttl", "soon"}, {"--forget", "30s"},
		{"--group", "any"}, {"--group"}, {"--max-agents", "-1"}, {"--max-load", "-1"}, {"--max-load", "nan"}, {"--max-load", "high"}, {"vm-1"}, {"--nope", "1"},
	} {
		if _, err := parseInviteArgs(bad); err == nil {
			t.Errorf("parseInviteArgs(%v) took it", bad)
		}
	}
}

// A group called like a machine could never be picked with --on.
func TestInviteGroupNamedLikeAMachine(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HAGOS_MACHINE", "hub-1")
	t.Setenv("HAGOS_MACHINES", "[]")
	a := &app{cfg: config.Config{Machines: map[string]config.MachineConfig{"vm-1": {Target: "dev@vm-1"}}}}
	for _, group := range []string{"hub-1", "vm-1"} {
		if err := a.machineInvite([]string{"--group", group}); err == nil || !strings.Contains(err.Error(), "a machine is called that") {
			t.Errorf("--group %s: %v", group, err)
		}
	}
	if len(fleet.Invites()) != 0 {
		t.Errorf("a refused invite was kept: %+v", fleet.Invites())
	}
}

func TestForgetText(t *testing.T) {
	for seconds, want := range map[int]string{0: "never", 600: "after 10m away", 3600: "after 1h away", 5400: "after 1h30m away", 90: "after 1m30s away"} {
		if got := forgetText(seconds); got != want {
			t.Errorf("forgetText(%d) = %q, want %q", seconds, got, want)
		}
	}
}

func TestParseJoinArgs(t *testing.T) {
	t.Setenv("HAGOS_JOIN_TOKEN", "")
	o, err := parseJoinArgs([]string{"100.64.0.1:8401", "tok", "--name", "Box 1", "--tunnel", "--no-watch"})
	if err != nil || o.hub != "100.64.0.1:8401" || o.token != "tok" || o.name != "box-1" || !o.tunnel || !o.noWatch {
		t.Errorf("join args = %+v, %v", o, err)
	}
	if _, err := parseJoinArgs([]string{"hub"}); err == nil || !strings.Contains(err.Error(), "HAGOS_JOIN_TOKEN") {
		t.Errorf("no token: %v", err)
	}
	t.Setenv("HAGOS_JOIN_TOKEN", " fromenv\n")
	if o, err := parseJoinArgs([]string{"hub"}); err != nil || o.token != "fromenv" {
		t.Errorf("token from the environment = %+v, %v", o, err)
	}
	// The whole command line, as the install script runs it: node join's
	// options get past Hagos' own.
	if o, err := parseArgs([]string{"node", "join", "100.64.0.1:8401", "--name", "box", "--no-watch"}); err != nil || !slices.Equal(o.args, []string{"node", "join", "100.64.0.1:8401", "--name", "box", "--no-watch"}) {
		t.Errorf("hagos node join --name box --no-watch: args %q, %v", o.args, err)
	}
	for _, bad := range [][]string{{}, {"hub", "tok", "more"}, {"hub", "tok", "--name"}, {"hub", "tok", "--name", "!!"}, {"hub", "tok", "--force"}} {
		if _, err := parseJoinArgs(bad); err == nil {
			t.Errorf("parseJoinArgs(%v) took it", bad)
		}
	}
}

// A machine joins a hub, is listed there, and leaves. Hub and machine are
// this process: the hub's side is its API on localhost, and tailscale is a
// script.
func TestNodeJoinAndLeave(t *testing.T) {
	state, cfgHome := t.TempDir(), t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("HAGOS_MACHINE", "hub-1")
	t.Setenv("HAGOS_MACHINES", "[]")
	t.Setenv("HAGOS_JOIN_TOKEN", "")
	ts := filepath.Join(t.TempDir(), "tailscale")
	script := "#!/bin/sh\ncase \"$1\" in whois) echo '{\"Node\":{\"StableID\":\"nBOX\",\"Name\":\"box.tail.ts.net.\"},\"UserProfile\":{\"LoginName\":\"you\"}}' ;; *) exit 1 ;; esac\n"
	if err := os.WriteFile(ts, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HAGOS_TAILSCALE", ts)
	srv := httptest.NewServer(fleet.NewAPIServer(fleet.APIDeps{Taken: func() []string { return []string{"hub-1"} }}).Handler())
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	token, _, err := fleet.NewInvite(fleet.Invite{Group: "pool", Uses: 1, Forget: 600}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	if err := nodeJoin([]string{addr, "wrong", "--no-watch"}); err == nil || !strings.Contains(err.Error(), "hagos machine invite") {
		t.Fatalf("a wrong token: %v", err)
	}
	if hubs := fleet.LoadHubs(); len(hubs) != 0 {
		t.Fatalf("a refused join left a hub: %+v", hubs)
	}
	for range 2 { // every boot
		if err := nodeJoin([]string{addr, token, "--name", "box", "--no-watch"}); err != nil {
			t.Fatal(err)
		}
	}
	name, _ := os.ReadFile(fleet.MachineNameFile())
	hubs := fleet.LoadHubs()
	if strings.TrimSpace(string(name)) != "box" || len(hubs) != 1 || hubs[0].ID != "nBOX" || hubs[0].Addr != addr {
		t.Fatalf("name %q, hubs %+v", name, hubs)
	}
	ms := fleet.Machines(config.Config{})
	if len(ms) != 2 || ms[1].Name != "box" || !ms[1].Member || ms[1].Cfg.Group != "pool" {
		t.Fatalf("machines = %+v", ms)
	}
	if err := nodeLeave(); err != nil {
		t.Fatal(err)
	}
	if len(fleet.Members()) != 0 || len(fleet.LoadHubs()) != 0 {
		t.Fatalf("after leave: members %+v, hubs %+v", fleet.Members(), fleet.LoadHubs())
	}
	if err := nodeLeave(); err != nil {
		t.Errorf("leave twice: %v", err)
	}

	// The machine cannot keep what it needs: the hub does not keep it either.
	token, _, err = fleet.NewInvite(fleet.Invite{Uses: 1}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	blocked := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocked, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", blocked)
	if err := nodeJoin([]string{addr, token, "--no-watch"}); err == nil || !strings.Contains(err.Error(), "taken back") {
		t.Fatalf("join without a config home: %v", err)
	}
	if len(fleet.Members()) != 0 {
		t.Errorf("a half join left a member: %+v", fleet.Members())
	}
}

// A bare machine joins and takes the setup: the hub's config, the tokens
// its invite carries, and the hub's build. Later the watch takes what
// changed (#165).
func TestNodeJoinTakesSetup(t *testing.T) {
	t.Setenv("LINEAR_API_KEY", "") // the watch sets it
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("HAGOS_MACHINE", "hub-1")
	t.Setenv("HAGOS_MACHINES", "[]")
	t.Setenv("HAGOS_JOIN_TOKEN", "")
	ts := filepath.Join(t.TempDir(), "tailscale")
	script := "#!/bin/sh\ncase \"$1\" in whois) echo '{\"Node\":{\"StableID\":\"nBOX\",\"Name\":\"box.tail.ts.net.\"},\"UserProfile\":{\"LoginName\":\"you\"}}' ;; *) exit 1 ;; esac\n"
	if err := os.WriteFile(ts, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HAGOS_TAILSCALE", ts)

	build := filepath.Join(t.TempDir(), "hagos-build")
	if err := os.WriteFile(build, []byte("the hub's build"), 0o755); err != nil {
		t.Fatal(err)
	}
	self := filepath.Join(t.TempDir(), "hagos")
	if err := os.WriteFile(self, []byte("an old build"), 0o755); err != nil {
		t.Fatal(err)
	}
	real := selfPath
	selfPath = func() (string, error) { return self, nil }
	t.Cleanup(func() { selfPath = real })

	hubConfig := hubStamp + "hub-1, Hagos x, %s\n# Written by hagos machine sync.\n\nharness = %q\n"
	harness := "claude"
	tokens := map[string]string{"LINEAR_API_KEY": "lin-1"}
	srv := httptest.NewServer(fleet.NewAPIServer(fleet.APIDeps{
		Taken: func() []string { return []string{"hub-1"} },
		Setup: fleet.SetupDeps{
			Setup: func(m fleet.Member) (fleet.Setup, error) {
				return fleet.Setup{
					Config:   fmt.Sprintf(hubConfig, time.Now().Format(time.RFC3339Nano), harness),
					Identity: []byte(`{}`),
					Tokens:   tokens,
				}, nil
			},
			Binary: func(goos, goarch string) (string, string, error) { return build, "20991231.2359-abc", nil },
		},
	}).Handler())
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")
	token, _, err := fleet.NewInvite(fleet.Invite{Account: "personal", Tokens: true, Uses: 1}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	if err := nodeJoin([]string{addr, token, "--no-watch"}); err != nil {
		t.Fatal(err)
	}
	hubToml := filepath.Join(config.ConfigHome(), config.HubConfigFile)
	if data, _ := os.ReadFile(hubToml); !strings.Contains(string(data), `harness = "claude"`) {
		t.Fatalf("hub.toml = %q", data)
	}
	if got := readSecrets()["LINEAR_API_KEY"]; got != "lin-1" {
		t.Fatalf("token = %q", got)
	}
	if data, _ := os.ReadFile(self); string(data) != "the hub's build" {
		t.Fatalf("Hagos = %q, want the hub's build", data)
	}

	// The watch: only the stamp changed, so hub.toml stays; then the config.
	before, _ := os.ReadFile(hubToml)
	(&hubSync{}).tick()
	if after, _ := os.ReadFile(hubToml); string(after) != string(before) {
		t.Fatal("hub.toml written again for a new stamp only")
	}
	harness = "codex"
	(&hubSync{}).tick()
	if data, _ := os.ReadFile(hubToml); !strings.Contains(string(data), `harness = "codex"`) {
		t.Fatalf("hub.toml after a change on the hub = %q", data)
	}

	// The hub gives no tokens any more (the member joined again with an
	// invite without them): the ones it gave go.
	tokens = nil
	(&hubSync{}).tick()
	if got, ok := readSecrets()["LINEAR_API_KEY"]; ok {
		t.Fatalf("a token the hub no longer gives is still here: %q", got)
	}
	if os.Getenv("LINEAR_API_KEY") != "" {
		t.Error("the watch still has the token in its environment")
	}
}
