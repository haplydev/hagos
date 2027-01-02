package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/devenv"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/harness"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/phone"
	"github.com/haplydev/hagos/internal/usage"
)

// `hagos node ...` is what a hub runs on a machine over ssh (the node API
// serves the same answers, see fleet.APIServer). Every
// subcommand prints JSON or plain status lines, and none of them asks
// anything: a hub calls them without a terminal.
func (a *app) node(args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		return errors.New("hagos node is run by a hub over ssh (see hagos machine)\n" + joinUsage)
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
	case "put-attach":
		return nodePutAttach()
	case "claim":
		return a.nodeClaim()
	case "put-config":
		return nodePutConfig()
	case "put-resolved":
		return nodePutResolved()
	case "secrets":
		return nodeSecrets(args[1:])
	case "setup":
		return a.nodeSetup()
	case "selftest":
		return a.nodeSelftest()
	case "clone":
		return a.nodeClone(args[1:])
	case "lost-work":
		return a.nodeLostWork()
	case "uninstall":
		return nodeUninstall()
	case "join":
		return nodeJoin(args[1:])
	case "leave":
		return nodeLeave()
	}
	return fmt.Errorf("unknown node command %q", args[0])
}

func (a *app) nodeInfo() fleet.NodeInfo {
	info := *fleet.LocalInfo(a.cfg, a.h, version)
	info.OS, info.Arch = runtime.GOOS, runtime.GOARCH
	for i, r := range info.Repos {
		info.Repos[i].Origin, _ = git.Run(r.Path, "remote", "get-url", "origin")
	}
	for _, t := range append(harness.Kinds(), "herdr", "git", "gh", "tailscale", "hunk") {
		if _, err := exec.LookPath(t); err == nil {
			info.Tools = append(info.Tools, t)
		}
	}
	info.Secrets = config.SortedKeys(readSecrets())
	info.Watch = watchServiceRunning()
	if info.Watch {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		info.API = fleet.APIAddr(ctx) // the watch serves it
		cancel()
	}
	return info
}

// --- secrets: tokens a hub gave this machine ---

func secretsPath() string { return filepath.Join(config.ConfigHome(), "secrets.env") }

// secretNames are the tokens Hagos knows how to use on a machine that
// nobody logs in to by hand.
var secretNames = []string{
	"CLAUDE_CODE_OAUTH_TOKEN", // claude setup-token
	"GH_TOKEN",                // gh and git push
	"OPENAI_API_KEY",          // codex
	"LINEAR_API_KEY",
	"SENTRY_AUTH_TOKEN",
}

func readSecrets() map[string]string {
	return devenv.ReadEnv(secretsPath())
}

// loadSecrets puts this machine's tokens in Hagos' own environment, so
// git push, gh and prepare commands have them. Variables already set win.
func loadSecrets() {
	for k, v := range readSecrets() {
		if _, ok := os.LookupEnv(k); !ok {
			_ = os.Setenv(k, v)
		}
	}
}

// nodeSecrets reads NAME=value lines on stdin and stores them, replacing the
// ones with the same name. An empty value removes one. With --from <hub>,
// the lines are all the tokens that hub gives this machine now: the ones it
// gave before and no longer does go (takeHubSecrets).
func nodeSecrets(args []string) error {
	from := ""
	switch {
	case len(args) == 2 && args[0] == "--from" && args[1] != "":
		from = args[1]
	case len(args) != 0:
		return errors.New("usage: hagos node secrets [--from <hub>] < NAME=value lines")
	}
	lines := map[string]string{}
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		if k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "="); ok && k != "" {
			lines[k] = v
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	if from != "" {
		maps.DeleteFunc(lines, func(_, v string) bool { return v == "" })
		_, err := takeHubSecrets("sync:"+from, lines)
		return err
	}
	unlock, err := lockSecrets()
	if err != nil {
		return err
	}
	defer unlock()
	cur := readSecrets()
	for k, v := range lines {
		if v == "" {
			delete(cur, k)
		} else {
			cur[k] = v
		}
	}
	return storeSecrets(cur)
}

// lockSecrets is held while the tokens here change: the watch takes those
// of the hubs this machine joined while hagos node secrets may take those
// of a hub that syncs it.
func lockSecrets() (func(), error) {
	if err := os.MkdirAll(config.ConfigHome(), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(config.ConfigHome(), "secrets.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

// hubSecretsPath keeps which tokens each hub put on this machine, as the
// sha256 of each value, so a hub's tokens can go again when it stops giving
// them (another account, an invite without tokens) and tokens put here
// another way stay. A key may have more than one: while tokens change, the
// one in secrets.env and the new one.
func hubSecretsPath() string { return filepath.Join(config.ConfigHome(), "hub-secrets.json") }

// hubSecrets is hub → token name → sha256 of the values it gave.
type hubSecrets map[string]map[string][]string

// readHubSecrets fails on a file it cannot read: without it, the tokens a
// hub gave before would stay for good.
func readHubSecrets() (hubSecrets, error) {
	out := hubSecrets{}
	data, err := os.ReadFile(hubSecretsPath())
	if os.IsNotExist(err) {
		return out, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &out)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", config.Tilde(hubSecretsPath()), err)
	}
	return out, nil
}

func saveHubSecrets(all hubSecrets) error {
	maps.DeleteFunc(all, func(_ string, v map[string][]string) bool { return len(v) == 0 })
	if len(all) == 0 {
		if err := os.Remove(hubSecretsPath()); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	data, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(config.ConfigHome(), 0o700); err != nil {
		return err
	}
	return config.WriteFileAtomic(hubSecretsPath(), append(data, '\n'), 0o600)
}

func secretSum(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:])
}

// takeHubSecrets makes tokens all the tokens the hub called from gives this
// machine: new and changed ones are stored, and the ones from gave before
// and gives no more are removed, unless their value changed here since
// (then someone else put it). It tells whether the tokens here changed.
//
// Until the tokens are stored, what it keeps of from's tokens is the sums
// before and now together, so a step that fails leaves nothing it would
// not remove next time.
func takeHubSecrets(from string, tokens map[string]string) (bool, error) {
	for k, v := range tokens {
		if strings.ContainsAny(v, "'\n") || !envName.MatchString(k) {
			return false, fmt.Errorf("%s: not a token Hagos can store", k)
		}
	}
	unlock, err := lockSecrets()
	if err != nil {
		return false, err
	}
	defer unlock()
	all, err := readHubSecrets()
	if err != nil {
		return false, err
	}
	before := all[from]
	cur := readSecrets()
	changed := false
	removed := map[string]string{}
	for k, sums := range before {
		if _, still := tokens[k]; still {
			continue
		}
		if v, ok := cur[k]; ok && slices.Contains(sums, secretSum(v)) {
			removed[k] = v
			delete(cur, k)
			changed = true
		}
	}
	now := map[string][]string{}
	for k, v := range tokens {
		now[k] = []string{secretSum(v)}
		if cur[k] != v {
			cur[k], changed = v, true
		}
	}
	if changed {
		both := maps.Clone(before)
		if both == nil {
			both = map[string][]string{}
		}
		for k, sums := range now {
			if !slices.Contains(both[k], sums[0]) {
				both[k] = append(slices.Clone(both[k]), sums[0])
			}
		}
		all[from] = both
		if err := saveHubSecrets(all); err != nil {
			return false, err
		}
		if err := storeSecrets(cur); err != nil {
			return false, err
		}
		// The watch and what it starts (git push, plugins) use the new ones
		// now, and not the ones that went; loadSecrets keeps what is set
		// already.
		for k, v := range removed {
			if os.Getenv(k) == v {
				_ = os.Unsetenv(k)
			}
		}
		for k, v := range tokens {
			_ = os.Setenv(k, v)
		}
		if len(removed) > 0 {
			fmt.Printf("%s  removed %s: %s no longer gives them\n", time.Now().Format("15:04:05"), strings.Join(config.SortedKeys(removed), ", "), from)
		}
	}
	if maps.EqualFunc(all[from], now, slices.Equal) {
		return changed, nil
	}
	all[from] = now
	return changed, saveHubSecrets(all)
}

// storeSecrets makes cur this machine's tokens, and sets up what uses them.
func storeSecrets(cur map[string]string) error {
	for k, v := range cur {
		if strings.ContainsAny(v, "'\n") || !envName.MatchString(k) {
			return fmt.Errorf("%s: not a token Hagos can store", k)
		}
	}
	var b strings.Builder
	b.WriteString("# Tokens for agents on this machine, written by hagos machine add/sync.\n")
	for _, k := range config.SortedKeys(cur) {
		fmt.Fprintf(&b, "export %s=%s\n", k, config.ShellQuote(cur[k]))
	}
	if err := os.MkdirAll(config.ConfigHome(), 0o700); err != nil {
		return err
	}
	tmp := secretsPath() + ".new"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, secretsPath()); err != nil {
		return err
	}
	fmt.Printf("stored %s\n", strings.Join(config.SortedKeys(cur), ", "))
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
		p = `"$HOME"/` + config.ShellQuote(rel)
	} else {
		p = config.ShellQuote(p)
	}
	return fmt.Sprintf("[ -f %s ] && . %s # Hagos: tokens for agents", p, p)
}

// shellLoadsSecrets makes your shell read the tokens: herdr starts agents
// in a shell, so every agent, and you over ssh, gets them, while they never
// show up in a command line.
func shellLoadsSecrets() error { return addRCLine(secretsRCLine(), "loads the tokens") }

// localBinRCLine puts ~/.local/bin in PATH, where machine add installs
// Hagos, herdr and claude. Ubuntu's ~/.profile adds it only in login
// shells, and only when the folder was there at login; agents run in an
// interactive shell under a Herdr server started over plain ssh, and would
// find none of them.
const localBinRCLine = `case ":$PATH:" in *":$HOME/.local/bin:"*) ;; *) export PATH="$HOME/.local/bin:$PATH" ;; esac # Hagos: Hagos, herdr and claude for agents`

// shellFindsLocalBin makes your shell find what machine add installs.
func shellFindsLocalBin() error { return addRCLine(localBinRCLine, "finds ~/.local/bin") }

// rcFiles are the rc files of your shell that agents' shells read.
func rcFiles() []string {
	switch filepath.Base(os.Getenv("SHELL")) {
	case "zsh":
		return []string{".zshrc"}
	case "bash":
		return []string{".bashrc"}
	}
	return []string{".bashrc", ".zshrc"}
}

// addRCLine adds line to the end of your shell's rc files, once.
func addRCLine(line, what string) error {
	home, _ := os.UserHomeDir()
	for _, rc := range rcFiles() {
		path := filepath.Join(home, rc)
		data, _ := os.ReadFile(path)
		if strings.Contains(string(data), line) {
			continue
		}
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(f, "\n%s\n", line)
		f.Close()
		if err != nil {
			return err
		}
		fmt.Printf("~/%s now %s\n", rc, what)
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
	tmp := path + ".hagos"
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

// claudeTrusted tells whether Claude trusts dir already. Only reads:
// Claude Code writes ~/.claude.json itself, often.
func claudeTrusted(dir string) bool {
	home, _ := os.UserHomeDir()
	data, err := os.ReadFile(filepath.Join(home, ".claude.json"))
	if err != nil {
		return false
	}
	var doc struct {
		Projects map[string]struct {
			Trusted bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	return json.Unmarshal(data, &doc) == nil && doc.Projects[dir].Trusted
}

// trustRepoForAgents trusts a repo for the agents that ask, so agents on a
// machine run by a hub do not stop at a question nobody there answers.
// node clone does it for the repos it clones; new worktrees do it for
// repos that came another way (by hand, or in a machine image).
func trustRepoForAgents(dir string) {
	if !claudeTrusted(dir) {
		if err := claudeTrust(dir); err != nil {
			fmt.Printf("! could not trust %s for Claude: %v\n", config.Tilde(dir), err)
		}
	}
	if _, err := exec.LookPath("agy"); err == nil || config.DirExists(usage.AgyDataDir()) {
		if err := agyTrustDir(dir); err != nil {
			fmt.Printf("! could not trust %s for Antigravity: %v\n", config.Tilde(dir), err)
		}
	}
}

// --- files a hub hands over ---

// nodePutFiles writes the copy files (.env and the like) a hub sends for
// repo into its primary checkout here, so new worktrees get the hub's
// current ones. Stdin: {"name": base64 content}.
func (a *app) nodePutFiles(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: hagos node put-files <repo>")
	}
	r, err := pickRepo(a.cfg, args[0], Task{})
	if err != nil {
		return err
	}
	var files map[string]string
	if err := json.NewDecoder(os.Stdin).Decode(&files); err != nil {
		return err
	}
	for _, name := range config.SortedKeys(files) {
		data, err := base64.StdEncoding.DecodeString(files[name])
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if old, err := git.ReadIn(r.Primary, name); err == nil && string(old) == string(data) {
			continue
		}
		if err := git.WriteIn(r.Primary, name, data, 0o600); err != nil {
			return err
		}
		fmt.Printf("updated %s in %s\n", name, config.Tilde(r.Primary))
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
	return writeHubConfig(data)
}

// writeHubConfig makes data this machine's hub.toml, and prints the first
// line of the one it replaces. Only you can read it: repo setups in it may
// hold what other users of the machine should not see.
func writeHubConfig(data []byte) error {
	if err := config.ValidTOML(string(data)); err != nil {
		return fmt.Errorf("the hub's config is not valid TOML: %w", err)
	}
	if err := os.MkdirAll(config.ConfigHome(), 0o700); err != nil {
		return err
	}
	path := filepath.Join(config.ConfigHome(), config.HubConfigFile)
	if old, err := os.ReadFile(path); err == nil {
		first, _, _ := strings.Cut(string(old), "\n")
		fmt.Println(first) // the hub tells you when another hub's config is replaced
	}
	return config.WriteFileAtomic(path, data, 0o600)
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
	if err := applyIdentity(id); err != nil {
		return err
	}
	migrateOnNode()
	if noServiceManager() {
		// A container (Fly, Modal): its boot script runs the watch in the
		// front, and the watch takes new builds from the hub by itself.
		fmt.Println("! no systemd here (a container?): the watch service runs as the container started it")
	} else if err := installWatch(); err != nil {
		return err
	}
	if _, err := exec.LookPath("claude"); err == nil && readSecrets()["CLAUDE_CODE_OAUTH_TOKEN"] != "" {
		_ = claudeSkipOnboarding()
	}
	return nil
}

// applyIdentity takes what the hub gives besides config and tokens: the
// machine's name, the hub, your git identity and agent instructions. It
// also puts ~/.local/bin in PATH on Linux, gives Herdr there the PR status
// (setupHerdr), and installs the skill.
func applyIdentity(id hubIdentity) error {
	if id.Name != "" {
		if err := os.MkdirAll(config.ConfigHome(), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(fleet.MachineNameFile(), []byte(id.Name+"\n"), 0o644); err != nil {
			return err
		}
	}
	if err := savePoolName(id.Pool); err != nil {
		return err
	}
	// The hub may use the node API from now on; the watch service, which
	// serves it, starts again below.
	if id.TailscaleID != "" {
		if err := fleet.AddHub(fleet.Hub{ID: id.TailscaleID, Name: id.Hub, Added: time.Now()}); err != nil {
			fmt.Printf("! the node API: %v (the hub uses ssh)\n", err)
		} else {
			fmt.Printf("node API for %s\n", config.FirstNonEmpty(id.Hub, id.TailscaleID))
		}
	}
	// Agents commit; without an identity their first commit fails.
	for key, v := range map[string]string{"user.name": id.GitName, "user.email": id.GitEmail} {
		if cur, _ := git.Run(".", "config", "--global", key); v != "" && cur == "" {
			if _, err := git.Run(".", "config", "--global", key, v); err == nil {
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
	if runtime.GOOS == "linux" {
		if err := shellFindsLocalBin(); err != nil {
			fmt.Printf("! %v\n", err)
		}
		if err := quietSudoBanner(home); err != nil {
			fmt.Printf("! %v\n", err)
		}
		if err := setupHerdr(); err != nil {
			fmt.Printf("! Herdr's PR status: %v\n", err)
		}
	}
	if _, err := ensureSkill(); err != nil {
		return err
	}
	fmt.Println("skill installed")
	return nil
}

// savePoolName notes the pool that made this machine, or that none did.
func savePoolName(pool string) error {
	if pool == "" {
		if err := os.Remove(fleet.PoolNameFile()); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(config.ConfigHome(), 0o755); err != nil {
		return err
	}
	return os.WriteFile(fleet.PoolNameFile(), []byte(pool+"\n"), 0o644)
}

// quietSudoBanner stops Ubuntu's bash from telling a user in the sudo
// group how to use sudo (/etc/bash.bashrc, until the first sudo). It would
// come before what the hub reads over ssh, as the JSON of archive show.
// A file that is there is left as it is.
func quietSudoBanner(home string) error {
	f, err := os.OpenFile(filepath.Join(home, ".sudo_as_admin_successful"), os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return fmt.Errorf("could not stop the sudo banner: %w", err)
	}
	return f.Close()
}

// nodeClone clones a repo to path (relative to home) and trusts it for
// Claude. A github.com ssh URL becomes https when there is a GH_TOKEN, since
// the machine has no ssh key for GitHub.
func (a *app) nodeClone(args []string) error {
	if len(args) != 2 {
		return errors.New("usage: hagos node clone <url> <path>")
	}
	src, rel := args[0], args[1]
	home, _ := os.UserHomeDir()
	dst := filepath.Join(home, rel)
	if filepath.IsAbs(rel) || strings.HasPrefix(filepath.Clean(rel), "..") {
		return fmt.Errorf("clone path must be inside your home folder: %s", rel)
	}
	if os.Getenv("GH_TOKEN") != "" {
		src = git.GitHubHTTPS(src)
	}
	if _, err := os.Stat(filepath.Join(dst, ".git")); err == nil {
		fmt.Printf("%s is already there\n", config.Tilde(dst))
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
	trustRepoForAgents(dst)
	return nil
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
	for _, kr := range config.KnownRepos(a.cfg) {
		r, err := git.Find(kr.Path)
		if err != nil {
			continue
		}
		wts, _ := r.Worktrees()
		for _, wt := range wts {
			if config.SamePath(wt.Path, r.Primary) || strings.Contains(wt.Path, "/.git/") {
				continue
			}
			t := &target{repo: r, cfg: a.cfgFor(r.WorktreeRepo(wt)), path: wt.Path, branch: wt.Branch}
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
	_ = os.Remove(hubSecretsPath())
	_ = os.Remove(filepath.Join(config.ConfigHome(), "secrets.lock"))
	_ = os.Remove(filepath.Join(config.ConfigHome(), config.HomeLockFile))
	_ = os.Remove(filepath.Join(config.ConfigHome(), config.HubConfigFile))
	if err := fleet.RemoveHubs(); err != nil {
		return err
	}
	fmt.Println("removed the tokens, the hub's config and the hubs of the node API")
	return nil
}

// --- events: what the hub's watch service follows ---

// nodeEvents prints this machine's agents and app routes as one JSON line,
// again whenever they change, and at least every 15 seconds so the hub knows
// the line is alive. The first line is the whole state; so is every other.
func (a *app) nodeEvents() error {
	w := bufio.NewWriter(os.Stdout)
	_ = a.nodeEventLines(context.Background(), func(line []byte) error {
		if _, err := w.Write(append(line, '\n')); err != nil {
			return err
		}
		return w.Flush()
	})
	return nil // emit failed: the hub is gone
}

// nodeEventLines calls emit with each line `hagos node events` prints,
// until ctx ends or emit fails. The node API sends the same lines.
func (a *app) nodeEventLines(ctx context.Context, emit func(line []byte) error) error {
	if a.looker == nil {
		a.looker = &mux.Snapshotter{}
	}
	cache := &routeCache{global: a.cfg}
	looker := &muxLooker{h: a.h, quiet: true}
	last, lastAt := "", time.Time{}
	api, apiAt := "", time.Time{}
	// planReady of each done agent (by pane and kind), and the status it
	// was worked out for: it reads the session logs, so not on every look.
	type planLook struct {
		status string
		ready  bool
		stuck  string // on a pool's machine: why it stopped before its work was pushed (stuck.go)
	}
	plans := map[string]planLook{}
	// The rows of list and the room, for the hub's view (fleet/view.go).
	// Rows take a few hundred ms (lsof, git), so they are made again when
	// something changed, at most every rowsEvery, and else every rowsMax
	// (costs and ports change on their own). The room's load and repos
	// every infoEvery; its agent counts on every look.
	var rows *[]fleet.ListRow
	rowsSig, rowsAt := "", time.Time{}
	var info *fleet.NodeInfo
	infoAt := time.Time{}
	for {
		ev := fleet.NodeEvent{Protocol: fleet.ProtocolVersion, Agents: []fleet.RemoteAgent{}, Routes: []fleet.RemoteRoute{}}
		look, err := looker.look()
		wss, agents := look.Workspaces, look.Agents
		if err != nil {
			ev.Error = err.Error()
		} else {
			reviewTabs := reviewTabsOf(look.Tabs)
			byWS := map[string]mux.Workspace{}
			for _, ws := range wss {
				byWS[ws.WorkspaceID] = ws
			}
			seenPlans := map[string]planLook{}
			pool := fleet.ThisPool() != ""
			for _, ag := range agents {
				path := ag.Cwd
				ra := fleet.RemoteAgent{Pane: ag.PaneID, Agent: ag.Name, Kind: ag.Kind, Status: ag.AgentStatus,
					Context: describeAgent(ag), Review: reviewTabs[ag.TabID]}
				if ws, ok := byWS[ag.WorkspaceID]; ok && ws.Worktree != nil {
					path = ws.Worktree.CheckoutPath
					if _, err := os.Stat(filepath.Join(path, destroyRequestFile)); err == nil {
						ra.Destroying = true
					}
					if !ra.Review && (ag.AgentStatus == "done" || ag.AgentStatus == "idle") {
						key := ag.PaneID + "|" + ag.Kind
						p, ok := plans[key]
						if !ok || p.status != ag.AgentStatus {
							p = planLook{status: ag.AgentStatus, ready: planReady(ag.Kind, path)}
							if pool && !p.ready && !ra.Destroying && a.askedToShip(path) {
								p.stuck = stuckReason(ag.Kind, path, reviewMark(a.cfg))
							}
						}
						seenPlans[key], ra.PlanReady, ra.Stuck = p, p.ready, p.stuck
					}
				}
				ra.Name, ra.Path = filepath.Base(path), path
				ev.Agents = append(ev.Agents, ra)
			}
			plans = seenPlans
			for _, rt := range cache.routes(wss, agents) {
				if rt.Index || rt.Name == "main" {
					continue
				}
				ev.Routes = append(ev.Routes, fleet.RemoteRoute{Host: rt.Host, Name: rt.Name, Repo: rt.Repo, Port: rt.Port,
					Agent: rt.Agent, Localhost: rt.Localhost, HTTPS: rt.HTTPS})
			}
		}
		wts, unread := localWorktrees(a.cfg)
		ev.Worktrees, ev.UnreadRepos = &wts, unread
		if ev.Error == "" {
			sig, _ := json.Marshal(ev)
			if since := time.Since(rowsAt); since >= rowsMax || string(sig) != rowsSig && since >= rowsEvery {
				if r, err := a.listRows(true); err == nil {
					if r == nil {
						r = []fleet.ListRow{}
					}
					rows, rowsSig, rowsAt = &r, string(sig), time.Now()
				}
			}
			if time.Since(infoAt) >= infoEvery {
				info, infoAt = fleet.LocalInfo(a.cfg, a.h, version), time.Now()
			}
			// Counted from this look: placement needs them now, not a
			// minute ago.
			info.Agents, info.Working = len(agents), fleet.CountWorking(agents)
			ev.Rows, ev.Info = rows, info
		}
		// Where the node API is, so a hub that follows over ssh moves to
		// it. tailscale is asked once a minute, not on every look.
		if time.Since(apiAt) > time.Minute {
			api, apiAt = "", time.Now()
			if watchServiceRunning() {
				api = fleet.APIAddr(ctx)
			}
		}
		ev.API = api
		data, _ := json.Marshal(ev)
		if string(data) != last || time.Since(lastAt) >= fleet.EventsHeartbeat {
			if err := emit(data); err != nil {
				return err
			}
			last, lastAt = string(data), time.Now()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(watchInterval):
		}
	}
}

// How often nodeEventLines makes its rows and room again.
const (
	rowsEvery = 3 * time.Second
	rowsMax   = 30 * time.Second
	infoEvery = 30 * time.Second
)

// nodeClaim answers a hub that asks for room for one start (fleet.TakeRoom):
// stdin {"max_agents", "max_working"}, stdout {"id"} or {"full"}.
func (a *app) nodeClaim() error {
	var req fleet.ClaimRequest
	if err := json.NewDecoder(io.LimitReader(os.Stdin, 4<<10)).Decode(&req); err != nil {
		return fmt.Errorf("node claim: %w", err)
	}
	ans, err := a.answerClaim(req)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(ans)
}

// answerClaim gives room for one start, or says this machine is full,
// under the start lock; or gives back a claim a start did not use.
func (a *app) answerClaim(req fleet.ClaimRequest) (fleet.ClaimAnswer, error) {
	return fleet.AnswerClaim(req, startLock, a.countAgents)
}

// takeRoom is answerClaim for a start on this machine.
func (a *app) takeRoom(lim fleet.Limits) (fleet.ClaimAnswer, error) {
	return fleet.TakeRoom(lim, startLock, a.countAgents)
}

func (a *app) countAgents() (agents, working int, err error) {
	list, err := a.h.Agents()
	if err != nil {
		return 0, 0, fmt.Errorf("herdr: %w", err)
	}
	return len(list), fleet.CountWorking(list), nil
}

// --- files for new work: what --attach names on the hub ---

// nodePutAttach keeps the files a hub sends with new work, until the work
// starts here, and prints where they are: {"paths": [...]}. Stdin:
// {"files": [{"name", "data" (base64)}]}. The node API does the same.
func nodePutAttach() error {
	var body struct {
		Files []fleet.AttachFile `json:"files"`
	}
	if err := json.NewDecoder(io.LimitReader(os.Stdin, fleet.MaxAttachBody)).Decode(&body); err != nil {
		return fmt.Errorf("node put-attach: %w", err)
	}
	paths, err := keepAttachments(body.Files)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(map[string][]string{"paths": paths})
}

// keepAttachments stores files from a hub where the phone keeps its photos
// for work that has not started: --attach copies them into the worktree.
func keepAttachments(files []fleet.AttachFile) ([]string, error) {
	if len(files) == 0 {
		return nil, errors.New("no files")
	}
	keep := make([]phone.PhotoFile, len(files))
	for i, f := range files {
		keep[i] = phone.PhotoFile{Name: fleet.AttachName(f.Name), Data: f.Data}
	}
	return phone.KeepPhotos(keep)
}

// noServiceManager tells whether this is Linux without systemd running (a
// container), where no service can be installed. Tests replace it.
var noServiceManager = func() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	_, err := os.Stat("/run/systemd/system")
	return err != nil
}
