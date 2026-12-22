package devenv

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// proc is a process in the process table: its parent, and its arguments.
// On macOS they come from ps, so an argument with spaces in it is split.
type proc struct {
	ppid int
	argv []string
}

// sharedDaemon says if a process serves agents in every repo, so stopping
// it with one worktree cuts off agents in others. The first codex you run
// starts Codex's app-server daemon (codex app-server --listen ...
// --managed-daemon) and its updater (codex app-server daemon
// pid-update-loop). Both keep that codex's working folder, a worktree too,
// and so does a daemon the updater restarts later. The Codex app and
// editors run codex app-server too. Only argv[1] counts: a prompt that
// says "app-server" is no daemon.
func sharedDaemon(argv []string) bool {
	return len(argv) > 1 && filepath.Base(argv[0]) == "codex" && argv[1] == "app-server"
}

// StopProcessesIn sends SIGTERM (then SIGKILL) to processes whose working
// directory is dir or below it. Shared daemons and their own helpers are
// left running (spared). When the working folders or the process table cannot
// be read, nothing is stopped and err says why.
func StopProcessesIn(dir string) (stopped, spared int, err error) {
	cwds, err := processCwds()
	if err != nil {
		return 0, 0, fmt.Errorf("could not see which processes run in the worktree, so none are stopped (stop them yourself if needed): %w", err)
	}

	inside := insideDir(dir, cwds)
	if len(inside) == 0 {
		return 0, 0, nil // no ps or /proc walk when nothing runs there
	}
	table, err := processTable()
	if err != nil {
		return 0, 0, fmt.Errorf("could not tell shared daemons from the rest, so %d process(es) in the worktree are left running (stop them yourself if needed): %w", len(inside), err)
	}
	pids, keep := pickLeftovers(inside, table, os.Getpid())
	stopProcesses(pids)
	return len(pids), keep, nil
}

// pickLeftovers splits the processes inside a worktree into those to stop
// and the number to leave running (see daemonPart). self, Hagos, is in
// neither.
func pickLeftovers(inside []int, table map[int]proc, self int) (stop []int, spared int) {
	for _, pid := range inside {
		switch {
		case pid == self:
		case daemonPart(pid, table):
			spared++
		default:
			stop = append(stop, pid)
		}
	}
	return stop, spared
}

// insideDir lists the processes whose working folder is dir or below it,
// also when dir is reached through a link (/var is /private/var on macOS).
func insideDir(dir string, cwds map[int]string) []int {
	dirs := []string{dir}
	if real, err := filepath.EvalSymlinks(dir); err == nil && real != dir {
		dirs = append(dirs, real)
	}
	var pids []int
	for pid, cwd := range cwds {
		for _, d := range dirs {
			if pid > 0 && (cwd == d || strings.HasPrefix(cwd, d+"/")) {
				pids = append(pids, pid)
				break
			}
		}
	}
	return pids
}

// daemonPart says if pid is a shared daemon, or a helper it started for
// itself: a codex program (codex-code-mode-host), which has the daemon's
// working folder. The commands the daemon runs for agents (a dev server,
// with the agent's folder) are not: they are the worktree's.
func daemonPart(pid int, table map[int]proc) bool {
	p, ok := table[pid]
	if !ok {
		return false
	}
	if sharedDaemon(p.argv) {
		return true
	}
	if len(p.argv) == 0 || !strings.HasPrefix(filepath.Base(p.argv[0]), "codex") {
		return false
	}
	for range 64 { // a reused pid could make a loop
		if p.ppid <= 1 || p.ppid == pid {
			return false
		}
		pid = p.ppid
		if p, ok = table[pid]; !ok {
			return false
		}
		if sharedDaemon(p.argv) {
			return true
		}
	}
	return false
}

// stopProcesses sends SIGTERM, waits up to two seconds, then SIGKILLs the
// processes still there.
func stopProcesses(pids []int) {
	for _, p := range pids {
		_ = syscall.Kill(p, syscall.SIGTERM)
	}
	for i := 0; i < 20 && len(pids) > 0; i++ {
		time.Sleep(100 * time.Millisecond)
		alive := pids[:0]
		for _, p := range pids {
			if syscall.Kill(p, 0) == nil {
				alive = append(alive, p)
			}
		}
		pids = alive
	}
	for _, p := range pids {
		_ = syscall.Kill(p, syscall.SIGKILL)
	}
}

// processCwds maps each of your processes to its working folder.
func processCwds() (map[int]string, error) {
	if onLinux() {
		return procCwds(), nil
	}
	return macCwds()
}

// macCwds is processCwds for macOS. lsof can end with an error and still
// have listed the processes, so then its output counts. Not after a timeout:
// the list may stop in the middle of a folder, and /r/fix-2 cut off to /r/fix
// is another worktree.
func macCwds() (map[int]string, error) {
	out, err := runOutput("lsof", "-d", "cwd", "-Fpn")
	if err != nil && (len(out) == 0 || errors.Is(err, context.DeadlineExceeded)) {
		return nil, fmt.Errorf("lsof: %w", err)
	}

	cwds := map[int]string{}
	for pid, cwd := range parseLsofCwds(out) {
		if n, err := strconv.Atoi(pid); err == nil {
			cwds[n] = cwd
		}
	}
	return cwds, nil
}

// processTable reads the parent and arguments of every process: from
// /proc on Linux, from ps on macOS. A variable so tests can make it fail.
var processTable = readProcessTable

func readProcessTable() (map[int]proc, error) {
	if onLinux() {
		return procTable()
	}
	return macProcessTable()
}

// macProcessTable is processTable for macOS.
func macProcessTable() (map[int]proc, error) {
	// comm is argv[0] whole, also with spaces in it; args is the command
	// line, which starts with it.
	comm, err := runOutput("ps", "-axww", "-o", "pid=,ppid=,comm=")
	if err != nil {
		return nil, fmt.Errorf("ps: %w", err)
	}
	args, err := runOutput("ps", "-axww", "-o", "pid=,args=")
	if err != nil {
		return nil, fmt.Errorf("ps: %w", err)
	}
	return parsePs(comm, args), nil
}

// parsePs reads the output of ps -o pid=,ppid=,comm= and ps -o pid=,args=.
// The arguments after argv[0] are split on spaces. A process whose command
// line does not start with its comm (it changed its own) only gets argv[0].
func parsePs(comm, args []byte) map[int]proc {
	table := map[int]proc{}
	for line := range strings.SplitSeq(string(comm), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			continue
		}
		rest := strings.TrimSpace(line)
		rest = strings.TrimSpace(rest[len(f[0]):])
		rest = strings.TrimSpace(rest[len(f[1]):])
		table[pid] = proc{ppid: ppid, argv: []string{rest}}
	}
	for line := range strings.SplitSeq(string(args), "\n") {
		pidText, cmdline, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		pid, err := strconv.Atoi(pidText)
		p, found := table[pid]
		if err != nil || !found {
			continue
		}
		cmdline = strings.TrimLeft(cmdline, " ")
		if after, ok := strings.CutPrefix(cmdline, p.argv[0]); ok && (after == "" || after[0] == ' ') {
			p.argv = append(p.argv, strings.Fields(after)...)
			table[pid] = p
		}
	}
	return table
}

// procTable is processTable for Linux.
func procTable() (map[int]proc, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	table := map[int]proc{}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue // gone already
		}
		ppid, ok := parseProcStatPPID(stat)
		if !ok {
			continue
		}
		cmdline, _ := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		table[pid] = proc{ppid: ppid, argv: parseCmdline(cmdline)}
	}
	return table, nil
}

// parseProcStatPPID reads the parent from /proc/<pid>/stat: "pid (comm)
// state ppid ...". comm can hold spaces and parentheses, so it reads from
// the last ")".
func parseProcStatPPID(stat []byte) (int, bool) {
	s := string(stat)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, false
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 2 {
		return 0, false
	}
	ppid, err := strconv.Atoi(f[1])
	return ppid, err == nil
}

// parseCmdline splits /proc/<pid>/cmdline, arguments ended by NUL bytes.
func parseCmdline(b []byte) []string {
	s := strings.TrimSuffix(string(b), "\x00")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\x00")
}
