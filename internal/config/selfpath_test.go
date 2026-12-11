package config

import (
	"os"
	"path/filepath"
	"testing"
)

// brewTree makes prefix/<dir> with an executable hagos in it, and the
// links given (link → target, both under prefix).
func brewTree(t *testing.T, file string, links map[string]string) string {
	t.Helper()
	prefix, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(prefix, file)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for link, target := range links {
		l := filepath.Join(prefix, link)
		if err := os.MkdirAll(filepath.Dir(l), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(prefix, target), l); err != nil {
			t.Fatal(err)
		}
	}
	return prefix
}

func TestStablePathFormula(t *testing.T) {
	prefix := brewTree(t, "Cellar/hagos/0.1.0/bin/hagos", map[string]string{
		"opt/hagos": "Cellar/hagos/0.1.0",
		"bin/hagos": "Cellar/hagos/0.1.0/bin/hagos",
	})
	want := filepath.Join(prefix, "opt/hagos/bin/hagos")
	for _, from := range []string{"bin/hagos", "Cellar/hagos/0.1.0/bin/hagos", "opt/hagos/bin/hagos"} {
		if got := StablePath(filepath.Join(prefix, from)); got != want {
			t.Errorf("StablePath(%s) = %s, want %s", from, got, want)
		}
	}
}

func TestStablePathCask(t *testing.T) {
	prefix := brewTree(t, "Caskroom/hagos/0.1.0/hagos", map[string]string{
		"bin/hagos": "Caskroom/hagos/0.1.0/hagos",
	})
	want := filepath.Join(prefix, "bin/hagos")
	for _, from := range []string{"bin/hagos", "Caskroom/hagos/0.1.0/hagos"} {
		if got := StablePath(filepath.Join(prefix, from)); got != want {
			t.Errorf("StablePath(%s) = %s, want %s", from, got, want)
		}
	}
}

// Without the link Homebrew makes (another tool's folder that happens to be
// called Cellar, or a cask whose binary was not linked), the real path.
func TestStablePathNoHomebrewLink(t *testing.T) {
	prefix := brewTree(t, "Caskroom/hagos/0.1.0/hagos", nil)
	p := filepath.Join(prefix, "Caskroom/hagos/0.1.0/hagos")
	if got := StablePath(p); got != p {
		t.Errorf("StablePath = %s, want %s", got, p)
	}
	prefix = brewTree(t, "Cellar/hagos", nil) // too short to be a keg
	p = filepath.Join(prefix, "Cellar/hagos")
	if got := StablePath(p); got != p {
		t.Errorf("StablePath = %s, want %s", got, p)
	}
}

// make install's ~/.local/bin/agentctl → hagos: the link is followed.
func TestStablePathFollowsOtherLinks(t *testing.T) {
	prefix := brewTree(t, "bin/hagos", map[string]string{"bin/agentctl": "bin/hagos"})
	want := filepath.Join(prefix, "bin/hagos")
	if got := StablePath(filepath.Join(prefix, "bin/agentctl")); got != want {
		t.Errorf("StablePath = %s, want %s", got, want)
	}
	if got := StablePath(filepath.Join(prefix, "missing")); got != filepath.Join(prefix, "missing") {
		t.Errorf("StablePath of a missing file = %s", got)
	}
}
