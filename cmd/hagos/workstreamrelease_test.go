package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/store"
)

// releaseTest is an orderTest where shop has an origin to push to, and npm is a
// script that knows the packages in a folder.
type releaseTest struct {
	*orderTest
	shop string // its checkout
	npm  string // has a file for each package@latest, and asked
}

func newReleaseTest(t *testing.T) *releaseTest {
	t.Helper()
	ot := newOrderTest(t)
	rt := &releaseTest{orderTest: ot, shop: filepath.Join(ot.repos, "shop"), npm: t.TempDir()}

	oldRetry := releaseRetry
	releaseRetry = 0
	t.Cleanup(func() { releaseRetry = oldRetry })

	// origin still looks like the one on GitHub.
	bare := filepath.Join(t.TempDir(), "shop.git")
	rt.git("init", "-q", "--bare", bare)
	rt.git("config", "url."+bare+".insteadOf", "git@github.com:acme/shop.git")
	rt.push()

	script := `#!/bin/sh
echo "$2" >> ` + rt.npm + `/asked
if [ -f "` + rt.npm + `/$2" ]; then exec /bin/cat "` + rt.npm + `/$2"; fi
if [ -f "` + rt.npm + `/down" ]; then echo '{"error":{"code":"ECONNREFUSED","summary":"no network"}}'; exit 1; fi
echo '{"error":{"code":"E404","summary":"Not Found"}}'
exit 1
`
	if err := os.WriteFile(filepath.Join(os.Getenv("PATH"), "npm"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return rt
}

func (rt *releaseTest) git(args ...string) {
	rt.t.Helper()
	if _, err := git.Run(rt.shop, args...); err != nil {
		rt.t.Fatal(err)
	}
}

func (rt *releaseTest) push() {
	rt.t.Helper()
	rt.git("push", "-q", "origin", "main")
}

// makes commits a package.json for each name, by its folder.
func (rt *releaseTest) makes(packages map[string]string) {
	rt.t.Helper()
	for dir, text := range packages {
		file := filepath.Join(rt.shop, dir, "package.json")
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			rt.t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			rt.t.Fatal(err)
		}
	}
	rt.git("add", ".")
	rt.git("commit", "-q", "-m", "packages")
	rt.push()
}

// published puts name on npm, from commit ("" when npm does not know it).
func (rt *releaseTest) published(name, commit string) {
	rt.t.Helper()
	file := filepath.Join(rt.npm, name+"@latest")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		rt.t.Fatal(err)
	}
	text := `{"version":"1.0.0"}`
	if commit != "" {
		text = fmt.Sprintf(`{"version":"1.0.0","gitHead":%q}`, commit)
	}
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
		rt.t.Fatal(err)
	}
}

func (rt *releaseTest) asked() int {
	data, _ := os.ReadFile(filepath.Join(rt.npm, "asked"))
	return strings.Count(string(data), "\n")
}

func TestStartAfterReleasedOnNpm(t *testing.T) {
	rt := newReleaseTest(t)
	button := rt.row("shop", "button", "working")
	rt.makes(map[string]string{
		".":               `{"name":"root","private":true,"workspaces":["packages/*"]}`,
		"packages/ui":     `{"name":"@acme/ui"}`,
		"packages/tokens": `{"name":"@acme/tokens"}`,
		"packages/new":    `{"name":"@acme/new"}`,
		"packages/trips":  `{"name":"trips"}`,
	})
	first := rt.commit("shop")
	rt.push()
	rt.published("@acme/ui", first)
	rt.published("@acme/tokens", first)
	rt.published("trips", strings.Repeat("a", 40)) // of someone else

	// The label tells ripple to leave the two packages to this piece.
	it := rt.after("button=released")
	if it.Waits != "until button (shop) is released" || it.labels()[upgradesLabel] != "@acme/tokens,@acme/ui" {
		t.Fatalf("waits %q, labels %v", it.Waits, it.labels())
	}
	rt.waits("not merged", "until button (shop) is released")

	merge := rt.commit("shop")
	rt.push()
	rt.happened("merged", button, 10*time.Second, mergedAs(4, merge))
	rt.waits("merged", "until button (shop) is released (merged)")

	// npm is down for one, and says no commit for the other.
	if err := os.Remove(filepath.Join(rt.npm, "@acme/ui@latest")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rt.npm, "down"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	rt.published("@acme/tokens", "")
	rt.waits("npm is down", "Hagos cannot tell now: npm view @acme/ui: no network; npm does not say which commit the latest @acme/tokens is from")

	// A later commit is released. One package that has it is enough.
	later := rt.commit("shop")
	rt.push()
	rt.published("@acme/tokens", later)
	rt.starts("released")
}

// A repo with no package on npm is released with a tag, when that is on GitHub.
func TestStartAfterReleasedInATag(t *testing.T) {
	rt := newReleaseTest(t)
	button := rt.row("shop", "button", "working")
	rt.makes(map[string]string{".": `{"name":"shop"}`})

	rt.refusedAfter("Hagos cannot see when shop is released", "button=released")
	rt.git("tag", "v1")
	rt.refusedAfter("no tag on GitHub", "button=released")
	rt.git("push", "-q", "origin", "v1")

	it := rt.after("button=released")
	if label, ok := it.labels()[upgradesLabel]; ok {
		t.Errorf("label %q, with no package", label)
	}

	merge := rt.commit("shop")
	rt.push()
	rt.happened("merged", button, 10*time.Second, mergedAs(4, merge))
	rt.waits("merged", "is released (merged)")
	rt.git("tag", "-a", "v2", "-m", "two")
	rt.waits("the tag is only here", "is released (merged)")

	// It was made on GitHub, and is not here yet.
	rt.git("push", "-q", "origin", "v2")
	rt.git("tag", "-d", "v2")
	rt.starts("released")
}

func TestStartAfterReleasedRefused(t *testing.T) {
	rt := newReleaseTest(t)
	rt.row("shop", "button", "working")
	rt.makes(map[string]string{".": `{"name":"@acme/ui"}`})

	if err := os.WriteFile(filepath.Join(rt.npm, "down"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	rt.refusedAfter("cannot ask npm what shop has released: npm view @acme/ui: no network", "button=released")

	if err := os.Remove(filepath.Join(os.Getenv("PATH"), "npm")); err != nil {
		t.Fatal(err)
	}
	rt.refusedAfter("executable file not found", "button=released")

	if q := testQueue(t); len(q.Items) != 0 {
		t.Errorf("a refused start is in the queue: %+v", q.Items)
	}
}

// What people look at asks npm nothing. The watch service does, also for a PR
// that nobody merges by itself, and keeps what it saw.
func TestMergeAfterReleased(t *testing.T) {
	rt := newReleaseTest(t)
	button := rt.row("shop", "button", "working")
	rt.makes(map[string]string{".": `{"name":"@acme/ui"}`})
	first := rt.commit("shop")
	rt.push()
	rt.published("@acme/ui", first)

	wt := rt.ordered("use-button", "button=released")
	if err := saveEventState(eventState{At: time.Now(), Worktrees: rt.trees}); err != nil {
		t.Fatal(err)
	}
	merge := rt.commit("shop")
	rt.push()
	rt.happened("merged", button, 10*time.Second, mergedAs(4, merge))
	rt.block("merged", wt, "holds it back until button (shop) is released (merged)")
	rt.published("@acme/ui", merge)

	before := rt.asked()
	if note := shipOrderNote(wt.Path); !strings.Contains(note, "is released (merged)") {
		t.Errorf("ship says %q", note)
	}
	if n := rt.asked() - before; n != 0 {
		t.Errorf("a quick look asked npm %d times", n)
	}

	(&releaseWatch{}).tick()
	if note := shipOrderNote(wt.Path); note != "" {
		t.Errorf("after the watch service saw it, ship says %q", note)
	}

	// It is kept: npm is not asked again, and a release is not taken back.
	before = rt.asked()
	rt.published("@acme/ui", first)
	rt.block("released", wt, "")
	if n := rt.asked() - before; n != 0 {
		t.Errorf("npm was asked %d times after the release was seen", n)
	}
}

// The start of a piece whose library is out already has the label too: ripple
// may be about to do the same upgrade.
func TestReleasedAlreadyHasTheLabel(t *testing.T) {
	rt := newReleaseTest(t)
	rt.makes(map[string]string{".": `{"name":"@acme/ui"}`})
	merge := rt.commit("shop")
	rt.push()
	rt.published("@acme/ui", merge)
	button := rt.row("shop", "button", "idle")
	url := "https://github.com/acme/shop/pull/4"
	rt.rows[0].PR = &fleet.ListPR{State: "merged", URL: url}
	rt.happened("merged", button, 10*time.Second, mergedAs(4, merge), func(ev *pluginEvent) { ev.PR.URL = url })

	a, rest, queued, err := rt.gate("--repo", "ui", "--start-after", "button=released", "use the button")
	if err != nil || queued {
		t.Fatalf("queued %v, %v", queued, err)
	}
	if a.o.labels[upgradesLabel] != "@acme/ui" || !slices.Contains(rest, "--label=upgrades=@acme/ui") {
		t.Errorf("labels %v, then %q", a.o.labels, rest)
	}
}

// An answer that says no counts for a while, so the phone app and the queue do
// not ask npm each time. What was seen long ago goes from the database.
func TestReleaseAnswersAreKept(t *testing.T) {
	rt := newReleaseTest(t)
	releaseRetry = time.Hour
	merge := rt.commit("shop")
	db, err := store.Default()
	if err != nil {
		t.Fatal(err)
	}
	c := afterPiece{State: afterReleased, Path: rt.shop, Packages: "@acme/ui", Commit: merge}

	for range 2 {
		if so, err := released(db, c, false); so || err == nil {
			t.Errorf("released %v, %v", so, err)
		}
	}
	if n := rt.asked(); n != 1 {
		t.Errorf("npm was asked %d times, want 1", n)
	}

	old := time.Now().Add(-releaseKeep - time.Hour)
	if err := errors.Join(keepRelease(db, "old", old), keepRelease(db, "new", time.Now())); err != nil {
		t.Fatal(err)
	}
	var left string
	if err := db.QueryRow(`SELECT group_concat(sha) FROM releases`).Scan(&left); err != nil || left != "new" {
		t.Errorf("kept %q, %v", left, err)
	}
}

// An agent that is started again in the worktree still does the upgrade.
func TestUpgradesLabelStays(t *testing.T) {
	rt := newReleaseTest(t)
	wt := rt.row("ui", "use-button", "idle")
	old := readTaskJSON(wt.Path)
	old.Labels[upgradesLabel] = "@acme/ui"
	data, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := git.WriteIn(wt.Path, taskJSONFile, data, 0o644); err != nil {
		t.Fatal(err)
	}

	again := Task{Kind: "prompt", Notes: "go on"}
	carryStream(&again, wt.Path)
	if again.Labels[upgradesLabel] != "@acme/ui" || again.Labels[workstreamLabel] != "vipps" {
		t.Errorf("started again with %v", again.Labels)
	}
}

// Without the merge commit nothing can say that it is released.
func TestStartAfterReleasedNoCommit(t *testing.T) {
	rt := newReleaseTest(t)
	button := rt.row("shop", "button", "working")
	rt.git("tag", "v1")
	rt.git("push", "-q", "origin", "v1")
	rt.after("button=released")

	rt.happened("merged", button, 10*time.Second, withPR(4))
	started := rt.pass()
	if it := testQueue(t).Items[0]; started != "" || !strings.Contains(it.Failed, "after button (shop) was released, but Hagos does not know the merge commit") {
		t.Errorf("started %q, failed %q", started, it.Failed)
	}
}

// When npm does not answer, the watch log says so once. A PR that has ended
// waits for nothing.
func TestReleaseWatchSaysWhy(t *testing.T) {
	rt := newReleaseTest(t)
	button := rt.row("shop", "button", "working")
	rt.makes(map[string]string{".": `{"name":"@acme/ui"}`})
	rt.published("@acme/ui", rt.commit("shop"))
	wt := rt.ordered("use-button", "button=released")
	rt.happened("merged", button, 10*time.Second, mergedAs(4, rt.commit("shop")))

	if err := os.Remove(filepath.Join(rt.npm, "@acme/ui@latest")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rt.npm, "down"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	w := &releaseWatch{}
	look := func() string {
		if err := saveEventState(eventState{At: time.Now(), Worktrees: rt.trees}); err != nil {
			t.Fatal(err)
		}
		return captureStdout(t, w.tick)
	}

	if out := look(); !strings.Contains(out, "button (shop): npm view @acme/ui: no network") {
		t.Errorf("the log: %q", out)
	}
	if out := look(); out != "" {
		t.Errorf("told again: %q", out)
	}

	before := rt.asked()
	wt.PR, wt.PRState = 5, "MERGED"
	rt.trees[wt.key()] = wt
	look()
	if n := rt.asked() - before; n != 0 {
		t.Errorf("npm was asked %d times for a PR that is merged", n)
	}
}
