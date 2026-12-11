package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// Agents started before the rename only have AGENTCTL_ variables.
func TestGetenvOldName(t *testing.T) {
	// Run inside a Hagos worktree, HAGOS_WORKTREE is set. Unset it here;
	// t.Setenv puts it back after.
	t.Setenv("HAGOS_WORKTREE", "")
	os.Unsetenv("HAGOS_WORKTREE")
	t.Setenv("AGENTCTL_WORKTREE", "old")
	if got := Getenv("HAGOS_WORKTREE"); got != "old" {
		t.Errorf("only the old name set: %q, want old", got)
	}
	t.Setenv("HAGOS_WORKTREE", "new")
	if got := Getenv("HAGOS_WORKTREE"); got != "new" {
		t.Errorf("both set: %q, want new", got)
	}
	t.Setenv("HAGOS_WORKTREE", "")
	if v, ok := LookupEnv("HAGOS_WORKTREE"); !ok || v != "" {
		t.Errorf("the new name set to empty wins: %q %v", v, ok)
	}
	t.Setenv("AGENTCTL_PATH_X", "x")
	if got := Getenv("PATH_X"); got != "" {
		t.Errorf("a name without HAGOS_ has no old name: %q", got)
	}
}

func TestRepoConfigPath(t *testing.T) {
	dir := t.TempDir()
	if got := RepoConfigPath(dir); got != filepath.Join(dir, "hagos.toml") {
		t.Errorf("none there: %s, want hagos.toml for a new one", got)
	}
	if got := RepoConfigFiles(dir); len(got) != 0 {
		t.Errorf("none there: %v", got)
	}
	// A folder by that name is not a config file.
	os.Mkdir(filepath.Join(dir, "hagos.toml"), 0o755)
	os.WriteFile(filepath.Join(dir, ".agentctl.toml"), []byte("x"), 0o644)
	if got := RepoConfigPath(dir); got != filepath.Join(dir, ".agentctl.toml") {
		t.Errorf("only the old one: %s", got)
	}
	os.WriteFile(filepath.Join(dir, ".hagos.toml"), []byte("x"), 0o644)
	if got := RepoConfigPath(dir); got != filepath.Join(dir, ".hagos.toml") {
		t.Errorf(".hagos.toml and the old one: %s, want .hagos.toml", got)
	}
	os.Remove(filepath.Join(dir, "hagos.toml"))
	os.WriteFile(filepath.Join(dir, "hagos.toml"), []byte("x"), 0o644)
	if got := RepoConfigPath(dir); got != filepath.Join(dir, "hagos.toml") {
		t.Errorf("all three: %s, want hagos.toml", got)
	}
	want := []string{filepath.Join(dir, "hagos.toml"), filepath.Join(dir, ".hagos.toml"), filepath.Join(dir, ".agentctl.toml")}
	if got := RepoConfigFiles(dir); !slices.Equal(got, want) {
		t.Errorf("RepoConfigFiles = %v, want %v", got, want)
	}
	os.Remove(filepath.Join(dir, ".hagos.toml"))
	os.Remove(filepath.Join(dir, ".agentctl.toml"))
	if got := RepoConfigPath(dir); got != filepath.Join(dir, "hagos.toml") {
		t.Errorf("only hagos.toml: %s", got)
	}
	for _, name := range []string{"hagos.toml", ".hagos.toml", ".agentctl.toml"} {
		if !IsRepoConfigName(name) {
			t.Errorf("%s is a repo config name", name)
		}
	}
	if IsRepoConfigName("config.toml") || IsRepoConfigName("x.hagos.toml") {
		t.Error("other names are not repo config names")
	}
}

func TestMoveOld(t *testing.T) {
	dir := t.TempDir()
	old, new := filepath.Join(dir, "agentctl"), filepath.Join(dir, "hagos")
	os.MkdirAll(filepath.Join(old, "loops"), 0o755)
	os.WriteFile(filepath.Join(old, "config.toml"), []byte("a = 1\n"), 0o644)

	if err := MoveOld(old, new); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(new, "config.toml")); err != nil || string(data) != "a = 1\n" {
		t.Errorf("not moved: %q %v", data, err)
	}
	// The old path still works for programs that use it, through a relative link.
	if link, err := os.Readlink(old); err != nil || link != "hagos" {
		t.Errorf("link at the old place: %q %v", link, err)
	}
	if _, err := os.Stat(filepath.Join(old, "loops")); err != nil {
		t.Errorf("old path does not lead to the new folder: %v", err)
	}
	// Again: nothing to do.
	if err := MoveOld(old, new); err != nil {
		t.Errorf("twice: %v", err)
	}
	// Nothing there at all.
	if err := MoveOld(filepath.Join(dir, "none"), filepath.Join(dir, "none2")); err != nil {
		t.Errorf("nothing to move: %v", err)
	}
}

// When both are there, nothing is moved and the error says which one is used.
func TestMoveOldBothThere(t *testing.T) {
	dir := t.TempDir()
	old, new := filepath.Join(dir, "agentctl"), filepath.Join(dir, "hagos")
	os.MkdirAll(old, 0o755)
	os.MkdirAll(new, 0o755)
	err := MoveOld(old, new)
	if err == nil || !strings.Contains(err.Error(), "both there") {
		t.Fatalf("err = %v", err)
	}
	if info, err := os.Lstat(old); err != nil || !info.IsDir() {
		t.Errorf("the old folder must stay as it is: %v", err)
	}
}

// Two runs at the same time: one moves, the other finds it moved.
func TestMoveOldAtOnce(t *testing.T) {
	for range 20 {
		dir := t.TempDir()
		old, new := filepath.Join(dir, "agentctl"), filepath.Join(dir, "hagos")
		os.MkdirAll(old, 0o755)
		os.WriteFile(filepath.Join(old, "f"), []byte("x"), 0o644)
		var wg sync.WaitGroup
		errs := make([]error, 4)
		for i := range errs {
			wg.Go(func() { errs[i] = MoveOld(old, new) })
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil && !strings.Contains(err.Error(), "both there") {
				t.Errorf("at once: %v", err)
			}
		}
		if _, err := os.Stat(filepath.Join(new, "f")); err != nil {
			t.Fatalf("not moved: %v", err)
		}
	}
}

func TestMoveOldDirs(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	os.MkdirAll(filepath.Join(home, ".config", "agentctl"), 0o755)
	os.WriteFile(filepath.Join(home, ".config", "agentctl", "config.toml"), []byte("x"), 0o644)
	os.MkdirAll(filepath.Join(home, ".local", "state", "agentctl", "plugins"), 0o755)
	if errs := MoveOldDirs(); len(errs) > 0 {
		t.Fatal(errs)
	}
	if _, err := os.Stat(filepath.Join(ConfigHome(), "config.toml")); err != nil {
		t.Errorf("config: %v", err)
	}
	if _, err := os.Stat(filepath.Join(StateDir(), "plugins")); err != nil {
		t.Errorf("state: %v", err)
	}
}

// An old agentctl that makes its folder again just after the move: the
// error says so, also on the next run.
func TestMoveOldMadeAgain(t *testing.T) {
	dir := t.TempDir()
	old, new := filepath.Join(dir, "agentctl"), filepath.Join(dir, "hagos")
	os.MkdirAll(old, 0o755)
	afterMove = func(old string) { os.MkdirAll(filepath.Join(old, "plugins"), 0o755) }
	defer func() { afterMove = func(string) {} }()
	if err := MoveOld(old, new); err == nil || !strings.Contains(err.Error(), "made") {
		t.Fatalf("err = %v", err)
	}
	if err := MoveOld(old, new); err == nil || !strings.Contains(err.Error(), "both there") {
		t.Errorf("next run: %v", err)
	}
}
