package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"path"
	"reflect"
	"slices"
	"strings"

	"github.com/haplydev/hagos/internal/manifest"
)

// Check Git objects, never the checkout or a possibly truncated GitHub
// patch. The PR can be on a fleet node whose commits we do not have yet.
func (w *world) checkUpgrade(ctx context.Context, dir string, task reviewTask, base, head string) error {
	if !strings.EqualFold(w.origin(ctx, dir), task.GitHub) {
		return fmt.Errorf("the app's GitHub origin changed")
	}
	run := func(args ...string) (string, error) {
		return w.run(ctx, dir, "", "git", args...)
	}
	common, err := run("merge-base", "--all", base, head)
	if err != nil {
		if _, err := run("fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-recurse-submodules", "origin", base, head); err != nil {
			return err
		}
		common, err = run("merge-base", "--all", base, head)
	}
	common = strings.TrimSpace(common)
	if err != nil || !shaRe.MatchString(common) {
		return fmt.Errorf("cannot identify a single merge base for the PR")
	}

	out, err := run("diff", "--raw", "--no-renames", "--no-ext-diff", "-z", common, head, "--")
	if err != nil {
		return err
	}
	var files, locks []string
	for out != "" {
		var header, file string
		var ok bool
		header, out, ok = strings.Cut(out, "\x00")
		if !ok || !strings.HasPrefix(header, ":100644 100644 ") || !strings.HasSuffix(header, " M") {
			return fmt.Errorf("the PR does more than edit existing regular files")
		}
		file, out, ok = strings.Cut(out, "\x00")
		if !ok || strings.ContainsAny(file, "\r\n") {
			return fmt.Errorf("cannot read changed file name")
		}
		switch path.Base(file) {
		case "package.json":
			files = append(files, file)
		case "pnpm-lock.yaml", "package-lock.json", "yarn.lock", "bun.lock", "npm-shrinkwrap.json":
			locks = append(locks, file)
		default:
			return fmt.Errorf("the PR also changes %q", file)
		}
	}
	if len(files) == 0 || len(files) > manifest.MaxNested {
		return fmt.Errorf("expected 1 to %d changed package.json files", manifest.MaxNested)
	}
	// A shared workspace lockfile can cover several manifests below it.
	// Never include another app's lockfile just because it has that name.
	for _, lock := range locks {
		dir, _ := path.Split(lock)
		if !slices.ContainsFunc(files, func(f string) bool { return strings.HasPrefix(f, dir) }) {
			return fmt.Errorf("unrelated lockfile %q", lock)
		}
	}

	paths := slices.Concat(files, locks)
	before, err := manifest.ReadFiles(ctx, w.git, dir, common, paths)
	if err != nil {
		return fmt.Errorf("cannot read the upgrade's merge base: %w", err)
	}
	after, err := manifest.ReadFiles(ctx, w.git, dir, head, paths)
	if err != nil {
		return fmt.Errorf("cannot read the upgrade's head commit: %w", err)
	}
	seen := map[string]bool{}
	for i, file := range files {
		if err := task.checkManifest(before[i], after[i], seen); err != nil {
			return fmt.Errorf("%q: %w", file, err)
		}
	}
	for pkg, v := range task.Packages {
		if !seen[pkg] {
			return fmt.Errorf("missing upgrade to %s@%s", pkg, v)
		}
	}
	for i, lock := range locks {
		if err := checkLockSources(before[len(files)+i], after[len(files)+i]); err != nil {
			return fmt.Errorf("%q: %w", lock, err)
		}
	}
	return nil
}

// Apply only the requested version bumps to the old manifest. Everything
// else (including scripts, other dependencies and unknown fields) must
// then match. Reject duplicate keys and preserve numbers without rounding.
func (t reviewTask) checkManifest(before, after []byte, seen map[string]bool) error {
	read := func(b []byte) map[string]any {
		var m map[string]any
		d := json.NewDecoder(bytes.NewReader(b))
		d.UseNumber()
		if !jsontext.Value(b).IsValid() || d.Decode(&m) != nil {
			return nil
		}
		return m
	}
	old, next := read(before), read(after)
	if old == nil || next == nil {
		return fmt.Errorf("cannot read both manifests")
	}
	changed := false
	for _, group := range []string{"dependencies", "devDependencies", "optionalDependencies"} {
		a, _ := old[group].(map[string]any)
		b, _ := next[group].(map[string]any)
		for pkg, target := range t.Packages {
			from, ok := a[pkg].(string)
			to, present := b[pkg].(string)
			if !ok || !present || from == to {
				continue
			}
			prev, valid := parseVersion(strings.TrimLeft(from, "^~"))
			v, _ := parseVersion(target)
			if !valid || !prev.less(v) || (to != target && to != "^"+target && to != "~"+target) {
				return fmt.Errorf("unexpected change to %s", pkg)
			}
			a[pkg] = to
			seen[pkg] = true
			changed = true
		}
	}
	if !changed || !reflect.DeepEqual(old, next) {
		return fmt.Errorf("changes outside the requested upgrades")
	}
	return nil
}
