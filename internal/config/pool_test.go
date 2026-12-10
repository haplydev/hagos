package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/git"
)

func TestPoolConfig(t *testing.T) {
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
	const good = "[pools.hetzner]\ncreate = \"make-vm\"\ndestroy = \"rm-vm\"\nmax = 20\nidle = \"5m\"\naccount = \"personal\"\nmax_agents = 2\n"
	write("config.toml", good)
	cfg, err := Load(&git.Repo{})
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Pools["hetzner"]
	if p.Create != "make-vm" || p.Max != 20 || p.IdleTime() != 5*time.Minute || p.BootTime() != PoolBoot || p.MaxAgents != 2 {
		t.Errorf("pool = %+v", p)
	}

	// A hub's pools stay on the hub: in hub.toml they are dropped, also
	// ones this Hagos would not take.
	write("config.toml", "")
	write(HubConfigFile, good+"[pools.broken]\nmax = 0\n")
	if cfg, err := Load(&git.Repo{}); err != nil || len(cfg.Pools) != 0 {
		t.Errorf("hub.toml with pools: %v, %v; want none", cfg.Pools, err)
	}
	write(HubConfigFile, "")

	for _, c := range []struct{ text, want string }{
		{"[pools.x]\ndestroy = \"d\"\nmax = 1\n", "needs create and destroy"},
		{"[pools.x]\ncreate = \"c\"\ndestroy = \"d\"\n", "max"},
		{"[pools.x]\ncreate = \"c\"\ndestroy = \"d\"\nmax = 1\nidle = \"30s\"\n", "at least 2m"},
		{"[pools.x]\ncreate = \"c\"\ndestroy = \"d\"\nmax = 1\nboot = \"soon\"\n", "boot"},
		{"[pools.Big]\ncreate = \"c\"\ndestroy = \"d\"\nmax = 1\n", "lower case"},
		{"[pools.any]\ncreate = \"c\"\ndestroy = \"d\"\nmax = 1\n", "not local, any or all"},
		{"[pools.x]\ncreate = \"c\"\ndestroy = \"d\"\nmax = 1\ncolour = 1\n", "colour"},
		{"[repos.myrepo.pools.x]\ncreate = \"c\"\n", "top level"},
		{"pools.x.create = \"c\"\npools.x.destroy = \"d\"\npools.x.max = 1\n", "[pools.<name>] table"},
		{"pools = { x = { create = \"c\", destroy = \"d\", max = 1 } }\n", "[pools.<name>] table"},
	} {
		write("config.toml", c.text)
		if _, err := Load(&git.Repo{}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: err = %v, want %q", c.text, err, c.want)
		}
	}

	// A repo must not make you run programs.
	write("config.toml", "")
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, ".hagos.toml"), []byte(good), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(&git.Repo{Primary: repo, Checkout: repo, Name: "r"}); err == nil || !strings.Contains(err.Error(), "home config") {
		t.Errorf(".hagos.toml with pools: %v, want an error", err)
	}
}

func TestRemovePools(t *testing.T) {
	text := "harness = \"claude-code\"\n\n# the cloud\n[pools.hetzner]\ncreate = \"x\"\n\n[repos.app]\ndev = \"make\"\n\n[pools.fly]\ncreate = \"[pools.not-a-header]\"\n[pools.fly.extra]\na = 1\n"
	text += "\n[pools]\ndocker = { create = \"c\" }\n"
	got := RemovePools(text)
	want := "harness = \"claude-code\"\n\n[repos.app]\ndev = \"make\"\n"
	if got != want {
		t.Errorf("RemovePools =\n%s\nwant\n%s", got, want)
	}
	if err := ValidTOML(got); err != nil {
		t.Error(err)
	}
}

func TestRemoveTopKey(t *testing.T) {
	text := "harness = \"claude-code\"\napi_listen = \"127.0.0.1:8401\"\n\n[repos.app]\napi_listen = \"keep-in-table\"\n"
	got := RemoveTopKey(text, "api_listen")
	want := "harness = \"claude-code\"\n\n[repos.app]\napi_listen = \"keep-in-table\"\n"
	if got != want {
		t.Errorf("RemoveTopKey =\n%s\nwant\n%s", got, want)
	}
}

func TestPoolLastTestAt(t *testing.T) {
	loc := time.FixedZone("x", 3600)
	p := PoolConfig{Test: []string{"03:00", "15:30"}}
	for _, c := range []struct{ now, want string }{
		{"2026-12-10 02:59", "2026-12-09 15:30"}, // before today's first: yesterday's last
		{"2026-12-10 03:00", "2026-12-10 03:00"},
		{"2026-12-10 12:00", "2026-12-10 03:00"},
		{"2026-12-10 23:00", "2026-12-10 15:30"},
	} {
		now, _ := time.ParseInLocation("2006-01-02 15:04", c.now, loc)
		if got := p.LastTestAt(now).Format("2006-01-02 15:04"); got != c.want {
			t.Errorf("at %s: %s, want %s", c.now, got, c.want)
		}
	}
	if !(PoolConfig{}).LastTestAt(time.Now()).IsZero() {
		t.Error("no test times: not zero")
	}
	if err := checkPool("cloud", PoolConfig{Create: "c", Destroy: "d", Max: 1, Test: []string{"3am"}}); err == nil || !strings.Contains(err.Error(), "test") {
		t.Errorf("bad test time: %v", err)
	}
}
