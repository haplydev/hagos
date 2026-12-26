package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/loop"
)

func TestTasklessBranch(t *testing.T) {
	// Work without a task gets agent-<date>-<time>, which looks like an
	// issue ID, but ship must not link it.
	if b := (Task{}).Branch(time.Date(2026, 11, 17, 9, 37, 0, 0, time.UTC)); !taskless.MatchString("you/"+b) || !taskless.MatchString("you/"+b+"-ab12") {
		t.Errorf("taskless does not match %q", b)
	}
	if taskless.MatchString("you/agent-123") || taskless.MatchString("you/eng-1117-0937") {
		t.Error("taskless matches an issue branch")
	}
}

func TestLoopStartArgsParse(t *testing.T) {
	s := loop.Start{
		Def:    loop.Def{Name: "ux", Repo: &git.Repo{Name: "myapp", Primary: "/dev/myapp"}, Loop: config.LoopConfig{Model: "opus"}},
		Run:    &loop.Run{Branch: "you/loop-ux-1025-1415-2"},
		Prompt: "Fix the UX.",
	}
	// The label is one parseArgs takes, and it is in the task.
	o, err := parseArgs(s.Args(""))
	if err != nil || o.labels[loop.LabelKey] != "myapp/ux" {
		t.Errorf("parseArgs: %v, labels %v", err, o.labels)
	}
}

// -H, -m and -e go with a run once of loop run. A loop that is on runs
// with its own settings, so loop run says how to change them.
func TestLoopRunAgentFlags(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", filepath.Join(dir, "app")).CombinedOutput(); err != nil {
		t.Skipf("git init: %v %s", err, out)
	}
	cfgPath := filepath.Join(home, "hagos", "config.toml")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	toml := fmt.Sprintf("repos_dirs = [%q]\n\n[repos.app.loops.deps]\nevery = \"24h\"\nprompt = \"Upgrade.\"\n", dir)
	if err := os.WriteFile(cfgPath, []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{cfg: cfg, o: options{model: "anthropic/haiku"}}
	for _, sub := range []string{"pause", "add", "list", "claim"} {
		if err := a.loopCmd([]string{sub, "app/deps"}); err == nil || !strings.Contains(err.Error(), "go with hagos loop run") {
			t.Errorf("%s -m: %v", sub, err)
		}
	}
	if err := a.loopCmd([]string{"run", "app/deps"}); err == nil || !strings.Contains(err.Error(), "[repos.app.loops.deps]") {
		t.Errorf("run -m of a loop that is on: %v", err)
	}
	a.o = options{harness: "claude-code", model: "openai/gpt-5.2-codex"}
	if err := os.WriteFile(cfgPath, []byte(toml+"on = false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if a.cfg, err = config.Load(nil); err != nil {
		t.Fatal(err)
	}
	if err := a.loopCmd([]string{"run", "app/deps"}); err == nil || !strings.Contains(err.Error(), "anthropic models only") {
		t.Errorf("run once with a model the harness cannot run: %v", err)
	}
}

// A run once is no part of a loop, so claim must not say that no other run
// took anything.
func TestLoopClaimOnceSaysSo(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	wt := filepath.Join(t.TempDir(), "loop-ux-1025-1415-0a1b2c3d4e")
	if err := os.Mkdir(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	a := &app{r: &git.Repo{Name: "myapp", Primary: wt, Checkout: wt}}

	var err error
	out := captureStdout(t, func() { err = a.loopCmd([]string{"claim", "Issue #12:", "fix\nthe login"}) })

	if err != nil || !strings.Contains(out, "not part of a loop") {
		t.Errorf("claim: %v, output %q", err, out)
	}
	if got := loop.ReadClaim(wt); got != "Issue #12: fix the login" {
		t.Errorf("saved claim = %q", got)
	}
}
