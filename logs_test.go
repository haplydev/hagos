package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTailStart(t *testing.T) {
	long := strings.Repeat("0123456789abcdef\n", 10000) + "x\ny\nz\n" // longer than one chunk
	for _, tc := range []struct {
		name, in string
		n        int
		want     string
	}{
		{"empty", "", 50, ""},
		{"one line", "a\n", 50, "a\n"},
		{"last lines", "a\nb\nc\n", 2, "b\nc\n"},
		{"exactly n", "a\nb\n", 2, "a\nb\n"},
		{"no newline at the end", "a\nb\nc", 2, "b\nc"},
		{"zero", "a\nb\n", 0, ""},
		{"empty lines count", "a\n\n\n", 2, "\n\n"},
		{"over a chunk", long, 3, "x\ny\nz\n"},
		{"across chunks", long, 4, "0123456789abcdef\nx\ny\nz\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := strings.NewReader(tc.in)
			start, err := tailStart(r, int64(len(tc.in)), tc.n)
			if err != nil {
				t.Fatal(err)
			}
			if got := tc.in[start:]; got != tc.want {
				t.Errorf("tail %d of %q = %q, want %q", tc.n, trimMiddle(tc.in), trimMiddle(got), tc.want)
			}
		})
	}
}

func trimMiddle(s string) string {
	if len(s) > 60 {
		return s[:20] + "..." + s[len(s)-20:]
	}
	return s
}

func TestPrintTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.log")
	var lines []string
	for i := range 80 {
		lines = append(lines, strings.Repeat("l", i))
	}
	content := strings.Join(lines, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	var out bytes.Buffer
	off, err := printTail(&out, f, logTailLines)
	if err != nil {
		t.Fatal(err)
	}
	if off != int64(len(content)) {
		t.Errorf("offset %d, want the size %d", off, len(content))
	}
	if want := strings.Join(lines[30:], "\n") + "\n"; out.String() != want {
		t.Errorf("got %d lines, want the last 50", strings.Count(out.String(), "\n"))
	}

	out.Reset()
	if _, err := printTail(&out, f, -1); err != nil {
		t.Fatal(err)
	}
	if out.String() != content {
		t.Error("--all did not print the whole log")
	}
}

func TestLogsCmdErrors(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))

	if err := logsCmd([]string{"nope"}, false, false); err == nil || !strings.Contains(err.Error(), "watch, usage, destroy") {
		t.Errorf("unknown log: %v", err)
	}
	if err := logsCmd([]string{"watch", "usage"}, false, false); err == nil || !strings.Contains(err.Error(), "one log") {
		t.Errorf("two logs: %v", err)
	}
	// No log yet: say where it would be and what writes it.
	err := logsCmd([]string{"destroy"}, false, false)
	if err == nil || !strings.Contains(err.Error(), "no destroy log yet") || !strings.Contains(err.Error(), "hagos-destroy.log") {
		t.Errorf("missing log: %v", err)
	}
}

func TestLogMissingHint(t *testing.T) {
	// Linux without the systemd unit (a pool container): --install is no help.
	if h := logMissingHint("watch", "linux"); strings.Contains(h, "once it runs: hagos watch --install") || !strings.Contains(h, "boot script") {
		t.Errorf("linux watch hint: %q", h)
	}
	if h := logMissingHint("watch", "darwin"); !strings.Contains(h, "hagos watch --install") {
		t.Errorf("darwin watch hint: %q", h)
	}
	if h := logMissingHint("usage", "linux"); !strings.Contains(h, "only on macOS") {
		t.Errorf("linux usage hint: %q", h)
	}
}

func TestLogsCmdPrints(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	path := logPath("destroy")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("removed eng-1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if err := logsCmd([]string{"destroy"}, false, false); err != nil {
			t.Error(err)
		}
	})
	if out != "removed eng-1\n" {
		t.Errorf("got %q", out)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestFollowLog(t *testing.T) {
	old := logPoll
	logPoll = 5 * time.Millisecond
	t.Cleanup(func() { logPoll = old })

	path := filepath.Join(t.TempDir(), "x.log")
	if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var out syncBuffer
	done := make(chan error)
	go func() { done <- followLog(ctx, &out, path, 4) }()

	waitFor := func(want string) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for out.String() != want {
			if time.Now().After(deadline) {
				t.Fatalf("got %q, want %q", out.String(), want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	appendTo := func(s string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
	}

	appendTo("new 1\n")
	waitFor("new 1\n") // not "old": it was printed before
	appendTo("new 2\n")
	waitFor("new 1\nnew 2\n")

	// Emptied and written again: from the start of the new content.
	if err := os.WriteFile(path, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitFor("new 1\nnew 2\nx\n")

	// Removed, then made again.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if err := os.WriteFile(path, []byte("made again, longer than before\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitFor("new 1\nnew 2\nx\nmade again, longer than before\n")

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("followLog did not stop")
	}
}

func TestParseFollow(t *testing.T) {
	for _, argv := range [][]string{{"logs", "-f"}, {"logs", "--follow"}} {
		o, err := parseArgs(argv)
		if err != nil {
			t.Fatal(err)
		}
		if !o.focus || len(o.args) != 1 || o.args[0] != "logs" {
			t.Errorf("%v: follow %v, args %v", argv, o.focus, o.args)
		}
	}
}
