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
	"syscall"
	"time"
)

// Rex runs agents in Rex (superlogical.com/rex) instead of Herdr. It is a
// proof of concept for one Mac with Claude Code and Codex.
//
// How Herdr's words map to Rex, so the Rex sidebar shows the same tree as
// Herdr's (project, and its worktrees under it):
//
//	project    session
//	workspace  window (the app calls it a tab), one per worktree
//	tab, pane  block (a terminal), side by side in the window
//	agent      a block whose foreground program is an agent; its status is
//	           what the agent itself reports (OSC 7501 program status)
//
// Rex does not know what a worktree is, so the folder of each window we make
// is kept in rex-windows.json in the state folder.
type Rex struct{}

func (Rex) Name() string { return "rex" }

// PaneHere is the Rex terminal agentctl runs in.
func (Rex) PaneHere() string { return os.Getenv("REX_BLOCK") }

// Here is the Rex window agentctl runs in.
func (x Rex) Here() string {
	b := os.Getenv("REX_BLOCK")
	if b == "" {
		return ""
	}
	var r struct {
		Block struct {
			WindowID string `json:"window_id"`
		} `json:"block"`
	}
	if x.runJSON(&r, "block", "inspect", b, "--json") != nil {
		return ""
	}
	return r.Block.WindowID
}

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

// rexWin is one window with where it sits.
type rexWin struct {
	rexWindow
	SessionID    string
	SessionLabel string
	Terms        []rexBlock
}

// windows lists every window of every session, in sidebar order.
func (x Rex) windows() ([]rexWin, error) {
	sessions, err := x.snapshot()
	if err != nil {
		return nil, err
	}
	var wins []rexWin
	for _, s := range sessions {
		for _, w := range rexList[rexWindow](s.Windows) {
			wins = append(wins, rexWin{rexWindow: w, SessionID: s.ID, SessionLabel: s.Label, Terms: rexList[rexBlock](w.Blocks)})
		}
	}
	return wins, nil
}

// rexFolder is where a window we made lives.
type rexFolder struct {
	Path string `json:"path"`
	Repo string `json:"repo"`
}

func (f rexFolder) primary() bool { return samePath(f.Path, f.Repo) }

func rexFoldersFile() string { return filepath.Join(stateDir(), "rex-windows.json") }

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

// rexLock holds rex-windows.json for one read, change and save, so two
// agentctl runs at the same time (the CLI and the phone app, say) do not
// drop each other's windows or make two sessions for one project. Call the
// result to let go.
func rexLock() (func(), error) {
	if err := os.MkdirAll(stateDir(), 0o755); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(stateDir(), "rex-windows.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		lock.Close()
		return nil, err
	}
	return func() { lock.Close() }, nil
}

func (f rexFolder) worktree() *WorkspaceWorktree {
	return &WorkspaceWorktree{CheckoutPath: f.Path, RepoRoot: f.Repo, IsLinked: !f.primary()}
}

// rexMain is the label of the window that shows a project's own checkout.
const rexMain = "main"

func (x Rex) Workspaces() ([]Workspace, error) {
	wins, err := x.windows()
	if err != nil {
		return nil, err
	}
	folders := rexFolders()
	var wss []Workspace
	for _, w := range wins {
		ws := Workspace{WorkspaceID: w.ID, Label: w.Label}
		if f, ok := folders[w.ID]; ok {
			ws.Worktree = f.worktree()
			if f.primary() {
				ws.Label = w.SessionLabel // the window is called main
			}
		}
		wss = append(wss, ws)
	}
	return wss, nil
}

// rexMade is what rex prints for a new window.
type rexMade struct {
	WindowID string   `json:"window_id"`
	BlockIDs []string `json:"block_ids"`
}

func (m rexMade) opened(label string, f rexFolder) *Opened {
	o := &Opened{Workspace: Workspace{WorkspaceID: m.WindowID, Label: label, Worktree: f.worktree()}}
	if len(m.BlockIDs) > 0 {
		o.Tab = Tab{TabID: m.BlockIDs[0], WorkspaceID: m.WindowID}
		o.RootPane = Pane{PaneID: m.BlockIDs[0], TabID: m.BlockIDs[0], WorkspaceID: m.WindowID}
	}
	return o
}

// open gives the window that shows path, or makes one in the session of its
// project. A new session starts with a main window in the project's folder.
func (x Rex) open(repo, path, label string) (*Opened, error) {
	unlock, err := rexLock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	wins, err := x.windows()
	if err != nil {
		return nil, err
	}
	folders := rexFolders()
	session := ""
	for _, w := range wins {
		f, ok := folders[w.ID]
		if !ok {
			continue
		}
		if samePath(f.Path, path) {
			m := rexMade{WindowID: w.ID}
			if len(w.Terms) > 0 {
				m.BlockIDs = []string{w.Terms[0].ID}
			}
			if f.primary() {
				return m.opened(w.SessionLabel, f), nil
			}
			return m.opened(w.Label, f), nil
		}
		if samePath(f.Repo, repo) {
			session = w.SessionID
		}
	}
	for id := range folders { // forget windows that are gone
		if !slices.ContainsFunc(wins, func(w rexWin) bool { return w.ID == id }) {
			delete(folders, id)
		}
	}
	defer func() { saveRexFolders(folders) }()

	primary := rexFolder{Path: repo, Repo: repo}
	if session == "" {
		var r struct {
			SessionID string    `json:"session_id"`
			Windows   []rexMade `json:"initial_windows"`
		}
		if err := x.runJSON(&r, "new", filepath.Base(repo), "-c", repo, "--window", rexMain, "--json"); err != nil {
			return nil, err
		}
		if len(r.Windows) == 0 {
			return nil, errors.New("rex: the new session has no window")
		}
		session = r.SessionID
		folders[r.Windows[0].WindowID] = primary
		if samePath(path, repo) {
			return r.Windows[0].opened(label, primary), nil
		}
	}
	f, name := rexFolder{Path: path, Repo: repo}, label
	if f.primary() {
		name = rexMain
	}
	var m rexMade
	if err := x.runJSON(&m, "window", "new", "-s", session, name, "-c", path, "--focus=false", "--json"); err != nil {
		return nil, err
	}
	folders[m.WindowID] = f
	return m.opened(label, f), nil
}

func (x Rex) WorktreeOpen(repo, path, label string) (*Opened, error) {
	return x.open(repo, path, label)
}

func (x Rex) WorkspaceCreate(cwd, label string) (*Opened, error) {
	return x.open(cwd, cwd, label)
}

func (x Rex) WorkspaceClose(workspaceID string) error {
	if _, err := x.run("", "window", "close", workspaceID); err != nil {
		return err
	}
	unlock, err := rexLock()
	if err != nil {
		return err
	}
	defer unlock()
	folders := rexFolders()
	delete(folders, workspaceID)
	saveRexFolders(folders)
	return nil
}

// TabCreate opens a terminal with a login shell next to the others in the
// window: the second one to the right, the rest stacked under it. With the
// first one closed (launch does that) the agent gets the left 60% and the
// shell and diff share the right side.
//
// Rex has no env option, so the env goes in through /usr/bin/env. The backend
// goes in too, so a plain agentctl run in the terminal (by the agent, say)
// also talks to Rex.
func (x Rex) TabCreate(workspaceID, cwd, label string, env map[string]string) (*Opened, error) {
	wins, err := x.windows()
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(wins, func(w rexWin) bool { return w.ID == workspaceID })
	if i < 0 || len(wins[i].Terms) == 0 {
		return nil, &HerdrError{Code: "workspace_not_found", Message: "no Rex window " + workspaceID}
	}
	// The last terminal is taken to be the newest. The snapshot lists them
	// in the order Rex gives them in the window's layers, which was the order
	// they were made in when tried by hand. If Rex orders them another way
	// (after a terminal is dragged, say), the new one may land in an odd place.
	// The Ladybird pane (ladybird.go) is not one of the tabs: new ones go
	// next to the others, not next to the browser.
	terms := slices.DeleteFunc(slices.Clone(wins[i].Terms), func(b rexBlock) bool { return b.Label == ladybirdLabel })
	if len(terms) == 0 {
		terms = wins[i].Terms
	}
	args := []string{"split", "-b", terms[len(terms)-1].ID, "--label", label, "-c", cwd, "--focus=false", "--json"}
	switch len(terms) {
	case 1:
		args = append(args, "--split=right")
	case 2:
		args = append(args, "--split=right", "--ratio", "40")
	default:
		args = append(args, "--split=below")
	}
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
		BlockIDs []string `json:"block_ids"`
	}
	if err := x.runJSON(&r, args...); err != nil {
		return nil, err
	}
	if len(r.BlockIDs) == 0 {
		return nil, errors.New("rex: the split made no terminal")
	}
	id := r.BlockIDs[0]
	return &Opened{
		Workspace: Workspace{WorkspaceID: workspaceID},
		Tab:       Tab{TabID: id, WorkspaceID: workspaceID, Label: label},
		RootPane:  Pane{PaneID: id, TabID: id, WorkspaceID: workspaceID, Cwd: cwd},
	}, nil
}

func (x Rex) Tabs(workspaceID string) ([]Tab, error) {
	wins, err := x.windows()
	if err != nil {
		return nil, err
	}
	var tabs []Tab
	for _, w := range wins {
		if w.ID != workspaceID {
			continue
		}
		for _, b := range w.Terms {
			tabs = append(tabs, Tab{TabID: b.ID, WorkspaceID: w.ID, Label: b.Label})
		}
	}
	return tabs, nil
}

func (x Rex) TabRename(tabID, label string) error {
	_, err := x.run("", "block", "rename", tabID, label)
	return err
}

func (x Rex) TabClose(tabID string) error {
	_, err := x.run("", "block", "close", tabID)
	return err
}

// Focus makes the window the active one of its session, with the terminal
// focused, then asks the Rex app to show it. The app only obeys with Remote
// Control turned on.
func (x Rex) Focus(workspaceID, tabID string) error {
	var w struct {
		SessionID string `json:"session_id"`
	}
	if err := x.runJSON(&w, "window", "inspect", workspaceID, "--json"); err != nil {
		return err
	}
	if _, err := x.run("", "window", "focus", workspaceID); err != nil {
		return err
	}
	if tabID != "" {
		if _, err := x.run("", "block", "focus", tabID); err != nil {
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
			_, err := x.run("", "-C", c.ClientID, "do", "session.select", "session_id="+w.SessionID, "window_id="+workspaceID)
			return err
		}
	}
	return errors.New("rex: no Rex app is connected to show the window")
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

// rexKind is our kind for what an agent calls itself in its status records.
func rexKind(app string) string {
	for _, h := range harnesses {
		if h.rexApp != "" && h.rexApp == app {
			return h.kind
		}
	}
	return ""
}

// rexAgentNames holds the name of the agent in each terminal, one small file
// per terminal. The terminal's own label is the tab label (claude, review),
// which the rest of agentctl looks for.
func rexAgentNames() string { return filepath.Join(stateDir(), "rex-agents") }

func rexAgentFile(block string) string {
	return filepath.Join(rexAgentNames(), strings.TrimPrefix(block, "block:"))
}

func rexAgentName(block string) string {
	raw, _ := os.ReadFile(rexAgentFile(block))
	return strings.TrimSpace(string(raw))
}

func setRexAgentName(block, name string) {
	if os.MkdirAll(rexAgentNames(), 0o755) == nil {
		_ = os.WriteFile(rexAgentFile(block), []byte(name+"\n"), 0o644)
	}
}

// agent gives the agent in a terminal, if its foreground program is one.
// name is the name it was started with, when we know it.
func (b rexBlock) agent(windowID, name string) (Agent, bool) {
	kind := ""
	if h, ok := harnessFor(b.Fg); ok {
		kind = h.kind
	}
	if k := rexKind(b.App); k != "" && kind != "" {
		kind = k
	}
	if kind == "" {
		return Agent{}, false
	}
	if name == "" {
		name = b.Label
	}
	if name == "" || name == "shell" {
		name = kind
	}
	return Agent{Name: name, Kind: kind, AgentStatus: rexStatus(b.State), Title: b.Title,
		PaneID: b.ID, TabID: b.ID, WorkspaceID: windowID, Cwd: rexPath(b.Pwd)}, true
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
	wins, err := x.windows()
	if err != nil {
		return nil, err
	}
	var agents []Agent
	live := map[string]bool{}
	for _, w := range wins {
		for _, b := range w.Terms {
			live[rexAgentFile(b.ID)] = true
			if ag, ok := b.agent(w.ID, rexAgentName(b.ID)); ok {
				agents = append(agents, ag)
			}
		}
	}
	if names, err := filepath.Glob(filepath.Join(rexAgentNames(), "*")); err == nil {
		for _, f := range names { // forget terminals that are gone
			if !live[f] {
				_ = os.Remove(f)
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

// AgentStart types the agent into the shell of the pane and notes its name.
// The agent reports its own status; blocked means it runs but has not
// reported, so it most likely shows a trust or login dialog.
func (x Rex) AgentStart(name, kind, paneID string, agentArgs []string) (blocked bool, err error) {
	x.waitShellPrompt(paneID)
	words := []string{"", kind} // the leading space keeps it out of the shell history
	for _, a := range agentArgs {
		words = append(words, shellQuote(a))
	}
	if err := x.PaneRun(paneID, strings.Join(words, " ")); err != nil {
		return false, err
	}
	setRexAgentName(paneID, name)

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
		if harnessKind(fg) == kind && time.Since(start) > rexDialogWait {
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
