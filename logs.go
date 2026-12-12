package main

// hagos logs: the end of a log the background parts write (the watch
// service, the usage proxy, destroys run in the background), so you need
// not know where each one is. It needs no herdr, repo or config: a log is
// most useful when those are broken.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// logNames are the logs hagos logs knows, the first is the default.
var logNames = []string{"watch", "usage", "destroy"}

// logTailLines is how many lines hagos logs prints without --all.
const logTailLines = 50

// logPoll is how often -f looks for new lines.
var logPoll = 500 * time.Millisecond

func logPath(name string) string {
	return filepath.Join(config.LogDir(), "hagos-"+name+".log")
}

// logMissingHint says why a log may not be there yet, on goos.
func logMissingHint(name, goos string) string {
	switch name {
	case "watch":
		if goos == "linux" {
			// A pool container runs hagos watch from its boot script, with
			// no systemd: --install would not help there.
			return "with systemd, hagos watch --install runs the watch service and journald keeps its log; a watch started by hand or by a boot script (pool containers) logs to that program's output"
		}
		return "the watch service writes it once it runs: hagos watch --install"
	case "usage":
		if goos != "darwin" {
			return "the usage proxy runs only on macOS"
		}
		return "the usage proxy writes it once it runs: hagos usage --install"
	default:
		return "a destroy writes it when it runs in the background"
	}
}

func logsCmd(args []string, follow, all bool) error {
	if len(args) > 1 {
		return fmt.Errorf("hagos logs takes one log: %s", strings.Join(logNames, ", "))
	}
	name := logNames[0]
	if len(args) == 1 {
		name = args[0]
	}
	if !slices.Contains(logNames, name) {
		return fmt.Errorf("no log %q: pick %s", name, strings.Join(logNames, ", "))
	}
	// On Linux the watch service runs under systemd, which keeps its log.
	if name == "watch" && runtime.GOOS == "linux" {
		if _, err := os.Stat(systemdUnitPath()); err == nil {
			return journalLogs(follow, all)
		}
	}
	path := logPath(name)
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("no %s log yet (%s): %s", name, config.Tilde(path), logMissingHint(name, runtime.GOOS))
	}
	if err != nil {
		return err
	}
	defer f.Close()
	n := logTailLines
	if all {
		n = -1
	}
	off, err := printTail(os.Stdout, f, n)
	if err != nil || !follow {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return followLog(ctx, os.Stdout, path, off)
}

// journalLogs shows the watch service's log from journald.
func journalLogs(follow, all bool) error {
	if _, err := exec.LookPath("journalctl"); err != nil {
		return fmt.Errorf("the watch service logs to journald, and journalctl is not on your PATH")
	}
	args := []string{"--user", "-u", systemdUnit, "--no-pager"}
	if !all {
		args = append(args, "-n", fmt.Sprint(logTailLines))
	}
	if follow {
		args = append(args, "-f")
	}
	cmd := exec.Command("journalctl", args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("journalctl --user -u %s: %w", systemdUnit, err)
	}
	return nil
}

// printTail writes the last n lines of f to w (n < 0: all of it) and
// returns where the file ended, for followLog. It reads from the end,
// so a big log costs no more than its last lines.
func printTail(w io.Writer, f *os.File, n int) (int64, error) {
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	size := st.Size()
	start := int64(0)
	if n >= 0 {
		if start, err = tailStart(f, size, n); err != nil {
			return 0, err
		}
	}
	if _, err := io.Copy(w, io.NewSectionReader(f, start, size-start)); err != nil {
		return 0, err
	}
	return size, nil
}

// tailStart is where the last n lines of f's first size bytes start. A
// line is what ends in a newline, and a last line without one.
func tailStart(f io.ReaderAt, size int64, n int) (int64, error) {
	if n == 0 {
		return size, nil
	}
	const chunk = 32 << 10
	buf := make([]byte, chunk)
	end := size
	// A newline that ends the file ends the last line; it does not start one.
	newlines := 0
	if size > 0 {
		last := make([]byte, 1)
		if _, err := f.ReadAt(last, size-1); err != nil {
			return 0, err
		}
		if last[0] == '\n' {
			end = size - 1
		}
	}
	for end > 0 {
		from := max(end-chunk, 0)
		b := buf[:end-from]
		if _, err := f.ReadAt(b, from); err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		for i, v := range slices.Backward(b) {
			if v != '\n' {
				continue
			}
			newlines++
			if newlines == n {
				return from + int64(i) + 1, nil
			}
		}
		end = from
	}
	return 0, nil
}

// followLog writes what is added to the log at path after offset off,
// until ctx ends. When the log gets shorter (emptied) or is another file
// (removed and made again), it starts over from its beginning.
func followLog(ctx context.Context, w io.Writer, path string, off int64) error {
	t := time.NewTicker(logPoll)
	defer t.Stop()
	seen, _ := os.Stat(path)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
		f, err := os.Open(path)
		if errors.Is(err, os.ErrNotExist) {
			off, seen = 0, nil // removed: wait for the new one
			continue
		}
		if err != nil {
			return err
		}
		st, err := f.Stat()
		if err != nil {
			f.Close()
			return err
		}
		if st.Size() < off || (seen != nil && !os.SameFile(seen, st)) {
			off = 0
		}
		seen = st
		n, err := io.Copy(w, io.NewSectionReader(f, off, st.Size()-off))
		f.Close()
		off += n
		if err != nil {
			return err
		}
	}
}
