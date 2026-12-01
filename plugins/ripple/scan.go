package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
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

// scanRepos reads each repo's package.json files.
func (w *world) scanRepos(ctx context.Context, repos []repo, cfg config) []use {
	var uses []use
	for _, r := range repos {
		uses = append(uses, w.scan(ctx, r, cfg))
	}
	return uses
}

// scan reads the repo's package.json files: the root one and its
// workspaces' (pnpm-workspace.yaml, or workspaces in package.json).
func (w *world) scan(ctx context.Context, r repo, cfg config) use {
	u := use{repo: r, Own: map[string]bool{}, Deps: map[string]string{}}
	for _, m := range w.manifests(ctx, r.Path) {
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
	// A library's own packages are not its dependencies, even when one of
	// its workspaces uses another at a version.
	for pkg := range u.Own {
		delete(u.Deps, pkg)
	}
	return u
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
// maxDepth how many folders ** in a workspace pattern stands for.
const (
	maxManifests = 200
	maxDepth     = 4
)

// treeCache is the manifests of a repo at one commit.
type treeCache struct {
	commit    string
	manifests []manifest
}

// defaultRefs are where origin's default branch may be. Agents start from
// origin, and ripple's own PRs merge there, while nobody pulls the main
// checkout: origin says what the app has.
var defaultRefs = []string{"origin/HEAD", "origin/main", "origin/master"}

// source is where a repo's files are read: a commit of origin's default
// branch, or the checkout when the repo has no origin.
type source struct {
	dir    string
	commit string   // "" for the checkout
	files  []string // the package.json and pnpm-workspace.yaml files in it, slash paths
}

// manifests is the repo's package.json files that can be read, the root
// one first. A commit already read is not read again: in a quiet round
// that is one git call per repo.
func (w *world) manifests(ctx context.Context, dir string) []manifest {
	var commit string
	for _, ref := range defaultRefs {
		if out, err := w.run(ctx, dir, "", "git", "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err == nil {
			commit = strings.TrimSpace(out)
			break
		}
	}
	if c, ok := w.trees[dir]; ok && commit != "" && c.commit == commit {
		return c.manifests
	}
	src := &source{dir: dir, commit: commit}
	var out string
	var err error
	if commit != "" {
		out, err = w.run(ctx, dir, "", "git", "ls-tree", "-r", "-z", "--name-only", commit)
	} else {
		out, err = w.run(ctx, dir, "", "git", "ls-files", "-z")
	}
	if err != nil {
		return nil // not a git repo: agentctl knows none of those
	}
	for p := range strings.SplitSeq(out, "\x00") {
		if (path.Base(p) == "package.json" && !slices.Contains(strings.Split(p, "/"), "node_modules")) || p == "pnpm-workspace.yaml" {
			src.files = append(src.files, p)
		}
	}
	ms := w.readManifests(ctx, src)
	if commit != "" {
		if w.trees == nil {
			w.trees = map[string]treeCache{}
		}
		w.trees[dir] = treeCache{commit: commit, manifests: ms}
	}
	return ms
}

func (w *world) readManifests(ctx context.Context, src *source) []manifest {
	if !slices.Contains(src.files, "package.json") {
		return nil
	}
	first := w.read(ctx, src, []string{"package.json", "pnpm-workspace.yaml"})
	var root manifest
	if json.Unmarshal(first[0], &root) != nil {
		return nil
	}
	list := []manifest{root}
	var more []string
	patterns := workspacePatterns(root, first[1])
	for _, f := range src.files {
		if f == "package.json" || path.Base(f) != "package.json" || len(more) >= maxManifests {
			continue
		}
		dir := path.Dir(f)
		if slices.ContainsFunc(patterns, func(p string) bool { return matchWorkspace(p, dir) }) {
			more = append(more, f)
		}
	}
	for _, data := range w.read(ctx, src, more) {
		var m manifest
		if json.Unmarshal(data, &m) == nil {
			list = append(list, m)
		}
	}
	return list
}

// read gives the files' contents, nil for one that cannot be read: from
// the commit with one git cat-file, or from the checkout.
func (w *world) read(ctx context.Context, src *source, files []string) [][]byte {
	data := make([][]byte, len(files))
	if len(files) == 0 {
		return data
	}
	if src.commit == "" {
		for i, f := range files {
			data[i], _ = os.ReadFile(filepath.Join(src.dir, filepath.FromSlash(f)))
		}
		return data
	}
	var in strings.Builder
	for _, f := range files {
		fmt.Fprintf(&in, "%s:%s\n", src.commit, f)
	}
	out, err := w.run(ctx, src.dir, in.String(), "git", "cat-file", "--batch")
	if err != nil {
		return data
	}
	// Each object is "<oid> <type> <size>\n<content>\n", or
	// "<name> missing\n".
	for i := range files {
		header, rest, ok := strings.Cut(out, "\n")
		if !ok {
			break
		}
		f := strings.Fields(header)
		if len(f) != 3 {
			out = rest
			continue
		}
		size, err := strconv.Atoi(f[2])
		if err != nil || size < 0 || size > len(rest) {
			break
		}
		if f[1] == "blob" {
			data[i] = []byte(rest[:size])
		}
		out = strings.TrimPrefix(rest[size:], "\n")
	}
	return data
}

// workspacePatterns is the repo's workspace globs, from pnpm-workspace.yaml
// and package.json's workspaces (a list, or {"packages": [...]}).
func workspacePatterns(root manifest, pnpmYAML []byte) []string {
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
	if pnpmYAML != nil {
		patterns = append(patterns, pnpmPackages(bufio.NewScanner(strings.NewReader(string(pnpmYAML))))...)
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

// matchWorkspace says if the folder dir (a slash path in the repo) is a
// workspace that pattern names. ** stands for up to maxDepth folders.
// Negations (!) and patterns that leave the repo name nothing.
func matchWorkspace(pattern, dir string) bool {
	pattern = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(pattern), "./"), "/")
	if pattern == "" || strings.HasPrefix(pattern, "!") || strings.HasPrefix(pattern, "/") || slices.Contains(strings.Split(pattern, "/"), "..") {
		return false
	}
	return matchSegs(strings.Split(pattern, "/"), strings.Split(dir, "/"))
}

func matchSegs(pat, segs []string) bool {
	if len(pat) == 0 {
		return len(segs) == 0
	}
	if pat[0] == "**" {
		for n := 0; n <= min(maxDepth, len(segs)); n++ {
			if matchSegs(pat[1:], segs[n:]) {
				return true
			}
		}
		return false
	}
	if len(segs) == 0 {
		return false
	}
	ok, err := path.Match(pat[0], segs[0])
	return err == nil && ok && matchSegs(pat[1:], segs[1:])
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
