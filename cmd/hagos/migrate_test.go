package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/fleet"
)

// A plist agentctl wrote gets the new label, program, log and env names.
func TestRenameServicePlist(t *testing.T) {
	old := `<dict>
	<key>Label</key>
	<string>dev.agentctl.watch</string>
	<key>ProgramArguments</key>
	<array>
		<string>/Users/me/.local/bin/agentctl</string>
		<string>watch</string>
	</array>
	<key>EnvironmentVariables</key>
	<dict>
		<key>AGENTCTL_TERMINAL_APP</key>
		<string>com.mitchellh.ghostty</string>
		<key>PATH</key>
		<string>/Users/me/.local/bin:/usr/bin</string>
	</dict>
	<key>StandardOutPath</key>
	<string>/Users/me/Library/Logs/agentctl-watch.log</string>
</dict>`
	got := renameService(old, "/Users/me/.local/bin/hagos")
	for _, want := range []string{
		"<string>dev.hagos.watch</string>",
		"<string>/Users/me/.local/bin/hagos</string>\n\t\t<string>watch</string>",
		"<key>HAGOS_TERMINAL_APP</key>",
		"<string>/Users/me/.local/bin:/usr/bin</string>", // PATH is kept
		"<string>/Users/me/Library/Logs/hagos-watch.log</string>",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "agentctl") {
		t.Errorf("agentctl is left:\n%s", got)
	}
}

func TestRenameServiceUnit(t *testing.T) {
	old := "[Unit]\nDescription=agentctl watch: auto review\n\n[Service]\nExecStart=\"/home/dev/.local/bin/agentctl\" watch\nEnvironment=\"AGENTCTL_HERDR_SESSION=main\"\n"
	got := renameService(old, "/home/dev/.local/bin/hagos")
	for _, want := range []string{"Description=hagos watch: auto review", "ExecStart=" + systemdQuote("/home/dev/.local/bin/hagos") + " watch", "HAGOS_HERDR_SESSION=main"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "agentctl") {
		t.Errorf("agentctl is left:\n%s", got)
	}
}

// Each checkout's .agentctl folder becomes .hagos, with a link for old
// prompts, and git sees neither.
func TestMigrateWorktrees(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	repo := filepath.Join(home, "dev", "app")
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	os.MkdirAll(repo, 0o755)
	run(repo, "init", "-q", "-b", "main")
	run(repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "x")
	wt := filepath.Join(repo, ".worktrees", "eng-1")
	run(repo, "worktree", "add", "-q", "-b", "eng-1", wt)
	run(repo, "worktree", "add", "-q", "-b", "eng-2", filepath.Join(repo, ".worktrees", "eng-2")) // nothing to move
	os.WriteFile(filepath.Join(repo, ".git", "info", "exclude"), []byte("/.worktrees/\n/.agentctl/\n"), 0o644)
	os.MkdirAll(filepath.Join(wt, ".agentctl"), 0o755)
	os.WriteFile(filepath.Join(wt, ".agentctl", "task.json"), []byte("{}"), 0o644)
	os.MkdirAll(filepath.Join(home, ".config", "hagos"), 0o755)
	os.WriteFile(filepath.Join(home, ".config", "hagos", "config.toml"), []byte("repos_dirs = [\"~/dev\"]\n"), 0o644)

	for range 2 { // twice: the second finds nothing to do
		if errs := migrateWorktrees(); len(errs) > 0 {
			t.Fatal(errs)
		}
	}
	if _, err := os.Stat(filepath.Join(wt, ".hagos", "task.json")); err != nil {
		t.Errorf("not moved: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt, ".agentctl", "task.json")); err != nil {
		t.Errorf("the old path does not work: %v", err)
	}
	out, _ := exec.Command("git", "-C", wt, "status", "--porcelain").Output()
	if len(out) > 0 {
		t.Errorf("git sees them: %s", out)
	}
}

// An early build of the rename moved .agentctl but did not keep the link
// out of git. __migrate does that now: once, also when run twice.
func TestMigrateWorktreesOldLink(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	repo := filepath.Join(home, "dev", "app")
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	os.MkdirAll(repo, 0o755)
	run(repo, "init", "-q", "-b", "main")
	run(repo, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "x")
	wt := filepath.Join(repo, ".worktrees", "eng-1")
	run(repo, "worktree", "add", "-q", "-b", "eng-1", wt)
	exclude := filepath.Join(repo, ".git", "info", "exclude")
	os.WriteFile(exclude, []byte("/.worktrees/\n/.agentctl/\n/.hagos/\n"), 0o644)
	for _, dir := range []string{repo, wt} {
		os.MkdirAll(filepath.Join(dir, ".hagos"), 0o755)
		os.Symlink(".hagos", filepath.Join(dir, ".agentctl"))
	}
	os.MkdirAll(filepath.Join(home, ".config", "hagos"), 0o755)
	os.WriteFile(filepath.Join(home, ".config", "hagos", "config.toml"), []byte("repos_dirs = [\"~/dev\"]\n"), 0o644)

	for range 2 {
		if errs := migrateWorktrees(); len(errs) > 0 {
			t.Fatal(errs)
		}
	}
	for _, dir := range []string{repo, wt} {
		out, _ := exec.Command("git", "-C", dir, "status", "--porcelain").Output()
		if len(out) > 0 {
			t.Errorf("git sees the link in %s: %s", dir, out)
		}
	}
	data, _ := os.ReadFile(exclude)
	if n := strings.Count(string(data), "/.agentctl\n"); n != 1 {
		t.Errorf("/.agentctl is in the exclude file %d times:\n%s", n, data)
	}
}

// A pool's commands are your scripts: written before the rename, they read
// AGENTCTL_NAME.
func TestPoolEnvOldNames(t *testing.T) {
	env := poolEnv(fleet.PoolMachine{Pool: "hetzner", Name: "vm-1"})
	for _, want := range []string{"HAGOS_NAME=vm-1", "AGENTCTL_NAME=vm-1", "HAGOS_POOL=hetzner", "AGENTCTL_POOL=hetzner"} {
		if !slices.Contains(env, want) {
			t.Errorf("no %s", want)
		}
	}
}

// Worktrees made before the rename have AGENTCTL_SLOT in their env file.
func TestReadEnvOldSlot(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".env")
	os.WriteFile(p, []byte("PORT=8013\n# Set by agentctl for this worktree\nAGENTCTL_SLOT=3\n"), 0o644)
	if got := readEnv(p)[slotVar]; got != "3" {
		t.Errorf("slot = %q, want 3", got)
	}
	os.WriteFile(p, []byte("AGENTCTL_SLOT=3\nHAGOS_SLOT=4\n"), 0o644)
	if got := readEnv(p)[slotVar]; got != "4" {
		t.Errorf("both: slot = %q, want the new one", got)
	}
}

// On a fleet's machine machine sync puts only hagos there: an old agentctl
// binary next to it becomes a link, once.
func TestLinkOldCommand(t *testing.T) {
	bin := t.TempDir()
	self := filepath.Join(bin, "hagos")
	os.WriteFile(self, []byte("new"), 0o755)
	os.WriteFile(filepath.Join(bin, "agentctl"), []byte("old"), 0o755)
	for range 2 {
		if err := linkOldCommand(self); err != nil {
			t.Fatal(err)
		}
	}
	if link, err := os.Readlink(filepath.Join(bin, "agentctl")); err != nil || link != "hagos" {
		t.Errorf("agentctl -> %q, %v", link, err)
	}
	// A build not called hagos (go test, go run) leaves it alone.
	other := t.TempDir()
	os.WriteFile(filepath.Join(other, "agentctl"), []byte("old"), 0o755)
	if err := linkOldCommand(filepath.Join(other, "hagos.test")); err != nil {
		t.Fatal(err)
	}
	if info, _ := os.Lstat(filepath.Join(other, "agentctl")); info.Mode()&os.ModeSymlink != 0 {
		t.Error("linked next to a binary that is not hagos")
	}
}
