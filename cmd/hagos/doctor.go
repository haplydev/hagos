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

	"github.com/haplydev/hagos/internal/cdp"
	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/devenv"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/harness"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/phone"
	"github.com/haplydev/hagos/internal/proxy"
	"github.com/haplydev/hagos/internal/usage"
	"github.com/haplydev/hagos/internal/voice"
)

// doctor checks everything Hagos relies on and says how to fix what is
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

// updateHint says how to get a new Hagos, from Homebrew or the checkout.
const updateHint = "brew upgrade hagos, or make install in the Hagos checkout"

// completionPath is where the zsh completion of this hagos is: in
// share/zsh/site-functions next to its bin folder, so Homebrew's for brew,
// else make install's in ~/.local/share.
func completionPath() string {
	home, _ := os.UserHomeDir()
	local := filepath.Join(home, ".local", "share", "zsh", "site-functions", "_hagos")
	if self, err := config.SelfPath(); err == nil {
		if p := filepath.Join(filepath.Dir(filepath.Dir(self)), "share", "zsh", "site-functions", "_hagos"); fileExists(p) {
			return p
		}
	}
	return local
}

func (a *app) doctor() error {
	d := &doctorReport{}
	fmt.Println("hagos doctor")

	d.section("Tools")
	self, _ := os.Executable()
	if onPath, err := exec.LookPath("hagos"); err != nil {
		d.warn("hagos is not on your PATH", "brew install haplydev/tap/hagos, or make install in the Hagos checkout and add ~/.local/bin to PATH")
	} else if !config.SamePath(onPath, self) {
		d.warn("hagos on your PATH is "+config.Tilde(onPath)+", not this build ("+config.Tilde(self)+")", "run the one on your PATH; with Hagos from both Homebrew and make install, remove one (brew uninstall hagos, or rm ~/.local/bin/hagos)")
	} else {
		d.ok("hagos " + config.Tilde(self))
	}
	if home, _ := os.UserHomeDir(); runtime.GOOS == "darwin" {
		for _, label := range []string{oldWatchLabel, oldUsageLabel} {
			if p := filepath.Join(home, "Library", "LaunchAgents", label+".plist"); fileExists(p) {
				d.warn(config.Tilde(p)+" is from before Hagos", "make install moves it (hagos __migrate)")
			}
		}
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
		tools := append([]string{"hagos"}, requiredKinds...)
		if missing, err := shellMisses(tools); err != nil {
			d.warn("could not check what agents' shell finds: "+err.Error(), "check that $SHELL runs and ~/.bashrc does not wait for input")
		} else if len(missing) > 0 {
			d.fail("agents' shell does not find "+strings.Join(missing, ", ")+" (a new interactive shell with only the system PATH, as Herdr starts it)",
				"hagos machine sync on the hub (it puts ~/.local/bin in ~/.bashrc), or add their folder to PATH in ~/.bashrc")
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
			d.warn("no CLAUDE_CODE_OAUTH_TOKEN: Claude asks to log in", "on the hub: hagos machine tokens <account>, then hagos machine sync")
		}
		home, _ := os.UserHomeDir()
		for _, rc := range []string{".bashrc", ".zshrc"} {
			if data, err := os.ReadFile(filepath.Join(home, rc)); err == nil && strings.Contains(string(data), secretsRCLine()) {
				d.ok("~/" + rc + " loads them for agents")
			}
		}
	}

	d.section("Config")
	var ignored []string // keys of hub.toml this Hagos skips
	home := filepath.Join(config.ConfigHome(), "config.toml")
	_, err := os.Stat(home)
	all, _ := config.HomeText()
	homeText := []byte(all)
	ownSections := config.SectionNames(all)
	repoFiles := config.RepoFileNames()
	hubText, hubErr := os.ReadFile(filepath.Join(config.ConfigHome(), config.HubConfigFile))
	if hubErr == nil {
		first, _, _ := strings.Cut(string(hubText), "\n")
		d.ok(config.Tilde(filepath.Join(config.ConfigHome(), config.HubConfigFile)) + ": " + config.FirstNonEmpty(strings.TrimPrefix(first, "# Hagos "), "the hub's config"))
		homeText = append(append(homeText, '\n'), hubText...)
	}
	if os.IsNotExist(err) && len(repoFiles) == 0 && hubErr != nil {
		d.warn("no "+config.Tilde(home)+" (defaults only)", "hagos config init, in a repo you use")
	} else if cfg, loadErr := config.Load(&git.Repo{}); loadErr != nil {
		d.fail("config does not load: "+loadErr.Error(), "hagos config edit")
	} else {
		if !os.IsNotExist(err) {
			d.ok(config.Tilde(home) + " loads")
		}
		ignored = append(ignored, cfg.Ignored...)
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
			where := "[repos." + name + "]"
			if slices.Contains(repoFiles, name) {
				where = config.Tilde(config.RepoFile(name))
			}
			d.warn(fmt.Sprintf("%s is configured, but no repo %s was found in %s", where, name, strings.Join(a.cfg.ReposDirs, ", ")),
				"set path in "+where+" or repos_dirs")
			continue
		}
		if cfg, err := config.Load(r); err != nil {
			d.fail(fmt.Sprintf("[repos.%s] does not load: %v", name, err), "hagos config edit")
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
		d.warn("not set up to start at login", "hagos watch --install")
	} else if out, err := exec.Command("plutil", "-extract", "ProgramArguments.0", "raw", plist).Output(); err == nil {
		if bin := strings.TrimSpace(string(out)); !config.SamePath(bin, self) {
			d.warn("the LaunchAgent runs "+config.Tilde(bin)+", not this build", "hagos watch --install")
		} else if stable := config.StablePath(bin); stable != bin {
			d.warn("the LaunchAgent runs "+config.Tilde(bin)+", which the next brew upgrade removes", "hagos watch --install (it runs "+config.Tilde(stable)+" then)")
		} else {
			d.ok("starts at login (" + watchLabel + ")")
		}
	}
	if watchServiceRunning() {
		d.ok("running")
		if mac {
			d.checkProxy(a.cfg.ProxyPort)
			d.checkHTTPS(a.cfg.HTTPSPort)
			d.checkPickChrome()
		}
	} else if !mac {
		d.fail("not running: no auto reviews, and the hub sees no changes from here", "hagos watch --install (log: journalctl --user -u "+systemdUnit+")")
	} else {
		d.fail("not running: no notifications, and local names like http://eng-1.myapp.local do not work", "hagos watch --install (or check hagos logs)")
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
			d.warn("not installed at "+config.Tilde(f.path), "start any agent with Hagos, or run hagos setup")
		} else if string(data) != f.text {
			d.warn("out of date at "+config.Tilde(f.path), "start any agent with Hagos, or run hagos setup")
		} else {
			d.ok("installed at " + config.Tilde(f.path))
		}
	}

	d.section("iOS notifications (hagos phone apns)")
	topics := phone.APNSTopics(func(env string, err error) {
		d.warn("APNs "+env+": "+err.Error(), "reinstall the signing key with hagos phone apns (see hagos phone apns --help)")
	})
	for _, env := range config.SortedKeys(topics) {
		d.ok("APNs " + env + ": " + topics[env])
	}
	if len(topics) == 0 {
		d.ok("no active APNs signing key")
	}
	if err := phone.CheckAPNSDevices(); err != nil {
		d.warn(err.Error(), "check the Hagos version and the hub’s apns.json before registering again")
	}

	d.section("Calls with Hagos (hagos phone voice)")
	if cfg, err := config.Load(nil); err != nil {
		d.warn("not checked, as the config does not load", "")
	} else if err := checkVoice(cfg.Voice); errors.Is(err, voice.ErrNoKey) {
		d.ok("off (hagos phone voice key turns them on)")
	} else if err != nil {
		d.warn(err.Error(), "see hagos phone voice, and [voice] in the config")
	} else {
		d.ok("the key and the models work")
	}

	d.section("Tailscale (hagos share)")
	if _, err := exec.LookPath("tailscale"); err != nil {
		d.warn("tailscale not found, so hagos share does not work", "brew install tailscale, or the Tailscale app")
	} else if name, err := tailnetName(); err != nil {
		d.warn(err.Error(), "")
	} else {
		d.ok("ready: shared worktrees get https://" + name + ":<port>")
		if target := phoneServeTarget(name); target == "" {
			d.ok("phone app is off (hagos phone turns it on)")
		} else if key, _ := phone.ReadPathKey(); key == "" || target != phoneTarget(key) {
			d.warn("phone app: tailscale serve does not send it to the watch service with its key, so it does not answer", "hagos phone")
		} else {
			d.ok(fmt.Sprintf("phone app: https://%s:%d", name, phone.TailPort))
		}
	}

	if !fleet.IsNode() {
		d.checkFleet(a.cfg)
	}

	if mac {
		d.section("Shell completion")
		comp := completionPath()
		if data, err := os.ReadFile(comp); err != nil {
			d.warn("zsh completion is not installed at "+config.Tilde(comp), updateHint+", or hagos completion zsh > <dir in $fpath>/_hagos")
		} else if string(data) != zshCompletion {
			d.warn("zsh completion is out of date at "+config.Tilde(comp), updateHint)
		} else {
			d.ok("zsh completion is current")
		}
	}

	if a.r != nil {
		d.section("This repo: " + a.r.Name)
		d.checkRepo(a.r, a.cfg)
		d.checkRepoConfigNames(a.r.Primary)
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
	d.section("Session logs (cost, last_reply, hagos usage)")
	for _, c := range checks {
		h, _ := harness.For(c.Tool)
		name := fmt.Sprintf("%s (%s)", h.Name, h.Tier)
		fix := "update Hagos (" + updateHint + "); if it is current, " + h.Name + " changed its log format: open an issue in Hagos"
		if len(c.Parsed) == 0 {
			d.warn(fmt.Sprintf("%s: none of its %d newest logs has replies Hagos can read, so it shows no cost for them", name, c.Logs), fix)
			continue
		}
		reply := hooksFor(h.Kind).reply
		if reply == nil {
			d.ok(fmt.Sprintf("%s: %d of its %d newest logs parse", name, len(c.Parsed), c.Logs))
			continue
		}
		if !slices.ContainsFunc(c.Parsed, func(path string) bool { return readsReply(reply, replyLog(path)) }) {
			d.warn(fmt.Sprintf("%s: its newest logs have cost, but no reply Hagos can read, so info has no last_reply", name), fix)
			continue
		}
		d.ok(fmt.Sprintf("%s: %d of its %d newest logs parse, with replies", name, len(c.Parsed), c.Logs))
	}
}

// readsReply tells whether a log has an answer Hagos can read: to the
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
// Hagos knows are run.
func (d *doctorReport) agent(kind string) {
	if !harness.Has(kind) {
		d.warn(fmt.Sprintf("harness %q is not one Hagos knows (%s), so doctor does not run it", kind, strings.Join(harness.Names(), ", ")),
			"set harness or review_harness to one of them")
		return
	}
	d.tool(kind, []string{"--version"}, true, "install the "+kind+" CLI", "the "+harness.Name(kind)+" harness")
}

// checkHarnesses checks the agent CLIs: the one agents run, the one that
// reviews, and the others that are installed. It gives the ones agents need
// here: the agent, and the reviewer when reviews start by themselves
// (auto_review). Else only hagos review needs the reviewer: a warning.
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
			d.warn(h.Name+" has not been set up yet, so it has no Hagos skill", "run "+h.Kind+" once and log in")
		}
	}
	switch {
	case cfg.ReviewHarness == "" && cfg.Kind() != "codex":
		d.tool("codex", []string{"--version"}, false, "", "reviews use it when installed; review_harness chooses")
	case cfg.ReviewHarness != "" && !slices.Contains(shown, reviewKind):
		d.tool(reviewKind, []string{"--version"}, false, "install the "+reviewKind+" CLI", "hagos review uses it, as review_harness")
		shown = append(shown, reviewKind)
	}
	// The other harnesses that are installed, so you know you can use them.
	for _, h := range harness.All() {
		if !h.Installed() || slices.Contains(shown, h.Kind) || (h.Kind == "codex" && cfg.ReviewHarness == "") {
			continue
		}
		d.tool(h.Kind, []string{"--version"}, false, "", "use it with --harness "+h.Name)
		if h.SkillDir != "" && h.SkillPath(userHome) == "" {
			d.warn(h.Name+" has not been set up yet, so it has no Hagos skill", "run "+h.Kind+" once and log in")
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
		fmt.Fprintf(&script, "command -v %s >/dev/null 2>&1 || echo hagos-missing:%s\n", config.ShellQuote(t), t)
	}
	script.WriteString("echo hagos-shell-ok\n") // it ran to the end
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
	if !strings.Contains(string(out), "hagos-shell-ok") {
		return nil, fmt.Errorf("%s -ic did not run the check", sh)
	}
	var missing []string
	for line := range strings.Lines(string(out)) {
		if t, ok := strings.CutPrefix(strings.TrimSpace(line), "hagos-missing:"); ok {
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
	if err := checkHeld(name); err != nil {
		fix = "" // it is installed, and the error says what to do
		return problem(err.Error())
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

// checkMergeRule says what auto_merge waits for: merge_checks and
// merge_command, or the required checks of the default branch.
func (d *doctorReport) checkMergeRule(r *git.Repo, cfg config.Config) {
	if !cfg.OwnMergeRule() {
		d.checkRequiredChecks(r)
		return
	}
	var waits []string
	if len(cfg.MergeChecks) > 0 {
		waits = append(waits, strings.Join(cfg.MergeChecks, ", ")+" on GitHub (merge_checks)")
	}
	if cfg.MergeCommand != "" {
		waits = append(waits, commandName(cfg.MergeCommand)+" on this machine (merge_command)")
	}
	d.ok("auto_merge waits for " + strings.Join(waits, " and "))
}

// checkJobsStart warns when GitHub did not start the newest jobs of the repo,
// as far as the watch service saw.
func (d *doctorReport) checkJobsStart(r *git.Repo) {
	slug := git.RepoSlug(r.Primary)
	if why, at := jobsStopped(slug); why != "" {
		d.warn(fmt.Sprintf("GitHub did not start the checks of %s (last seen %s)", slug, at.Local().Format("Jan 2 15:04")), "GitHub says: "+why)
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
	n, noRules, err := requiredChecks(slug, branch)
	switch {
	case err != nil:
		d.warn("auto_merge is on, but doctor could not read the required checks of "+branch+": "+err.Error(), "")
	case n == 0:
		hint := "add required status checks to " + branch + " (Settings → Rules or Branches)"
		if noRules {
			hint = noRulesHint
		}
		d.warn("auto_merge is on, but "+branch+" has no required checks: Hagos cannot tell that CI ran, so it merges nothing",
			hint+", or set autonomy = \"pr\""+ownRuleHint)
	default:
		d.ok(fmt.Sprintf("auto_merge waits for %s on %s", config.Plural(n, "required check"), branch))
	}
}

// requiredChecks counts the status checks a PR into branch must pass, from
// rulesets and classic branch protection; a check both require counts once.
// noRules is true when GitHub's plan has no branch rules for the repo (a
// private repo on the free plan): that counts as no rulesets, not as an
// error.
func requiredChecks(slug, branch string) (n int, noRules bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), ghRulesTimeout)
	defer cancel()
	path := "repos/" + slug + "/rules/branches/" + branch
	out, err := exec.CommandContext(ctx, "gh", "api", path, "--jq", `.[] | select(.type == "required_status_checks") | .parameters.required_status_checks[].context`).Output()
	if err != nil {
		msg := git.GHError(err)
		if !planHasNoRules(msg) {
			return 0, false, fmt.Errorf("gh api %s: %s", path, msg)
		}
		noRules, out = true, nil
	}
	names := lines(string(out))
	path = "repos/" + slug + "/branches/" + branch
	// Rulesets alone are fine; an old GitHub Enterprise may not have this.
	if out, err := exec.CommandContext(ctx, "gh", "api", path, "--jq", `(.protection.required_status_checks.contexts // [])[], (.protection.required_status_checks.checks // [])[].context`).Output(); err == nil {
		names = append(names, lines(string(out))...)
	}
	slices.Sort(names)
	return len(slices.Compact(names)), noRules, nil
}

// ghRulesTimeout bounds requiredChecks' two gh calls together.
const ghRulesTimeout = time.Minute

// planHasNoRules tells whether gh's error is GitHub saying the repo's plan
// has no branch rules: "Upgrade to GitHub Pro or make this repository
// public to enable this feature. (HTTP 403)" (GitHub Team for an org).
func planHasNoRules(ghErr string) bool {
	return strings.Contains(ghErr, "(HTTP 403)") && strings.Contains(ghErr, "make this repository public to enable this feature")
}

// noRulesHint is what to do when a repo cannot have required checks.
const noRulesHint = "GitHub's free plan has no branch rules or branch protection for a private repo: make the repo public, or upgrade to GitHub Pro (Team for an org), and add required status checks"

// ownRuleHint is the way without required checks. A private repo on the free
// plan has no other.
const ownRuleHint = ". Or say yourself what must pass: merge_checks or merge_command for the repo in your home config"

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
		d.warn("not set up to start at boot", "hagos watch --install")
		return
	}
	if out, _ := systemctl("is-enabled", systemdUnit).Output(); strings.TrimSpace(string(out)) != "enabled" {
		d.warn(systemdUnit+" is not enabled", "hagos watch --install")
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
	d.section("Other machines (hagos machine list)")
	for _, res := range fleet.EachMachine(others, 10*time.Second, func(ctx context.Context, m fleet.Machine) (*fleet.NodeInfo, error) {
		return fleet.FetchInfo(ctx, m, version)
	}) {
		switch {
		case res.Err != nil:
			d.warn(res.Err.Error(), "hagos doctor --on "+res.Machine.Name)
		case !res.Val.Watch:
			d.warn(res.Machine.Name+": its watch service is not running", "hagos machine sync "+res.Machine.Name)
		default:
			d.ok(fmt.Sprintf("%s: Hagos %s, %d agents", res.Machine.Name, res.Val.Version, res.Val.Agents))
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

// checkBackend checks the backend Hagos uses here (the config's, or
// HAGOS_BACKEND). Herdr tells more about its server than the others.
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

// checkProxy asks the proxy for a name that does not exist: Hagos' own
// 404 page proves it answers on the port.
func (d *doctorReport) checkProxy(port int) {
	req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/", port), nil)
	req.Host = "hagos-doctor.invalid"
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		d.fail(fmt.Sprintf("the proxy does not answer on port %d", port), "check hagos logs (is something else on the port?)")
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
			d.fail(host+" does not resolve", "restart the watch service: hagos watch --install")
		case time.Since(start) > time.Second:
			d.warn(fmt.Sprintf("%s resolves, but slowly (%s)", host, time.Since(start).Round(time.Millisecond)), "restart the watch service: hagos watch --install")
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
		d.warn("no config for this repo: only ports in .env files are detected", "hagos config init")
	}
	d.ok("autonomy: " + cfg.AutonomyLine())
	d.ok("plan_gate: " + cfg.PlanGateLine())
	d.checkAutonomy(r.Name, cfg)
	switch {
	case cfg.AutoMergeOn():
		d.checkMergeRule(r, cfg)
	case cfg.OwnMergeRule():
		d.warn("merge_checks and merge_command do nothing here: auto_merge is off, or autonomy is below automerge", "")
	}
	d.checkJobsStart(r)
	bases := cfg.Ports
	if !cfg.PortsSet {
		bases = devenv.DetectPorts(r, cfg)
	}
	if len(bases) == 0 {
		d.warn("no ports to move per worktree: parallel dev servers will clash", "set [ports] in the config")
	} else {
		d.ok(fmt.Sprintf("ports per worktree: %s", strings.Join(config.SortedKeys(bases), ", ")))
	}
	switch {
	case cfg.Dev == "":
		d.warn("no dev command: hagos dev does not work here", "set dev in the config")
	case cfg.WebPort == "":
		d.warn("no web_port: hagos dev works, but without a local name", "set web_port in the config")
	default:
		d.ok(fmt.Sprintf("dev: %s, served at %s", cfg.Dev, cfg.WebURL(config.HostName(r.Name, "<name>"))))
	}
	if f := miseConfig(r.Primary); f != "" {
		if _, err := exec.LookPath("mise"); err != nil {
			d.warn(f+" lists the tools this repo needs, but mise is not installed: new worktrees do not get them", "install mise: https://mise.jdx.dev/getting-started.html")
		} else {
			d.ok("tools from " + f + ": mise install runs in each new worktree")
		}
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

// checkPickChrome tells whether the element picker's notes get
// screenshots (pick.go).
func (d *doctorReport) checkPickChrome() {
	home, _ := os.UserHomeDir()
	if bin, err := cdp.Find(home); err != nil {
		d.warn("no Chrome, so notes from the element picker go without screenshots", "install Google Chrome, or: npx playwright install chromium-headless-shell")
	} else {
		d.ok("screenshots for the element picker with " + config.Tilde(bin))
	}
}

// checkHTTPS makes sure the https proxy answers with Hagos' certificate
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
		&tls.Config{RootCAs: pool, ServerName: "hagos-doctor.local"})
	if err != nil {
		d.fail(fmt.Sprintf("https does not answer on port %d: %v", port, err), "hagos watch --install (check hagos logs)")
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
			d.warn("Firefox does not trust the macOS keychain in profile(s) "+strings.Join(missing, ", "), "hagos watch --trust, then restart Firefox")
		}
	} else {
		d.warn("macOS does not trust Hagos' CA yet, so browsers warn on https://…local", "hagos watch --trust")
	}
}

// checkRepoConfigNames warns about a repo config file that has the name from
// before Hagos, and about ones that are not read because a file with a name
// that comes first is there too.
func (d *doctorReport) checkRepoConfigNames(primary string) {
	found := config.RepoConfigFiles(primary)
	if len(found) == 0 {
		return
	}
	read := filepath.Base(found[0])
	if read == config.OldRepoConfigFile {
		d.warn(config.OldRepoConfigFile+" is the name from before Hagos; it is still read", "git mv "+config.OldRepoConfigFile+" "+config.RepoConfigFile+", and commit it")
	}
	for _, f := range found[1:] {
		name := filepath.Base(f)
		d.warn(name+" is not read, because "+read+" is there too", "move what you need from "+name+" to "+read+", and remove "+name)
	}
}
