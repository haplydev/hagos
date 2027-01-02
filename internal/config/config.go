package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/BurntSushi/toml"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/githubapp"
	"github.com/haplydev/hagos/internal/harness"
)

// Config is merged from four layers, later wins:
//  1. ~/.config/hagos/config.toml (top level)
//  2. ~/.config/hagos/config.toml [repos.<repo name>]
//  3. <primary checkout>/hagos.toml (or .hagos.toml, see RepoConfigPath)
//  4. the options of the linked worktree (hagos -c, see worktree.go)
type Config struct {
	Harness        string            `toml:"harness,omitempty"` // the agent CLI: claude-code, codex, pi-coding-agent, antigravity, grok-build
	Backend        string            `toml:"backend,omitempty"` // where agents run: "herdr" (default), "rex", or "plain" (no multiplexer)
	AgentArgs      []string          `toml:"agent_args,omitempty"`
	BranchPrefix   string            `toml:"branch_prefix,omitempty"`
	WorktreeDir    string            `toml:"worktree_dir,omitempty"`
	Base           string            `toml:"base,omitempty"`
	EnvFile        string            `toml:"env_file,omitempty"`
	Copy           []string          `toml:"copy,omitempty"`
	PortStride     int               `toml:"port_stride,omitempty"`
	Ports          map[string]int    `toml:"ports,omitempty"`
	Env            map[string]string `toml:"env,omitempty"`
	ReviewHarness  string            `toml:"review_harness,omitempty"`
	AutoReview     bool              `toml:"auto_review,omitempty"`
	AutoRounds     int               `toml:"auto_review_rounds,omitempty"`
	AutoCheckFixes bool              `toml:"auto_review_fixes"`          // after the last round, one check of the fixes for its findings (default true)
	AutoShip       string            `toml:"auto_ship,omitempty"`        // the agent runs hagos ship when done: true, draft or false
	AutoMerge      bool              `toml:"auto_merge,omitempty"`       // the watch merges a new PR once it is settled (merge.go)
	MergeChecks    []string          `toml:"merge_checks,omitempty"`     // checks on GitHub that must pass before auto_merge merges (see OwnMergeRule)
	MergeCommand   string            `toml:"merge_command,omitempty"`    // a command that must pass on the PR's commit before auto_merge merges
	MaxChildren    int               `toml:"max_children,omitempty"`     // child agents one agent may have open at once (#144); more wait in the queue; 0: none
	AutoGC         bool              `toml:"auto_gc,omitempty"`          // the watch service runs gc without asking: right after a PR ends, and every hour
	AutoPRFeedback bool              `toml:"auto_pr_feedback,omitempty"` // the watch service hands PR comments to the agent
	AutoFixChecks  bool              `toml:"auto_fix_checks,omitempty"`  // the watch service hands failed PR checks to the author
	AutoFixMain    bool              `toml:"auto_fix_main,omitempty"`    // the watch service starts an agent when a merge breaks the checks of the default branch
	PullOnMerge    bool              `toml:"pull_on_merge"`              // the watch service fast-forwards the main checkout's branch after a PR merges into it (default true)
	Autonomy       string            `toml:"autonomy,omitempty"`         // the most unattended work may do: local, draft, pr or automerge (see autonomy.go)
	PlanGate       string            `toml:"plan_gate,omitempty"`        // which work writes a plan first and waits: off, unattended or all (see plangate.go)
	PRFeedbackBots []string          `toml:"pr_feedback_bots,omitempty"` // only these bots' PR comments go to the agent (empty: all bots but Hagos' own)
	PRDescription  string            `toml:"pr_description,omitempty"`   // who writes the PR text: "agent" or "commits"
	SelfReview     bool              `toml:"self_review"`                // ship has the agent review its own change before a new PR
	Upload         string            `toml:"upload,omitempty"`           // not used any more; old configs still have it
	ReviewArgs     []string          `toml:"review_args,omitempty"`
	Dev            string            `toml:"dev,omitempty"`
	WebPort        string            `toml:"web_port,omitempty"`
	Build          string            `toml:"build,omitempty"`   // builds the npm packages of the repo, before hagos workstream dev packs them for an app
	Browser        string            `toml:"browser,omitempty"` // where hagos dev opens the app: "" (the Mac's browser), "ladybird" (a pane in Rex) or "none" (nowhere, like --no-open)
	ProxyPort      int               `toml:"proxy_port,omitempty"`
	ProxyLocalhost bool              `toml:"proxy_localhost,omitempty"`
	HTTPS          bool              `toml:"https,omitempty"`
	HTTPSPort      int               `toml:"https_port,omitempty"`
	Files          map[string]string `toml:"files,omitempty"`
	Prepare        []string          `toml:"prepare,omitempty"`
	Setup          []string          `toml:"setup,omitempty"`
	Mise           bool              `toml:"mise"` // run mise install in a new worktree when the repo lists tools for mise (default true)
	Teardown       []string          `toml:"teardown,omitempty"`
	LinearTeams    []string          `toml:"linear_teams,omitempty"`
	SentryProjects []string          `toml:"sentry_projects,omitempty"`
	Prompts        map[string]string `toml:"prompts,omitempty"`
	ReposDirs      []string          `toml:"repos_dirs,omitempty"`
	DefaultRepo    string            `toml:"default_repo,omitempty"`
	RepoRoutes     map[string]string `toml:"repo_routes,omitempty"`   // phrases to repos, for starts outside a checkout
	NewReposDir    string            `toml:"new_repos_dir,omitempty"` // where the phone makes new repos (default: where most of your repos are)
	Path           string            `toml:"path,omitempty"`          // in [repos.<name>]: where the repo lives

	// Fleet (see internal/fleet). default_machine and account also work per repo.
	DefaultMachine string                   `toml:"default_machine,omitempty"`
	Account        string                   `toml:"account,omitempty"` // only machines logged in to this account
	APIListen      string                   `toml:"api_listen,omitempty"`
	Machines       map[string]MachineConfig `toml:"machines,omitempty"`

	Loops map[string]LoopConfig `toml:"loops,omitempty"` // in [repos.<name>]: prompts the watch service runs on a timer

	GitHubApp githubapp.Config `toml:"github_app,omitempty"` // identity shared by plugins on this machine

	Voice VoiceConfig `toml:"voice,omitempty"` // calls with Hagos, on the hub that has it in its own config.toml (voice.go)

	Plugins map[string]map[string]any `toml:"plugins,omitempty"` // top level of this machine's own config.toml: programs that bring in work or hear what happened

	Pools map[string]PoolConfig `toml:"pools,omitempty"` // top level of the hub's own config.toml: machines made and deleted for the queue (pool.go)

	RepoPaths []string `toml:"-"` // every [repos.<name>] path, for finding repos from anywhere
	Sources   []string `toml:"-"` // the files (and sections) this config was read from
	// Ignored are the keys of hub.toml this Hagos does not know, like
	// "repos.app.new_key". A hub with a newer Hagos may write them; they
	// are skipped so this machine keeps working. Warn about them.
	Ignored []string `toml:"-"`

	AutonomyFrom  string   `toml:"-"` // the file (and section) autonomy came from; "" for the default
	AutonomyRaise []string `toml:"-"` // hagos.toml or -c asked for more autonomy, which they cannot give
	PlanGateFrom  string   `toml:"-"` // the file (and section) plan_gate came from; "" for the default
	PlanGateLower []string `toml:"-"` // hagos.toml or -c asked for less plan_gate, which they cannot give

	PortsSet  bool   `toml:"-"` // true when some layer defined [ports], which turns off auto-detection
	layer     string // the file being applied: "hub" (hub.toml), "own" (config.toml) "local" (hagos.toml) or "worktree" (-c)
	localName string // the name of the repo's own config file: hagos.toml, .hagos.toml or .agentctl.toml
	table     string // the section being applied, like "repos.app" ("" for the top level)
	file      string // the repo file being applied, like "repos/app.toml" ("" for the others)
}

// Default returns the default Config before any files are applied.
func Default() Config {
	return Config{
		Harness:        "claude-code",
		BranchPrefix:   UserPrefix(),
		WorktreeDir:    ".worktrees",
		EnvFile:        ".env",
		Copy:           []string{".env", ".env.local"},
		PortStride:     10,
		ProxyPort:      80,
		HTTPSPort:      443,
		AutoRounds:     2,
		AutoCheckFixes: true,
		PRDescription:  "agent",
		SelfReview:     true,
		Mise:           true,
		PullOnMerge:    true,
		MaxChildren:    5,
		Voice:          DefaultVoice(),
		Files:          map[string]string{},
		Ports:          map[string]int{},
		Env:            map[string]string{},
		Prompts:        map[string]string{},
		Machines:       map[string]MachineConfig{},
		Loops:          map[string]LoopConfig{},
		ReposDirs:      []string{"~/dev", "~/src", "~/code", "~/projects"},
	}
}

// UserPrefix is "<login name>/", the default start of every branch name.
func UserPrefix() string {
	if p, ok := LookupEnv("HAGOS_BRANCH_PREFIX"); ok {
		return p // a hub's: see fleet.Machine.HagosCommand
	}
	name := os.Getenv("USER")
	if u, err := user.Current(); err == nil && u.Username != "" {
		name = u.Username
	}
	if name = Slugify(name, 30); name == "" {
		return ""
	}
	return name + "/"
}

// ConfigHome is ~/.config/hagos (or $XDG_CONFIG_HOME/hagos).
func ConfigHome() string {
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "hagos")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "hagos")
}

// HubConfigFile is the config a hub pushed to this machine (Hagos
// machine sync). It is read before config.toml, so the machine's own config
// wins.
const HubConfigFile = "hub.toml"

// Load gives the repo's config and a *WorktreeConfigError when only the
// worktree's own options do not load.
func Load(r *git.Repo) (Config, error) {
	if r == nil {
		r = &git.Repo{}
	}
	cfg := Default()

	cfg.layer = "hub"
	if _, err := cfg.applyHome(filepath.Join(ConfigHome(), HubConfigFile), r); err != nil {
		return cfg, err
	}
	// Plugins come from the machine whose own config has them, not from
	// every machine the hub's config went to, or every machine would start
	// the same work (and send the same digest).
	cfg.Plugins = nil
	// The same for repo_routes, pools and api_listen: only the hub uses them, not the
	// machines its config went to. (hubOnly: a hub does not send them.)
	cfg.RepoRoutes = nil
	cfg.Pools = nil
	cfg.APIListen = ""
	cfg.layer = "own"
	inHome, err := cfg.applyHome(filepath.Join(ConfigHome(), "config.toml"), r)
	if err != nil {
		return cfg, err
	}
	if err := cfg.applyRepoFiles(r, inHome); err != nil {
		return cfg, err
	}
	if r.Primary == "" {
		cfg.loopTemplates()
		return cfg, nil // outside a repo: only the home config applies
	}
	cfg.layer = "local"
	// Only a file RepoConfigFiles finds: RepoConfigPath gives hagos.toml
	// also when none is there, and that may be a folder.
	if found := RepoConfigFiles(r.Primary); len(found) > 0 {
		local := found[0]
		cfg.localName = filepath.Base(local)
		if err := cfg.applyLocal(local); err != nil {
			return cfg, fmt.Errorf("%s: %w", local, err)
		}
	}
	if r.Linked() {
		if err := cfg.LoadWorktreeLayer(r.Checkout); err != nil {
			// Some of it may be applied already.
			if base, baseErr := Load(r.PrimaryRepo()); baseErr == nil {
				cfg = base
			}
			return cfg, err
		}
	}
	cfg.loopTemplates()
	return cfg, nil
}

// applyLocal applies the repo's own config file. Gone since it was found
// (removed just now) is the same as not there.
func (cfg *Config) applyLocal(local string) error {
	data, err := os.ReadFile(local)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var raw map[string]toml.Primitive
	md, err := toml.Decode(string(data), &raw)
	if err != nil {
		return err
	}
	if err := cfg.apply(md, raw); err != nil {
		return err
	}
	cfg.Sources = append(cfg.Sources, local)
	return nil
}

// loopTemplates fills in each loop's defaults from its prompt file, once
// every config file has had its say.
func (cfg *Config) loopTemplates() {
	for name, l := range cfg.Loops {
		l.ApplyTemplate()
		var u LoopConfig
		if l.under != nil {
			u = *l.under
		}
		u.PromptFile = l.PromptFile
		u.ApplyTemplate()
		l.under = &u
		cfg.Loops[name] = l
	}
}

// applyHome applies a home config file (missing is fine): its top level,
// then the [repos.<name>] section for r. It gives the names of all its
// [repos.<name>] sections.
func (cfg *Config) applyHome(global string, r *git.Repo) ([]string, error) {
	data, err := os.ReadFile(global)
	if err != nil {
		return nil, nil
	}
	var raw map[string]toml.Primitive
	md, err := toml.Decode(string(data), &raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", global, err)
	}
	if _, ok := raw["loops"]; ok {
		return nil, fmt.Errorf("%s: loops belong to a repo: [repos.<name>.loops.<loop>]", global)
	}
	if err := cfg.apply(md, raw); err != nil {
		return nil, fmt.Errorf("%s: %w", global, err)
	}
	cfg.Sources = append(cfg.Sources, global)
	p, ok := raw["repos"]
	if !ok {
		return nil, nil
	}
	var tables map[string]map[string]toml.Primitive
	if err := md.PrimitiveDecode(p, &tables); err != nil {
		return nil, fmt.Errorf("%s: repos: %w", global, err)
	}
	for _, name := range SortedKeys(tables) {
		if p, ok := tables[name]["path"]; ok {
			var path string
			if err := md.PrimitiveDecode(p, &path); err == nil {
				cfg.RepoPaths = append(cfg.RepoPaths, path)
			}
		}
	}
	for _, name := range SortedKeys(tables) {
		if _, ok := tables[name]["repo_routes"]; ok {
			return nil, fmt.Errorf("%s: repos.%s: put [repo_routes] at the top level", global, name)
		}
		if _, ok := tables[name]["github_app"]; ok {
			return nil, fmt.Errorf("%s: repos.%s: put [github_app] at the top level of config.toml", global, name)
		}
		if _, ok := tables[name]["voice"]; ok {
			return nil, fmt.Errorf("%s: repos.%s: put [voice] at the top level of config.toml", global, name)
		}
		if _, ok := tables[name]["plugins"]; ok {
			return nil, fmt.Errorf("%s: repos.%s: plugins are for all repos: put [plugins.<name>] at the top level", global, name)
		}
		if _, ok := tables[name]["pools"]; ok {
			return nil, fmt.Errorf("%s: repos.%s: pools are for all repos: put [pools.<name>] at the top level (repos = [...] in it limits a pool to some repos)", global, name)
		}
	}
	if rc, ok := tables[r.Name]; ok && r.Name != "" {
		cfg.table = "repos." + r.Name
		err := cfg.apply(md, rc)
		cfg.table = ""
		if err != nil {
			return nil, fmt.Errorf("%s: repos.%s: %w", global, r.Name, err)
		}
		cfg.Sources = append(cfg.Sources, global+" [repos."+r.Name+"]")
	}
	return SortedKeys(tables), nil
}

// removed are keys that went in 2026-12 (#146), and what to write
// instead. They are unknown keys; the error says what they are now.
var removed = map[string]string{
	"agent":        "harness",
	"review_agent": "review_harness",
	"pr_feedback":  "auto_pr_feedback",
	"digest":       "[plugins.digest]",
	"push_url":     "topic_url in [plugins.ntfy]",
}

// unknownKey is the error for a key no setting has.
func unknownKey(key string) error {
	if now, ok := removed[key]; ok {
		return fmt.Errorf("unknown key %q (it is %s now)", key, now)
	}
	return fmt.Errorf("unknown key %q", key)
}

// apply overwrites only the keys a layer defines. Tables ([ports], [env],
// [prompts]) are merged key by key.
func (c *Config) apply(md toml.MetaData, raw map[string]toml.Primitive) error {
	if c.layer == "worktree" {
		if err := CheckPerWorktree(raw); err != nil {
			return err
		}
	}
	v := reflect.ValueOf(c).Elem()
	t := v.Type()
	known := map[string]bool{"repos": true}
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
		if key == "repo_routes" && c.layer == "local" {
			return errors.New("put [repo_routes] at the top level of the home config")
		}
		if key == "github_app" {
			if c.layer == "hub" {
				continue // a synced config cannot choose the local signing identity
			}
			if c.layer != "own" || c.table != "" {
				return errors.New("put [github_app] at the top level of the home config")
			}
			var settings map[string]toml.Primitive
			if err := md.PrimitiveDecode(p, &settings); err != nil {
				return fmt.Errorf("github_app: %w", err)
			}
			for k := range settings {
				if k != "id" && k != "slug" {
					return fmt.Errorf("github_app: unknown key %q", k)
				}
			}
			if err := md.PrimitiveDecode(p, &c.GitHubApp); err != nil {
				return fmt.Errorf("github_app: %w", err)
			}
			if err := c.GitHubApp.Validate(); err != nil {
				return err
			}
			c.GitHubApp.KeyFile = filepath.Join(ConfigHome(), "github-apps", c.GitHubApp.Slug+".pem")
			continue
		}
		if key == "voice" {
			if err := c.applyVoice(md, p); err != nil {
				return err
			}
			continue
		}
		if key == "plugins" && c.layer == "local" {
			return errors.New("plugins belong in the home config, not in " + c.from() + ": a repo must not make you run programs")
		}
		if key == "pools" && c.layer == "local" {
			return errors.New("pools belong in the home config, not in " + c.from() + ": a repo must not make you run programs")
		}
		if (key == "merge_checks" || key == "merge_command") && c.layer == "local" {
			return fmt.Errorf("%s belongs in the home config, not in %s: an agent can write that file, and must not choose what its own PR has to pass", key, c.from())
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
		if key == "autonomy" {
			var level string
			if err := md.PrimitiveDecode(p, &level); err != nil {
				return fmt.Errorf("autonomy: %w", err)
			}
			if err := c.setAutonomy(level); err != nil {
				return err
			}
			continue
		}
		if key == "plan_gate" {
			var level string
			if err := md.PrimitiveDecode(p, &level); err != nil {
				return fmt.Errorf("plan_gate: %w", err)
			}
			if err := c.setPlanGate(level); err != nil {
				return err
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
			if key == "repo_routes" {
				for phrase, repo := range c.RepoRoutes {
					if strings.TrimSpace(phrase) == "" || strings.TrimSpace(repo) == "" {
						return errors.New("repo_routes needs a nonempty phrase and repo for each entry")
					}
				}
			}
			if key == "ports" {
				c.PortsSet = true
			}
			if key == "machines" {
				for _, name := range SortedKeys(c.Machines) {
					if load := c.Machines[name].MaxLoad; load != nil {
						if err := CheckMaxLoad(*load); err != nil {
							return fmt.Errorf("machines.%s: max_load: %w", name, err)
						}
					}
				}
			}
			if key == "pools" && c.layer != "hub" { // a hub's pools are dropped
				if err := unknownPoolKey(md, p); err != nil {
					return err
				}
				for _, name := range SortedKeys(c.Pools) {
					if err := checkPool(name, c.Pools[name]); err != nil {
						return err
					}
				}
			}
			continue
		}
		if err := md.PrimitiveDecode(p, field.Addr().Interface()); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
	}
	for _, k := range SortedKeys(raw) {
		if !known[k] && !c.skipUnknown(k) {
			return unknownKey(k)
		}
	}
	for _, name := range c.MergeChecks {
		if strings.TrimSpace(name) == "" {
			return errors.New("merge_checks: a check has no name")
		}
	}
	c.MergeCommand = strings.TrimSpace(c.MergeCommand)
	if err := c.checkPieceURLs(); err != nil {
		return err
	}

	// "claude", "pi" and "agy" were the names before.
	c.Harness, c.ReviewHarness = harness.Name(c.Harness), harness.Name(c.ReviewHarness)
	return nil
}

// skipUnknown tells whether key, which no setting has, is skipped instead of
// an error. Only hub.toml's are: it comes from the hub, which may have a
// newer Hagos, and a new key there must not stop this machine. In your
// own files an unknown key is a typo. key is relative to the section being
// applied ("loops.nightly.x" in [repos.app] is "repos.app.loops.nightly.x").
func (c *Config) skipUnknown(key string) bool {
	if c.layer != "hub" {
		return false
	}
	if c.table != "" {
		key = c.table + "." + key
	}
	c.Ignored = append(c.Ignored, key)
	return true
}

// ShowKeys joins keys for a message, with a key that has control characters
// quoted: a quoted TOML key may hold anything, and it must not reach the
// terminal as it is.
func ShowKeys(keys []string) string {
	shown := make([]string, len(keys))
	for i, k := range keys {
		shown[i] = k
		if strings.ContainsFunc(k, func(r rune) bool { return !unicode.IsPrint(r) }) {
			shown[i] = strconv.Quote(k)
		}
	}
	return strings.Join(shown, ", ")
}

// Kind is the herdr agent kind of the configured harness.
func (c Config) Kind() string { return harness.Kind(c.Harness) }

// ShipCommand is what the agent runs when it is done (auto_ship, cut down
// to the autonomy level), or "".
func (c Config) ShipCommand() string {
	switch c.CapShip(c.AutoShip) {
	case "true":
		return "hagos ship"
	case "draft":
		return "hagos ship --draft"
	}
	return ""
}

// WorktreeRoot returns the directory where worktrees of r live.
func (c Config) WorktreeRoot(r *git.Repo) string {
	dir := ExpandHome(strings.ReplaceAll(c.WorktreeDir, "{repo}", r.Name))
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(r.Primary, dir)
	}
	return dir
}

// Expand replaces {name} placeholders, and {ws.api.url:...} (pieceURL).
// Unknown placeholders are left alone.
func Expand(s string, vars map[string]string) string {
	s = expandPieceURLs(s, vars)
	for k, v := range vars {
		s = strings.ReplaceAll(s, "{"+k+"}", v)
	}
	return s
}

// TemplateVars are the placeholders every command and template can use.
// {env.NAME} comes from the primary checkout's env files, so worktrees can
// follow settings like a TENANT or REGION.
func TemplateVars(r *git.Repo, cfg Config, worktree, branch, slug string) map[string]string {
	vars := map[string]string{
		"repo": r.Name, "primary": r.Primary, "worktree": worktree, "branch": branch, "slug": slug,
		"host": HostName(r.Name, worktree),
	}
	if SamePath(worktree, r.Primary) {
		vars["host"] = MainHostName(r.Name)
	}
	vars["url"] = cfg.WebURL(vars["host"])
	if st, shared := LoadShare(worktree); shared {
		vars["url"] = st.URL // shared on the tailnet: the app uses that address
	}
	if st, ok := LoadStreamDev(worktree); ok {
		for repo, url := range st.URLs {
			vars[pieceURLVar(repo)] = url
		}
	}
	for _, name := range append(append([]string{}, cfg.EnvFile), cfg.Copy...) {
		for k, v := range ReadEnv(filepath.Join(r.Primary, name)) {
			vars["env."+k] = v
		}
	}
	return vars
}

// HostName is the local name a worktree's app is served on, like
// eng-123.myapp.local. See internal/proxy.
func HostName(repo, worktree string) string {
	return Slugify(filepath.Base(worktree), 50) + "." + Slugify(repo, 30) + ".local"
}

// MainHostName is the local name of the main checkout's app.
func MainHostName(repo string) string {
	return "main." + Slugify(repo, 30) + ".local"
}

// WebURL is where the app of a worktree can be opened through the proxy:
// https when the repo has https = true, else http.
func (c Config) WebURL(host string) string {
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

// WriteFiles writes the [files] templates into a worktree and keeps them out
// of git status.
func WriteFiles(r *git.Repo, cfg Config, worktree string, vars map[string]string) error {
	if SamePath(worktree, r.Primary) {
		return nil // [files] are per worktree; the main checkout keeps its own
	}
	for _, name := range SortedKeys(cfg.Files) {
		if err := git.WriteIn(worktree, name, []byte(Expand(cfg.Files[name], vars)), 0o644); err != nil {
			return err
		}
		if err := r.ExcludePath(worktree, name); err != nil {
			return err
		}
	}
	return nil
}

// KnownRepo is a primary checkout Hagos can start agents in.
type KnownRepo struct {
	Name string
	Path string
}

// KnownRepos finds primary checkouts under repos_dirs (default ~/dev, ~/src, ~/code, ~/projects, up to
// four levels deep) plus any [repos.<name>] path from the config, and
// LeadsRepo once there is one. To let someone pick a repo, use WorkRepos.
func KnownRepos(cfg Config) []KnownRepo {
	seen := map[string]bool{}
	var repos []KnownRepo
	add := func(path string) {
		if path, err := filepath.Abs(path); err == nil && !seen[path] {
			seen[path] = true
			repos = append(repos, KnownRepo{Name: filepath.Base(path), Path: path})
		}
	}
	for _, p := range cfg.RepoPaths {
		add(ExpandHome(p))
	}
	roots := cfg.ReposDirs
	if cfg.NewReposDir != "" { // where the phone makes repos, so they are found too
		roots = append(slices.Clone(roots), cfg.NewReposDir)
	}
	for _, root := range roots {
		root = ExpandHome(root)
		base := strings.Count(root, string(os.PathSeparator))
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() {
				return nil
			}
			name := d.Name()
			if path != root && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "vendor") {
				return filepath.SkipDir
			}
			if info, err := os.Stat(filepath.Join(path, ".git")); err == nil {
				if info.IsDir() { // a .git file means a linked worktree or submodule
					add(path)
				}
				return filepath.SkipDir
			}
			if strings.Count(path, string(os.PathSeparator))-base >= 4 {
				return filepath.SkipDir
			}
			return nil
		})
	}
	if leads := LeadsRepo(); DirExists(filepath.Join(leads, ".git")) {
		add(leads)
	}
	sort.Slice(repos, func(i, j int) bool { return repos[i].Name < repos[j].Name })
	return repos
}

// LeadsRepo is the git repo Hagos makes for the leads of workstreams: each
// lead is a worktree of it, so list, prompt, gc and the rest work for it as
// for other worktrees. It has no origin and no code.
func LeadsRepo() string { return filepath.Join(StateDir(), "workstreams") }

// IsLeadsRepo tells whether the main checkout primary is LeadsRepo.
func IsLeadsRepo(primary string) bool { return primary != "" && SamePath(primary, LeadsRepo()) }

// WorkRepos are the KnownRepos you can start work in: all but LeadsRepo.
func WorkRepos(cfg Config) []KnownRepo {
	return slices.DeleteFunc(KnownRepos(cfg), func(kr KnownRepo) bool { return IsLeadsRepo(kr.Path) })
}

// FindRepoByName locates a repo by folder name, suffix (owner/name), or path.
func FindRepoByName(cfg Config, flag string) (*git.Repo, error) {
	repos := KnownRepos(cfg)
	// Last, so a repo of yours that is called workstreams too comes first.
	slices.SortStableFunc(repos, func(a, b KnownRepo) int {
		switch {
		case IsLeadsRepo(a.Path) == IsLeadsRepo(b.Path):
			return 0
		case IsLeadsRepo(a.Path):
			return 1
		}
		return -1
	})
	abs, _ := filepath.Abs(ExpandHome(flag))
	for _, kr := range repos {
		if kr.Name == flag || kr.Path == abs || strings.HasSuffix(kr.Path, "/"+flag) {
			return git.Find(kr.Path)
		}
	}
	if info, err := os.Stat(abs); err == nil && info.IsDir() {
		return git.Find(abs)
	}
	return nil, fmt.Errorf("no repo called %q (looked in %s)", flag, strings.Join(cfg.ReposDirs, ", "))
}
