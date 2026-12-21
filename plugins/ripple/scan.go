package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// use is what one repo has of the packages we follow.
type use struct {
	repo
	Deps    map[string]string // followed package → oldest version spec in this repo
	sources map[string][]dependency
	skipped []string
	err     error // an unavailable tree must not look like an empty repo
}

type dependency struct {
	file, spec string
	standalone bool // invisible to the old scanner, which needed a root package.json
}

// scanRepos reads each repo's package.json files.
func (w *world) scanRepos(ctx context.Context, repos []repo, cfg config) []use {
	var uses []use
	for _, r := range repos {
		uses = append(uses, w.scan(ctx, r, cfg))
	}
	return uses
}

// scan groups the repo's projects into one upgrade per package.
func (w *world) scan(ctx context.Context, r repo, cfg config) use {
	u := use{repo: r, Deps: map[string]string{}, sources: map[string][]dependency{}}
	src := &source{dir: r.Path}
	ms, err := w.manifests(ctx, src)
	u.skipped = src.skipped
	if err != nil {
		u.err = err
		return u
	}

	own := map[string]bool{}
	for _, m := range ms {
		if m.Name != "" {
			own[m.Name] = true
		}
		for _, deps := range []map[string]string{m.Dependencies, m.DevDependencies, m.OptionalDependencies} {
			for pkg, spec := range deps {
				// The name goes into the prompt, the label and npm's
				// command line: @devmoods/* matches by prefix only.
				if !npmNameRe.MatchString(pkg) || !cfg.follows(pkg) || !fromNpm(spec) {
					continue
				}
				u.sources[pkg] = append(u.sources[pkg], dependency{m.file, spec, m.standalone})
				if old, ok := u.Deps[pkg]; ok && !older(spec, old) {
					continue
				}
				u.Deps[pkg] = spec
			}
		}
	}
	// A library's own packages are not its dependencies, even when one of
	// its workspaces uses another at a version.
	for pkg := range own {
		delete(u.Deps, pkg)
		delete(u.sources, pkg)
	}
	return u
}

// manifest is the part of package.json we read.
type manifest struct {
	file                 string
	standalone           bool
	Name                 string            `json:"name"`
	Dependencies         map[string]string `json:"dependencies"`
	DevDependencies      map[string]string `json:"devDependencies"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
	Workspaces           json.RawMessage   `json:"workspaces"`
}

// Bound the number of nested manifests and how many folders ** matches
// in workspace patterns and in the search for standalone projects.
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
	dir     string
	commit  string   // "" for the checkout
	files   []string // the package.json and pnpm-workspace.yaml files in it, slash paths
	skipped []string // diagnostics for unusable paths in the checkout
}

// manifests is the repo's package.json files that can be read, the root
// one first. A commit already read is not read again: in a quiet round
// that is one git call per repo.
func (w *world) manifests(ctx context.Context, src *source) ([]manifest, error) {
	dir := src.dir
	var commit string
	for _, ref := range defaultRefs {
		if out, err := w.run(ctx, dir, "", "git", "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err == nil {
			commit = strings.TrimSpace(out)
			break
		}
	}
	if c, ok := w.trees[dir]; ok && commit != "" && c.commit == commit {
		return c.manifests, nil
	}
	src.commit = commit
	var out string
	var err error
	if commit != "" {
		out, err = w.run(ctx, dir, "", "git", "ls-tree", "-r", "-z", "--name-only", commit)
	} else {
		out, err = w.run(ctx, dir, "", "git", "ls-files", "-z")
	}
	if err != nil {
		return nil, err
	}
	for p := range strings.SplitSeq(out, "\x00") {
		if path.Base(p) != "package.json" && p != "pnpm-workspace.yaml" {
			continue
		}
		// git cat-file --batch reads one request per line.
		if strings.ContainsAny(p, "\r\n") || slices.Contains(strings.Split(p, "/"), "node_modules") {
			continue
		}
		src.files = append(src.files, p)
	}
	ms, err := w.readManifests(ctx, src)
	if err != nil {
		return nil, err
	}
	if commit != "" {
		if w.trees == nil {
			w.trees = map[string]treeCache{}
		}
		w.trees[dir] = treeCache{commit: commit, manifests: ms}
	}
	return ms, nil
}

func (w *world) readManifests(ctx context.Context, src *source) ([]manifest, error) {
	var top []string
	for _, f := range src.files {
		if !strings.Contains(f, "/") {
			top = append(top, f)
		}
	}
	first, err := w.read(ctx, src, top)
	if err != nil {
		return nil, err
	}

	var list []manifest
	var root manifest
	var yaml []byte
	for i, data := range first {
		if top[i] == "pnpm-workspace.yaml" {
			yaml = data
		} else if json.Unmarshal(data, &root) == nil {
			root.file = top[i]
			list = append(list, root)
		} else {
			root = manifest{}
		}
	}
	patterns := workspacePatterns(root, yaml)

	// Give declared workspaces first pick of the limit. Independent apps
	// like phone/package.json need neither a root manifest nor a workspace.
	var workspaces, projects []string
	for _, f := range src.files {
		if !strings.Contains(f, "/") {
			continue
		}
		dir := path.Dir(f)
		member, excluded := workspace(dir, patterns)
		if excluded {
			continue
		}
		if member {
			workspaces = append(workspaces, f)
		} else if len(projects) < maxManifests && standaloneProject(dir) {
			projects = append(projects, f)
		}
		if len(workspaces) == maxManifests {
			break
		}
	}
	more := append(workspaces, projects...)
	more = more[:min(len(more), maxManifests)]
	rest, err := w.read(ctx, src, more)
	if err != nil {
		return nil, err
	}
	for i, data := range rest {
		var m manifest
		if json.Unmarshal(data, &m) == nil {
			m.file = more[i]
			m.standalone = root.file == "" || i >= len(workspaces)
			list = append(list, m)
		}
	}
	return list, nil
}

// A negated workspace pattern also rules out standalone discovery.
func workspace(dir string, patterns []string) (member, excluded bool) {
	for _, p := range patterns {
		pattern, negated := strings.CutPrefix(strings.TrimSpace(p), "!")
		if matchWorkspace(pattern, dir) {
			if negated {
				return false, true
			}
			member = true
		}
	}
	return member, false
}

func standaloneProject(dir string) bool {
	parts := strings.Split(dir, "/")
	if len(parts) > maxDepth {
		return false
	}
	for _, part := range parts {
		switch strings.ToLower(part) {
		case "example", "examples", "fixture", "fixtures", "__fixtures__", "testdata",
			"vendor", "third_party", "third-party", ".yarn", ".pnpm", ".pnpm-store":
			return false
		}
	}
	return true
}

// read gets the tracked files from the commit with one git cat-file,
// or from the checkout when there is no origin.
func (w *world) read(ctx context.Context, src *source, files []string) ([][]byte, error) {
	data := make([][]byte, len(files))
	if len(files) == 0 {
		return data, nil
	}
	if src.commit == "" {
		root, err := os.OpenRoot(src.dir)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		for i, f := range files {
			b, err := root.ReadFile(filepath.FromSlash(f))
			if err == nil {
				data[i] = b
				continue
			}
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if !invalidCheckoutPath(root, err) {
				return nil, err
			}
			src.skipped = append(src.skipped, fmt.Sprintf("skipping %q: %v", f, errors.Unwrap(err)))
		}
		return data, nil
	}
	var in strings.Builder
	for _, f := range files {
		fmt.Fprintf(&in, "%s:%s\n", src.commit, f)
	}
	out, err := w.run(ctx, src.dir, in.String(), "git", "cat-file", "--batch")
	if err != nil {
		return nil, err
	}
	// All requests are tracked files from this tree. A missing or truncated
	// "<oid> blob <size>\n<content>\n" would poison the cache for this commit.
	for i := range files {
		header, rest, ok := strings.Cut(out, "\n")
		f := strings.Fields(header)
		if !ok || len(f) != 3 || f[1] != "blob" {
			return nil, fmt.Errorf("git cat-file: cannot read %q", files[i])
		}
		size, err := strconv.Atoi(f[2])
		if err != nil || size < 0 || size >= len(rest) || rest[size] != '\n' {
			return nil, fmt.Errorf("git cat-file: incomplete data for %q", files[i])
		}
		data[i] = []byte(rest[:size])
		out = rest[size+1:]
	}
	return data, nil
}

// A tracked path may no longer name a file inside the checkout. Other
// failures (permissions, I/O) should retry the scan with its history intact.
func invalidCheckoutPath(root *os.Root, err error) bool {
	if errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.EISDIR) || errors.Is(err, syscall.ELOOP) {
		return true
	}
	// os.Root doesn't export its escape error. Ask the same root for it
	// instead of depending on the error text or following the link ourselves.
	_, escape := root.Stat("..")
	return errors.Is(err, errors.Unwrap(escape))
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
