package main

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"
)

// doctorLine is one line of `doctor`, as hagos doctor reads it.
type doctorLine struct {
	OK   bool   `json:"ok"`
	Text string `json:"text"`
	Fix  string `json:"fix,omitempty"`
}

// doctor checks the bot's login, and what it may do in your repos.
func doctor(ctx context.Context, w *world, cfg config) []doctorLine {
	if err := cfg.checkLogin(); err != nil {
		return []doctorLine{{Text: err.Error(), Fix: "hagos plugin bot setup <login>"}}
	}
	login := cfg.Login
	bad := func(text, fix string) doctorLine { return doctorLine{Text: text, Fix: fix} }
	good := func(format string, args ...any) doctorLine {
		return doctorLine{OK: true, Text: fmt.Sprintf(format, args...)}
	}

	var lines []doctorLine
	you, err := w.viewer(ctx)
	switch {
	case err != nil:
		lines = append(lines, bad(err.Error(), "gh auth login, so gh works for the watch service"))
	case strings.EqualFold(you, login):
		lines = append(lines, bad("gh is logged in as the bot ("+you+"), not as you", "gh auth switch --hostname github.com --user <your login>"))
	default:
		who := append([]string{you}, cfg.Allow...)
		if cfg.AllowWrite {
			who = append(who, "everyone who can push to the repo")
		}
		lines = append(lines, good("takes requests from %s", strings.Join(who, ", ")))
	}

	bot := w.bot(login)
	who, scopes, err := bot.me(ctx)
	switch {
	case err != nil:
		return append(lines, bad(err.Error(), loginFix))
	case !strings.EqualFold(who, login):
		return append(lines, bad(fmt.Sprintf("gh's login for %s belongs to %s", login, who), loginFix))
	case !hasScope(scopes, "repo"):
		return append(lines, bad(fmt.Sprintf("the login of %s lacks the scope repo (it has: %s)", login, firstNonEmpty(scopes, "none GitHub tells")), loginFix))
	}
	lines = append(lines, doctorNotifications(ctx, bot, w.now().Add(-notifiedWindow)))
	return append(lines, doctorRepos(ctx, w, bot, cfg)...)
}

// notifiedWindow is how far back doctor looks for a notification.
const notifiedWindow = 30 * 24 * time.Hour

// doctorNotifications tells whether GitHub gives the bot notifications. The
// API does not show the setting. But when someone assigned or mentioned the
// bot and its list is empty, they are probably off, and the bot sees nothing.
func doctorNotifications(ctx context.Context, bot *client, since time.Time) doctorLine {
	const settingFix = `logged in to GitHub as the bot: Settings → Notifications → "Participating, @mentions and custom": turn "On GitHub" on (email can be off). Then ask the bot something new, also when it was on already: GitHub does not send the old ones, and doctor needs one to see that it works`

	n, err := bot.notifications(ctx, since, "")
	if err != nil {
		return doctorLine{Text: "cannot read the notifications of " + bot.login + ": " + err.Error(), Fix: loginFix}
	}
	if len(n.Threads) > 0 {
		return doctorLine{OK: true, Text: "reads the notifications of " + bot.login}
	}

	link, err := bot.involved(ctx, since)
	switch {
	case err != nil:
		return doctorLine{Text: bot.login + " has no notifications, and GitHub does not say if it should: " + err.Error(), Fix: "try again: hagos plugin bot doctor"}
	case link != "":
		return doctorLine{Text: bot.login + " has no notifications, not for " + link + " either: they are probably off, and then it sees nothing people ask", Fix: settingFix}
	}
	return doctorLine{OK: true, Text: "can read the notifications of " + bot.login + ", but it has none yet. They must be on in its GitHub settings"}
}

const loginFix = "gh auth login --hostname github.com, as the bot; then gh auth switch back to your own login"

func hasScope(scopes, want string) bool {
	return slices.ContainsFunc(strings.Split(scopes, ","), func(s string) bool { return strings.TrimSpace(s) == want })
}

// doctorRepos says which of your repos the bot can work in. A repo it
// cannot see is only wrong when repos names it: most people give the bot a
// few of their repos.
func doctorRepos(ctx context.Context, w *world, bot *client, cfg config) []doctorLine {
	repos, err := w.repos(ctx)
	if err != nil {
		return []doctorLine{{Text: err.Error(), Fix: "brew upgrade hagos, or make install"}}
	}

	var lines []doctorLine
	var names []string
	for _, gh := range slices.Sorted(maps.Keys(repos)) {
		if cfg.watches(repos[gh], gh) {
			names = append(names, gh)
		}
	}
	for _, e := range cfg.Repos {
		if !slices.ContainsFunc(names, func(gh string) bool { return e == repos[gh].Name || strings.EqualFold(e, gh) }) {
			lines = append(lines, doctorLine{Text: fmt.Sprintf("repos: Hagos knows no repo %q on GitHub", e), Fix: "hagos repos lists them"})
		}
	}

	reached, err := bot.reaches(ctx, names)
	if err != nil {
		return append(lines, doctorLine{Text: "what the bot may do in your repos: " + err.Error(), Fix: "try again: hagos plugin bot doctor"})
	}
	var works, mentionsOnly, hidden []string
	for _, gh := range names {
		got, ok := reached[gh]
		switch {
		case !ok:
			hidden = append(hidden, gh)
		case !got.Assignable:
			mentionsOnly = append(mentionsOnly, gh)
		default:
			works = append(works, gh)
		}
	}

	const addFix = "on GitHub, add the bot to the repo with write access, and accept the invitation as the bot"
	if len(works) > 0 {
		lines = append(lines, doctorLine{OK: true, Text: "can be assigned and mentioned in " + strings.Join(works, ", ")})
	}
	if len(mentionsOnly) > 0 {
		lines = append(lines, doctorLine{OK: true, Text: "can be mentioned, not assigned (that needs a collaborator), in " + strings.Join(mentionsOnly, ", ")})
	}
	switch {
	case len(hidden) > 0 && len(cfg.Repos) > 0:
		lines = append(lines, doctorLine{Text: "cannot see " + strings.Join(hidden, ", "), Fix: addFix})
	case len(works)+len(mentionsOnly) == 0:
		lines = append(lines, doctorLine{Text: "the bot can see none of your repos", Fix: addFix})
	case len(hidden) > 0:
		lines = append(lines, doctorLine{OK: true, Text: fmt.Sprintf("cannot see %d other repos, so nobody can ask it anything there", len(hidden))})
	}
	return lines
}

// setup checks the bot's login and says what is left to do. It changes
// nothing: gh keeps the token, and the config is yours.
func setup(ctx context.Context, w *world, cfg config, args []string, out io.Writer) error {
	if len(args) > 1 || len(args) == 0 && cfg.Login == "" {
		return fmt.Errorf("usage: hagos plugin bot setup <the bot's GitHub login>")
	}
	if len(args) == 1 {
		cfg.Login = cleanLogin(args[0])
	}
	if err := cfg.checkLogin(); err != nil {
		return err
	}

	if _, _, err := w.bot(cfg.Login).me(ctx); err != nil {
		fmt.Fprintf(out, `%v

Log the bot in to gh on this machine, once:

  1. gh auth login --hostname github.com --web
     Open the link in a private window, logged in to GitHub as %s.
  2. gh auth switch --hostname github.com --user <your login>
     Your own login must stay the active one: it does the work.
  3. hagos plugin bot setup %s
`, err, cfg.Login, cfg.Login)
		return fmt.Errorf("%s is not ready yet", cfg.Login)
	}

	for _, l := range doctor(ctx, w, cfg) {
		mark := "✓"
		if !l.OK {
			mark = "✗"
		}
		fmt.Fprintf(out, "%s %s\n", mark, l.Text)
		if l.Fix != "" {
			fmt.Fprintf(out, "  → %s\n", l.Fix)
		}
	}
	fmt.Fprintf(out, `
On GitHub, as %s: Settings → Notifications. For "Participating, @mentions
and custom", leave "On GitHub" on (the bot reads those) and turn email off.
As you: add %s to each repo it should work in, with write access.

Turn the plugin on in ~/.config/hagos/config.toml (hagos config edit):

  [plugins.bot]
  login = "%s"
`, cfg.Login, cfg.Login, cfg.Login)
	return nil
}
