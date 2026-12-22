package devenv

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeProcEnv makes the test binary a stand-in process instead of running
// the tests (see TestMain): "sleep" sleeps. "daemon" also starts its helper
// (the program in fakeHelperEnv) and a sleep, as a command it ran for an
// agent, prints their pids, then sleeps.
const (
	fakeProcEnv   = "HAGOS_TEST_FAKE_PROC"
	fakeHelperEnv = "HAGOS_TEST_FAKE_HELPER"
)

func TestMain(m *testing.M) {
	if mode := os.Getenv(fakeProcEnv); mode != "" {
		runFakeProc(mode) // a stand-in process for TestStopProcessesIn...
		return
	}

	os.Exit(m.Run())
}

func runFakeProc(mode string) {
	if mode == "daemon" {
		helper := exec.Command(os.Getenv(fakeHelperEnv), "--listen", "grpc+stdio://")
		helper.Env = append(os.Environ(), fakeProcEnv+"=sleep")
		command := exec.Command("sleep", "300")
		for _, c := range []*exec.Cmd{helper, command} {
			if err := c.Start(); err != nil {
				fmt.Println("0 0")
				os.Exit(1)
			}
			go func() { _ = c.Wait() }() // so a stopped child is gone, not a zombie
		}
		fmt.Println(helper.Process.Pid, command.Process.Pid)
	}
	time.Sleep(5 * time.Minute)
}

func TestSharedDaemon(t *testing.T) {
	tests := []struct {
		argv []string
		want bool
	}{
		// What codex 0.177 runs, from ps on a Mac.
		{[]string{"/Users/x/.codex/packages/app-server-daemon/releases/0.177.4-aarch64-apple-darwin/bin/codex", "app-server", "--listen", "unix://", "--analytics-default-enabled", "--managed-daemon"}, true},
		{[]string{"/Users/x/.codex/packages/app-server-daemon/releases/0.177.4-aarch64-apple-darwin/bin/codex", "app-server", "daemon", "pid-update-loop"}, true},
		{[]string{"/Applications/Codex.app/Contents/Resources/codex", "app-server"}, true},
		{[]string{"codex", "app-server"}, true},
		// Its tool host is spared as the daemon's child, not by itself: an
		// agent's own has the same name.
		{[]string{"/Users/x/.codex/packages/app-server-daemon/releases/0.177.4-aarch64-apple-darwin/bin/codex-code-mode-host", "--listen", "grpc+stdio://"}, false},
		// Agents: a prompt that says app-server is no daemon.
		{[]string{"codex"}, false},
		{[]string{"codex", "-m", "gpt-6", "fix", "the", "app-server"}, false},
		{[]string{"codex", "resume", "01a26f02"}, false},
		{[]string{"caddy", "app-server"}, false},
		{[]string{"/opt/codex/bin/caddy", "run"}, false},
		{nil, false},
		{[]string{""}, false},
	}
	for _, tt := range tests {
		if got := sharedDaemon(tt.argv); got != tt.want {
			t.Errorf("sharedDaemon(%q) = %v, want %v", tt.argv, got, tt.want)
		}
	}
}

// The gc at 21:42:46 on Dec 13: a codex agent in the worktree had started
// the shared daemon, its updater and its tool host, so all three had the
// worktree as their working folder, and gc stopped them as leftovers.
func TestPickLeftoversSparesCodexDaemon(t *testing.T) {
	codex := "/Users/x/.codex/packages/app-server-daemon/releases/0.177.4-aarch64-apple-darwin/bin/codex"
	table := map[int]proc{
		100: {ppid: 1, argv: []string{"codex", "-m", "gpt-6", "do", "the", "task"}}, // the agent
		101: {ppid: 100, argv: []string{codex, "app-server", "--listen", "unix://", "--managed-daemon"}},
		102: {ppid: 100, argv: []string{codex, "app-server", "daemon", "pid-update-loop"}},
		103: {ppid: 101, argv: []string{codex + "-code-mode-host", "--listen", "grpc+stdio://"}},
		104: {ppid: 101, argv: []string{"pnpm", "dev"}}, // a command the daemon ran for the agent
		105: {ppid: 104, argv: []string{"node", "server.js"}},
		200: {ppid: 1, argv: []string{"caddy", "run"}},                       // a dev server that left its group
		201: {ppid: 100, argv: []string{"codex-code-mode-host", "--listen"}}, // the agent's own
		300: {ppid: 1, argv: []string{"hagos", "gc"}},
	}
	inside := []int{100, 101, 102, 103, 104, 105, 200, 201, 300}
	stop, spared := pickLeftovers(inside, table, 300)
	slices.Sort(stop)
	if want := []int{100, 104, 105, 200, 201}; !slices.Equal(stop, want) || spared != 3 {
		t.Errorf("pickLeftovers = %v, %d spared; want %v, 3 spared", stop, spared, want)
	}

	// The agent gone, the daemon belongs to launchd or init: still spared.
	delete(table, 100)
	table[101] = proc{ppid: 1, argv: table[101].argv}
	table[102] = proc{ppid: 1, argv: table[102].argv}
	stop, spared = pickLeftovers([]int{101, 102, 103, 104, 200}, table, 300)
	slices.Sort(stop)
	if !slices.Equal(stop, []int{104, 200}) || spared != 3 {
		t.Errorf("with the agent gone: pickLeftovers = %v, %d spared; want [104 200], 3 spared", stop, spared)
	}

	// A process missing from the table (it started after ps ran), a codex
	// program no daemon started, and a loop of parents (reused pids) are
	// stopped, not spared or stuck.
	table[400] = proc{ppid: 401, argv: []string{"codex-a"}}
	table[401] = proc{ppid: 400, argv: []string{"codex-b"}}
	table[402] = proc{ppid: 999, argv: []string{"codex-code-mode-host"}}
	stop, spared = pickLeftovers([]int{400, 402, 500}, table, 300)
	slices.Sort(stop)
	if !slices.Equal(stop, []int{400, 402, 500}) || spared != 0 {
		t.Errorf("pickLeftovers = %v, %d spared; want [400 402 500], 0 spared", stop, spared)
	}
}

func TestInsideDir(t *testing.T) {
	root := t.TempDir()
	wt := filepath.Join(root, "wt")
	if err := os.MkdirAll(filepath.Join(wt, "web"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(wt, link); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(wt)
	if err != nil {
		t.Fatal(err)
	}
	// lsof and /proc show the real path: /private/var on macOS for /var.
	cwds := map[int]string{
		1: real,
		2: filepath.Join(real, "web"),
		3: real + "-2", // another worktree, same start
		4: filepath.Dir(real),
		0: real, // no pid
	}
	for _, dir := range []string{wt, link, real} {
		got := insideDir(dir, cwds)
		slices.Sort(got)
		if !slices.Equal(got, []int{1, 2}) {
			t.Errorf("insideDir(%s) = %v, want [1 2]", dir, got)
		}
	}
}

func TestParsePs(t *testing.T) {
	comm := `    1     0 /sbin/launchd
10769 10757 /Users/x/.codex/packages/app-server-daemon/releases/0.177.4-aarch64-apple-darwin/bin/codex
13812 13612 codex
20000     1 /Applications/Codex Beta.app/Contents/Resources/codex
20001     1 node
garbage
`
	args := `    1 /sbin/launchd
10769 /Users/x/.codex/packages/app-server-daemon/releases/0.177.4-aarch64-apple-darwin/bin/codex app-server --listen unix:// --managed-daemon
13812 codex -m gpt-6 Your task is to fix app-server
20000 /Applications/Codex Beta.app/Contents/Resources/codex app-server
20001 next-server (v15)
99999 not in the comm list
`
	table := parsePs([]byte(comm), []byte(args))
	want := map[int]proc{
		1:     {ppid: 0, argv: []string{"/sbin/launchd"}},
		10769: {ppid: 10757, argv: []string{"/Users/x/.codex/packages/app-server-daemon/releases/0.177.4-aarch64-apple-darwin/bin/codex", "app-server", "--listen", "unix://", "--managed-daemon"}},
		13812: {ppid: 13612, argv: []string{"codex", "-m", "gpt-6", "Your", "task", "is", "to", "fix", "app-server"}},
		20000: {ppid: 1, argv: []string{"/Applications/Codex Beta.app/Contents/Resources/codex", "app-server"}},
		20001: {ppid: 1, argv: []string{"node"}}, // changed its own command line
	}
	if len(table) != len(want) {
		t.Errorf("parsePs gave %d processes, want %d: %v", len(table), len(want), table)
	}
	for pid, w := range want {
		g := table[pid]
		if g.ppid != w.ppid || !slices.Equal(g.argv, w.argv) {
			t.Errorf("pid %d: got %+v, want %+v", pid, g, w)
		}
	}
	if !sharedDaemon(table[10769].argv) || !sharedDaemon(table[20000].argv) || sharedDaemon(table[13812].argv) {
		t.Error("sharedDaemon reads parsePs wrong")
	}
}

func TestParseProcStat(t *testing.T) {
	tests := []struct {
		stat string
		ppid int
		ok   bool
	}{
		{"10769 (codex) S 10757 10769 10769 0 -1 4194560", 10757, true},
		{"42 (a) b (c) R 7 42 42", 7, true}, // comm with ") (" in it
		{"42 (tmux: server) S 1 42", 1, true},
		{"42 (codex", 0, false},
		{"42 (codex) S", 0, false},
		{"", 0, false},
	}
	for _, tt := range tests {
		ppid, ok := parseProcStatPPID([]byte(tt.stat))
		if ppid != tt.ppid || ok != tt.ok {
			t.Errorf("parseProcStatPPID(%q) = %d, %v; want %d, %v", tt.stat, ppid, ok, tt.ppid, tt.ok)
		}
	}
	if got := parseCmdline([]byte("codex\x00app-server\x00--listen\x00unix://\x00")); !slices.Equal(got, []string{"codex", "app-server", "--listen", "unix://"}) {
		t.Errorf("parseCmdline = %q", got)
	}
	if got := parseCmdline([]byte("/opt/my codex/codex\x00fix the app-server\x00")); sharedDaemon(got) {
		t.Errorf("parseCmdline = %q, read as a daemon", got)
	}
	if got := parseCmdline(nil); got != nil {
		t.Errorf("parseCmdline(nil) = %q, want nil", got)
	}
}

// With real processes, all started here in a temp folder: a fake shared
// daemon (the test binary, linked as codex, run as codex app-server) with
// its helper and a command it ran for an agent, its updater, a codex agent
// and a genuine leftover in the worktree, and one process outside it. The
// daemon, its helper and its updater must keep running.
func TestStopProcessesInSparesCodexDaemon(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	wt, other, bin := filepath.Join(root, "wt"), filepath.Join(root, "other"), filepath.Join(root, "bin")
	for _, d := range []string{filepath.Join(wt, "web"), other, bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	codex, helper := filepath.Join(bin, "codex"), filepath.Join(bin, "codex-code-mode-host")
	for _, link := range []string{codex, helper} {
		if err := os.Symlink(exe, link); err != nil {
			t.Fatal(err)
		}
	}

	type started struct {
		cmd  *exec.Cmd
		done chan struct{}
	}
	var all []started
	var extra []int // pids that are not our children
	t.Cleanup(func() {
		for _, s := range all {
			_ = s.cmd.Process.Kill()
			<-s.done
		}
		for _, p := range extra {
			_ = syscall.Kill(p, syscall.SIGKILL)
		}
	})
	start := func(dir, mode string, name string, args ...string) started {
		t.Helper()
		c := exec.Command(name, args...)
		c.Dir = dir
		c.Env = append(os.Environ(), fakeProcEnv+"="+mode, fakeHelperEnv+"="+helper)
		out, err := c.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := c.Start(); err != nil {
			t.Fatal(err)
		}
		s := started{c, make(chan struct{})}
		all = append(all, s)
		if mode == "daemon" {
			line, _ := bufio.NewReader(out).ReadString('\n')
			for f := range strings.FieldsSeq(line) {
				if pid, err := strconv.Atoi(f); err == nil && pid > 0 {
					extra = append(extra, pid)
				}
			}
			if len(extra) != 2 {
				t.Fatalf("the fake daemon did not start its children: %q", line)
			}
		}
		go func() { _ = c.Wait(); close(s.done) }()
		return s
	}
	daemon := start(wt, "daemon", codex, "app-server", "--listen", "unix://", "--managed-daemon")
	daemonHelper, daemonCommand := extra[0], extra[1]
	updater := start(wt, "sleep", codex, "app-server", "daemon", "pid-update-loop")
	agent := start(wt, "sleep", codex, "-m", "gpt-6", "fix the app-server")
	leftover := start(filepath.Join(wt, "web"), "sleep", "sleep", "300")
	outside := start(other, "sleep", "sleep", "300")

	stopped, spared, err := StopProcessesIn(wt)
	if err != nil {
		t.Fatal(err)
	}
	if stopped != 3 || spared != 3 {
		t.Errorf("StopProcessesIn = %d stopped, %d spared; want 3 stopped, 3 spared", stopped, spared)
	}
	gone := func(s started) bool {
		select {
		case <-s.done:
			return true
		case <-time.After(3 * time.Second):
			return false
		}
	}
	running := func(s started) bool {
		select {
		case <-s.done:
			return false
		default:
			return true
		}
	}
	if !gone(agent) || !gone(leftover) {
		t.Error("the agent and the leftover in the worktree still run")
	}
	for name, s := range map[string]started{"the daemon": daemon, "its updater": updater, "the process outside": outside} {
		if !running(s) {
			t.Errorf("%s was stopped", name)
		}
	}
	if syscall.Kill(daemonHelper, 0) != nil {
		t.Error("the daemon's helper was stopped")
	}
	// Not our child: the fake daemon reaps it once it is stopped.
	deadline := time.Now().Add(3 * time.Second)
	for syscall.Kill(daemonCommand, 0) == nil && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if syscall.Kill(daemonCommand, 0) == nil {
		t.Error("the command the daemon ran for an agent still runs")
	}
}

// startSleep starts a process in dir, stopped after the test. done closes
// when it is gone.
func startSleep(t *testing.T, dir string) (pid int, done chan struct{}) {
	t.Helper()
	c := exec.Command("sleep", "300")
	c.Dir = dir
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}

	done = make(chan struct{})
	go func() { _ = c.Wait(); close(done) }()
	t.Cleanup(func() { _ = c.Process.Kill(); <-done })
	return c.Process.Pid, done
}

// stopsNothing checks that StopProcessesIn(dir) fails with wants in its
// error, and leaves the process of done running.
func stopsNothing(t *testing.T, dir string, done chan struct{}, wants ...string) {
	t.Helper()
	stopped, spared, err := StopProcessesIn(dir)

	for _, want := range wants {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q in it", err, want)
		}
	}
	if stopped != 0 || spared != 0 {
		t.Errorf("StopProcessesIn = %d stopped, %d spared; want 0, 0", stopped, spared)
	}
	select {
	case <-done:
		t.Error("the process was stopped")
	case <-time.After(300 * time.Millisecond):
	}
}

// Without the process table a daemon cannot be told from a leftover, so
// nothing is stopped.
func TestStopProcessesInStopsNothingWithoutTable(t *testing.T) {
	wt := t.TempDir()
	_, done := startSleep(t, wt)

	old := processTable
	processTable = func() (map[int]proc, error) { return nil, errors.New("ps: not found") }
	t.Cleanup(func() { processTable = old })

	stopsNothing(t, wt, done, "1 process(es) in the worktree are left running", "ps: not found")
}

// errTimeout is what runOutput gives after a timeout.
var errTimeout = fmt.Errorf("no answer in 15s: %w", context.DeadlineExceeded)

// lsof listed a process in the worktree, then hung: the list is not trusted.
func TestStopProcessesInStopsNothingAfterTimeout(t *testing.T) {
	if onLinux() {
		t.Skip("Linux reads /proc, not lsof")
	}
	wt := t.TempDir()
	pid, done := startSleep(t, wt)
	fakeCommands(t, map[string]string{"lsof cwd": fmt.Sprintf("p%d\nfcwd\nn%s\n", pid, wt)}, map[string]error{"lsof cwd": errTimeout})

	stopsNothing(t, wt, done, "none are stopped", "lsof: no answer in 15s")
}

func TestMacCwds(t *testing.T) {
	list := "p4242\nfcwd\nn/r/.worktrees/a\np71362\nfcwd\nn/\n"
	want := map[int]string{4242: "/r/.worktrees/a", 71362: "/"}
	exit1 := errors.New("exit status 1")
	tests := []struct {
		name string
		out  string
		err  error
		want map[int]string // nil: an error
	}{
		{"works", list, nil, want},
		{"an error, but it listed them", list, exit1, want},
		{"an error and no list", "", exit1, nil},
		{"a timeout, cut off in a folder", "p4242\nfcwd\nn/r/.worktrees/a", errTimeout, nil},
		{"a timeout and no list", "", errTimeout, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fakeCommands(t, map[string]string{"lsof cwd": tt.out}, map[string]error{"lsof cwd": tt.err})

			got, err := macCwds()

			if !maps.Equal(got, tt.want) {
				t.Errorf("macCwds = %v, want %v", got, tt.want)
			}
			if wantErr := tt.want == nil; (err != nil) != wantErr {
				t.Errorf("err = %v, want an error: %v", err, wantErr)
			}
		})
	}
}

// ps runs two times, and each one can hang.
func TestMacProcessTableTimeout(t *testing.T) {
	for _, hangs := range []string{"pid=,ppid=,comm=", "pid=,args="} {
		t.Run(hangs, func(t *testing.T) {
			old := runOutput
			runOutput = func(_ string, args ...string) ([]byte, error) {
				if slices.Contains(args, hangs) {
					return []byte("    1 "), errTimeout
				}
				return []byte("    1     0 /sbin/launchd\n"), nil
			}
			t.Cleanup(func() { runOutput = old })

			table, err := macProcessTable()

			if table != nil || !errors.Is(err, context.DeadlineExceeded) || !strings.HasPrefix(err.Error(), "ps: ") {
				t.Errorf("macProcessTable = %v, %v; want no table and a timeout", table, err)
			}
		})
	}
}
