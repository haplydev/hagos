package main

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/devenv"
	"github.com/haplydev/hagos/internal/git"
)

// fakeOpen records what openURL would open.
func fakeOpen(t *testing.T) *[]string {
	t.Helper()
	var opened []string
	old := openURL
	t.Cleanup(func() { openURL = old })
	openURL = func(url string) error {
		opened = append(opened, url)
		return nil
	}
	return &opened
}

func TestOpenWhenUp(t *testing.T) {
	l, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port
	url := "http://a.repo.local"

	for _, c := range []struct {
		browser string
		noOpen  bool
		want    int
	}{
		{"", false, 1},
		{"", true, 0},
		{"none", false, 0},
		{"none", true, 0},
	} {
		opened := fakeOpen(t)
		a := &app{o: options{noOpen: c.noOpen}}
		if err := a.openWhenUp(&target{}, c.browser, port, url, url); err != nil {
			t.Errorf("browser %q, no-open %v: %v", c.browser, c.noOpen, err)
		}
		if len(*opened) != c.want {
			t.Errorf("browser %q, no-open %v: opened %v, want %d", c.browser, c.noOpen, *opened, c.want)
		}
	}
}

// With browser = "none" hagos dev returns at once, even when nothing
// answers on the port; it does not wait 2 minutes for the app.
func TestOpenWhenUpNoneDoesNotWait(t *testing.T) {
	opened := fakeOpen(t)
	a := &app{}
	if err := a.openWhenUp(&target{}, "none", 1, "http://a.repo.local", ""); err != nil || len(*opened) != 0 {
		t.Errorf("got %v, opened %v", err, *opened)
	}
}

func TestHubBrowser(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	if err := os.MkdirAll(filepath.Join(home, "hagos"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "hagos", "config.toml"), []byte("[repos.other]\nbrowser = \"none\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	repo := filepath.Join(t.TempDir(), "myapp")
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(repo, ".hagos.toml"), []byte("browser = \"None\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := &app{cfg: config.Config{RepoPaths: []string{repo}}}

	// A clone here: its .hagos.toml counts.
	if got := a.hubBrowser("myapp", config.Config{}); got != "None" {
		t.Errorf("myapp: got %q, want None", got)
	}
	// No clone here: the home config's [repos.<name>] decides, as
	// openRemoteApp loads it.
	other, err := config.Load(&git.Repo{Name: "other"})
	if err != nil {
		t.Fatal(err)
	}
	if got := a.hubBrowser("other", other); got != "none" {
		t.Errorf("other: got %q, want none", got)
	}
	if got := a.hubBrowser("nothere", config.Config{Browser: "ladybird"}); got != "ladybird" {
		t.Errorf("nothere: got %q, want ladybird", got)
	}
}

func TestHubOpensApp(t *testing.T) {
	for setting, want := range map[string]bool{"": true, "ladybird": true, "none": false, "None": false} {
		var warn strings.Builder
		if got := hubOpensApp(setting, &warn); got != want || warn.Len() != 0 {
			t.Errorf("%q: got %v, warning %q", setting, got, warn.String())
		}
	}
	// A typo opens the Mac's browser, but says why.
	var warn strings.Builder
	if !hubOpensApp("nnoe", &warn) || !strings.Contains(warn.String(), `"nnoe"`) {
		t.Errorf("nnoe: warning %q", warn.String())
	}
}

// Starts at the same time (the CLI, the queue, the phone app) each get
// their own port slot: start.lock holds across processes until the slot is
// in the worktree's env file.
func TestPortSlotsAtOnce(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	primary, _, run := gitRepoWithOrigin(t)
	cfg := config.Default()
	cfg.Ports = map[string]int{"PORT": 41000}
	cfg.PortStride = 7
	const n = 6
	var paths []string
	for i := range n {
		p := filepath.Join(primary, ".worktrees", "w"+strconv.Itoa(i))
		run(primary, "worktree", "add", "-q", "-b", "w"+strconv.Itoa(i), p)
		paths = append(paths, p)
	}
	r, _ := git.Find(primary)
	envs := make([]map[string]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	captureStdout(t, func() {
		for i, p := range paths {
			wg.Go(func() { envs[i], errs[i] = ensurePorts(&target{repo: r, cfg: cfg, path: p}) })
		}
		wg.Wait()
	})
	slots := map[string]bool{}
	for i, env := range envs {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if slots[env[devenv.SlotVar]] {
			t.Errorf("slot %s given twice: %v", env[devenv.SlotVar], envs)
		}
		slots[env[devenv.SlotVar]] = true
	}
}
