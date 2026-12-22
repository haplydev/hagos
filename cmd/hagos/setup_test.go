package main

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/haplydev/hagos"
)

// The mods Claude Code installs come with the binary (a Homebrew install
// has no checkout): each with its plugin.json and hooks, and no tests.
func TestClaudeModsEmbedded(t *testing.T) {
	var files []string
	_ = fs.WalkDir(hagos.ClaudeMods, ".", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			files = append(files, path)
		}
		return nil
	})
	want := []string{"claude-plugin/.claude-plugin/marketplace.json"}
	for _, m := range claudeModNames {
		want = append(want, "claude-plugin/"+m+"/.claude-plugin/plugin.json", "claude-plugin/"+m+"/hooks/hooks.json")
	}
	for _, w := range want {
		if !slices.Contains(files, w) {
			t.Errorf("%s is not embedded (have %v)", w, files)
		}
	}
	for _, f := range files {
		if strings.Contains(f, "/tests/") || strings.Contains(f, "/types/") {
			t.Errorf("%s is embedded", f)
		}
	}
	// Every mod the marketplace names is one we install.
	market, _ := hagos.ClaudeMods.ReadFile("claude-plugin/.claude-plugin/marketplace.json")
	for _, m := range claudeModNames {
		if !strings.Contains(string(market), `"`+m+`"`) {
			t.Errorf("marketplace.json does not name %s", m)
		}
	}
}

// writeClaudeMods replaces the folder whole: what a mod no longer has goes.
func TestWriteClaudeMods(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "share", "claude-plugin")
	if err := os.MkdirAll(filepath.Join(dir, "hagos-old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hagos-old", "gone.ts"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for range 2 { // and again over its own copy
		if err := writeClaudeMods(dir); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "hagos-old")); !os.IsNotExist(err) {
		t.Errorf("an old file is still there: %v", err)
	}
	want, _ := hagos.ClaudeMods.ReadFile("claude-plugin/hagos-review/hooks/hooks.json")
	if got, err := os.ReadFile(filepath.Join(dir, "hagos-review", "hooks", "hooks.json")); err != nil || string(got) != string(want) {
		t.Errorf("hooks.json = %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude-plugin", "marketplace.json")); err != nil {
		t.Error(err)
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(dir), ".claude-plugin-*"))
	if len(left) > 0 {
		t.Errorf("temporary folders left: %v", left)
	}
}

// When the folder cannot be written, the old one stays as it was.
func TestWriteClaudeModsFails(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes anyway")
	}
	parent := t.TempDir()
	dir := filepath.Join(parent, "claude-plugin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "keep"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(parent, 0o755)
	if err := writeClaudeMods(dir); err == nil {
		t.Fatal("no error")
	}
	if _, err := os.Stat(filepath.Join(dir, "keep")); err != nil {
		t.Errorf("the old folder is gone: %v", err)
	}
}

func TestSetupTakesNoArgs(t *testing.T) {
	if err := setupCmd([]string{"extra"}); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Errorf("err = %v", err)
	}
}

// Not installed: nothing to start again.
func TestRestartLaunchAgentNotInstalled(t *testing.T) {
	if err := restartLaunchAgent("dev.hagos.test", filepath.Join(t.TempDir(), "none.plist")); err != nil {
		t.Error(err)
	}
}

// A release (the Homebrew cask) has the builds for other machines in dist
// next to hagos; they come before make install's.
func TestBinaryForNextToHagos(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	goos, goarch := "linux", "amd64"
	if runtime.GOOS == goos && runtime.GOARCH == goarch {
		goarch = "arm64"
	}
	name := "hagos-" + goos + "-" + goarch
	if _, err := binaryFor(goos, goarch); err == nil || !strings.Contains(err.Error(), "Homebrew") {
		t.Errorf("no build anywhere: %v", err)
	}
	if err := os.MkdirAll(distDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	fromMake := filepath.Join(distDir(), name)
	if err := os.WriteFile(fromMake, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := binaryFor(goos, goarch); err != nil || got != fromMake {
		t.Errorf("binaryFor = %s, %v; want %s", got, err, fromMake)
	}
	self, _ := os.Executable()
	self, _ = filepath.EvalSymlinks(self)
	next := filepath.Join(filepath.Dir(self), "dist", name)
	if err := os.MkdirAll(filepath.Dir(next), 0o755); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(filepath.Dir(next))
	if err := os.WriteFile(next, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := binaryFor(goos, goarch); err != nil || got != next {
		t.Errorf("binaryFor = %s, %v; want %s", got, err, next)
	}
}

// zsh binds the completion to the command its first line names, and
// Homebrew installs it as it is (zsh_completion in the cask).
func TestZshCompletionNamesTheCommand(t *testing.T) {
	if first, _, _ := strings.Cut(zshCompletion, "\n"); first != "#compdef hagos" {
		t.Errorf("first line = %q", first)
	}
}

// A build with no share folder next to it (go run, a checkout) checks
// make install's completion.
func TestCompletionPathFallsBack(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if got, want := completionPath(), filepath.Join(home, ".local/share/zsh/site-functions/_hagos"); got != want {
		t.Errorf("completionPath = %s, want %s", got, want)
	}
}
