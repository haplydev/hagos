package mux

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// Herdr is a thin wrapper around the herdr CLI. Every control command prints
// JSON: {"result": ...} on success, {"error": {...}} on stderr on failure.
type Herdr struct {
	Session string
}

// HerdrError is a structured error returned by the herdr CLI.
type HerdrError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *HerdrError) Error() string { return fmt.Sprintf("herdr: %s: %s", e.Code, e.Message) }

type Pane struct {
	PaneID      string `json:"pane_id"`
	TabID       string `json:"tab_id"`
	WorkspaceID string `json:"workspace_id"`
	Cwd         string `json:"cwd"`
	AgentStatus string `json:"agent_status"`
}

type Tab struct {
	TabID       string `json:"tab_id"`
	WorkspaceID string `json:"workspace_id"`
	Label       string `json:"label"`
}

type WorkspaceWorktree struct {
	CheckoutPath string `json:"checkout_path"`
	RepoRoot     string `json:"repo_root"`
	IsLinked     bool   `json:"is_linked_worktree"`
}

type Workspace struct {
	WorkspaceID string             `json:"workspace_id"`
	Label       string             `json:"label"`
	Focused     bool               `json:"focused"`
	AgentStatus string             `json:"agent_status"`
	Worktree    *WorkspaceWorktree `json:"worktree"`
}

type Worktree struct {
	Branch          *string `json:"branch"`
	Path            string  `json:"path"`
	IsLinked        bool    `json:"is_linked_worktree"`
	OpenWorkspaceID *string `json:"open_workspace_id"`
}

type Agent struct {
	Name        string `json:"name"`
	Kind        string `json:"agent"`
	AgentStatus string `json:"agent_status"`
	Focused     bool   `json:"focused"`
	Title       string `json:"terminal_title_stripped"`
	PaneID      string `json:"pane_id"`
	TabID       string `json:"tab_id"`
	WorkspaceID string `json:"workspace_id"`
	Cwd         string `json:"cwd"`
	// TerminalID and CompletionSeq name the agent's last finished reply
	// (see Reply). Herdr sets completion_seq when the agent finishes a
	// turn, and keeps it while the agent is done and then idle. Other
	// backends leave both empty.
	TerminalID    string `json:"terminal_id"`
	CompletionSeq int64  `json:"completion_seq"`
}

// Reply names the agent's last finished reply: its terminal and Herdr's
// count of the finished turn. A newer reply has another name. "" when the
// backend does not tell (Rex, Plain, an older Herdr) or while the agent
// works.
func (a Agent) Reply() string {
	if a.TerminalID == "" || a.CompletionSeq <= 0 {
		return ""
	}
	return a.TerminalID + ":" + strconv.FormatInt(a.CompletionSeq, 10)
}

// Opened is what worktree create/open, workspace create and tab create return.
type Opened struct {
	Workspace Workspace `json:"workspace"`
	Tab       Tab       `json:"tab"`
	RootPane  Pane      `json:"root_pane"`
	Worktree  Worktree  `json:"worktree"`
}

func (Herdr) Name() string { return "herdr" }

func (Herdr) Installed() error {
	if _, err := exec.LookPath("herdr"); err != nil {
		return errors.New("herdr is not installed (https://herdr.dev)")
	}
	return nil
}

// TellsSeen is true: herdr turns done into idle when you look.
func (Herdr) TellsSeen() bool { return true }

// AttachHint is how to see herdr from outside it.
func (Herdr) AttachHint() string {
	if os.Getenv("HERDR_ENV") == "1" {
		return ""
	}
	return "Run `herdr` to see it."
}

// Here is the herdr workspace Hagos runs in, or "" outside herdr or when
// --session points at another session.
func (h Herdr) Here() string {
	if os.Getenv("HERDR_ENV") == "1" && h.Session == "" {
		return os.Getenv("HERDR_WORKSPACE_ID")
	}
	return ""
}

// PaneHere is the herdr pane Hagos runs in. Pane IDs are only unique in
// one session, so with --session it is "", like Here.
func (h Herdr) PaneHere() string {
	if os.Getenv("HERDR_ENV") == "1" && h.Session == "" {
		return os.Getenv("HERDR_PANE_ID")
	}
	return ""
}

// command is herdr with args, for the session of h.
func (h Herdr) command(args ...string) *exec.Cmd {
	if h.Session == "" {
		return exec.Command("herdr", args...)
	}
	cmd := exec.Command("herdr", append([]string{"--session", h.Session}, args...)...)
	// Inside a herdr pane, HERDR_SOCKET_PATH points at that pane's server and
	// wins over --session.
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "HERDR_SOCKET_PATH=") })
	return cmd
}

func (h Herdr) call(out any, args ...string) error {
	cmd := h.command(args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()

	var resp struct {
		Result json.RawMessage `json:"result"`
		Error  *HerdrError     `json:"error"`
	}
	raw := stdout.Bytes()
	if runErr != nil && len(bytes.TrimSpace(stderr.Bytes())) > 0 {
		raw = stderr.Bytes()
	}
	// Some commands (pane run) print nothing when they succeed.
	if runErr == nil && len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		msg := strings.TrimSpace(stderr.String() + stdout.String())
		if runErr != nil {
			return fmt.Errorf("herdr %s: %v: %s", strings.Join(args, " "), runErr, msg)
		}
		return fmt.Errorf("herdr %s: unexpected output: %s", strings.Join(args, " "), msg)
	}
	if resp.Error != nil {
		return resp.Error
	}
	if out != nil && len(resp.Result) > 0 {
		return json.Unmarshal(resp.Result, out)
	}
	return nil
}

func (h Herdr) WorktreeOpen(repo, path, label string) (*Opened, error) {
	var o Opened
	return &o, h.call(&o, "worktree", "open", "--cwd", repo, "--path", path, "--label", label, "--no-focus")
}

func (h Herdr) WorkspaceClose(workspaceID string) error {
	return h.call(nil, "workspace", "close", workspaceID)
}

func (h Herdr) WorkspaceCreate(cwd, label string) (*Opened, error) {
	var o Opened
	return &o, h.call(&o, "workspace", "create", "--cwd", cwd, "--label", label, "--no-focus")
}

func (h Herdr) Workspaces() ([]Workspace, error) {
	var r struct {
		Workspaces []Workspace `json:"workspaces"`
	}
	return r.Workspaces, h.call(&r, "workspace", "list")
}

func (h Herdr) TabCreate(workspaceID, cwd, label string, env map[string]string) (*Opened, error) {
	args := []string{"tab", "create", "--workspace", workspaceID, "--cwd", cwd, "--label", label, "--no-focus"}
	for _, k := range config.SortedKeys(env) {
		args = append(args, "--env", k+"="+env[k])
	}
	var o Opened
	return &o, h.call(&o, args...)
}

func (h Herdr) Tabs(workspaceID string) ([]Tab, error) {
	var r struct {
		Tabs []Tab `json:"tabs"`
	}
	return r.Tabs, h.call(&r, "tab", "list", "--workspace", workspaceID)
}

func (h Herdr) TabRename(tabID, label string) error {
	return h.call(nil, "tab", "rename", tabID, label)
}

func (h Herdr) TabClose(tabID string) error {
	return h.call(nil, "tab", "close", tabID)
}

func (h Herdr) Focus(workspaceID, tabID string) error {
	if err := h.call(nil, "workspace", "focus", workspaceID); err != nil {
		return err
	}
	if tabID != "" {
		return h.call(nil, "tab", "focus", tabID)
	}
	return nil
}

func (h Herdr) PaneRun(paneID, command string) error {
	return h.call(nil, "pane", "run", paneID, command)
}

func (h Herdr) Agents() ([]Agent, error) {
	var r struct {
		Agents []Agent `json:"agents"`
	}
	return r.Agents, h.call(&r, "agent", "list")
}

// Look reads the agents, workspaces and tabs in one herdr call (herdr api
// snapshot), where the watch service would otherwise start one herdr for
// each, and one more for the tabs of every worktree, every 2 seconds.
func (h Herdr) Look() (Look, error) {
	var r struct {
		Snapshot struct {
			Agents     []Agent     `json:"agents"`
			Workspaces []Workspace `json:"workspaces"`
			Tabs       []Tab       `json:"tabs"`
		} `json:"snapshot"`
	}
	if err := h.call(&r, "api", "snapshot"); err != nil {
		return Look{}, err
	}
	s := r.Snapshot
	// A list that is missing is a snapshot of another shape, not nothing
	// open: an empty one is [].
	if s.Agents == nil || s.Workspaces == nil || s.Tabs == nil {
		return Look{}, errors.New("herdr api snapshot: no agents, workspaces or tabs in its answer")
	}
	return Look{Agents: s.Agents, Workspaces: s.Workspaces, Tabs: s.Tabs}, nil
}

// AgentStart launches an agent in a shell pane. A blocked startup (for example
// a trust or login dialog) is not treated as failure: the agent is running and
// waits for the user in its tab.
func (h Herdr) AgentStart(name, kind, paneID string, agentArgs []string) (blocked bool, err error) {
	args := []string{"agent", "start", name, "--kind", kind, "--pane", paneID, "--timeout", "60000"}
	if len(agentArgs) > 0 {
		args = append(append(args, "--"), agentArgs...)
	}
	h.waitShellPrompt(paneID)
	// A fresh tab needs a moment before its shell reaches the prompt.
	deadline := time.Now().Add(20 * time.Second)
	for {
		err = h.call(nil, args...)
		he, ok := err.(*HerdrError)
		if ok && he.Code == "agent_pane_busy" && time.Now().Before(deadline) {
			time.Sleep(300 * time.Millisecond)
			continue
		}
		if ok && he.Code == "agent_not_ready" {
			return true, nil
		}
		if ok && he.Code == "timeout" {
			// herdr gave up waiting, but the agent was typed into the pane and
			// is often still starting (a busy machine, a slow shell setup).
			return h.awaitAgent(paneID, 60*time.Second), nil
		}
		return false, err
	}
}

// readyProbe is typed into a new shell before the agent. It prints
// "hagos-ready", which its typed form (hagos""-ready, echoed by the
// terminal as you type) does not contain: seeing it means the shell has run
// it. The leading space keeps it out of the shell history.
const readyProbe = ` clear; echo hagos""-ready`

// waitShellPrompt waits until the shell in pane has finished starting and
// reads its own input.
func (h Herdr) waitShellPrompt(pane string) bool {
	for try := range 4 {
		if try > 0 {
			_ = h.call(nil, "pane", "send-keys", pane, "ctrl+c") // drop what is left of the last one
		}
		if h.PaneRun(pane, readyProbe) != nil {
			return false
		}
		if h.call(nil, "pane", "wait-output", pane, "--regex", `(?m)^hagos-ready\s*$`, "--timeout", "5000") == nil {
			return true
		}
	}
	return false
}

// awaitAgent waits for herdr to see an agent in the pane. It returns
// blocked = true when none shows up: then the tab needs a look.
func (h Herdr) awaitAgent(paneID string, wait time.Duration) (blocked bool) {
	for deadline := time.Now().Add(wait); time.Now().Before(deadline); time.Sleep(2 * time.Second) {
		agents, _ := h.Agents()
		for _, ag := range agents {
			if ag.PaneID == paneID {
				return ag.AgentStatus == "blocked"
			}
		}
	}
	return true
}

// AgentWait blocks until the agent reaches one of the states (herdr's
// default settled states when none are given).
func (h Herdr) AgentWait(target string, timeout time.Duration, until ...string) (Agent, error) {
	args := []string{"agent", "wait", target, "--timeout", strconv.FormatInt(timeout.Milliseconds(), 10)}
	for _, u := range until {
		args = append(args, "--until", u)
	}
	var r struct {
		Agent Agent `json:"agent"`
	}
	return r.Agent, h.call(&r, args...)
}

func (h Herdr) AgentPrompt(target, text string) error {
	return h.call(nil, "agent", "prompt", target, text)
}

// ReadScreen reads an agent's pane. herdr only reads history while the agent
// is idle.
func (h Herdr) ReadScreen(pane string, history, ansi bool) ([]byte, error) {
	switch {
	case !ansi:
		return h.command("pane", "read", pane, "--source", "visible").Output()
	case history:
		return h.command("agent", "read", pane, "--source", "recent", "--lines", "200", "--format", "ansi").Output()
	}
	return h.command("agent", "read", pane, "--source", "visible", "--format", "ansi").Output()
}

func (h Herdr) SendKeys(pane string, keys ...string) error {
	out, err := exec.Command("herdr", append([]string{"agent", "send-keys", pane}, keys...)...).CombinedOutput()
	if err != nil {
		return errors.New(strings.TrimSpace(string(out)))
	}
	return nil
}

// PaneCwd is the folder a pane's shell runs in.
func (h Herdr) PaneCwd(pane string) (string, error) {
	var r struct {
		Pane Pane `json:"pane"`
	}
	if err := h.call(&r, "pane", "get", pane); err != nil {
		return "", err
	}
	return r.Pane.Cwd, nil
}

// ServerRunning asks herdr status whether its server runs.
func (h Herdr) ServerRunning() bool {
	args := []string{"status"}
	if h.Session != "" {
		args = append([]string{"--session", h.Session}, args...)
	}
	out, _ := exec.Command("herdr", args...).CombinedOutput()
	return HerdrStatusField(string(out), "server", "status") == "running"
}

// HerdrStatusField reads "key: value" in a section of `herdr status`.
func HerdrStatusField(status, section, key string) string {
	i := strings.Index(status, section+":")
	if i < 0 {
		return ""
	}
	for _, line := range strings.Split(status[i:], "\n")[1:] {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasSuffix(line, ":") {
			break
		}
		if k, v, ok := strings.Cut(line, ":"); ok && k == key {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
