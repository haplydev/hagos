package main

import (
	"errors"
	"strings"
	"testing"
)

func TestUpgradeDiff(t *testing.T) {
	app := writeRepo(t, t.TempDir(), "app", map[string]string{
		"package.json":          `{"dependencies":{"@team/ui":"^1.9.0"},"workspaces":["apps/*"]}`,
		"apps/web/package.json": `{"devDependencies":{"utils":"2.0.0"}}`,
		"pnpm-lock.yaml":        "resolution: {tarball: https://registry.example/ui-1.9.0.tgz}\n",
		"other/yarn.lock":       "unchanged",
		"app.js":                "before",
	})
	f := &fake{origin: "https://github.com/team/app.git"}
	w := f.world()
	task := reviewTask{GitHub: "team/app", Packages: map[string]string{"@team/ui": "1.10.0", "utils": "2.0.1"}}
	files := map[string]string{
		"package.json":          `{"dependencies":{"@team/ui":"^1.10.0"},"workspaces":["apps/*"]}`,
		"apps/web/package.json": `{"devDependencies":{"utils":"2.0.1"}}`,
		"pnpm-lock.yaml":        "resolution: {tarball: https://registry.example/ui-1.10.0.tgz}\n",
	}
	// The checkout stays on the old version, as when a node shipped the PR.
	merge(t, app, files)
	git(t, app.Path, "fetch", "-q", "origin")
	base, _ := execRun(t.Context(), app.Path, "", "git", "rev-parse", "HEAD")
	base = strings.TrimSpace(base)
	check := func(want string) {
		t.Helper()
		head, err := execRun(t.Context(), app.Path, "", "git", "rev-parse", "origin/main")
		if err != nil {
			t.Fatal(err)
		}
		err = w.checkUpgrade(t.Context(), app.Path, task, base, strings.TrimSpace(head))
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
	f.readErr = errors.New("temporary read failure")
	check("temporary read failure")
	f.readErr = nil
	check("")

	task.Packages["absent"] = "2.0.0"
	check("missing upgrade")
	delete(task.Packages, "absent")
	f.origin = "git@github.com:other/app.git"
	check("origin changed")
	f.origin = "git@github.com:team/app.git"

	merge(t, app, map[string]string{"pnpm-lock.yaml": "resolution: {tarball: https://other.example/ui-1.10.0.tgz}\n"})
	git(t, app.Path, "fetch", "-q", "origin")
	check("lockfile source")

	merge(t, app, map[string]string{"pnpm-lock.yaml": "version: git+https://registry.example/ui.git\n"})
	git(t, app.Path, "fetch", "-q", "origin")
	check("lockfile source")

	merge(t, app, map[string]string{"other/yarn.lock": "not related to the upgrade"})
	git(t, app.Path, "fetch", "-q", "origin")
	check("unrelated lockfile")

	merge(t, app, map[string]string{"app.js": "some unrelated change"})
	git(t, app.Path, "fetch", "-q", "origin")
	check("app.js")
}

func TestOnlyRequestedVersions(t *testing.T) {
	task := reviewTask{Packages: map[string]string{"ui": "2.0.0"}}
	old := `{"name":"app","dependencies":{"ui":"^1.0.0","other":"1.0.0"}}`
	for _, next := range []string{
		`{"name":"app","dependencies":{"ui":"2.0.1","other":"1.0.0"}}`,
		`{"name":"app","dependencies":{"ui":"^2.0.0 || 3","other":"1.0.0"}}`,
		`{"name":"app","dependencies":{"ui":"2.0.0","other":"2.0.0"}}`,
		`{"name":"app","dependencies":{"ui":"2.0.0","other":"1.0.0"},"scripts":{"postinstall":"bad"}}`,
		`{"name":"app","dependencies":{"ui":"2.0.0","other":"1.0.0"},"name":"app"}`,
		`{"name":"app","dependencies":{"ui":2,"other":"1.0.0"}}`,
		`{"name":"app","dependencies":{"ui":"2.0.0"}}`,
		`{"name":"app","dependencies":{"ui":"2.0.0","other":"1.0.0"}}{}`,
		`null`, "",
	} {
		if err := task.checkManifest([]byte(old), []byte(next), map[string]bool{}); err == nil {
			t.Errorf("accepted %s", next)
		}
	}
}
