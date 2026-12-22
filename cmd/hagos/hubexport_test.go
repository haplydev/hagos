package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
)

// What only the hub uses, and the repos a machine does not take, stay off
// the machine however the TOML is written: tables, dotted keys, inline
// tables, a repo's tables apart from each other.
func TestHubConfigForLayouts(t *testing.T) {
	plugins := map[string]string{
		"table":  "[plugins.ntfy]\ntopic_url = \"https://ntfy.sh/SECRET-topic\"\n",
		"dotted": "plugins.ntfy.topic_url = \"https://ntfy.sh/SECRET-topic\"\n",
		"inline": "plugins = { ntfy = { topic_url = \"https://ntfy.sh/SECRET-topic\" } }\n",
	}
	pools := map[string]string{
		"table":  "[pools.cloud]\ncreate = \"HCLOUD_TOKEN=SECRET-cloud c\"\ndestroy = \"d\"\nmax = 1\n",
		"dotted": "pools.cloud.create = \"HCLOUD_TOKEN=SECRET-cloud c\"\npools.cloud.destroy = \"d\"\npools.cloud.max = 1\n",
		"inline": "pools = { cloud = { create = \"HCLOUD_TOKEN=SECRET-cloud c\", destroy = \"d\", max = 1 } }\n",
	}
	repos := map[string]string{
		// [repos.camino.env] after another repo: cutting the text by
		// tables took it along.
		"apart":  "[repos.camino]\naccount = \"work\"\ndev = \"SECRET-dev\"\n\n[repos.hobby]\ndev = \"npm run dev\"\n\n[repos.camino.env]\nKEY = \"SECRET-env\"\n",
		"dotted": "[repos.hobby]\ndev = \"npm run dev\"\n\n[repos]\ncamino.account = \"work\"\ncamino.dev = \"SECRET-dev\"\ncamino.env.KEY = \"SECRET-env\"\n",
		"inline": "[repos]\ncamino = { account = \"work\", dev = \"SECRET-dev\", env = { KEY = \"SECRET-env\" } }\nhobby = { dev = \"npm run dev\" }\n",
		"quoted": "[repos.\"camino\"]\naccount = \"work\"\ndev = \"SECRET-dev\"\n[repos.\"camino\".env]\nKEY = \"SECRET-env\"\n[repos.hobby]\ndev = \"npm run dev\"\n",
	}
	vm := fleet.Machine{Name: "vm-1", Cfg: config.MachineConfig{Account: "personal"}}
	for pn, p := range plugins {
		for qn, q := range pools {
			for rn, r := range repos {
				dir := t.TempDir()
				t.Setenv("XDG_CONFIG_HOME", dir)
				// Top-level keys first: after a [table] they would be in it.
				text := "harness = \"claude-code\"\napi_listen = \"100.64.0.1:8401\"\n" + p + q + r
				if strings.HasPrefix(p, "[") {
					text = "harness = \"claude-code\"\napi_listen = \"100.64.0.1:8401\"\n" + q + r + p
					if strings.HasPrefix(q, "[") {
						text = "harness = \"claude-code\"\napi_listen = \"100.64.0.1:8401\"\n" + r + p + q
					}
				} else if strings.HasPrefix(q, "[") {
					text = "harness = \"claude-code\"\napi_listen = \"100.64.0.1:8401\"\n" + p + r + q
				}
				if err := config.ValidTOML(text); err != nil {
					t.Fatalf("%s/%s/%s: the test's TOML: %v\n%s", pn, qn, rn, err, text)
				}
				_ = os.MkdirAll(filepath.Join(dir, "hagos"), 0o700)
				if err := os.WriteFile(filepath.Join(dir, "hagos", "config.toml"), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
				got, err := (&app{}).hubConfigFor(vm)
				if err != nil {
					t.Fatalf("%s/%s/%s: %v", pn, qn, rn, err)
				}
				for _, bad := range []string{"SECRET", "ntfy", "pools", "api_listen", "camino"} {
					if strings.Contains(got, bad) {
						t.Errorf("plugins %s, pools %s, repos %s: %q went along:\n%s", pn, qn, rn, bad, got)
					}
				}
				if !strings.Contains(got, "npm run dev") || !strings.Contains(got, "claude-code") || !strings.HasPrefix(got, hubStamp) {
					t.Errorf("%s/%s/%s: what the machine takes is missing:\n%s", pn, qn, rn, got)
				}
				if err := config.ValidTOML(got); err != nil {
					t.Error(err)
				}
			}
		}
	}
}

// A repo whose config does not load is left out: nobody can tell whether
// the machine takes it.
func TestHubConfigForLeavesOutWhatItCannotTell(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	home := filepath.Join(dir, "hagos")
	_ = os.MkdirAll(filepath.Join(home, "repos"), 0o700)
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("[repos.hobby]\ndev = \"npm run dev\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// account is not a string: the repo's config does not load.
	if err := os.WriteFile(filepath.Join(home, "repos", "camino.toml"), []byte("account = 7\ndev = \"SECRET-dev\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := (&app{}).hubConfigFor(fleet.Machine{Name: "vm-1", Cfg: config.MachineConfig{Account: "personal"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "SECRET") || !strings.Contains(got, "npm run dev") {
		t.Errorf("hub config:\n%s", got)
	}
}

// hub.toml is for this machine's user only, also when one was there before
// for anyone to read.
func TestWriteHubConfigOwnerOnly(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	path := filepath.Join(config.ConfigHome(), config.HubConfigFile)
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte("harness = \"codex\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeHubConfig([]byte("harness = \"claude-code\"\n")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("hub.toml mode %v, want 0600", info.Mode().Perm())
	}
	if data, _ := os.ReadFile(path); string(data) != "harness = \"claude-code\"\n" {
		t.Errorf("hub.toml = %q", data)
	}
}
