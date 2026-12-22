package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// TestNoHagosFilesCommitted fails when a file under .hagos/ is in git. That
// folder holds one worktree's task, review, PR text and PR replies; hagos
// ship reads them from there, and they must not go into a commit.
func TestNoHagosFilesCommitted(t *testing.T) {
	out, err := exec.Command("git", "ls-files", "--cached", "--", ":/.hagos/").Output()
	if err != nil {
		t.Skipf("not a git checkout: %v", err)
	}
	statGitIndex()
	if files := strings.TrimSpace(string(out)); files != "" {
		t.Errorf("files under .hagos/ are staged or committed; take them out with git rm --cached:\n%s", files)
	}
}

// statGitIndex reads the git index file, so go test's cache runs a test
// that asks git again when something is staged.
func statGitIndex() {
	if out, err := exec.Command("git", "rev-parse", "--git-path", "index").Output(); err == nil {
		_, _ = os.Stat(strings.TrimSpace(string(out)))
	}
}
