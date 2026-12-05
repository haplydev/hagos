// Command agentctl-renovate is the agentctl plugin for Renovate PRs, in the
// repos you name. When a check fails, an agent fixes it on the Renovate
// branch. It can also approve green Renovate-only PRs, comment on what the
// release notes of minor and major updates mean for the code, and start a
// review agent when someone asks you for a review. It talks to agentctl as
// docs/plugins-plan.md says, and does not import agentctl.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
)

const usage = `agentctl-renovate: the agentctl plugin for Renovate PRs

  agentctl-renovate check     show what the next round would do, and why (does nothing)
  agentctl-renovate doctor    check gh, the repos and the skill
  agentctl-renovate setup     install the fix-renovate-pr skill (the watch does it too)
  agentctl-renovate watch     handle the PRs every poll seconds (the watch service runs it)
  agentctl-renovate describe  what this plugin can do

Run them as agentctl plugin renovate <command>. Turn it on in
~/.config/agentctl/config.toml:

  [plugins.renovate]
  repos = ["myapp", "api"]   # names as agentctl repos shows them; only these
  approve = true             # approve green PRs only Renovate wrote (not majors)
  release_notes = true       # comment on what minor and major updates mean for us
  review_requests = true     # a review agent for each PR that asks you for a review

The repo's autonomy caps it: release_notes needs autonomy draft, fix
agents need pr, approve needs automerge.
`

// config is [plugins.renovate], which agentctl gives as JSON.
type config struct {
	Repos  []string `json:"repos"`  // agentctl repo names; nothing runs without them
	Author string   `json:"author"` // Renovate's user; default app/renovate
	Poll   int      `json:"poll"`   // seconds between rounds; default 120

	Tries    int `json:"tries"`     // fix agents per PR in all; default 2
	MaxFixes int `json:"max_fixes"` // fix agents per round; default 3

	// These act on GitHub as you, so they are off until set.
	Approve      bool `json:"approve"`
	ReleaseNotes bool `json:"release_notes"`
	MaxReads     int  `json:"max_reads"` // release notes read per round; default 2
	// Where Claude may fetch release notes from. Each one sees the URLs
	// Claude asks for.
	FetchDomains []string `json:"fetch_domains"`

	ReviewRequests bool `json:"review_requests"`
	MaxReviews     int  `json:"max_reviews"` // review agents per round; default 3
}

func loadConfig() (config, error) {
	var c config
	if s := os.Getenv("AGENTCTL_PLUGIN_CONFIG"); s != "" {
		if err := json.Unmarshal([]byte(s), &c); err != nil {
			return c, fmt.Errorf("the [plugins.renovate] config: %w", err)
		}
	}
	// A repo named twice would get two rounds, and two approvals.
	var repos []string
	for _, r := range c.Repos {
		if r = strings.TrimSpace(r); r != "" && !slices.Contains(repos, r) {
			repos = append(repos, r)
		}
	}
	c.Repos = repos
	if c.FetchDomains == nil {
		c.FetchDomains = []string{"github.com", "raw.githubusercontent.com", "gitlab.com"}
	}
	for _, d := range c.FetchDomains {
		if !domainRe.MatchString(d) {
			return c, fmt.Errorf("fetch_domains: %q is no domain (like docs.djangoproject.com)", d)
		}
	}
	c.Author = strings.TrimSpace(c.Author)
	if c.Author == "" {
		c.Author = "app/renovate"
	}
	if c.Poll <= 0 {
		c.Poll = 120
	}
	c.Poll = max(c.Poll, 30) // each round costs a few gh calls per repo
	if c.Tries <= 0 {
		c.Tries = 2
	}
	if c.MaxFixes <= 0 {
		c.MaxFixes = 3
	}
	if c.MaxReads <= 0 {
		c.MaxReads = 2
	}
	if c.MaxReviews <= 0 {
		c.MaxReviews = 3
	}
	return c, nil
}

// domainRe is a domain for a WebFetch rule, so a value cannot change the
// rule around it.
var domainRe = regexp.MustCompile(`^(\*\.)?[a-zA-Z0-9-]+(\.[a-zA-Z0-9-]+)+$`)

// bot is the login Renovate's commits have: gh names the app "app/renovate"
// on PRs and "renovate[bot]" on commits.
func (c config) bot() string {
	if name, ok := strings.CutPrefix(c.Author, "app/"); ok {
		return name + "[bot]"
	}
	return c.Author
}

// login is how Renovate signs its comments.
func (c config) login() string {
	return strings.TrimPrefix(c.Author, "app/")
}

// stateDir is where the plugin keeps what it started and read.
func stateDir() string {
	if d := os.Getenv("AGENTCTL_PLUGIN_STATE"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "agentctl", "plugins", "renovate")
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		fmt.Print(usage)
		return nil
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch args[0] {
	case "describe":
		return printJSON(map[string]any{"hooks": []string{"watch", "doctor"}})
	case "watch":
		return watch(ctx, newWorld(), cfg, os.Stdout)
	case "check":
		w := newWorld()
		if len(cfg.Repos) == 0 {
			return fmt.Errorf("no repos: set repos = [\"myapp\"] in [plugins.renovate]")
		}
		st, err := loadState()
		if err != nil {
			return err
		}
		r := &round{w: w, cfg: cfg, st: st, dryRun: true, log: os.Stdout}
		return r.run(ctx)
	case "doctor":
		return doctor(ctx, newWorld(), cfg, os.Stdout)
	case "setup":
		if err := installSkill(); err != nil {
			return err
		}
		fmt.Printf("Installed the %s skill. The watch also keeps it up to date.\n", skillName)
		return nil
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	}
	return fmt.Errorf("unknown command %q\n\n%s", args[0], usage)
}

func printJSON(v any) error {
	return json.NewEncoder(os.Stdout).Encode(v)
}
