package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
)

func TestPoolMachineNote(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	task := parseTask([]string{"fix", "it"}, "", config.Default())
	if p := task.Prompt(config.Default(), nil, nil); strings.Contains(p, "throwaway VM") {
		t.Fatalf("a machine no pool made gets the note:\n%s", p)
	}
	if err := savePoolName("hetzner"); err != nil {
		t.Fatal(err)
	}
	if fleet.ThisPool() != "hetzner" {
		t.Fatalf("ThisPool = %q", fleet.ThisPool())
	}
	if p := task.Prompt(config.Default(), nil, nil); !strings.Contains(p, "throwaway VM that Hagos made for this work, from pool hetzner") || !strings.Contains(p, "install it and go on") {
		t.Fatalf("no note on a pool machine:\n%s", p)
	}
	// A sync from a hub that says no pool takes it away; again is no error.
	for range 2 {
		if err := savePoolName(""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(fleet.PoolNameFile()); !os.IsNotExist(err) || fleet.ThisPool() != "" {
		t.Fatalf("pool file left: %v, %q", err, fleet.ThisPool())
	}
}

func TestIdentityCarriesPool(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if id := identityFor(fleet.Machine{Name: "hetzner-abc", Pool: "hetzner"}); id.Pool != "hetzner" {
		t.Errorf("pool machine: %+v", id)
	}
	if id := identityFor(fleet.Machine{Name: "vm-1"}); id.Pool != "" {
		t.Errorf("added machine: %+v", id)
	}
}

func TestStuckReason(t *testing.T) {
	_, wt, run := gitRepoWithOrigin(t)
	// No agent log here: the reason is the plain one.
	if got := stuckReason("claude", wt, ""); got != "it stopped before its work was pushed" {
		t.Errorf("a branch never pushed: %q", got)
	}
	os.WriteFile(filepath.Join(wt, "b.txt"), []byte("b\n"), 0o644)
	run(wt, "add", ".")
	run(wt, "commit", "-qm", "Add b")
	run(wt, "push", "-q", "-u", "origin", "you/feat")
	if got := stuckReason("claude", wt, ""); got != "" {
		t.Errorf("all pushed: %q", got)
	}
	os.WriteFile(filepath.Join(wt, "a.txt"), []byte("changed\n"), 0o644)
	if got := stuckReason("claude", wt, ""); got == "" {
		t.Error("a change not committed is not stuck")
	}
	run(wt, "commit", "-qam", "Change a")
	if got := stuckReason("claude", wt, ""); got == "" {
		t.Error("a commit not pushed is not stuck")
	}
	// Files no one added (build output) do not count.
	run(wt, "push", "-q")
	os.WriteFile(filepath.Join(wt, "out.bin"), []byte("x"), 0o644)
	if got := stuckReason("claude", wt, ""); got != "" {
		t.Errorf("an untracked file: %q", got)
	}
}

func TestLastParagraph(t *testing.T) {
	for in, want := range map[string]string{
		"Did the work.\n\nGo is missing.\nShould I install it?\n\n": "Go is missing.\nShould I install it?",
		"one":      "one",
		"  \n\n  ": "",
	} {
		if got := lastParagraph(in); got != want {
			t.Errorf("lastParagraph(%q) = %q, want %q", in, got, want)
		}
	}
}

// An agent that was not told to ship ends with commits that are not
// pushed: that is its normal end, not a stop.
func TestAskedToShip(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "hagos"), 0o755)
	primary, wt, _ := gitRepoWithOrigin(t)
	a := &app{cfg: config.Default()}
	if a.askedToShip(wt) {
		t.Error("auto_ship off (the default): asked to ship")
	}
	os.WriteFile(filepath.Join(home, "hagos", "config.toml"), []byte("auto_ship = true\n"), 0o644)
	if !a.askedToShip(wt) {
		t.Error("auto_ship = true: not asked to ship")
	}
	os.WriteFile(filepath.Join(primary, ".hagos.toml"), []byte("autonomy = \"local\"\n"), 0o644)
	if a.askedToShip(wt) {
		t.Error("autonomy = local: asked to ship")
	}
	if a.askedToShip(t.TempDir()) {
		t.Error("not a git repo: asked to ship")
	}
}
