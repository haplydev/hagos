package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
)

// Ship takes model attribution out of the commits it pushes and out of the
// PR text, and the automatic review does not start again for it.
func TestShipCleansAttribution(t *testing.T) {
	_, wt, run := gitRepoWithOrigin(t)
	os.WriteFile(filepath.Join(wt, "b.txt"), []byte("b\n"), 0o644)
	run(wt, "add", ".")
	run(wt, "commit", "-qm", "Add b\n\nCo-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>")
	r, _ := git.Find(wt)
	tg := &target{repo: r, cfg: config.Default(), path: r.Checkout, branch: r.Branch}
	base := reviewBase(tg)
	head := gitLine(t, wt, "rev-parse", "HEAD")
	saveAuto(wt, autoState{ReviewedHead: head, Rounds: 1})

	a := &app{cfg: config.Default()}
	a.o.dryRun = true
	if out := captureStdout(t, func() {
		if err := a.cleanAttribution(tg, base); err != nil {
			t.Error(err)
		}
	}); !strings.Contains(out, "would take model attribution lines out of 1 commit message") || gitLine(t, wt, "rev-parse", "HEAD") != head {
		t.Errorf("dry run: %q", out)
	}
	a.o.dryRun = false
	if out := captureStdout(t, func() {
		if err := a.cleanAttribution(tg, base); err != nil {
			t.Error(err)
		}
	}); !strings.Contains(out, "Took model attribution lines out of 1 commit message") {
		t.Errorf("out: %q", out)
	}
	if msg := gitLine(t, wt, "log", "-1", "--format=%B"); msg != "Add b" {
		t.Errorf("message %q", msg)
	}
	if st := loadAuto(wt); st.ReviewedHead != gitLine(t, wt, "rev-parse", "HEAD") || st.Rounds != 1 {
		t.Errorf("auto review state %+v", st)
	}

	_, body := a.buildPRText(tg, base, "Add b", "## Summary\n\nb is added\n\n🤖 Generated with [Claude Code](https://claude.com/claude-code)", true)
	if strings.Contains(body, "Claude") || !strings.Contains(body, "b is added") {
		t.Errorf("PR body:\n%s", body)
	}
}

func TestPromptSaysNoAttribution(t *testing.T) {
	cfg := config.Default()
	cfg.AutoShip = "true"
	task := parseTask([]string{"ENG-1"}, "linear", cfg)
	if p := task.Prompt(cfg, nil, nil); !strings.Contains(p, noAttributionNote) {
		t.Errorf("prompt:\n%s", p)
	}
}

func gitLine(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return strings.TrimSpace(gitOut(t, dir, args...))
}
