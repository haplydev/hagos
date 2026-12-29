// Command hagos-ripple is the hagos plugin that carries a library
// change over to the apps that use it. It looks for new versions of the npm
// packages you name, finds the repos whose projects use them, and
// starts one agent per app to upgrade, read what changed, and fix what
// breaks. It talks to Hagos as docs/plugins-plan.md says.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/haplydev/hagos/internal/githubapp"
)

const usage = `hagos-ripple: the hagos plugin that carries a library change over to the apps that use it

  hagos-ripple check     list dependencies by repo and file, preview upgrades and approvals
  hagos-ripple doctor    check npm, Hagos, the config, reviewer and branch rules
  hagos-ripple watch     check for new versions, new apps and approvals every poll seconds
  hagos-ripple describe  what this plugin can do

Run them as hagos plugin ripple <command>. Turn it on in
~/.config/hagos/config.toml:

  [plugins.ripple]
  packages = ["@devmoods/*"]   # npm packages to follow; @scope/* is each one of the scope your apps use
  repos = []                   # only these apps (names as hagos repos shows them); default all
  poll = 600                   # seconds between looks at npm; default 600
  ship = false                 # like --ship
  # approve_as = "app/hagos-bot"   # GitHub App, or "hagos-bot" for a separate gh login
  # Approvals are off by default. For app/<slug>, also set at the top level:
  # [github_app]
  # id = 12345
  # slug = "hagos-bot"
  # Store the key in ~/.config/hagos/github-apps/hagos-bot.pem (mode 0600).

Ripple reads tracked package.json files in the root, declared workspaces
and standalone projects up to four folders down. The first poll for each
package records its version. Apps discovered later catch up if behind.
The check command starts no agents and posts no approvals.

Approvals need autonomy = "automerge" and a branch rule that dismisses
stale approvals on push. See docs/plugins.md for the rules.
`

// config is [plugins.ripple], which Hagos gives as JSON.
type config struct {
	Packages  []string `json:"packages"` // names, or @scope/*
	Repos     []string `json:"repos"`    // only these apps; empty is all
	Poll      int      `json:"poll"`     // seconds between rounds
	Ship      bool     `json:"ship"`
	ApproveAs string   `json:"approve_as"` // separate login or app/<slug>, empty disables approvals
	appConfig githubapp.Config
}

// npmNameRe is an npm package name, scoped or not. Names go into the
// agent's prompt and npm's command line, so nothing else gets through.
var (
	npmNameRe  = regexp.MustCompile(`^(@[a-z0-9][a-z0-9._~-]*/)?[a-z0-9][a-z0-9._~-]*$`)
	npmScopeRe = regexp.MustCompile(`^@[a-z0-9][a-z0-9._~-]*/\*$`)
	loginRe    = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,38}$`)
)

func loadConfig() (config, error) {
	var c config
	if s := os.Getenv("HAGOS_PLUGIN_CONFIG"); s != "" {
		if err := json.Unmarshal([]byte(s), &c); err != nil {
			return c, fmt.Errorf("the [plugins.ripple] config: %w", err)
		}
	}
	var pkgs []string
	for _, p := range c.Packages {
		p = strings.TrimSpace(p)
		if p == "" || slices.Contains(pkgs, p) {
			continue
		}
		if !npmNameRe.MatchString(p) && !npmScopeRe.MatchString(p) {
			return c, fmt.Errorf("packages: %q is no npm package name (like @devmoods/ui) or scope (like @devmoods/*)", p)
		}
		pkgs = append(pkgs, p)
	}
	c.Packages = pkgs
	var repos []string
	for _, r := range c.Repos {
		if r = strings.TrimSpace(r); r != "" && !slices.Contains(repos, r) {
			repos = append(repos, r)
		}
	}
	c.Repos = repos
	c.ApproveAs = strings.TrimSpace(c.ApproveAs)
	if slug, ok := strings.CutPrefix(c.ApproveAs, "app/"); ok {
		app, err := githubapp.FromEnv(slug)
		if err != nil {
			return c, fmt.Errorf("approve_as: %w", err)
		}
		c.appConfig = app
	} else if c.ApproveAs != "" && !loginRe.MatchString(c.ApproveAs) {
		return c, fmt.Errorf("approve_as: use a separate GitHub login or app/<slug>")
	}
	if c.Poll <= 0 {
		c.Poll = 600
	}
	c.Poll = max(c.Poll, 60) // one npm call per package each round
	return c, nil
}

// follows says if the config names pkg, by name or by its scope.
func (c config) follows(pkg string) bool {
	for _, p := range c.Packages {
		if p == pkg {
			return true
		}
		if scope, ok := strings.CutSuffix(p, "*"); ok && strings.HasPrefix(pkg, scope) {
			return true
		}
	}
	return false
}

// app says if repo may get agents.
func (c config) app(repo string) bool {
	return len(c.Repos) == 0 || slices.Contains(c.Repos, repo)
}

// stateDir is where the plugin keeps the versions it has seen.
func stateDir() string {
	if d := os.Getenv("HAGOS_PLUGIN_STATE"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "hagos", "plugins", "ripple")
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, newWorld(), os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, w *world, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stdout, usage)
		return nil
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	switch args[0] {
	case "describe":
		return json.NewEncoder(stdout).Encode(map[string]any{"hooks": []string{"watch", "doctor"}})
	case "watch":
		if os.Getenv("HAGOS_PLUGIN_ON") == "false" {
			return fmt.Errorf("ripple is off: enable [plugins.ripple] to watch, or use hagos plugin ripple check")
		}
		return watch(ctx, w, cfg, stdout, stderr)
	case "check":
		if len(cfg.Packages) == 0 {
			return errNoPackages
		}
		st, err := loadState()
		if err != nil {
			return err
		}
		r := &round{w: w, cfg: cfg, st: st, dryRun: true, log: stdout}
		return r.run(ctx)
	case "doctor":
		enc := json.NewEncoder(stdout)
		for _, l := range doctor(ctx, w, cfg) {
			if err := enc.Encode(l); err != nil {
				return err
			}
		}
		return nil
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return nil
	}
	return fmt.Errorf("unknown command %q\n\n%s", args[0], usage)
}

var errNoPackages = fmt.Errorf(`no packages: set packages = ["@devmoods/*"] in [plugins.ripple]; it follows none until then`)

// doctorLine is one line of `doctor`, as hagos doctor reads it.
type doctorLine struct {
	OK   bool   `json:"ok"`
	Text string `json:"text"`
	Fix  string `json:"fix,omitempty"`
}

// doctor checks npm, and what the repos use of the packages. It asks npm
// nothing about the packages: check does that.
func doctor(ctx context.Context, w *world, cfg config) []doctorLine {
	var lines []doctorLine
	if len(cfg.Packages) == 0 {
		lines = append(lines, doctorLine{Text: "no packages to follow", Fix: `set packages = ["@devmoods/*"] in [plugins.ripple]`})
	}
	if v, err := w.run(ctx, "", "", "npm", "--version"); err != nil {
		lines = append(lines, doctorLine{Text: "npm: " + err.Error(), Fix: "install Node.js, so npm is on the PATH of the watch service"})
	} else {
		lines = append(lines, doctorLine{OK: true, Text: "npm " + strings.TrimSpace(v)})
	}
	repos, err := w.repos(ctx)
	if err != nil {
		return append(lines, doctorLine{Text: err.Error(), Fix: "brew upgrade hagos, or make install"})
	}
	for _, name := range cfg.Repos {
		if !slices.ContainsFunc(repos, func(r repo) bool { return r.Name == name }) {
			lines = append(lines, doctorLine{Text: fmt.Sprintf("repos: Hagos knows no repo %q", name), Fix: "hagos repos lists them"})
		}
	}
	var reviewApps []reviewRepo
	if len(cfg.Packages) > 0 {
		uses := w.scanRepos(ctx, repos, cfg)
		apps := 0
		for _, u := range uses {
			if !cfg.app(u.Name) {
				continue
			}
			for _, msg := range u.skipped {
				lines = append(lines, doctorLine{Text: u.Name + ": " + msg})
			}
			if u.err != nil {
				lines = append(lines, doctorLine{Text: fmt.Sprintf("%s: cannot scan: %v", u.Name, u.err)})
			}
			if len(u.Deps) == 0 {
				continue
			}
			apps++
			if cfg.ApproveAs == "" {
				continue
			}
			switch u.Autonomy {
			case "automerge":
				gh := w.origin(ctx, u.Path)
				if gh == "" {
					lines = append(lines, doctorLine{Text: u.Name + ": cannot check approval rules", Fix: "check that origin points to a github.com repository"})
					continue
				}
				reviewApps = append(reviewApps, reviewRepo{u.Name, gh})
			case "local", "draft", "pr":
				lines = append(lines, doctorLine{OK: true, Text: fmt.Sprintf("%s: skipping approvals at autonomy = %q (needs automerge)", u.Name, u.Autonomy)})
			default:
				lines = append(lines, doctorLine{Text: fmt.Sprintf("%s: unrecognized repo autonomy %q", u.Name, u.Autonomy),
					Fix: "check the repo's autonomy setting and update Hagos if hagos repos -o json omits it"})
			}
		}
		lines = append(lines, doctorLine{OK: true, Text: fmt.Sprintf("follows %d packages, used by %d apps", len(watched(uses, cfg)), apps)})
		lines = append(lines, w.doctorRules(ctx, reviewApps)...)
	}
	if cfg.appConfig.ID != 0 {
		lines = append(lines, w.doctorApp(ctx, cfg, reviewApps)...)
	} else if cfg.ApproveAs != "" {
		if _, err := w.reviewer(ctx, cfg.ApproveAs); err != nil {
			lines = append(lines, doctorLine{Text: err.Error(), Fix: "check gh auth status for github.com and set approve_as to a separate login with write access"})
		} else {
			lines = append(lines, doctorLine{OK: true, Text: "reviews trusted upgrades as " + cfg.ApproveAs})
		}
	}
	return lines
}
