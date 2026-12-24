package fleet

import (
	"bytes"
	"context"
	"encoding/base64"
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

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

// The fleet: Hagos on more than one machine. Every machine runs its own
// Hagos, herdr server and watch service, and owns its worktrees, ports,
// reviews and destroys. The machine you type on (the hub) talks to the others
// through `ssh <machine> hagos ...`, or the node API their Hagos
// serves (api.go), so nothing has to be kept in sync. The machines are
// herdr's saved machines (herdr machine add); config for them goes in
// [machines.<label>]. See docs/fleet-plan.md.

// ProtocolVersion goes up when a hub and a node of different builds would
// misread each other.
const ProtocolVersion = 9 // 2: --harness, and the harness names (claude-code, pi-coding-agent); 3: prompt and info, which an older node would start as new work; 4: --job and --label, which an older node does not know; 5: -c, which an older node does not know; 6: autonomy, which an older node skips in hub.toml and so has no limit; 7: archive, which an older node would start as new work; 8: --workstream-info, which an older node does not know; 9: comments, which an older node would start as new work

// Machine represents either this machine (Local: true) or a remote node.
type Machine struct {
	Name    string // herdr label; for this machine its short host name
	ID      string // herdr profile ID ("" for this machine)
	Target  string // ssh target
	Session string // herdr session on the machine
	Local   bool
	Member  bool   // it joined by itself (members.go): no config section
	NodeID  string // a member's tailscale node ID: its ssh host key is kept by it
	Pool    string // the pool that made it: it may not have a repo yet, and gets it without a question
	Tunnel  bool   // reached through the hub's outbound tunnel, not ssh or direct node API
	Cfg     config.MachineConfig
}

// LocalName is this machine's name in the fleet: its short host name, or
// on a machine a hub runs, the name the hub knows it by.
func LocalName() string {
	if n := config.Getenv("HAGOS_MACHINE"); n != "" {
		return n
	}
	localNameOnce.Do(func() {
		// The name a hub gave this machine (machine add/sync writes it).
		if data, err := os.ReadFile(MachineNameFile()); err == nil && strings.TrimSpace(string(data)) != "" {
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
		localNameVal = config.FirstNonEmpty(h, "local")
	})
	return localNameVal
}

var (
	localNameOnce sync.Once
	localNameVal  string
)

// MachineNameFile returns the path where a hub writes this node's fleet name.
func MachineNameFile() string { return filepath.Join(config.ConfigHome(), "machine-name") }

// PoolNameFile holds the name of the pool that made this machine, as the
// hub gave it (node setup, node join). It is not there on other machines.
func PoolNameFile() string { return filepath.Join(config.ConfigHome(), "pool") }

// ThisPool is the pool that made this machine, or "".
func ThisPool() string {
	data, _ := os.ReadFile(PoolNameFile())
	return strings.TrimSpace(string(data))
}

// LocalMachine returns the Machine record for this host.
func LocalMachine(cfg config.Config) Machine {
	m := Machine{Name: LocalName(), Local: true}
	if c, ok := cfg.Machines[m.Name]; ok {
		m.Cfg = c
	} else {
		m.Cfg = cfg.Machines["local"]
	}
	return m
}

// Is reports whether name refers to m.
func (m Machine) Is(name string) bool {
	if name == "" {
		return false
	}
	if m.Local && (name == "local" || name == m.Name) {
		return true
	}
	return !m.Local && (name == m.Name || name == m.ID)
}

// HerdrMachine is a row of `herdr machine list --json`.
type HerdrMachine struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Target  string `json:"target"`
	Session string `json:"session"`
	Enabled bool   `json:"enabled"`
}

// HerdrMachines queries herdr for its saved remote machines.
func HerdrMachines() ([]HerdrMachine, error) {
	if fake := config.Getenv("HAGOS_MACHINES"); fake != "" { // tests
		var list []HerdrMachine
		return list, json.Unmarshal([]byte(fake), &list)
	}
	if _, err := exec.LookPath("herdr"); err != nil {
		return nil, nil
	}
	out, err := exec.Command("herdr", "machine", "list", "--json").Output()
	if err != nil {
		return nil, fmt.Errorf("herdr machine list: %w", err)
	}
	var list []HerdrMachine
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("herdr machine list: %w", err)
	}
	return list, nil
}

// Machines lists the fleet: this machine first, then herdr's enabled saved
// machines that have a [machines.<label>] section (hagos machine add
// writes it), so machines saved for herdr alone are left alone, then the
// machines that joined by themselves (members.go). A node (run by a hub)
// only knows itself.
func Machines(cfg config.Config) []Machine {
	list := []Machine{LocalMachine(cfg)}
	if IsNode() {
		return list
	}
	// The config says how to reach a machine (machine add writes target), so
	// herdr failing for a moment hides nothing. herdr only fills in sections
	// written by hand.
	var byLabel map[string]HerdrMachine
	for _, name := range config.SortedKeys(cfg.Machines) {
		mc := cfg.Machines[name]
		if name == "local" || name == list[0].Name {
			continue
		}
		m := Machine{Name: name, Target: mc.Target, Session: mc.Session, Cfg: mc}
		if m.Target == "" {
			if byLabel == nil {
				byLabel = map[string]HerdrMachine{}
				hms, _ := HerdrMachines()
				for _, hm := range hms {
					byLabel[hm.Label] = hm
				}
			}
			hm, ok := byLabel[name]
			if !ok || !hm.Enabled {
				continue // not a machine herdr knows (yet)
			}
			m.ID, m.Target, m.Session = hm.ID, hm.Target, config.FirstNonEmpty(m.Session, hm.Session)
		}
		list = append(list, m)
	}
	// The machines that joined by themselves. A name the config has is the
	// config's.
	members := Members()
	if len(members) == 0 {
		return list
	}
	have := map[string]bool{}
	for _, m := range list {
		have[m.Name] = true
	}
	for _, mb := range members {
		if !have[mb.Name] {
			list = append(list, mb.Machine())
		}
	}
	return list
}

// TakenNames are the names a machine that joins cannot have: this machine's
// own, and the machines, groups and pools of the config.
func TakenNames(cfg config.Config) []string {
	names := []string{LocalName()}
	for name, mc := range cfg.Machines {
		names = append(names, name, mc.Group)
	}
	for _, mb := range Members() {
		names = append(names, mb.Group)
	}
	for name := range cfg.Pools {
		names = append(names, name)
	}
	return slices.DeleteFunc(names, func(n string) bool { return n == "" })
}

// RemoteMachines returns all fleet machines other than this host.
func RemoteMachines(cfg config.Config) []Machine {
	return Machines(cfg)[1:]
}

// FindMachine looks up one machine by name, id, or "local".
func FindMachine(cfg config.Config, name string) (Machine, error) {
	all := Machines(cfg)
	for _, m := range all {
		if m.Is(name) {
			return m, nil
		}
	}
	var names []string
	for _, m := range all {
		names = append(names, m.Name)
	}
	return Machine{}, fmt.Errorf("no machine called %q (machines: %s; add one with hagos machine add)", name, strings.Join(names, ", "))
}

// MachinesFor is what --on and default_machine mean: one machine, a group
// (a pool is one), or "any".
func MachinesFor(cfg config.Config, spec string) ([]Machine, error) {
	all := Machines(cfg)
	if spec == "any" {
		return all, nil
	}
	for _, m := range all {
		if m.Is(spec) {
			return []Machine{m}, nil
		}
	}
	var group []Machine
	for _, m := range all {
		if m.Cfg.Group == spec {
			group = append(group, m)
		}
	}
	if _, ok := cfg.Pools[spec]; len(group) > 0 || ok {
		return group, nil // a pool with no machines yet: they come
	}
	_, err := FindMachine(cfg, spec)
	return nil, err
}

// IsNode tells whether a hub runs this Hagos.
func IsNode() bool { return config.Getenv("HAGOS_PROTOCOL") != "" }

// HubName is how the hub names a worktree on this machine.
func HubName(name string) string {
	if IsNode() {
		return name + "@" + LocalName()
	}
	return name
}

// CheckProtocol stops a node from acting on a hub it would misread.
func CheckProtocol(version string) error {
	p := config.Getenv("HAGOS_PROTOCOL")
	if p == "" || p == strconv.Itoa(ProtocolVersion) {
		return nil
	}
	return fmt.Errorf("Hagos on %s (%s) speaks protocol %d and the hub %s: run hagos machine sync %s on the hub",
		LocalName(), version, ProtocolVersion, p, LocalName())
}

// --- ssh ---

// SSHProgram returns the ssh executable to invoke (overridable via HAGOS_SSH).
func SSHProgram() string { return config.FirstNonEmpty(config.Getenv("HAGOS_SSH"), "ssh") }

// SSHArgs are the options for every connection: one shared connection per
// machine (fast after the first call), short timeouts, and never a password
// prompt that would hang a background call.
func (m Machine) SSHArgs(tty bool) []string {
	_ = os.MkdirAll(config.StateDir(), 0o755)
	args := []string{
		"-o", "ControlMaster=auto",
		"-o", "ControlPath=" + filepath.Join(config.StateDir(), "ssh-%C"),
		"-o", "ControlPersist=600",
		"-o", "ConnectTimeout=4",
		"-o", "ServerAliveInterval=10",
		"-o", "ServerAliveCountMax=3",
		"-o", "BatchMode=yes",
		// A new VM is trusted on first contact; a changed key still fails.
		"-o", "StrictHostKeyChecking=accept-new",
	}
	if m.NodeID != "" {
		// A member's host key goes by its node ID, not its address: a new
		// machine may get the address of one that is gone.
		_ = os.MkdirAll(filepath.Dir(MembersKnownHosts()), 0o755)
		args = append(args, "-o", "HostKeyAlias="+hostKeyAlias(m.NodeID), "-o", "UserKnownHostsFile="+MembersKnownHosts())
	}
	if tty {
		args = append(args, "-t")
	} else {
		args = append(args, "-T")
	}
	host, port := SSHHost(m.Target)
	if port != "" {
		args = append(args, "-p", port)
	}
	return append(args, host)
}

// SSHHost turns herdr's target (an ssh config alias, user@host or
// ssh://user@host:port) into ssh's host and port.
func SSHHost(target string) (host, port string) {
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

// HagosCommand is the remote command that runs Hagos with args. It
// goes through the user's login shell, so PATH has ~/.local/bin and the
// tools prepare commands use. interactive adds -i for what lives in
// .zshrc/.bashrc (mise activate and the like); only with a terminal.
func (m Machine) HagosCommand(interactive bool, args []string) string {
	flags := "-l"
	if interactive {
		flags = "-i -l"
	}
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = config.ShellQuote(a)
	}
	// A login shell that is not sh-like (fish) cannot run "$@"; use sh then.
	inner := `s=${SHELL:-/bin/sh}; case ${s##*/} in sh|bash|zsh|dash|ksh) ;; *) s=/bin/sh ;; esac; ` +
		`exec "$s" ` + flags + ` -c 'exec "$HOME/.local/bin/hagos" "$@"' hagos ` + strings.Join(quoted, " ")
	// The node learns its name in the fleet, and your branch prefix: branches
	// are yours, not the login on that machine (ubuntu/eng-123).
	env := "HAGOS_PROTOCOL=" + strconv.Itoa(ProtocolVersion) + " HAGOS_MACHINE=" + config.ShellQuote(m.Name) +
		" HAGOS_BRANCH_PREFIX=" + config.ShellQuote(config.UserPrefix())
	if m.Session != "" && m.Session != "default" {
		env += " HAGOS_HERDR_SESSION=" + config.ShellQuote(m.Session)
	}
	return "env " + env + " sh -c " + config.ShellQuote(inner)
}

// Cmd builds an exec.Cmd that runs remote over ssh on m.
func (m Machine) Cmd(ctx context.Context, tty bool, remote string) *exec.Cmd {
	return exec.CommandContext(ctx, SSHProgram(), append(m.SSHArgs(tty), remote)...)
}

// SSHError explains a failed ssh call. ssh exits 255 when it could not
// connect; anything else is the remote command's own exit.
func (m Machine) SSHError(err error, stderr string) error {
	stderr = strings.TrimSpace(stderr)
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 255 {
		host, _ := SSHHost(m.Target)
		bare := host[strings.LastIndex(host, "@")+1:]
		fix := fmt.Sprintf("run `ssh %s true` in a terminal to see what it needs", host)
		switch {
		case strings.Contains(stderr, "IDENTIFICATION HAS CHANGED") || strings.Contains(stderr, "Host key verification failed"):
			fix = fmt.Sprintf("a new machine with the same name? If so: ssh-keygen -R %s", bare)
			if m.NodeID != "" {
				fix = fmt.Sprintf("its host key changed, though the tailnet says it is the same node. If it was set up again: ssh-keygen -R %s -f %s", hostKeyAlias(m.NodeID), MembersKnownHosts())
			}
		case strings.Contains(stderr, "Permission denied"):
			fix = fmt.Sprintf("your key is not accepted there; run `ssh %s true` in a terminal to see what it needs", host)
		case strings.Contains(stderr, "Could not resolve") || strings.Contains(stderr, "timed out") || strings.Contains(stderr, "No route"):
			fix = "is it on, and on your tailnet? See tailscale status"
		}
		return fmt.Errorf("cannot reach %s: %s (%s)", m.Name, config.FirstNonEmpty(config.LastLine(stderr), err.Error()), fix)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("%s did not answer in time", m.Name)
	}
	if stderr != "" {
		return fmt.Errorf("%s: %s", m.Name, strings.TrimPrefix(stderr, "hagos: "))
	}
	return fmt.Errorf("%s: %w", m.Name, err)
}

// Run runs Hagos on m with your terminal attached. This machine runs it
// directly; a tunneled machine runs it over the hub's watch tunnel.
func (m Machine) Run(args ...string) error {
	if m.Tunnel {
		code, err := m.tunnelExec(context.Background(), nil, os.Stdout, os.Stderr, args)
		if err != nil {
			return err
		}
		if code != 0 {
			return ErrAlreadyShown
		}
		return nil
	}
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
		tty := config.Interactive()
		cmd = m.Cmd(context.Background(), tty, m.HagosCommand(true, args))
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
		return ErrAlreadyShown // the remote Hagos printed its own error
	}
	return m.SSHError(err, stderr.String())
}

// noJobControl drops what an interactive shell says when it has no
// terminal (config.ShellNoise).
type noJobControl struct{ w io.Writer }

func (n noJobControl) Write(p []byte) (int, error) {
	if _, err := io.WriteString(n.w, config.ShellNoise.ReplaceAllString(string(p), "")); err != nil {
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

// ErrAlreadyShown is an error whose message the user has already seen.
var ErrAlreadyShown = errors.New("")

// Output runs Hagos on m and returns what it prints.
func (m Machine) Output(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	if m.Tunnel {
		var stdout, stderr bytes.Buffer
		code, err := m.tunnelExec(ctx, stdin, &stdout, &stderr, args)
		if err != nil {
			return stdout.Bytes(), err
		}
		if code != 0 {
			msg := strings.TrimSpace(stderr.String())
			if msg != "" {
				return stdout.Bytes(), fmt.Errorf("%s: %s", m.Name, strings.TrimPrefix(msg, "hagos: "))
			}
			return stdout.Bytes(), fmt.Errorf("%s: exit status %d", m.Name, code)
		}
		return stdout.Bytes(), nil
	}
	var cmd *exec.Cmd
	if m.Local {
		self, err := os.Executable()
		if err != nil {
			return nil, err
		}
		cmd = exec.CommandContext(ctx, self, args...)
	} else {
		cmd = m.Cmd(ctx, false, m.HagosCommand(false, args))
	}
	return runCapture(m, cmd, stdin)
}

// Sh runs a plain shell script on m, for setup before Hagos is there.
func (m Machine) Sh(ctx context.Context, stdin io.Reader, script string) ([]byte, error) {
	if m.Tunnel && m.Target == "" {
		return nil, fmt.Errorf("%s is connected over a tunnel and has no ssh access", m.Name)
	}
	if m.Local {
		return runCapture(m, exec.CommandContext(ctx, "sh", "-c", script), stdin)
	}
	return runCapture(m, m.Cmd(ctx, false, "sh -c "+config.ShellQuote(script)), stdin)
}

// ShTTY runs a shell script on m with your terminal attached (installers
// that ask questions).
func (m Machine) ShTTY(script string) error {
	if m.Tunnel && m.Target == "" {
		return fmt.Errorf("%s is connected over a tunnel and has no ssh access", m.Name)
	}
	cmd := m.Cmd(context.Background(), config.Interactive(), "sh -c "+config.ShellQuote(script))
	if m.Local {
		cmd = exec.Command("sh", "-c", script)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return m.SSHError(err, "")
	}
	return nil
}

func runCapture(m Machine, cmd *exec.Cmd, stdin io.Reader) ([]byte, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.Bytes(), m.SSHError(err, stderr.String())
	}
	return stdout.Bytes(), nil
}

// --- what a node tells the hub ---

// NodeRepo describes one git repository available on a node.
type NodeRepo struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Origin string `json:"origin,omitempty"`
}

// NodeInfo is the JSON response of `hagos node info`.
type NodeInfo struct {
	Protocol int        `json:"protocol"`
	Version  string     `json:"version"`
	OS       string     `json:"os"`
	Arch     string     `json:"arch"`
	Hostname string     `json:"hostname"`
	Agents   int        `json:"agents"`
	Working  int        `json:"working,omitempty"` // agents working right now
	Load     float64    `json:"load"`
	CPUs     int        `json:"cpus"`
	Repos    []NodeRepo `json:"repos"`
	Tools    []string   `json:"tools"`         // agent CLIs and tools found
	Secrets  []string   `json:"secrets"`       // names set in secrets.env
	Watch    bool       `json:"watch"`         // the watch service runs
	API      string     `json:"api,omitempty"` // where its watch serves the node API (ip:port)

	Via string `json:"-"` // how the hub asked: "api" or "ssh"
}

// HasRepo reports whether n has a repository named name.
func (n *NodeInfo) HasRepo(name string) bool {
	for _, r := range n.Repos {
		if r.Name == name {
			return true
		}
	}
	return false
}

// Has reports whether n has the given tool installed.
func (n *NodeInfo) Has(tool string) bool {
	return slices.Contains(n.Tools, tool)
}

// FetchInfo retrieves NodeInfo from m and checks protocol compatibility:
// over the node API (or tunnel) when m has one, else over ssh.
func FetchInfo(ctx context.Context, m Machine, version string) (*NodeInfo, error) {
	var info NodeInfo
	if err := m.apiJSON(ctx, "/v1/info", &info); err == nil {
		if m.Tunnel {
			info.Via = "tunnel"
		} else {
			info.Via = "api"
		}
	} else {
		if m.Tunnel || ctx.Err() != nil {
			return nil, err
		}
		out, err := m.Output(ctx, nil, "node", "info")
		if err != nil {
			return nil, err
		}
		info = NodeInfo{}
		if err := json.Unmarshal(out, &info); err != nil {
			return nil, fmt.Errorf("%s: unexpected answer from hagos node info (an old Hagos? run hagos machine sync %s)", m.Name, m.Name)
		}
		info.Via = "ssh"
	}
	if !m.Local && !m.Tunnel {
		SaveAPIAddr(m.Name, info.API)
	}
	if info.Protocol != ProtocolVersion {
		return nil, fmt.Errorf("%s runs Hagos %s (protocol %d), this one is %s (protocol %d): run hagos machine sync %s",
			m.Name, info.Version, info.Protocol, version, ProtocolVersion, m.Name)
	}
	return &info, nil
}

// MachineResult is one result from EachMachine.
type MachineResult[T any] struct {
	Machine Machine
	Val     T
	Err     error
}

// EachMachine runs f for every machine at once, with a time limit, and keeps
// the order.
func EachMachine[T any](ms []Machine, timeout time.Duration, f func(context.Context, Machine) (T, error)) []MachineResult[T] {
	out := make([]MachineResult[T], len(ms))
	var wg sync.WaitGroup
	for i, m := range ms {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			v, err := f(ctx, m)
			out[i] = MachineResult[T]{Machine: m, Val: v, Err: err}
		})
	}
	wg.Wait()
	return out
}

// EventTask is what a worktree was started with, as .hagos/task.json
// keeps it.
type EventTask struct {
	Kind   string            `json:"kind"`
	ID     string            `json:"id,omitempty"`
	Plugin string            `json:"plugin,omitempty"`
	Link   string            `json:"link,omitempty"` // the plugin's link, when the task is an issue it found there (Slack thread → Linear)
	Title  string            `json:"title,omitempty"`
	Text   string            `json:"text,omitempty"`   // the task on one line: the prompt, or the issue and its notes
	Labels map[string]string `json:"labels,omitempty"` // --label key=value, as given at the start
	Job    string            `json:"job,omitempty"`    // the id --detach answered with
}

// ListPR is a worktree's pull request in list -o json.
type ListPR struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	State  string `json:"state"` // open, merged, closed
	Title  string `json:"title,omitempty"`
}

// ListRow is one line of hagos list. -o json prints these; a hub reads
// them from its other machines.
type ListRow struct {
	Machine     string  `json:"machine,omitempty"`
	Name        string  `json:"name"`
	Status      string  `json:"status"`
	Review      string  `json:"review"`
	Cost        string  `json:"cost"`
	CostUSD     float64 `json:"cost_usd,omitempty"`
	Ports       string  `json:"ports"`
	Repo        string  `json:"repo"`
	Branch      string  `json:"branch"`
	Description string  `json:"description"`
	Agent       string  `json:"agent"`
	Kind        string  `json:"kind,omitempty"`
	Slot        string  `json:"slot"`
	Assigned    string  `json:"assigned"`
	Workspace   string  `json:"workspace"`
	Path        string  `json:"path"`
	Pane        string  `json:"pane,omitempty"`
	Focused     bool    `json:"focused,omitempty"`
	Offline     bool    `json:"offline,omitempty"` // a hub's last known row of a machine that did not answer

	// The same as the columns above, as fields a program can use. Review,
	// Cost and Description stay the text the table shows.
	ReviewState    string     `json:"review_state,omitempty"`    // none, needed, reviewing, outdated, clean, findings
	ReviewFindings int        `json:"review_findings,omitempty"` // how many, when the state is findings
	IsWorktree     bool       `json:"is_worktree"`               // a worktree, not a repo's main checkout
	GitHub         string     `json:"github,omitempty"`          // owner/name
	StartedAt      *time.Time `json:"started_at,omitempty"`      // when the agent got its task
	Title          string     `json:"title,omitempty"`           // Description, short
	Task           *EventTask `json:"task,omitempty"`            // what it was started with: the whole prompt, the labels
	PR             *ListPR    `json:"pr,omitempty"`              // the branch's newest PR, as the watch service last saw it
}

// Matches reports whether r matches a worktree, repo/worktree, agent, or branch name.
func (r ListRow) Matches(name string) bool {
	if name == "" {
		return false
	}
	repo, short, hasRepo := strings.Cut(name, "/")
	if hasRepo && r.Repo == repo && (r.Name == short || r.Branch == short) {
		return true
	}
	return r.Name == name || r.Agent == name || r.Branch == name
}

// FetchRows fetches `hagos list -o json --all` from m (over the node API
// when it has one) and caches the snapshot.
func FetchRows(ctx context.Context, m Machine) ([]ListRow, error) {
	var rows []ListRow
	if err := m.apiJSON(ctx, "/v1/list", &rows); err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		out, err := m.Output(ctx, nil, "list", "-o", "json", "--all")
		if err != nil {
			return nil, err
		}
		rows = nil
		if err := json.Unmarshal(out, &rows); err != nil {
			return nil, fmt.Errorf("%s: unexpected answer from hagos list (run hagos machine sync %s)", m.Name, m.Name)
		}
	}
	for i := range rows {
		rows[i].Machine = m.Name
	}
	SaveRows(m.Name, rows)
	return rows, nil
}

// RowsCachePath returns the cached list rows file path for machine. The
// file's time is when the machine last sent rows, also the same ones again.
func RowsCachePath(machine string) string {
	return filepath.Join(config.StateDir(), "fleet", config.Slugify(machine, 60)+".json")
}

// SaveRows writes cached list rows for machine. In one step: gc reads them
// at any time, and half a file would look like no rows.
func SaveRows(machine string, rows []ListRow) {
	data, err := json.Marshal(rows)
	if err != nil {
		return
	}
	path := RowsCachePath(machine)
	if os.MkdirAll(filepath.Dir(path), 0o755) == nil {
		_ = config.WriteFileAtomic(path, data, 0o644)
	}
}

// CachedRows reads the last cached list rows for machine: none when they
// cannot be read.
func CachedRows(machine string) []ListRow {
	rows, _ := ReadCachedRows(machine)
	return rows
}

// ReadCachedRows is CachedRows for who must know when the rows cannot be
// read. No file is no error: the hub has had no rows from machine yet.
func ReadCachedRows(machine string) ([]ListRow, error) {
	path := RowsCachePath(machine)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var rows []ListRow
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return rows, nil
}

// --- names: eng-123@vm-1 ---

// SplitAt splits "eng-123@vm-1" into the name and the machine.
func SplitAt(s string) (name, machine string) {
	i := strings.LastIndex(s, "@")
	if i <= 0 || i == len(s)-1 || strings.ContainsAny(s, " \t") || strings.Contains(s, "://") {
		return s, ""
	}
	return s[:i], s[i+1:]
}

// FindRemote finds which other machine has the worktree or agent called
// name: from what the watch service knows, else by asking every machine. A
// machine that does not answer is not searched.
func FindRemote(cfg config.Config, name string) (Machine, error) {
	var found []Machine
	var down []string
	for _, res := range RowsOf(RemoteMachines(cfg), 6*time.Second) {
		if res.Err != nil {
			down = append(down, res.Machine.Name)
			continue
		}
		for _, r := range res.Val {
			if r.Matches(name) {
				found = append(found, res.Machine)
				break
			}
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		msg := fmt.Sprintf("no agent or worktree matches %q (see hagos list)", name)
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

// Candidate pairs a Machine with its live NodeInfo for placement scoring.
type Candidate struct {
	Machine Machine
	Info    *NodeInfo
	Err     error
}

// Full reports whether c has hit its configured max_agents or max_working cap.
func (c Candidate) Full() bool {
	if c.Info == nil {
		return false
	}
	mc := c.Machine.Cfg
	return (mc.MaxAgents > 0 && c.Info.Agents >= mc.MaxAgents) || (mc.MaxWorking > 0 && c.Info.Working >= mc.MaxWorking)
}

// Busy reports whether c's load per CPU is over its max_load. The load is a
// 1-minute average, so it knows nothing of a start a moment ago.
func (c Candidate) Busy() bool {
	limit := c.Machine.Cfg.LoadLimit()
	if limit == 0 || c.Info == nil || c.Info.CPUs <= 0 {
		return false
	}
	if c.Machine.Pool != "" && c.Info.Agents == 0 {
		// A pool made it for the work. What it is busy with now is its own
		// setup, and a pool must not pay for one more machine for that.
		return false
	}
	return c.Info.Load/float64(c.Info.CPUs) > limit
}

// NoRoom says why c takes no new work now: it is full or busy. "" when it
// has room. The text has no numbers that change by the second, so it can be
// kept with the work that waits.
func (c Candidate) NoRoom() string {
	switch {
	case c.Full():
		return "full"
	case c.Busy():
		return fmt.Sprintf("busy: its load is %s (%g per CPU, %s)", OverMaxLoad, c.Machine.Cfg.LoadLimit(), config.Plural(c.Info.CPUs, "CPU"))
	}
	return ""
}

// BusyNote is what the queue notes on work that waits for c because of its
// load, else "". A full machine needs no note: hagos queue shows its numbers.
func (c Candidate) BusyNote() string {
	if c.Full() || !c.Busy() {
		return ""
	}
	return c.Machine.Name + " is " + c.NoRoom()
}

// OverMaxLoad is in every text that says a machine is busy.
const OverMaxLoad = "over max_load"

// CountWorking counts agents currently in the "working" state.
func CountWorking(agents []mux.Agent) int {
	n := 0
	for _, ag := range agents {
		if ag.AgentStatus == "working" {
			n++
		}
	}
	return n
}

// NoRoomError says no machine can take new work because the ones that may
// are full (max_agents, max_working) or busy (max_load). Such work goes in
// the queue.
type NoRoomError struct {
	Msg  string
	Busy string // the machines that are busy, and why (BusyNote); "" when none is
}

func (e *NoRoomError) Error() string { return e.Msg }

// DownError says no machine can take new work because the ones that may did
// not answer (asleep, offline). The queue tries such work again later.
type DownError struct{ Msg string }

func (e *DownError) Error() string { return e.Msg }

// Describe formats a candidate machine's load and agent counts for stderr.
func (c Candidate) Describe() string {
	if c.Info == nil {
		return c.Machine.Name
	}
	agents := strconv.Itoa(c.Info.Agents)
	if c.Machine.Cfg.MaxAgents > 0 {
		agents += "/" + strconv.Itoa(c.Machine.Cfg.MaxAgents)
	}
	agents += " agents"
	if c.Machine.Cfg.MaxWorking > 0 {
		agents += fmt.Sprintf(", %d/%d working", c.Info.Working, c.Machine.Cfg.MaxWorking)
	}
	return fmt.Sprintf("%s (%s, load %.1f)", c.Machine.Name, agents, c.Info.Load)
}

// BusyLess orders machines that may take work: awake before sleeping, then
// fewest agents, then lowest load per CPU.
func BusyLess(a, b Candidate) bool {
	if a.Machine.Cfg.Sleeps != b.Machine.Cfg.Sleeps {
		return !a.Machine.Cfg.Sleeps
	}
	if a.Info.Agents != b.Info.Agents {
		return a.Info.Agents < b.Info.Agents
	}
	return a.Info.Load/float64(max(a.Info.CPUs, 1)) < b.Info.Load/float64(max(b.Info.CPUs, 1))
}

// Accepts tells why m cannot take work in repo ("" when it can), going by
// config only.
func Accepts(m Machine, repo string, repoCfg config.Config) string {
	if repoCfg.Account != "" && m.Cfg.Account != repoCfg.Account {
		return fmt.Sprintf("%s needs account %q, %s has %q", repo, repoCfg.Account, m.Name, config.OrDash(m.Cfg.Account))
	}
	if len(m.Cfg.Repos) > 0 && repo != "" && !config.ContainsFold(m.Cfg.Repos, repo) {
		return fmt.Sprintf("%s does not take %s (repos in [machines.%s])", m.Name, repo, m.Name)
	}
	return ""
}

// LocalInfo gathers live NodeInfo for this host.
func LocalInfo(cfg config.Config, h mux.Mux, version string) *NodeInfo {
	info := &NodeInfo{Protocol: ProtocolVersion, Version: version, Hostname: LocalName(), Load: LoadAverage()}
	agents, _ := h.Agents()
	info.Agents = len(agents)
	info.Working = CountWorking(agents)
	info.CPUs = NumCPU()
	for _, kr := range config.WorkRepos(cfg) {
		info.Repos = append(info.Repos, NodeRepo{Name: kr.Name, Path: kr.Path})
	}
	return info
}

// PlaceOpts is what Place needs besides the config.
type PlaceOpts struct {
	Spec    string        // --on, or "" for default_machine
	Repo    string        // the repo the work is in
	RepoCfg config.Config // its config (account, default_machine)
	Now     bool          // --now: start even on a full machine
	Look    bool          // -n: ask no machine for room, nothing starts
	Claimed bool          // --claim: the caller (the queue) has the room already; ask for none
	Stay    bool          // the work can run on this machine only, but you did not name it: it waits for room here
	Version string        // this Hagos'
	// LocalInfo is this machine's room now.
	LocalInfo func() *NodeInfo
	// Here tells whether the work has a worktree on this machine already
	// (open), and whether an agent is in it (running). It is asked only when
	// this machine has no room, and with a default machine that is not this
	// one, only when no other has room either. Open work starts here also
	// when the machine is busy. When it runs, nothing new starts, so no limit
	// matters.
	Here func() (open, running bool)
	// TakeLocal asks this machine for room under its start lock (TakeRoom).
	// nil: LocalInfo decides alone.
	TakeLocal func(Limits) (ClaimAnswer, error)
}

// Placement is where new work goes: a machine, and the room it gave (a
// claim, for a machine with limits) that the start names with --claim.
type Placement struct {
	Machine Machine
	Claim   string
}

// Place picks the machine for new work. The common case, work on this
// machine, asks no other machine anything. Other machines are picked from
// what the watch service knows (else they are asked), and then asked for
// room when they have max_agents or max_working: one that says it is full is
// skipped for the next. A machine that is over its max_load is skipped
// before that, going by what is known of its load.
func Place(cfg config.Config, o PlaceOpts) (Placement, error) {
	localInfo := o.LocalInfo
	if localInfo == nil {
		localInfo = func() *NodeInfo { return &NodeInfo{} }
	}
	repo := o.Repo
	pinned := o.Spec != ""
	spec := config.FirstNonEmpty(o.Spec, o.RepoCfg.DefaultMachine, "local")
	if o.Stay {
		pinned, spec = false, "local"
	}
	anyFull, anyDown := false, false
	var skipped, busy []string
	saidFull := map[string]bool{} // asked for room, and full

	// claim asks c for room when it has limits; "" claim and no error when
	// it needs none.
	claim := func(m Machine) (string, error) {
		lim := LimitsOf(m)
		switch {
		case o.Look || o.Claimed:
			return "", nil
		case m.Pool != "" && (o.Now || !m.Cfg.Limited()):
			// No room to ask for, but a claim all the same: the pool
			// deletes a machine only when it has given none, so the
			// machine is not deleted under this start.
			lim = Limits{}
		case o.Now || !m.Cfg.Limited():
			return "", nil
		}
		var ans ClaimAnswer
		var err error
		if m.Local {
			if o.TakeLocal == nil {
				return "", nil // localInfo said it has room
			}
			ans, err = o.TakeLocal(lim)
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			ans, err = ClaimRoom(ctx, m, lim)
			cancel()
		}
		if err != nil {
			anyDown = true
			return "", err
		}
		if ans.Full != "" {
			anyFull, saidFull[m.Name] = true, true
			return "", fmt.Errorf("%s is %s", m.Name, ans.Full)
		}
		return ans.ID, nil
	}

	// openHere gives this machine, which has no room for new work, to work
	// that has a worktree here already (o.Here). It asks once.
	asked := false
	openHere := func() (Placement, bool) {
		lm := LocalMachine(cfg)
		if asked || o.Here == nil || Accepts(lm, repo, o.RepoCfg) != "" {
			return Placement{}, false
		}
		asked = true

		open, running := o.Here()
		if running {
			return Placement{Machine: lm}, true
		}
		if !open || (Candidate{Machine: lm, Info: localInfo()}).Full() {
			return Placement{}, false
		}

		id, err := claim(lm)
		if err != nil {
			skipped = append(skipped, err.Error())
			return Placement{}, false
		}
		return Placement{Machine: lm, Claim: id}, true
	}

	if !pinned && (spec == "local" || spec == LocalName()) {
		// The usual case asks no other machine anything.
		lm := LocalMachine(cfg)
		if Accepts(lm, repo, o.RepoCfg) == "" {
			if o.Now || (Candidate{Machine: lm, Info: localInfo()}).NoRoom() == "" {
				id, err := claim(lm)
				if err == nil {
					return Placement{Machine: lm, Claim: id}, nil
				}
				skipped = append(skipped, err.Error())
			} else if p, ok := openHere(); ok {
				return p, nil
			}
		}
	}
	ms, err := MachinesFor(cfg, spec)
	if err != nil {
		return Placement{}, err
	}
	// One machine named with --on: that one, or a clear no. A group of one
	// machine is still a group, and waits for room.
	if pinned && len(ms) == 1 && ms[0].Is(spec) {
		if why := Accepts(ms[0], repo, o.RepoCfg); why != "" {
			return Placement{}, errors.New(why)
		}
		p := Placement{Machine: ms[0]}
		if ms[0].Pool != "" && !o.Look && !o.Claimed {
			// Named, so it starts without asking for room; the claim
			// only keeps the pool from deleting the machine meanwhile.
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			ans, err := ClaimRoom(ctx, ms[0], Limits{})
			cancel()
			if err != nil {
				return Placement{}, err
			}
			p.Claim = ans.ID
		}
		return p, nil
	}
	var view map[string]MachineView
	viewRead := false
	var chosen Candidate
	pick := func(ms []Machine) (*Placement, []string) {
		var ok []Candidate
		var allowed []Machine
		var skipped []string
		for _, m := range ms {
			if why := Accepts(m, repo, o.RepoCfg); why != "" {
				skipped = append(skipped, why)
				continue
			}
			if saidFull[m.Name] {
				continue // asked a moment ago
			}
			allowed = append(allowed, m)
		}
		if !viewRead && slices.ContainsFunc(allowed, func(m Machine) bool { return !m.Local }) {
			view, viewRead = LoadView(), true
		}
		for _, res := range EachMachine(allowed, 8*time.Second, func(ctx context.Context, m Machine) (*NodeInfo, error) {
			if m.Local {
				return localInfo(), nil
			}
			// What the watch knows, else ask.
			if v, known := view[m.Name]; known {
				switch {
				case !v.Online:
					return nil, fmt.Errorf("%s: %s (the watch service cannot reach it)", m.Name, config.FirstNonEmpty(v.Err, "offline"))
				case v.Info != nil && !v.HerdrDown && (repo == "" || v.Info.HasRepo(repo)):
					return v.Info, nil
				}
				// Not known, or the repo is not there as far as the view
				// knows (its repos are up to 30 seconds old): ask.
			}
			return FetchInfo(ctx, m, o.Version)
		}) {
			c := Candidate{Machine: res.Machine, Info: res.Val, Err: res.Err}
			switch {
			case c.Err != nil:
				anyDown = true
				skipped = append(skipped, res.Err.Error())
			case repo != "" && !c.Info.HasRepo(repo) && c.Machine.Pool == "" && !o.Stay: // a pool's machine gets it; Stay has it here, maybe outside repos_dirs
				skipped = append(skipped, fmt.Sprintf("%s does not have %s", c.Machine.Name, repo))
			case !o.Now && c.NoRoom() != "": // --now: start anyway
				anyFull = true
				skipped = append(skipped, c.Describe()+" is "+c.NoRoom())
				if note := c.BusyNote(); note != "" {
					busy = append(busy, note)
				}
			default:
				ok = append(ok, c)
			}
		}
		sort.SliceStable(ok, func(i, j int) bool { return BusyLess(ok[i], ok[j]) })
		// The least busy first; a machine that says it is full gives the
		// turn to the next.
		for i := range ok {
			id, err := claim(ok[i].Machine)
			if err != nil {
				skipped = append(skipped, err.Error())
				continue
			}
			chosen = ok[i]
			return &Placement{Machine: ok[i].Machine, Claim: id}, skipped
		}
		return nil, skipped
	}

	best, more := pick(ms)
	skipped = append(skipped, more...)
	if best == nil && !pinned && !o.Stay && spec != "any" {
		// Overflow: the default has no room; any machine that does.
		best, more = pick(Machines(cfg))
		skipped = append(skipped, more...)
	}
	if best != nil {
		for _, s := range config.Uniq(skipped) {
			fmt.Fprintf(os.Stderr, "  skip: %s\n", s)
		}
		fmt.Fprintf(os.Stderr, "→ %s\n", chosen.Describe())
		return *best, nil
	}
	if anyFull && !pinned {
		// No other machine has room, so the default did not matter.
		if p, ok := openHere(); ok {
			fmt.Fprintf(os.Stderr, "→ %s, where it has a worktree\n", p.Machine.Name)
			return p, nil
		}
	}
	if _, isPool := cfg.Pools[spec]; isPool && pinned {
		// Its machines are full, down or not made yet: the queue makes
		// them.
		skipped = append(skipped, fmt.Sprintf("pool %s has no machine with room yet", spec))
		anyFull = true
	}
	msg := fmt.Sprintf("no machine can take this work:\n  %s", strings.Join(config.Uniq(skipped), "\n  "))
	switch {
	case anyFull:
		return Placement{}, &NoRoomError{Msg: msg, Busy: strings.Join(config.Uniq(busy), "; ")}
	case anyDown:
		return Placement{}, &DownError{Msg: msg}
	}
	return Placement{}, errors.New(msg)
}

// --- forwarding commands to a machine ---

// ForwardArgs is argv for another machine: without the hub's own options
// (--on, --session), and with name@machine as plain name.
func ForwardArgs(argv []string, name string) []string {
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
		if n, m := SplitAt(a); m != "" && n == name {
			a = n
		}
		out = append(out, a)
	}
	return out
}

// CopyFilesOf reads the copy files of the primary checkout, for another
// machine.
func CopyFilesOf(r *git.Repo, cfg config.Config) map[string]string {
	files := map[string]string{}
	for _, name := range cfg.Copy {
		if data, err := git.ReadIn(r.Primary, name); err == nil {
			files[name] = base64.StdEncoding.EncodeToString(data)
		}
	}
	return files
}

// CloneTarget is where a repo goes on another machine: the same place under
// home as here, so [repos.<name>] paths in the hub's config fit there too.
func CloneTarget(primary string) string {
	home, _ := os.UserHomeDir()
	if rel, err := filepath.Rel(home, primary); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return filepath.Join("dev", filepath.Base(primary))
}

// GoPlatform reads `uname -sm`.
func GoPlatform(uname string) (goos, goarch string) {
	f := strings.Fields(strings.ToLower(uname))
	if len(f) < 2 {
		return "linux", "amd64"
	}
	goos = f[0]
	switch f[1] {
	case "x86_64", "amd64":
		goarch = "amd64"
	case "aarch64", "arm64":
		goarch = "arm64"
	default:
		goarch = f[1]
	}
	return goos, goarch
}

// PickNumbers reads "1 3", "1,3" or "all" as zero-based indexes below n.
func PickNumbers(s string, n int) []int {
	if s == "all" {
		out := make([]int, n)
		for i := range out {
			out[i] = i
		}
		return out
	}
	var out []int
	seen := map[int]bool{}
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		var i int
		if _, err := fmt.Sscanf(f, "%d", &i); err == nil && i >= 1 && i <= n && !seen[i-1] {
			seen[i-1] = true
			out = append(out, i-1)
		}
	}
	sort.Ints(out)
	return out
}

// OlderBuild tells whether build a is older than b. Versions from make
// install start with the commit time (20261013.0954-abc1234); others
// ("dev") are never older.
func OlderBuild(a, b string) bool {
	ta, _, okA := strings.Cut(a, "-")
	tb, _, okB := strings.Cut(b, "-")
	if !okA || !okB || len(ta) != len("20060102.1504") || len(tb) != len(ta) {
		return false
	}
	return ta < tb
}

// NumCPU returns the number of logical CPUs usable by the current process.
func NumCPU() int { return runtime.NumCPU() }

// LoadAverage is the 1-minute load average, or 0 when it cannot be read.
// Tests set their own: the load of the machine they run on must not decide
// what they do.
var LoadAverage = readLoad

func readLoad() float64 {
	if runtime.GOOS == "linux" {
		data, err := os.ReadFile("/proc/loadavg")
		if err != nil {
			return 0
		}
		return firstNumber(string(data))
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sysctl", "-n", "vm.loadavg")
	cmd.Env = append(os.Environ(), "LC_ALL=C") // else a Norwegian Mac says 2,10
	out, err := cmd.Output()
	if err != nil {
		return 0
	}
	return firstNumber(strings.Trim(strings.TrimSpace(string(out)), "{}"))
}

// firstNumber reads the first number of "2.10 1.95 1.80", or 0.
func firstNumber(s string) float64 {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return 0
	}
	f, _ := strconv.ParseFloat(fields[0], 64)
	return f
}
