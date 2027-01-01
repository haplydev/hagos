// Command hagos-ask is the hagos plugin that answers questions about
// your code across all your repos: `hagos ask "where do we check the
// session token?"`. It keeps a short wiki per repo (what it is, its main
// parts, how to run and test it), written by a read-only agent and made
// again when a PR is merged. A question goes to the repos whose wikis fit,
// where a read-only agent looks, also in notes about finished work from
// Hagos' archive, and the answer comes with links to the files and PRs. No
// worktree is made: the agents read a copy of the default branch (git
// archive) in the plugin's state folder. It talks to Hagos as
// docs/plugins-plan.md says, and does not import Hagos.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
)

const usage = `hagos-ask: the hagos plugin that answers questions about your code across all your repos

  hagos-ask ask [--repo a,b] [-o json] [--keep] [--follow <id>] <question>
                               pick the repos that fit from the wikis, let a read-only agent
                               look in them and in what was done there before (hagos archive),
                               and print the answer with links to the files and PRs;
                               --keep also saves it for the phone app (with Do it and Ask
                               more), --follow asks more on a saved answer;
                               --issue <file> is for a question on a GitHub issue (JSON):
                               the answer is posted there, so it uses no notes from the
                               archive (the bot plugin runs it)
  hagos-ask wiki [repo]     the repos and their wikis, or the wiki of one repo
  hagos-ask wiki --make <repo>
                               make the wiki of a repo now
  hagos-ask doctor          check claude, git and the config
  hagos-ask event           mark the wiki of a repo with a merged PR as old (the watch service runs it)
  hagos-ask watch           make the wikis that are missing or old (the watch service runs it)
  hagos-ask phone           start a question from the phone app (Hagos runs it)
  hagos-ask work            start work on a saved answer: Do it in the phone app (Hagos runs it)
  hagos-ask worked [--undo] <id>
                               mark a saved answer as started before hagos starts work on
                               it, or clear the mark when the start failed (Hagos runs it)
  hagos-ask describe        what this plugin can do

Run them as hagos plugin ask <command>; hagos ask <question> is short for
hagos plugin ask ask <question>. Asking works without the config, from the
READMEs. Turn it on in ~/.config/hagos/config.toml to get the wikis:

  [plugins.ask]
  model = "sonnet"       # the model that answers; default sonnet
  wiki_model = "haiku"   # the model that writes the wikis and picks the repos; default haiku
  repos = []             # only these repos (name or owner/name); default all
  max_repos = 3          # repos one question looks in; default 3
  every_hours = 24       # a wiki is made again at most this often after a merge; default 24
`

// config is [plugins.ask], which Hagos gives as JSON.
type config struct {
	Model      string   `json:"model"`
	WikiModel  string   `json:"wiki_model"`
	Repos      []string `json:"repos"`
	MaxRepos   int      `json:"max_repos"`
	EveryHours int      `json:"every_hours"`

	// on is false when the config does not turn the plugin on (you run
	// hagos ask without [plugins.ask]): no watch makes wikis then.
	on bool
}

func loadConfig() (config, error) {
	c := config{on: os.Getenv("HAGOS_PLUGIN_ON") != "false"}
	if s := os.Getenv("HAGOS_PLUGIN_CONFIG"); s != "" {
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
			"actions": []string{"phone", "work"},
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
	case "work":
		return phoneWork(ctx, w, stdin, stdout)
	case "worked":
		switch {
		case len(args) == 2:
			_, err := markWorked(args[1], w.now(), true)
			return err
		case len(args) == 3 && args[1] == "--undo":
			_, err := markWorked(args[2], w.now(), false)
			return err
		}
		return errors.New("usage: hagos-ask worked [--undo] <answer id>")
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

// doctorLine is one line of `doctor`, as hagos doctor reads it.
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
