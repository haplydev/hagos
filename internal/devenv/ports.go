// Package devenv is what a worktree has of its own to run in: its env file
// with a port slot, the ports its programs listen on, and the processes
// still running in it.
package devenv

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
)

// SlotVar is the env variable with a worktree's port slot.
const SlotVar = "HAGOS_SLOT"

// oldSlotVar is SlotVar's name before the rename. Worktrees made then have
// it in their env file, and keep their slot.
const oldSlotVar = "AGENTCTL_SLOT"

// The env file of a worktree is in the worktree, where the agent or the branch
// can change it, and its values end up in shell commands. SetNumber only takes
// a slot or port that is a plain number; ShellSafe values need no quoting.
func SetNumber(vars map[string]string, k, v string) {
	if _, err := strconv.Atoi(v); err == nil {
		vars[k] = v
	}
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]*$`)

// ShellSafe says if v can go in a shell command without quotes.
func ShellSafe(v string) bool { return shellSafe.MatchString(v) }

var envLine = regexp.MustCompile(`^\s*(export\s+)?([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*)$`)

// ReadEnv parses a dotenv file (KEY=VALUE, optional "export", # comments).
// A file it cannot read gives none.
func ReadEnv(path string) map[string]string {
	data, _ := os.ReadFile(path)
	return ParseEnv(data)
}

// ParseEnv parses the text of a dotenv file.
func ParseEnv(data []byte) map[string]string {
	env := map[string]string{}
	for line := range strings.SplitSeq(string(data), "\n") {
		m := envLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		env[m[2]] = strings.Trim(strings.TrimSpace(m[3]), `"'`)
	}
	if _, ok := env[SlotVar]; !ok {
		if n, ok := env[oldSlotVar]; ok {
			env[SlotVar] = n
		}
	}
	return env
}

// Ports for shared services (one Postgres, one Redis ...) must not be moved
// per worktree, so auto-detection skips them.
var sharedService = regexp.MustCompile(`(?i)PG|POSTGRES|DB|DATABASE|REDIS|MYSQL|MONGO|RABBIT|AMQP|KAFKA|SMTP|SFTP|SSH|ELASTIC|MEMCACHE`)

// DetectPorts finds *_PORT / PORT variables in the primary checkout's env
// files and uses their values as base ports.
func DetectPorts(r *git.Repo, cfg config.Config) map[string]int {
	ports := map[string]int{}
	files := append([]string{}, cfg.Copy...)
	files = append(files, cfg.EnvFile, ".env.example", ".env.sample", ".env.development")
	for _, name := range files {
		for k, v := range ReadEnv(filepath.Join(r.Primary, name)) {
			if k != "PORT" && !strings.HasSuffix(k, "_PORT") {
				continue
			}
			if sharedService.MatchString(k) {
				continue
			}
			if n, err := strconv.Atoi(v); err == nil && n >= 1024 && n < 65000 {
				if _, seen := ports[k]; !seen {
					ports[k] = n
				}
			}
		}
	}
	return ports
}

// PortAnswers tells whether something accepts connections on p. Unlike
// PortBusy it never takes the port, so it is safe while a server starts there.
func PortAnswers(p int) bool {
	c, err := net.DialTimeout("tcp", fmt.Sprintf("localhost:%d", p), 150*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// PortBusy tells whether p is taken: something answers there, or it cannot be
// listened on.
func PortBusy(p int) bool {
	if PortAnswers(p) {
		return true
	}
	l, err := net.Listen("tcp", fmt.Sprintf(":%d", p))
	if err != nil {
		return true
	}
	l.Close()
	return false
}

// AllocatePorts picks the lowest slot N >= 1 where base+N*stride is free for
// every port: not listening now, and not claimed by another worktree's env
// file (it may just be stopped).
func AllocatePorts(r *git.Repo, cfg config.Config, bases map[string]int, skip string) (int, map[string]int, error) {
	claimed := map[int]bool{}
	slots := map[int]bool{}
	wts, _ := r.Worktrees()
	for _, wt := range wts {
		if wt.Path == skip {
			continue
		}
		env := ReadEnv(filepath.Join(wt.Path, cfg.EnvFile))
		if n, err := strconv.Atoi(env[SlotVar]); err == nil {
			slots[n] = true
		}
		for k := range bases {
			if p, err := strconv.Atoi(env[k]); err == nil {
				claimed[p] = true
			}
		}
	}
	stride := max(cfg.PortStride, 1)
	for n := 1; n <= 200; n++ {
		if slots[n] {
			continue
		}
		ports := map[string]int{}
		ok := true
		for k, base := range bases {
			p := base + n*stride
			if p > 65535 || claimed[p] || PortBusy(p) {
				ok = false
				break
			}
			ports[k] = p
		}
		if ok {
			return n, ports, nil
		}
	}
	return 0, nil, fmt.Errorf("no free port slot found for %v", config.SortedKeys(bases))
}

// WriteEnv sets vars in the dotenv file name in a worktree: existing lines
// are updated in place (keeping "export"), new ones are appended in an
// Hagos block.
func WriteEnv(worktree, name string, vars map[string]string) error {
	data, err := git.ReadIn(worktree, name)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	lines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(data) == 0 {
		lines = nil
	}
	useExport := false
	done := map[string]bool{}
	for i, line := range lines {
		m := envLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		if m[1] != "" {
			useExport = true
		}
		if v, ok := vars[m[2]]; ok {
			lines[i] = m[1] + m[2] + "=" + quoteEnv(v)
			done[m[2]] = true
		}
	}
	var added []string
	for _, k := range config.SortedKeys(vars) {
		if done[k] {
			continue
		}
		prefix := ""
		if useExport {
			prefix = "export "
		}
		added = append(added, prefix+k+"="+quoteEnv(vars[k]))
	}
	if len(added) > 0 {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, "# Set by Hagos for this worktree")
		lines = append(lines, added...)
	}
	return git.WriteIn(worktree, name, []byte(strings.Join(lines, "\n")+"\n"), 0o644)
}

func quoteEnv(v string) string {
	if strings.ContainsAny(v, " \t#\"'$") {
		return `"` + strings.ReplaceAll(v, `"`, `\"`) + `"`
	}
	return v
}

// netstat -anv lines end the process column with "name:pid" before a 5-digit
// hex state; the local address ends with ".port".
var listenLine = regexp.MustCompile(`^tcp(?:4|6|46)\s+\d+\s+\d+\s+(\S+)\s+\S+\s+LISTEN\s.*:(\d+)\s+[0-9a-f]{5}\s`)

// Listener is a process that listens on TCP ports.
type Listener struct {
	PID   int
	CWD   string // "" when Hagos may not see it (another user's process)
	Ports []int
}

// outputTimeout and outputWaitDelay control how long runOutput waits. Tests
// make them shorter.
var (
	outputTimeout   = 15 * time.Second
	outputWaitDelay = time.Second
	whoAnswersWait  = 200 * time.Millisecond
)

// runOutput runs a command and gives its standard output, so that share, dev
// and destroy cannot hang on it. After a timeout the error is a
// context.DeadlineExceeded, and the output may be cut off anywhere. Tests
// replace it.
var runOutput = func(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), outputTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = outputWaitDelay // a child that holds the output open does not keep us waiting
	out, err := cmd.Output()
	if err != nil && ctx.Err() != nil {
		err = fmt.Errorf("no answer in %s: %w", outputTimeout, ctx.Err())
	}
	return out, err
}

// portsByPID maps a process ID to the TCP ports it listens on.
type portsByPID map[string]map[int]bool

func (m portsByPID) add(pid string, port int) {
	if m[pid] == nil {
		m[pid] = map[int]bool{}
	}
	m[pid][port] = true
}

// parseNetstat reads the listeners from `netstat -anv -p tcp`.
func parseNetstat(out []byte) portsByPID {
	byPID := portsByPID{}
	for line := range strings.SplitSeq(string(out), "\n") {
		m := listenLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		addr, pid := m[1], m[2]
		port, err := strconv.Atoi(addr[strings.LastIndex(addr, ".")+1:])
		if err != nil {
			continue
		}
		byPID.add(pid, port)
	}
	return byPID
}

// parseLsofListen reads the listeners from `lsof -nP -iTCP -sTCP:LISTEN -Fpn`:
// "p<pid>" starts a process, "n<address>:<port>" is one of its sockets
// ("*:8081", "127.0.0.1:631", "[::1]:631"). Other lines ("f<fd>") are skipped.
func parseLsofListen(out []byte) portsByPID {
	byPID := portsByPID{}
	pid := ""
	for line := range strings.SplitSeq(string(out), "\n") {
		switch {
		case strings.HasPrefix(line, "p"):
			pid = line[1:]
			if _, err := strconv.Atoi(pid); err != nil {
				pid = ""
			}
		case strings.HasPrefix(line, "n") && pid != "":
			i := strings.LastIndex(line, ":")
			if i < 0 || strings.Contains(line, "->") {
				continue
			}
			if port, err := strconv.Atoi(line[i+1:]); err == nil && port > 0 {
				byPID.add(pid, port)
			}
		}
	}
	return byPID
}

// parseLsofCwds reads `lsof -d cwd -Fpn` into a map from PID to folder.
func parseLsofCwds(out []byte) map[string]string {
	cwds := map[string]string{}
	pid := ""
	for line := range strings.SplitSeq(string(out), "\n") {
		switch {
		case strings.HasPrefix(line, "p"):
			pid = line[1:]
		case strings.HasPrefix(line, "n") && pid != "":
			cwds[pid] = line[1:]
		}
	}
	return cwds
}

// Listeners finds the processes listening on TCP ports and their working
// folders. netstat finds the listeners quickly; lsof then only looks up the
// working folders of those processes. partial is true when the list may
// leave out other users' and root's listeners.
func Listeners() (list []Listener, partial bool) {
	if onLinux() {
		return procListeners(), false
	}
	return macListeners()
}

// macListeners is Listeners() for macOS. netstat on macOS 27 lists no
// sockets at all; then lsof finds the listeners too. lsof is slower, and
// without root it leaves out other users' and root's processes: partial.
func macListeners() (list []Listener, partial bool) {
	var byPID portsByPID
	if out, err := runOutput("netstat", "-anv", "-p", "tcp"); err == nil {
		byPID = parseNetstat(out)
	}
	if len(byPID) == 0 {
		// lsof exits 1 when it finds nothing; the output says enough.
		out, _ := runOutput("lsof", "-b", "-w", "-nP", "-iTCP", "-sTCP:LISTEN", "-Fpn")
		byPID, partial = parseLsofListen(out), os.Geteuid() != 0
	}
	if len(byPID) == 0 {
		return nil, partial
	}
	pids := make([]string, 0, len(byPID))
	for pid := range byPID {
		pids = append(pids, pid)
	}
	sort.Strings(pids)
	// -b -w: skip calls that can block and warnings; about twice as fast.
	cwds := lsofCwds(pids)
	for _, pid := range pids {
		l := Listener{CWD: cwds[pid]}
		l.PID, _ = strconv.Atoi(pid)
		for port := range byPID[pid] {
			l.Ports = append(l.Ports, port)
		}
		sort.Ints(l.Ports)
		list = append(list, l)
	}
	return list, partial
}

// lsofCwds looks up the working folders of the processes pids.
func lsofCwds(pids []string) map[string]string {
	// -b -w: skip calls that can block and warnings; about twice as fast.
	out, _ := runOutput("lsof", "-b", "-w", "-a", "-d", "cwd", "-p", strings.Join(pids, ","), "-Fpn")
	return parseLsofCwds(out)
}

// WhoAnswers connects to host:port, as the share's upstream does, and finds
// the process that accepted the connection: a listener list can miss a
// process (see macListeners), this cannot. It is false when Hagos cannot see
// that process. Only macOS (lsof).
func WhoAnswers(host string, port int) (Listener, bool) {
	c, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 2*time.Second)
	if err != nil {
		return Listener{}, false
	}
	defer c.Close()
	// localhost may have gone to ::1: lsof writes [::1]:port, like JoinHostPort.
	local := c.LocalAddr().(*net.TCPAddr)
	ours := net.JoinHostPort(local.IP.String(), strconv.Itoa(local.Port))
	// The server's side of the connection: from :port to our address.
	want := fmt.Sprintf(":%d->%s", port, ours)
	// It shows up once the app has accepted the connection; give it a moment.
	for range 10 {
		out, _ := runOutput("lsof", "-b", "-w", "-nP", "-iTCP@"+ours, "-Fpn")
		pid := ""
		for line := range strings.SplitSeq(string(out), "\n") {
			switch {
			case strings.HasPrefix(line, "p"):
				pid = line[1:]
			case strings.HasPrefix(line, "n") && strings.HasSuffix(line, want) && pid != "":
				n, err := strconv.Atoi(pid)
				if err != nil || n == os.Getpid() {
					continue
				}
				return Listener{PID: n, CWD: lsofCwds([]string{pid})[pid], Ports: []int{port}}, true
			}
		}
		time.Sleep(whoAnswersWait)
	}
	return Listener{}, false
}

// ListeningByDir maps each working folder to the TCP ports that processes
// running in it listen on.
func ListeningByDir() map[string][]int {
	byDir := map[string][]int{}
	ls, _ := Listeners()
	for _, l := range ls {
		byDir[l.CWD] = append(byDir[l.CWD], l.Ports...)
	}
	return byDir
}

// PortsIn lists the ports used by processes in dir or below it, the web port
// first, then the rest in order.
func PortsIn(byDir map[string][]int, dir string, webPort int) []int {
	seen := map[int]bool{}
	var ports []int
	for d, ps := range byDir {
		if d != dir && !strings.HasPrefix(d, dir+"/") {
			continue
		}
		for _, p := range ps {
			if !seen[p] {
				seen[p] = true
				ports = append(ports, p)
			}
		}
	}
	sort.Slice(ports, func(i, j int) bool {
		if (ports[i] == webPort) != (ports[j] == webPort) {
			return ports[i] == webPort
		}
		return ports[i] < ports[j]
	})
	return ports
}
