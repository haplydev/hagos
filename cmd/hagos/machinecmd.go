package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/devenv"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/phone"
	"github.com/haplydev/hagos/internal/transcripts"
)

const machineUsage = `usage:
  hagos machine list                       the machines and how they are
  hagos machine add <ssh-target> [--label NAME] [--group G] [--account A]
                                              set a machine up (again: repairs it)
  hagos machine invite [--group G] ...     let machines join by themselves (hagos node join
                                              there); invite list, invite revoke <id|all>
  hagos machine sync [name|--all]          push this Hagos, config and tokens
  hagos machine remove <name> [--force] [--purge]
  hagos machine tokens <account> [--show]  store the tokens machines with
                                              this account get
` + machineTestLine

func (a *app) machineCmd(args []string) error {
	if len(args) == 0 {
		return a.machineList()
	}
	switch args[0] {
	case "list", "ls":
		return a.machineList()
	case "add":
		return a.machineAdd(args[1:])
	case "invite":
		return a.machineInvite(args[1:])
	case "sync":
		return a.machineSync(args[1:])
	case "remove", "rm":
		return a.machineRemove(args[1:])
	case "tokens":
		return a.machineTokens(args[1:])
	case "test":
		return a.machineTest(args[1:])
	}
	return errors.New(machineUsage)
}

// machineInfos asks every machine how it is, at most 8 seconds.
func (a *app) machineInfos(cfg config.Config) []fleet.MachineResult[*fleet.NodeInfo] {
	return fleet.EachMachine(fleet.Machines(cfg), 8*time.Second, func(ctx context.Context, m fleet.Machine) (*fleet.NodeInfo, error) {
		if m.Local {
			info := a.nodeInfo()
			return &info, nil
		}
		return fleet.FetchInfo(ctx, m, version)
	})
}

// machineRow is a machine as machine list and the Mac app show it.
func machineRow(res fleet.MachineResult[*fleet.NodeInfo]) phone.MachineRow {
	m := res.Machine
	row := phone.MachineRow{Name: m.Name, Local: m.Local, Member: m.Member, Group: m.Cfg.Group, Account: m.Cfg.Account,
		Status: "online", MaxAgents: m.Cfg.MaxAgents, MaxWorking: m.Cfg.MaxWorking, Repos: []string{}}
	if res.Err != nil {
		row.Status = "offline"
		if strings.Contains(res.Err.Error(), "machine sync") {
			row.Status = "needs sync"
		}
		return row
	}
	info := res.Val
	row.Via, row.Agents, row.Working = info.Via, info.Agents, info.Working
	row.Load, row.CPUs, row.Version = info.Load, info.CPUs, info.Version
	for _, r := range info.Repos {
		row.Repos = append(row.Repos, r.Name)
	}
	if !m.Local && !info.Watch {
		row.Status = "no watch"
	}
	return row
}

// machineRows are all machines, for the Mac app. The watch service runs
// for days, so it reads the config again: machines added or removed since
// it started count.
func (a *app) machineRows() []phone.MachineRow {
	cfg := a.cfg
	if fresh, err := config.Load(&git.Repo{}); err == nil {
		cfg = fresh
	} else {
		fmt.Fprintf(os.Stderr, "machines for the Mac app: the config from the start, as it does not load now: %v\n", err)
	}
	var rows []phone.MachineRow
	for _, res := range a.machineInfos(cfg) {
		rows = append(rows, machineRow(res))
	}
	return rows
}

func (a *app) machineList() error {
	results := a.machineInfos(a.cfg)
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	// VIA is how this hub asks the machine: its node API, or ssh.
	fmt.Fprintln(tw, "NAME\tGROUP\tACCOUNT\tSTATUS\tVIA\tAGENTS\tLOAD\tVERSION\tREPOS")
	for _, res := range results {
		row := machineRow(res)
		name := row.Name
		if row.Local {
			name += " (this)"
		}
		if row.Member {
			name += " (joined)"
		}
		via, agents, load, ver, repos := "-", "-", "-", "-", "-"
		if res.Err == nil {
			via = config.OrDash(row.Via)
			agents = fmt.Sprint(row.Agents)
			if row.MaxAgents > 0 {
				agents += fmt.Sprintf("/%d", row.MaxAgents)
			}
			if row.MaxWorking > 0 {
				agents += fmt.Sprintf(" (%d/%d working)", row.Working, row.MaxWorking)
			}
			load = fmt.Sprintf("%.1f/%d", row.Load, row.CPUs)
			ver = row.Version
			repos = truncate(strings.Join(row.Repos, " "), 40)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", name, config.OrDash(row.Group), config.OrDash(row.Account), row.Status, via, agents, load, ver, config.OrDash(repos))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, res := range results {
		if res.Err != nil {
			fmt.Printf("\n! %v", res.Err)
		} else if via, why := res.Machine.APIStatus(); via == "ssh" && why != "" && res.Val.API != "" {
			fmt.Printf("\n! %s: node API: %s (ssh until it answers again)", res.Machine.Name, why)
		}
	}
	if len(results) == 1 {
		fmt.Println("\nNo other machines yet. Add one with: hagos machine add <ssh-target>, or let them join: hagos machine invite")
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
		return errors.New("hagos machine add asks before it installs anything: run it in a terminal")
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
		if a.cfg, err = config.Load(orEmpty(a.r)); err != nil {
			return err
		}
		m.Cfg = a.cfg.Machines[m.Name]
		step("[machines.%s] in %s", m.Name, config.Tilde(filepath.Join(config.ConfigHome(), "config.toml")))
	}

	// 2. Hagos.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	uname, err := m.Sh(ctx, nil, "uname -sm")
	cancel()
	if err != nil {
		return err
	}
	goos, goarch := fleet.GoPlatform(string(uname))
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
	info, err := fleet.FetchInfo(ctx, m, version)
	cancel()
	if err != nil {
		return err
	}
	if a.cfg.Kind() == "agy" {
		if !info.Has("agy") {
			fmt.Printf("! Antigravity (agy) is not installed on %s. Install it there and run `agy` once to log in.\n", m.Name)
		} else {
			step("agy is installed")
		}
	} else if !info.Has("claude") {
		if config.Confirm("Claude Code is not installed on " + m.Name + ". Install it (claude.ai/install.sh)?") {
			if err := m.ShTTY("curl -fsSL https://claude.ai/install.sh | bash"); err != nil {
				return err
			}
			step("claude installed")
		}
	} else {
		step("claude is installed")
	}
	if !info.Has("gh") {
		fmt.Printf("! gh is not installed on %s (ship and push need it): install it from GitHub's apt repo, as Ubuntu's own is too old (https://github.com/cli/cli/blob/trunk/docs/install_linux.md#debian), or see examples/cloud-init.yaml\n", m.Name)
	}

	// 5. repos.
	if err := a.cloneMissing(m, info); err != nil {
		return err
	}

	// 6. a last look.
	fmt.Printf("\nChecking %s:\n", m.Name)
	if err := m.Run("doctor"); err != nil {
		fmt.Printf("\nFix the problems above, then run hagos machine add %s again.\n", m.Name)
		return nil
	}
	fmt.Printf("\n%s is ready. Start work there with: hagos --on %s ENG-123\n", m.Name, m.Name)
	return nil
}

func orEmpty(r *git.Repo) *git.Repo {
	if r == nil {
		return &git.Repo{}
	}
	return r
}

// herdrMachine finds target among herdr's saved machines, or adds it with
// herdr machine add (which installs herdr there, asking first).
func (a *app) herdrMachine(opt addOptions) (fleet.Machine, error) {
	find := func() (fleet.Machine, bool) {
		hms, _ := fleet.HerdrMachines()
		for _, hm := range hms {
			if hm.Target == opt.target || hm.Label == opt.target || (opt.label != "" && hm.Label == opt.label) {
				return fleet.Machine{Name: hm.Label, ID: hm.ID, Target: hm.Target, Session: hm.Session, Cfg: a.cfg.Machines[hm.Label]}, true
			}
		}
		return fleet.Machine{}, false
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
		return fleet.Machine{}, fmt.Errorf("herdr machine add failed: %w", err)
	}
	if m, ok := find(); ok {
		return m, nil
	}
	return fleet.Machine{}, errors.New("herdr machine add did not save the machine")
}

// distDir holds Hagos built for other machines (make install).
func distDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "share", "hagos", "dist")
}

// distDirs are where binaryFor looks, in order: dist next to this binary,
// where a release (the Homebrew cask) has the builds of the same version,
// then make install's.
func distDirs() []string {
	var dirs []string
	if self, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(self); err == nil {
			dirs = append(dirs, filepath.Join(filepath.Dir(real), "dist"))
		}
	}
	return append(dirs, distDir())
}

func binaryFor(goos, goarch string) (string, error) {
	if goos == runtime.GOOS && goarch == runtime.GOARCH {
		return os.Executable()
	}
	for _, dir := range distDirs() {
		p := filepath.Join(dir, "hagos-"+goos+"-"+goarch)
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("no Hagos built for %s/%s: the Homebrew cask has them; from source, run make install in the Hagos repo (it builds them into %s)", goos, goarch, config.Tilde(distDir()))
}

// pushBinary puts this Hagos on m, unless m has it already. It never
// goes back to an older build (another hub synced a newer one) unless
// force. The new file only replaces the old one when it arrived whole and
// runs there.
func pushBinary(m fleet.Machine, goos, goarch string, force bool) (string, error) {
	bin, err := binaryFor(goos, goarch)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	out, _ := m.Sh(ctx, nil, `"$HOME/.local/bin/hagos" node version 2>/dev/null`)
	cancel()
	cur := strings.TrimSpace(string(out))
	switch {
	case cur == version && !strings.HasSuffix(version, "-dirty"):
		return "Hagos " + version + " is there already", nil
	case !force && fleet.OlderBuild(version, cur):
		return "", fmt.Errorf("%s runs Hagos %s, newer than this one (%s); another hub synced it. Update here (brew upgrade hagos, or git pull and make install), or: hagos machine sync %s --force",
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
	_, err = m.Sh(ctx, f, fmt.Sprintf(`mkdir -p "$HOME/.local/bin" && t=$(mktemp "$HOME/.local/bin/.hagos.XXXXXX") || exit 1
if cat > "$t" && [ "$(wc -c < "$t" | tr -d ' ')" -eq %d ] && chmod 755 "$t" && "$t" node version >/dev/null; then
	mv -f "$t" "$HOME/.local/bin/hagos"
else
	rm -f "$t"; echo "the copy did not arrive whole, or does not run there" >&2; exit 1
fi`, info.Size()))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Hagos %s → ~/.local/bin/hagos (%s/%s)", version, goos, goarch), nil
}

const hubStamp = "# Hagos hub config from "

// hubConfigFor is this hub's config for m: stamped with where it came from,
// without what only the hub uses (plugins, github_app, voice, pools, repo_routes, api_listen), and without
// the [repos.<name>] sections m does not take (a work repo's setup has no
// business on a personal machine). A repo whose config does not load is
// left out too: nobody can tell whether m takes it. The repo files go along
// as [repos.<name>] sections. It is made from the parsed config
// (config.ExportText), so no way of writing the TOML lets more through.
func (a *app) hubConfigFor(m fleet.Machine) (string, error) {
	if _, err := os.Stat(filepath.Join(config.ConfigHome(), "config.toml")); err != nil {
		return "", err
	}
	data, err := config.HomeText()
	if err != nil {
		return "", err
	}
	text, err := config.ExportText(data, func(name string) bool {
		cfg, err := config.Load(&git.Repo{Name: name})
		return err == nil && fleet.Accepts(m, name, cfg) == ""
	})
	if err != nil {
		return "", fmt.Errorf("the config for %s: %w", m.Name, err)
	}
	return fmt.Sprintf("%s%s, Hagos %s, %s\n# Written by hagos machine sync. Change config.toml on that machine instead.\n\n%s",
		hubStamp, fleet.LocalName(), version, time.Now().Format(time.RFC3339), text), nil
}

// hubIdentity is what a machine gets from the hub besides config: its name
// in the fleet, your git identity, and your global agent instructions.
type hubIdentity struct {
	Name string `json:"name"`
	// The hub, which may use the machine's node API: its name, and its
	// node on the tailnet ("" when Tailscale does not answer here).
	Hub         string `json:"hub,omitempty"`
	TailscaleID string `json:"tailscale_id,omitempty"`
	GitName     string `json:"git_name,omitempty"`
	GitEmail    string `json:"git_email,omitempty"`
	ClaudeMD    string `json:"claude_md,omitempty"`
	GeminiMD    string `json:"gemini_md,omitempty"`
	AgentsMD    string `json:"agents_md,omitempty"`
	// Pool is the pool that made the machine, so its agents know they may
	// install what they miss; "" for a machine you added.
	Pool string `json:"pool,omitempty"`
}

func identityFor(m fleet.Machine) hubIdentity {
	id := hubIdentity{Name: m.Name, Hub: fleet.LocalName(), Pool: m.Pool}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	id.TailscaleID, _ = fleet.TailscaleID(ctx)
	cancel()
	id.GitName, _ = git.Run(".", "config", "--global", "user.name")
	id.GitEmail, _ = git.Run(".", "config", "--global", "user.email")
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
func (a *app) syncMachine(m fleet.Machine) error {
	step := func(format string, args ...any) { fmt.Printf("✓ "+format+"\n", args...) }
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if text, err := a.hubConfigFor(m); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	} else if err == nil {
		out, err := m.Output(ctx, strings.NewReader(text), "node", "put-config")
		if err != nil {
			return err
		}
		if prev := strings.TrimSpace(string(out)); strings.HasPrefix(prev, hubStamp) {
			if from, _, _ := strings.Cut(strings.TrimPrefix(prev, hubStamp), ","); from != fleet.LocalName() {
				fmt.Printf("! %s had the config of %s; it now has this one. The last hub to sync wins.\n", m.Name, from)
			}
		}
		step("this config → ~/.config/hagos/hub.toml")
	}
	// All the tokens this hub gives m, also none: the node removes the ones
	// it gave before and gives no more (another account, or none).
	// A read that fails sends nothing: an empty set would remove them all.
	var tokens map[string]string
	var tokensErr error
	if acct := m.Cfg.Account; acct != "" {
		if tokens, tokensErr = loadTokens(acct); tokensErr != nil {
			fmt.Printf("! %v; %s keeps the tokens it has. Sync again when it reads.\n", tokensErr, m.Name)
		} else if len(tokens) == 0 {
			fmt.Printf("! no tokens stored for account %q. Store them with: hagos machine tokens %s\n", acct, acct)
		}
	} else {
		fmt.Printf("! %s has no account, so it gets no tokens. Set one: hagos machine add %s --account personal\n", m.Name, m.Name)
	}
	if tokensErr == nil {
		var in strings.Builder
		for _, k := range config.SortedKeys(tokens) {
			fmt.Fprintf(&in, "%s=%s\n", k, tokens[k])
		}
		if _, err := m.Output(ctx, strings.NewReader(in.String()), "node", "secrets", "--from", fleet.LocalName()); err != nil {
			return err
		}
		if len(tokens) > 0 {
			step("tokens of %s: %s", m.Cfg.Account, strings.Join(config.SortedKeys(tokens), ", "))
		}
	}
	id := identityFor(m)
	idJSON, _ := json.Marshal(id)
	out, err := m.Output(ctx, strings.NewReader(string(idJSON)), "node", "setup")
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
	if id.TailscaleID == "" {
		fmt.Printf("! Tailscale does not answer here, so %s does not know this hub: it uses ssh. Start Tailscale and run hagos machine sync %s\n", m.Name, m.Name)
		return nil
	}
	if addr, err := probeAPI(m); err != nil {
		fmt.Printf("! node API: %v\n  This hub uses ssh for %s. Does the Tailscale ACL let this machine reach tcp port %d there?\n", err, m.Name, fleet.APIPort)
	} else if m.Tunnel {
		step("node API over its tunnel")
	} else {
		step("node API at %s", addr)
	}
	return nil
}

// probeAPI waits for the node API of m, which the watch service there
// serves once it has started again (node setup restarts it).
func probeAPI(m fleet.Machine) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for {
		// node info says where the API is (or that m has none).
		info, err := fleet.FetchInfo(ctx, m, version)
		if err != nil {
			return "", err
		}
		if info.API == "" {
			if !info.Watch {
				return "", errors.New("the watch service does not run there")
			}
			return "", errors.New("no tailnet address there (tailscale ip -4)")
		}
		addr, err := fleet.ProbeAPI(ctx, m)
		if refused := (*fleet.RefusedError)(nil); err == nil || errors.As(err, &refused) {
			return addr, err
		}
		select {
		case <-ctx.Done():
			return "", err
		case <-time.After(2 * time.Second):
		}
	}
}

// cloneMissing offers to clone the repos this machine has (that m takes)
// and m does not.
func (a *app) cloneMissing(m fleet.Machine, info *fleet.NodeInfo) error {
	var missing []config.KnownRepo
	for _, kr := range config.WorkRepos(a.cfg) {
		if info.HasRepo(kr.Name) {
			continue
		}
		cfg, err := config.Load(&git.Repo{Primary: kr.Path, Name: kr.Name})
		if err != nil || fleet.Accepts(m, kr.Name, cfg) != "" {
			continue
		}
		if _, err := git.Run(kr.Path, "remote", "get-url", "origin"); err != nil {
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
	picked := fleet.PickNumbers(strings.TrimSpace(line), len(missing))
	for _, i := range picked {
		kr := missing[i]
		origin, _ := git.Run(kr.Path, "remote", "get-url", "origin")
		if err := m.Run("node", "clone", origin, fleet.CloneTarget(kr.Path)); err != nil {
			return err
		}
		fmt.Printf("✓ cloned %s\n", kr.Name)
	}
	return nil
}

// removeMachineConfig takes [machines.<name>] out of the home config.
func removeMachineConfig(name string) error {
	unlock, err := config.LockHome()
	if err != nil {
		return err
	}
	defer unlock()
	path := filepath.Join(config.ConfigHome(), "config.toml")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if text := config.RemoveTable(string(data), "machines."+config.TOMLKey(name)); text != string(data) {
		return config.WriteTOML(path, text)
	}
	return nil
}

// saveMachineConfig writes group and account into [machines.<name>] of the
// home config, keeping the rest of the file as it is.
func saveMachineConfig(name string, set map[string]string) error {
	unlock, err := config.LockHome()
	if err != nil {
		return err
	}
	defer unlock()
	path := filepath.Join(config.ConfigHome(), "config.toml")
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
	fmt.Fprintf(&b, "[machines.%s]\n", config.TOMLKey(name))
	for _, k := range config.SortedKeys(cfg) {
		fmt.Fprintf(&b, "%s = %s\n", k, tomlValue(cfg[k]))
	}
	if err := os.MkdirAll(config.ConfigHome(), 0o755); err != nil {
		return err
	}
	return config.WriteTOML(path, config.ReplaceTable(text, "machines."+config.TOMLKey(name), b.String()))
}

// tomlValue writes one value the way TOML does.
func tomlValue(v any) string {
	if s, ok := v.(string); ok {
		return config.TOMLString(s)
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
	var ms []fleet.Machine
	switch {
	case len(args) == 0 || (len(args) == 1 && args[0] == "--all"):
		ms = fleet.RemoteMachines(a.cfg)
	case len(args) == 1:
		m, err := fleet.FindMachine(a.cfg, args[0])
		if err != nil {
			return err
		}
		ms = []fleet.Machine{m}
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
			uname, err := m.Sh(ctx, nil, "uname -sm")
			cancel()
			if err != nil {
				return err
			}
			goos, goarch := fleet.GoPlatform(string(uname))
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
	m, err := fleet.FindMachine(a.cfg, name)
	if err != nil {
		return err
	}
	if m.Local {
		return errors.New("that is this machine")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	out, err := m.Output(ctx, nil, "node", "lost-work")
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
				return fmt.Errorf("%s has work that exists nowhere else:\n  %s\nPush it (hagos ship <name>@%s), or run again with --force",
					m.Name, strings.Join(lines, "\n  "), m.Name)
			}
			fmt.Printf("! removing %s with work that exists nowhere else:\n  %s\n", m.Name, strings.Join(lines, "\n  "))
		}
	}
	// Its agents' session logs, before the machine (and maybe the VM) goes.
	// You wait for it, so it has a shorter limit than the watch's fetch;
	// the watch fetched up to 10 minutes ago, so mostly only what came since.
	fmt.Printf("Fetching the transcripts of %s (at most %s; Ctrl-C, then --force, to skip)...\n", m.Name, config.ShortDuration(transcriptRemoveTime))
	ctx, cancel = context.WithTimeout(context.Background(), transcriptRemoveTime)
	st, err := pullMachineTranscripts(ctx, m)
	cancel()
	if err == nil {
		err = st.Err()
	}
	switch {
	case errors.Is(err, fleet.ErrNoAPI) || errors.Is(err, transcripts.ErrNotServed):
		fmt.Printf("! no transcripts fetched from %s: %v\n", m.Name, err)
	case err != nil && !force:
		return fmt.Errorf("could not fetch the transcripts of %s: %v\nRun again to try again, or with --force to remove it anyway", m.Name, err)
	case err != nil:
		fmt.Printf("! removing %s without all its transcripts: %v\n", m.Name, err)
	case st.Files > 0:
		fmt.Printf("Fetched %s (%s) of its transcripts into %s\n", config.Plural(st.Files, "log"), formatBytes(st.Bytes), config.Tilde(transcripts.MachineDir(m.Name)))
	}
	if purge {
		if err := m.Run("node", "uninstall"); err != nil {
			fmt.Printf("! %v\n", err)
		}
	}
	if m.Member {
		// It joined by itself: no config section, only the hub's note of
		// it (removing that also removes the Herdr machine saved for it).
		if _, err := fleet.RemoveMember(m.Name); err != nil {
			return err
		}
		fmt.Printf("Removed %s from the fleet.", m.Name)
		if !purge {
			fmt.Print(" Its agents keep running there, and it can join again with an invite; --purge also stops its watch service and removes its tokens.")
		}
		fmt.Println()
		return nil
	}
	if m.ID == "" {
		hms, _ := fleet.HerdrMachines()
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
	_ = os.Remove(fleet.RowsCachePath(m.Name))
	if err := removeMachineConfig(m.Name); err != nil {
		fmt.Printf("! %v\n", err)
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
	return filepath.Join(config.ConfigHome(), "accounts", config.Slugify(account, 40)+".env")
}

func keychainService(account string) string { return "Hagos account " + account }

// oldKeychainService is keychainService from before the rename: tokens
// stored then are read from there until they are set again.
func oldKeychainService(account string) string { return "agentctl account " + account }

// loadTokens reads the tokens stored for account. Only a token that is not
// there counts as none: a keychain that is locked or says no is an error,
// so callers do not take it for "no tokens" and remove them on members.
func loadTokens(account string) (map[string]string, error) {
	if runtime.GOOS != "darwin" {
		return loadTokensFile(account, tokensFile(account))
	}
	out := map[string]string{}
	for _, k := range secretNames {
		for _, service := range []string{keychainService(account), oldKeychainService(account)} {
			v, err := exec.Command("security", "find-generic-password", "-s", service, "-a", k, "-w").Output()
			if err == nil {
				if v := strings.TrimSpace(string(v)); v != "" {
					out[k] = v
					break
				}
				continue
			}
			// security says 44 for "could not be found"; anything else
			// (locked, denied, not there to run) is no answer.
			if ee, ok := errors.AsType[*exec.ExitError](err); !ok || ee.ExitCode() != keychainNotFound {
				return nil, fmt.Errorf("the keychain did not give the tokens of %s (%w); unlock it, or run hagos machine tokens %s --show", account, err, account)
			}
		}
	}
	return out, nil
}

// loadTokensFile reads the tokens of account from path, where they are
// kept off macOS. A file that is there but cannot be read is an error, not
// "no tokens".
func loadTokensFile(account, path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("the tokens of %s: %w", account, err)
	}
	return devenv.ParseEnv(data), nil
}

// keychainNotFound is the exit status of security find-generic-password
// when there is no such item (errSecItemNotFound).
const keychainNotFound = 44

func storeToken(account, name, value string) error {
	if runtime.GOOS != "darwin" {
		cur := devenv.ReadEnv(tokensFile(account))
		if value == "" {
			delete(cur, name)
		} else {
			cur[name] = value
		}
		var b strings.Builder
		for _, k := range config.SortedKeys(cur) {
			fmt.Fprintf(&b, "%s=%s\n", k, cur[k])
		}
		if err := os.MkdirAll(filepath.Dir(tokensFile(account)), 0o700); err != nil {
			return err
		}
		return os.WriteFile(tokensFile(account), []byte(b.String()), 0o600)
	}
	// The old name's token goes when this one is set or removed, or it
	// would be read again. Only after a new one is stored, so a failed
	// store loses nothing.
	deleteOld := func() {
		_ = exec.Command("security", "delete-generic-password", "-s", oldKeychainService(account), "-a", name).Run()
	}
	if value == "" {
		_ = exec.Command("security", "delete-generic-password", "-s", keychainService(account), "-a", name).Run()
		deleteOld()
		return nil
	}
	// Through security's own prompt reader, so the token is never in a
	// command line.
	cmd := exec.Command("security", "-i")
	cmd.Stdin = strings.NewReader(fmt.Sprintf("add-generic-password -U -s %s -a %s -w %s\n",
		config.ShellQuote(keychainService(account)), config.ShellQuote(name), config.ShellQuote(value)))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("keychain: %v: %s", err, strings.TrimSpace(string(out)))
	}
	deleteOld()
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
	cur, err := loadTokens(account)
	if err != nil {
		return err
	}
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
		return errors.New("hagos machine tokens asks for the tokens: run it in a terminal")
	}
	where := "your login keychain"
	if runtime.GOOS != "darwin" {
		where = config.Tilde(tokensFile(account))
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
	fmt.Printf("\nMachines with account = %q get them on the next hagos machine sync.\n", account)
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
