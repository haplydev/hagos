package config

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

// StateDir is ~/.local/state/hagos (or $XDG_STATE_HOME/hagos).
func StateDir() string {
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "hagos")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "hagos")
}

// LogDir is where Hagos' background parts write their logs.
func LogDir() string {
	if runtime.GOOS == "darwin" {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "Library", "Logs")
	}
	return StateDir()
}

// ExpandHome expands a leading ~ or ~/ using os.UserHomeDir.
func ExpandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, strings.TrimPrefix(p, "~"))
	}
	return p
}

// Tilde replaces the user's home directory prefix with "~".
func Tilde(p string) string {
	home, _ := os.UserHomeDir()
	if home != "" && strings.HasPrefix(p, home+"/") {
		return "~" + strings.TrimPrefix(p, home)
	}
	return p
}

// SamePath reports whether a and b refer to the same path, resolving symlinks.
func SamePath(a, b string) bool {
	if a == b {
		return true
	}
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && ra == rb
}

// CanonicalPath is path without symlinks, also when its folder is gone.
func CanonicalPath(path string) string {
	if p, err := filepath.EvalSymlinks(path); err == nil {
		return p
	}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		return filepath.Join(dir, filepath.Base(path))
	}
	return filepath.Clean(path)
}

// RealPath resolves symlinks if possible, else cleans p.
func RealPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// DirExists reports whether p exists and is a directory.
func DirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

// ShellQuote wraps s in single quotes for POSIX shells.
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// SortedKeys returns the keys of m in sorted order.
func SortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// FirstNonEmpty returns the first non-empty string in ss, or "".
func FirstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// CutWord takes the first word off a task, keeping the formatting inside
// the remaining text (for example, a code sample after an issue ID).
func CutWord(s string) (word, rest string) {
	s = strings.TrimSpace(s)
	if i := strings.IndexFunc(s, unicode.IsSpace); i >= 0 {
		return s[:i], strings.TrimSpace(s[i:])
	}
	return s, ""
}

// OrDash returns "-" when s is empty, else s.
func OrDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

// Slugify turns s into a lowercase ASCII slug of at most maxLen bytes.
func Slugify(s string, maxLen int) string {
	s = strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(s), "-"), "-")
	if len(s) > maxLen {
		s = strings.TrimRight(s[:maxLen], "-")
		if i := strings.LastIndex(s, "-"); i > maxLen/2 {
			s = s[:i]
		}
	}
	return s
}

// Truncate shortens s to at most n runes, appending an ellipsis if shortened.
func Truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return strings.TrimSpace(string(r[:n-1])) + "…"
}

// Plural formats "1 word" or "N words".
func Plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// ContainsFold reports whether list contains s case-insensitively.
func ContainsFold(list []string, s string) bool {
	return slices.ContainsFunc(list, func(x string) bool { return strings.EqualFold(x, s) })
}

// Uniq returns non-empty unique strings from list, preserving first-seen order.
func Uniq(list []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range list {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// Indent prepends two spaces to each line of s.
func Indent(s string) string {
	return "  " + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n  ")
}

// RoundUSD rounds a USD amount to two decimal places.
func RoundUSD(usd float64) float64 { return math.Round(usd*100) / 100 }

// ShortDuration formats a duration as 3d, 5h12m, or 42m.
func ShortDuration(d time.Duration) string {
	d = d.Round(time.Minute)
	switch {
	case d >= 48*time.Hour:
		return strconv.Itoa(int(d.Hours()/24)) + "d"
	case d >= time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dm", max(int(d.Minutes()), 1))
}

var envLine = regexp.MustCompile(`^\s*(export\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*)$`)

// ReadEnv parses a dotenv file (KEY=VALUE, optional "export", # comments).
func ReadEnv(path string) map[string]string {
	env := map[string]string{}
	data, err := os.ReadFile(path)
	if err != nil {
		return env
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		m := envLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		env[m[2]] = strings.Trim(strings.TrimSpace(m[3]), `"'`)
	}
	return env
}

// WriteFileSafely writes through a temporary file of its own, so a reader
// never gets half a file and two writers never share one. A file that is
// there keeps its mode; a new one gets 0644.
func WriteFileSafely(path string, data []byte) error {
	return WriteFileSafelyMode(path, data, 0o644)
}

// WriteFileSafelyMode is WriteFileSafely with an explicit default mode for new files.
func WriteFileSafelyMode(path string, data []byte, defaultMode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	mode := defaultMode
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr == nil && cerr == nil {
		cerr = os.Chmod(tmp.Name(), mode)
	}
	if err := cmp.Or(werr, cerr); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return nil
}

// WriteFileAtomic writes data to path atomically with perm.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if werr == nil && cerr == nil {
		cerr = os.Chmod(tmp.Name(), perm)
	}
	if err := cmp.Or(werr, cerr); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return nil
}

// ShellNoise matches the lines an interactive shell prints when it has no
// terminal, as under launchd, systemd or CI: zsh's zle, bash's job
// control, and dash's "can't access tty".
var ShellNoise = regexp.MustCompile(`(?m)^.*(can't change option: zle|cannot set terminal process group|no job control in this shell|can't access tty; job control turned off).*(\n|$)`)

// HagosInShell builds `hagos <args>` through an interactive login shell,
// as a terminal tab would run it, so prepare commands get shell setup (mise, nvm).
func HagosInShell(args []string) *exec.Cmd {
	self, err := os.Executable()
	if err != nil {
		self = "hagos"
	}
	shell := FirstNonEmpty(os.Getenv("SHELL"), "/bin/zsh")
	cmd := exec.Command(shell, append([]string{"-i", "-l", "-c", `exec "$0" "$@"`, self}, args...)...)
	cmd.Dir, _ = os.UserHomeDir()
	cmd.Env = os.Environ()
	if os.Getenv("TERM") == "" {
		cmd.Env = append(cmd.Env, "TERM=xterm-256color")
	}
	return cmd
}

// LoginShellWaitDelay is how long LoginShell waits for children that hold
// output open after the command exits. Tests make it shorter.
var LoginShellWaitDelay = 5 * time.Second

// LoginShell runs command through your login shell, as a terminal would,
// so it finds gh, hcloud or docker. The shell sets up PATH, then makes way
// for a plain sh: an interactive shell puts what it starts in groups of
// their own (job control), which a timeout would then not stop. When ctx
// ends, all it started is killed. It runs in your home folder.
func LoginShell(ctx context.Context, command string) *exec.Cmd {
	shell := FirstNonEmpty(os.Getenv("SHELL"), "/bin/sh")
	cmd := exec.CommandContext(ctx, shell, "-i", "-l", "-c", `exec /bin/sh -c "$0"`, command)
	cmd.Dir, _ = os.UserHomeDir()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = LoginShellWaitDelay
	return cmd
}

// LastLine returns the last non-empty trimmed line of s.
func LastLine(s string) string {
	s = strings.TrimSpace(s)
	return s[strings.LastIndex(s, "\n")+1:]
}

// StartError picks out why Hagos could not start a run: its error line
// (the last "hagos: " line), and the few lines of output before it,
// where a failed prepare command says what went wrong.
func StartError(log string) (why, out string) {
	lines := strings.Split(log, "\n")
	for i, line := range slices.Backward(lines) {
		if msg, ok := strings.CutPrefix(line, "hagos: "); ok {
			before := lines[max(i-8, 0):i]
			return strings.TrimSpace(msg), strings.TrimSpace(strings.Join(before, "\n"))
		}
	}
	return LastLine(log), ""
}

// Interactive reports whether both stdin and stderr are attached to a terminal.
func Interactive() bool {
	for _, f := range []*os.File{os.Stdin, os.Stderr} {
		info, err := f.Stat()
		if err != nil || info.Mode()&os.ModeCharDevice == 0 {
			return false
		}
	}
	return true
}

// Confirm asks a Y/n question on stdout/stdin where Enter means yes.
func Confirm(question string) bool {
	fmt.Print(question + " [Y/n] ")
	var answer string
	_, _ = fmt.Scanln(&answer)
	a := strings.ToLower(strings.TrimSpace(answer))
	return a == "" || a == "y" || a == "yes"
}
