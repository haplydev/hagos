package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Rex runs agents in Rex (superlogical.com/rex) instead of Herdr. It is a
// proof of concept for one Mac with Claude Code and Codex.
//
// How Herdr's words map to Rex:
//
//	workspace  session
//	tab        window
//	pane       block (a terminal)
//	agent      a block whose foreground program is an agent; its status is
//	           what the agent itself reports (OSC 7501 program status)
//
// Rex does not know what a worktree is, so the folder of each session we
// make is kept in rex-sessions.json in the state folder.
type Rex struct{}

func (Rex) Name() string { return "rex" }

// Here is the Rex session agentctl runs in.
func (Rex) Here() string { return os.Getenv("REX_SESSION") }

// rexBin finds the rex CLI. It is on PATH only inside Rex terminals.
func rexBin() string {
	if p, err := exec.LookPath("rex"); err == nil {
		return p
	}
	home, _ := os.UserHomeDir()
	p := filepath.Join(home, "Library/Application Support/com.superlogical.rex/RexServer/Versions/Current/Rex Server.app/Contents/MacOS/rex")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return "rex"
}

// run runs rex and returns what it printed. Inside a Rex terminal REX_SESSION
// makes rex look for IDs in that session only, so it is taken out.
func (Rex) run(stdin string, args ...string) ([]byte, error) {
	cmd := exec.Command(rexBin(), args...)
	cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool {
		return strings.HasPrefix(kv, "REX_SESSION=") || strings.HasPrefix(kv, "REX_BLOCK=")
	})
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("rex %s: %s", args[0], strings.TrimPrefix(msg, "Error: "))
	}
	return stdout.Bytes(), nil
}

func (x Rex) runJSON(out any, args ...string) error {
	raw, err := x.run("", args...)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// rexSnapshotLua reads every session, window and terminal in one call:
// status records, foreground program, folder and title of each terminal.
const rexSnapshotLua = `
local T = "com.superlogical.terminal"
local function bm(sid, bid, m)
  return rex.call("block.method", { session_id = sid, block_id = bid, method = m })
end
local out = {}
for _, s in ipairs(rex.call("session.list").sessions or {}) do
  local sid = s.session_id
  local a = rex.call("session.attach", { session_id = sid })
  local v = a and a.view or {}
  local ses = { id = sid, label = s.label, active = v.active_window_id, windows = {} }
  for _, w in ipairs(v.windows or {}) do
    local win = { id = w.window_id, label = w.label, focused = w.focused_block_id, blocks = {} }
    for _, l in ipairs(w.layers or {}) do
      for _, b in ipairs(l.blocks or {}) do
        local blk = { id = b.block_id, label = b.label }
        if b.creator_name == T then
          local st = bm(sid, b.block_id, "program_status")
          local recs = st and st.records or {}
          if recs[1] then blk.state, blk.app = recs[1].state, recs[1].app end
          local p = bm(sid, b.block_id, "process")
          blk.fg = p and p.foreground and p.foreground.name or ""
          local d = bm(sid, b.block_id, "pwd")
          blk.pwd = d and d.pwd or ""
          local t = bm(sid, b.block_id, "title")
          blk.title = t and t.title or ""
        end
        win.blocks[#win.blocks + 1] = blk
      end
    end
    ses.windows[#ses.windows + 1] = win
  end
  rex.call("session.detach", { session_id = sid })
  out[#out + 1] = ses
end
return { sessions = out }
`

type rexBlock struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	State string `json:"state"`
	App   string `json:"app"`
	Fg    string `json:"fg"`
	Pwd   string `json:"pwd"`
	Title string `json:"title"`
}

type rexWindow struct {
	ID     string          `json:"id"`
	Label  string          `json:"label"`
	Blocks json.RawMessage `json:"blocks"` // {} when empty: Lua has one empty table
}

type rexSession struct {
	ID      string          `json:"id"`
	Label   string          `json:"label"`
	Windows json.RawMessage `json:"windows"`
}

// rexList decodes a Lua list, which is {} and not [] when it is empty.
func rexList[T any](raw json.RawMessage) []T {
	var v []T
	_ = json.Unmarshal(raw, &v)
	return v
}

func (x Rex) snapshot() ([]rexSession, error) {
	raw, err := x.run(rexSnapshotLua, "do", "-")
	if err != nil {
		return nil, err
	}
	var r struct {
		Sessions json.RawMessage `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("rex: unexpected snapshot: %w", err)
	}
	return rexList[rexSession](r.Sessions), nil
}

// rexFolder is where a session we made lives.
type rexFolder struct {
	Path string `json:"path"`
	Repo string `json:"repo"`
}

func rexFoldersFile() string { return filepath.Join(stateDir(), "rex-sessions.json") }

func rexFolders() map[string]rexFolder {
	m := map[string]rexFolder{}
	if raw, err := os.ReadFile(rexFoldersFile()); err == nil {
		_ = json.Unmarshal(raw, &m)
	}
	return m
}

func saveRexFolders(m map[string]rexFolder) {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil || os.MkdirAll(stateDir(), 0o755) != nil {
		return
	}
	tmp := rexFoldersFile() + ".tmp"
	if os.WriteFile(tmp, raw, 0o644) == nil {
		_ = os.Rename(tmp, rexFoldersFile())
	}
}

func (f rexFolder) worktree() *WorkspaceWorktree {
	return &WorkspaceWorktree{CheckoutPath: f.Path, RepoRoot: f.Repo, IsLinked: !samePath(f.Path, f.Repo)}
}

func (x Rex) Workspaces() ([]Workspace, error) {
	sessions, err := x.snapshot()
	if err != nil {
		return nil, err
	}
	folders := rexFolders()
	var wss []Workspace
	for _, s := range sessions {
		w := Workspace{WorkspaceID: s.ID, Label: strings.TrimPrefix(s.Label, rexChild)}
		if f, ok := folders[s.ID]; ok {
			w.Worktree = f.worktree()
		}
		wss = append(wss, w)
	}
	return wss, nil
}

// rexChild starts the label of a worktree session. Rex has a flat list of
// sessions, so a worktree is put right under the session of its project and
// marked with this, to look like the tree in Herdr.
const rexChild = "└ "

// open gives the session that shows path, or makes one. A worktree also gets
// a session for its project, when there is none.
func (x Rex) open(repo, path, label string) (*Opened, error) {
	sessions, err := x.snapshot()
	if err != nil {
		return nil, err
	}
	folders := rexFolders()
	live := map[string]bool{}
	for _, s := range sessions {
		live[s.ID] = true
	}
	for _, s := range sessions {
		if f, ok := folders[s.ID]; ok && samePath(f.Path, path) {
			o := &Opened{Workspace: Workspace{WorkspaceID: s.ID, Label: strings.TrimPrefix(s.Label, rexChild), Worktree: f.worktree()}}
			if ws := rexList[rexWindow](s.Windows); len(ws) > 0 {
				o.Tab = Tab{TabID: ws[0].ID, WorkspaceID: s.ID, Label: ws[0].Label}
				if bs := rexList[rexBlock](ws[0].Blocks); len(bs) > 0 {
					o.RootPane = Pane{PaneID: bs[0].ID, TabID: ws[0].ID, WorkspaceID: s.ID}
				}
			}
			return o, nil
		}
	}
	var r struct {
		SessionID string `json:"session_id"`
		Windows   []struct {
			WindowID string   `json:"window_id"`
			BlockIDs []string `json:"block_ids"`
		} `json:"initial_windows"`
	}
	// The session to sit under: the last one of the same project. The project
	// session comes first, and is made (and put above the others) when it is
	// missing.
	linked, under := !samePath(path, repo), ""
	if linked {
		project, first := "", ""
		for _, s := range sessions {
			f, ok := folders[s.ID]
			if !ok || !samePath(f.Repo, repo) {
				continue
			}
			if samePath(f.Path, repo) {
				project = s.ID
			}
			if first == "" {
				first = s.ID
			}
			under = s.ID
		}
		if project == "" {
			p, err := x.open(repo, repo, filepath.Base(repo))
			if err != nil {
				return nil, err
			}
			project = p.Workspace.WorkspaceID
			folders, live[project] = rexFolders(), true
			if first != "" {
				_, _ = x.run("", "session", "move", project, "--before", first)
			} else {
				under = project
			}
		}
	}
	shown := label
	if linked {
		shown = rexChild + label
	}
	if err := x.runJSON(&r, "new", shown, "-c", path, "--json"); err != nil {
		return nil, err
	}
	if under != "" {
		_, _ = x.run("", "session", "move", r.SessionID, "--after", under)
	}
	for id := range folders { // forget sessions that are gone
		if !live[id] {
			delete(folders, id)
		}
	}
	f := rexFolder{Path: path, Repo: repo}
	folders[r.SessionID] = f
	saveRexFolders(folders)
	o := &Opened{Workspace: Workspace{WorkspaceID: r.SessionID, Label: label, Worktree: f.worktree()}}
	if len(r.Windows) > 0 {
		o.Tab = Tab{TabID: r.Windows[0].WindowID, WorkspaceID: r.SessionID}
		if len(r.Windows[0].BlockIDs) > 0 {
			o.RootPane = Pane{PaneID: r.Windows[0].BlockIDs[0], TabID: o.Tab.TabID, WorkspaceID: r.SessionID}
		}
	}
	return o, nil
}

func (x Rex) WorktreeOpen(repo, path, label string) (*Opened, error) {
	return x.open(repo, path, label)
}

func (x Rex) WorkspaceCreate(cwd, label string) (*Opened, error) {
	return x.open(cwd, cwd, label)
}

func (x Rex) WorkspaceClose(workspaceID string) error {
	_, err := x.run("", "kill", workspaceID)
	if err == nil {
		folders := rexFolders()
		delete(folders, workspaceID)
		saveRexFolders(folders)
	}
	return err
}

// TabCreate opens a window with a login shell. Rex has no env option, so the
// env goes in through /usr/bin/env. The backend goes in too, so a plain
// agentctl run in the window (by the agent, say) also talks to Rex.
func (x Rex) TabCreate(workspaceID, cwd, label string, env map[string]string) (*Opened, error) {
	args := []string{"window", "new", "-s", workspaceID, label, "-c", cwd, "--focus=false", "--json"}
	env = maps.Clone(env)
	if env == nil {
		env = map[string]string{}
	}
	env[backendEnv] = x.Name()
	args = append(args, "--shell=none", "--", "/usr/bin/env")
	for _, k := range sortedKeys(env) {
		args = append(args, k+"="+env[k])
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/zsh"
	}
	args = append(args, shell, "-l")
	var r struct {
		WindowID string   `json:"window_id"`
		BlockIDs []string `json:"block_ids"`
	}
	if err := x.runJSON(&r, args...); err != nil {
		return nil, err
	}
	if len(r.BlockIDs) == 0 {
		return nil, errors.New("rex: the new window has no terminal")
	}
	return &Opened{
		Workspace: Workspace{WorkspaceID: workspaceID},
		Tab:       Tab{TabID: r.WindowID, WorkspaceID: workspaceID, Label: label},
		RootPane:  Pane{PaneID: r.BlockIDs[0], TabID: r.WindowID, WorkspaceID: workspaceID, Cwd: cwd},
	}, nil
}

func (x Rex) Tabs(workspaceID string) ([]Tab, error) {
	sessions, err := x.snapshot()
	if err != nil {
		return nil, err
	}
	var tabs []Tab
	for _, s := range sessions {
		if s.ID != workspaceID {
			continue
		}
		for _, w := range rexList[rexWindow](s.Windows) {
			tabs = append(tabs, Tab{TabID: w.ID, WorkspaceID: s.ID, Label: w.Label})
		}
	}
	return tabs, nil
}

func (x Rex) TabRename(tabID, label string) error {
	_, err := x.run("", "window", "rename", tabID, label)
	return err
}

func (x Rex) TabClose(tabID string) error {
	_, err := x.run("", "window", "close", tabID)
	return err
}

// Focus makes the tab the session's active window, then asks the Rex app to
// show the session. The app only obeys with Remote Control turned on.
func (x Rex) Focus(workspaceID, tabID string) error {
	if tabID != "" {
		if _, err := x.run("", "focus", "-s", workspaceID, tabID); err != nil {
			return err
		}
	}
	var r struct {
		Clients []struct {
			ClientID string `json:"client_id"`
			Info     struct {
				Kind string `json:"kind"`
			} `json:"info"`
		} `json:"clients"`
	}
	if err := x.runJSON(&r, "api", "call", "client.list"); err != nil {
		return err
	}
	for _, c := range r.Clients {
		if c.Info.Kind == "app" {
			_, err := x.run("", "-C", c.ClientID, "do", "session.select", "session_id="+workspaceID)
			return err
		}
	}
	return errors.New("rex: no Rex app is connected to show the session")
}

func (x Rex) PaneRun(paneID, command string) error {
	if _, err := x.run("", "send", "-b", paneID, command); err != nil {
		return err
	}
	return x.SendKeys(paneID, "enter")
}

func (x Rex) PaneCwd(pane string) (string, error) {
	var r struct {
		Pwd string `json:"pwd"`
	}
	if err := x.runJSON(&r, "block", "call", "-b", pane, "pwd"); err != nil {
		return "", err
	}
	return rexPath(r.Pwd), nil
}

// rexPath turns file://host/path into /path.
func rexPath(pwd string) string {
	if u, err := url.Parse(pwd); err == nil && u.Scheme == "file" {
		return u.Path
	}
	return pwd
}

// rexHistoryLines is how much of the scrollback ReadScreen returns. Rex
// keeps up to 64 MiB of it.
const rexHistoryLines = 200

func (x Rex) ReadScreen(pane string, history, ansi bool) ([]byte, error) {
	args := []string{"capture", "-b", pane, "--trim"}
	if ansi {
		args = append(args, "--format=vt")
	}
	out, err := x.run("", args...)
	if err != nil {
		return nil, err
	}
	if ansi {
		out = rexPlainVT(out)
	}
	keep := rexHistoryLines
	if !history {
		keep = 60
	}
	lines := bytes.Split(bytes.TrimRight(out, "\n"), []byte("\n"))
	if len(lines) > keep {
		lines = lines[len(lines)-keep:]
	}
	return append(bytes.Join(lines, []byte("\n")), '\n'), nil
}

var rexForwardRe = regexp.MustCompile(`\x1b\[(\d*)C`)

// rexPlainVT makes Rex's vt format look like herdr's ansi format: lines end
// with \n, and the cursor jumps Rex writes for runs of spaces become spaces.
// Only color codes are left.
func rexPlainVT(out []byte) []byte {
	out = bytes.ReplaceAll(out, []byte("\r\n"), []byte("\n"))
	return rexForwardRe.ReplaceAllFunc(out, func(m []byte) []byte {
		n, _ := strconv.Atoi(string(rexForwardRe.FindSubmatch(m)[1]))
		return bytes.Repeat([]byte(" "), max(n, 1))
	})
}

func (x Rex) SendKeys(pane string, keys ...string) error {
	_, err := x.run("", append([]string{"send-key", "-b", pane}, keys...)...)
	return err
}

// rexApps maps what an agent calls itself in its status records to our kind.
var rexApps = map[string]string{"claude-code": "claude", "codex": "codex"}

// agent gives the agent in a terminal, if its foreground program is one.
func (b rexBlock) agent(sessionID, windowID string) (Agent, bool) {
	kind := ""
	if slices.Contains(agentKinds, b.Fg) {
		kind = b.Fg
	}
	if k := rexApps[b.App]; k != "" && kind != "" {
		kind = k
	}
	if kind == "" {
		return Agent{}, false
	}
	name := b.Label
	if name == "" || name == "shell" {
		name = kind
	}
	return Agent{Name: name, Kind: kind, AgentStatus: rexStatus(b.State), Title: b.Title,
		PaneID: b.ID, TabID: windowID, WorkspaceID: sessionID, Cwd: rexPath(b.Pwd)}, true
}

// rexStatus maps a program status state to herdr's agent status. An agent
// with no record has not reported yet, or waits in a startup dialog.
func rexStatus(state string) string {
	switch state {
	case "idle", "working", "blocked", "done":
		return state
	case "error":
		return "blocked"
	}
	return "unknown"
}

func (x Rex) Agents() ([]Agent, error) {
	sessions, err := x.snapshot()
	if err != nil {
		return nil, err
	}
	var agents []Agent
	for _, s := range sessions {
		for _, w := range rexList[rexWindow](s.Windows) {
			for _, b := range rexList[rexBlock](w.Blocks) {
				if ag, ok := b.agent(s.ID, w.ID); ok {
					agents = append(agents, ag)
				}
			}
		}
	}
	return agents, nil
}

// block finds a pane by its ID or by the name of the agent in it.
func (x Rex) block(target string) (string, error) {
	if strings.HasPrefix(target, "block:") {
		return target, nil
	}
	agents, err := x.Agents()
	if err != nil {
		return "", err
	}
	for _, ag := range agents {
		if ag.Name == target {
			return ag.PaneID, nil
		}
	}
	return "", &HerdrError{Code: "agent_not_found", Message: "no agent named " + target}
}

// state is the status and foreground program of one pane.
func (x Rex) state(pane string) (status, fg string, err error) {
	var st struct {
		Records []struct {
			State string `json:"state"`
		} `json:"records"`
	}
	if err := x.runJSON(&st, "block", "call", "-b", pane, "program_status"); err != nil {
		return "", "", err
	}
	var p struct {
		Foreground struct {
			Name string `json:"name"`
		} `json:"foreground"`
	}
	_ = x.runJSON(&p, "block", "call", "-b", pane, "process")
	if len(st.Records) == 0 {
		return "unknown", p.Foreground.Name, nil
	}
	return rexStatus(st.Records[0].State), p.Foreground.Name, nil
}

var rexReadyRe = regexp.MustCompile(`(?m)^agentctl-ready\s*$`)

// waitShellPrompt is Herdr.waitShellPrompt for Rex: it types the ready
// probe until the shell answers.
func (x Rex) waitShellPrompt(pane string) bool {
	for try := range 4 {
		if try > 0 {
			_ = x.SendKeys(pane, "ctrl+c")
		}
		if x.PaneRun(pane, readyProbe) != nil {
			return false
		}
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
			if out, err := x.ReadScreen(pane, false, false); err == nil && rexReadyRe.Match(out) {
				return true
			}
		}
	}
	return false
}

// rexDialogWait is how long an agent may run without a status record before
// we take it to wait in a startup dialog (trust, login). Claude Code and
// Codex report within a second or two when they reach their prompt.
const rexDialogWait = 15 * time.Second

// AgentStart types the agent into the shell of the pane and names the pane
// after it. The agent reports its own status; blocked means it runs but
// has not reported, so it most likely shows a trust or login dialog.
func (x Rex) AgentStart(name, kind, paneID string, agentArgs []string) (blocked bool, err error) {
	x.waitShellPrompt(paneID)
	words := []string{"", kind} // the leading space keeps it out of the shell history
	for _, a := range agentArgs {
		words = append(words, shellQuote(a))
	}
	if err := x.PaneRun(paneID, strings.Join(words, " ")); err != nil {
		return false, err
	}
	_, _ = x.run("", "block", "rename", paneID, name)

	start := time.Now()
	for time.Since(start) < 60*time.Second {
		time.Sleep(500 * time.Millisecond)
		status, fg, err := x.state(paneID)
		if err != nil {
			return false, err
		}
		if status != "unknown" {
			return status == "blocked", nil
		}
		if fg == kind && time.Since(start) > rexDialogWait {
			return true, nil
		}
	}
	return false, &HerdrError{Code: "timeout", Message: kind + " did not start in the pane"}
}

// AgentWait polls until the agent reaches one of the states: idle, done or
// blocked when none are given.
func (x Rex) AgentWait(target string, timeout time.Duration, until ...string) (Agent, error) {
	pane, err := x.block(target)
	if err != nil {
		return Agent{}, err
	}
	if len(until) == 0 {
		until = []string{"idle", "done", "blocked"}
	}
	for deadline := time.Now().Add(timeout); ; time.Sleep(700 * time.Millisecond) {
		status, _, err := x.state(pane)
		if err != nil {
			return Agent{}, err
		}
		if slices.Contains(until, status) {
			return Agent{PaneID: pane, AgentStatus: status}, nil
		}
		if time.Now().After(deadline) {
			return Agent{}, &HerdrError{Code: "timeout", Message: "the agent did not reach " + strings.Join(until, " or ")}
		}
	}
}

// AgentPrompt pastes text into the agent's input box, line breaks kept, and
// presses enter.
func (x Rex) AgentPrompt(target, text string) error {
	pane, err := x.block(target)
	if err != nil {
		return err
	}
	var b struct {
		SessionID string `json:"session_id"`
	}
	if err := x.runJSON(&b, "block", "inspect", pane, "--json"); err != nil {
		return err
	}
	req, err := json.Marshal(map[string]any{
		"session_id": b.SessionID,
		"block_id":   pane,
		"event":      map[string]any{"type": "paste", "payload": map[string]string{"text": text}},
	})
	if err != nil {
		return err
	}
	if _, err := x.run(string(req), "api", "call", "block.event", "-"); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond) // let the agent take the paste in before enter
	return x.SendKeys(pane, "enter")
}
