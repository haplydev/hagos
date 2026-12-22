package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
	"github.com/haplydev/hagos"
)

func TestMachineHerdrConfig(t *testing.T) {
	cfg := machineHerdrConfig()
	var parsed struct {
		UI struct {
			TabBarRight []map[string]any `toml:"tab_bar_right"`
		} `toml:"ui"`
		Keys struct {
			Command []map[string]any `toml:"command"`
		} `toml:"keys"`
	}
	if _, err := toml.Decode(cfg, &parsed); err != nil {
		t.Fatalf("not TOML: %v\n%s", err, cfg)
	}
	if len(parsed.UI.TabBarRight) != 1 || parsed.UI.TabBarRight[0]["command"] != "~/.config/herdr/hagos-pr-status.sh" {
		t.Errorf("tab_bar_right: %v", parsed.UI.TabBarRight)
	}
	if len(parsed.Keys.Command) != 1 || parsed.Keys.Command[0]["command"] != "~/.config/herdr/hagos-destroy.sh" {
		t.Errorf("keys: %v", parsed.Keys.Command)
	}
	if strings.Contains(cfg, "--web") || strings.Contains(cfg, "Add them to") {
		t.Errorf("browser key or the Mac's header left in:\n%s", cfg)
	}
}

func TestSetupHerdr(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/usr/bin:/bin") // no herdr to reload
	dir := filepath.Join(home, ".config", "herdr")

	// A new machine: the scripts and a config.
	if err := setupHerdr(); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]byte{"hagos-pr-status.sh": hagos.HerdrPRStatusScript, "hagos-destroy.sh": hagos.HerdrDestroyScript} {
		info, err := os.Stat(filepath.Join(dir, name))
		got, _ := os.ReadFile(filepath.Join(dir, name))
		if err != nil || info.Mode()&0o111 == 0 || !bytes.Equal(got, want) {
			t.Errorf("%s: %v, mode %v", name, err, info)
		}
	}
	cfg := filepath.Join(dir, "config.toml")
	if got, _ := os.ReadFile(cfg); string(got) != machineHerdrConfig() {
		t.Errorf("config:\n%s", got)
	}

	// Your own config is left as it is; an old script is updated.
	if err := os.WriteFile(cfg, []byte("[ui]\nmine = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hagos-pr-status.sh"), []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if err := setupHerdr(); err != nil {
			t.Error(err)
		}
	})
	if got, _ := os.ReadFile(cfg); string(got) != "[ui]\nmine = true\n" {
		t.Errorf("your config changed:\n%s", got)
	}
	if !strings.Contains(out, "is yours") || !strings.Contains(out, "Destroy key") {
		t.Errorf("no hints: %q", out)
	}
	// A config with both gives no hint.
	if err := os.WriteFile(cfg, []byte(machineHerdrConfig()), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := captureStdout(t, func() { _ = setupHerdr() }); out != "" {
		t.Errorf("hint for a config that has both: %q", out)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "hagos-pr-status.sh")); !bytes.Equal(got, hagos.HerdrPRStatusScript) {
		t.Error("old script not updated")
	}
}
