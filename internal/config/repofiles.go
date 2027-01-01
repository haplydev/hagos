package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/haplydev/hagos/internal/git"
)

// RepoFilesDir is ~/.config/hagos/repos. A file in it, like camino.toml,
// is the home config of one repo: the keys of [repos.camino] at its top
// level, as in hagos.toml. It is the same as [repos.camino] in
// config.toml, only in a file of its own.
func RepoFilesDir() string { return filepath.Join(ConfigHome(), "repos") }

// RepoFile is the file of its own for the home config of repo name.
func RepoFile(name string) string { return filepath.Join(RepoFilesDir(), name+".toml") }

// RepoFileNames lists the repos with a file in RepoFilesDir.
func RepoFileNames() []string {
	files, _ := filepath.Glob(filepath.Join(RepoFilesDir(), "*.toml"))
	var names []string
	for _, f := range files {
		names = append(names, strings.TrimSuffix(filepath.Base(f), ".toml"))
	}
	slices.Sort(names)
	return names
}

// HomeText is config.toml with each repo file added as its [repos.<name>]
// section: your whole home config as one text, as machine sync sends it.
// A missing config.toml is "".
func HomeText() (string, error) {
	data, err := os.ReadFile(filepath.Join(ConfigHome(), "config.toml"))
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	text := string(data)
	for _, name := range RepoFileNames() {
		data, err := os.ReadFile(RepoFile(name))
		if err != nil {
			return "", err
		}
		text = ReplaceSection(text, name, FromLocal(string(data), name))
	}
	return text, nil
}

// HomeRepoFile is where the home config of repo name is written: its own
// file when it has one, else config.toml when that has [repos.<name>]. A
// new repo gets a file of its own once RepoFilesDir is there. own tells
// whether path is a file of its own.
func HomeRepoFile(name string) (path string, own bool) {
	if _, err := os.Stat(RepoFile(name)); err == nil {
		return RepoFile(name), true
	}
	home := filepath.Join(ConfigHome(), "config.toml")
	data, _ := os.ReadFile(home)
	if RepoSection(string(data), name) == "" {
		if info, err := os.Stat(RepoFilesDir()); err == nil && info.IsDir() {
			return RepoFile(name), true
		}
	}
	return home, false
}

// HomeRepoText is the home config of repo name as a [repos.<name>] section
// (with its subtables), from its own file or from config.toml; "" when it
// has none.
func HomeRepoText(name string) string {
	path, own := HomeRepoFile(name)
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	if own {
		return FromLocal(string(data), name)
	}
	return RepoSection(string(data), name)
}

// WriteHomeRepo writes the home config of repo name: section is its
// [repos.<name>] section. It goes to HomeRepoFile, without the
// [repos.<name>] prefix in a file of its own. old is the section as the
// caller read it (HomeRepoText): when it changed since, say the phone's
// loop editor wrote it, nothing is written. It gives the path written.
func WriteHomeRepo(name, old, section string) (string, error) {
	path, own := HomeRepoFile(name)
	unlock, err := LockHome()
	if err != nil {
		return path, err
	}
	defer unlock()
	if HomeRepoText(name) != old {
		return path, fmt.Errorf("the config of %s in %s changed while this ran; nothing written: run it again", name, Tilde(path))
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return path, err
	}
	if own {
		return path, WriteTOML(path, ToLocal(strings.TrimRight(section, "\n")+"\n", name))
	}
	data, _ := os.ReadFile(path)
	return path, WriteTOML(path, ReplaceSection(string(data), name, section))
}

// applyRepoFiles applies the repo files after config.toml: the path of
// every one, for finding repos, and all of r's. inHome are the repos
// config.toml has a [repos.<name>] for: a repo has one or the other.
func (cfg *Config) applyRepoFiles(r *git.Repo, inHome []string) error {
	for _, name := range RepoFileNames() {
		path, header := RepoFile(name), "[repos."+TOMLKey(name)+"]"
		if slices.Contains(inHome, name) {
			return fmt.Errorf("%s: config.toml has %s too; keep one of them", path, header)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var raw map[string]toml.Primitive
		md, err := toml.Decode(string(data), &raw)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if _, ok := raw["repos"]; ok {
			return fmt.Errorf("%s: write the keys of %s at the top level of this file, without the %s header", path, header, header)
		}
		for _, key := range []string{"plugins", "pools", "repo_routes", "github_app", "voice"} {
			if _, ok := raw[key]; ok {
				return fmt.Errorf("%s: %s belong at the top level of config.toml, not in a repo's file", path, key)
			}
		}
		if p, ok := raw["path"]; ok {
			var dir string
			if err := md.PrimitiveDecode(p, &dir); err == nil {
				cfg.RepoPaths = append(cfg.RepoPaths, dir)
			}
		}
		if name != r.Name || r.Name == "" {
			continue
		}
		cfg.table, cfg.file = "repos."+name, "repos/"+name+".toml"
		err = cfg.apply(md, raw)
		cfg.table, cfg.file = "", ""
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		cfg.Sources = append(cfg.Sources, path)
	}
	return nil
}

// from names the file (and section) being applied, for messages.
func (c *Config) from() string {
	if c.file != "" {
		return c.file
	}
	from := map[string]string{"hub": HubConfigFile, "own": "config.toml", "local": FirstNonEmpty(c.localName, RepoConfigFile), "worktree": "-c"}[c.layer]
	if c.table != "" {
		from += " [" + c.table + "]"
	}
	return from
}
