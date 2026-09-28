package main

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// Config is merged from three layers, later wins:
//  1. ~/.config/agentctl/config.toml (top level)
//  2. ~/.config/agentctl/config.toml [repos.<repo name>]
//  3. <primary checkout>/.agentctl.toml
type Config struct {
	Agent          string            `toml:"agent"`
	AgentArgs      []string          `toml:"agent_args"`
	BranchPrefix   string            `toml:"branch_prefix"`
	WorktreeDir    string            `toml:"worktree_dir"`
	Base           string            `toml:"base"`
	EnvFile        string            `toml:"env_file"`
	Copy           []string          `toml:"copy"`
	PortStride     int               `toml:"port_stride"`
	Ports          map[string]int    `toml:"ports"`
	Env            map[string]string `toml:"env"`
	ReviewAgent    string            `toml:"review_agent"`
	AutoReview     bool              `toml:"auto_review"`
	AutoRounds     int               `toml:"auto_review_rounds"`
	ReviewArgs     []string          `toml:"review_args"`
	Dev            string            `toml:"dev"`
	WebPort        string            `toml:"web_port"`
	ProxyPort      int               `toml:"proxy_port"`
	Files          map[string]string `toml:"files"`
	Prepare        []string          `toml:"prepare"`
	Setup          []string          `toml:"setup"`
	Teardown       []string          `toml:"teardown"`
	LinearTeams    []string          `toml:"linear_teams"`
	SentryProjects []string          `toml:"sentry_projects"`
	Prompts        map[string]string `toml:"prompts"`
	ReposDirs      []string          `toml:"repos_dirs"`
	DefaultRepo    string            `toml:"default_repo"`
	Path           string            `toml:"path"` // in [repos.<name>]: where the repo lives

	RepoPaths []string // every [repos.<name>] path, for finding repos from anywhere

	portsSet bool // true when some layer defined [ports], which turns off auto-detection
}

func defaultConfig() Config {
	return Config{
		Agent:        "claude",
		BranchPrefix: userPrefix(),
		WorktreeDir:  ".worktrees",
		EnvFile:      ".env",
		Copy:         []string{".env", ".env.local"},
		PortStride:   10,
		ProxyPort:    80,
		AutoRounds:   2,
		Files:        map[string]string{},
		Ports:        map[string]int{},
		Env:          map[string]string{},
		Prompts:      map[string]string{},
		ReposDirs:    []string{"~/dev", "~/src", "~/code", "~/projects"},
	}
}

// userPrefix is "<login name>/", the default start of every branch name.
func userPrefix() string {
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

func loadConfig(r *Repo) (Config, error) {
	cfg := defaultConfig()

	global := filepath.Join(configHome(), "config.toml")
	if data, err := os.ReadFile(global); err == nil {
		var raw map[string]toml.Primitive
		md, err := toml.Decode(string(data), &raw)
		if err != nil {
			return cfg, fmt.Errorf("%s: %w", global, err)
		}
		if err := cfg.apply(md, raw); err != nil {
			return cfg, fmt.Errorf("%s: %w", global, err)
		}
		if p, ok := raw["repos"]; ok {
			var repos map[string]map[string]toml.Primitive
			if err := md.PrimitiveDecode(p, &repos); err != nil {
				return cfg, fmt.Errorf("%s: repos: %w", global, err)
			}
			for _, name := range sortedKeys(repos) {
				if p, ok := repos[name]["path"]; ok {
					var path string
					if err := md.PrimitiveDecode(p, &path); err == nil {
						cfg.RepoPaths = append(cfg.RepoPaths, path)
					}
				}
			}
			if rc, ok := repos[r.Name]; ok {
				if err := cfg.apply(md, rc); err != nil {
					return cfg, fmt.Errorf("%s: repos.%s: %w", global, r.Name, err)
				}
			}
		}
	}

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
	}
	return cfg, nil
}

// apply overwrites only the keys a layer defines. Tables ([ports], [env],
// [prompts]) are merged key by key.
func (c *Config) apply(md toml.MetaData, raw map[string]toml.Primitive) error {
	v := reflect.ValueOf(c).Elem()
	t := v.Type()
	known := map[string]bool{"repos": true}
	for i := 0; i < t.NumField(); i++ {
		key := t.Field(i).Tag.Get("toml")
		if key == "" {
			continue
		}
		known[key] = true
		p, ok := raw[key]
		if !ok {
			continue
		}
		field := v.Field(i)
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
	return nil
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

// webURL is where the app of a worktree can be opened through the proxy.
func (c Config) webURL(host string) string {
	if c.ProxyPort == 80 {
		return "http://" + host
	}
	return fmt.Sprintf("http://%s:%d", host, c.ProxyPort)
}

// writeFiles writes the [files] templates into a worktree and keeps them out
// of git status.
func writeFiles(r *Repo, cfg Config, worktree string, vars map[string]string) error {
	for _, name := range sortedKeys(cfg.Files) {
		path := filepath.Join(worktree, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(expand(cfg.Files[name], vars)), 0o644); err != nil {
			return err
		}
		if err := r.ExcludePath(worktree, name); err != nil {
			return err
		}
	}
	return nil
}
