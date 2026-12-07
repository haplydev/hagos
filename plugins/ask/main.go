// Command agentctl-ask is the agentctl plugin that answers questions about
// your code across all your repos: `agentctl ask "where do we check the
// session token?"`. It keeps a short wiki per repo (what it is, its main
// parts, how to run and test it), written by a read-only agent and made
// again when a PR is merged. A question goes to the repos whose wikis fit,
// where a read-only agent looks, and the answer comes with links to the
// files. No worktree is made: the agents read a copy of the default branch
// (git archive) in the plugin's state folder. It talks to agentctl as
// docs/plugins-plan.md says, and does not import agentctl.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
)

const usage = `agentctl-ask: the agentctl plugin that answers questions about your code across all your repos

  agentctl-ask ask [--repo a,b] [-o json] <question>
                               pick the repos that fit from the wikis, let a read-only agent
                               look in them, and print the answer with links to the files
  agentctl-ask wiki [repo]     the repos and their wikis, or the wiki of one repo
  agentctl-ask wiki --make <repo>
                               make the wiki of a repo now
  agentctl-ask doctor          check claude, git and the config
  agentctl-ask event           mark the wiki of a repo with a merged PR as old (the watch service runs it)
  agentctl-ask watch           make the wikis that are missing or old (the watch service runs it)
  agentctl-ask phone           start a question from the phone app (agentctl runs it)
  agentctl-ask describe        what this plugin can do

Run them as agentctl plugin ask <command>; agentctl ask <question> is short for
agentctl plugin ask ask <question>. Asking works without the config, from the
READMEs. Turn it on in ~/.config/agentctl/config.toml to get the wikis:

  [plugins.ask]
  model = "sonnet"       # the model that answers; default sonnet
  wiki_model = "haiku"   # the model that writes the wikis and picks the repos; default haiku
  repos = []             # only these repos (name or owner/name); default all
  max_repos = 3          # repos one question looks in; default 3
  every_hours = 24       # a wiki is made again at most this often after a merge; default 24
`

// config is [plugins.ask], which agentctl gives as JSON.
type config struct {
	Model      string   `json:"model"`
	WikiModel  string   `json:"wiki_model"`
	Repos      []string `json:"repos"`
	MaxRepos   int      `json:"max_repos"`
	EveryHours int      `json:"every_hours"`

	// on is false when the config does not turn the plugin on (you run
	// agentctl ask without [plugins.ask]): no watch makes wikis then.
	on bool
}

func loadConfig() (config, error) {
	c := config{on: os.Getenv("AGENTCTL_PLUGIN_ON") != "false"}
	if s := os.Getenv("AGENTCTL_PLUGIN_CONFIG"); s != "" {
		if err := json.Unmarshal([]byte(s), &c); err != nil {
			return c, fmt.Errorf("the [plugins.ask] config: %w", err)
		}
	}
	var err error
	if c.Model, err = modelName("model", c.Model, "sonnet"); err != nil {
		return c, err
	}
	if c.WikiModel, err = modelName("wiki_model", c.WikiModel, "haiku"); err != nil {
		return c, err
	}
	if c.MaxRepos <= 0 {
		c.MaxRepos = 3
	}
	if c.EveryHours <= 0 {
		c.EveryHours = 24
	}
	var repos []string
	for _, r := range c.Repos {
		if r = strings.TrimSpace(r); r != "" && !slices.Contains(repos, r) {
			repos = append(repos, r)
		}
	}
	c.Repos = repos
	return c, nil
}

// modelName checks a model name, which goes to claude as an argument.
func modelName(key, s, def string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return def, nil
	}
	if strings.HasPrefix(s, "-") || strings.ContainsAny(s, " \t\n") {
		return s, fmt.Errorf("%s: %q is no model name (like %s)", key, s, def)
	}
	return s, nil
}

// wants tells if the config covers r. A name in repos may be the folder
// name or owner/name.
func (c config) wants(r repo) bool {
	if len(c.Repos) == 0 {
		return true
	}
	return slices.ContainsFunc(c.Repos, func(s string) bool {
		return strings.EqualFold(s, r.Name) || (r.GitHub != "" && strings.EqualFold(s, r.GitHub))
	})
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, newWorld(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, w *world, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		fmt.Fprint(stdout, usage)
		return nil
	}
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	enc := json.NewEncoder(stdout)
	switch args[0] {
	case "describe":
		return enc.Encode(map[string]any{
			"hooks":   []string{"watch", "event", "doctor"},
			"events":  []string{"merged"},
			"page":    "Ask",
			"actions": []string{"phone"},
		})
	case "ask":
		return askCmd(ctx, w, cfg, args[1:], stdout, stderr)
	case "wiki", "wikis":
		return wikiCmd(ctx, w, cfg, args[1:], stdout, stderr)
	case "event":
		return handleEvent(stdin)
	case "watch":
		return watch(ctx, w, cfg, stderr)
	case "phone":
		return phoneAsk(w, stdin, stdout)
	case "doctor":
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

// doctor checks that claude has the flags we use, and git. It asks the
// model nothing: that costs money.
func doctor(ctx context.Context, w *world, cfg config) []doctorLine {
	which := "all repos"
	if len(cfg.Repos) > 0 {
		which = strings.Join(cfg.Repos, ", ")
	}
	lines := []doctorLine{{OK: true, Text: fmt.Sprintf("wikis of %s with %s, made again at most every %dh after a merge; answers with %s from up to %d repos", which, cfg.WikiModel, cfg.EveryHours, cfg.Model, cfg.MaxRepos)}}
	help, err := w.run(ctx, "", "", "claude", "--help")
	switch {
	case err != nil:
		lines = append(lines, doctorLine{Text: "claude: " + err.Error(), Fix: "install Claude Code (https://claude.com/claude-code) and log in"})
	case !hasFlags(help):
		lines = append(lines, doctorLine{Text: "claude is too old: it has no " + strings.Join(claudeFlags, ", "), Fix: "claude update"})
	default:
		lines = append(lines, doctorLine{OK: true, Text: "claude is there"})
	}
	if _, err := w.run(ctx, "", "", "git", "--version"); err != nil {
		lines = append(lines, doctorLine{Text: "git: " + err.Error(), Fix: "install git"})
	}
	if _, err := w.run(ctx, "", "", "tar", "--version"); err != nil {
		lines = append(lines, doctorLine{Text: "tar: " + err.Error(), Fix: "install tar"})
	}
	return lines
}

// claudeFlags are the flags we pass: the ones that keep the agents
// read-only, and --safe-mode for the model that picks the repos.
var claudeFlags = []string{"--tools", "--restricted", "--add-dir", "--permission-mode", "--no-session-persistence", "--strict-mcp-config", "--safe-mode"}

func hasFlags(help string) bool {
	for _, f := range claudeFlags {
		if !strings.Contains(help, f) {
			return false
		}
	}
	return true
}
