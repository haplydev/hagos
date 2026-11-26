package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/BurntSushi/toml"
)

const machineUsage = `usage:
  agentctl machine list                       the machines and how they are
  agentctl machine add <ssh-target> [--label NAME] [--group G] [--account A]
                                              set a machine up (again: repairs it)
  agentctl machine sync [name|--all]          push this agentctl, config and tokens
  agentctl machine remove <name> [--force] [--purge]
  agentctl machine tokens <account> [--show]  store the tokens machines with
                                              this account get`

func (a *app) machineCmd(args []string) error {
	if len(args) == 0 {
		return a.machineList()
	}
	switch args[0] {
	case "list", "ls":
		return a.machineList()
	case "add":
		return a.machineAdd(args[1:])
	case "sync":
		return a.machineSync(args[1:])
	case "remove", "rm":
		return a.machineRemove(args[1:])
	case "tokens":
		return a.machineTokens(args[1:])
	}
	return errors.New(machineUsage)
}

func (a *app) machineList() error {
	ms := machines(a.cfg)
	results := eachMachine(ms, 8*time.Second, func(ctx context.Context, m Machine) (*nodeInfo, error) {
		if m.Local {
			info := a.nodeInfo()
			return &info, nil
		}
		return fetchInfo(ctx, m)
	})
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tGROUP\tACCOUNT\tSTATUS\tAGENTS\tLOAD\tVERSION\tREPOS")
	for _, res := range results {
		m := res.m
		name := m.Name
		if m.Local {
			name += " (this)"
		}
		status, agents, load, ver, repos := "online", "-", "-", "-", "-"
		if res.err != nil {
			status = "offline"
			if strings.Contains(res.err.Error(), "machine sync") {
				status = "needs sync"
			}
		} else {
			info := res.val
			agents = fmt.Sprint(info.Agents)
			if m.Cfg.MaxAgents > 0 {
				agents += fmt.Sprintf("/%d", m.Cfg.MaxAgents)
			}
			if m.Cfg.MaxWorking > 0 {
				agents += fmt.Sprintf(" (%d/%d working)", info.Working, m.Cfg.MaxWorking)
			}
			load = fmt.Sprintf("%.1f/%d", info.Load, info.CPUs)
			ver = info.Version
			var names []string
			for _, r := range info.Repos {
				names = append(names, r.Name)
			}
			repos = truncate(strings.Join(names, " "), 40)
			if !m.Local && !info.Watch {
				status = "no watch"
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", name, orDash(m.Cfg.Group), orDash(m.Cfg.Account), status, agents, load, ver, orDash(repos))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, res := range results {
		if res.err != nil {
			fmt.Printf("\n! %v", res.err)
		}
	}
	if len(ms) == 1 {
		fmt.Println("\nNo other machines yet. Add one with: agentctl machine add <ssh-target>")
	}
	return nil
}

// --- add ---

type addOptions struct {
	target, label, group, account string
}

func parseAddArgs(args []string) (addOptions, error) {
	var o addOptions
	for i := 0; i < len(args); i++ {
		k, v, hasV := strings.Cut(args[i], "=")
		switch k {
		case "--label", "--group", "--account":
			if !hasV {
				if i+1 >= len(args) {
					return o, fmt.Errorf("%s needs a value", k)
				}
				i++
				v = args[i]
			}
			switch k {
			case "--label":
				o.label = v
			case "--group":
				o.group = v
			case "--account":
				o.account = v
			}
		default:
			if strings.HasPrefix(args[i], "-") || o.target != "" {
				return o, errors.New(machineUsage)
			}
			o.target = args[i]
		}
	}
	if o.target == "" {
		return o, errors.New(machineUsage)
	}
	return o, nil
}

// machineAdd sets a machine up to run agents for this hub. Every step checks
// first, so running it again only does what is missing.
func (a *app) machineAdd(args []string) error {
	opt, err := parseAddArgs(args)
	if err != nil {
		return err
	}
	if !interactive() {
		return errors.New("agentctl machine add asks before it installs anything: run it in a terminal")
	}

	// 1. herdr: the machine in your herdr, with herdr installed on it.
	m, err := a.herdrMachine(opt)
	if err != nil {
		return err
	}
	step := func(format string, args ...any) { fmt.Printf("✓ "+format+"\n", args...) }
	step("herdr knows %s (%s)", m.Name, m.Target)

	// Its section in the config makes it part of the fleet, with how to
	// reach it; settings go there before anything uses them.
	if mc, ok := a.cfg.Machines[m.Name]; !ok || mc.Target != m.Target || opt.group != "" || opt.account != "" {
		session := ""
		if m.Session != "" && m.Session != "default" {
			session = m.Session
		}
		if err := saveMachineConfig(m.Name, map[string]string{"target": m.Target, "session": session,
			"group": opt.group, "account": opt.account}); err != nil {
			return err
		}
		if a.cfg, err = loadConfig(orEmpty(a.r)); err != nil {
			return err
		}
		m.Cfg = a.cfg.Machines[m.Name]
		step("[machines.%s] in %s", m.Name, tilde(filepath.Join(configHome(), "config.toml")))
	}

	// 2. agentctl.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	uname, err := m.sh(ctx, nil, "uname -sm")
	cancel()
	if err != nil {
		return err
	}
	goos, goarch := goPlatform(string(uname))
	msg, err := pushBinary(m, goos, goarch, false)
	if err != nil {
		return err
	}
	step("%s", msg)

	// 3. config, tokens, skill and watch service.
	if err := a.syncMachine(m); err != nil {
		return err
	}

	// 4. the agent CLI.
	ctx, cancel = context.WithTimeout(context.Background(), 20*time.Second)
	info, err := fetchInfo(ctx, m)
	cancel()
	if err != nil {
		return err
	}
	if a.cfg.kind() == "agy" {
		if !info.has("agy") {
			fmt.Printf("! Antigravity (agy) is not installed on %s. Install it there and run `agy` once to log in.\n", m.Name)
		} else {
			step("agy is installed")
		}
	} else if !info.has("claude") {
		if confirm("Claude Code is not installed on " + m.Name + ". Install it (claude.ai/install.sh)?") {
			if err := m.shTTY("curl -fsSL https://claude.ai/install.sh | bash"); err != nil {
				return err
			}
			step("claude installed")
		}
	} else {
		step("claude is installed")
	}
	if !info.has("gh") {
		fmt.Printf("! gh is not installed on %s (ship and push need it): sudo apt install gh, or see examples/cloud-init.yaml\n", m.Name)
	}

	// 5. repos.
	if err := a.cloneMissing(m, info); err != nil {
		return err
	}

	// 6. a last look.
	fmt.Printf("\nChecking %s:\n", m.Name)
	if err := m.run("doctor"); err != nil {
		fmt.Printf("\nFix the problems above, then run agentctl machine add %s again.\n", m.Name)
		return nil
	}
	fmt.Printf("\n%s is ready. Start work there with: agentctl --on %s ENG-123\n", m.Name, m.Name)
	return nil
}

func orEmpty(r *Repo) *Repo {
	if r == nil {
		return &Repo{}
	}
	return r
}

// herdrMachine finds target among herdr's saved machines, or adds it with
// herdr machine add (which installs herdr there, asking first).
func (a *app) herdrMachine(opt addOptions) (Machine, error) {
	find := func() (Machine, bool) {
		hms, _ := herdrMachines()
		for _, hm := range hms {
			if hm.Target == opt.target || hm.Label == opt.target || (opt.label != "" && hm.Label == opt.label) {
				return Machine{Name: hm.Label, ID: hm.ID, Target: hm.Target, Session: hm.Session, Cfg: a.cfg.Machines[hm.Label]}, true
			}
		}
		return Machine{}, false
	}
	if m, ok := find(); ok {
		return m, nil
	}
	args := []string{"machine", "add", opt.target}
	if opt.label != "" {
		args = append(args, "--label", opt.label)
	}
	fmt.Printf("$ herdr %s\n", strings.Join(args, " "))
	cmd := exec.Command("herdr", args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return Machine{}, fmt.Errorf("herdr machine add failed: %w", err)
	}
	if m, ok := find(); ok {
		return m, nil
	}
	return Machine{}, errors.New("herdr machine add did not save the machine")
}

// goPlatform reads `uname -sm`.
func goPlatform(uname string) (goos, goarch string) {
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

// distDir holds agentctl built for other machines (make install).
func distDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "agentctl", "dist")
}

func binaryFor(goos, goarch string) (string, error) {
	if goos == runtime.GOOS && goarch == runtime.GOARCH {
		return os.Executable()
	}
	p := filepath.Join(distDir(), "agentctl-"+goos+"-"+goarch)
	if _, err := os.Stat(p); err != nil {
		return "", fmt.Errorf("no agentctl built for %s/%s: run make install in the agentctl repo (it builds them into %s)", goos, goarch, tilde(distDir()))
	}
	return p, nil
}

// pushBinary puts this agentctl on m, unless m has it already. It never
// goes back to an older build (another hub synced a newer one) unless
// force. The new file only replaces the old one when it arrived whole and
// runs there.
func pushBinary(m Machine, goos, goarch string, force bool) (string, error) {
	bin, err := binaryFor(goos, goarch)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	out, _ := m.sh(ctx, nil, `"$HOME/.local/bin/agentctl" node version 2>/dev/null`)
	cancel()
	cur := strings.TrimSpace(string(out))
	switch {
	case cur == version && !strings.HasSuffix(version, "-dirty"):
		return "agentctl " + version + " is there already", nil
	case !force && olderBuild(version, cur):
		return "", fmt.Errorf("%s runs agentctl %s, newer than this one (%s); another hub synced it. Update here (git pull, make install), or: agentctl machine sync %s --force",
			m.Name, cur, version, m.Name)
	}
	f, err := os.Open(bin)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	ctx, cancel = context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	// A temp file next to the target, then a move: replacing a running
	// binary in place breaks it, and a cut connection must leave the old one.
	_, err = m.sh(ctx, f, fmt.Sprintf(`mkdir -p "$HOME/.local/bin" && t=$(mktemp "$HOME/.local/bin/.agentctl.XXXXXX") || exit 1
if cat > "$t" && [ "$(wc -c < "$t" | tr -d ' ')" -eq %d ] && chmod 755 "$t" && "$t" node version >/dev/null; then
	mv -f "$t" "$HOME/.local/bin/agentctl"
else
	rm -f "$t"; echo "the copy did not arrive whole, or does not run there" >&2; exit 1
fi`, info.Size()))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("agentctl %s → ~/.local/bin/agentctl (%s/%s)", version, goos, goarch), nil
}

// olderBuild tells whether build a is older than b. Versions from make
// install start with the commit time (20261013.0954-abc1234); others
// ("dev") are never older.
func olderBuild(a, b string) bool {
	ta, _, okA := strings.Cut(a, "-")
	tb, _, okB := strings.Cut(b, "-")
	if !okA || !okB || len(ta) != len("20060102.1504") || len(tb) != len(ta) {
		return false
	}
	return ta < tb
}

const hubStamp = "# agentctl hub config from "

// hubConfigFor is this hub's config for m: stamped with where it came from,
// and without the [repos.<name>] sections m does not take (a work repo's
// setup has no business on a personal machine).
func (a *app) hubConfigFor(m Machine) (string, error) {
	data, err := os.ReadFile(filepath.Join(configHome(), "config.toml"))
	if err != nil {
		return "", err
	}
	text := string(data)
	for _, name := range sectionNames(text) {
		cfg, err := loadConfig(&Repo{Name: name})
		if err == nil && accepts(m, name, cfg) != "" {
			text = removeSection(text, name)
		}
	}
	return fmt.Sprintf("%s%s, agentctl %s, %s\n# Written by agentctl machine sync. Change config.toml on that machine instead.\n\n%s",
		hubStamp, localName(), version, time.Now().Format(time.RFC3339), text), nil
}

// hubIdentity is what a machine gets from the hub besides config: its name
// in the fleet, your git identity, and your global agent instructions.
type hubIdentity struct {
	Name     string `json:"name"`
	GitName  string `json:"git_name,omitempty"`
	GitEmail string `json:"git_email,omitempty"`
	ClaudeMD string `json:"claude_md,omitempty"`
	GeminiMD string `json:"gemini_md,omitempty"`
	AgentsMD string `json:"agents_md,omitempty"`
}

func identityFor(m Machine) hubIdentity {
	id := hubIdentity{Name: m.Name}
	id.GitName, _ = git(".", "config", "--global", "user.name")
	id.GitEmail, _ = git(".", "config", "--global", "user.email")
	home, _ := os.UserHomeDir()
	if data, err := os.ReadFile(filepath.Join(home, ".claude", "CLAUDE.md")); err == nil {
		id.ClaudeMD = string(data)
	}
	if data, err := os.ReadFile(filepath.Join(home, ".gemini", "config", "GEMINI.md")); err == nil {
		id.GeminiMD = string(data)
	}
	if data, err := os.ReadFile(filepath.Join(home, ".gemini", "config", "AGENTS.md")); err == nil {
		id.AgentsMD = string(data)
	}
	return id
}

// syncMachine pushes this hub's config and the machine's tokens, and
// (re)installs the skill and the watch service.
func (a *app) syncMachine(m Machine) error {
	step := func(format string, args ...any) { fmt.Printf("✓ "+format+"\n", args...) }
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if text, err := a.hubConfigFor(m); err == nil {
		out, err := m.output(ctx, strings.NewReader(text), "node", "put-config")
		if err != nil {
			return err
		}
		if prev := strings.TrimSpace(string(out)); strings.HasPrefix(prev, hubStamp) {
			if from, _, _ := strings.Cut(strings.TrimPrefix(prev, hubStamp), ","); from != localName() {
				fmt.Printf("! %s had the config of %s; it now has this one. The last hub to sync wins.\n", m.Name, from)
			}
		}
		step("this config → ~/.config/agentctl/hub.toml")
	}
	if acct := m.Cfg.Account; acct != "" {
		tokens := loadTokens(acct)
		if len(tokens) == 0 {
			fmt.Printf("! no tokens stored for account %q. Store them with: agentctl machine tokens %s\n", acct, acct)
		} else {
			var in strings.Builder
			for _, k := range sortedKeys(tokens) {
				fmt.Fprintf(&in, "%s=%s\n", k, tokens[k])
			}
			if _, err := m.output(ctx, strings.NewReader(in.String()), "node", "secrets"); err != nil {
				return err
			}
			step("tokens of %s: %s", acct, strings.Join(sortedKeys(tokens), ", "))
		}
	} else {
		fmt.Printf("! %s has no account, so it gets no tokens. Set one: agentctl machine add %s --account personal\n", m.Name, m.Name)
	}
	idJSON, _ := json.Marshal(identityFor(m))
	out, err := m.output(ctx, strings.NewReader(string(idJSON)), "node", "setup")
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if strings.HasPrefix(line, "!") {
			fmt.Println(line)
		}
	}
	if err != nil {
		return err
	}
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if strings.HasPrefix(line, "set ") || strings.HasPrefix(line, "copied ") {
			step("%s", line)
		}
	}
	step("skill and watch service")
	return nil
}

// cloneMissing offers to clone the repos this machine has (that m takes)
// and m does not.
func (a *app) cloneMissing(m Machine, info *nodeInfo) error {
	var missing []knownRepo
	for _, kr := range knownRepos(a.cfg) {
		if info.hasRepo(kr.Name) {
			continue
		}
		cfg, err := loadConfig(&Repo{Primary: kr.Path, Name: kr.Name})
		if err != nil || accepts(m, kr.Name, cfg) != "" {
			continue
		}
		if _, err := git(kr.Path, "remote", "get-url", "origin"); err != nil {
			continue
		}
		missing = append(missing, kr)
	}
	if len(missing) == 0 {
		fmt.Println("✓ repos: nothing to clone")
		return nil
	}
	fmt.Printf("Repos here that %s does not have:\n", m.Name)
	for i, kr := range missing {
		fmt.Printf("  %2d  %s\n", i+1, kr.Name)
	}
	fmt.Print("Clone which? Numbers, \"all\" or Enter for none: ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	picked := pickNumbers(strings.TrimSpace(line), len(missing))
	for _, i := range picked {
		kr := missing[i]
		origin, _ := git(kr.Path, "remote", "get-url", "origin")
		if err := m.run("node", "clone", origin, cloneTarget(kr.Path)); err != nil {
			return err
		}
		fmt.Printf("✓ cloned %s\n", kr.Name)
	}
	return nil
}

// pickNumbers reads "1 3", "1,3" or "all" as zero-based indexes below n.
func pickNumbers(s string, n int) []int {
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

// saveMachineConfig writes group and account into [machines.<name>] of the
// home config, keeping the rest of the file as it is.
func saveMachineConfig(name string, set map[string]string) error {
	path := filepath.Join(configHome(), "config.toml")
	data, _ := os.ReadFile(path)
	text := string(data)
	var all struct {
		Machines map[string]map[string]any `toml:"machines"`
	}
	_, _ = toml.Decode(text, &all)
	cfg := all.Machines[name]
	if cfg == nil {
		cfg = map[string]any{}
	}
	for k, v := range set {
		if v != "" {
			cfg[k] = v
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[machines.%s]\n", tomlKey(name))
	for _, k := range sortedKeys(cfg) {
		fmt.Fprintf(&b, "%s = %s\n", k, tomlValue(cfg[k]))
	}
	if err := os.MkdirAll(configHome(), 0o755); err != nil {
		return err
	}
	return writeTOML(path, replaceTable(text, "machines."+tomlKey(name), b.String()))
}

// tomlValue writes one value the way TOML does.
func tomlValue(v any) string {
	if s, ok := v.(string); ok {
		return tomlString(s)
	}
	var b strings.Builder
	_ = toml.NewEncoder(&b).Encode(map[string]any{"v": v})
	return strings.TrimSpace(strings.TrimPrefix(b.String(), "v = "))
}

// --- sync ---

func (a *app) machineSync(args []string) error {
	force := false
	if i := slices.Index(args, "--force"); i >= 0 {
		force, args = true, slices.Delete(args, i, i+1)
	}
	var ms []Machine
	switch {
	case len(args) == 0 || (len(args) == 1 && args[0] == "--all"):
		ms = remoteMachines(a.cfg)
	case len(args) == 1:
		m, err := findMachine(a.cfg, args[0])
		if err != nil {
			return err
		}
		ms = []Machine{m}
	default:
		return errors.New(machineUsage)
	}
	failed := 0
	for _, m := range ms {
		if m.Local {
			continue
		}
		fmt.Printf("%s:\n", m.Name)
		err := func() error {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			uname, err := m.sh(ctx, nil, "uname -sm")
			cancel()
			if err != nil {
				return err
			}
			goos, goarch := goPlatform(string(uname))
			msg, err := pushBinary(m, goos, goarch, force)
			if err != nil {
				return err
			}
			fmt.Printf("✓ %s\n", msg)
			return a.syncMachine(m)
		}()
		if err != nil {
			fmt.Printf("✗ %v\n", err)
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d machine(s) not synced", failed)
	}
	return nil
}

// --- remove ---

func (a *app) machineRemove(args []string) error {
	var name string
	force, purge := a.o.force, false
	for _, arg := range args {
		switch arg {
		case "--force":
			force = true
		case "--purge":
			purge = true
		default:
			name = arg
		}
	}
	if name == "" {
		return errors.New(machineUsage)
	}
	m, err := findMachine(a.cfg, name)
	if err != nil {
		return err
	}
	if m.Local {
		return errors.New("that is this machine")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	out, err := m.output(ctx, nil, "node", "lost-work")
	cancel()
	switch {
	case err != nil && !force:
		return fmt.Errorf("could not check %s for work that would be lost: %v\nRun again with --force to remove it anyway", m.Name, err)
	case err == nil:
		var lost []lostWorkEntry
		_ = json.Unmarshal(out, &lost)
		if len(lost) > 0 {
			var lines []string
			for _, l := range lost {
				lines = append(lines, fmt.Sprintf("%s/%s: %s", l.Repo, l.Name, strings.Join(l.Problems, "; ")))
			}
			if !force {
				return fmt.Errorf("%s has work that exists nowhere else:\n  %s\nPush it (agentctl ship <name>@%s), or run again with --force",
					m.Name, strings.Join(lines, "\n  "), m.Name)
			}
			fmt.Printf("! removing %s with work that exists nowhere else:\n  %s\n", m.Name, strings.Join(lines, "\n  "))
		}
	}
	if purge {
		if err := m.run("node", "uninstall"); err != nil {
			fmt.Printf("! %v\n", err)
		}
	}
	if m.ID == "" {
		hms, _ := herdrMachines()
		for _, hm := range hms {
			if hm.Label == m.Name {
				m.ID = hm.ID
			}
		}
	}
	if m.ID != "" {
		if out, err := exec.Command("herdr", "machine", "remove", m.ID).CombinedOutput(); err != nil {
			return fmt.Errorf("herdr machine remove: %v: %s", err, strings.TrimSpace(string(out)))
		}
	}
	_ = os.Remove(rowsCachePath(m.Name))
	path := filepath.Join(configHome(), "config.toml")
	if data, err := os.ReadFile(path); err == nil {
		if text := removeTable(string(data), "machines."+tomlKey(m.Name)); text != string(data) {
			if err := writeTOML(path, text); err != nil {
				fmt.Printf("! %v\n", err)
			}
		}
	}
	fmt.Printf("Removed %s from the fleet.", m.Name)
	if !purge {
		fmt.Print(" Its agents keep running there; --purge also stops its watch service and removes its tokens.")
	}
	fmt.Println()
	return nil
}

// --- tokens ---

// The tokens machines get, per account. On a Mac they live in the login
// keychain; elsewhere in a file only you can read.

func tokensFile(account string) string {
	return filepath.Join(configHome(), "accounts", slugify(account, 40)+".env")
}

func keychainService(account string) string { return "agentctl account " + account }

func loadTokens(account string) map[string]string {
	if runtime.GOOS != "darwin" {
		return readEnv(tokensFile(account))
	}
	out := map[string]string{}
	for _, k := range secretNames {
		v, err := exec.Command("security", "find-generic-password", "-s", keychainService(account), "-a", k, "-w").Output()
		if err == nil && strings.TrimSpace(string(v)) != "" {
			out[k] = strings.TrimSpace(string(v))
		}
	}
	return out
}

func storeToken(account, name, value string) error {
	if runtime.GOOS != "darwin" {
		cur := readEnv(tokensFile(account))
		if value == "" {
			delete(cur, name)
		} else {
			cur[name] = value
		}
		var b strings.Builder
		for _, k := range sortedKeys(cur) {
			fmt.Fprintf(&b, "%s=%s\n", k, cur[k])
		}
		if err := os.MkdirAll(filepath.Dir(tokensFile(account)), 0o700); err != nil {
			return err
		}
		return os.WriteFile(tokensFile(account), []byte(b.String()), 0o600)
	}
	if value == "" {
		_ = exec.Command("security", "delete-generic-password", "-s", keychainService(account), "-a", name).Run()
		return nil
	}
	// Through security's own prompt reader, so the token is never in a
	// command line.
	cmd := exec.Command("security", "-i")
	cmd.Stdin = strings.NewReader(fmt.Sprintf("add-generic-password -U -s %s -a %s -w %s\n",
		shellQuote(keychainService(account)), shellQuote(name), shellQuote(value)))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("keychain: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

var tokenHelp = map[string]string{
	"CLAUDE_CODE_OAUTH_TOKEN": "run `claude setup-token` while logged in to this account",
	"GH_TOKEN":                "a GitHub token (fine-grained: contents and pull requests, read and write)",
	"OPENAI_API_KEY":          "for codex, if you use it",
	"LINEAR_API_KEY":          "Linear → Settings → API, if agents look up issues",
	"SENTRY_AUTH_TOKEN":       "Sentry → Settings → Auth Tokens, if agents look up issues",
}

func (a *app) machineTokens(args []string) error {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return errors.New(machineUsage)
	}
	account := args[0]
	cur := loadTokens(account)
	if len(args) > 1 && args[1] == "--show" {
		for _, k := range secretNames {
			state := "not set"
			if _, ok := cur[k]; ok {
				state = "set"
			}
			fmt.Printf("%-24s %s\n", k, state)
		}
		return nil
	}
	if !interactive() {
		return errors.New("agentctl machine tokens asks for the tokens: run it in a terminal")
	}
	where := "your login keychain"
	if runtime.GOOS != "darwin" {
		where = tilde(tokensFile(account))
	}
	fmt.Printf("Tokens for account %q, stored in %s. Enter keeps the current one, \"-\" removes it.\n\n", account, where)
	in := bufio.NewReader(os.Stdin)
	for _, k := range secretNames {
		state := "not set"
		if _, ok := cur[k]; ok {
			state = "set"
		}
		fmt.Printf("%s (%s; %s): ", k, state, tokenHelp[k])
		v, err := readHidden(in)
		if err != nil {
			return err
		}
		switch v {
		case "":
			continue
		case "-":
			v = ""
		}
		if err := storeToken(account, k, v); err != nil {
			return err
		}
	}
	fmt.Printf("\nMachines with account = %q get them on the next agentctl machine sync.\n", account)
	return nil
}

// readHidden reads a line without showing it.
func readHidden(in *bufio.Reader) (string, error) {
	off := exec.Command("stty", "-echo")
	off.Stdin = os.Stdin
	hidden := off.Run() == nil
	line, err := in.ReadString('\n')
	if hidden {
		on := exec.Command("stty", "echo")
		on.Stdin = os.Stdin
		_ = on.Run()
		fmt.Println()
	}
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimSpace(line), nil
}
