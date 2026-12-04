package mux

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestLadybirdBinary(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("LADYBIRD_BINARY", "")
	old := ladybirdApps
	t.Cleanup(func() { ladybirdApps = old })
	ladybirdApps = []string{"~/Applications/Ladybird.app"}
	if _, err := ladybirdBinary(); err == nil {
		t.Error("no build: want an error")
	}
	build := filepath.Join(home, "src/ladybird/Build/release/bin/Ladybird.app/Contents/MacOS/Ladybird")
	if err := os.MkdirAll(filepath.Dir(build), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(build, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := ladybirdBinary(); err != nil || got != build {
		t.Errorf("source build: got %q, %v", got, err)
	}
	app := filepath.Join(home, "Applications/Ladybird.app/Contents/MacOS/Ladybird")
	if err := os.MkdirAll(filepath.Dir(app), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(app, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, _ := ladybirdBinary(); got != build {
		t.Errorf("a source build wins over the app: got %q", got)
	}
	_ = os.Remove(build)
	if got, _ := ladybirdBinary(); got != app {
		t.Errorf("the app: got %q", got)
	}
	t.Setenv("LADYBIRD_BINARY", "/opt/lb")
	if got, _ := ladybirdBinary(); got != "/opt/lb" {
		t.Errorf("LADYBIRD_BINARY wins: got %q", got)
	}
}

func TestLadybirdCommand(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", "/data")
	got := ladybirdCommand("/lb", "https://a.repo.local", "/ca.pem")
	want := []string{
		"/lb", "--headless=terminal", "--device-pixel-ratio=2",
		"--profile-path=/data/ladybird-terminal-profile", "--certificate=/ca.pem", "https://a.repo.local",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
	if got := ladybirdCommand("/lb", "http://localhost:3000", ""); slices.ContainsFunc(got, func(s string) bool {
		return strings.HasPrefix(s, "--certificate")
	}) {
		t.Errorf("http needs no certificate: %q", got)
	}
}

func TestLadybirdOpen(t *testing.T) {
	got, err := ladybirdOpen("http://a.repo.local/x?y=1")
	if err != nil || got != "\x1b_ladybird;open;http://a.repo.local/x?y=1\x1b\\" {
		t.Errorf("got %q, %v", got, err)
	}
	// An escape in the URL would end the command early and reach the page.
	if _, err := ladybirdOpen("http://a/\x1b\\x"); err == nil {
		t.Error("escape in the URL: want an error")
	}
	// The URL from share.json can be written by the agent: no options.
	for _, bad := range []string{"--remote-debugging", "file:///etc/passwd", "javascript:alert(1)"} {
		if _, err := ladybirdOpen(bad); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

func TestIsLadybird(t *testing.T) {
	for fg, want := range map[string]bool{"Ladybird": true, "/x/Ladybird.app/Contents/MacOS/Ladybird": true, "ladybird": true, "Hub": true, "zsh": false, "": false} {
		if got := isLadybird(fg); got != want {
			t.Errorf("%q: got %v", fg, got)
		}
	}
}

func TestLadybirdURL(t *testing.T) {
	if url, cert := LadybirdURL("http://a.repo.local", "http://localhost:3000", nil); url != "http://a.repo.local" || cert != "" {
		t.Errorf("http: got %q, %q", url, cert)
	}
	if url, cert := LadybirdURL("https://a.repo.local", "http://localhost:3000", func() (string, error) { return "/ca/bundle.pem", nil }); url != "https://a.repo.local" || cert != "/ca/bundle.pem" {
		t.Errorf("https ok: got %q, %q", url, cert)
	}
	if url, cert := LadybirdURL("https://a.repo.local", "http://localhost:3000", func() (string, error) { return "", errors.New("boom") }); url != "http://localhost:3000" || cert != "" {
		t.Errorf("https fallback: got %q, %q", url, cert)
	}
}

func TestBrowserName(t *testing.T) {
	for in, want := range map[string]string{"": "", "ladybird": "ladybird", "Ladybird": "ladybird", "none": "none", "None": "none", "NONE": "none"} {
		if got, err := BrowserName(in); err != nil || got != want {
			t.Errorf("%q: got %q, %v", in, got, err)
		}
	}
	for _, bad := range []string{"netscape", " none", "no"} {
		if _, err := BrowserName(bad); err == nil || !strings.Contains(err.Error(), `"none"`) {
			t.Errorf("%q: got %v", bad, err)
		}
	}
}
