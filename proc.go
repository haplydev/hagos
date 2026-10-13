package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// On Linux, processes and their listening ports come from /proc: no netstat
// or lsof needed (a fresh server may have neither).

func onLinux() bool { return runtime.GOOS == "linux" }

// procCwds maps each of your processes to its working folder.
func procCwds() map[int]string {
	out := map[int]string{}
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if cwd, err := os.Readlink(filepath.Join("/proc", e.Name(), "cwd")); err == nil {
			out[pid] = cwd
		}
	}
	return out
}

// procListenInodes maps the socket inode of every listening TCP socket to
// its port, from /proc/net/tcp and tcp6.
func procListenInodes() map[string]int {
	out := map[string]int{}
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n")[1:] {
			fields := strings.Fields(line)
			if len(fields) < 10 || fields[3] != "0A" { // 0A: LISTEN
				continue
			}
			_, hexPort, ok := strings.Cut(fields[1], ":")
			if !ok {
				continue
			}
			port, err := strconv.ParseInt(hexPort, 16, 32)
			if err != nil {
				continue
			}
			out[fields[9]] = int(port)
		}
	}
	return out
}

// procListeners is listeners() for Linux.
func procListeners() []listener {
	inodes := procListenInodes()
	if len(inodes) == 0 {
		return nil
	}
	var list []listener
	for pid, cwd := range procCwds() {
		fds, err := os.ReadDir(filepath.Join("/proc", strconv.Itoa(pid), "fd"))
		if err != nil {
			continue
		}
		seen := map[int]bool{}
		l := listener{pid: pid, cwd: cwd}
		for _, fd := range fds {
			link, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "fd", fd.Name()))
			if err != nil || !strings.HasPrefix(link, "socket:[") {
				continue
			}
			if port, ok := inodes[strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]")]; ok && !seen[port] {
				seen[port] = true
				l.ports = append(l.ports, port)
			}
		}
		if len(l.ports) > 0 {
			list = append(list, l)
		}
	}
	return list
}

// logDir is where agentctl's background parts write their logs.
func logDir() string {
	if runtime.GOOS == "darwin" {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "Library", "Logs")
	}
	return stateDir()
}
