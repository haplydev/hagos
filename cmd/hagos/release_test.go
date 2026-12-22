package main

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/git"
)

func TestReleaseTag(t *testing.T) {
	gitTestEnv(t)
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if _, err := git.RunCtx(dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	script, err := filepath.Abs("../../.github/release-tag")
	if err != nil {
		t.Fatal(err)
	}
	check := func(bump, want string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, script, bump)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if want == "" {
			if err == nil {
				t.Errorf("release-tag %q succeeded with %q", bump, out)
			}
		} else if err != nil || strings.TrimSpace(string(out)) != want {
			t.Errorf("release-tag %q: %q, %v, want %s", bump, out, err, want)
		}
	}

	check("patch", "") // A failed git command must not look like a first release.
	run("init", "-q")
	run("commit", "-qm", "first", "--allow-empty")
	check("patch", "v0.0.1")
	for _, tag := range []string{"v1.10.12", "v1.9.99", "ios-3.0.0", "v2.0.0-rc.1", "v3.0", "v4.0.08"} {
		run("tag", tag)
	}
	check("patch", "v1.10.13")
	check("minor", "v1.11.0")
	check("major", "v2.0.0")
	check("1.2.3", "")
	check("", "")
	run("tag", "v1.10.13")
	check("patch", "v1.10.14")
	run("tag", "v1.10.18446744073709551616")
	check("patch", "")
}
