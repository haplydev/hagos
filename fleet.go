package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The fleet: agentctl on more than one machine. Every machine runs its own
// agentctl, herdr server and watch service, and owns its worktrees, ports,
// reviews and destroys. The machine you type on (the hub) talks to the others
// only through `ssh <machine> agentctl ...`, so nothing has to be kept in
// sync. The machines are herdr's saved machines (herdr machine add); config
// for them goes in [machines.<label>]. See docs/fleet-plan.md.

// protocolVersion goes up when a hub and a node of different builds would
// misread each other.
const protocolVersion = 5 // 2: --harness, and the harness names (claude-code, pi-coding-agent); 3: prompt and info, which an older node would start as new work; 4: --job and --label, which an older node does not know; 5: -c, which an older node does not know

// version is set by make install.
var version = "dev"

type MachineConfig struct {
	Group     string `toml:"group,omitempty"`      // --on <group> picks among these
	Account   string `toml:"account,omitempty"`    // the Claude account it is logged in to
	MaxAgents int    `toml:"max_agents,omitempty"` // placement stops here (0: no limit)
	// MaxWorking stops placement while this many agents work (0: no limit).
	// Idle and done agents leave room.
	MaxWorking int      `toml:"max_working,omitempty"`
	Sleeps     bool     `toml:"sleeps,omitempty"`  // a laptop: picked last
	Repos      []string `toml:"repos,omitempty"`   // repos it takes (default: all it has)
	Target     string   `toml:"target,omitempty"`  // ssh target (machine add writes it; else herdr's)
	Session    string   `toml:"session,omitempty"` // herdr session there (default: default)
}

type Machine struct {
	Name    string // herdr label; for this machine its short host name
	ID      string // herdr profile ID ("" for this machine)
	Target  string // ssh target
	Session string // herdr session on the machine
	Local   bool
	Cfg     MachineConfig
}

// localName is this machine's name in the fleet: its short host name, or
// on a machine a hub runs, the name the hub knows it by.
func localName() string {
	if n := os.Getenv("AGENTCTL_MACHINE"); n != "" {
		return n
	}
	localNameOnce.Do(func() {
		// The name a hub gave this machine (machine add/sync writes it).
		if data, err := os.ReadFile(machineNameFile()); err == nil && strings.TrimSpace(string(data)) != "" {
			localNameVal = strings.TrimSpace(string(data))
			return
		}
		// On a Mac, os.Hostname follows the network (DHCP names);
		// LocalHostName stays.
		h := ""
		if runtime.GOOS == "darwin" {
			if out, err := exec.Command("scutil", "--get", "LocalHostName").Output(); err == nil {
				h = strings.TrimSpace(string(out))
			}
		}
		if h == "" {
			h, _ = os.Hostname()
		}
		h, _, _ = strings.Cut(strings.ToLower(h), ".")
		localNameVal = firstNonEmpty(h, "local")
	})
	return localNameVal
}

var (
	localNameOnce sync.Once
	localNameVal  string
)

func machineNameFile() string { return filepath.Join(configHome(), "machine-name") }

func localMachine(cfg Config) Machine {
	m := Machine{Name: localName(), Local: true}
	if c, ok := cfg.Machines[m.Name]; ok {
		m.Cfg = c
	} else {
		m.Cfg = cfg.Machines["local"]
	}
	return m
}

func (m Machine) is(name string) bool {
	if name == "" {
		return false
	}
	if m.Local && (name == "local" || name == m.Name) {
		return true
	}
	return !m.Local && (name == m.Name || name == m.ID)
}

// herdrMachine is a row of `herdr machine list --json`.
type herdrMachine struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Target  string `json:"target"`
	Session string `json:"session"`
	Enabled bool   `json:"enabled"`
}

func herdrMachines() ([]herdrMachine, error) {
	if fake := os.Getenv("AGENTCTL_MACHINES"); fake != "" { // tests
		var list []herdrMachine
		return list, json.Unmarshal([]byte(fake), &list)
	}
	if _, err := exec.LookPath("herdr"); err != nil {
		return nil, nil
	}
	out, err := exec.Command("herdr", "machine", "list", "--json").Output()
	if err != nil {
		return nil, fmt.Errorf("herdr machine list: %w", err)
	}
	var list []herdrMachine
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("herdr machine list: %w", err)
	}
	return list, nil
}

// machines lists the fleet: this machine first, then herdr's enabled saved
// machines that have a [machines.<label>] section (agentctl machine add
// writes it), so machines saved for herdr alone are left alone. A node (run
// by a hub) only knows itself.
func machines(cfg Config) []Machine {
	list := []Machine{localMachine(cfg)}
	if isNode() {
		return list
	}
	// The config says how to reach a machine (machine add writes target), so
	// herdr failing for a moment hides nothing. herdr only fills in sections
	// written by hand.
	var byLabel map[string]herdrMachine
	for _, name := range sortedKeys(cfg.Machines) {
		mc := cfg.Machines[name]
		if name == "local" || name == list[0].Name {
			continue
		}
		m := Machine{Name: name, Target: mc.Target, Session: mc.Session, Cfg: mc}
		if m.Target == "" {
			if byLabel == nil {
				byLabel = map[string]herdrMachine{}
				hms, _ := herdrMachines()
				for _, hm := range hms {
					byLabel[hm.Label] = hm
				}
			}
			hm, ok := byLabel[name]
			if !ok || !hm.Enabled {
				continue // not a machine herdr knows (yet)
			}
			m.ID, m.Target, m.Session = hm.ID, hm.Target, firstNonEmpty(m.Session, hm.Session)
		}
		list = append(list, m)
	}
	return list
}

func remoteMachines(cfg Config) []Machine {
	return machines(cfg)[1:]
}

func findMachine(cfg Config, name string) (Machine, error) {
	all := machines(cfg)
	for _, m := range all {
		if m.is(name) {
			return m, nil
		}
	}
	var names []string
	for _, m := range all {
		names = append(names, m.Name)
	}
	return Machine{}, fmt.Errorf("no machine called %q (machines: %s; add one with agentctl machine add)", name, strings.Join(names, ", "))
}

// machinesFor is what --on and default_machine mean: one machine, a group,
// or "any".
func machinesFor(cfg Config, spec string) ([]Machine, error) {
	all := machines(cfg)
	if spec == "any" {
		return all, nil
	}
	for _, m := range all {
		if m.is(spec) {
			return []Machine{m}, nil
		}
	}
	var group []Machine
	for _, m := range all {
		if m.Cfg.Group == spec {
			group = append(group, m)
		}
	}
	if len(group) > 0 {
		return group, nil
	}
	_, err := findMachine(cfg, spec)
	return nil, err
}

// isNode tells whether a hub runs this agentctl.
func isNode() bool { return os.Getenv("AGENTCTL_PROTOCOL") != "" }

// hubName is how the hub names a worktree on this machine.
func hubName(name string) string {
	if isNode() {
		return name + "@" + localName()
	}
	return name
}

// checkProtocol stops a node from acting on a hub it would misread.
func checkProtocol() error {
	p := os.Getenv("AGENTCTL_PROTOCOL")
	if p == "" || p == strconv.Itoa(protocolVersion) {
		return nil
	}
	return fmt.Errorf("agentctl on %s (%s) speaks protocol %d and the hub %s: run agentctl machine sync %s on the hub",
		localName(), version, protocolVersion, p, localName())
}

// --- ssh ---

func sshProgram() string { return firstNonEmpty(os.Getenv("AGENTCTL_SSH"), "ssh") }

// sshArgs are the options for every connection: one shared connection per
// machine (fast after the first call), short timeouts, and never a password
// prompt that would hang a background call.
func (m Machine) sshArgs(tty bool) []string {
	_ = os.MkdirAll(stateDir(), 0o755)
	args := []string{
		"-o", "ControlMaster=auto",
		"-o", "ControlPath=" + filepath.Join(stateDir(), "ssh-%C"),
		"-o", "ControlPersist=600",
		"-o", "ConnectTimeout=4",
		"-o", "ServerAliveInterval=10",
		"-o", "ServerAliveCountMax=3",
		"-o", "BatchMode=yes",
		// A new VM is trusted on first contact; a changed key still fails.
		"-o", "StrictHostKeyChecking=accept-new",
	}
	if tty {
		args = append(args, "-t")
	} else {
		args = append(args, "-T")
	}
	host, port := sshHost(m.Target)
	if port != "" {
		args = append(args, "-p", port)
	}
	return append(args, host)
}

// sshHost turns herdr's target (an ssh config alias, user@host or
// ssh://user@host:port) into ssh's host and port.
func sshHost(target string) (host, port string) {
	if !strings.HasPrefix(target, "ssh://") {
		return target, ""
	}
	u, err := url.Parse(target)
	if err != nil {
		return strings.TrimPrefix(target, "ssh://"), ""
	}
	host = u.Hostname()
	if u.User != nil {
		host = u.User.Username() + "@" + host
	}
	return host, u.Port()
}

// agentctlCommand is the remote command that runs agentctl with args. It
// goes through the user's login shell, so PATH has ~/.local/bin and the
// tools prepare commands use. interactive adds -i for what lives in
// .zshrc/.bashrc (mise activate and the like); only with a terminal.
func (m Machine) agentctlCommand(interactive bool, args []string) string {
	flags := "-l"
	if interactive {
		flags = "-i -l"
	}
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shellQuote(a)
	}
	// A login shell that is not sh-like (fish) cannot run "$@"; use sh then.
	inner := `s=${SHELL:-/bin/sh}; case ${s##*/} in sh|bash|zsh|dash|ksh) ;; *) s=/bin/sh ;; esac; ` +
		`exec "$s" ` + flags + ` -c 'exec "$HOME/.local/bin/agentctl" "$@"' agentctl ` + strings.Join(quoted, " ")
	// The node learns its name in the fleet, and your branch prefix: branches
	// are yours, not the login on that machine (ubuntu/eng-123).
	env := "AGENTCTL_PROTOCOL=" + strconv.Itoa(protocolVersion) + " AGENTCTL_MACHINE=" + shellQuote(m.Name) +
		" AGENTCTL_BRANCH_PREFIX=" + shellQuote(userPrefix())
	if m.Session != "" && m.Session != "default" {
		env += " AGENTCTL_HERDR_SESSION=" + shellQuote(m.Session)
	}
	return "env " + env + " sh -c " + shellQuote(inner)
}

func (m Machine) cmd(ctx context.Context, tty bool, remote string) *exec.Cmd {
	return exec.CommandContext(ctx, sshProgram(), append(m.sshArgs(tty), remote)...)
}

// sshError explains a failed ssh call. ssh exits 255 when it could not
// connect; anything else is the remote command's own exit.
func (m Machine) sshError(err error, stderr string) error {
	stderr = strings.TrimSpace(stderr)
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 255 {
		host, _ := sshHost(m.Target)
		bare := host[strings.LastIndex(host, "@")+1:]
		fix := fmt.Sprintf("run `ssh %s true` in a terminal to see what it needs", host)
		switch {
		case strings.Contains(stderr, "IDENTIFICATION HAS CHANGED") || strings.Contains(stderr, "Host key verification failed"):
			fix = fmt.Sprintf("a new machine with the same name? If so: ssh-keygen -R %s", bare)
		case strings.Contains(stderr, "Permission denied"):
			fix = fmt.Sprintf("your key is not accepted there; run `ssh %s true` in a terminal to see what it needs", host)
		case strings.Contains(stderr, "Could not resolve") || strings.Contains(stderr, "timed out") || strings.Contains(stderr, "No route"):
			fix = "is it on, and on your tailnet? See tailscale status"
		}
		return fmt.Errorf("cannot reach %s: %s (%s)", m.Name, firstNonEmpty(lastLine(stderr), err.Error()), fix)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s did not answer in time", m.Name)
	}
	if stderr != "" {
		return fmt.Errorf("%s: %s", m.Name, strings.TrimPrefix(stderr, "agentctl: "))
	}
	return fmt.Errorf("%s: %w", m.Name, err)
}

// run runs agentctl on m with your terminal attached. This machine runs it
// directly.
func (m Machine) run(args ...string) error {
	var cmd *exec.Cmd
	if m.Local {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		cmd = exec.Command(self, args...)
	} else {
		// Always an interactive shell: what you run should find the tools
		// your .bashrc sets up (mise, nvm), with a terminal or without (the
		// phone app, scripts).
		tty := interactive()
		cmd = m.cmd(context.Background(), tty, m.agentctlCommand(true, args))
		if !tty {
			cmd.Stderr = noJobControl{os.Stderr}
		}
	}
	cmd.Stdin, cmd.Stdout = os.Stdin, os.Stdout
	var stderr bytes.Buffer
	cmd.Stderr = io.MultiWriter(firstWriter(cmd.Stderr, os.Stderr), &stderr)
	err := cmd.Run()
	if err == nil {
		return nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() != 255 {
		return errAlreadyShown // the remote agentctl printed its own error
	}
	return m.sshError(err, stderr.String())
}

// noJobControl drops what bash -i and zsh -i say when they have no
// terminal.
type noJobControl struct{ w io.Writer }

func (n noJobControl) Write(p []byte) (int, error) {
	var keep []string
	for _, line := range strings.SplitAfter(string(p), "\n") {
		if !strings.Contains(line, "cannot set terminal process group") && !strings.Contains(line, "no job control in this shell") &&
			!strings.Contains(line, "can't change option: zle") {
			keep = append(keep, line)
		}
	}
	if _, err := io.WriteString(n.w, strings.Join(keep, "")); err != nil {
		return 0, err
	}
	return len(p), nil
}

func firstWriter(ws ...io.Writer) io.Writer {
	for _, w := range ws {
		if w != nil {
			return w
		}
	}
	return nil
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	return s[strings.LastIndex(s, "\n")+1:]
}

// errAlreadyShown is an error whose message the user has already seen.
var errAlreadyShown = errors.New("")

// output runs agentctl on m and returns what it prints.
func (m Machine) output(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	var cmd *exec.Cmd
	if m.Local {
		self, err := os.Executable()
		if err != nil {
			return nil, err
		}
		cmd = exec.CommandContext(ctx, self, args...)
	} else {
		cmd = m.cmd(ctx, false, m.agentctlCommand(false, args))
	}
	return runCapture(m, cmd, stdin)
}

// sh runs a plain shell script on m, for setup before agentctl is there.
func (m Machine) sh(ctx context.Context, stdin io.Reader, script string) ([]byte, error) {
	if m.Local {
		return runCapture(m, exec.CommandContext(ctx, "sh", "-c", script), stdin)
	}
	return runCapture(m, m.cmd(ctx, false, "sh -c "+shellQuote(script)), stdin)
}

// shTTY runs a shell script on m with your terminal attached (installers
// that ask questions).
func (m Machine) shTTY(script string) error {
	cmd := m.cmd(context.Background(), interactive(), "sh -c "+shellQuote(script))
	if m.Local {
		cmd = exec.Command("sh", "-c", script)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return m.sshError(err, "")
	}
	return nil
}

func runCapture(m Machine, cmd *exec.Cmd, stdin io.Reader) ([]byte, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.Bytes(), m.sshError(err, stderr.String())
	}
	return stdout.Bytes(), nil
}

// --- what a node tells the hub ---

type nodeRepo struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Origin string `json:"origin,omitempty"`
}

type nodeInfo struct {
	Protocol int        `json:"protocol"`
	Version  string     `json:"version"`
	OS       string     `json:"os"`
	Arch     string     `json:"arch"`
	Hostname string     `json:"hostname"`
	Agents   int        `json:"agents"`
	Working  int        `json:"working,omitempty"` // agents working right now
	Load     float64    `json:"load"`
	CPUs     int        `json:"cpus"`
	Repos    []nodeRepo `json:"repos"`
	Tools    []string   `json:"tools"`   // agent CLIs and tools found
	Secrets  []string   `json:"secrets"` // names set in secrets.env
	Watch    bool       `json:"watch"`   // the watch service runs
}

func (n *nodeInfo) hasRepo(name string) bool {
	for _, r := range n.Repos {
		if r.Name == name {
			return true
		}
	}
	return false
}

func (n *nodeInfo) has(tool string) bool {
	return slices.Contains(n.Tools, tool)
}

func fetchInfo(ctx context.Context, m Machine) (*nodeInfo, error) {
	out, err := m.output(ctx, nil, "node", "info")
	if err != nil {
		return nil, err
	}
	var info nodeInfo
	if err := json.Unmarshal(out, &info); err != nil {
		return nil, fmt.Errorf("%s: unexpected answer from agentctl node info (an old agentctl? run agentctl machine sync %s)", m.Name, m.Name)
	}
	if info.Protocol != protocolVersion {
		return nil, fmt.Errorf("%s runs agentctl %s (protocol %d), this one is %s (protocol %d): run agentctl machine sync %s",
			m.Name, info.Version, info.Protocol, version, protocolVersion, m.Name)
	}
	return &info, nil
}

type machineResult[T any] struct {
	m   Machine
	val T
	err error
}

// eachMachine runs f for every machine at once, with a time limit, and keeps
// the order.
func eachMachine[T any](ms []Machine, timeout time.Duration, f func(context.Context, Machine) (T, error)) []machineResult[T] {
	out := make([]machineResult[T], len(ms))
	var wg sync.WaitGroup
	for i, m := range ms {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			v, err := f(ctx, m)
			out[i] = machineResult[T]{m: m, val: v, err: err}
		})
	}
	wg.Wait()
	return out
}

// snapshot is the rows `agentctl list -o json --all` prints on a machine.
// The hub keeps the last one of every machine, so list shows a machine that
// is gone with what it last had, and completion works without asking.
func fetchRows(ctx context.Context, m Machine) ([]listRow, error) {
	out, err := m.output(ctx, nil, "list", "-o", "json", "--all")
	if err != nil {
		return nil, err
	}
	var rows []listRow
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, fmt.Errorf("%s: unexpected answer from agentctl list (run agentctl machine sync %s)", m.Name, m.Name)
	}
	for i := range rows {
		rows[i].Machine = m.Name
	}
	saveRows(m.Name, rows)
	return rows, nil
}

func rowsCachePath(machine string) string {
	return filepath.Join(stateDir(), "fleet", slugify(machine, 60)+".json")
}

func saveRows(machine string, rows []listRow) {
	data, err := json.Marshal(rows)
	if err != nil {
		return
	}
	path := rowsCachePath(machine)
	if os.MkdirAll(filepath.Dir(path), 0o755) == nil {
		_ = os.WriteFile(path, data, 0o644)
	}
}

func cachedRows(machine string) []listRow {
	var rows []listRow
	if data, err := os.ReadFile(rowsCachePath(machine)); err == nil {
		_ = json.Unmarshal(data, &rows)
	}
	return rows
}

// --- names: eng-123@vm-1 ---

// splitAt splits "eng-123@vm-1" into the name and the machine.
func splitAt(s string) (name, machine string) {
	i := strings.LastIndex(s, "@")
	if i <= 0 || i == len(s)-1 || strings.ContainsAny(s, " \t") || strings.Contains(s, "://") {
		return s, ""
	}
	return s[:i], s[i+1:]
}

func (r listRow) matches(name string) bool {
	if name == "" {
		return false
	}
	repo, short, hasRepo := strings.Cut(name, "/")
	if hasRepo && r.Repo == repo && (r.Name == short || r.Branch == short) {
		return true
	}
	return r.Name == name || r.Agent == name || r.Branch == name
}

// findRemote finds which other machine has the worktree or agent called
// name. It asks every machine; a machine that does not answer is not
// searched.
func findRemote(cfg Config, name string) (Machine, error) {
	var found []Machine
	var down []string
	up, gone := reachable(remoteMachines(cfg))
	for _, name := range sortedKeys(gone) {
		down = append(down, name)
	}
	for _, res := range eachMachine(up, 6*time.Second, fetchRows) {
		if res.err != nil {
			down = append(down, res.m.Name)
			continue
		}
		for _, r := range res.val {
			if r.matches(name) {
				found = append(found, res.m)
				break
			}
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		msg := fmt.Sprintf("no agent or worktree matches %q (see agentctl list)", name)
		if len(down) > 0 {
			msg += "; not checked, did not answer: " + strings.Join(down, ", ")
		}
		return Machine{}, errors.New(msg)
	}
	var options []string
	for _, m := range found {
		options = append(options, name+"@"+m.Name)
	}
	return Machine{}, fmt.Errorf("%q is on more than one machine: %s", name, strings.Join(options, ", "))
}

// --- placement: which machine gets new work ---

type candidate struct {
	m    Machine
	info *nodeInfo
	err  error
}

func (c candidate) full() bool {
	if c.info == nil {
		return false
	}
	mc := c.m.Cfg
	return (mc.MaxAgents > 0 && c.info.Agents >= mc.MaxAgents) || (mc.MaxWorking > 0 && c.info.Working >= mc.MaxWorking)
}

func countWorking(agents []Agent) int {
	n := 0
	for _, ag := range agents {
		if ag.AgentStatus == "working" {
			n++
		}
	}
	return n
}

// limited tells whether the machine has max_agents or max_working.
func (mc MachineConfig) limited() bool { return mc.MaxAgents > 0 || mc.MaxWorking > 0 }

// noRoomError says no machine can take new work because the ones that may
// are full (max_agents). Such work goes in the queue.
type noRoomError struct{ msg string }

func (e *noRoomError) Error() string { return e.msg }

// downError says no machine can take new work because the ones that may did
// not answer (asleep, offline). The queue tries such work again later.
type downError struct{ msg string }

func (e *downError) Error() string { return e.msg }

func (c candidate) describe() string {
	if c.info == nil {
		return c.m.Name
	}
	agents := strconv.Itoa(c.info.Agents)
	if c.m.Cfg.MaxAgents > 0 {
		agents += "/" + strconv.Itoa(c.m.Cfg.MaxAgents)
	}
	agents += " agents"
	if c.m.Cfg.MaxWorking > 0 {
		agents += fmt.Sprintf(", %d/%d working", c.info.Working, c.m.Cfg.MaxWorking)
	}
	return fmt.Sprintf("%s (%s, load %.1f)", c.m.Name, agents, c.info.Load)
}

// busy orders machines that may take work: awake before sleeping, then
// fewest agents, then lowest load per CPU.
func busyLess(a, b candidate) bool {
	if a.m.Cfg.Sleeps != b.m.Cfg.Sleeps {
		return !a.m.Cfg.Sleeps
	}
	if a.info.Agents != b.info.Agents {
		return a.info.Agents < b.info.Agents
	}
	return a.info.Load/float64(max(a.info.CPUs, 1)) < b.info.Load/float64(max(b.info.CPUs, 1))
}

// accepts tells why m cannot take work in repo ("" when it can), going by
// config only.
func accepts(m Machine, repo string, repoCfg Config) string {
	if repoCfg.Account != "" && m.Cfg.Account != repoCfg.Account {
		return fmt.Sprintf("%s needs account %q, %s has %q", repo, repoCfg.Account, m.Name, orDash(m.Cfg.Account))
	}
	if len(m.Cfg.Repos) > 0 && repo != "" && !containsFold(m.Cfg.Repos, repo) {
		return fmt.Sprintf("%s does not take %s (repos in [machines.%s])", m.Name, repo, m.Name)
	}
	return ""
}

func localInfo(a *app) *nodeInfo {
	info := &nodeInfo{Protocol: protocolVersion, Version: version, Hostname: localName(), Load: loadAverage()}
	agents, _ := a.h.Agents()
	info.Agents = len(agents)
	info.Working = countWorking(agents)
	info.CPUs = numCPU()
	for _, kr := range knownRepos(a.cfg) {
		info.Repos = append(info.Repos, nodeRepo{Name: kr.Name, Path: kr.Path})
	}
	return info
}

// place picks the machine for new work in repo. spec is --on (or "" for
// default_machine). The common case, work on this machine, asks no other
// machine anything.
func (a *app) place(spec, repo string, repoCfg Config) (Machine, error) {
	pinned := spec != ""
	spec = firstNonEmpty(spec, repoCfg.DefaultMachine, "local")
	if !pinned && (spec == "local" || spec == localName()) {
		// The usual case asks no other machine anything.
		lm := localMachine(a.cfg)
		if accepts(lm, repo, repoCfg) == "" && (!lm.Cfg.limited() || a.o.now || !(candidate{m: lm, info: localInfo(a)}).full()) {
			return lm, nil
		}
	}
	ms, err := machinesFor(a.cfg, spec)
	if err != nil {
		return Machine{}, err
	}
	// One machine named with --on: that one, or a clear no.
	if pinned && len(ms) == 1 {
		if why := accepts(ms[0], repo, repoCfg); why != "" {
			return Machine{}, errors.New(why)
		}
		return ms[0], nil
	}
	anyFull, anyDown := false, false
	pick := func(ms []Machine) (best *candidate, skipped []string) {
		var ok []candidate
		var allowed []Machine
		for _, m := range ms {
			if why := accepts(m, repo, repoCfg); why != "" {
				skipped = append(skipped, why)
				continue
			}
			allowed = append(allowed, m)
		}
		for _, res := range eachMachine(allowed, 8*time.Second, func(ctx context.Context, m Machine) (*nodeInfo, error) {
			if m.Local {
				return localInfo(a), nil
			}
			return fetchInfo(ctx, m)
		}) {
			c := candidate{m: res.m, info: res.val, err: res.err}
			switch {
			case c.err != nil:
				anyDown = true
				skipped = append(skipped, res.err.Error())
			case repo != "" && !c.info.hasRepo(repo):
				skipped = append(skipped, fmt.Sprintf("%s does not have %s", c.m.Name, repo))
			case c.full() && !a.o.now: // --now: start anyway
				anyFull = true
				skipped = append(skipped, c.describe()+" is full")
			default:
				ok = append(ok, c)
			}
		}
		if len(ok) == 0 {
			return nil, skipped
		}
		sort.SliceStable(ok, func(i, j int) bool { return busyLess(ok[i], ok[j]) })
		return &ok[0], skipped
	}

	best, skipped := pick(ms)
	if best == nil && !pinned && spec != "any" {
		// Overflow: the default has no room; any machine that does.
		var more []string
		best, more = pick(machines(a.cfg))
		skipped = append(skipped, more...)
	}
	if best == nil {
		msg := fmt.Sprintf("no machine can take this work:\n  %s", strings.Join(uniq(skipped), "\n  "))
		switch {
		case anyFull:
			return Machine{}, &noRoomError{msg}
		case anyDown:
			return Machine{}, &downError{msg}
		}
		return Machine{}, errors.New(msg)
	}
	for _, s := range uniq(skipped) {
		fmt.Fprintf(os.Stderr, "  skip: %s\n", s)
	}
	fmt.Fprintf(os.Stderr, "→ %s\n", best.describe())
	return best.m, nil
}

// --- forwarding commands to a machine ---

// forwardArgs is argv for another machine: without the hub's own options
// (--on, --session), and with name@machine as plain name.
func forwardArgs(argv []string, name string) []string {
	var out []string
	for i := 0; i < len(argv); i++ {
		a := argv[i]
		switch {
		case a == "--":
			return append(out, argv[i:]...)
		case a == "--on" || a == "--session":
			i++
			continue
		case a == "--now": // placement is the hub's
			continue
		case strings.HasPrefix(a, "--on=") || strings.HasPrefix(a, "--session="):
			continue
		}
		if n, m := splitAt(a); m != "" && n == name {
			a = n
		}
		out = append(out, a)
	}
	return out
}
