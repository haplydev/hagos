package mux

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/grok"
)

// Plain runs agents as plain processes without a terminal multiplexer
// (step 7 of docs/fleet-scale-plan.md). Picked with backend = "plain" in
// the config or HAGOS_BACKEND=plain, for containers or sandboxes where
// installing Herdr is not wanted.
//
// Each workspace and tab is tracked in <stateDir>/plain/state.json under a
// file lock, and each pane's stdout and stderr go to
// <stateDir>/plain/panes/<pane>.log so ReadScreen still works.
type Plain struct{}

const (
	plainWorkspaceEnv = "HAGOS_PLAIN_WORKSPACE"
	plainPaneEnv      = "HAGOS_PLAIN_PANE"
)

func (Plain) Name() string     { return "plain" }
func (Plain) Installed() error { return nil }
func (Plain) Here() string     { return os.Getenv(plainWorkspaceEnv) }
func (Plain) PaneHere() string { return os.Getenv(plainPaneEnv) }

type plainState struct {
	NextID     int              `json:"next_id"`
	Workspaces []plainWorkspace `json:"workspaces"`
	Tabs       []plainTab       `json:"tabs"`
}

type plainWorkspace struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Cwd      string `json:"cwd"`
	Repo     string `json:"repo,omitempty"`
	IsLinked bool   `json:"is_linked,omitempty"`
}

type plainTab struct {
	ID          string            `json:"id"`
	WorkspaceID string            `json:"workspace_id"`
	PaneID      string            `json:"pane_id"`
	Label       string            `json:"label"`
	Cwd         string            `json:"cwd"`
	Env         map[string]string `json:"env,omitempty"`
	PID         int               `json:"pid,omitempty"`
	PGID        int               `json:"pgid,omitempty"`
	PIDStart    string            `json:"pid_start,omitempty"`
	AgentName   string            `json:"agent_name,omitempty"`
	AgentKind   string            `json:"agent_kind,omitempty"`
	AgentFlags  []string          `json:"agent_flags,omitempty"`
	GrokSession string            `json:"grok_session,omitempty"`
	Done        bool              `json:"done,omitempty"`
}

func plainDir() string       { return filepath.Join(config.StateDir(), "plain") }
func plainStatePath() string { return filepath.Join(plainDir(), "state.json") }
func plainLockPath() string  { return filepath.Join(plainDir(), "state.lock") }
func plainLogPath(paneID string) string {
	return filepath.Join(plainDir(), "panes", filepath.Base(paneID)+".log")
}

func plainLock() (func(), error) {
	if err := os.MkdirAll(plainDir(), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(plainLockPath(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

func loadPlainState() plainState {
	var st plainState
	if data, err := os.ReadFile(plainStatePath()); err == nil {
		_ = json.Unmarshal(data, &st)
	}
	return st
}

func savePlainState(st plainState) error {
	if err := os.MkdirAll(plainDir(), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(plainStatePath(), append(data, '\n'), 0o600)
}

func (st *plainState) nextID(prefix string) string {
	st.NextID++
	return prefix + "-" + strconv.Itoa(st.NextID)
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// procStartTime returns an OS-provided start timestamp for pid so we can tell
// whether pid still refers to the same process (guarding against PID reuse
// after container restarts).
func procStartTime(pid int) string {
	if pid <= 0 {
		return ""
	}
	// On Linux, /proc/<pid>/stat field 22 is starttime in clock ticks (fast,
	// no subprocess).
	if data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat"); err == nil {
		if i := bytes.LastIndexByte(data, ')'); i >= 0 && i+2 < len(data) {
			fields := strings.Fields(string(data[i+2:]))
			if len(fields) > 19 {
				return "linux:" + fields[19]
			}
		}
	}
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "lstart=").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// pidMatches reports whether pid is alive and (when recorded) still has the
// same start time as when we launched it.
func pidMatches(pid int, started string) bool {
	if !pidAlive(pid) {
		return false
	}
	if started == "" {
		return true
	}
	cur := procStartTime(pid)
	return cur != "" && cur == started
}

func killPGID(pgid int) {
	if pgid <= 0 || pgid == syscall.Getpgrp() {
		return
	}
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
}

func (Plain) WorktreeOpen(repo, path, label string) (*Opened, error) {
	unlock, err := plainLock()
	if err != nil {
		return nil, err
	}
	defer unlock()

	st := loadPlainState()
	for _, w := range st.Workspaces {
		if config.SamePath(w.Cwd, path) {
			var t plainTab
			found := false
			for _, tb := range st.Tabs {
				if tb.WorkspaceID == w.ID {
					t, found = tb, true
					break
				}
			}
			if !found {
				t = plainTab{
					ID:          st.nextID("pt"),
					WorkspaceID: w.ID,
					PaneID:      st.nextID("pp"),
					Label:       "shell",
					Cwd:         path,
				}
				st.Tabs = append(st.Tabs, t)
				if err := savePlainState(st); err != nil {
					return nil, err
				}
			}
			return plainOpened(w, t), nil
		}
	}

	w := plainWorkspace{
		ID:       st.nextID("pw"),
		Label:    label,
		Cwd:      path,
		Repo:     repo,
		IsLinked: repo != "" && !config.SamePath(repo, path),
	}
	t := plainTab{
		ID:          st.nextID("pt"),
		WorkspaceID: w.ID,
		PaneID:      st.nextID("pp"),
		Label:       "shell",
		Cwd:         path,
	}
	st.Workspaces = append(st.Workspaces, w)
	st.Tabs = append(st.Tabs, t)
	if err := savePlainState(st); err != nil {
		return nil, err
	}
	return plainOpened(w, t), nil
}

func (Plain) WorkspaceCreate(cwd, label string) (*Opened, error) {
	unlock, err := plainLock()
	if err != nil {
		return nil, err
	}
	defer unlock()

	st := loadPlainState()
	w := plainWorkspace{
		ID:    st.nextID("pw"),
		Label: label,
		Cwd:   cwd,
	}
	t := plainTab{
		ID:          st.nextID("pt"),
		WorkspaceID: w.ID,
		PaneID:      st.nextID("pp"),
		Label:       "shell",
		Cwd:         cwd,
	}
	st.Workspaces = append(st.Workspaces, w)
	st.Tabs = append(st.Tabs, t)
	if err := savePlainState(st); err != nil {
		return nil, err
	}
	return plainOpened(w, t), nil
}

func plainOpened(w plainWorkspace, t plainTab) *Opened {
	o := &Opened{
		Workspace: plainToWorkspace(w, ""),
		Tab:       Tab{TabID: t.ID, WorkspaceID: t.WorkspaceID, Label: t.Label},
		RootPane:  Pane{PaneID: t.PaneID, TabID: t.ID, WorkspaceID: t.WorkspaceID, Cwd: t.Cwd},
	}
	if w.Repo != "" {
		o.Worktree = Worktree{Path: w.Cwd, IsLinked: w.IsLinked, OpenWorkspaceID: &w.ID}
	}
	return o
}

func plainToWorkspace(w plainWorkspace, status string) Workspace {
	ws := Workspace{
		WorkspaceID: w.ID,
		Label:       w.Label,
		AgentStatus: status,
	}
	if w.Repo != "" {
		ws.Worktree = &WorkspaceWorktree{
			CheckoutPath: w.Cwd,
			RepoRoot:     w.Repo,
			IsLinked:     w.IsLinked,
		}
	}
	return ws
}

func (Plain) WorkspaceClose(workspaceID string) error {
	unlock, err := plainLock()
	if err != nil {
		return err
	}
	defer unlock()

	st := loadPlainState()
	idx := slices.IndexFunc(st.Workspaces, func(w plainWorkspace) bool { return w.ID == workspaceID })
	if idx < 0 {
		return &HerdrError{Code: "not_found", Message: "workspace not found: " + workspaceID}
	}
	var keepTabs []plainTab
	for _, t := range st.Tabs {
		if t.WorkspaceID == workspaceID {
			if t.PGID > 0 && !t.Done && pidMatches(t.PID, t.PIDStart) {
				killPGID(t.PGID)
			}
			_ = os.Remove(plainLogPath(t.PaneID))
			continue
		}
		keepTabs = append(keepTabs, t)
	}
	st.Tabs = keepTabs
	st.Workspaces = slices.Delete(st.Workspaces, idx, idx+1)
	return savePlainState(st)
}

// Look returns all agents, workspaces and tabs in one locked read.
func (Plain) Look() (Look, error) {
	unlock, err := plainLock()
	if err != nil {
		return Look{}, err
	}
	defer unlock()

	st := loadPlainState()
	dirty := false
	var agents []Agent
	var tabs []Tab
	wsStatus := map[string]string{}

	for i := range st.Tabs {
		t := &st.Tabs[i]
		tabs = append(tabs, Tab{TabID: t.ID, WorkspaceID: t.WorkspaceID, Label: t.Label})
		if t.AgentName == "" {
			continue
		}
		status := "done"
		if !t.Done && pidMatches(t.PID, t.PIDStart) {
			status = "working"
		} else if !t.Done {
			t.Done = true
			dirty = true
		}
		agents = append(agents, Agent{
			Name:        t.AgentName,
			Kind:        t.AgentKind,
			AgentStatus: status,
			PaneID:      t.PaneID,
			TabID:       t.ID,
			WorkspaceID: t.WorkspaceID,
			Cwd:         t.Cwd,
		})
		if status == "working" || wsStatus[t.WorkspaceID] == "" {
			wsStatus[t.WorkspaceID] = status
		}
	}
	if dirty {
		_ = savePlainState(st)
	}
	var wss []Workspace
	for _, w := range st.Workspaces {
		wss = append(wss, plainToWorkspace(w, wsStatus[w.ID]))
	}
	return Look{Agents: agents, Workspaces: wss, Tabs: tabs}, nil
}

func (p Plain) Workspaces() ([]Workspace, error) {
	l, err := p.Look()
	return l.Workspaces, err
}

func (Plain) TabCreate(workspaceID, cwd, label string, env map[string]string) (*Opened, error) {
	unlock, err := plainLock()
	if err != nil {
		return nil, err
	}
	defer unlock()

	st := loadPlainState()
	idx := slices.IndexFunc(st.Workspaces, func(w plainWorkspace) bool { return w.ID == workspaceID })
	if idx < 0 {
		return nil, &HerdrError{Code: "not_found", Message: "workspace not found: " + workspaceID}
	}
	w := st.Workspaces[idx]
	if cwd == "" {
		cwd = w.Cwd
	}
	t := plainTab{
		ID:          st.nextID("pt"),
		WorkspaceID: workspaceID,
		PaneID:      st.nextID("pp"),
		Label:       label,
		Cwd:         cwd,
		Env:         maps.Clone(env),
	}
	st.Tabs = append(st.Tabs, t)
	if err := savePlainState(st); err != nil {
		return nil, err
	}
	return plainOpened(w, t), nil
}

func (Plain) Tabs(workspaceID string) ([]Tab, error) {
	unlock, err := plainLock()
	if err != nil {
		return nil, err
	}
	defer unlock()

	st := loadPlainState()
	var out []Tab
	for _, t := range st.Tabs {
		if t.WorkspaceID == workspaceID {
			out = append(out, Tab{TabID: t.ID, WorkspaceID: t.WorkspaceID, Label: t.Label})
		}
	}
	return out, nil
}

func (Plain) TabRename(tabID, label string) error {
	unlock, err := plainLock()
	if err != nil {
		return err
	}
	defer unlock()

	st := loadPlainState()
	idx := slices.IndexFunc(st.Tabs, func(t plainTab) bool { return t.ID == tabID })
	if idx < 0 {
		return &HerdrError{Code: "not_found", Message: "tab not found: " + tabID}
	}
	st.Tabs[idx].Label = label
	return savePlainState(st)
}

func (Plain) TabClose(tabID string) error {
	unlock, err := plainLock()
	if err != nil {
		return err
	}
	defer unlock()

	st := loadPlainState()
	idx := slices.IndexFunc(st.Tabs, func(t plainTab) bool { return t.ID == tabID })
	if idx < 0 {
		return &HerdrError{Code: "not_found", Message: "tab not found: " + tabID}
	}
	t := st.Tabs[idx]
	if t.PGID > 0 && !t.Done && pidMatches(t.PID, t.PIDStart) {
		killPGID(t.PGID)
	}
	_ = os.Remove(plainLogPath(t.PaneID))
	st.Tabs = slices.Delete(st.Tabs, idx, idx+1)
	return savePlainState(st)
}

func (Plain) Focus(workspaceID, tabID string) error {
	// No terminal UI to focus in plain mode.
	return nil
}

func (Plain) PaneCwd(pane string) (string, error) {
	unlock, err := plainLock()
	if err != nil {
		return "", err
	}
	defer unlock()

	st := loadPlainState()
	idx := slices.IndexFunc(st.Tabs, func(t plainTab) bool { return t.PaneID == pane })
	if idx < 0 {
		return "", &HerdrError{Code: "not_found", Message: "pane not found: " + pane}
	}
	return st.Tabs[idx].Cwd, nil
}

func plainStartProcess(t plainTab, name string, args ...string) (pid int, err error) {
	logPath := plainLogPath(t.PaneID)
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return 0, err
	}
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	defer logFile.Close()

	cmd := exec.Command(name, args...)
	cmd.Dir = t.Cwd
	env := os.Environ()
	for _, k := range config.SortedKeys(t.Env) {
		env = append(env, k+"="+t.Env[k])
	}
	env = append(env, plainWorkspaceEnv+"="+t.WorkspaceID, plainPaneEnv+"="+t.PaneID)
	cmd.Env = env
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	pid = cmd.Process.Pid
	// Reap the child if this process outlives it; if this process exits
	// first, init reaps it.
	go func() { _ = cmd.Wait() }()
	return pid, nil
}

func (Plain) PaneRun(paneID, command string) error {
	unlock, err := plainLock()
	if err != nil {
		return err
	}
	defer unlock()

	st := loadPlainState()
	idx := slices.IndexFunc(st.Tabs, func(t plainTab) bool { return t.PaneID == paneID })
	if idx < 0 {
		return &HerdrError{Code: "not_found", Message: "pane not found: " + paneID}
	}
	pid, err := plainStartProcess(st.Tabs[idx], "sh", "-c", command)
	if err != nil {
		return err
	}
	st.Tabs[idx].PID = pid
	st.Tabs[idx].PGID = pid
	st.Tabs[idx].PIDStart = procStartTime(pid)
	st.Tabs[idx].Done = false
	if err := savePlainState(st); err != nil {
		killPGID(pid)
		return err
	}
	return nil
}

var plainANSIRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

func (Plain) ReadScreen(pane string, history, ansi bool) ([]byte, error) {
	unlock, err := plainLock()
	if err != nil {
		return nil, err
	}
	st := loadPlainState()
	unlock()

	if !slices.ContainsFunc(st.Tabs, func(t plainTab) bool { return t.PaneID == pane }) {
		return nil, &HerdrError{Code: "not_found", Message: "pane not found: " + pane}
	}
	data, err := os.ReadFile(plainLogPath(pane))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	maxLines := 100
	if history {
		maxLines = 500
	}
	lines := bytes.Split(data, []byte("\n"))
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	out := bytes.Join(lines, []byte("\n"))
	if !ansi {
		out = plainANSIRe.ReplaceAll(out, nil)
	}
	return out, nil
}

func (Plain) SendKeys(pane string, keys ...string) error {
	unlock, err := plainLock()
	if err != nil {
		return err
	}
	st := loadPlainState()
	unlock()

	idx := slices.IndexFunc(st.Tabs, func(t plainTab) bool { return t.PaneID == pane })
	if idx < 0 {
		return &HerdrError{Code: "not_found", Message: "pane not found: " + pane}
	}
	t := st.Tabs[idx]
	if slices.Contains(keys, "ctrl+c") {
		if t.PGID > 0 && !t.Done && pidMatches(t.PID, t.PIDStart) && t.PGID != syscall.Getpgrp() {
			return syscall.Kill(-t.PGID, syscall.SIGINT)
		}
		return nil
	}
	return errors.New("plain backend has no interactive terminal for send-keys (only ctrl+c is supported)")
}

func (p Plain) Agents() ([]Agent, error) {
	l, err := p.Look()
	return l.Agents, err
}

// plainAgentArgs turns interactive agent arguments into non-interactive
// arguments for harnesses that need a flag to run without a terminal.
func plainAgentArgs(kind string, agentArgs []string) []string {
	args := slices.Clone(agentArgs)
	switch kind {
	case "claude", "pi":
		if !slices.Contains(args, "-p") && !slices.Contains(args, "--print") {
			args = append([]string{"-p"}, args...)
		}
	case "codex":
		if len(args) == 0 || args[0] != "exec" {
			args = append([]string{"exec"}, args...)
		}
	case "agy":
		// Hagos passes -i <prompt> for interactive agy; switch to -p for
		// non-interactive plain execution. Unlike claude and pi, agy's -p
		// takes the prompt as its value.
		replaced, hasPrint := false, false
		for i, a := range args {
			switch {
			case a == "-i" || a == "--prompt-interactive":
				args[i] = "-p"
				replaced = true
			case strings.HasPrefix(a, "-i="):
				args[i] = "-p=" + strings.TrimPrefix(a, "-i=")
				replaced = true
			case strings.HasPrefix(a, "--prompt-interactive="):
				args[i] = "-p=" + strings.TrimPrefix(a, "--prompt-interactive=")
				replaced = true
			case a == "-p" || a == "--print" || a == "--prompt" ||
				strings.HasPrefix(a, "-p=") || strings.HasPrefix(a, "--print=") || strings.HasPrefix(a, "--prompt="):
				hasPrint = true
			}
		}
		if !replaced && !hasPrint {
			if len(stripTrailingPrompt(args)) < len(args) {
				prompt := args[len(args)-1]
				args = append(args[:len(args)-1], "-p", prompt)
			} else {
				args = append(args, "-p")
			}
		}
	}
	return args
}

// valueFlag reports whether flag takes a separate following argument so
// plainKeepFlags does not mistake a flag value (e.g. "--model opus" with no
// prompt) for a trailing positional prompt.
func valueFlag(flag string) bool {
	switch flag {
	case "--model", "-m", "--effort", "--thinking", "--permission-mode", "--mode",
		"--agent", "--project", "--settings", "--add-dir", "--output-format",
		"--input-format", "--config", "-c", "--profile", "-C":
		return true
	}
	return false
}

func stripTrailingPrompt(args []string) []string {
	if len(args) == 0 || strings.HasPrefix(args[len(args)-1], "-") {
		return args
	}
	if len(args) >= 2 && valueFlag(args[len(args)-2]) {
		return args
	}
	return args[:len(args)-1]
}

// plainKeepFlags extracts reusable CLI flags (such as --model, --effort,
// --permission-mode, --dangerously-skip-permissions) from the initial
// agentArgs, stripping the initial prompt so follow-up AgentPrompt calls keep
// the same configuration.
func plainKeepFlags(kind string, agentArgs []string) []string {
	args := slices.Clone(agentArgs)
	switch kind {
	case "claude", "pi":
		args = stripTrailingPrompt(args)
		return slices.DeleteFunc(args, func(a string) bool { return a == "-p" || a == "--print" || a == "-c" || a == "--continue" })
	case "codex":
		if len(args) > 0 && args[0] == "exec" {
			args = args[1:]
		}
		return stripTrailingPrompt(args)
	case "agy":
		// Strip prompt flags (-i, --prompt-interactive, -p, --print, --prompt)
		// and their values anywhere in args, plus -c/--continue.
		out := make([]string, 0, len(args))
		hadPromptFlag := false
		for i := 0; i < len(args); i++ {
			a := args[i]
			switch {
			case a == "-i" || a == "--prompt-interactive" || a == "-p" || a == "--print" || a == "--prompt":
				hadPromptFlag = true
				i++ // skip the prompt value too
			case strings.HasPrefix(a, "-i=") || strings.HasPrefix(a, "--prompt-interactive=") ||
				strings.HasPrefix(a, "-p=") || strings.HasPrefix(a, "--print=") || strings.HasPrefix(a, "--prompt="):
				hadPromptFlag = true
			case a == "-c" || a == "--continue":
			default:
				out = append(out, a)
			}
		}
		if hadPromptFlag {
			return out
		}
		return stripTrailingPrompt(out)
	default:
		return nil
	}
}

// plainPromptArgs builds the arguments for a follow-up prompt on a finished
// plain-process agent, preserving the start flags.
func plainPromptArgs(kind string, flags []string, text string) []string {
	switch kind {
	case "claude", "pi":
		out := append([]string{"-p", "-c"}, flags...)
		return append(out, text)
	case "agy":
		// Unlike claude and pi, agy's -p takes the prompt as its value,
		// so -p -c fails because -p consumes -c as the prompt.
		out := append([]string{"-c"}, flags...)
		return append(out, "-p", text)
	case "codex":
		out := append([]string{"exec", "resume", "--last"}, flags...)
		return append(out, text)
	default:
		return []string{text}
	}
}

// grokTurn pins the session to the pane. With --continue, a review in the
// same worktree could get the author's next prompt.
func (t *plainTab) grokTurn(text string) []string {
	flag := "--resume"
	if t.GrokSession == "" || !grok.Exists(t.Cwd, t.GrokSession, t.Env) {
		t.GrokSession = uuid.NewString()
		flag = "--session-id"
	}
	args := append([]string{flag, t.GrokSession}, t.AgentFlags...)
	return append(args, "--single="+text)
}

func (st plainState) startAgent(idx int, args []string) error {
	t := &st.Tabs[idx]
	pid, err := plainStartProcess(*t, t.AgentKind, args...)
	if err != nil {
		return err
	}
	t.PID, t.PGID = pid, pid
	t.PIDStart = procStartTime(pid)
	t.Done = false
	if err := savePlainState(st); err != nil {
		killPGID(pid)
		return err
	}
	return nil
}

func (Plain) AgentStart(name, kind, paneID string, agentArgs []string) (blocked bool, err error) {
	if _, err := exec.LookPath(kind); err != nil {
		return false, fmt.Errorf("%s is not installed: %w", kind, err)
	}
	unlock, err := plainLock()
	if err != nil {
		return false, err
	}
	defer unlock()

	st := loadPlainState()
	idx := slices.IndexFunc(st.Tabs, func(t plainTab) bool { return t.PaneID == paneID })
	if idx < 0 {
		return false, &HerdrError{Code: "not_found", Message: "pane not found: " + paneID}
	}

	t := &st.Tabs[idx]
	t.AgentName, t.AgentKind = name, kind
	t.GrokSession = ""
	if kind != "grok" {
		t.AgentFlags = plainKeepFlags(kind, agentArgs)
		return false, st.startAgent(idx, plainAgentArgs(kind, agentArgs))
	}

	// Hagos puts -- before the positional prompt for Grok. A start
	// with just -b has no prompt yet, so wait for the first message.
	n := len(agentArgs)
	if n < 2 || agentArgs[n-2] != "--" {
		t.AgentFlags = agentArgs
		t.Done = true
		return false, savePlainState(st)
	}
	t.AgentFlags = agentArgs[:n-2]
	return false, st.startAgent(idx, t.grokTurn(agentArgs[n-1]))
}

func (p Plain) AgentWait(target string, timeout time.Duration, until ...string) (Agent, error) {
	if len(until) == 0 {
		until = []string{"idle", "done", "blocked"}
	}
	for deadline := time.Now().Add(timeout); ; time.Sleep(200 * time.Millisecond) {
		agents, err := p.Agents()
		if err != nil {
			return Agent{}, err
		}
		found := false
		for _, ag := range agents {
			if ag.PaneID == target || ag.Name == target {
				found = true
				if slices.Contains(until, ag.AgentStatus) {
					return ag, nil
				}
				break
			}
		}
		if !found {
			return Agent{}, &HerdrError{Code: "not_found", Message: "agent not found: " + target}
		}
		if time.Now().After(deadline) {
			return Agent{}, &HerdrError{Code: "timeout", Message: "the agent did not reach " + strings.Join(until, " or ")}
		}
	}
}

func (Plain) AgentPrompt(target, text string) error {
	unlock, err := plainLock()
	if err != nil {
		return err
	}
	defer unlock()

	st := loadPlainState()
	idx := slices.IndexFunc(st.Tabs, func(t plainTab) bool {
		return t.AgentName != "" && (t.PaneID == target || t.AgentName == target)
	})
	if idx < 0 {
		return &HerdrError{Code: "not_found", Message: "agent not found: " + target}
	}
	t := &st.Tabs[idx]
	if !t.Done && pidMatches(t.PID, t.PIDStart) {
		return fmt.Errorf("agent %s is still working", t.AgentName)
	}
	if _, err := exec.LookPath(t.AgentKind); err != nil {
		return fmt.Errorf("%s is not installed: %w", t.AgentKind, err)
	}

	if t.AgentKind == "grok" {
		return st.startAgent(idx, t.grokTurn(text))
	}
	return st.startAgent(idx, plainPromptArgs(t.AgentKind, t.AgentFlags, text))
}
