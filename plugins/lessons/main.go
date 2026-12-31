// Command hagos-lessons is the hagos plugin that turns review findings
// into checks and rules in AGENTS.md. It keeps what the reviews of agents'
// branches found, what bots and people said on their PRs, what a merged PR
// broke (a later PR says "Caused by #241"), what you told the agents and
// what they had to find out (learned.md), per repo. The facts and
// your corrections are notes the next agents can get at once. Once a week it
// groups them with a cheap model and starts an agent per repo with the kinds
// of mistakes that came up most, the kinds of faults that came through, the
// facts several agents found and your corrections: "Add a check, or else a
// rule in AGENTS.md". When that PR is merged it keeps when each kind's rule
// landed, and the next weeks show if the kind still comes up. It talks to Hagos as docs/plugins-plan.md
// says, and does not import Hagos.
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
	"time"
)

const usage = `hagos-lessons: the hagos plugin that turns review findings into checks and rules in AGENTS.md

  hagos-lessons show [repo]   the findings kept per repo, or the ones of one repo not yet used,
                                 if the rules of earlier weeks worked, and the rules suggested
                                 for all repos (a kind with a rule in 3 repos or more)
  hagos-lessons no <id>       do not suggest that rule for all repos again
  hagos-lessons notes <repo> [-o json]
                                 the facts and your corrections of a repo not yet in a weekly PR
  hagos-lessons check [repo]  group the findings now and say what would start (starts nothing)
  hagos-lessons doctor        check claude, gh and the config
  hagos-lessons event         keep the findings of a Hagos event on stdin (the watch service runs it)
  hagos-lessons watch         start the weekly agents (the watch service runs it)
  hagos-lessons resolve <url> the findings for a weekly agent (Hagos runs it)
  hagos-lessons describe      what this plugin can do

Run them as hagos plugin lessons <command>. Turn it on in
~/.config/hagos/config.toml:

  [plugins.lessons]
  day = "monday"     # the day the agents start; default monday
  hour = 9           # the hour (local time); default 9
  min = 2            # branches a kind of mistake must come up on, merged PRs that must have caused
                     # a kind of fault, and agents a fact must come from; default 2
  model = "haiku"    # the model that groups the findings; default haiku
  ship = true        # the agent opens a PR; default true
  repos = []         # only these repos (owner/name); default all
  bots = []          # PR comments from these accounts, all of them; default every bot that reviews
                     # (comments that start a thread by the repo's owner, members and collaborators count either way)
`

// config is [plugins.lessons], which Hagos gives as JSON.
type config struct {
	Day   string   `json:"day"`
	Hour  *int     `json:"hour"`
	Min   int      `json:"min"`
	Model string   `json:"model"`
	Ship  *bool    `json:"ship"`
	Repos []string `json:"repos"`
	Bots  []string `json:"bots"`

	weekday time.Weekday
	hour    int
	ship    bool
}

var weekdays = map[string]time.Weekday{
	"sunday": time.Sunday, "monday": time.Monday, "tuesday": time.Tuesday, "wednesday": time.Wednesday,
	"thursday": time.Thursday, "friday": time.Friday, "saturday": time.Saturday,
}

func loadConfig() (config, error) {
	var c config
	if s := os.Getenv("HAGOS_PLUGIN_CONFIG"); s != "" {
		if err := json.Unmarshal([]byte(s), &c); err != nil {
			return c, fmt.Errorf("the [plugins.lessons] config: %w", err)
		}
	}
	c.Day = strings.ToLower(strings.TrimSpace(c.Day))
	if c.Day == "" {
		c.Day = "monday"
	}
	day, ok := weekdays[c.Day]
	if !ok {
		// "mon" is enough too.
		for name, d := range weekdays {
			if len(c.Day) >= 3 && strings.HasPrefix(name, c.Day) {
				day, ok = d, true
			}
		}
	}
	if !ok {
		return c, fmt.Errorf("day: %q is no day of the week (like monday)", c.Day)
	}
	c.weekday = day
	c.hour = 9
	if c.Hour != nil {
		if *c.Hour < 0 || *c.Hour > 23 {
			return c, fmt.Errorf("hour: %d is not 0 to 23", *c.Hour)
		}
		c.hour = *c.Hour
	}
	if c.Min <= 0 {
		c.Min = 2
	}
	c.Model = strings.TrimSpace(c.Model)
	if c.Model == "" {
		c.Model = "haiku"
	}
	if strings.HasPrefix(c.Model, "-") || strings.ContainsAny(c.Model, " \t\n") {
		return c, fmt.Errorf("model: %q is no model name (like haiku)", c.Model)
	}
	c.ship = c.Ship == nil || *c.Ship
	var repos []string
	for _, r := range c.Repos {
		if r = strings.TrimSpace(r); r != "" && !slices.Contains(repos, r) {
			repos = append(repos, r)
		}
	}
	c.Repos = repos
	var bots []string
	for _, b := range c.Bots {
		if b = strings.TrimSpace(b); b != "" {
			bots = append(bots, strings.ToLower(b))
		}
	}
	c.Bots = bots
	return c, nil
}

// wants tells if the config keeps findings of repo (owner/name, or the
// folder name for a repo not on GitHub). A name in repos may be either.
func (c config) wants(repo string) bool {
	if len(c.Repos) == 0 {
		return true
	}
	short := repo[strings.LastIndex(repo, "/")+1:]
	for _, r := range c.Repos {
		if strings.EqualFold(r, repo) || strings.EqualFold(r, short) {
			return true
		}
	}
	return false
}

// notReviewers are bots whose comments are about builds, deploys and
// updates, not about the code. The Apps of Hagos itself do not review
// either. With bots unset, every other bot counts.
var notReviewers = []string{"github-actions[bot]", "renovate[bot]", "dependabot[bot]", "vercel[bot]",
	"netlify[bot]", "codecov[bot]", "changeset-bot[bot]", "cloudflare-workers-and-pages[bot]",
	"hagos-bot[bot]", "hagos-approve[bot]"}

// reviewer tells if a PR comment by login (an account of type typ) is one
// to learn from.
func (c config) reviewer(login, typ string) bool {
	login = strings.ToLower(login)
	if len(c.Bots) > 0 {
		return slices.Contains(c.Bots, login)
	}
	return typ == "Bot" && !slices.Contains(notReviewers, login)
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
			"hooks":  []string{"watch", "event", "resolve", "doctor"},
			"events": []string{"started", "review", "merged", "destroyed"},
			"urls":   []string{"^" + strings.ReplaceAll(runURLPrefix, ".", `\.`)},
		})
	case "event":
		return handleEvent(ctx, w, cfg, stdin, stderr)
	case "watch":
		return watch(ctx, w, cfg, stdout, stderr)
	case "resolve":
		if len(args) != 2 {
			return fmt.Errorf("usage: hagos-lessons resolve <url>")
		}
		res, err := resolve(args[1])
		if err != nil {
			return err
		}
		return enc.Encode(res)
	case "show":
		if len(args) > 2 {
			return fmt.Errorf("usage: hagos plugin lessons show [repo]")
		}
		return show(cfg, args[1:], stdout)
	case "notes":
		return notes(args[1:], stdout)
	case "no":
		if len(args) != 2 {
			return fmt.Errorf("usage: hagos plugin lessons no <id>")
		}
		return sayNo(args[1], stdout)
	case "check":
		if len(args) > 2 {
			return fmt.Errorf("usage: hagos plugin lessons check [repo]")
		}
		return check(ctx, w, cfg, args[1:], stdout)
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

// doctor checks that claude and gh are there. It asks the model nothing:
// that costs money.
func doctor(ctx context.Context, w *world, cfg config) []doctorLine {
	which := "all repos"
	if len(cfg.Repos) > 0 {
		which = strings.Join(cfg.Repos, ", ")
	}
	lines := []doctorLine{{OK: true, Text: fmt.Sprintf("keeps findings of %s; starts agents %s at %02d:00 for kinds of mistakes found on %d branches or more, kinds of faults %d merged PRs caused, facts %d agents found, and your corrections", which, cfg.weekday, cfg.hour, cfg.Min, cfg.Min, cfg.Min)}}
	help, err := w.run(ctx, "", "", "claude", "--help")
	switch {
	case err != nil:
		lines = append(lines, doctorLine{Text: "claude: " + err.Error(), Fix: "install Claude Code (https://claude.com/claude-code) and log in"})
	case !strings.Contains(help, "--safe-mode") || !strings.Contains(help, "--tools"):
		lines = append(lines, doctorLine{Text: "claude is too old: it has no --safe-mode or --tools", Fix: "claude update"})
	default:
		lines = append(lines, doctorLine{OK: true, Text: "claude is there"})
	}
	if _, err := w.run(ctx, "", "", "gh", "auth", "status"); err != nil {
		lines = append(lines, doctorLine{Text: "gh: " + err.Error() + " (needed for the PR comments and what merged PRs broke)", Fix: "gh auth login"})
	} else {
		lines = append(lines, doctorLine{OK: true, Text: "gh is logged in"})
	}
	return lines
}
