package main

import (
	"context"
	"strings"

	"github.com/haplydev/hagos/internal/manifest"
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
	ms, skipped, err := w.manifests(ctx, r.Path)
	u.skipped = skipped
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
				u.sources[pkg] = append(u.sources[pkg], dependency{m.File, spec, m.Standalone})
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

// git is run, as the manifest package wants it.
func (w *world) git(ctx context.Context, dir, stdin string, args ...string) (string, error) {
	return w.run(ctx, dir, stdin, "git", args...)
}

// treeCache is the manifests of a repo at one commit.
type treeCache struct {
	commit    string
	manifests []manifest.Manifest
}

// manifests is the repo's package.json files. A commit already read is not
// read again: in a quiet round that is one git call per repo.
func (w *world) manifests(ctx context.Context, dir string) (list []manifest.Manifest, skipped []string, err error) {
	commit := manifest.Commit(ctx, w.git, dir)
	if c, ok := w.trees[dir]; ok && commit != "" && c.commit == commit {
		return c.manifests, nil, nil
	}

	list, skipped, err = manifest.Read(ctx, w.git, dir, commit)
	if err == nil && commit != "" {
		if w.trees == nil {
			w.trees = map[string]treeCache{}
		}
		w.trees[dir] = treeCache{commit: commit, manifests: list}
	}
	return list, skipped, err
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
