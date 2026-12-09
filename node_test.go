package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A repo that came to a machine another way than node clone: agents must
// not stop at Claude's trust question (#175). And ~/.claude.json, which
// Claude Code writes itself, is written only when something changes.
func TestTrustRepoForAgents(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	path := filepath.Join(home, ".claude.json")
	if err := os.WriteFile(path, []byte(`{"numStartups": 3, "projects": {"/other": {"hasTrustDialogAccepted": true}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(home, "dev", "repo")
	if claudeTrusted(repo) {
		t.Fatal("trusted before")
	}
	trustRepoForAgents(repo)
	if !claudeTrusted(repo) || !claudeTrusted("/other") {
		t.Fatal("repo not trusted, or the other one lost")
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), `"numStartups": 3`) {
		t.Errorf("lost Claude's own keys:\n%s", data)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	trustRepoForAgents(repo)
	if info, _ := os.Stat(path); !info.ModTime().Equal(old) {
		t.Error("wrote ~/.claude.json again for a repo it trusts already")
	}
}

// node join from plain ssh or cloud-init's runcmd has a PATH without
// ~/.local/bin; the watch service must find herdr anyway (#173).
func TestUnitPATH(t *testing.T) {
	cases := []struct {
		name, self, home, callers, want string
	}{
		{"plain ssh", "/home/dev/.local/bin/agentctl", "/home/dev", "/usr/local/bin:/usr/bin:/bin",
			"/home/dev/.local/bin:/usr/local/bin:/usr/bin:/bin:/usr/local/sbin:/usr/sbin:/sbin"},
		{"login shell, keeps the caller's tools", "/home/dev/.local/bin/agentctl", "/home/dev", "/home/dev/.local/bin:/home/dev/.local/share/mise/shims:/usr/bin",
			"/home/dev/.local/bin:/home/dev/.local/share/mise/shims:/usr/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/sbin:/bin"},
		{"agentctl elsewhere", "/opt/agentctl/agentctl", "/home/dev", "",
			"/opt/agentctl:/home/dev/.local/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"},
	}
	for _, c := range cases {
		if got := unitPATH(c.self, c.home, c.callers); got != c.want {
			t.Errorf("%s:\n got  %s\n want %s", c.name, got, c.want)
		}
	}
}

// A fresh Ubuntu VM: agentctl, herdr and claude are in ~/.local/bin, which
// only login shells have in PATH. Agents' shells must find them (#172).
func TestShellFindsLocalBin(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SHELL", bash)
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "agentctl-fake-agent"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	tools := []string{"sh", "agentctl-fake-agent"}

	if got, err := shellMisses(tools); err != nil || !slices.Equal(got, []string{"agentctl-fake-agent"}) {
		t.Fatalf("before: shellMisses = %v, %v, want only the one in ~/.local/bin", got, err)
	}

	if err := shellFindsLocalBin(); err != nil {
		t.Fatal(err)
	}
	if err := shellFindsLocalBin(); err != nil { // again: no second line
		t.Fatal(err)
	}
	rc, _ := os.ReadFile(filepath.Join(home, ".bashrc"))
	if n := strings.Count(string(rc), localBinRCLine); n != 1 {
		t.Fatalf(".bashrc has the line %d times, want 1:\n%s", n, rc)
	}
	if got, err := shellMisses(tools); err != nil || len(got) != 0 {
		t.Fatalf("after: shellMisses = %v, %v, want none", got, err)
	}

	// A shell that does not run is no "finds everything" (review of #183).
	t.Setenv("SHELL", filepath.Join(home, "no-such-shell"))
	if got, err := shellMisses(tools); err == nil {
		t.Fatalf("missing shell: shellMisses = %v and no error", got)
	}
	t.Setenv("SHELL", bash)

	// The line does not add the folder again when PATH has it already.
	out, err := exec.Command(bash, "-c", "PATH=\"$HOME/.local/bin:/usr/bin:/bin\"\n"+localBinRCLine+"\necho \"$PATH\"").Output()
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(out), "/.local/bin"); n != 1 {
		t.Fatalf("PATH has ~/.local/bin %d times: %s", n, out)
	}
}

func TestQuietSudoBanner(t *testing.T) {
	home := t.TempDir()
	if err := quietSudoBanner(home); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".sudo_as_admin_successful")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("no %s: %v", path, err)
	}
	// One that is there keeps what it has; again is fine.
	if err := os.WriteFile(path, []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := quietSudoBanner(home); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); string(data) != "mine\n" {
		t.Errorf("the file that was there now has %q", data)
	}
	if err := quietSudoBanner(filepath.Join(home, "gone")); err == nil {
		t.Error("no error for a home that is not there")
	}
}
