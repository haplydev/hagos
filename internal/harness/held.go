package harness

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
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
// answers 25 ms, also when it is slow. ps counts in steps of 10 ms.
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

	// It may be a script that starts the real program: count and stop that
	// one too.
	hung := false
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		used, err := groupCPU(cmd.Process.Pid)
		hung = err == nil && used < heldCPU // not sure: let the start go on
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	_ = cmd.Run()

	return hung
}

// groupCPU is the processor time that the running processes of a group have
// used together.
func groupCPU(pgid int) (time.Duration, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-A", "-o", "pgid=,time=").Output()
	if err != nil {
		return 0, err
	}

	var sum time.Duration
	found := false
	for line := range strings.Lines(string(out)) {
		f := strings.Fields(line)
		if len(f) != 2 || f[0] != strconv.Itoa(pgid) {
			continue
		}
		used, err := parseCPU(f[1])
		if err != nil {
			return 0, err
		}
		sum += used
		found = true
	}
	if !found {
		return 0, fmt.Errorf("no process in group %d", pgid)
	}
	return sum, nil
}

// parseCPU reads the time column of ps: 1:02.34 on macOS, 00:01:02 on Linux.
func parseCPU(s string) (time.Duration, error) {
	total := 0.0
	for part := range strings.SplitSeq(s, ":") {
		n, err := strconv.ParseFloat(part, 64)
		if err != nil {
			return 0, err
		}
		total = total*60 + n
	}
	return time.Duration(total * float64(time.Second)), nil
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
