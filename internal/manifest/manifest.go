// Package manifest reads the package.json files of a repo: what its projects
// are called, and which packages they use. It reads them as they are on
// origin, with git, and needs no install.
package manifest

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

// Git runs git in dir and gives its stdout. It has a time limit of its own.
type Git func(ctx context.Context, dir, stdin string, args ...string) (string, error)

// Manifest is the part of a package.json we read.
type Manifest struct {
	File                 string            `json:"-"` // a slash path in the repo
	Standalone           bool              `json:"-"` // not the root one, nor in a workspace of it
	Name                 string            `json:"name"`
	Private              any               `json:"private"` // true: npm refuses to publish it. Any type, as a bad one must not hide the rest
	Dependencies         map[string]string `json:"dependencies"`
	DevDependencies      map[string]string `json:"devDependencies"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
	Workspaces           json.RawMessage   `json:"workspaces"`
}

// Bound the number of nested manifests and how many folders ** matches
// in workspace patterns and in the search for standalone projects.
const (
	MaxNested = 200
	maxDepth  = 4
)

// defaultRefs are where origin's default branch may be. Agents start from
// origin, and ripple's own PRs merge there, while nobody pulls the main
// checkout: origin says what the app has.
var defaultRefs = []string{"origin/HEAD", "origin/main", "origin/master"}

// source is where a repo's files are read: a commit of origin's default
// branch, or the checkout when the repo has no origin.
type source struct {
	git     Git
	dir     string
	commit  string   // "" for the checkout
	files   []string // the package.json and pnpm-workspace.yaml files in it, slash paths
	skipped []string // diagnostics for unusable paths in the checkout
}

// Commit is the commit Read should read: the head of origin's default
// branch, or "" for the checkout, when the repo has no origin.
func Commit(ctx context.Context, git Git, dir string) string {
	for _, ref := range defaultRefs {
		if out, err := git(ctx, dir, "", "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err == nil {
			return strings.TrimSpace(out)
		}
	}
	return ""
}

// Read gives the package.json files of the repo in dir that can be read, the
// root one first. At one commit they are always the same, so a caller can
// keep them. skipped says which paths in a checkout could not be used.
func Read(ctx context.Context, git Git, dir, commit string) (list []Manifest, skipped []string, err error) {
	args := []string{"ls-files", "-z"}
	if commit != "" {
		args = []string{"ls-tree", "-r", "-z", "--name-only", commit}
	}
	out, err := git(ctx, dir, "", args...)
	if err != nil {
		return nil, nil, err
	}

	src := &source{git: git, dir: dir, commit: commit}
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
	list, err = src.manifests(ctx)
	return list, src.skipped, err
}

// ReadFiles gives the content of tracked files at commit, nil for one in a
// checkout (commit "") that cannot be used.
func ReadFiles(ctx context.Context, git Git, dir, commit string, files []string) ([][]byte, error) {
	return (&source{git: git, dir: dir, commit: commit}).read(ctx, files)
}

func (src *source) manifests(ctx context.Context) ([]Manifest, error) {
	var top []string
	for _, f := range src.files {
		if !strings.Contains(f, "/") {
			top = append(top, f)
		}
	}
	first, err := src.read(ctx, top)
	if err != nil {
		return nil, err
	}

	var list []Manifest
	var root Manifest
	var yaml []byte
	for i, data := range first {
		if top[i] == "pnpm-workspace.yaml" {
			yaml = data
		} else if json.Unmarshal(data, &root) == nil {
			root.File = top[i]
			list = append(list, root)
		} else {
			root = Manifest{}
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
		} else if len(projects) < MaxNested && standaloneProject(dir) {
			projects = append(projects, f)
		}
		if len(workspaces) == MaxNested {
			break
		}
	}
	more := append(workspaces, projects...)
	more = more[:min(len(more), MaxNested)]
	rest, err := src.read(ctx, more)
	if err != nil {
		return nil, err
	}
	for i, data := range rest {
		var m Manifest
		if json.Unmarshal(data, &m) == nil {
			m.File = more[i]
			m.Standalone = root.File == "" || i >= len(workspaces)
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
func (src *source) read(ctx context.Context, files []string) ([][]byte, error) {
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
	out, err := src.git(ctx, src.dir, in.String(), "cat-file", "--batch")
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
func workspacePatterns(root Manifest, pnpmYAML []byte) []string {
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
