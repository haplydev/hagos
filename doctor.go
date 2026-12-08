package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/fleet"
	"github.com/hanse/agentctl/internal/git"
	"github.com/hanse/agentctl/internal/harness"
	"github.com/hanse/agentctl/internal/mux"
	"github.com/hanse/agentctl/internal/phone"
	"github.com/hanse/agentctl/internal/proxy"
	"github.com/hanse/agentctl/internal/usage"
)

// doctor checks everything agentctl relies on and says how to fix what is
// missing. It changes nothing.
type doctorReport struct {
	fails, warns int
}

func (d *doctorReport) section(name string) { fmt.Printf("\n%s\n", name) }
func (d *doctorReport) ok(msg string)       { fmt.Printf("  ✓ %s\n", msg) }
func (d *doctorReport) warn(msg, fix string) {
	d.warns++
	fmt.Printf("  ! %s\n", msg)
	if fix != "" {
		fmt.Printf("    → %s\n", fix)
	}
}
func (d *doctorReport) fail(msg, fix string) {
	d.fails++
	fmt.Printf("  ✗ %s\n", msg)
	if fix != "" {
		fmt.Printf("    → %s\n", fix)
	}
}

// Exported methods satisfy usage.DoctorReporter.
func (d *doctorReport) Section(name string)  { d.section(name) }
func (d *doctorReport) OK(msg string)        { d.ok(msg) }
func (d *doctorReport) Warn(msg, fix string) { d.warn(msg, fix) }
func (d *doctorReport) Fail(msg, fix string) { d.fail(msg, fix) }

func (a *app) doctor() error {
	d := &doctorReport{}
	fmt.Println("agentctl doctor")

	d.section("Tools")
	self, _ := os.Executable()
	if onPath, err := exec.LookPath("agentctl"); err != nil {
		d.warn("agentctl is not on your PATH", "add ~/.local/bin to PATH, or run make install")
	} else if !config.SamePath(onPath, self) {
		d.warn("agentctl on your PATH is "+config.Tilde(onPath)+", not this build ("+config.Tilde(self)+")", "run make install")
	} else {
		d.ok("agentctl " + config.Tilde(self))
	}
	d.checkBackend(a.h)
	d.tool("git", []string{"--version"}, true, "brew install git", "")
	requiredKinds := d.checkHarnesses(a.cfg)
	if d.tool("gh", []string{"--version"}, false, "brew install gh", "needed for ship and gc") {
		if exec.Command("gh", "auth", "status").Run() != nil {
			d.warn("gh is not logged in (ship and gc need it)", "gh auth login")
		}
	}
	mac := runtime.GOOS == "darwin"
	if mac {
		d.tool("fzf", []string{"--version"}, false, "brew install fzf", "for the worktree and repo pickers")
		d.tool("terminal-notifier", []string{"-version"}, false, "brew install terminal-notifier", "so clicking a notification jumps to the agent")
		d.tool("hunk", []string{"--version"}, false, "brew install hunk", "for the diff tab in new worktrees")
	} else {
		d.ok("on Linux: no local names or notifications here (the hub has them)")
		tools := append([]string{"agentctl"}, requiredKinds...)
		if missing, err := shellMisses(tools); err != nil {
			d.warn("could not check what agents' shell finds: "+err.Error(), "check that $SHELL runs and ~/.bashrc does not wait for input")
		} else if len(missing) > 0 {
			d.fail("agents' shell does not find "+strings.Join(missing, ", ")+" (a new interactive shell with only the system PATH, as Herdr starts it)",
				"agentctl machine sync on the hub (it puts ~/.local/bin in ~/.bashrc), or add their folder to PATH in ~/.bashrc")
		} else {
			d.ok("agents' shell finds " + strings.Join(tools, ", "))
		}
	}
	if secrets := readSecrets(); len(secrets) > 0 {
		d.section("Tokens from the hub (" + config.Tilde(secretsPath()) + ")")
		for _, k := range config.SortedKeys(secrets) {
			d.ok(k)
		}
		if secrets["CLAUDE_CODE_OAUTH_TOKEN"] == "" {
			d.warn("no CLAUDE_CODE_OAUTH_TOKEN: Claude asks to log in", "on the hub: agentctl machine tokens <account>, then agentctl machine sync")
		}
		home, _ := os.UserHomeDir()
		for _, rc := range []string{".bashrc", ".zshrc"} {
			if data, err := os.ReadFile(filepath.Join(home, rc)); err == nil && strings.Contains(string(data), secretsRCLine()) {
				d.ok("~/" + rc + " loads them for agents")
			}
		}
	}

	d.section("Config")
	var ignored []string // keys of hub.toml this agentctl skips
	home := filepath.Join(config.ConfigHome(), "config.toml")
	homeText, err := os.ReadFile(home)
	ownSections := config.SectionNames(string(homeText))
	hubText, hubErr := os.ReadFile(filepath.Join(config.ConfigHome(), config.HubConfigFile))
	if hubErr == nil {
		first, _, _ := strings.Cut(string(hubText), "\n")
		d.ok(config.Tilde(filepath.Join(config.ConfigHome(), config.HubConfigFile)) + ": " + config.FirstNonEmpty(strings.TrimPrefix(first, "# agentctl "), "the hub's config"))
		homeText = append(append(homeText, '\n'), hubText...)
	}
	if os.IsNotExist(err) && hubErr != nil {
		d.warn("no "+config.Tilde(home)+" (defaults only)", "agentctl config init, in a repo you use")
	} else if cfg, loadErr := config.Load(&git.Repo{}); loadErr != nil {
		d.fail("config does not load: "+loadErr.Error(), "agentctl config edit")
	} else {
		if !os.IsNotExist(err) {
			d.ok(config.Tilde(home) + " loads")
		}
		ignored = append(ignored, cfg.Ignored...)
		if cfg.OldPushURL != "" {
			d.warn("push_url moved to the ntfy plugin: notifications no longer go there",
				"in "+config.Tilde(home)+": remove push_url, and add these two lines at the end:\n      [plugins.ntfy]\n      "+fmt.Sprintf("topic_url = %q", cfg.OldPushURL))
		}
		if cfg.OldDigest != nil {
			d.warn("[digest] moved to the digest plugin; it still works for now",
				"in "+config.Tilde(home)+": rename [digest] to [plugins.digest] (with both, [plugins.digest] is the one in use)")
		}
		for _, old := range cfg.OldNames {
			d.warn(fmt.Sprintf("%s is the old name of %s; it stops working after 2027-03-01", old, config.OldNames[old]),
				fmt.Sprintf("in %s: rename %s to %s", config.Tilde(home), old, config.OldNames[old]))
		}
	}
	known := map[string]bool{}
	for _, kr := range config.KnownRepos(a.cfg) {
		known[kr.Name] = true
	}
	var notHere []string // repos of the hub's config this machine does not have
	for _, name := range config.SectionNames(string(homeText)) {
		r := &git.Repo{Name: name}
		for _, kr := range config.KnownRepos(a.cfg) {
			if kr.Name == name {
				r.Primary = kr.Path
			}
		}
		if !known[name] {
			if hubErr == nil && !slices.Contains(ownSections, name) {
				notHere = append(notHere, name) // the hub's repo: one line below
				continue
			}
			d.warn(fmt.Sprintf("[repos.%s] is configured, but no repo %s was found in %s", name, name, strings.Join(a.cfg.ReposDirs, ", ")),
				"set path in [repos."+name+"] or repos_dirs")
			continue
		}
		if cfg, err := config.Load(r); err != nil {
			d.fail(fmt.Sprintf("[repos.%s] does not load: %v", name, err), "agentctl config edit")
		} else {
			d.ok(fmt.Sprintf("[repos.%s] → %s", name, config.Tilde(r.Primary)))
			ignored = append(ignored, cfg.Ignored...)
			if a.r == nil || name != a.r.Name {
				d.checkAutonomy(name, cfg) // this repo's comes under "This repo"
			}
		}
	}
	if len(notHere) > 0 {
		d.ok(fmt.Sprintf("%d of the hub's repos are not here (%s): machine add on the hub clones the ones you want", len(notHere), strings.Join(notHere, ", ")))
	}
	if slices.Sort(ignored); len(ignored) > 0 {
		d.warn(ignoredKeys(slices.Compact(ignored)), updateNode)
	}

	d.section("Watch service (notifications, local names)")
	plist := plistPath()
	if !mac {
		d.checkSystemd()
	} else if _, err := os.Stat(plist); err != nil {
		d.warn("not set up to start at login", "agentctl watch --install")
	} else if out, err := exec.Command("plutil", "-extract", "ProgramArguments.0", "raw", plist).Output(); err == nil {
		if bin := strings.TrimSpace(string(out)); !config.SamePath(bin, self) {
			d.warn("the LaunchAgent runs "+config.Tilde(bin)+", not this build", "agentctl watch --install")
		} else {
			d.ok("starts at login (" + watchLabel + ")")
		}
	}
	if watchServiceRunning() {
		d.ok("running")
		if mac {
			d.checkProxy(a.cfg.ProxyPort)
			d.checkHTTPS(a.cfg.HTTPSPort)
		}
	} else if !mac {
		d.fail("not running: no auto reviews, and the hub sees no changes from here", "agentctl watch --install (log: journalctl --user -u "+systemdUnit+")")
	} else {
		d.fail("not running: no notifications, and local names like http://eng-1.myapp.local do not work", "agentctl watch --install (or check ~/Library/Logs/agentctl-watch.log)")
	}

	if mac {
		usage.CheckProxy(d)
	}
	usage.CheckAgyStatusLine(d)
	d.checkLogs(usage.CheckLogs(usage.DefaultSources(), logsChecked))
	d.checkPlugins(a.cfg)

	d.section("Agent skill and extension (destroy, ship, review from inside a worktree)")
	for _, f := range agentFiles() {
		if data, err := os.ReadFile(f.path); err != nil {
			d.warn("not installed at "+config.Tilde(f.path), "start any agent with agentctl, or run make install")
		} else if string(data) != f.text {
			d.warn("out of date at "+config.Tilde(f.path), "start any agent with agentctl, or run make install")
		} else {
			d.ok("installed at " + config.Tilde(f.path))
		}
	}

	d.section("Tailscale (agentctl share)")
	if _, err := exec.LookPath("tailscale"); err != nil {
		d.warn("tailscale not found, so agentctl share does not work", "brew install tailscale, or the Tailscale app")
	} else if name, err := tailnetName(); err != nil {
		d.warn(err.Error(), "")
	} else {
		d.ok("ready: shared worktrees get https://" + name + ":<port>")
		if served := servedPorts(); served[phone.TailPort] {
			d.ok(fmt.Sprintf("phone app: https://%s:%d", name, phone.TailPort))
		} else {
			d.ok("phone app is off (agentctl phone turns it on)")
		}
	}

	if !fleet.IsNode() {
		d.checkFleet(a.cfg)
	}

	if mac {
		d.section("Shell completion")
		comp := filepath.Join(os.Getenv("HOME"), ".local", "share", "zsh", "site-functions", "_agentctl")
		if data, err := os.ReadFile(comp); err != nil {
			d.warn("zsh completion is not installed", "make install, or agentctl completion zsh > <dir in $fpath>/_agentctl")
		} else if string(data) != zshCompletion {
			d.warn("zsh completion is out of date", "make install")
		} else {
			d.ok("zsh completion is current")
		}
	}

	if a.r != nil {
		d.section("This repo: " + a.r.Name)
		d.checkRepo(a.r, a.cfg)
		if _, err := config.Load(a.r); config.IsWorktreeConfigError(err) {
			d.fail("the options of this worktree do not load: "+err.Error(), "fix or delete that file")
		}
	}

	fmt.Println()
	switch {
	case d.fails > 0:
		fmt.Printf("%d problem(s), %d warning(s).\n", d.fails, d.warns)
		return errors.New("some checks failed")
	case d.warns > 0:
		fmt.Printf("All good, %d warning(s).\n", d.warns)
	default:
		fmt.Println("All good.")
	}
	return nil
}

// logsChecked is how many of the newest session logs of each harness doctor
// reads. Some may have no reply yet (a session that just started), but not
// all of them.
const logsChecked = 5

// checkLogs says when a harness's newest session logs no longer parse, so
// an update that changed their format shows here and not as cost $0 and no
// last_reply.
func (d *doctorReport) checkLogs(checks []usage.LogCheck) {
	if len(checks) == 0 {
		return
	}
	d.section("Session logs (cost, last_reply, agentctl usage)")
	for _, c := range checks {
		h, _ := harness.For(c.Tool)
		name := fmt.Sprintf("%s (%s)", h.Name, h.Tier)
		fix := "update agentctl (make install); if it is current, " + h.Name + " changed its log format: open an issue in agentctl"
		if len(c.Parsed) == 0 {
			d.warn(fmt.Sprintf("%s: none of its %d newest logs has replies agentctl can read, so it shows no cost for them", name, c.Logs), fix)
			continue
		}
		reply := hooksFor(h.Kind).reply
		if reply == nil {
			d.ok(fmt.Sprintf("%s: %d of its %d newest logs parse", name, len(c.Parsed), c.Logs))
			continue
		}
		if !slices.ContainsFunc(c.Parsed, func(path string) bool { return readsReply(reply, replyLog(path)) }) {
			d.warn(fmt.Sprintf("%s: its newest logs have cost, but no reply agentctl can read, so info has no last_reply", name), fix)
			continue
		}
		d.ok(fmt.Sprintf("%s: %d of its %d newest logs parse, with replies", name, len(c.Parsed), c.Logs))
	}
}

// readsReply tells whether a log has an answer agentctl can read: to the
// last prompt, or to the first, as a session often ends with a prompt that
// got no answer before it was closed.
func readsReply(reply func(path, sent string) (logTurn, bool), path string) bool {
	turn, ok := reply(path, "")
	if !ok || turn.reply != "" {
		return turn.reply != ""
	}
	// Antigravity puts <USER_REQUEST> on a line before each prompt.
	mark := ""
	for line := range strings.Lines(turn.first) {
		if line = strings.TrimSpace(line); line != "" && (!strings.HasPrefix(line, "<") || !strings.HasSuffix(line, ">")) {
			mark = line
			break
		}
	}
	if mark == "" {
		return false
	}
	turn, ok = reply(path, mark)
	return ok && turn.reply != ""
}

// replyLog is the log that has the reply text for one usage reads cost
// from. Antigravity writes the whole answer to transcript_full.jsonl only.
func replyLog(path string) string {
	if filepath.Base(path) == "transcript.jsonl" {
		if full := filepath.Join(filepath.Dir(path), "transcript_full.jsonl"); fileExists(full) {
			return full
		}
	}
	return path
}

// agent checks the CLI of a harness, by its herdr kind. The repo's config
// may name any program, like ./probe in the checkout, so only harnesses
// agentctl knows are run.
func (d *doctorReport) agent(kind string) {
	if !harness.Has(kind) {
		d.warn(fmt.Sprintf("harness %q is not one agentctl knows (%s), so doctor does not run it", kind, strings.Join(harness.Names(), ", ")),
			"set harness or review_harness to one of them")
		return
	}
	d.tool(kind, []string{"--version"}, true, "install the "+kind+" CLI", "the "+harness.Name(kind)+" harness")
}

// checkHarnesses checks the agent CLIs: the one agents run, the one that
// reviews, and the others that are installed. It gives the ones agents need
// here: the agent, and the reviewer when reviews start by themselves
// (auto_review). Else only agentctl review needs the reviewer: a warning.
func (d *doctorReport) checkHarnesses(cfg config.Config) []string {
	reviewKind := harness.Kind(cfg.ReviewHarness)
	requiredKinds := []string{cfg.Kind()}
	if cfg.AutoReview {
		requiredKinds = uniq(append(requiredKinds, reviewKind))
	}
	shown := slices.Clone(requiredKinds)
	userHome, _ := os.UserHomeDir()
	for _, kind := range requiredKinds {
		d.agent(kind)
		if h, ok := harness.For(kind); ok && h.SkillDir != "" && h.SkillPath(userHome) == "" {
			d.warn(h.Name+" has not been set up yet, so it has no agentctl skill", "run "+h.Kind+" once and log in")
		}
	}
	switch {
	case cfg.ReviewHarness == "" && cfg.Kind() != "codex":
		d.tool("codex", []string{"--version"}, false, "", "reviews use it when installed; review_harness chooses")
	case cfg.ReviewHarness != "" && !slices.Contains(shown, reviewKind):
		d.tool(reviewKind, []string{"--version"}, false, "install the "+reviewKind+" CLI", "agentctl review uses it, as review_harness")
		shown = append(shown, reviewKind)
	}
	// The other harnesses that are installed, so you know you can use them.
	for _, h := range harness.All() {
		if !h.Installed() || slices.Contains(shown, h.Kind) || (h.Kind == "codex" && cfg.ReviewHarness == "") {
			continue
		}
		d.tool(h.Kind, []string{"--version"}, false, "", "use it with --harness "+h.Name)
		if h.SkillDir != "" && h.SkillPath(userHome) == "" {
			d.warn(h.Name+" has not been set up yet, so it has no agentctl skill", "run "+h.Kind+" once and log in")
		}
	}
	return requiredKinds
}

// systemPATH is the PATH a service or a plain `ssh host cmd` gets on Linux:
// what the Herdr server, and so every pane, starts with.
const systemPATH = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// shellMisses says which of tools an agent's shell does not find: a new
// interactive shell (it reads ~/.bashrc) with only the system PATH. Not
// this process's PATH, which may come from a login shell and hide it.
func shellMisses(tools []string) ([]string, error) {
	sh := config.FirstNonEmpty(os.Getenv("SHELL"), "bash")
	home, _ := os.UserHomeDir()
	var script strings.Builder
	for _, t := range tools {
		fmt.Fprintf(&script, "command -v %s >/dev/null 2>&1 || echo agentctl-missing:%s\n", config.ShellQuote(t), t)
	}
	script.WriteString("echo agentctl-shell-ok\n") // it ran to the end
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, sh, "-ic", script.String())
	cmd.Env = []string{"HOME=" + home, "USER=" + os.Getenv("USER"), "SHELL=" + sh, "TERM=dumb", "PATH=" + systemPATH}
	cmd.Stdin = nil
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%s did not finish in 10s", sh)
	}
	if err != nil {
		return nil, fmt.Errorf("%s -ic: %w", sh, err)
	}
	if !strings.Contains(string(out), "agentctl-shell-ok") {
		return nil, fmt.Errorf("%s -ic did not run the check", sh)
	}
	var missing []string
	for line := range strings.Lines(string(out)) {
		if t, ok := strings.CutPrefix(strings.TrimSpace(line), "agentctl-missing:"); ok {
			missing = append(missing, t)
		}
	}
	return missing, nil
}

// tool checks that a command runs and shows its version. Required tools
// fail, optional ones warn.
func (d *doctorReport) tool(name string, versionArgs []string, required bool, fix, why string) bool {
	problem := func(msg string) bool {
		if why != "" {
			msg += " (" + why + ")"
		}
		if required {
			d.fail(msg, fix)
		} else {
			d.warn(msg, fix)
		}
		return false
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return problem(name + " not found")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, versionArgs...).CombinedOutput()
	if err != nil {
		// A broken install, like a Ruby gem's x86-only terminal-notifier on
		// Apple Silicon, is found but does not run.
		return problem(name + " at " + config.Tilde(path) + " does not run")
	}
	version := strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
	d.ok(strings.TrimSpace(name + " " + strings.TrimPrefix(version, name+" ")))
	return true
}

// checkAutonomy warns about the settings of a repo that ask for more than
// its autonomy level allows: they do less than they say.
func (d *doctorReport) checkAutonomy(name string, cfg config.Config) {
	for _, over := range cfg.OverAutonomy() {
		d.warn(name+": "+over, "raise autonomy in [repos."+name+"] of config.toml, or turn the setting off")
	}
	for _, raise := range cfg.AutonomyRaise {
		d.warn(name+": "+raise, "")
	}
	for _, lower := range cfg.PlanGateLower {
		d.warn(name+": plan_gate: "+lower, "")
	}
}

// checkRequiredChecks warns when auto_merge is on for a repo whose default
// branch has no required checks: the watch then does not merge, as nothing
// tells it CI ran (see mergePR). It reads rulesets and branch protection, which gh can read with
// read access to the repo.
func (d *doctorReport) checkRequiredChecks(r *git.Repo) {
	slug := git.RepoSlug(r.Primary)
	if slug == "" {
		return
	}
	branch := defaultBranch(&target{repo: r})
	n, err := requiredChecks(slug, branch)
	switch {
	case err != nil:
		d.warn("auto_merge is on, but doctor could not read the required checks of "+branch+": "+err.Error(), "")
	case n == 0:
		d.warn("auto_merge is on, but "+branch+" has no required checks: agentctl cannot tell that CI ran, so it merges nothing",
			"add required status checks to "+branch+" (Settings → Rules or Branches), or set autonomy = \"pr\"")
	default:
		d.ok(fmt.Sprintf("auto_merge waits for %s on %s", config.Plural(n, "required check"), branch))
	}
}

// requiredChecks counts the status checks a PR into branch must pass, from
// rulesets and classic branch protection; a check both require counts once.
func requiredChecks(slug, branch string) (int, error) {
	path := "repos/" + slug + "/rules/branches/" + branch
	out, err := exec.Command("gh", "api", path, "--jq", `.[] | select(.type == "required_status_checks") | .parameters.required_status_checks[].context`).Output()
	if err != nil {
		return 0, fmt.Errorf("gh api %s: %s", path, git.GHError(err))
	}
	names := lines(string(out))
	path = "repos/" + slug + "/branches/" + branch
	// Rulesets alone are fine; an old GitHub Enterprise may not have this.
	if out, err := exec.Command("gh", "api", path, "--jq", `(.protection.required_status_checks.contexts // [])[], (.protection.required_status_checks.checks // [])[].context`).Output(); err == nil {
		names = append(names, lines(string(out))...)
	}
	slices.Sort(names)
	return len(slices.Compact(names)), nil
}

// lines are the lines of s that are not blank, trimmed.
func lines(s string) []string {
	var out []string
	for l := range strings.Lines(s) {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// checkSystemd checks the watch service on Linux.
func (d *doctorReport) checkSystemd() {
	if _, err := os.Stat(systemdUnitPath()); err != nil {
		d.warn("not set up to start at boot", "agentctl watch --install")
		return
	}
	if out, _ := systemctl("is-enabled", systemdUnit).Output(); strings.TrimSpace(string(out)) != "enabled" {
		d.warn(systemdUnit+" is not enabled", "agentctl watch --install")
	} else {
		d.ok("starts at boot (" + systemdUnit + ")")
	}
	if !lingerOn() {
		d.fail("it stops when you log out, and does not start at boot", "sudo loginctl enable-linger "+os.Getenv("USER"))
	}
}

// checkFleet lists the other machines and whether they answer.
func (d *doctorReport) checkFleet(cfg config.Config) {
	others := fleet.RemoteMachines(cfg)
	if len(others) == 0 {
		return
	}
	d.section("Other machines (agentctl machine list)")
	for _, res := range fleet.EachMachine(others, 10*time.Second, func(ctx context.Context, m fleet.Machine) (*fleet.NodeInfo, error) {
		return fleet.FetchInfo(ctx, m, version)
	}) {
		switch {
		case res.Err != nil:
			d.warn(res.Err.Error(), "agentctl doctor --on "+res.Machine.Name)
		case !res.Val.Watch:
			d.warn(res.Machine.Name+": its watch service is not running", "agentctl machine sync "+res.Machine.Name)
		default:
			d.ok(fmt.Sprintf("%s: agentctl %s, %d agents", res.Machine.Name, res.Val.Version, res.Val.Agents))
		}
	}
	for name := range cfg.Machines {
		if name == "local" || name == fleet.LocalName() {
			continue
		}
		found := false
		for _, m := range others {
			found = found || m.Name == name
		}
		if !found {
			d.warn(fmt.Sprintf("[machines.%s] matches no machine in herdr (renamed?)", name), "herdr machine list; rename the section to match")
		}
	}
}

// doctorAll runs doctor here and on every other machine.
func (a *app) doctorAll() error {
	failed := 0
	for _, m := range fleet.Machines(a.cfg) {
		fmt.Printf("\n━━ %s ━━\n", m.Name)
		if err := m.Run("doctor"); err != nil {
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d machine(s) have problems", failed)
	}
	return nil
}

// checkBackend checks the backend agentctl uses here (the config's, or
// AGENTCTL_BACKEND). Herdr tells more about its server than the others.
func (d *doctorReport) checkBackend(h mux.Mux) {
	if hd, ok := h.(mux.Herdr); ok {
		d.checkHerdr(hd)
		return
	}
	if err := h.Installed(); err != nil {
		d.fail(err.Error(), "")
		return
	}
	if _, err := h.Workspaces(); err != nil {
		d.fail(h.Name()+" does not answer: "+err.Error(), "start "+h.Name())
		return
	}
	d.ok(h.Name() + " answers")
}

func (d *doctorReport) checkHerdr(h mux.Herdr) {
	if h.Installed() != nil {
		d.fail("herdr not found", "https://herdr.dev")
		return
	}
	args := []string{"status"}
	if h.Session != "" {
		args = append([]string{"--session", h.Session}, args...)
	}
	out, _ := exec.Command("herdr", args...).CombinedOutput()
	status := string(out)
	field := func(section, key string) string { return mux.HerdrStatusField(status, section, key) }
	client, server := field("client", "version"), field("server", "version")
	switch {
	case field("server", "status") != "running":
		d.fail("herdr "+client+": the server is not running", "start herdr")
	case field("server", "endpoint_compatible") == "no":
		d.fail("herdr "+client+": the server ("+server+") is not compatible", "restart the herdr server when your agents are done")
	case field("update", "server_binary_stale") == "yes":
		d.warn("herdr "+client+": the server still runs "+server, "restart the herdr server when your agents are done")
	default:
		d.ok("herdr " + client + ", server running")
	}
}

// checkProxy asks the proxy for a name that does not exist: agentctl's own
// 404 page proves it answers on the port.
func (d *doctorReport) checkProxy(port int) {
	req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/", port), nil)
	req.Host = "agentctl-doctor.invalid"
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		d.fail(fmt.Sprintf("the proxy does not answer on port %d", port), "check ~/Library/Logs/agentctl-watch.log (is something else on the port?)")
		return
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	if !bytes.Contains(body, []byte("No worktree called")) {
		d.fail(fmt.Sprintf("something else answers on port %d", port), "stop it, or set proxy_port")
		return
	}
	d.ok(fmt.Sprintf("proxy answers on port %d", port))
	// Names only exist for open worktrees with a web_port; check one if any.
	for line := range bytes.SplitSeq(body, []byte("\n")) {
		_, after, ok := bytes.Cut(line, []byte(`href="http://`))
		if !ok {
			continue
		}
		host := string(after)
		host = host[:strings.IndexAny(host, `"/`)]
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		start := time.Now()
		addrs, err := net.DefaultResolver.LookupHost(ctx, host)
		cancel()
		switch {
		case err != nil || len(addrs) == 0:
			d.fail(host+" does not resolve", "restart the watch service: agentctl watch --install")
		case time.Since(start) > time.Second:
			d.warn(fmt.Sprintf("%s resolves, but slowly (%s)", host, time.Since(start).Round(time.Millisecond)), "restart the watch service: agentctl watch --install")
		default:
			d.ok(host + " resolves")
		}
		return
	}
}

func (d *doctorReport) checkRepo(r *git.Repo, cfg config.Config) {
	if _, err := git.Run(r.Primary, "symbolic-ref", "--quiet", "refs/remotes/origin/HEAD"); err != nil {
		if _, err := git.Run(r.Primary, "remote", "get-url", "origin"); err == nil {
			d.warn("origin's default branch is unknown, so new branches start from HEAD", "git remote set-head origin --auto")
		} else {
			d.warn("no origin remote: new branches start from HEAD, and ship/gc cannot work", "")
		}
	} else {
		d.ok("new branches start from origin/" + defaultBranch(&target{repo: r}))
	}
	if len(cfg.Sources) < 2 {
		d.warn("no config for this repo: only ports in .env files are detected", "agentctl config init")
	}
	d.ok("autonomy: " + cfg.AutonomyLine())
	d.ok("plan_gate: " + cfg.PlanGateLine())
	d.checkAutonomy(r.Name, cfg)
	if cfg.AutoMergeOn() {
		d.checkRequiredChecks(r)
	}
	bases := cfg.Ports
	if !cfg.PortsSet {
		bases = detectPorts(r, cfg)
	}
	if len(bases) == 0 {
		d.warn("no ports to move per worktree: parallel dev servers will clash", "set [ports] in the config")
	} else {
		d.ok(fmt.Sprintf("ports per worktree: %s", strings.Join(config.SortedKeys(bases), ", ")))
	}
	switch {
	case cfg.Dev == "":
		d.warn("no dev command: agentctl dev does not work here", "set dev in the config")
	case cfg.WebPort == "":
		d.warn("no web_port: agentctl dev works, but without a local name", "set web_port in the config")
	default:
		d.ok(fmt.Sprintf("dev: %s, served at %s", cfg.Dev, cfg.WebURL(config.HostName(r.Name, "<name>"))))
	}
	for _, c := range append(append([]string{}, cfg.Prepare...), cfg.Setup...) {
		fields := strings.Fields(c)
		for len(fields) > 0 && strings.Contains(fields[0], "=") {
			fields = fields[1:] // FOO=bar cmd
		}
		if len(fields) == 0 || strings.ContainsAny(fields[0], "()$") {
			continue
		}
		if _, err := exec.LookPath(fields[0]); err != nil && !strings.HasPrefix(fields[0], ".") && !strings.Contains(fields[0], "/") {
			d.fail(fields[0]+" (used in prepare/setup) is not installed", "")
		}
	}
}

func uniq(list []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range list {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// checkHTTPS makes sure the https proxy answers with agentctl's certificate
// and that macOS trusts it.
func (d *doctorReport) checkHTTPS(port int) {
	ca, err := proxy.LoadOrCreateCA()
	if err != nil {
		d.fail("no https: "+err.Error(), "")
		return
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca.Cert)
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", fmt.Sprintf("127.0.0.1:%d", port),
		&tls.Config{RootCAs: pool, ServerName: "agentctl-doctor.local"})
	if err != nil {
		d.fail(fmt.Sprintf("https does not answer on port %d: %v", port, err), "agentctl watch --install (check ~/Library/Logs/agentctl-watch.log)")
		return
	}
	conn.Close()
	d.ok(fmt.Sprintf("https answers on port %d", port))
	if proxy.CATrusted() {
		d.ok("macOS trusts its certificates (Safari, Chrome)")
		if os.Getenv("NODE_EXTRA_CA_CERTS") == "" || os.Getenv("REQUESTS_CA_BUNDLE") == "" {
			d.warn("command line tools (Node, Python, HTTPie) do not trust it yet", "add to your shell profile:\n      "+strings.ReplaceAll(proxy.ShellTrustLines(), "\n", "\n      "))
		}
		if missing := proxy.FirefoxMissingKeychain(); len(missing) > 0 {
			d.warn("Firefox does not trust the macOS keychain in profile(s) "+strings.Join(missing, ", "), "agentctl watch --trust, then restart Firefox")
		}
	} else {
		d.warn("macOS does not trust agentctl's CA yet, so browsers warn on https://…local", "agentctl watch --trust")
	}
}
