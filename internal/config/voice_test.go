package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/git"
)

func TestVoiceOnlyOnHub(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const settings = "[voice]\nlanguage = \"Norwegian\"\nmonthly_minutes = 20\n"
	home := filepath.Join(ConfigHome(), "config.toml")

	// The hub's config on another machine does not say who hears you there.
	write(filepath.Join(ConfigHome(), HubConfigFile), settings)
	cfg, err := Load(nil)
	if err != nil || cfg.Voice != DefaultVoice() || strings.Contains(Format(cfg), "[voice]") {
		t.Fatalf("from the hub: %+v, %v", cfg.Voice, err)
	}

	write(home, settings)
	want := DefaultVoice()
	want.Language, want.MonthlyMinutes = "Norwegian", 20
	if cfg, err = Load(nil); err != nil || cfg.Voice != want {
		t.Fatalf("home: %+v, %v", cfg.Voice, err)
	}
	// What hagos config prints loads again as the same.
	out := Format(cfg)
	i := strings.Index(out, "[voice]")
	if i < 0 {
		t.Fatalf("hagos config does not show [voice]: %s", out)
	}
	table, _, _ := strings.Cut(out[i:], "\n\n")
	write(home, table+"\n")
	if again, err := Load(nil); err != nil || again.Voice != want {
		t.Errorf("%s\nloads as %+v, %v", table, again.Voice, err)
	}

	if text, err := ExportText(settings, nil); err != nil || strings.Contains(text, "voice") {
		t.Errorf("goes to other machines: %q, %v", text, err)
	}
	if err := cfg.ApplyWorktree(settings); err == nil {
		t.Error("a worktree can set it")
	}

	for _, bad := range []string{
		"voice = 1", "[voice]\nkey = 'sk-secret'", "[voice]\nmonthly_minutes = 0", "[voice]\nbrain = ''",
		"[voice]\nbrain_url = 'localhost:8080'", "[voice]\nbrain_url = 'https://me:sk-secret@host/v1'", "[repos.app.voice]\nvoice = 'x'",
	} {
		write(home, bad)
		if _, err := Load(nil); err == nil || !strings.Contains(err.Error(), "voice") || strings.Contains(err.Error(), "sk-secret") {
			t.Errorf("%q: %v", bad, err)
		}
	}

	write(home, "")
	repo := &git.Repo{Name: "app", Primary: t.TempDir()}
	write(filepath.Join(repo.Primary, "hagos.toml"), settings)
	if _, err := Load(repo); err == nil || !strings.Contains(err.Error(), "voice") {
		t.Errorf("a repo can set it: %v", err)
	}
	write(RepoFile("other"), settings)
	if _, err := Load(nil); err == nil || !strings.Contains(err.Error(), "voice") {
		t.Errorf("a repo file can set it: %v", err)
	}
}
