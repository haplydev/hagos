package harness

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	answers = "#!/bin/sh\necho 1.0\n"
	fails   = "#!/bin/sh\nexit 1\n"
	hangs   = "#!/bin/sh\nexec sleep 60\n"       // as a program macOS holds: no processor time
	works   = "#!/bin/sh\nwhile :; do :; done\n" // never answers, but runs

	// The same two behind a script that waits for the real program.
	wrapsHangs = "#!/bin/sh\nsleep 60\necho done\n"
	wrapsWorks = "#!/bin/sh\n/bin/sh -c 'while :; do :; done'\necho done\n"

	// The helper is only asked for its help.
	helpOnly = "#!/bin/sh\n[ \"$1\" = --help ] || exec sleep 60\n"
)

// program writes a script to run as name in dir.
func program(t *testing.T, dir, name, script string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// holdsPrograms makes this system one that can hold programs, or not, with the
// given wait.
func holdsPrograms(t *testing.T, can bool, wait time.Duration) {
	t.Helper()
	oldCan, oldWait := canHold, heldWait
	canHold, heldWait = can, wait
	t.Cleanup(func() { canHold, heldWait = oldCan, oldWait })
}

func TestCheckHeld(t *testing.T) {
	for _, c := range []struct {
		name          string
		codex, helper string // the scripts; "": not there
		mac           bool
		want          string // the program that is held
	}{
		{"both answer", answers, helpOnly, true, ""},
		{"an older Codex has no helper", answers, "", true, ""},
		{"Codex is held", hangs, answers, true, "codex"},
		{"only the helper is held", answers, hangs, true, "codex-code-mode-host"},
		{"held behind a script", wrapsHangs, answers, true, "codex"},
		{"slow is not held", works, answers, true, ""},
		{"nor is slow behind a script", wrapsWorks, answers, true, ""},
		{"a broken one is not held", fails, fails, true, ""},
		{"not installed", "", "", true, ""},
		{"only macOS holds programs", hangs, hangs, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if runtime.GOOS != "darwin" && (c.codex == works || c.codex == wrapsWorks) {
				t.Skip("ps counts whole seconds here, and only macOS holds programs")
			}
			wait := 2 * time.Second
			if c.codex == hangs || c.codex == wrapsHangs || c.helper == hangs || c.codex == works || c.codex == wrapsWorks {
				wait = 350 * time.Millisecond
			}
			holdsPrograms(t, c.mac, wait)
			bin, install := t.TempDir(), t.TempDir()
			install, _ = filepath.EvalSymlinks(install) // a temp folder is behind a link on macOS
			t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
			if c.codex != "" {
				// As Homebrew installs it: a link on PATH, the helper beside
				// the real file.
				if err := os.Symlink(program(t, install, "codex", c.codex), filepath.Join(bin, "codex")); err != nil {
					t.Fatal(err)
				}
			}
			if c.helper != "" {
				program(t, install, "codex-code-mode-host", c.helper)
			}

			h, _ := For("codex")
			err := h.CheckHeld()
			// On a slow machine, to start a script can take more processor
			// time than a held program may use. Then the answer is "not sure".
			for range 4 {
				if c.want == "" || err != nil {
					break
				}
				err = h.CheckHeld()
			}

			var held *HeldError
			switch {
			case c.want == "" && err != nil:
				t.Errorf("got %v, want no error", err)
			case c.want != "" && !errors.As(err, &held):
				t.Errorf("got %v, want a HeldError", err)
			case c.want != "" && filepath.Base(held.Program) != c.want:
				t.Errorf("held program = %s, want %s", held.Program, c.want)
			}
		})
	}
}

// A script that starts the program and waits leaves nothing behind.
func TestCheckHeldStopsChildren(t *testing.T) {
	holdsPrograms(t, true, 350*time.Millisecond)
	bin := t.TempDir()
	pidFile := filepath.Join(bin, "pid")
	program(t, bin, "agy", "#!/bin/sh\nsleep 60 &\necho $! > '"+pidFile+"'\nwait\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")

	h, _ := For("agy")
	if err := h.CheckHeld(); err == nil {
		t.Error("the script hangs, want a HeldError")
	}

	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	for range 100 { // launchd takes a moment to reap it
		if syscall.Kill(pid, 0) != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("process %d still runs", pid)
}

func TestParseCPU(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"0:00.00":  0,
		"0:00.02":  20 * time.Millisecond,
		"1:02.50":  62500 * time.Millisecond,
		"00:01:02": 62 * time.Second,
	} {
		got, err := parseCPU(in)
		if err != nil || got.Round(time.Millisecond) != want {
			t.Errorf("parseCPU(%q) = %v, %v; want %v", in, got, err, want)
		}
	}

	if _, err := parseCPU("1-02:03:04"); err == nil {
		t.Error("a time it can not read is not 0")
	}
}

// The error goes on the phone as one line, and says what to do.
func TestHeldErrorText(t *testing.T) {
	msg := (&HeldError{Harness: "antigravity", Program: "/opt/homebrew/bin/agy"}).Error()
	if strings.Contains(msg, "\n") {
		t.Errorf("more than one line: %q", msg)
	}
	for _, want := range []string{"macOS blocks antigravity", "/opt/homebrew/bin/agy", "Click Open", "--harness"} {
		if !strings.Contains(msg, want) {
			t.Errorf("%q does not say %q", msg, want)
		}
	}
}
