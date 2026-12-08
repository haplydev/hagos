package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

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

	if got := shellMisses(tools); !slices.Equal(got, []string{"agentctl-fake-agent"}) {
		t.Fatalf("before: shellMisses = %v, want only the one in ~/.local/bin", got)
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
	if got := shellMisses(tools); len(got) != 0 {
		t.Fatalf("after: shellMisses = %v, want none", got)
	}

	// The line does not add the folder again when PATH has it already.
	out, err := exec.Command(bash, "-c", "PATH=\"$HOME/.local/bin:/usr/bin:/bin\"\n"+localBinRCLine+"\necho \"$PATH\"").Output()
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(out), "/.local/bin"); n != 1 {
		t.Fatalf("PATH has ~/.local/bin %d times: %s", n, out)
	}
}
