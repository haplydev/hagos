// Command agentctl-sentry is the agentctl plugin that starts work on new
// Sentry errors. It asks Sentry for issues that are new (first seen in the
// last 7 days) or regressed in the projects you name, and starts an agent on
// each one with enough events, once per issue and at most a few a day. It
// talks to agentctl as docs/plugins-plan.md says, and does not import
// agentctl.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
)

const usage = `agentctl-sentry: the agentctl plugin that starts work on new Sentry errors

  agentctl-sentry check     show the new and regressed issues, what the next round would start, and a count per project (starts nothing)
  agentctl-sentry doctor    check the Sentry CLI, the projects and the repos
  agentctl-sentry watch     look for new issues every poll seconds (the watch service runs it)
  agentctl-sentry describe  what this plugin can do

Run them as agentctl plugin sentry <command>. Turn it on in
~/.config/agentctl/config.toml:

  [plugins.sentry]
  projects = { "my-org/myapp-web" = "myapp" }  # Sentry org/project → repo, as agentctl repos names it
  min_events = 10      # events in the last 7 days before an issue starts work; default 10
  max_per_day = 3      # starts in 24 hours, all projects together; default 3
  poll = 300           # seconds between looks; default 300
  ship = true          # like --ship; default true
  cli = "sentry"       # the Sentry CLI (sentry api); default sentry
`

// rawConfig is [plugins.sentry], which agentctl gives as JSON.
type rawConfig struct {
	Projects  map[string]string `json:"projects"`
	MinEvents int               `json:"min_events"`
	MaxPerDay int               `json:"max_per_day"`
	Poll      int               `json:"poll"`
	Ship      *bool             `json:"ship"`
	CLI       string            `json:"cli"`
}

// config is the checked config.
type config struct {
	Projects  []project // sorted by org, then slug
	MinEvents int
	MaxPerDay int
	Poll      int
	Ship      bool
	CLI       string
}

// project is one Sentry project and the repo its errors are fixed in.
type project struct {
	Org, Slug, Repo string
}

func (p project) name() string { return p.Org + "/" + p.Slug }

// slugRe is a Sentry organization or project slug. They go into the API
// path and the search query, so nothing else gets through.
var (
	slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	repoRe = regexp.MustCompile(`^[A-Za-z0-9_.][A-Za-z0-9_./-]*$`)
)

func loadConfig() (config, error) {
	var raw rawConfig
	if s := os.Getenv("AGENTCTL_PLUGIN_CONFIG"); s != "" {
		if err := json.Unmarshal([]byte(s), &raw); err != nil {
			return config{}, fmt.Errorf("the [plugins.sentry] config: %w", err)
		}
	}
	c := config{MinEvents: raw.MinEvents, MaxPerDay: raw.MaxPerDay, Poll: raw.Poll, Ship: true, CLI: strings.TrimSpace(raw.CLI)}
	for name, repo := range raw.Projects {
		org, slug, ok := strings.Cut(strings.TrimSpace(name), "/")
		if !ok || !slugRe.MatchString(org) || !slugRe.MatchString(slug) {
			return c, fmt.Errorf(`projects: %q is no Sentry "org/project" (lower case, like "my-org/myapp-web")`, name)
		}
		repo = strings.TrimSpace(repo)
		if !repoRe.MatchString(repo) {
			return c, fmt.Errorf("projects: %q needs a repo, as agentctl repos names it, not %q", name, repo)
		}
		c.Projects = append(c.Projects, project{Org: org, Slug: slug, Repo: repo})
	}
	slices.SortFunc(c.Projects, func(a, b project) int { return strings.Compare(a.name(), b.name()) })
	c.Projects = slices.CompactFunc(c.Projects, func(a, b project) bool { return a.name() == b.name() })
	switch {
	case c.MinEvents < 0:
		return c, fmt.Errorf("min_events: %d is less than 0", c.MinEvents)
	case c.MinEvents == 0:
		c.MinEvents = 10
	}
	switch {
	case c.MaxPerDay < 0:
		return c, fmt.Errorf("max_per_day: %d is less than 0", c.MaxPerDay)
	case c.MaxPerDay == 0:
		c.MaxPerDay = 3
	}
	if c.Poll <= 0 {
		c.Poll = 300
	}
	c.Poll = max(c.Poll, 60) // two Sentry calls per org each round
	if raw.Ship != nil {
		c.Ship = *raw.Ship
	}
	if c.CLI == "" {
		c.CLI = "sentry"
	}
	if rest, ok := strings.CutPrefix(c.CLI, "~/"); ok {
		home, _ := os.UserHomeDir()
		c.CLI = filepath.Join(home, rest)
	}
	return c, nil
}

// orgs is the projects by organization: one search per org asks for all.
func (c config) orgs() map[string][]project {
	m := map[string][]project{}
	for _, p := range c.Projects {
		m[p.Org] = append(m[p.Org], p)
	}
	return m
}

// stateDir is where the plugin keeps the issues it has started.
func stateDir() string {
	if d := os.Getenv("AGENTCTL_PLUGIN_STATE"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "agentctl", "plugins", "sentry")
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
		return watch(ctx, w, cfg, stdout, stderr)
	case "check":
		if len(cfg.Projects) == 0 {
			return errNoProjects
		}
		st, err := loadState()
		if err != nil {
			return err
		}
		warnRepos(ctx, w, cfg, stdout)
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

var errNoProjects = fmt.Errorf(`no projects: set projects = { "my-org/myapp-web" = "myapp" } in [plugins.sentry]; it watches none until then`)

// doctorLine is one line of `doctor`, as agentctl doctor reads it.
type doctorLine struct {
	OK   bool   `json:"ok"`
	Text string `json:"text"`
	Fix  string `json:"fix,omitempty"`
}

// doctor checks the Sentry CLI, that each org answers for its projects,
// and that agentctl knows the repos.
func doctor(ctx context.Context, w *world, cfg config) []doctorLine {
	if len(cfg.Projects) == 0 {
		return []doctorLine{{Text: "no projects to watch", Fix: `set projects = { "my-org/myapp-web" = "myapp" } in [plugins.sentry]`}}
	}
	var lines []doctorLine
	if _, err := w.run(ctx, cfg.CLI, "--version"); err != nil {
		return append(lines, doctorLine{Text: "the Sentry CLI: " + err.Error(), Fix: "brew install getsentry/tools/sentry, then sentry auth login (or set cli in [plugins.sentry])"})
	}
	orgs := cfg.orgs()
	ok := true
	for _, org := range slices.Sorted(maps.Keys(orgs)) {
		if _, err := w.issues(ctx, cfg.CLI, org, "new", orgs[org], 1); err != nil {
			ok = false
			lines = append(lines, doctorLine{Text: org + ": " + err.Error(), Fix: "check the org and project names in [plugins.sentry], and that sentry auth login is done"})
		}
	}
	repos, err := w.repos(ctx)
	if err != nil {
		return append(lines, doctorLine{Text: err.Error(), Fix: "make install"})
	}
	for _, p := range cfg.Projects {
		if !slices.Contains(repos, p.Repo) {
			ok = false
			lines = append(lines, doctorLine{Text: fmt.Sprintf("%s: agentctl knows no repo %q", p.name(), p.Repo), Fix: "agentctl repos lists them"})
		}
	}
	if ok {
		lines = append(lines, doctorLine{OK: true, Text: fmt.Sprintf("watches %d projects; starts issues with %d events or more, at most %d a day", len(cfg.Projects), cfg.MinEvents, cfg.MaxPerDay)})
	}
	return lines
}

// warnRepos says which repos in the config agentctl does not know: work
// for them cannot start.
func warnRepos(ctx context.Context, w *world, cfg config, log io.Writer) {
	repos, err := w.repos(ctx)
	if err != nil {
		fmt.Fprintln(log, err)
		return
	}
	for _, p := range cfg.Projects {
		if !slices.Contains(repos, p.Repo) {
			fmt.Fprintf(log, "%s: agentctl knows no repo %q (agentctl repos lists them); its work will not start\n", p.name(), p.Repo)
		}
	}
}
