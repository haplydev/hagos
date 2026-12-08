package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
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
	"github.com/hanse/agentctl/internal/git"
	"github.com/hanse/agentctl/internal/harness"
)

// Config is merged from four layers, later wins:
//  1. ~/.config/agentctl/config.toml (top level)
//  2. ~/.config/agentctl/config.toml [repos.<repo name>]
//  3. <primary checkout>/.agentctl.toml
//  4. the options of the linked worktree (agentctl -c, see worktree.go)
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
	AutoMerge      bool              `toml:"auto_merge,omitempty"`       // the watch merges a new PR once it is settled (merge.go)
	MaxChildren    int               `toml:"max_children,omitempty"`     // child agents one agent may have at once (#144); 0: none
	AutoGC         bool              `toml:"auto_gc,omitempty"`          // the watch service runs gc without asking: right after a PR ends, and every hour
	AutoPRFeedback bool              `toml:"auto_pr_feedback,omitempty"` // the watch service hands PR comments to the agent (old name: pr_feedback)
	Autonomy       string            `toml:"autonomy,omitempty"`         // the most unattended work may do: local, draft, pr or automerge (see autonomy.go)
	PlanGate       string            `toml:"plan_gate,omitempty"`        // which work writes a plan first and waits: off, unattended or all (see plangate.go)
	PRFeedbackBots []string          `toml:"pr_feedback_bots,omitempty"` // only these bots' PR comments go to the agent (empty: all bots)
	PRDescription  string            `toml:"pr_description,omitempty"`   // who writes the PR text: "agent" or "commits"
	SelfReview     bool              `toml:"self_review"`                // ship has the agent review its own change before a new PR
	Upload         string            `toml:"upload,omitempty"`           // not used any more; old configs still have it
	ReviewArgs     []string          `toml:"review_args,omitempty"`
	Dev            string            `toml:"dev,omitempty"`
	WebPort        string            `toml:"web_port,omitempty"`
	Browser        string            `toml:"browser,omitempty"` // where agentctl dev opens the app: "" (the Mac's browser), "ladybird" (a pane in Rex) or "none" (nowhere, like --no-open)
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

	// Fleet (see internal/fleet). default_machine and account also work per repo.
	DefaultMachine string                   `toml:"default_machine,omitempty"`
	Account        string                   `toml:"account,omitempty"` // only machines logged in to this account
	Machines       map[string]MachineConfig `toml:"machines,omitempty"`

	Loops map[string]LoopConfig `toml:"loops,omitempty"` // in [repos.<name>]: prompts the watch service runs on a timer

	Plugins map[string]map[string]any `toml:"plugins,omitempty"` // top level of this machine's own config.toml: programs that bring in work or hear what happened

	RepoPaths  []string `toml:"-"` // every [repos.<name>] path, for finding repos from anywhere
	OldPushURL string   `toml:"-"` // push_url, which moved to [plugins.ntfy]: doctor says so
	// OldDigest is [digest], which moved to [plugins.digest]. It still
	// turns the digest plugin on when that has no table of its own;
	// doctor says to move it.
	OldDigest map[string]any `toml:"-"`
	// OldNames are the keys of the OldNames map this machine's own
	// config.toml uses at the top level; doctor says to rename them.
	OldNames []string `toml:"-"`
	Sources  []string `toml:"-"` // the files (and sections) this config was read from
	// Ignored are the keys of hub.toml this agentctl does not know, like
	// "repos.app.new_key". A hub with a newer agentctl may write them; they
	// are skipped so this machine keeps working. Warn about them.
	Ignored []string `toml:"-"`

	AutonomyFrom  string   `toml:"-"` // the file (and section) autonomy came from; "" for the default
	AutonomyRaise []string `toml:"-"` // .agentctl.toml or -c asked for more autonomy, which they cannot give
	PlanGateFrom  string   `toml:"-"` // the file (and section) plan_gate came from; "" for the default
	PlanGateLower []string `toml:"-"` // .agentctl.toml or -c asked for less plan_gate, which they cannot give

	PortsSet bool   `toml:"-"` // true when some layer defined [ports], which turns off auto-detection
	layer    string // the file being applied: "hub" (hub.toml), "own" (config.toml) "local" (.agentctl.toml) or "worktree" (-c)
	table    string // the section being applied, like "repos.app" ("" for the top level)
}

// Default returns the default Config before any files are applied.
func Default() Config {
	return Config{
		Harness:       "claude-code",
		BranchPrefix:  UserPrefix(),
		WorktreeDir:   ".worktrees",
		EnvFile:       ".env",
		Copy:          []string{".env", ".env.local"},
		PortStride:    10,
		ProxyPort:     80,
		HTTPSPort:     443,
		AutoRounds:    2,
		PRDescription: "agent",
		SelfReview:    true,
		MaxChildren:   5,
		Files:         map[string]string{},
		Ports:         map[string]int{},
		Env:           map[string]string{},
		Prompts:       map[string]string{},
		Machines:      map[string]MachineConfig{},
		Loops:         map[string]LoopConfig{},
		ReposDirs:     []string{"~/dev", "~/src", "~/code", "~/projects"},
	}
}

// UserPrefix is "<login name>/", the default start of every branch name.
func UserPrefix() string {
	if p, ok := os.LookupEnv("AGENTCTL_BRANCH_PREFIX"); ok {
		return p // a hub's: see fleet.Machine.AgentctlCommand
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

// ConfigHome is ~/.config/agentctl (or $XDG_CONFIG_HOME/agentctl).
func ConfigHome() string {
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "agentctl")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "agentctl")
}

// HubConfigFile is the config a hub pushed to this machine (agentctl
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
	if err := cfg.applyHome(filepath.Join(ConfigHome(), HubConfigFile), r); err != nil {
		return cfg, err
	}
	// Plugins come from the machine whose own config has them, not from
	// every machine the hub's config went to, or every machine would start
	// the same work (and send the same digest).
	cfg.Plugins = nil
	cfg.OldDigest = nil
	cfg.OldPushURL = "" // it only counted in a machine's own config
	cfg.layer = "own"
	if err := cfg.applyHome(filepath.Join(ConfigHome(), "config.toml"), r); err != nil {
		return cfg, err
	}
	if cfg.OldDigest != nil && cfg.Plugins["digest"] == nil {
		if cfg.Plugins == nil {
			cfg.Plugins = map[string]map[string]any{}
		}
		cfg.Plugins["digest"] = maps.Clone(cfg.OldDigest)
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

// loopTemplates fills in each loop's defaults from its prompt file, once
// every config file has had its say.
func (cfg *Config) loopTemplates() {
	for name, l := range cfg.Loops {
		l.ApplyTemplate()
		cfg.Loops[name] = l
	}
}

// applyHome applies a home config file (missing is fine): its top level,
// then the [repos.<name>] section for r.
func (cfg *Config) applyHome(global string, r *git.Repo) error {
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
	for _, name := range SortedKeys(repos) {
		if p, ok := repos[name]["path"]; ok {
			var path string
			if err := md.PrimitiveDecode(p, &path); err == nil {
				cfg.RepoPaths = append(cfg.RepoPaths, path)
			}
		}
	}
	for _, name := range SortedKeys(repos) {
		if _, ok := repos[name]["digest"]; ok {
			return fmt.Errorf("%s: repos.%s: digest is for all repos: put [plugins.digest] at the top level", global, name)
		}
		if _, ok := repos[name]["plugins"]; ok {
			return fmt.Errorf("%s: repos.%s: plugins are for all repos: put [plugins.<name>] at the top level", global, name)
		}
	}
	if rc, ok := repos[r.Name]; ok && r.Name != "" {
		cfg.table = "repos." + r.Name
		err := cfg.apply(md, rc)
		cfg.table = ""
		if err != nil {
			return fmt.Errorf("%s: repos.%s: %w", global, r.Name, err)
		}
		cfg.Sources = append(cfg.Sources, global+" [repos."+r.Name+"]")
	}
	return nil
}

// OldNames are the old names of keys that still work, and their new
// names. agentctl doctor warns about them; they go after 2027-03-01
// (docs/plugins-plan.md).
var OldNames = map[string]string{"agent": "harness", "review_agent": "review_harness", "pr_feedback": "auto_pr_feedback"}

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
	known := map[string]bool{"repos": true, "pr_feedback": true, "push_url": true, "digest": true, "agent": true, "review_agent": true}
	// The old names of harness and review_harness; the new names win.
	for old, to := range map[string]*string{"agent": &c.Harness, "review_agent": &c.ReviewHarness} {
		if p, ok := raw[old]; ok {
			if err := md.PrimitiveDecode(p, to); err != nil {
				return fmt.Errorf("%s: %w", old, err)
			}
		}
	}
	if c.layer == "own" {
		for _, old := range SortedKeys(OldNames) {
			if _, ok := raw[old]; ok && !slices.Contains(c.OldNames, old) {
				c.OldNames = append(c.OldNames, old)
			}
		}
	}
	if p, ok := raw["push_url"]; ok { // moved to [plugins.ntfy]; doctor says how
		if err := md.PrimitiveDecode(p, &c.OldPushURL); err != nil {
			return fmt.Errorf("push_url: %w", err)
		}
	}
	if p, ok := raw["digest"]; ok { // moved to [plugins.digest]; still turns it on, and doctor says how
		if c.layer == "local" || c.layer == "worktree" {
			return errors.New("digest belongs in the home config, not in .agentctl.toml")
		}
		d := map[string]any{}
		if err := md.PrimitiveDecode(p, &d); err != nil {
			return fmt.Errorf("digest: %w", err)
		}
		c.OldDigest = d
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
			if key == "ports" {
				c.PortsSet = true
			}
			continue
		}
		if err := md.PrimitiveDecode(p, field.Addr().Interface()); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
	}
	for _, k := range SortedKeys(raw) {
		if !known[k] && !c.skipUnknown(k) {
			return fmt.Errorf("unknown key %q", k)
		}
	}
	// "claude", "pi" and "agy" were the names before.
	c.Harness, c.ReviewHarness = harness.Name(c.Harness), harness.Name(c.ReviewHarness)
	return nil
}

// skipUnknown tells whether key, which no setting has, is skipped instead of
// an error. Only hub.toml's are: it comes from the hub, which may have a
// newer agentctl, and a new key there must not stop this machine. In your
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
		return "agentctl ship"
	case "draft":
		return "agentctl ship --draft"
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

// Expand replaces {name} placeholders. Unknown placeholders are left alone.
func Expand(s string, vars map[string]string) string {
	for k, v := range vars {
		s = strings.ReplaceAll(s, "{"+k+"}", v)
	}
	return s
}

// ShareFile is where agentctl share stores the active tailnet address of a worktree.
const ShareFile = ".agentctl/share.json"

// ShareState describes a worktree's active tailscale serve share.
type ShareState struct {
	URL  string `json:"url"`
	Port int    `json:"port"` // the HTTPS port on the tailnet name
}

// LoadShare reads ShareFile from worktree if present and valid.
func LoadShare(worktree string) (ShareState, bool) {
	var st ShareState
	data, err := os.ReadFile(filepath.Join(worktree, ShareFile))
	if err != nil || json.Unmarshal(data, &st) != nil || st.URL == "" {
		return ShareState{}, false
	}
	return st, true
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

// KnownRepo is a primary checkout agentctl can start agents in.
type KnownRepo struct {
	Name string
	Path string
}

// KnownRepos finds primary checkouts under repos_dirs (default ~/dev, ~/src, ~/code, ~/projects, up to
// four levels deep) plus any [repos.<name>] path from the config.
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
	sort.Slice(repos, func(i, j int) bool { return repos[i].Name < repos[j].Name })
	return repos
}

// FindRepoByName locates a repo by folder name, suffix (owner/name), or path.
func FindRepoByName(cfg Config, flag string) (*git.Repo, error) {
	repos := KnownRepos(cfg)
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
