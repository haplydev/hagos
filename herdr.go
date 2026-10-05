package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Herdr is a thin wrapper around the herdr CLI. Every control command prints
// JSON: {"result": ...} on success, {"error": {...}} on stderr on failure.
type Herdr struct {
	Session string
}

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
}

// Opened is what worktree create/open, workspace create and tab create return.
type Opened struct {
	Workspace Workspace `json:"workspace"`
	Tab       Tab       `json:"tab"`
	RootPane  Pane      `json:"root_pane"`
	Worktree  Worktree  `json:"worktree"`
}

func (h Herdr) call(out any, args ...string) error {
	if h.Session != "" {
		args = append([]string{"--session", h.Session}, args...)
	}
	cmd := exec.Command("herdr", args...)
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

func focusFlag(focus bool) string {
	if focus {
		return "--focus"
	}
	return "--no-focus"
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
	for _, k := range sortedKeys(env) {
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

// AgentStart launches an agent in a shell pane. A blocked startup (for example
// a trust or login dialog) is not treated as failure: the agent is running and
// waits for the user in its tab.
func (h Herdr) AgentStart(name, kind, paneID string, agentArgs []string) (blocked bool, err error) {
	args := []string{"agent", "start", name, "--kind", kind, "--pane", paneID, "--timeout", "60000"}
	if len(agentArgs) > 0 {
		args = append(append(args, "--"), agentArgs...)
	}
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
