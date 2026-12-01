package main

import (
	"bufio"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// use is what one repo has of the packages we follow.
type use struct {
	repo
	Own  map[string]bool   // packages the repo itself makes (a package.json's name)
	Deps map[string]string // followed package → the version spec, from npm
}

// scanRepos reads each repo's package.json files: the root one and its
// workspaces' (pnpm-workspace.yaml, or workspaces in package.json). Only
// local files, so it is cheap enough for each round.
func scanRepos(repos []repo, cfg config) []use {
	var uses []use
	for _, r := range repos {
		u := use{repo: r, Own: map[string]bool{}, Deps: map[string]string{}}
		for _, m := range manifests(r.Path) {
			if m.Name != "" {
				u.Own[m.Name] = true
			}
			for _, deps := range []map[string]string{m.Dependencies, m.DevDependencies, m.OptionalDependencies} {
				for pkg, spec := range deps {
					// The name goes into the prompt, the label and npm's
					// command line: @devmoods/* matches by prefix only.
					if !npmNameRe.MatchString(pkg) || !cfg.follows(pkg) || !fromNpm(spec) {
						continue
					}
					// Two workspaces with two versions: the oldest one says
					// what needs the upgrade.
					if old, ok := u.Deps[pkg]; ok && !older(spec, old) {
						continue
					}
					u.Deps[pkg] = spec
				}
			}
		}
		// A library's own packages are not its dependencies, even when one
		// of its workspaces uses another at a version.
		for pkg := range u.Own {
			delete(u.Deps, pkg)
		}
		uses = append(uses, u)
	}
	return uses
}

// manifest is the part of package.json we read.
type manifest struct {
	Name                 string            `json:"name"`
	Dependencies         map[string]string `json:"dependencies"`
	DevDependencies      map[string]string `json:"devDependencies"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
	Workspaces           json.RawMessage   `json:"workspaces"`
}

// maxManifests is how many package.json files one repo may have, and
// maxDepth how deep ** looks: a pattern like ** must not read a whole
// disk each round.
const (
	maxManifests = 200
	maxDepth     = 4
)

// manifests is the repo's package.json files that can be read, the root
// one first.
func manifests(dir string) []manifest {
	root, ok := readManifest(filepath.Join(dir, "package.json"))
	if !ok {
		return nil
	}
	list := []manifest{root}
	seen := map[string]bool{filepath.Join(dir, "package.json"): true}
	for _, pattern := range workspacePatterns(dir, root) {
		for _, path := range workspaceManifests(dir, pattern) {
			if seen[path] || len(list) >= maxManifests {
				continue
			}
			seen[path] = true
			if m, ok := readManifest(path); ok {
				list = append(list, m)
			}
		}
	}
	return list
}

func readManifest(path string) (manifest, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return manifest{}, false
	}
	var m manifest
	if json.Unmarshal(data, &m) != nil {
		return manifest{}, false
	}
	return m, true
}

// workspacePatterns is the repo's workspace globs, from pnpm-workspace.yaml
// and package.json's workspaces (a list, or {"packages": [...]}).
func workspacePatterns(dir string, root manifest) []string {
	var patterns []string
	var list []string
	var obj struct {
		Packages []string `json:"packages"`
	}
	if json.Unmarshal(root.Workspaces, &list) == nil {
		patterns = append(patterns, list...)
	} else if json.Unmarshal(root.Workspaces, &obj) == nil {
		patterns = append(patterns, obj.Packages...)
	}
	if f, err := os.Open(filepath.Join(dir, "pnpm-workspace.yaml")); err == nil {
		patterns = append(patterns, pnpmPackages(bufio.NewScanner(f))...)
		f.Close()
	}
	return patterns
}

// pnpmPackages reads the packages list of pnpm-workspace.yaml: the lines
// "  - 'apps/*'" after "packages:". It is not a YAML parser; that list is
// all we need.
func pnpmPackages(sc *bufio.Scanner) []string {
	var patterns []string
	in := false
	for sc.Scan() {
		line := sc.Text()
		if t := strings.TrimSpace(line); t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") && !strings.HasPrefix(line, "-") {
			in = strings.TrimSpace(line) == "packages:"
			continue
		}
		if !in {
			continue
		}
		item, ok := strings.CutPrefix(strings.TrimSpace(line), "-")
		if !ok {
			continue
		}
		item = strings.TrimSpace(item)
		if i := strings.Index(item, " #"); i >= 0 {
			item = strings.TrimSpace(item[:i])
		}
		if s, err := strconv.Unquote(item); err == nil {
			item = s
		} else if len(item) >= 2 && item[0] == '\'' && item[len(item)-1] == '\'' {
			item = item[1 : len(item)-1]
		}
		patterns = append(patterns, item)
	}
	return patterns
}

// workspaceManifests is the package.json files one workspace pattern
// names, inside dir. ** finds them at any depth below, but not in
// node_modules or hidden folders.
func workspaceManifests(dir, pattern string) []string {
	pattern = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(pattern), "./"), "/")
	if pattern == "" || strings.HasPrefix(pattern, "!") || filepath.IsAbs(pattern) || slices.Contains(strings.Split(pattern, "/"), "..") {
		return nil
	}
	before, _, deep := strings.Cut(pattern, "**")
	if !deep {
		found, _ := filepath.Glob(filepath.Join(dir, filepath.FromSlash(pattern), "package.json"))
		return found
	}
	bases, _ := filepath.Glob(filepath.Join(dir, filepath.FromSlash(strings.TrimSuffix(before, "/"))))
	var found []string
	for _, base := range bases {
		_ = filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err != nil || len(found) >= maxManifests {
				return fs.SkipDir
			}
			if d.IsDir() && path != base {
				rel, _ := filepath.Rel(base, path)
				if d.Name() == "node_modules" || strings.HasPrefix(d.Name(), ".") || strings.Count(rel, string(filepath.Separator)) >= maxDepth {
					return fs.SkipDir
				}
			}
			if !d.IsDir() && d.Name() == "package.json" && path != filepath.Join(dir, "package.json") {
				found = append(found, path)
			}
			return nil
		})
	}
	return found
}

// fromNpm says if a version spec comes from the registry: not a workspace,
// a folder, a git repo, a URL or an alias of another package.
func fromNpm(spec string) bool {
	spec = strings.TrimSpace(spec)
	for _, p := range []string{"workspace:", "link:", "file:", "portal:", "npm:", "git", "github:", "http:", "https:", "catalog:"} {
		if strings.HasPrefix(spec, p) {
			return false
		}
	}
	return !strings.Contains(spec, "/")
}

// older says if spec a starts at an older version than b. A spec with no
// version in it (*, latest) counts as older: it says nothing about what
// the lock file has.
func older(a, b string) bool {
	va, oka := specVersion(a)
	vb, okb := specVersion(b)
	switch {
	case !oka:
		return okb
	case !okb:
		return false
	}
	return va.less(vb)
}
