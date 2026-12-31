package main

// Plugins are programs called hagos-<name> that bring in work from other
// places (Slack, ...), so core does not have to know those places. Core
// sends a plugin its config table as JSON in the environment and reads JSON from its
// stdout. See docs/plugins-plan.md.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/githubapp"
)

var pluginNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// plugin is one [plugins.<name>] table that is on.
type plugin struct {
	Name      string
	Path      string           // the program
	Conf      map[string]any   // its table without core's keys (on, command)
	GitHubApp githubapp.Config // metadata only, also part of pluginKey when settings change
	off       bool             // its own command, run while the config does not turn it on
}

// pluginsOf lists the plugins this machine's config turns on, by name. A
// plugin whose program is missing is left out, with an error.
func pluginsOf(c config.Config) ([]plugin, []error) {
	var out []plugin
	var errs []error
	for _, name := range config.SortedKeys(c.Plugins) {
		table := c.Plugins[name]
		if on, ok := table["on"].(bool); ok && !on {
			continue
		}
		if !pluginNameRe.MatchString(name) {
			errs = append(errs, fmt.Errorf("plugins.%s: a plugin name is lower case letters, digits and dashes", name))
			continue
		}
		command, _ := table["command"].(string)
		path, err := pluginProgram(name, command)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out = append(out, newPlugin(name, path, c))
	}
	return out, errs
}

// newPlugin is the plugin with its [plugins.<name>] table, without core's
// keys (on, command).
func newPlugin(name, path string, cfg config.Config) plugin {
	table := cfg.Plugins[name]
	conf := map[string]any{}
	for k, v := range table {
		if k != "on" && k != "command" {
			conf[k] = v
		}
	}
	on, _ := table["on"].(bool)
	return plugin{Name: name, Path: path, Conf: conf, GitHubApp: cfg.GitHubApp, off: table == nil || (!on && table["on"] != nil)}
}

// pluginProgram finds a plugin's program: command when set, else
// hagos-<name> on the PATH or in ~/.local/bin (the watch service's PATH
// may not have it).
func pluginProgram(name, command string) (string, error) {
	if command != "" {
		command = config.ExpandHome(command)
		if !strings.Contains(command, "/") {
			if p, err := exec.LookPath(command); err == nil {
				return p, nil
			}
			return "", fmt.Errorf("plugins.%s: %s is not on the PATH", name, command)
		}
		if isExecutable(command) {
			return command, nil
		}
		return "", fmt.Errorf("plugins.%s: %s is not a program", name, config.Tilde(command))
	}
	prog := "hagos-" + name
	home, _ := os.UserHomeDir()
	// agentctl-<name>: your own plugin from before the rename.
	for _, p := range []string{prog, "agentctl-" + name} {
		if p, err := exec.LookPath(p); err == nil {
			return p, nil
		}
		if p := filepath.Join(home, ".local", "bin", p); isExecutable(p) {
			return p, nil
		}
	}
	return "", fmt.Errorf("plugins.%s: %s is not installed (or set command)", name, prog)
}

func isExecutable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
}

// stateDir is the folder the plugin may keep its own state in.
func (p plugin) stateDir() string { return filepath.Join(config.StateDir(), "plugins", p.Name) }

// command is the plugin's program with args, with its name, config and
// state folder in the environment. Stdin stays free, so the plugin's own
// commands (setup) can ask you things.
func (p plugin) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, p.Path, args...)
	cmd.Env = p.env()
	return cmd
}

func (p plugin) env() []string {
	conf, _ := json.Marshal(p.Conf)
	_ = os.MkdirAll(p.stateDir(), 0o700)
	// Also under the old AGENTCTL_ names, for your own plugins written
	// before the rename.
	env := append(os.Environ(), withOldNames("HAGOS_PLUGIN="+p.Name, "HAGOS_PLUGIN_CONFIG="+string(conf),
		"HAGOS_PLUGIN_STATE="+p.stateDir(), "HAGOS_PLUGIN_ON="+strconv.FormatBool(!p.off))...)
	// Override inherited settings even on a hub without an App.
	app := ""
	if p.GitHubApp.ID != 0 {
		data, _ := json.Marshal(p.GitHubApp)
		app = string(data)
	}
	env = append(env, "HAGOS_GITHUB_APP="+app)
	// The Hagos to call back, which may not be the one on the PATH.
	if self, err := os.Executable(); err == nil {
		env = append(env, "HAGOS="+self, "AGENTCTL="+self)
	}
	return env
}

// call runs one hook that answers with a single JSON object.
func (p plugin) call(timeout time.Duration, out any, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := p.command(ctx, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return fmt.Errorf("%s plugin: %s", p.Name, msg)
		}
		return fmt.Errorf("%s plugin: %s %s: %w", p.Name, config.Tilde(p.Path), args[0], err)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("%s plugin: %s did not answer with JSON: %w", p.Name, args[0], err)
	}
	return nil
}

// pluginInfo is what describe answers.
type pluginInfo struct {
	Hooks  []string `json:"hooks"`
	URLs   []string `json:"urls"`   // regexps of the links resolve takes
	Events []string `json:"events"` // the event types its event hook wants
	Page   string   `json:"page"`   // the title of its link in the phone app, to pages/index.html
	// Actions are the plugin's commands its page in the phone app may run
	// (POST api/plugins/<name>/actions/<action>).
	Actions []string `json:"actions"`

	urls []*regexp.Regexp
}

func (i pluginInfo) has(hook string) bool { return slices.Contains(i.Hooks, hook) }

func (i pluginInfo) matches(url string) bool {
	return slices.ContainsFunc(i.urls, func(re *regexp.Regexp) bool { return re.MatchString(url) })
}

var describeCache sync.Map // program path + mod time → pluginInfo

// describe asks the plugin what it can do. The answer is kept while the
// program stays the same.
func (p plugin) describe() (pluginInfo, error) {
	key := p.Path
	if st, err := os.Stat(p.Path); err == nil {
		key += "@" + st.ModTime().String()
	}
	if v, ok := describeCache.Load(key); ok {
		return v.(pluginInfo), nil
	}
	var info pluginInfo
	if err := p.call(10*time.Second, &info, "describe"); err != nil {
		return info, err
	}
	for _, s := range info.URLs {
		re, err := regexp.Compile(s)
		if err != nil {
			return info, fmt.Errorf("%s plugin: bad url pattern %q: %w", p.Name, s, err)
		}
		info.urls = append(info.urls, re)
	}
	describeCache.Store(key, info)
	return info, nil
}

// resolved is what a plugin's resolve made of a link. It is cached, so work
// that waits in the queue or starts on another machine needs no second call.
type resolved struct {
	URL       string    `json:"url"`
	Plugin    string    `json:"plugin"`
	At        time.Time `json:"at"`
	Title     string    `json:"title"`                // for the branch name and hagos list
	Repo      string    `json:"repo"`                 // a hint, where Hagos would otherwise pick the repo
	RouteText string    `json:"route_text,omitempty"` // input for [repo_routes], never a prompt
	Context   string    `json:"context"`              // Markdown, written to .hagos/context.md
	Prompt    string    `json:"prompt"`               // optional; else core's own
	// Task is optional: an issue core knows (ENG-123, owner/repo#12, a
	// Linear, Sentry or GitHub issue link) the plugin found in what it
	// read. The work is then that issue, with the context next to it.
	Task string `json:"task,omitempty"`
}

// task is the task the agent gets for r, with notes from the command line.
// When the plugin found an issue, it is that issue's task, as if you had
// typed it, and Link keeps where it came from for the plugin's events.
// here is the repo the work goes to, when that is known, or nil.
func (r resolved) task(notes string, cfg config.Config, here *git.Repo) Task {
	if t, ok := r.issueTask(cfg, here); ok {
		t.routeText = r.RouteText
		t.Notes, t.Plugin, t.Context, t.Link = notes, r.Plugin, r.Context, r.URL
		return t
	}
	return Task{Kind: "plugin", Plugin: r.Plugin, ID: r.URL, Title: r.Title, Notes: notes,
		Context: r.Context, PluginPrompt: r.Prompt, routeText: r.RouteText}
}

// repo is the repo for task, which r made: the one repo the issue it found
// belongs to, else the plugin's hint, else "" (core picks as for any task).
func (r resolved) repo(repos []config.KnownRepo, task Task) string {
	if r.Repo == "" {
		return "" // pickRepo looks at the issue itself
	}
	if owners := issueRepos(repos, task); len(owners) == 1 {
		return owners[0].Name
	}
	return r.Repo
}

// hasGitHubRepo says if owner/repo is yours: the repo the work goes to
// (which may be outside repos_dirs), or one of the known repos.
func hasGitHubRepo(cfg config.Config, here *git.Repo, ownerRepo string) bool {
	if here != nil && len(githubOwners([]config.KnownRepo{{Name: here.Name, Path: here.Primary}}, ownerRepo)) > 0 {
		return true
	}
	return len(githubOwners(config.KnownRepos(cfg), ownerRepo)) > 0
}

// issueTask is the issue in r.Task, if it is one core knows. Other text
// (a prompt, another link) does not count: someone else wrote the thread.
func (r resolved) issueTask(cfg config.Config, here *git.Repo) (Task, bool) {
	s := strings.TrimSpace(r.Task)
	if s == "" || strings.ContainsAny(s, " \t\n") {
		return Task{}, false
	}
	t := parseTask([]string{s}, "", cfg)
	switch {
	case t.Kind == "github" && t.Repo == "":
		// #12 alone would be an issue in whatever repo the work goes to.
		return Task{}, false
	case t.Kind == "github" && !hasGitHubRepo(cfg, here, t.Repo):
		// Someone else's repo (an upstream bug in next.js): ship would
		// write Fixes owner/repo#12 in your PR, and may close their issue.
		return Task{}, false
	case t.Kind == "linear", t.Kind == "sentry", t.Kind == "issue", t.Kind == "github":
		return t, true
	}
	return Task{}, false
}

// resolvedFresh is how long a cached resolve stays good. Long enough for
// the queue; after that a new start asks the plugin again.
const resolvedFresh = 24 * time.Hour

func resolvedPath(url string) string {
	sum := sha256.Sum256([]byte(url))
	return filepath.Join(config.StateDir(), "resolved", hex.EncodeToString(sum[:8])+".json")
}

func loadResolved(url string) (*resolved, bool) {
	data, err := os.ReadFile(resolvedPath(url))
	if err != nil {
		return nil, false
	}
	var r resolved
	if json.Unmarshal(data, &r) != nil || r.URL != url || time.Since(r.At) > resolvedFresh {
		return nil, false
	}
	return &r, true
}

// saveResolved caches r. It may hold private messages, so only you can read
// it, and old ones are removed.
func saveResolved(r resolved) error {
	if r.URL == "" || r.Plugin == "" {
		return errors.New("a resolved link needs url and plugin")
	}
	path := resolvedPath(r.URL)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if old, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*.json")); len(old) > 0 {
		for _, f := range old {
			if st, err := os.Stat(f); err == nil && time.Since(st.ModTime()) > 7*24*time.Hour {
				_ = os.Remove(f)
			}
		}
	}
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(path, data, 0o600)
}

// resolveLink asks the plugins about a link core does not know. It returns
// nil when it is not a link, or no plugin takes it: then it stays a prompt.
func resolveLink(args []string, force string, cfg config.Config) (*resolved, error) {
	if len(args) == 0 || force != "" {
		return nil, nil
	}
	url := args[0]
	if t, ok := parseURL(url); !ok || t.Kind != "link" {
		return nil, nil
	}
	if r, ok := loadResolved(url); ok {
		return r, nil
	}
	plugins, errs := pluginsOf(cfg)
	for _, err := range errs {
		fmt.Fprintf(os.Stderr, "warning: %v\n", err)
	}
	for _, p := range plugins {
		info, err := p.describe()
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: %v\n", err)
			continue
		}
		if !info.has("resolve") || !info.matches(url) {
			continue
		}
		fmt.Fprintf(os.Stderr, "Asking the %s plugin about %s\n", p.Name, url)
		r := resolved{}
		if err := p.call(time.Minute, &r, "resolve", url); err != nil {
			return nil, err
		}
		r.URL, r.Plugin, r.At = url, p.Name, time.Now()
		if err := saveResolved(r); err != nil {
			fmt.Fprintf(os.Stderr, "warning: could not keep what the %s plugin said: %v\n", p.Name, err)
		}
		return &r, nil
	}
	return nil, nil
}

// sendResolved gives m what a plugin made of the link, so m starts the
// work without the plugin. An older Hagos there does not know it, and
// then starts the link as a plain prompt.
func (a *app) sendResolved(m fleet.Machine) {
	if a.resolved == nil || a.o.dryRun {
		return
	}
	data, _ := json.Marshal(a.resolved)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := m.Output(ctx, bytes.NewReader(data), "node", "put-resolved"); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not send what the %s plugin found to %s: %v\n", a.resolved.Plugin, m.Name, err)
	}
}

// nodePutResolved keeps what a hub's plugin made of a link (stdin).
func nodePutResolved() error {
	var r resolved
	if err := json.NewDecoder(os.Stdin).Decode(&r); err != nil {
		return err
	}
	r.At = time.Now()
	return saveResolved(r)
}

// pluginCmd is `hagos plugin`: list the plugins, or run one's own
// command (`hagos plugin slack setup`) with the terminal.
func (a *app) pluginCmd(args []string) error {
	if len(args) == 0 || args[0] == "list" || args[0] == "ls" {
		return a.pluginList()
	}
	name := args[0]
	if !pluginNameRe.MatchString(name) {
		return fmt.Errorf("%q is not a plugin name", name)
	}
	// It may not be in the config yet: setup comes first.
	table := a.cfg.Plugins[name]
	command, _ := table["command"].(string)
	path, err := pluginProgram(name, command)
	if err != nil {
		return err
	}
	p := newPlugin(name, path, a.cfg)
	cmd := exec.Command(p.Path, args[1:]...)
	cmd.Env = p.env()
	if a.o.session != "" {
		// So the Hagos it calls back uses the same Herdr session.
		cmd.Env = append(cmd.Env, "HAGOS_HERDR_SESSION="+a.o.session)
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		if _, ok := errors.AsType[*exec.ExitError](err); ok {
			return fleet.ErrAlreadyShown
		}
		return err
	}
	return nil
}

// bundledPlugins are the plugins in plugins/, which make install builds,
// with a line on what each does. hagos plugin list shows them also when
// they are not installed or not in the config, so you can find them.
var bundledPlugins = map[string]string{
	"ask":        "answers questions about the code of all your repos (hagos ask)",
	"autopilot":  "answers the easy stops of loop and plugin work, and judges plans",
	"bot":        "starts work when you assign or @mention a GitHub user of your own",
	"budget":     "pauses loops when a plan limit is near full",
	"digest":     "a morning summary of what changed in your repos (hagos digest)",
	"inbox":      "starts work on GitHub issues labelled agent or assigned to you",
	"lessons":    "turns review findings, PR comments and what merged PRs broke into checks and CLAUDE.md rules",
	"ntfy":       "sends the notifications to an ntfy topic",
	"renovate":   "fixes, approves and comments on Renovate PRs",
	"ripple":     "upgrades apps to new npm releases and can approve trusted upgrades",
	"sentry":     "starts work on new and regressed Sentry issues",
	"slack":      "starts work on a Slack thread when you react with 👀",
	"smoke":      "checks the app's pages in Chrome after a deploy",
	"whiteboard": "the agent explains its change on Whiteboard",
}

// pluginRow is one line of hagos plugin list.
type pluginRow struct {
	Name string `json:"name"`
	// State is on, off, broken (on, but describe failed), not installed
	// (in the config, but its program is missing), installed (not in the
	// config) or available (neither).
	State    string   `json:"state"`
	InConfig bool     `json:"in_config"`
	Bundled  bool     `json:"bundled"` // it comes with Hagos
	Program  string   `json:"program,omitempty"`
	Hooks    []string `json:"hooks,omitempty"` // only for the ones that are on
	About    string   `json:"about,omitempty"`
	Error    string   `json:"error,omitempty"`
}

// pluginInventory finds the bundled and configured programs without
// running any of them. The web editor also uses this while saving.
func pluginInventory(tables map[string]map[string]any) []pluginRow {
	names := map[string]bool{}
	for name := range bundledPlugins {
		names[name] = true
	}
	for name := range tables {
		names[name] = true
	}
	var rows []pluginRow
	for _, name := range config.SortedKeys(names) {
		table, inConfig := tables[name]
		about, bundled := bundledPlugins[name]
		row := pluginRow{Name: name, InConfig: inConfig, Bundled: bundled, About: about}
		on, onSet := table["on"].(bool)
		if onSet && !on && !pluginNameRe.MatchString(name) {
			// Off, so pluginsOf and doctor do not look at its name either.
			row.State = "off"
			rows = append(rows, row)
			continue
		}
		if !pluginNameRe.MatchString(name) {
			row.State = "broken"
			row.Error = fmt.Sprintf("plugins.%s: a plugin name is lower case letters, digits and dashes", name)
			rows = append(rows, row)
			continue
		}
		command, _ := table["command"].(string)
		path, err := pluginProgram(name, command)
		if err == nil {
			row.Program = path
		}
		switch {
		case !inConfig && err == nil:
			row.State = "installed"
		case !inConfig:
			row.State = "available"
		case onSet && !on:
			row.State = "off"
		case err != nil:
			row.State = "not installed"
			row.Error = err.Error()
		default:
			row.State = "on"
		}
		rows = append(rows, row)
	}
	return rows
}

// Only ask programs the config turns on what they do.
func pluginRows(cfg config.Config) []pluginRow {
	rows := pluginInventory(cfg.Plugins)
	for i := range rows {
		row := &rows[i]
		if row.State != "on" {
			continue
		}
		info, err := newPlugin(row.Name, row.Program, cfg).describe()
		if err != nil {
			row.State = "broken"
			row.Error = err.Error()
			continue
		}
		row.Hooks = info.Hooks
	}
	return rows
}

func (a *app) pluginList() error {
	if a.o.output != "" && a.o.output != "json" {
		return fmt.Errorf("unknown output format %q (supported: json)", a.o.output)
	}
	rows := pluginRows(a.cfg)
	if a.o.output == "json" {
		if rows == nil {
			rows = []pluginRow{}
		}
		return printJSON(map[string]any{"plugins": rows})
	}
	printPluginRows(os.Stdout, rows)
	return nil
}

func printPluginRows(w io.Writer, rows []pluginRow) {
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSTATE\tPROGRAM\tABOUT")
	var problems []string
	notInConfig, missing := false, false
	for _, r := range rows {
		program := "-"
		if r.Program != "" {
			program = config.Tilde(r.Program)
		}
		about := r.About
		if about == "" && len(r.Hooks) > 0 {
			about = "hooks: " + strings.Join(r.Hooks, ", ")
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", termSafe(r.Name), r.State, termSafe(program), termSafe(about))
		if r.Error != "" {
			problems = append(problems, termSafe(r.Error))
		}
		notInConfig = notInConfig || !r.InConfig
		missing = missing || (r.Bundled && r.Program == "")
	}
	tw.Flush()
	for _, p := range problems {
		fmt.Fprintln(w, p)
	}
	if notInConfig {
		fmt.Fprintln(w, "\nTo turn one on, add [plugins.<name>] to "+config.Tilde(filepath.Join(config.ConfigHome(), "config.toml"))+" (https://github.com/haplydev/hagos/blob/main/docs/plugins.md).")
	}
	if missing {
		fmt.Fprintln(w, "The Homebrew cask has the ones that come with Hagos; make install in the Hagos checkout builds them.")
	}
}

// doctorLine is one check a plugin's doctor prints.
type doctorLine struct {
	OK   bool   `json:"ok"`
	Text string `json:"text"`
	Fix  string `json:"fix"`
}

// checkPlugins asks each plugin that has a doctor to check itself.
func (d *doctorReport) checkPlugins(cfg config.Config) {
	if len(cfg.Plugins) == 0 {
		return
	}
	d.section("Plugins (hagos plugin)")
	plugins, errs := pluginsOf(cfg)
	for _, err := range errs {
		d.fail(err.Error(), "install it, or set command in [plugins.<name>]")
	}
	for _, p := range plugins {
		info, err := p.describe()
		if err != nil {
			d.fail(err.Error(), "")
			continue
		}
		d.ok(fmt.Sprintf("%s: %s (%s)", p.Name, config.Tilde(p.Path), strings.Join(info.Hooks, ", ")))
		if !info.has("doctor") {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		out, err := p.command(ctx, "doctor").Output()
		cancel()
		if err != nil {
			d.fail(fmt.Sprintf("%s: doctor failed: %v", p.Name, err), "")
			continue
		}
		for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
			var l doctorLine
			if json.Unmarshal([]byte(line), &l) != nil || l.Text == "" {
				continue
			}
			if l.OK {
				d.ok(p.Name + ": " + l.Text)
			} else {
				d.fail(p.Name+": "+l.Text, l.Fix)
			}
		}
	}
}

// digestCmd is `hagos digest`, which runs the digest plugin's own
// commands (hagos plugin digest ...): the digest was part of core before.
// -o and --dry-run go along.
func (a *app) digestCmd(args []string) error {
	if len(args) == 0 {
		args = []string{"show"}
	}
	if a.o.output != "" {
		args = append(args, "-o", a.o.output)
	}
	if a.o.dryRun {
		args = append(args, "--dry-run")
	}
	return a.pluginCmd(append([]string{"digest"}, args...))
}

// askCmd is `hagos ask <question>`, short for `hagos plugin ask ask
// <question>`: the ask plugin answers questions about the code of all your
// repos. --repo and -o are Hagos' own flags, so they are passed on.
func (a *app) askCmd(args []string) error {
	var pass []string
	if a.o.repo != "" {
		pass = append(pass, "--repo", a.o.repo)
	}
	if a.o.output != "" {
		pass = append(pass, "-o", a.o.output)
	}
	return a.pluginCmd(append(append([]string{"ask", "ask"}, pass...), append([]string{"--"}, args...)...))
}
