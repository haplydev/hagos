package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/connect"
	"github.com/haplydev/hagos/internal/connect/hub"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
)

// hagos connect logs this hub in to Hagos Connect, which passes mentions of
// the GitHub App hagos-bot to the bot plugin. See docs/connect-plan.md.

const connectUsage = "usage: hagos connect [--show | off]"

var (
	// installWait is how long hagos connect waits for the App to be installed.
	installWait = 5 * time.Minute
	// installPoll is the least time between two looks.
	installPoll = 5 * time.Second
)

func (a *app) connectCmd(args []string) error {
	switch {
	case a.o.on != "" || fleet.IsNode() || fleetMachine():
		return errors.New("only the hub connects: run hagos connect there")
	case a.o.repo != "" || a.o.here || a.o.all:
		return errors.New("hagos connect is for all repos of this hub, so it takes no --repo, --here or --all; repos in [plugins.bot] picks some of them")
	case len(args) == 1 && args[0] == "off" && !a.o.show:
		return connectOff()
	case len(args) > 0:
		return fmt.Errorf("%s\nTo start an agent with these words, put them in quotes: hagos \"connect ...\"", connectUsage)
	case a.o.show:
		return a.connectShow()
	}
	return a.connect()
}

// connect does what is missing: the login, the App on GitHub, and last the
// config. One that stops halfway leaves the config as it was.
func (a *app) connect() error {
	ctx := context.Background()
	table := a.cfg.Plugins["bot"]
	command, _ := table["command"].(string)
	if _, err := pluginProgram("bot", command); err != nil {
		return err
	}

	login, err := connectLogin(ctx)
	if err != nil {
		return err
	}
	slugs := a.connectRepos()
	reached, err := installApp(ctx, login, slugs)
	if err != nil {
		return err
	}
	if _, err := setBotConnect(true); err != nil {
		return err
	}
	fmt.Printf("✓ connect = true in [plugins.bot] of %s\n", config.Tilde(homeConfig()))

	if bot, _ := table["login"].(string); bot != "" {
		fmt.Printf("  @%s is now only for approvals from the phone: a mention or assignment of it starts nothing\n", termSafe(bot))
	}
	printReach(login.App, slugs, reached)
	if on, set := table["on"]; set && on != true {
		fmt.Println("✗ [plugins.bot] has on = false, so nothing starts yet\n  → take that line out: hagos config edit")
	}
	if !watchServiceRunning() {
		fmt.Println("✗ the watch service does not run, and it is what listens\n  → hagos watch --install")
	}
	if len(reached) > 0 {
		fmt.Printf("\nTry it: write a comment on an issue or a PR in %s:\n\n  @%s fix this\n", reached[0], login.App)
	}
	return nil
}

// connectLogin gives the login that is there, or makes one with GitHub's
// device flow. It saves only one that Connect takes, for the user gh has.
func connectLogin(ctx context.Context) (*hub.Login, error) {
	id, you, err := ghUser()
	if err != nil {
		return nil, err
	}
	url := strings.TrimRight(cmp.Or(os.Getenv("HAGOS_CONNECT_URL"), hub.DefaultURL), "/")

	l, err := hub.Load()
	switch {
	case errors.Is(err, hub.ErrNotConnected):
		l = nil
	case err != nil:
		return nil, err
	case l.User.ID != id:
		return nil, fmt.Errorf("this machine is connected as %s, and gh is logged in as %s: run hagos connect off first, or gh auth switch --hostname github.com --user %s", l.User.Login, you, l.User.Login)
	case os.Getenv("HAGOS_CONNECT_URL") != "" && l.URL != url:
		return nil, fmt.Errorf("this machine is connected to %s: run hagos connect off first", l.URL)
	default:
		url = l.URL
		_, err := new(hub.Client).Me(ctx)
		if err == nil {
			fmt.Printf("✓ logged in as %s\n", l.User.Login)
			return l, nil
		}
		if !errors.Is(err, hub.ErrLoggedOut) {
			return nil, err
		}
	}

	info, err := hub.Info(ctx, url)
	if err != nil {
		return nil, err
	}
	code, err := hub.StartLogin(ctx, info.ClientID)
	if err != nil {
		return nil, err
	}
	fmt.Printf("Log in to GitHub as %s: open %s and write this code:\n\n  %s\n\n", you, termSafe(code.URL), termSafe(code.User))
	_ = openURL(code.URL) // the link is there when it does not open
	token, err := code.Wait(ctx, info.ClientID)
	if err != nil {
		return nil, err
	}
	me, err := hub.Whoami(ctx, url, token.Access)
	if err != nil {
		return nil, err
	}
	if me.ID != id {
		return nil, fmt.Errorf("you logged in as %s, and gh is logged in as %s. They must be the same user: log in to GitHub in the browser as %s, and run hagos connect again", termSafe(me.Login), you, you)
	}

	fresh := &hub.Login{URL: url, App: info.App, ClientID: info.ClientID, Hub: hub.NewID(), User: connect.Me{ID: id, Login: you},
		Since: time.Now().UTC().Truncate(time.Second), Token: token}
	if l != nil {
		// The same hub as before: what waits there for it still comes.
		fresh.Hub, fresh.Since = l.Hub, l.Since
	}
	saving, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := fresh.Save(saving); err != nil {
		return nil, err
	}
	fmt.Printf("✓ logged in as %s\n", you)
	return fresh, nil
}

// ghUser is who gh is logged in as, with GitHub's number.
func ghUser() (id int64, login string, err error) {
	out, err := ghOutput("", "api", "--hostname", "github.com", "user", "--jq", `"\(.id) \(.login)"`)
	if err != nil {
		return 0, "", fmt.Errorf("who you are on GitHub: %s (gh auth login)", git.GHError(err))
	}
	if _, err := fmt.Sscan(string(out), &id, &login); err != nil || id <= 0 {
		return 0, "", errors.New("gh api user did not say who you are (gh auth login)")
	}
	return id, login, nil
}

// connectRepos is the repos of this hub on GitHub (owner/name) that the bot
// plugin may work in.
func (a *app) connectRepos() []string {
	var only []string
	if list, ok := a.cfg.Plugins["bot"]["repos"].([]any); ok {
		for _, v := range list {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				only = append(only, strings.TrimSpace(s))
			}
		}
	}

	known := config.WorkRepos(a.cfg)
	var slugs []string
	for i, slug := range eachRepo(known, func(kr config.KnownRepo) string { return git.RepoSlug(kr.Path) }) {
		picked := len(only) == 0 || slices.ContainsFunc(only, func(s string) bool { return s == known[i].Name || strings.EqualFold(s, slug) })
		if slug != "" && picked && !slices.Contains(slugs, slug) {
			slugs = append(slugs, slug)
		}
	}
	slices.Sort(slugs)
	return slugs
}

// installApp opens the App's install page when the App reaches none of the
// repos, and waits a while for it. It gives the repos the App reaches.
func installApp(ctx context.Context, login *hub.Login, slugs []string) ([]string, error) {
	client := new(hub.Client)
	reached, err := client.Repos(ctx, slugs)
	if err != nil || len(reached) > 0 || len(slugs) == 0 {
		return reached, err
	}

	page := "https://github.com/apps/" + login.App + "/installations/new"
	fmt.Printf("Install %s on the repos it should work in: %s\n", login.App, page)
	_ = openURL(page)
	if !ownsOne(login.User.Login, slugs) {
		fmt.Println("You own none of the accounts your repos are in. GitHub asks an owner for you. When they say yes, nothing more is needed here.")
		return nil, nil
	}

	// Connect counts each repo in a question, and takes 500 an hour.
	every := max(installPoll, time.Duration(len(slugs))*time.Second)
	if every >= installWait {
		return nil, nil
	}
	fmt.Printf("Waiting up to %s for it...\n", installWait)
	for deadline := time.Now().Add(installWait); time.Now().Add(every).Before(deadline); {
		time.Sleep(every)
		reached, err := client.Repos(ctx, slugs)
		if e, ok := errors.AsType[*hub.Error](err); ok && e.Status >= 500 {
			continue
		}
		if err != nil {
			fmt.Printf("Could not see if it is installed: %v\n", err)
			return nil, nil
		}
		if len(reached) > 0 {
			return reached, nil
		}
	}
	return nil, nil
}

// ownsOne tells whether you may install an App on the account of one of the
// repos. When GitHub does not say, it is true.
func ownsOne(you string, slugs []string) bool {
	out, err := ghOutput("", "api", "--hostname", "github.com", "user/memberships/orgs?state=active&per_page=100", "--jq", `.[] | select(.role == "admin") | .organization.login`)
	if err != nil {
		return true
	}
	owners := append(strings.Fields(string(out)), you)
	return slices.ContainsFunc(slugs, func(slug string) bool {
		owner, _, _ := strings.Cut(slug, "/")
		return slices.ContainsFunc(owners, func(o string) bool { return strings.EqualFold(o, owner) })
	})
}

func printReach(app string, slugs, reached []string) {
	switch {
	case len(slugs) == 0:
		fmt.Println("✗ Hagos finds no repos on GitHub that the bot may work in\n  → hagos repos lists what it finds")
	case len(reached) == 0:
		fmt.Printf("✗ %s reaches none of your repos yet\n  → https://github.com/apps/%s/installations/new\n", app, app)
	default:
		fmt.Printf("✓ %s reaches %s\n", app, strings.Join(reached, ", "))
		if n := len(slugs) - len(reached); n > 0 {
			fmt.Printf("  not %d other repos: https://github.com/apps/%s/installations/new\n", n, app)
		}
	}
}

// connectShow tells how things are, and changes nothing but a login that is
// too old.
func (a *app) connectShow() error {
	l, err := hub.Load()
	on, _ := a.cfg.Plugins["bot"]["connect"].(bool)
	if errors.Is(err, hub.ErrNotConnected) {
		if on {
			return errors.New("connect = true in [plugins.bot], but this machine has no login: run hagos connect")
		}
		fmt.Println("This machine is not connected. hagos connect does that.")
		return nil
	}
	if err != nil {
		return err
	}

	fmt.Printf("Connected to %s as %s since %s. People mention @%s.\n", l.URL, l.User.Login, l.Since.Local().Format("2006-01-02 15:04"), l.App)
	if !on {
		fmt.Println("✗ connect = true is not in [plugins.bot], so nothing listens\n  → hagos connect")
	} else if v, set := a.cfg.Plugins["bot"]["on"]; set && v != true {
		fmt.Println("✗ [plugins.bot] has on = false, so nothing listens\n  → take that line out: hagos config edit")
	}
	if !watchServiceRunning() {
		fmt.Println("✗ the watch service does not run, and it is what listens\n  → hagos watch --install")
	}
	client := new(hub.Client)
	if _, err := client.Me(context.Background()); err != nil {
		return err
	}
	slugs := a.connectRepos()
	reached, err := client.Repos(context.Background(), slugs)
	if err != nil {
		return err
	}
	printReach(l.App, slugs, reached)
	return nil
}

// connectOff takes the setting and the login away. The setting goes first: a
// bot plugin with connect = true and no login can do nothing.
func connectOff() error {
	changed, err := setBotConnect(false)
	if err != nil {
		return err
	}
	if changed {
		fmt.Printf("✓ took connect out of [plugins.bot] in %s\n", config.Tilde(homeConfig()))
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	removed, err := new(hub.Client).Off(ctx)
	switch {
	case errors.Is(err, hub.ErrNotConnected):
		if !changed {
			fmt.Println("This machine is not connected.")
		}
		return nil
	case !removed:
		return fmt.Errorf("the login is still in %s: %w", config.Tilde(hub.File()), err)
	case err != nil:
		fmt.Printf("✓ removed the login\nConnect did not hear of it (%v). It forgets this hub by itself when it was away for 30 days.\n", err)
	default:
		fmt.Println("✓ removed the login, and Connect forgot this hub")
	}
	fmt.Println("You can also take back the login on GitHub: https://github.com/settings/apps/authorizations")
	return nil
}

func homeConfig() string { return filepath.Join(config.ConfigHome(), "config.toml") }

// setBotConnect puts connect = true in [plugins.bot] of the home config, or
// takes connect out, and the table with it when nothing else is there. The
// rest of the file stays as it is.
func setBotConnect(on bool) (changed bool, err error) {
	unlock, err := config.LockHome()
	if err != nil {
		return false, err
	}
	defer unlock()

	data, err := os.ReadFile(homeConfig())
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	want := map[string]any{}
	if _, err := toml.Decode(string(data), &want); err != nil {
		return false, fmt.Errorf("%s: %w", config.Tilde(homeConfig()), err)
	}
	plugins, _ := want["plugins"].(map[string]any)
	bot, _ := plugins["bot"].(map[string]any)
	before, had := bot["connect"]
	if on && before == true || !on && !had {
		return false, nil
	}

	value := ""
	if on {
		value = "true"
		if plugins == nil {
			plugins = map[string]any{}
			want["plugins"] = plugins
		}
		if bot == nil {
			bot = map[string]any{}
			plugins["bot"] = bot
		}
		bot["connect"] = true
	} else {
		delete(bot, "connect")
	}
	text := config.SetTableKeys(string(data), "plugins.bot", "plugins", [][2]string{{"connect", value}})
	if s, e, ok := config.TableBounds(text, "plugins.bot"); ok && !on && strings.TrimSpace(text[s:e]) == "[plugins.bot]" {
		text = config.RemoveTable(text, "plugins.bot")
		if delete(plugins, "bot"); len(plugins) == 0 && !strings.Contains(text, "[plugins]") {
			delete(want, "plugins")
		}
	}

	// A table written another way, like bot = { login = "x" }, is not for
	// SetTableKeys.
	got := map[string]any{}
	if _, err := toml.Decode(text, &got); err != nil || !reflect.DeepEqual(got, want) {
		do := "put connect = true in"
		if !on {
			do = "take connect out of"
		}
		return false, fmt.Errorf("could not edit %s safely. Do it yourself: %s [plugins.bot] (hagos config edit)", config.Tilde(homeConfig()), do)
	}
	return true, config.WriteTOML(homeConfig(), text)
}
