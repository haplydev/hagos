// Command agentctl-inbox is the agentctl plugin that starts work on GitHub
// issues by itself. Once a minute it asks GitHub, in one GraphQL call, for
// the issues in your repos that changed: a new label agent, or one assigned
// to you, starts an agent on owner/name#N. A label agent:split starts an
// agent that splits the issue into smaller ones instead. Only what happens
// after it starts watching counts, so the issues you have now stay for you
// (and the pick-random-issue loops). It talks to agentctl as
// docs/plugins-plan.md says, and does not import agentctl.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

const usage = `agentctl-inbox: the agentctl plugin that starts work on GitHub issues by itself

  agentctl-inbox check     show what the issues of the last 24 hours would start, and why (starts nothing)
  agentctl-inbox doctor    check gh, agentctl and the config
  agentctl-inbox watch     look at GitHub every poll seconds (the watch service runs it)
  agentctl-inbox describe  what this plugin can do

Run them as agentctl plugin inbox <command>. Turn it on in
~/.config/agentctl/config.toml:

  [plugins.inbox]
  label = "agent"              # an issue that gets this label starts; the default
  split_label = "agent:split"  # this one starts an agent that splits the issue; the default
  assigned = true              # an issue assigned to you starts; the default
  mine = false                 # every issue you open starts (also the ones your agents open as you)
  others = false               # also labels and assignments other people make (and issue templates)
  ship = true                  # like --ship; the default
  repos = []                   # only these repos: names as agentctl repos shows them, or owner/name on GitHub; default all
  poll = 60                    # seconds between looks; the default
`

// config is [plugins.inbox], which agentctl gives as JSON.
type config struct {
	Label      string   `json:"label"`
	SplitLabel string   `json:"split_label"`
	Assigned   *bool    `json:"assigned"`
	Mine       bool     `json:"mine"`
	Others     bool     `json:"others"` // also labels and assignments other people make
	Ship       *bool    `json:"ship"`
	Repos      []string `json:"repos"` // agentctl names or GitHub owner/name; empty is all
	Poll       int      `json:"poll"`
}

func loadConfig() (config, error) {
	var c config
	if s := os.Getenv("AGENTCTL_PLUGIN_CONFIG"); s != "" {
		if err := json.Unmarshal([]byte(s), &c); err != nil {
			return c, fmt.Errorf("the [plugins.inbox] config: %w", err)
		}
	}
	c.Label = strings.TrimSpace(c.Label)
	if c.Label == "" {
		c.Label = "agent"
	}
	c.SplitLabel = strings.TrimSpace(c.SplitLabel)
	if c.SplitLabel == "" {
		c.SplitLabel = "agent:split"
	}
	if strings.EqualFold(c.Label, c.SplitLabel) {
		return c, fmt.Errorf("label and split_label are both %q: give them different names", c.Label)
	}
	if c.Assigned == nil {
		c.Assigned = new(true)
	}
	if c.Ship == nil {
		c.Ship = new(true)
	}
	var repos []string
	for _, r := range c.Repos {
		if r = strings.TrimSpace(r); r != "" && !slices.Contains(repos, r) {
			repos = append(repos, r)
		}
	}
	c.Repos = repos
	if c.Poll <= 0 {
		c.Poll = 60
	}
	c.Poll = max(c.Poll, 30) // one GraphQL call each round
	return c, nil
}

// watches says if the plugin may start work in x. An entry in repos is
// an agentctl name, or owner/name on GitHub (any case). gh gives x's
// owner/name ("" for none); it is asked only for an owner/name entry.
func (c config) watches(x repo, gh func() string) bool {
	if len(c.Repos) == 0 || slices.Contains(c.Repos, x.Name) {
		return true
	}
	if !slices.ContainsFunc(c.Repos, isOwnerName) {
		return false
	}
	g := gh()
	return g != "" && slices.ContainsFunc(c.Repos, func(e string) bool { return strings.EqualFold(e, g) })
}

// isOwnerName says if a repos entry is owner/name on GitHub, not an
// agentctl name.
func isOwnerName(e string) bool { return strings.Contains(e, "/") }

// unknownRepos is the repos entries that match no repo agentctl knows.
func (c config) unknownRepos(repos []repo, gh func(repo) string) []string {
	var unknown []string
	for _, e := range c.Repos {
		if !slices.ContainsFunc(repos, func(x repo) bool {
			return x.Name == e || isOwnerName(e) && strings.EqualFold(gh(x), e)
		}) {
			unknown = append(unknown, e)
		}
	}
	return unknown
}

// knowsNo says what is wrong with an entry unknownRepos gave.
func knowsNo(e string) string {
	if isOwnerName(e) {
		return fmt.Sprintf("agentctl knows no repo with origin github.com/%s", e)
	}
	return fmt.Sprintf("agentctl knows no repo %q", e)
}

// stateDir is where the plugin keeps what it started.
func stateDir() string {
	if d := os.Getenv("AGENTCTL_PLUGIN_STATE"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "agentctl", "plugins", "inbox")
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

// doctorLine is one line of `doctor`, as agentctl doctor reads it.
type doctorLine struct {
	OK   bool   `json:"ok"`
	Text string `json:"text"`
	Fix  string `json:"fix,omitempty"`
}

// doctor checks gh and the repos. It asks GitHub only who you are.
func doctor(ctx context.Context, w *world, cfg config) []doctorLine {
	var lines []doctorLine
	if login, err := w.viewer(ctx); err != nil {
		lines = append(lines, doctorLine{Text: "gh: " + err.Error(), Fix: "gh auth login, so gh works for the watch service"})
	} else {
		lines = append(lines, doctorLine{OK: true, Text: "gh is logged in as " + login})
	}
	repos, err := w.repos(ctx)
	if err != nil {
		return append(lines, doctorLine{Text: err.Error(), Fix: "make install"})
	}
	gh := func(r repo) string { return w.github(ctx, r.Path) }
	for _, e := range cfg.unknownRepos(repos, gh) {
		lines = append(lines, doctorLine{Text: "repos: " + knowsNo(e), Fix: "agentctl repos lists them"})
	}
	watched := map[string]bool{} // by lower-case owner/name: two checkouts of one repo are one
	for _, r := range repos {
		if g := gh(r); g != "" && cfg.watches(r, func() string { return g }) {
			watched[strings.ToLower(g)] = true
		}
	}
	n := len(watched)
	if n == 0 {
		return append(lines, doctorLine{Text: "no repos on GitHub to watch", Fix: "agentctl repos lists the repos; inbox needs ones with a GitHub origin"})
	}
	return append(lines, doctorLine{OK: true, Text: fmt.Sprintf("watches the issues of %d repos on GitHub", n)})
}
