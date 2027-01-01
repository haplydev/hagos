package main

import (
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
)

// dependencyFiles say which packages a project installs, and from where.
var dependencyFiles = []string{"package.json", "pnpm-workspace.yaml", "pnpm-lock.yaml", "package-lock.json", "yarn.lock", "bun.lock"}

// checkOutsideFiles refuses a branch that makes a project install a package
// from a file or folder outside the repo, like one packed in another agent's
// worktree: it is on this machine only. What the base has already is not the
// branch's.
func checkOutsideFiles(t *target, base string) error {
	from, err := git.RunCtx(t.path, "merge-base", base, "HEAD")
	if err != nil {
		from = base // no common commit
	}
	args := []string{"diff", "--name-only", "-z", "--no-renames", "--diff-filter=d", from, "HEAD", "--"}
	for _, name := range dependencyFiles {
		args = append(args, ":(top,glob)**/"+name)
	}
	changed, err := git.RunCtx(t.path, args...)
	if err != nil {
		return err
	}

	var lines []string
	for file := range strings.SplitSeq(changed, "\x00") {
		if file == "" {
			continue
		}
		now, err := git.RunCtx(t.path, "show", "HEAD:"+file)
		if err != nil {
			return err
		}
		before, _ := git.RunCtx(t.path, "show", from+":"+file) // a new file has none
		had := outsideRefs(file, before)
		for _, ref := range outsideRefs(file, now) {
			if !slices.Contains(had, ref) {
				lines = append(lines, "  "+file+": "+termSafe(ref))
			}
		}
	}
	if len(lines) == 0 {
		return nil
	}
	if n := len(lines); n > 10 {
		lines = append(lines[:10], fmt.Sprintf("  and %d more", n-10))
	}
	return fmt.Errorf("%s installs a package from outside the repo, which only this machine has:\n%s\nNothing was pushed. Put the published version back, install, commit, and ship again. To try a package of another piece of a workstream without a change in these files: hagos workstream dev",
		filepath.Base(t.path), strings.Join(lines, "\n"))
}

var (
	fileRef = regexp.MustCompile(`(?:^|[\s"'@:,\[{])(?:file|link|portal):([^\s"'(){},#]+)`)
	// The projects in pnpm-lock.yaml are keys two spaces in, under importers.
	lockImporter = regexp.MustCompile(`^  (\S.*):\s*$`)
)

// outsideRefs are the paths in a dependency file that go outside the repo.
// file is its path in the repo.
func outsideRefs(file, text string) []string {
	dir := path.Dir(file)
	found := map[string]bool{}
	if path.Base(file) == "package.json" {
		for _, spec := range dependencySpecs(text) {
			p, isPath := specPath(spec)
			if isPath && outside(dir, p) {
				found[p] = true
			}
		}
		return config.SortedKeys(found)
	}

	project := dir // what a link: is relative to
	importers := false
	for line := range strings.Lines(text) {
		line = strings.TrimRight(line, "\r\n")
		if line != "" && line[0] != ' ' && line[0] != '#' {
			importers, project = line == "importers:", dir
		}
		if m := lockImporter.FindStringSubmatch(line); importers && m != nil {
			project = path.Join(dir, strings.Trim(m[1], `'"`))
		}
		for _, m := range fileRef.FindAllStringSubmatch(line, -1) {
			// pnpm writes some paths from the project, and some from the
			// lockfile.
			if outside(dir, m[1]) && outside(project, m[1]) {
				found[m[1]] = true
			}
		}
	}
	return config.SortedKeys(found)
}

// outside tells whether p, seen from folder dir of the repo, is not in the
// repo. A full path never is for anyone else.
func outside(dir, p string) bool {
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~") {
		return true
	}
	p = path.Join(dir, p)
	return p == ".." || strings.HasPrefix(p, "../")
}

// specPath is the path in a dependency's version, when it is one.
func specPath(spec string) (string, bool) {
	for _, kind := range []string{"file:", "link:", "portal:"} {
		if p, ok := strings.CutPrefix(spec, kind); ok {
			return p, true
		}
	}
	for _, start := range []string{"/", "./", "../", "~/"} {
		if strings.HasPrefix(spec, start) {
			return spec, true
		}
	}
	return "", false
}

// dependencySpecs are the versions in a package.json, also the ones it
// overrides.
func dependencySpecs(text string) []string {
	var file map[string]any
	if json.Unmarshal([]byte(text), &file) != nil {
		return nil // no package manager takes it either
	}

	var specs []string
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			specs = append(specs, v)
		case map[string]any:
			for _, inner := range v {
				walk(inner)
			}
		}
	}
	for _, key := range []string{"dependencies", "devDependencies", "optionalDependencies", "peerDependencies", "overrides", "resolutions"} {
		walk(file[key])
	}
	if pnpm, ok := file["pnpm"].(map[string]any); ok {
		walk(pnpm["overrides"])
	}
	return specs
}
