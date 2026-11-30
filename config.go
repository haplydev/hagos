package main

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// Config is merged from four layers, later wins:
//  1. ~/.config/agentctl/config.toml (top level)
//  2. ~/.config/agentctl/config.toml [repos.<repo name>]
//  3. <primary checkout>/.agentctl.toml
//  4. the options of the linked worktree (agentctl -c, see worktreeconfig.go)
type Config struct {
	Harness        string            `toml:"harness,omitempty"` // the agent CLI: claude-code, codex, pi-coding-agent, antigravity (old name: agent)
	Backend        string            `toml:"backend,omitempty"` // where agents run: "herdr" (default) or "rex" (a proof of concept)
	AgentArgs      []string          `toml:"agent_args,omitempty"`
	BranchPrefix   string            `toml:"branch_prefix,omitempty"`
	WorktreeDir    string            `toml:"worktree_dir,omitempty"`
	Base           string            `toml:"base,omitempty"`
	EnvFile        string            `toml:"env_file,omitempty"`
	Copy           []string          `toml:"copy,omitempty"`
	PortStride     int               `toml:"port_stride,omitempty"`
	Ports          map[string]int    `toml:"ports,omitempty"`
	Env            map[string]string `toml:"env,omitempty"`
	ReviewHarness  string            `toml:"review_harness,omitempty"` // old name: review_agent
	AutoReview     bool              `toml:"auto_review,omitempty"`
	AutoRounds     int               `toml:"auto_review_rounds,omitempty"`
	AutoShip       string            `toml:"auto_ship,omitempty"`        // the agent runs agentctl ship when done: true, draft or false
	AutoMerge      bool              `toml:"auto_merge,omitempty"`       // ship turns on GitHub's auto-merge for a new PR
	AutoGC         bool              `toml:"auto_gc,omitempty"`          // the watch service runs gc every hour, without asking
	AutoPRFeedback bool              `toml:"auto_pr_feedback,omitempty"` // the watch service hands PR comments to the agent (old name: pr_feedback)
	PRFeedbackBots []string          `toml:"pr_feedback_bots,omitempty"` // only these bots' PR comments go to the agent (empty: all bots)
	PRDescription  string            `toml:"pr_description,omitempty"`   // who writes the PR text: "agent" or "commits"
	SelfReview     bool              `toml:"self_review"`                // ship has the agent review its own change before a new PR
	Upload         string            `toml:"upload,omitempty"`           // not used any more; old configs still have it
	ReviewArgs     []string          `toml:"review_args,omitempty"`
	Dev            string            `toml:"dev,omitempty"`
	WebPort        string            `toml:"web_port,omitempty"`
	Browser        string            `toml:"browser,omitempty"` // where agentctl dev opens the app: "" (the Mac's browser) or "ladybird" (a pane in Rex)
	ProxyPort      int               `toml:"proxy_port,omitempty"`
	ProxyLocalhost bool              `toml:"proxy_localhost,omitempty"`
	HTTPS          bool              `toml:"https,omitempty"`
	HTTPSPort      int               `toml:"https_port,omitempty"`
	Files          map[string]string `toml:"files,omitempty"`
	Prepare        []string          `toml:"prepare,omitempty"`
	Setup          []string          `toml:"setup,omitempty"`
	Teardown       []string          `toml:"teardown,omitempty"`
	LinearTeams    []string          `toml:"linear_teams,omitempty"`
	SentryProjects []string          `toml:"sentry_projects,omitempty"`
	Prompts        map[string]string `toml:"prompts,omitempty"`
	ReposDirs      []string          `toml:"repos_dirs,omitempty"`
	DefaultRepo    string            `toml:"default_repo,omitempty"`
	NewReposDir    string            `toml:"new_repos_dir,omitempty"` // where the phone makes new repos (default: where most of your repos are)
	Path           string            `toml:"path,omitempty"`          // in [repos.<name>]: where the repo lives

	// Fleet (see fleet.go). default_machine and account also work per repo.
	DefaultMachine string                   `toml:"default_machine,omitempty"`
	Account        string                   `toml:"account,omitempty"` // only machines logged in to this account
	Machines       map[string]MachineConfig `toml:"machines,omitempty"`

	Loops map[string]LoopConfig `toml:"loops,omitempty"` // in [repos.<name>]: prompts the watch service runs on a timer (loop.go)

	Digest *DigestConfig `toml:"digest,omitempty"` // top level of the home config: a summary each morning of what changed (digest.go)

	Plugins map[string]map[string]any `toml:"plugins,omitempty"` // top level of this machine's own config.toml: programs that bring in work or hear what happened (plugin.go)

	RepoPaths  []string `toml:"-"` // every [repos.<name>] path, for finding repos from anywhere
	OldPushURL string   `toml:"-"` // push_url, which moved to [plugins.ntfy]: doctor says so
	Sources    []string `toml:"-"` // the files (and sections) this config was read from

	portsSet bool   // true when some layer defined [ports], which turns off auto-detection
	layer    string // the file being applied: "hub" (hub.toml), "own" (config.toml) "local" (.agentctl.toml) or "worktree" (-c)
}

func defaultConfig() Config {
	return Config{
		Harness:       "claude-code",
		BranchPrefix:  userPrefix(),
		WorktreeDir:   ".worktrees",
		EnvFile:       ".env",
		Copy:          []string{".env", ".env.local"},
		PortStride:    10,
		ProxyPort:     80,
		HTTPSPort:     443,
		AutoRounds:    2,
		PRDescription: "agent",
		SelfReview:    true,
		Files:         map[string]string{},
		Ports:         map[string]int{},
		Env:           map[string]string{},
		Prompts:       map[string]string{},
		Machines:      map[string]MachineConfig{},
		Loops:         map[string]LoopConfig{},
		ReposDirs:     []string{"~/dev", "~/src", "~/code", "~/projects"},
	}
}

// userPrefix is "<login name>/", the default start of every branch name.
func userPrefix() string {
	if p, ok := os.LookupEnv("AGENTCTL_BRANCH_PREFIX"); ok {
		return p // a hub's: see Machine.agentctlCommand
	}
	name := os.Getenv("USER")
	if u, err := user.Current(); err == nil && u.Username != "" {
		name = u.Username
	}
	if name = slugify(name, 30); name == "" {
		return ""
	}
	return name + "/"
}

func configHome() string {
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "agentctl")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "agentctl")
}

// hubConfigFile is the config a hub pushed to this machine (agentctl
// machine sync). It is read before config.toml, so the machine's own config
// wins.
const hubConfigFile = "hub.toml"

// loadConfig gives the repo's config and a *worktreeConfigError when only the
// worktree's own options do not load.
func loadConfig(r *Repo) (Config, error) {
	cfg := defaultConfig()

	cfg.layer = "hub"
	if err := cfg.applyHome(filepath.Join(configHome(), hubConfigFile), r); err != nil {
		return cfg, err
	}
	// The digest comes from the machine whose own config has it, not from
	// every machine the hub's config went to.
	cfg.Digest = nil
	cfg.Plugins = nil   // and plugins, or every machine would start the same work
	cfg.OldPushURL = "" // it only counted in a machine's own config
	cfg.layer = "own"
	if err := cfg.applyHome(filepath.Join(configHome(), "config.toml"), r); err != nil {
		return cfg, err
	}
	if r.Primary == "" {
		cfg.loopTemplates()
		return cfg, nil // outside a repo: only the home config applies
	}
	cfg.layer = "local"
	local := filepath.Join(r.Primary, ".agentctl.toml")
	if data, err := os.ReadFile(local); err == nil {
		var raw map[string]toml.Primitive
		md, err := toml.Decode(string(data), &raw)
		if err != nil {
			return cfg, fmt.Errorf("%s: %w", local, err)
		}
		if err := cfg.apply(md, raw); err != nil {
			return cfg, fmt.Errorf("%s: %w", local, err)
		}
		cfg.Sources = append(cfg.Sources, local)
	}
	if r.linked() {
		if err := cfg.loadWorktreeLayer(r.Checkout); err != nil {
			// Some of it may be applied already.
			if base, baseErr := loadConfig(r.primary()); baseErr == nil {
				cfg = base
			}
			return cfg, err
		}
	}
	cfg.loopTemplates()
	return cfg, nil
}

// loopTemplates fills in each loop's defaults from its prompt file, once
// every config file has had its say.
func (cfg *Config) loopTemplates() {
	for name, l := range cfg.Loops {
		l.applyTemplate()
		cfg.Loops[name] = l
	}
}

// applyHome applies a home config file (missing is fine): its top level,
// then the [repos.<name>] section for r.
func (cfg *Config) applyHome(global string, r *Repo) error {
	data, err := os.ReadFile(global)
	if err != nil {
		return nil
	}
	var raw map[string]toml.Primitive
	md, err := toml.Decode(string(data), &raw)
	if err != nil {
		return fmt.Errorf("%s: %w", global, err)
	}
	if _, ok := raw["loops"]; ok {
		return fmt.Errorf("%s: loops belong to a repo: [repos.<name>.loops.<loop>]", global)
	}
	if err := cfg.apply(md, raw); err != nil {
		return fmt.Errorf("%s: %w", global, err)
	}
	cfg.Sources = append(cfg.Sources, global)
	p, ok := raw["repos"]
	if !ok {
		return nil
	}
	var repos map[string]map[string]toml.Primitive
	if err := md.PrimitiveDecode(p, &repos); err != nil {
		return fmt.Errorf("%s: repos: %w", global, err)
	}
	for _, name := range sortedKeys(repos) {
		if p, ok := repos[name]["path"]; ok {
			var path string
			if err := md.PrimitiveDecode(p, &path); err == nil {
				cfg.RepoPaths = append(cfg.RepoPaths, path)
			}
		}
	}
	for _, name := range sortedKeys(repos) {
		if _, ok := repos[name]["digest"]; ok {
			return fmt.Errorf("%s: repos.%s: digest is for all repos: put [digest] at the top level", global, name)
		}
		if _, ok := repos[name]["plugins"]; ok {
			return fmt.Errorf("%s: repos.%s: plugins are for all repos: put [plugins.<name>] at the top level", global, name)
		}
	}
	if rc, ok := repos[r.Name]; ok && r.Name != "" {
		if err := cfg.apply(md, rc); err != nil {
			return fmt.Errorf("%s: repos.%s: %w", global, r.Name, err)
		}
		cfg.Sources = append(cfg.Sources, global+" [repos."+r.Name+"]")
	}
	return nil
}

// apply overwrites only the keys a layer defines. Tables ([ports], [env],
// [prompts]) are merged key by key.
func (c *Config) apply(md toml.MetaData, raw map[string]toml.Primitive) error {
	if c.layer == "worktree" {
		if err := checkPerWorktree(raw); err != nil {
			return err
		}
	}
	v := reflect.ValueOf(c).Elem()
	t := v.Type()
	known := map[string]bool{"repos": true, "pr_feedback": true, "push_url": true, "agent": true, "review_agent": true}
	// The old names of harness and review_harness; the new names win.
	for old, to := range map[string]*string{"agent": &c.Harness, "review_agent": &c.ReviewHarness} {
		if p, ok := raw[old]; ok {
			if err := md.PrimitiveDecode(p, to); err != nil {
				return fmt.Errorf("%s: %w", old, err)
			}
		}
	}
	if p, ok := raw["push_url"]; ok { // moved to [plugins.ntfy]; doctor says how
		if err := md.PrimitiveDecode(p, &c.OldPushURL); err != nil {
			return fmt.Errorf("push_url: %w", err)
		}
	}
	if p, ok := raw["pr_feedback"]; ok { // the old name of auto_pr_feedback; auto_pr_feedback wins
		if err := md.PrimitiveDecode(p, &c.AutoPRFeedback); err != nil {
			return fmt.Errorf("pr_feedback: %w", err)
		}
	}
	for i := 0; i < t.NumField(); i++ {
		key, _, _ := strings.Cut(t.Field(i).Tag.Get("toml"), ",")
		if key == "" || key == "-" {
			continue
		}
		known[key] = true
		p, ok := raw[key]
		if !ok {
			continue
		}
		field := v.Field(i)
		if key == "loops" {
			if err := c.applyLoops(md, p); err != nil {
				return fmt.Errorf("loops.%w", err)
			}
			continue
		}
		if key == "digest" {
			if c.layer == "local" {
				return errors.New("digest belongs in the home config, not in .agentctl.toml")
			}
			var d DigestConfig
			if err := md.PrimitiveDecode(p, &d); err != nil {
				return fmt.Errorf("digest: %w", err)
			}
			if err := d.check(); err != nil {
				return fmt.Errorf("digest.%w", err)
			}
			c.Digest = &d
			continue
		}
		if key == "plugins" && c.layer == "local" {
			return errors.New("plugins belong in the home config, not in .agentctl.toml: a repo must not make you run programs")
		}
		if key == "auto_ship" { // true / false, or "draft"
			var s any
			if err := md.PrimitiveDecode(p, &s); err != nil {
				return fmt.Errorf("auto_ship: %w", err)
			}
			if c.AutoShip = fmt.Sprint(s); !slices.Contains([]string{"true", "false", "draft"}, c.AutoShip) {
				return fmt.Errorf("auto_ship: %q is not true, false or draft", c.AutoShip)
			}
			continue
		}
		if field.Kind() == reflect.Map {
			fresh := reflect.New(field.Type())
			if err := md.PrimitiveDecode(p, fresh.Interface()); err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			if field.IsNil() {
				field.Set(reflect.MakeMap(field.Type()))
			}
			iter := fresh.Elem().MapRange()
			for iter.Next() {
				field.SetMapIndex(iter.Key(), iter.Value())
			}
			if key == "ports" {
				c.portsSet = true
			}
			continue
		}
		if err := md.PrimitiveDecode(p, field.Addr().Interface()); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
	}
	for k := range raw {
		if !known[k] {
			return fmt.Errorf("unknown key %q", k)
		}
	}
	// "claude", "pi" and "agy" were the names before.
	c.Harness, c.ReviewHarness = harnessName(c.Harness), harnessName(c.ReviewHarness)
	return nil
}

// shipCommand is what the agent runs when it is done (auto_ship), or "".
func (c Config) shipCommand() string {
	switch c.AutoShip {
	case "true":
		return "agentctl ship"
	case "draft":
		return "agentctl ship --draft"
	}
	return ""
}

func (c Config) worktreeRoot(r *Repo) string {
	dir := expandHome(strings.ReplaceAll(c.WorktreeDir, "{repo}", r.Name))
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(r.Primary, dir)
	}
	return dir
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, strings.TrimPrefix(p, "~"))
	}
	return p
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// expand replaces {name} placeholders. Unknown placeholders are left alone.
func expand(s string, vars map[string]string) string {
	for k, v := range vars {
		s = strings.ReplaceAll(s, "{"+k+"}", v)
	}
	return s
}

// templateVars are the placeholders every command and template can use.
// {env.NAME} comes from the primary checkout's env files, so worktrees can
// follow settings like a TENANT or REGION.
func templateVars(r *Repo, cfg Config, worktree, branch, slug string) map[string]string {
	vars := map[string]string{"repo": r.Name, "primary": r.Primary, "worktree": worktree, "branch": branch, "slug": slug,
		"host": hostName(r.Name, worktree)}
	if samePath(worktree, r.Primary) {
		vars["host"] = mainHostName(r.Name)
	}
	vars["url"] = cfg.webURL(vars["host"])
	if st, shared := loadShare(worktree); shared {
		vars["url"] = st.URL // shared on the tailnet: the app uses that address
	}
	for _, name := range append(append([]string{}, cfg.EnvFile), cfg.Copy...) {
		for k, v := range readEnv(filepath.Join(r.Primary, name)) {
			vars["env."+k] = v
		}
	}
	return vars
}

// hostName is the local name a worktree's app is served on, like
// eng-123.myapp.local. See proxy.go.
func hostName(repo, worktree string) string {
	return slugify(filepath.Base(worktree), 50) + "." + slugify(repo, 30) + ".local"
}

// mainHostName is the local name of the main checkout's app.
func mainHostName(repo string) string {
	return "main." + slugify(repo, 30) + ".local"
}

// webURL is where the app of a worktree can be opened through the proxy:
// https when the repo has https = true, else http.
func (c Config) webURL(host string) string {
	switch {
	case c.HTTPS && c.HTTPSPort == 443:
		return "https://" + host
	case c.HTTPS:
		return fmt.Sprintf("https://%s:%d", host, c.HTTPSPort)
	case c.ProxyPort == 80:
		return "http://" + host
	}
	return fmt.Sprintf("http://%s:%d", host, c.ProxyPort)
}

// writeFiles writes the [files] templates into a worktree and keeps them out
// of git status.
func writeFiles(r *Repo, cfg Config, worktree string, vars map[string]string) error {
	if samePath(worktree, r.Primary) {
		return nil // [files] are per worktree; the main checkout keeps its own
	}
	for _, name := range sortedKeys(cfg.Files) {
		if err := writeIn(worktree, name, []byte(expand(cfg.Files[name], vars)), 0o644); err != nil {
			return err
		}
		if err := r.ExcludePath(worktree, name); err != nil {
			return err
		}
	}
	return nil
}
