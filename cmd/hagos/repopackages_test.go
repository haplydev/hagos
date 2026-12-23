package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/workstream"
)

// repo makes a repo with a package.json, as origin's main has it.
func (st *streamTest) repo(name, packageJSON string) {
	st.t.Helper()
	if _, err := git.Run(st.repos, "init", "-q", "-b", "main", name); err != nil {
		st.t.Fatal(err)
	}
	st.packageJSON(name, packageJSON)
}

// packageJSON changes the package.json of a repo, also on origin.
func (st *streamTest) packageJSON(name, text string) {
	st.t.Helper()
	if err := os.WriteFile(filepath.Join(st.repos, name, "package.json"), []byte(text), 0o644); err != nil {
		st.t.Fatal(err)
	}
	st.git(name, "add", "package.json")
	st.git(name, "commit", "-q", "-m", "packages")
	st.git(name, "update-ref", "refs/remotes/origin/main", "HEAD")
}

// knownRepos are the repos of the test, as Hagos finds them.
func (st *streamTest) knownRepos() []config.KnownRepo {
	st.t.Helper()
	cfg, err := config.Load(nil)
	if err != nil {
		st.t.Fatal(err)
	}
	return config.WorkRepos(cfg)
}

// age makes what is saved of all repos older.
func (st *streamTest) age(d time.Duration) {
	st.t.Helper()
	saved := loadPackages()
	for path, p := range saved {
		p.Checked = p.Checked.Add(-d)
		saved[path] = p
	}
	if err := savePackages(saved); err != nil {
		st.t.Fatal(err)
	}
}

// Libraries of the ticked repos are on top, and the few apps of a library.
// None is ticked.
func TestGuessFromPackages(t *testing.T) {
	st := newStreamTest(t)
	st.packageJSON("ui", `{"name":"@acme/ui","devDependencies":{"@acme/lint":"1.0.0"}}`)
	st.repo("lint", `{"name":"@acme/lint"}`)
	st.repo("site", `{"name":"site","private":true}`)
	st.packageJSON("shop", `{"name":"shop","private":true,"dependencies":{"@acme/ui":"^2.0.0","react":"19","site":"1.0.0"}}`)

	// site is private: the package shop has is another one.
	st.wantGuess("fix shop", "", "[x] shop: named in the goal", "[ ] ui: shop uses it")
	st.wantGuess("a new button", "ui", "[x] ui: you are in it", "[ ] lint: ui uses it", "[ ] shop: uses ui")
	st.wantGuess("something else", "")

	// What is known from before comes first, and its libraries count too.
	st.must("one login", "-b", "login", "--repos", "deploy,shop")
	st.change("login", func(w *workstream.Workstream) { w.Created = time.Date(2026, 12, 3, 12, 0, 0, 0, time.Local) })
	st.wantGuess("fix deploy", "", "[x] deploy: named in the goal", `[x] shop: with deploy in "one login" (Dec 3)`, "[ ] ui: shop uses it")
	st.must("forget", "login")

	// A library with many apps does not put them all on top.
	for i := range maxUsers {
		st.repo(fmt.Sprintf("app%d", i), `{"dependencies":{"@acme/ui":"^2.0.0"}}`)
	}
	st.wantGuess("fix ui", "", "[x] ui: named in the goal", "[ ] lint: ui uses it")
}

// Without a terminal only the ticked ones are taken, so the packages are not
// read. The list in fzf has them.
func TestPackagesAreNotTaken(t *testing.T) {
	st := newStreamTest(t)
	st.packageJSON("ui", `{"name":"@acme/ui"}`)
	st.packageJSON("shop", `{"dependencies":{"@acme/ui":"^2.0.0"}}`)

	out := st.must("fix shop", "-b", "new")
	if w := st.get("new"); len(w.Repos) != 1 || strings.Contains(out, "takes ui") {
		t.Errorf("%+v\n%s", w, out)
	}
	if _, err := os.Stat(packagesFile()); err == nil {
		t.Error("read the packages for a list nobody sees")
	}

	fzf := st.fzf()
	fzf.write("ticks", "shop")
	st.must("fix shop again", "-b", "seen")
	if list := fzf.read("list"); !strings.Contains(list, "\tshop uses it\n") {
		t.Errorf("the list:\n%s", list)
	}
}

// The list uses what is saved, and reads it again when the watch did not.
func TestPackagesAreSaved(t *testing.T) {
	st := newStreamTest(t)
	st.packageJSON("ui", `{"name":"@acme/ui"}`)
	st.packageJSON("shop", `{}`)
	st.wantGuess("fix shop", "", "[x] shop: named in the goal")

	st.packageJSON("shop", `{"dependencies":{"@acme/ui":"^2.0.0"}}`)
	st.wantGuess("fix shop", "", "[x] shop: named in the goal")
	st.age(packagesOld + time.Minute)
	st.wantGuess("fix shop", "", "[x] shop: named in the goal", "[ ] ui: shop uses it")

	// The watch reads all that has a new commit.
	st.packageJSON("shop", `{}`)
	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	(&packagesWatch{a: &app{cfg: cfg}}).tick(t.Context())
	st.wantGuess("fix shop", "", "[x] shop: named in the goal")

	// A repo that is gone leaves the file, and a broken file is made again.
	gone := filepath.Join(st.repos, "ui")
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	st.wantGuess("fix shop", "", "[x] shop: named in the goal")
	if saved := loadPackages(); len(saved) != 2 || !saved[gone].Checked.IsZero() {
		t.Errorf("saved: %+v", saved)
	}
	for _, text := range []string{"{", "null"} {
		if err := os.WriteFile(packagesFile(), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		st.wantGuess("fix shop", "", "[x] shop: named in the goal")
		if saved := loadPackages(); len(saved) != 2 {
			t.Errorf("after a broken file (%s): %+v", text, saved)
		}
	}
}

// A repo that cannot be read keeps what it had, and is tried again.
func TestPackagesReadFails(t *testing.T) {
	st := newStreamTest(t)
	st.packageJSON("ui", `{"name":"@acme/ui"}`)
	st.packageJSON("shop", `{"dependencies":{"@acme/ui":"^2.0.0"}}`)
	if _, err := packagesOf(t.Context(), st.knownRepos(), 0); err != nil {
		t.Fatal(err)
	}
	st.age(packagesOld + time.Minute)

	stopped, stop := context.WithCancel(t.Context())
	stop()
	got, err := packagesOf(stopped, st.knownRepos(), packagesOld)
	if err == nil || !strings.Contains(err.Error(), "shop: ") {
		t.Errorf("err = %v", err)
	}
	shop := got[filepath.Join(st.repos, "shop")]
	if strings.Join(shop.Uses, " ") != "@acme/ui" || time.Since(shop.Checked) < packagesOld {
		t.Errorf("shop = %+v", shop)
	}

	got, err = packagesOf(t.Context(), st.knownRepos(), packagesOld)
	if err != nil || time.Since(got[filepath.Join(st.repos, "shop")].Checked) > time.Minute {
		t.Errorf("not tried again: %+v, %v", got, err)
	}
}

// One broken repo does not hide the others, and the watch says it once.
func TestPackagesBrokenRepo(t *testing.T) {
	st := newStreamTest(t)
	st.packageJSON("ui", `{"name":"@acme/ui"}`)
	st.packageJSON("shop", `{"dependencies":{"@acme/ui":"^2.0.0"}}`)
	index := filepath.Join(st.repos, "deploy", ".git", "index")
	if err := os.WriteFile(index, []byte("not an index"), 0o644); err != nil {
		t.Fatal(err)
	}

	st.wantGuess("fix shop", "", "[x] shop: named in the goal", "[ ] ui: shop uses it")

	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	w := &packagesWatch{a: &app{cfg: cfg}}
	first := captureStdout(t, func() { w.tick(t.Context()) })
	second := captureStdout(t, func() { w.tick(t.Context()) })
	if !strings.Contains(first, "deploy: git ls-files") || second != "" {
		t.Errorf("the watch said:\n%s\nthen:\n%s", first, second)
	}

	if err := os.Remove(index); err != nil {
		t.Fatal(err)
	}
	if out := captureStdout(t, func() { w.tick(t.Context()) }); out != "" || w.told != "" {
		t.Errorf("after the fix: %q, told %q", out, w.told)
	}
}
