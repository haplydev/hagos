package harness

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

// macOS can hold a program before its first line runs: Gatekeeper asks "are
// you sure you want to open it?" in a box on the Mac's screen, and the program
// waits until someone answers. Homebrew marks what it downloads, so this
// happens to agent CLIs. An agent held so just hangs. Codex itself runs, but
// its helper does not: then every command it tries times out, and it ends its
// turn with nothing done.

// HeldError says that macOS holds a program that a harness needs.
type HeldError struct {
	Harness string // its name: codex
	Program string // the program macOS holds, as a full path
}

func (e *HeldError) Error() string {
	return fmt.Sprintf("macOS blocks %s: %s hangs before it starts. Click Open in the box on the Mac's screen, or use another harness (--harness)",
		e.Harness, e.Program)
}

var (
	// canHold tells whether this system holds programs. A variable for tests.
	canHold = runtime.GOOS == "darwin"

	// heldWait is how long a program gets to answer. The first start of a new
	// version is slow, as macOS scans the file.
	heldWait = 20 * time.Second
)

// heldCPU is less processor time than any program needs to start. A held one
// has used about 1 ms (3 ms behind a wrapper script), and a small one that
// answers 25 ms, also when it is slow.
const heldCPU = 15 * time.Millisecond

// CheckHeld runs the harness's program, and the helpers it needs, to see that
// macOS lets them start. It gives a *HeldError for the first one macOS holds.
// A program that is missing, fails or is only slow is not held: the start
// itself shows what is wrong then. It tries the program on Hagos' own PATH.
func (h Harness) CheckHeld() error {
	if !canHold {
		return nil
	}
	path, err := exec.LookPath(h.Kind)
	if err != nil {
		return nil
	}

	if held(path, "--version") {
		return &HeldError{Harness: h.Name, Program: path}
	}
	if h.Helpers == nil {
		return nil
	}
	for _, helper := range h.Helpers(path) {
		if held(helper, "--help") {
			return &HeldError{Harness: h.Name, Program: helper}
		}
	}
	return nil
}

// held runs a program that should answer at once, and tells whether it hung
// before it did any work.
func held(path, arg string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), heldWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, arg)
	cmd.Dir, _ = os.UserHomeDir() // not a repo, whose settings could change what runs
	cmd.WaitDelay = time.Second

	// It may be a script that starts the real program: stop that one too.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	_ = cmd.Run()

	st := cmd.ProcessState
	return ctx.Err() != nil && st != nil && st.UserTime()+st.SystemTime() < heldCPU
}

// codexHelpers are the programs beside Codex that it runs its commands with.
// An older Codex has none.
func codexHelpers(path string) []string {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil
	}
	helper := filepath.Join(filepath.Dir(real), "codex-code-mode-host")
	if _, err := os.Stat(helper); err != nil {
		return nil
	}
	return []string{helper}
}
