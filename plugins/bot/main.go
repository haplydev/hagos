// Command hagos-bot is the hagos plugin that starts work from a GitHub
// user of your own. Assign an issue to that user, or write @<login> in a
// comment, and an agent starts on the issue, as if you typed owner/name#N. A
// comment on a PR goes to the PR's agent, or starts one on its branch. A
// question on an issue gets an answer there instead (question.go).
// The bot answers on GitHub with reactions, and with a comment when it can't
// do what you ask, or when you ask a question. It reads the bot's
// notifications once a minute with the bot's own gh login. It talks to Hagos
// as docs/plugins-plan.md says, and does not import Hagos.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
)

const usage = `hagos-bot: the hagos plugin that starts work from a GitHub user of your own,
or from the App hagos-bot (connect = true)

  hagos-bot setup LOGIN  check the bot's gh login, and say what to put in the config
  hagos-bot check        show what the last 24 hours on GitHub would start, and why not the rest (starts and posts nothing);
                         with connect = true only what waits
  hagos-bot doctor       check the bot's login, its rights and the config
  hagos-bot watch        look at GitHub every poll seconds (the watch service runs it)
  hagos-bot resolve URL  give Hagos the request behind a start (the watch service runs it)
  hagos-bot event        answer on GitHub for a Hagos event on stdin (the watch service runs it)
  hagos-bot describe     what this plugin can do

Run them as hagos plugin bot <command>. Turn it on in
~/.config/hagos/config.toml:

  [plugins.bot]
  login = "my-bot"     # the bot's GitHub login, also logged in to gh on this machine
  allow = []           # people besides you who may ask, by login
  allow_write = false  # also anyone who can push to the repo
  ship = true          # like --ship; the default
  questions = true     # answers a question on an issue there, with hagos ask, and starts no
                       # work; the default. With false, an agent starts as for any mention
  repos = []           # only these repos: names as hagos repos shows them, or owner/name on GitHub; default all
  poll = 60            # seconds between looks; the default
  max_per_hour = 10    # the most agents it starts in an hour, also for questions; the default
  connect = false      # mentions of the App @hagos-bot; hagos connect sets it.
                       # Then login, allow and allow_write start nothing

The hub also uses this login when you confirm an approval on your own
PR in the phone app. The same repos list applies. See docs/shipping-and-reviews.md.
`

// config is [plugins.bot], which Hagos gives as JSON.
type config struct {
	Login      string   `json:"login"`
	Allow      []string `json:"allow"`
	AllowWrite bool     `json:"allow_write"`
	Ship       *bool    `json:"ship"`
	Questions  *bool    `json:"questions"` // answer them, and start no work
	Repos      []string `json:"repos"`     // Hagos names or GitHub owner/name; empty is all
	Poll       int      `json:"poll"`
	MaxPerHour int      `json:"max_per_hour"`
	Connect    bool     `json:"connect"` // what people ask comes from Hagos Connect
}

// loginRe is a GitHub login: it goes in a regexp, a command line and a
// comment.
var loginRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

func loadConfig() (config, error) {
	var c config
	if s := os.Getenv("HAGOS_PLUGIN_CONFIG"); s != "" {
		if err := json.Unmarshal([]byte(s), &c); err != nil {
			return c, fmt.Errorf("the [plugins.bot] config: %w", err)
		}
	}

	c.Login = cleanLogin(c.Login)
	c.Allow = cleanList(c.Allow, cleanLogin)
	c.Repos = cleanList(c.Repos, strings.TrimSpace)

	if c.Ship == nil {
		c.Ship = new(true)
	}
	if c.Questions == nil {
		c.Questions = new(true)
	}
	if c.Poll <= 0 {
		c.Poll = 60
	}
	c.Poll = max(c.Poll, 30)
	if c.MaxPerHour <= 0 {
		c.MaxPerHour = 10
	}
	return c, nil
}

func cleanLogin(s string) string { return strings.TrimPrefix(strings.TrimSpace(s), "@") }

func cleanList(in []string, clean func(string) string) []string {
	var out []string
	for _, s := range in {
		if s = clean(s); s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// checkLogin says what is wrong with the login, for the commands that need
// it. describe and setup do not: setup comes before the config. With connect
// the login is only for approvals from the phone.
func (c config) checkLogin() error {
	switch {
	case c.Login == "" && c.Connect:
		return nil
	case c.Login == "":
		return errors.New(`set login in [plugins.bot] to the bot's GitHub login (hagos plugin bot setup <login>)`)
	case !loginRe.MatchString(c.Login):
		return fmt.Errorf("login in [plugins.bot]: %q is no GitHub login", c.Login)
	}
	return nil
}

// watches says if the plugin may start work in x, whose repo on GitHub is
// gh (owner/name).
func (c config) watches(x repo, gh string) bool {
	return len(c.Repos) == 0 || slices.ContainsFunc(c.Repos, func(e string) bool {
		return e == x.Name || gh != "" && strings.EqualFold(e, gh)
	})
}

// stateDir is where the plugin keeps what it has seen and started.
func stateDir() string {
	if d := os.Getenv("HAGOS_PLUGIN_STATE"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "hagos", "plugins", "bot")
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

	switch args[0] {
	case "describe":
		return json.NewEncoder(stdout).Encode(map[string]any{
			"hooks":  []string{"watch", "resolve", "event", "doctor"},
			"urls":   []string{"^" + regexp.QuoteMeta(requestURLPrefix)},
			"events": []string{"pr", "done", "failed"},
		})
	case "resolve":
		// Needs no login and no network: the watch kept the request.
		if len(args) != 2 {
			return errors.New("usage: hagos-bot resolve <url>")
		}
		r, err := resolve(args[1])
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(r)
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return nil
	}

	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	switch args[0] {
	case "setup":
		return setup(ctx, w, cfg, args[1:], stdout)
	case "doctor":
		enc := json.NewEncoder(stdout)
		for _, l := range doctor(ctx, w, cfg) {
			if err := enc.Encode(l); err != nil {
				return err
			}
		}
		return nil
	case "watch", "check", "event":
		if err := cfg.checkLogin(); err != nil {
			return err
		}
	}

	switch args[0] {
	case "watch":
		return watch(ctx, w, cfg, stdout, stderr)
	case "check":
		return check(ctx, w, cfg, stdout)
	case "event":
		return handleEvent(ctx, w, cfg, stdin, stderr)
	}
	return fmt.Errorf("unknown command %q\n\n%s", args[0], usage)
}
