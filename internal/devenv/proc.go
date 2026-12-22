package devenv

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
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

// procListeners is Listeners() for Linux.
func procListeners() []Listener {
	inodes := procListenInodes()
	if len(inodes) == 0 {
		return nil
	}
	var list []Listener
	found := map[string]bool{}
	for pid, cwd := range procCwds() {
		fds, err := os.ReadDir(filepath.Join("/proc", strconv.Itoa(pid), "fd"))
		if err != nil {
			continue
		}
		seen := map[int]bool{}
		l := Listener{PID: pid, CWD: cwd}
		for _, fd := range fds {
			link, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "fd", fd.Name()))
			if err != nil || !strings.HasPrefix(link, "socket:[") {
				continue
			}
			inode := strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]")
			if port, ok := inodes[inode]; ok {
				found[inode] = true
				if !seen[port] {
					seen[port] = true
					l.Ports = append(l.Ports, port)
				}
			}
		}
		if len(l.Ports) > 0 {
			list = append(list, l)
		}
	}
	// The rest are other users' processes: who they are is not known.
	others := Listener{}
	for inode, port := range inodes {
		if !found[inode] && !slices.Contains(others.Ports, port) {
			others.Ports = append(others.Ports, port)
		}
	}
	if len(others.Ports) > 0 {
		list = append(list, others)
	}
	return list
}
