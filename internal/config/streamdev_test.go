package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/git"
)

func TestExpandPieceURLs(t *testing.T) {
	vars := map[string]string{"PORT": "4010", "env.API": "http://old", "ws.api.url": "https://x.api.local", "ws.my.app.url": "https://x.my-app.local"}
	for in, want := range map[string]string{
		"{ws.api.url:https://api.local}/v1":       "https://x.api.local/v1",
		"{ws.auth.url:https://auth.local:8443}/x": "https://auth.local:8443/x",
		"{ws.auth.url:{env.API}}/v1":              "http://old/v1",
		"{ws.auth.url:http://localhost:{PORT}}":   "http://localhost:4010",
		"{ws.auth.url:}":                          "",
		"{ws.my.app.url:x}":                       "https://x.my-app.local",
		"{ws.api.url:a} {ws.auth.url:b} {PORT}":   "https://x.api.local b 4010",
		"{ws.auth.url}":                           "{ws.auth.url}",
		"{ws.api} {PORT}":                         "{ws.api} 4010",
	} {
		if got := Expand(in, vars); got != want {
			t.Errorf("%s = %q, want %q", in, got, want)
		}
	}
	if got := PieceURLs("{ws.api.url:a} {url} {ws.auth.url:{env.X}}"); !slices.Equal(got, []string{"api", "auth"}) {
		t.Errorf("PieceURLs = %q", got)
	}
}

// The app would get the placeholder itself, so the config says it.
func TestPieceURLNeedsAnAddress(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	file := filepath.Join(home, "hagos", "config.toml")
	os.MkdirAll(filepath.Dir(file), 0o755)
	load := func(text string) error {
		os.WriteFile(file, []byte(text), 0o644)
		_, err := Load(nil)
		return err
	}

	for key, text := range map[string]string{
		"env.API_URL": `env = {API_URL = "{ws.api.url}"}`,
		"files.a":     `files = {a = "{ws.api.url}"}`,
		"dev":         `dev = "serve {ws.api.url}"`,
		"prepare":     `prepare = ["x {ws.api.url}"]`,
	} {
		if err := load(text); err == nil || !strings.Contains(err.Error(), key+": {ws.api.url} needs the address") {
			t.Errorf("%s: %v", text, err)
		}
	}
	if err := load(`env = {API_URL = "{ws.api.url:https://api.local}"}`); err != nil {
		t.Error(err)
	}
}

func TestStreamDevRecord(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := t.TempDir()
	r := &git.Repo{Primary: filepath.Join(dir, "shop"), Name: "shop"}
	wt := filepath.Join(dir, "shop", ".worktrees", "a")
	vars := func() map[string]string { return TemplateVars(r, Default(), wt, "b", "a") }

	if _, ok := vars()["ws.api.url"]; ok {
		t.Error("an address with no record")
	}
	if err := SaveStreamDev(StreamDev{Path: wt, Stream: "s", Repo: "shop", URLs: map[string]string{"api": "http://x"}}); err != nil {
		t.Fatal(err)
	}
	if got := vars()["ws.api.url"]; got != "http://x" {
		t.Errorf("ws.api.url = %q", got)
	}
	if got := StreamDevs("s"); len(got) != 1 || len(StreamDevs("other")) != 0 {
		t.Errorf("StreamDevs = %+v", got)
	}

	for range 2 { // also when it is gone
		if err := ForgetStreamDev(wt); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := LoadStreamDev(wt); ok {
		t.Error("the record is still there")
	}
}
