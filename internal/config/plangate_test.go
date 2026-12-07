package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanse/agentctl/internal/git"
)

// plan_gate: the home config sets it, a repo's section can turn it up or
// down, and the repo's own .agentctl.toml and -c can only make it stricter.
func TestPlanGateLayers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	_ = os.MkdirAll(filepath.Join(home, "agentctl"), 0o755)
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	repo := t.TempDir()
	load := func(name string) Config {
		t.Helper()
		cfg, err := Load(&git.Repo{Primary: repo, Checkout: repo, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}

	// Not set: off, for all work.
	cfg := load("app")
	if cfg.PlanGateLevel() != "off" || cfg.PlanGateOn(true) || cfg.PlanGateOn(false) || !strings.HasPrefix(cfg.PlanGateLine(), "off (from the default)") {
		t.Errorf("default: %q, line %q", cfg.PlanGateLevel(), cfg.PlanGateLine())
	}

	write(filepath.Join(home, "agentctl", "config.toml"), "plan_gate = \"unattended\"\n[repos.app]\nplan_gate = \"off\"\n")
	cfg = load("other")
	if cfg.PlanGateLevel() != "unattended" || cfg.PlanGateFrom != "config.toml" || !cfg.PlanGateOn(true) || cfg.PlanGateOn(false) {
		t.Errorf("top level: %q from %q", cfg.PlanGateLevel(), cfg.PlanGateFrom)
	}
	if cfg := load("app"); cfg.PlanGateLevel() != "off" || cfg.PlanGateFrom != "config.toml [repos.app]" {
		t.Errorf("repo section did not lower it: %q from %q", cfg.PlanGateLevel(), cfg.PlanGateFrom)
	}

	write(filepath.Join(home, "agentctl", "config.toml"), "plan_gate = \"unattended\"\n")
	write(filepath.Join(repo, ".agentctl.toml"), "plan_gate = \"off\"\n")
	cfg = load("app")
	if cfg.PlanGateLevel() != "unattended" || len(cfg.PlanGateLower) != 1 || !strings.Contains(cfg.PlanGateLine(), ".agentctl.toml asks for off") {
		t.Errorf(".agentctl.toml lowered it: %q %v", cfg.PlanGateLevel(), cfg.PlanGateLower)
	}
	write(filepath.Join(repo, ".agentctl.toml"), "plan_gate = \"all\"\n")
	if cfg := load("app"); cfg.PlanGateLevel() != "all" || cfg.PlanGateFrom != ".agentctl.toml" || !cfg.PlanGateOn(false) {
		t.Errorf(".agentctl.toml did not make it stricter: %q from %q", cfg.PlanGateLevel(), cfg.PlanGateFrom)
	}

	os.Remove(filepath.Join(repo, ".agentctl.toml"))
	cfg = load("app")
	if err := cfg.ApplyWorktree("plan_gate = \"off\"\n"); err != nil || cfg.PlanGateLevel() != "unattended" {
		t.Errorf("-c lowered it: %q, %v", cfg.PlanGateLevel(), err)
	}
	if err := cfg.ApplyWorktree("plan_gate = \"all\"\n"); err != nil || cfg.PlanGateLevel() != "all" || cfg.PlanGateFrom != "-c" {
		t.Errorf("-c did not make it stricter: %q, %v", cfg.PlanGateLevel(), err)
	}

	// A repo with no plan_gate above it may still turn it on.
	os.Remove(filepath.Join(home, "agentctl", "config.toml"))
	write(filepath.Join(repo, ".agentctl.toml"), "plan_gate = \"unattended\"\n")
	if cfg := load("app"); cfg.PlanGateLevel() != "unattended" || len(cfg.PlanGateLower) != 0 {
		t.Errorf(".agentctl.toml could not turn it on: %q %v", cfg.PlanGateLevel(), cfg.PlanGateLower)
	}

	for _, bad := range []string{"plan_gate = \"yes\"\n", "plan_gate = \"\"\n", "plan_gate = true\n"} {
		write(filepath.Join(repo, ".agentctl.toml"), bad)
		if _, err := Load(&git.Repo{Primary: repo, Checkout: repo, Name: "app"}); err == nil || !strings.Contains(err.Error(), "plan_gate") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}
