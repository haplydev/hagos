// Command agentctl-smoke is the agentctl plugin that checks the app after a
// deploy. It hears agentctl's deployed event, waits a little, opens the
// pages you list for the repo in a Chrome without a window, and looks at
// what each answers, the console errors and a screenshot. A page that fails
// twice starts an agent that fixes it, with what it saw as context. It
// talks to agentctl as docs/plugins-plan.md says, and does not import
// agentctl.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
)

const usage = `agentctl-smoke: the agentctl plugin that checks the app after a deploy

  agentctl-smoke check <repo>   check the repo's pages now and print what it saw (starts nothing)
  agentctl-smoke list           the last checks
  agentctl-smoke doctor         check the browser and the config
  agentctl-smoke event          note a deploy to check (the watch service runs it)
  agentctl-smoke watch          check the deploys when they are due (the watch service runs it)
  agentctl-smoke resolve <url>  what a check saw, for the agent that fixes it (agentctl runs it)
  agentctl-smoke describe       what this plugin can do

Run them as agentctl plugin smoke <command>. It needs agentctl's deployed
event (README, "Deploys"), and Chrome or Chromium. Turn it on in
~/.config/agentctl/config.toml:

  [plugins.smoke]
  wait = 30            # seconds after the deploy before the check; default 30
  ship = true          # the agent that fixes a broken page ships, like --ship; default true
  notify_ok = false    # also a notification when a check passes; default false
  browser = ""         # Chrome or Chromium; default: Google Chrome, Chromium or Playwright's

  [plugins.smoke.repos."hanse/faktura"]   # GitHub owner/name
  url = "https://faktura.no"
  pages = ["/", "/login"]                 # default ["/"]
  env = "production"                      # the deploys to check; default production
  app = ""                                # only this app's deploys; default all
  ignore = ["ResizeObserver loop"]        # errors that do not count (Go regexps)
  command = "npx playwright test smoke"   # the main flow: runs in the repo's main checkout
                                          # with SMOKE_URL; a non-zero exit fails the check
`

// rawConfig is [plugins.smoke], which agentctl gives as JSON.
type rawConfig struct {
	Repos    map[string]rawRepo `json:"repos"`
	Wait     *int               `json:"wait"`
	Ship     *bool              `json:"ship"`
	NotifyOK bool               `json:"notify_ok"`
	Browser  string             `json:"browser"`
}

type rawRepo struct {
	URL     string   `json:"url"`
	Pages   []string `json:"pages"`
	Env     string   `json:"env"`
	App     string   `json:"app"`
	Ignore  []string `json:"ignore"`
	Command string   `json:"command"`
}

// config is the checked config.
type config struct {
	Repos    []repoConfig // sorted by name
	Wait     time.Duration
	Ship     bool
	NotifyOK bool
	Browser  string // "" finds one
}

// repoConfig is what to check in one repo.
type repoConfig struct {
	Name    string // GitHub owner/name, as in the config
	URL     string // without a / at the end
	Pages   []string
	Env     string
	App     string
	Ignore  []*regexp.Regexp
	Command string
}

var (
	repoNameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	// pageRe is a path on the app: it goes after the URL, so no host, no
	// space and no control characters.
	pageRe = regexp.MustCompile(`^/[^\s\\]*$`)
)

// waitMax is the longest wait: a deploy older than that is old news.
const waitMax = time.Hour

func loadConfig() (config, error) {
	var raw rawConfig
	if s := os.Getenv("AGENTCTL_PLUGIN_CONFIG"); s != "" {
		if err := json.Unmarshal([]byte(s), &raw); err != nil {
			return config{}, fmt.Errorf("the [plugins.smoke] config: %w", err)
		}
	}
	c := config{Wait: 30 * time.Second, Ship: true, NotifyOK: raw.NotifyOK, Browser: expandHome(strings.TrimSpace(raw.Browser))}
	if raw.Wait != nil {
		if *raw.Wait < 0 || time.Duration(*raw.Wait)*time.Second > waitMax {
			return c, fmt.Errorf("wait: %d is not 0 to %d seconds", *raw.Wait, int(waitMax.Seconds()))
		}
		c.Wait = time.Duration(*raw.Wait) * time.Second
	}
	if raw.Ship != nil {
		c.Ship = *raw.Ship
	}
	for name, r := range raw.Repos {
		name = strings.TrimSpace(name)
		if !repoNameRe.MatchString(name) {
			return c, fmt.Errorf(`repos: %q is no GitHub "owner/name"`, name)
		}
		rc := repoConfig{Name: name, Env: strings.TrimSpace(r.Env), App: strings.TrimSpace(r.App), Command: strings.TrimSpace(r.Command)}
		u, err := url.Parse(strings.TrimSpace(r.URL))
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
			return c, fmt.Errorf(`repos.%q: url %q is no http(s) address like "https://example.com"`, name, r.URL)
		}
		rc.URL = strings.TrimRight(u.String(), "/")
		for _, p := range r.Pages {
			p = strings.TrimSpace(p)
			if !pageRe.MatchString(p) || strings.HasPrefix(p, "//") {
				return c, fmt.Errorf(`repos.%q: page %q is no path like "/login"`, name, p)
			}
			if !slices.Contains(rc.Pages, p) {
				rc.Pages = append(rc.Pages, p)
			}
		}
		if len(rc.Pages) == 0 {
			rc.Pages = []string{"/"}
		}
		if len(rc.Pages) > pagesMax {
			return c, fmt.Errorf("repos.%q: %d pages; at most %d", name, len(rc.Pages), pagesMax)
		}
		if rc.Env == "" {
			rc.Env = "production"
		}
		for _, s := range r.Ignore {
			re, err := regexp.Compile(s)
			if err != nil {
				return c, fmt.Errorf("repos.%q: ignore %q: %w", name, s, err)
			}
			rc.Ignore = append(rc.Ignore, re)
		}
		c.Repos = append(c.Repos, rc)
	}
	slices.SortFunc(c.Repos, func(a, b repoConfig) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	for i := 1; i < len(c.Repos); i++ {
		if strings.EqualFold(c.Repos[i-1].Name, c.Repos[i].Name) {
			return c, fmt.Errorf("repos: %q is there twice", c.Repos[i].Name)
		}
	}
	return c, nil
}

// pagesMax is the most pages per repo: a check must end long before the
// next deploy.
const pagesMax = 20

// repo is the config of the repo with that GitHub owner/name.
func (c config) repo(name string) (repoConfig, bool) {
	for _, r := range c.Repos {
		if strings.EqualFold(r.Name, name) {
			return r, true
		}
	}
	return repoConfig{}, false
}

// pageURL is the address of one page of the app.
func (r repoConfig) pageURL(page string) string { return r.URL + page }

func expandHome(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, rest)
	}
	return p
}

// stateDir is where the plugin keeps its checks and their pages.
func stateDir() string {
	if d := os.Getenv("AGENTCTL_PLUGIN_STATE"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "agentctl", "plugins", "smoke")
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
			"events": []string{"deployed", "merged", "closed", "destroyed", "failed"},
			"urls":   []string{"^" + regexp.QuoteMeta(runURLPrefix)},
			"page":   "Smoke",
		})
	case "event":
		return handleEvent(w, cfg, stdin, stderr)
	case "watch":
		return watch(ctx, w, cfg, stdout, stderr)
	case "resolve":
		if len(args) != 2 {
			return fmt.Errorf("usage: agentctl-smoke resolve <url>")
		}
		res, err := resolve(args[1])
		if err != nil {
			return err
		}
		return enc.Encode(res)
	case "check":
		if len(args) != 2 {
			return fmt.Errorf("usage: agentctl plugin smoke check <owner/name>")
		}
		return checkNow(ctx, w, cfg, args[1], stdout)
	case "list":
		return list(stdout)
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

// doctor checks that a browser starts, and that agentctl knows the repos.
func doctor(ctx context.Context, w *world, cfg config) []doctorLine {
	if len(cfg.Repos) == 0 {
		return []doctorLine{{Text: "no repos to check", Fix: `add [plugins.smoke.repos."owner/name"] with url and pages`}}
	}
	var lines []doctorLine
	bin, err := w.findBrowser(cfg.Browser)
	if err == nil {
		err = w.tryBrowser(ctx, bin)
	}
	if err != nil {
		lines = append(lines, doctorLine{Text: "the browser: " + err.Error(), Fix: "install Google Chrome, or npx playwright install chromium-headless-shell, or set browser in [plugins.smoke]"})
	} else {
		lines = append(lines, doctorLine{OK: true, Text: "the browser: " + bin})
	}
	repos, err := w.repos(ctx)
	if err != nil {
		return append(lines, doctorLine{Text: err.Error(), Fix: "make install"})
	}
	for _, r := range cfg.Repos {
		if _, ok := localRepo(repos, r.Name); !ok {
			lines = append(lines, doctorLine{Text: fmt.Sprintf("%s: agentctl has no checkout of it, so a broken page starts no agent (and command cannot run)", r.Name), Fix: "agentctl repos lists them; the name is GitHub's owner/name"})
			continue
		}
		what := fmt.Sprintf("%s: %d pages on %s after %s deploys", r.Name, len(r.Pages), r.URL, r.Env)
		if r.Command != "" {
			what += ", and the command"
		}
		lines = append(lines, doctorLine{OK: true, Text: what})
	}
	return lines
}
