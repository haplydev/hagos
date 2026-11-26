package main

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// `agentctl node ...` is what a hub runs on a machine over ssh. Every
// subcommand prints JSON or plain status lines, and none of them asks
// anything: a hub calls them without a terminal.
func (a *app) node(args []string) error {
	if len(args) == 0 {
		return errors.New("agentctl node is run by a hub over ssh (see agentctl machine)")
	}
	switch args[0] {
	case "version":
		fmt.Println(version)
		return nil
	case "info":
		return json.NewEncoder(os.Stdout).Encode(a.nodeInfo())
	case "events":
		return a.nodeEvents()
	case "put-files":
		return a.nodePutFiles(args[1:])
	case "put-config":
		return nodePutConfig()
	case "put-resolved":
		return nodePutResolved()
	case "secrets":
		return nodeSecrets()
	case "setup":
		return a.nodeSetup()
	case "clone":
		return a.nodeClone(args[1:])
	case "lost-work":
		return a.nodeLostWork()
	case "uninstall":
		return nodeUninstall()
	}
	return fmt.Errorf("unknown node command %q", args[0])
}

func (a *app) nodeInfo() nodeInfo {
	info := *localInfo(a)
	info.OS, info.Arch = runtime.GOOS, runtime.GOARCH
	for i, r := range info.Repos {
		info.Repos[i].Origin, _ = git(r.Path, "remote", "get-url", "origin")
	}
	for _, t := range append(harnessKinds(), "herdr", "git", "gh", "tailscale", "hunk") {
		if _, err := exec.LookPath(t); err == nil {
			info.Tools = append(info.Tools, t)
		}
	}
	info.Secrets = sortedKeys(readSecrets())
	info.Watch = watchServiceRunning()
	return info
}

// --- secrets: tokens a hub gave this machine ---

func secretsPath() string { return filepath.Join(configHome(), "secrets.env") }

// secretNames are the tokens agentctl knows how to use on a machine that
// nobody logs in to by hand.
var secretNames = []string{
	"CLAUDE_CODE_OAUTH_TOKEN", // claude setup-token
	"GH_TOKEN",                // gh and git push
	"OPENAI_API_KEY",          // codex
	"LINEAR_API_KEY",
	"SENTRY_AUTH_TOKEN",
}

func readSecrets() map[string]string {
	return readEnv(secretsPath())
}

// loadSecrets puts this machine's tokens in agentctl's own environment, so
// git push, gh and prepare commands have them. Variables already set win.
func loadSecrets() {
	for k, v := range readSecrets() {
		if _, ok := os.LookupEnv(k); !ok {
			_ = os.Setenv(k, v)
		}
	}
}

// nodeSecrets reads NAME=value lines on stdin and stores them, replacing the
// ones with the same name. An empty value removes one.
func nodeSecrets() error {
	cur := readSecrets()
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "=")
		if !ok || k == "" {
			continue
		}
		switch {
		case v == "":
			delete(cur, k)
		case strings.ContainsAny(v, "'\n") || !envName.MatchString(k):
			return fmt.Errorf("%s: not a token agentctl can store", k)
		default:
			cur[k] = v
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("# Tokens for agents on this machine, written by agentctl machine add/sync.\n")
	for _, k := range sortedKeys(cur) {
		fmt.Fprintf(&b, "export %s=%s\n", k, shellQuote(cur[k]))
	}
	if err := os.MkdirAll(configHome(), 0o700); err != nil {
		return err
	}
	tmp := secretsPath() + ".new"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, secretsPath()); err != nil {
		return err
	}
	fmt.Printf("stored %s\n", strings.Join(sortedKeys(cur), ", "))
	loadSecrets()
	if err := shellLoadsSecrets(); err != nil {
		fmt.Printf("! %v\n", err)
	}
	if cur["GH_TOKEN"] != "" {
		// git push and clone over https through gh, with the token.
		if out, err := exec.Command("gh", "auth", "setup-git").CombinedOutput(); err != nil {
			fmt.Printf("! gh auth setup-git: %s\n", strings.TrimSpace(string(out)))
		}
	}
	if cur["CLAUDE_CODE_OAUTH_TOKEN"] != "" {
		if err := claudeSkipOnboarding(); err != nil {
			fmt.Printf("! %v\n", err)
		}
	}
	return nil
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// secretsRCLine is the line in your shell's rc file that loads the tokens.
func secretsRCLine() string {
	p := secretsPath()
	home, _ := os.UserHomeDir()
	if rel, err := filepath.Rel(home, p); err == nil && !strings.HasPrefix(rel, "..") {
		p = `"$HOME"/` + shellQuote(rel)
	} else {
		p = shellQuote(p)
	}
	return fmt.Sprintf("[ -f %s ] && . %s # agentctl: tokens for agents", p, p)
}

// shellLoadsSecrets makes your shell read the tokens: herdr starts agents
// in a shell, so every agent, and you over ssh, gets them, while they never
// show up in a command line.
func shellLoadsSecrets() error {
	home, _ := os.UserHomeDir()
	var rcs []string
	switch filepath.Base(os.Getenv("SHELL")) {
	case "zsh":
		rcs = []string{".zshrc"}
	case "bash":
		rcs = []string{".bashrc"}
	default:
		rcs = []string{".bashrc", ".zshrc"}
	}
	for _, rc := range rcs {
		path := filepath.Join(home, rc)
		data, _ := os.ReadFile(path)
		if strings.Contains(string(data), secretsRCLine()) {
			continue
		}
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(f, "\n%s\n", secretsRCLine())
		f.Close()
		if err != nil {
			return err
		}
		fmt.Printf("~/%s now loads the tokens\n", rc)
	}
	return nil
}

// claudeJSON edits ~/.claude.json, keeping everything else in it.
func claudeJSON(edit func(map[string]any)) error {
	home, _ := os.UserHomeDir()
	path := filepath.Join(home, ".claude.json")
	doc := map[string]any{}
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &doc); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	edit(doc)
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".agentctl"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// claudeSkipOnboarding: with a token, Claude Code is logged in, but its first
// run still asks for a theme. Nobody is there to answer.
func claudeSkipOnboarding() error {
	return claudeJSON(func(doc map[string]any) {
		doc["hasCompletedOnboarding"] = true
	})
}

// claudeTrust marks a folder as trusted, so agents started in it (and in
// the worktrees inside it) do not stop at the trust question.
func claudeTrust(dir string) error {
	return claudeJSON(func(doc map[string]any) {
		projects, _ := doc["projects"].(map[string]any)
		if projects == nil {
			projects = map[string]any{}
			doc["projects"] = projects
		}
		p, _ := projects[dir].(map[string]any)
		if p == nil {
			p = map[string]any{}
			projects[dir] = p
		}
		p["hasTrustDialogAccepted"] = true
	})
}

// --- files a hub hands over ---

// nodePutFiles writes the copy files (.env and the like) a hub sends for
// repo into its primary checkout here, so new worktrees get the hub's
// current ones. Stdin: {"name": base64 content}.
func (a *app) nodePutFiles(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: agentctl node put-files <repo>")
	}
	r, err := pickRepo(a.cfg, args[0], Task{})
	if err != nil {
		return err
	}
	var files map[string]string
	if err := json.NewDecoder(os.Stdin).Decode(&files); err != nil {
		return err
	}
	for _, name := range sortedKeys(files) {
		data, err := base64.StdEncoding.DecodeString(files[name])
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if old, err := readIn(r.Primary, name); err == nil && string(old) == string(data) {
			continue
		}
		if err := writeIn(r.Primary, name, data, 0o600); err != nil {
			return err
		}
		fmt.Printf("updated %s in %s\n", name, tilde(r.Primary))
	}
	return nil
}

// nodePutConfig stores the hub's config (stdin) as hub.toml. The machine's
// own config.toml still wins.
func nodePutConfig() error {
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		return err
	}
	if err := validTOML(string(data)); err != nil {
		return fmt.Errorf("the hub's config is not valid TOML: %w", err)
	}
	if err := os.MkdirAll(configHome(), 0o755); err != nil {
		return err
	}
	path := filepath.Join(configHome(), hubConfigFile)
	if old, err := os.ReadFile(path); err == nil {
		first, _, _ := strings.Cut(string(old), "\n")
		fmt.Println(first) // the hub tells you when another hub's config is replaced
	}
	return os.WriteFile(path, data, 0o644)
}

// nodeSetup installs what a machine needs to run agents for a hub: the
// agent skill and the watch service, which restarts on every sync.
func (a *app) nodeSetup() error {
	var id hubIdentity
	if info, err := os.Stdin.Stat(); err == nil && info.Mode()&os.ModeCharDevice == 0 {
		data, _ := io.ReadAll(os.Stdin)
		if len(data) == 0 {
			data = []byte("{}")
		}
		if err := json.Unmarshal(data, &id); err != nil {
			return fmt.Errorf("node setup: %w", err)
		}
	}
	if id.Name != "" {
		if err := os.MkdirAll(configHome(), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(machineNameFile(), []byte(id.Name+"\n"), 0o644); err != nil {
			return err
		}
	}
	// Agents commit; without an identity their first commit fails.
	for key, v := range map[string]string{"user.name": id.GitName, "user.email": id.GitEmail} {
		if cur, _ := git(".", "config", "--global", key); v != "" && cur == "" {
			if _, err := git(".", "config", "--global", key, v); err == nil {
				fmt.Printf("set git %s\n", key)
			}
		}
	}
	// Your global agent instructions, unless this machine has its own.
	home, _ := os.UserHomeDir()
	for _, f := range []struct {
		text, rel string
	}{
		{id.ClaudeMD, filepath.Join(".claude", "CLAUDE.md")},
		{id.GeminiMD, filepath.Join(".gemini", "config", "GEMINI.md")},
		{id.AgentsMD, filepath.Join(".gemini", "config", "AGENTS.md")},
	} {
		if f.text == "" {
			continue
		}
		path := filepath.Join(home, f.rel)
		if _, err := os.Stat(path); os.IsNotExist(err) {
			if os.MkdirAll(filepath.Dir(path), 0o755) == nil && os.WriteFile(path, []byte(f.text), 0o644) == nil {
				fmt.Println("copied ~/" + f.rel)
			}
		}
	}
	if _, err := ensureSkill(); err != nil {
		return err
	}
	fmt.Println("skill installed")
	if err := installWatch(); err != nil {
		return err
	}
	if _, err := exec.LookPath("claude"); err == nil && readSecrets()["CLAUDE_CODE_OAUTH_TOKEN"] != "" {
		_ = claudeSkipOnboarding()
	}
	return nil
}

// nodeClone clones a repo to path (relative to home) and trusts it for
// Claude. A github.com ssh URL becomes https when there is a GH_TOKEN, since
// the machine has no ssh key for GitHub.
func (a *app) nodeClone(args []string) error {
	if len(args) != 2 {
		return errors.New("usage: agentctl node clone <url> <path>")
	}
	src, rel := args[0], args[1]
	home, _ := os.UserHomeDir()
	dst := filepath.Join(home, rel)
	if filepath.IsAbs(rel) || strings.HasPrefix(filepath.Clean(rel), "..") {
		return fmt.Errorf("clone path must be inside your home folder: %s", rel)
	}
	if os.Getenv("GH_TOKEN") != "" {
		src = githubHTTPS(src)
	}
	if _, err := os.Stat(filepath.Join(dst, ".git")); err == nil {
		fmt.Printf("%s is already there\n", tilde(dst))
	} else {
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		cmd := exec.Command("git", "clone", src, dst)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("git clone %s: %w", src, err)
		}
	}
	if err := claudeTrust(dst); err != nil {
		fmt.Printf("! could not trust %s for Claude: %v\n", tilde(dst), err)
	}
	if _, err := exec.LookPath("agy"); err == nil || dirExists(agyDataDir()) {
		if err := agyTrustDir(dst); err != nil {
			fmt.Printf("! could not trust %s for Antigravity: %v\n", tilde(dst), err)
		}
	}
	return nil
}

// githubHTTPS turns git@github.com:o/r.git into https://github.com/o/r.git.
func githubHTTPS(u string) string {
	for _, p := range []string{"git@github.com:", "ssh://git@github.com/"} {
		if after, ok := strings.CutPrefix(u, p); ok {
			return "https://github.com/" + after
		}
	}
	return u
}

type lostWorkEntry struct {
	Name     string   `json:"name"`
	Repo     string   `json:"repo"`
	Problems []string `json:"problems"`
}

// nodeLostWork lists worktrees here with work that exists nowhere else, so a
// hub can refuse to remove the machine.
func (a *app) nodeLostWork() error {
	out := []lostWorkEntry{}
	for _, kr := range knownRepos(a.cfg) {
		r, err := findRepo(kr.Path)
		if err != nil {
			continue
		}
		wts, _ := r.Worktrees()
		for _, wt := range wts {
			if samePath(wt.Path, r.Primary) || strings.Contains(wt.Path, "/.git/") {
				continue
			}
			t := &target{repo: r, cfg: a.cfgFor(r.worktree(wt)), path: wt.Path, branch: wt.Branch}
			if p := lostWork(t, false); len(p) > 0 {
				out = append(out, lostWorkEntry{Name: filepath.Base(wt.Path), Repo: kr.Name, Problems: p})
			}
		}
	}
	return json.NewEncoder(os.Stdout).Encode(out)
}

func nodeUninstall() error {
	if err := uninstallWatch(); err != nil {
		return err
	}
	if err := os.Remove(secretsPath()); err != nil && !os.IsNotExist(err) {
		return err
	}
	_ = os.Remove(filepath.Join(configHome(), hubConfigFile))
	fmt.Println("removed the tokens and the hub's config")
	return nil
}

// --- events: what the hub's watch service follows ---

type remoteAgent struct {
	Pane       string `json:"pane"`
	Name       string `json:"name"` // the worktree (what go takes)
	Path       string `json:"path,omitempty"`
	Agent      string `json:"agent"`   // herdr's agent name
	Kind       string `json:"kind"`    // claude, codex, ...
	Status     string `json:"status"`  // working, blocked, done, idle
	Context    string `json:"context"` // "myapp · you/eng-123"
	Review     bool   `json:"review"`  // a reviewer in a review tab
	Destroying bool   `json:"destroying,omitempty"`
}

type remoteRoute struct {
	Host      string `json:"host"`
	Name      string `json:"name"`
	Repo      string `json:"repo"`
	Port      int    `json:"port"`
	Agent     string `json:"agent,omitempty"`
	Localhost bool   `json:"localhost,omitempty"`
	HTTPS     bool   `json:"https,omitempty"`
}

type nodeEvent struct {
	Protocol int           `json:"protocol"`
	Agents   []remoteAgent `json:"agents"`
	Routes   []remoteRoute `json:"routes"`
	// The worktrees agentctl made here, for plugin events. nil from an
	// agentctl that does not send them.
	Worktrees   *[]remoteWorktree `json:"worktrees,omitempty"`
	UnreadRepos []string          `json:"unreadRepos,omitempty"` // repos whose worktrees are unknown now (not gone)
	Error       string            `json:"error,omitempty"`       // herdr does not answer; the rest is not news
}

const eventsHeartbeat = 15 * time.Second

// nodeEvents prints this machine's agents and app routes as one JSON line,
// again whenever they change, and at least every 15 seconds so the hub knows
// the line is alive. The first line is the whole state; so is every other.
func (a *app) nodeEvents() error {
	cache := &routeCache{global: a.cfg}
	last, lastAt := "", time.Time{}
	w := bufio.NewWriter(os.Stdout)
	for {
		ev := nodeEvent{Protocol: protocolVersion, Agents: []remoteAgent{}, Routes: []remoteRoute{}}
		wss, err1 := a.h.Workspaces()
		agents, err2 := a.h.Agents()
		if err := firstErr(err1, err2); err != nil {
			ev.Error = err.Error()
		} else {
			reviewTabs := a.reviewTabIDs(wss, agents)
			byWS := map[string]Workspace{}
			for _, ws := range wss {
				byWS[ws.WorkspaceID] = ws
			}
			for _, ag := range agents {
				path := ag.Cwd
				ra := remoteAgent{Pane: ag.PaneID, Agent: ag.Name, Kind: ag.Kind, Status: ag.AgentStatus,
					Context: describeAgent(ag), Review: reviewTabs[ag.TabID]}
				if ws, ok := byWS[ag.WorkspaceID]; ok && ws.Worktree != nil {
					path = ws.Worktree.CheckoutPath
					if _, err := os.Stat(filepath.Join(path, destroyRequestFile)); err == nil {
						ra.Destroying = true
					}
				}
				ra.Name, ra.Path = filepath.Base(path), path
				ev.Agents = append(ev.Agents, ra)
			}
			for _, rt := range cache.routes(wss, agents) {
				if rt.index || rt.name == "main" {
					continue
				}
				ev.Routes = append(ev.Routes, remoteRoute{Host: rt.host, Name: rt.name, Repo: rt.repo, Port: rt.port,
					Agent: rt.agent, Localhost: rt.localhost, HTTPS: rt.https})
			}
		}
		wts, unread := localWorktrees(a.cfg)
		ev.Worktrees, ev.UnreadRepos = &wts, unread
		data, _ := json.Marshal(ev)
		if string(data) != last || time.Since(lastAt) >= eventsHeartbeat {
			if _, err := w.Write(append(data, '\n')); err != nil {
				return nil // the hub is gone
			}
			if err := w.Flush(); err != nil {
				return nil
			}
			last, lastAt = string(data), time.Now()
		}
		time.Sleep(watchInterval)
	}
}

// --- machine facts ---

func numCPU() int { return runtime.NumCPU() }

// loadAverage is the 1-minute load average.
func loadAverage() float64 {
	if runtime.GOOS == "linux" {
		data, err := os.ReadFile("/proc/loadavg")
		if err != nil {
			return 0
		}
		f, _ := strconv.ParseFloat(strings.Fields(string(data))[0], 64)
		return f
	}
	out, err := exec.Command("sysctl", "-n", "vm.loadavg").Output()
	if err != nil {
		return 0
	}
	fields := strings.Fields(strings.Trim(strings.TrimSpace(string(out)), "{}"))
	if len(fields) == 0 {
		return 0
	}
	f, _ := strconv.ParseFloat(fields[0], 64)
	return f
}
