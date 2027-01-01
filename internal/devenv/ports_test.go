package devenv

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
)

func TestWriteEnv(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	os.WriteFile(path, []byte("# comment\nexport DJANGO_PORT=8002\nexport DEBUG=True\n"), 0o644)
	if err := WriteEnv(dir, ".env", map[string]string{"DJANGO_PORT": "8012", "VITE_PORT": "5183", "URL": "a b"}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	want := "# comment\nexport DJANGO_PORT=8012\nexport DEBUG=True\n\n# Set by Hagos for this worktree\nexport URL=\"a b\"\nexport VITE_PORT=5183\n"
	if string(data) != want {
		t.Errorf("got:\n%s\nwant:\n%s", data, want)
	}
	env := ReadEnv(path)
	if env["URL"] != "a b" || env["DJANGO_PORT"] != "8012" {
		t.Errorf("ReadEnv = %v", env)
	}
}

func TestDetectPorts(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, ".env"), []byte("export DJANGO_PORT=8002\nPGPORT=5432\nREDIS_PORT=6379\n#VITE_PORT=5173\nPORT=3000\nSSH_PORT=22\n"), 0o644)
	got := DetectPorts(&git.Repo{Primary: dir}, config.Default())
	if len(got) != 2 || got["DJANGO_PORT"] != 8002 || got["PORT"] != 3000 {
		t.Errorf("DetectPorts = %v", got)
	}
}

// Worktrees made before the rename have AGENTCTL_SLOT in their env file.
func TestReadEnvOldSlot(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".env")
	os.WriteFile(p, []byte("PORT=8013\n# Set by agentctl for this worktree\nAGENTCTL_SLOT=3\n"), 0o644)
	if got := ReadEnv(p)[SlotVar]; got != "3" {
		t.Errorf("slot = %q, want 3", got)
	}
	os.WriteFile(p, []byte("AGENTCTL_SLOT=3\nHAGOS_SLOT=4\n"), 0o644)
	if got := ReadEnv(p)[SlotVar]; got != "4" {
		t.Errorf("both: slot = %q, want the new one", got)
	}
}

func TestListenLineAndPortsIn(t *testing.T) {
	lines := map[string][2]string{
		"tcp4       0      0  127.0.0.1.631          *.*                    LISTEN                 0            0  131072  131072            cupsd:71362  00080 00000006 000000000065b332 00000001 00000800      1      0 000000": {"127.0.0.1.631", "71362"},
		"tcp6       0      0  ::1.631                *.*                    LISTEN                 0            0  131072  131072            cupsd:71362  00080 00000006 000000000065b331 00000001 00000800      1      0 000000": {"::1.631", "71362"},
		"tcp4       0      0  127.0.0.1.64486        *.*                    LISTEN                 0            0  131072  131072      Code Helper:3628   00100 00000106 0000000000610ef9 00000001 00000800      1      0 000000": {"127.0.0.1.64486", "3628"},
		"tcp46      0      0  *.8081                 *.*                    LISTEN                 0            0  131072  131072           caddy:4242   00100 00000006 0000000000610ef9 00000001 00000800      1      0 000000":  {"*.8081", "4242"},
	}
	for line, want := range lines {
		m := listenLine.FindStringSubmatch(line)
		if m == nil || m[1] != want[0] || m[2] != want[1] {
			t.Errorf("listenLine(%q) = %v, want %v", line[:40], m, want)
		}
	}
	if listenLine.MatchString("tcp4       0      0  127.0.0.1.5432         127.0.0.1.50000        ESTABLISHED            0            0  131072  131072        postgres:1   00102 00000106 0000000000610ef9 00000001 00000800      1      0 000000") {
		t.Error("matched a non-listening socket")
	}
	byDir := map[string][]int{
		"/r/.worktrees/a":     {8081, 5174},
		"/r/.worktrees/a/sub": {3000, 8081},
		"/r/.worktrees/ab":    {9999},
	}
	if got := PortsIn(byDir, "/r/.worktrees/a", 8081); fmt.Sprint(got) != "[8081 3000 5174]" {
		t.Errorf("PortsIn = %v", got)
	}
}

// Captured on macOS: lsof -nP -iTCP -sTCP:LISTEN -Fpn
const lsofListenOut = `p71362
f5
n127.0.0.1:631
f6
n[::1]:631
p4242
f9
n*:4050
f10
n*:4050
f11
n[::]:5174
pbad
n*:1
`

func TestParseLsofListen(t *testing.T) {
	got := parseLsofListen([]byte(lsofListenOut))
	want := portsByPID{"71362": {631: true}, "4242": {4050: true, 5174: true}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("parseLsofListen = %v, want %v", got, want)
	}
	for _, out := range []string{"", "n*:80\n", "p1\nn*\nn*:x\nn*:0\n", "p1\nn10.0.0.1:5000->10.0.0.2:80\n"} {
		if got := parseLsofListen([]byte(out)); len(got) != 0 {
			t.Errorf("parseLsofListen(%q) = %v, want none", out, got)
		}
	}
}

// fakeCommands makes runOutput answer from outs, keyed by the command name,
// and records the calls.
func fakeCommands(t *testing.T, outs map[string]string, errs map[string]error) *[]string {
	t.Helper()
	var calls []string
	old := runOutput
	runOutput = func(name string, args ...string) ([]byte, error) {
		line := name + " " + strings.Join(args, " ")
		calls = append(calls, line)
		key := name
		if name == "lsof" && slices.Contains(args, "cwd") {
			key = "lsof cwd"
		}
		if name == "lsof" && slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "-iTCP@") }) {
			key = "lsof @"
		}
		return []byte(outs[key]), errs[key]
	}
	t.Cleanup(func() { runOutput = old })
	return &calls
}

// The command hangs, and its child holds the output open after the kill.
func TestRunOutputTimeout(t *testing.T) {
	oldTimeout, oldDelay := outputTimeout, outputWaitDelay
	outputTimeout, outputWaitDelay = 300*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { outputTimeout, outputWaitDelay = oldTimeout, oldDelay })

	start := time.Now()
	out, err := runOutput("sh", "-c", "sleep 60 & echo $!; wait")
	took := time.Since(start)

	child, convErr := strconv.Atoi(strings.TrimSpace(string(out)))
	if convErr != nil {
		t.Fatalf("out = %q, want the pid of the child", out)
	}
	t.Cleanup(func() { _ = syscall.Kill(child, syscall.SIGKILL) })
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "no answer in 300ms") {
		t.Errorf("err = %v, want a timeout", err)
	}
	if took > 20*time.Second {
		t.Errorf("it took %s", took)
	}
}

// A command that fails by itself is no timeout.
func TestRunOutputError(t *testing.T) {
	out, err := runOutput("sh", "-c", "echo list; exit 1")

	if string(out) != "list\n" || err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("runOutput = %q, %v; want the output and exit status 1", out, err)
	}
}

func TestMacListeners(t *testing.T) {
	cwds := "p4242\nfcwd\nn/r/.worktrees/a\np71362\nfcwd\nn/\n"
	// macOS 27: netstat runs but lists no sockets; lsof finds them.
	for _, netstatErr := range []error{nil, errors.New("exit status 1")} {
		calls := fakeCommands(t, map[string]string{"netstat": "Active Internet connections\n", "lsof": lsofListenOut, "lsof cwd": cwds},
			map[string]error{"netstat": netstatErr})
		got, partial := macListeners()
		want := []Listener{{4242, "/r/.worktrees/a", []int{4050, 5174}}, {71362, "/", []int{631}}}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("netstat err %v: macListeners = %v, want %v", netstatErr, got, want)
		}
		// Without root, lsof leaves out other users' and root's listeners.
		if partial != (os.Geteuid() != 0) {
			t.Errorf("partial = %v", partial)
		}
		if len(*calls) != 3 || !strings.HasSuffix((*calls)[2], "-p 4242,71362 -Fpn") {
			t.Errorf("calls = %q", *calls)
		}
	}
	// netstat works: lsof only looks up the folders.
	netstat := "tcp46      0      0  *.8081                 *.*                    LISTEN                 0            0  131072  131072           caddy:4242   00100 00000006 0000000000610ef9 00000001 00000800      1      0 000000\n"
	calls := fakeCommands(t, map[string]string{"netstat": netstat, "lsof": lsofListenOut, "lsof cwd": cwds}, nil)
	if got, partial := macListeners(); fmt.Sprint(got) != fmt.Sprint([]Listener{{4242, "/r/.worktrees/a", []int{8081}}}) || partial || len(*calls) != 2 {
		t.Errorf("with netstat: %v, partial %v, calls %q", got, partial, *calls)
	}
	// Nothing listens: no cwd lookup.
	calls = fakeCommands(t, map[string]string{}, map[string]error{"lsof": errors.New("exit status 1")})
	if got, _ := macListeners(); got != nil || len(*calls) != 2 {
		t.Errorf("nothing listens: %v, calls %q", got, *calls)
	}
}

func TestWhoAnswers(t *testing.T) {
	oldWait := whoAnswersWait
	whoAnswersWait = time.Millisecond
	t.Cleanup(func() { whoAnswersWait = oldWait })

	cases := []struct{ listen, dial string }{
		{"127.0.0.1", "127.0.0.1"},
		{"::1", "::1"},
		{"::1", "localhost"}, // Vite on ::1 only, behind the watch proxy
	}
	ran := 0
	for _, c := range cases {
		if c.dial == "localhost" {
			if ips, _ := net.LookupHost("localhost"); !slices.Contains(ips, "::1") {
				t.Logf("skip localhost: it does not resolve to ::1 here (%v)", ips)
				continue
			}
		}
		ln, err := net.Listen("tcp", net.JoinHostPort(c.listen, "0"))
		if err != nil {
			t.Logf("skip %s: %v", c.listen, err)
			continue
		}
		ran++
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				defer conn.Close()
			}
		}()
		port := ln.Addr().(*net.TCPAddr).Port
		server := net.JoinHostPort(c.listen, strconv.Itoa(port))
		// lsof as it answers on a real system: our side, then the server's.
		answer := func(pid string) {
			old := runOutput
			runOutput = func(name string, args ...string) ([]byte, error) {
				if slices.Contains(args, "cwd") {
					return []byte("p4242\nfcwd\nn/r/.worktrees/a\n"), nil
				}
				ours := strings.TrimPrefix(args[len(args)-2], "-iTCP@")
				out := fmt.Sprintf("p%d\nf3\nn%s->%s\n", os.Getpid(), ours, server)
				if pid != "" {
					out += fmt.Sprintf("p%s\nf7\nn%s->%s\n", pid, server, ours)
				}
				return []byte(out), nil
			}
			t.Cleanup(func() { runOutput = old })
		}
		answer("4242")
		if l, ok := WhoAnswers(c.dial, port); !ok || fmt.Sprint(l) != fmt.Sprint(Listener{4242, "/r/.worktrees/a", []int{port}}) {
			t.Errorf("%s on %s: WhoAnswers = %v, %v", c.dial, c.listen, l, ok)
		}
		// The process that accepted is hidden (root's): only our side shows.
		answer("")
		if l, ok := WhoAnswers(c.dial, port); ok {
			t.Errorf("%s on %s, hidden answerer: WhoAnswers = %v, want not ok", c.dial, c.listen, l)
		}
		ln.Close()
		if l, ok := WhoAnswers(c.dial, port); ok {
			t.Errorf("%s, nothing listens: WhoAnswers = %v, want not ok", c.dial, l)
		}
	}
	if ran == 0 {
		t.Skip("could not listen on a local port")
	}
}
