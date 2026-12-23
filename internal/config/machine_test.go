package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/git"
)

func TestMaxLoad(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "hagos"), 0o755); err != nil {
		t.Fatal(err)
	}
	load := func(line string) (Config, error) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(home, "hagos", "config.toml"), []byte("[machines.local]\n"+line+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return Load(&git.Repo{})
	}

	for line, want := range map[string]float64{"": DefaultMaxLoad, "max_load = 3": 3, "max_load = 1.5": 1.5, "max_load = 0": 0} {
		cfg, err := load(line)
		if got := cfg.Machines["local"].LoadLimit(); err != nil || got != want {
			t.Errorf("%q: %v, %v; want %v", line, got, err, want)
		}
	}
	for _, line := range []string{"max_load = -1", "max_load = nan", "max_load = inf"} {
		if _, err := load(line); err == nil || !strings.Contains(err.Error(), "machines.local: max_load") {
			t.Errorf("%q: %v, want an error that names it", line, err)
		}
	}
}
