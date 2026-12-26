package main

import (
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
	"github.com/haplydev/hagos/internal/loop"
)

// Work pushed by a machine that is gone starts again in another clone:
// the branch from its commits, the rest as changes that are not committed,
// and the task it was started with (#167).
func TestResumeFromWip(t *testing.T) {
	_, wt, run := worktreeConfigEnv(t)
	os.WriteFile(filepath.Join(wt, "b.txt"), []byte("b\n"), 0o644)
	run(wt, "add", "b.txt")
	run(wt, "commit", "-qm", "on the branch")
	os.WriteFile(filepath.Join(wt, "a.txt"), []byte("a, changed\n"), 0o644)
	os.WriteFile(filepath.Join(wt, "c.txt"), []byte("c\n"), 0o644)
	os.MkdirAll(filepath.Join(wt, ".hagos"), 0o755)
	os.WriteFile(filepath.Join(wt, taskJSONFile), []byte(`{"kind":"prompt","text":"fix the login","labels":{"team":"web"}}`+"\n"), 0o644)
	os.WriteFile(filepath.Join(wt, contextFile), []byte("private\n"), 0o600)
	os.WriteFile(filepath.Join(wt, loop.ClaimFile), []byte("Issue #12\n"), 0o644)
	w, err := git.WipCommit(wt, "wip", wipExtra(wt), wipNever)
	if err != nil {
		t.Fatal(err)
	}
	ref := git.WipRef("box", "you/feat")
	if err := git.PushWip(wt, w.Commit, ref); err != nil {
		t.Fatal(err)
	}
	if _, err := git.Run(wt, "show", w.Commit+":"+contextFile); err == nil {
		t.Error("the private context went to origin")
	}
	if claim, _ := git.Run(wt, "show", w.Commit+":"+loop.ClaimFile); claim != "Issue #12" {
		t.Errorf("the claim of a loop run on origin = %q", claim)
	}

	// Another machine: a clone of origin.
	origin, _ := git.Run(wt, "remote", "get-url", "origin")
	other := filepath.Join(t.TempDir(), "repo")
	run(filepath.Dir(other), "clone", "-q", origin, other)
	r, err := git.Find(other)
	if err != nil {
		t.Fatal(err)
	}
	commit, _, err := git.FetchWip(r.Primary, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got := wipTaskArgs(r.Primary, commit); !slices.Equal(got, []string{"--label=team=web", "--work", "--", "fix the login"}) {
		t.Errorf("task args = %q", got)
	}

	o := startOptions(t, "-b", "you/feat", "--wip", ref)
	cfg, err := o.startConfig(r)
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("stop at herdr")
	a := &app{o: o, r: r, cfg: cfg, h: openMux{err: stop}}
	captureStdout(t, func() { err = a.launch(Task{}) })
	if !errors.Is(err, stop) {
		t.Fatalf("launch: %v", err)
	}
	path := filepath.Join(r.Primary, ".worktrees", "feat")
	for f, want := range map[string]string{"a.txt": "a, changed\n", "b.txt": "b\n", "c.txt": "c\n"} {
		if data, _ := os.ReadFile(filepath.Join(path, f)); string(data) != want {
			t.Errorf("%s = %q, want %q", f, data, want)
		}
	}
	if log, _ := git.Run(path, "log", "-1", "--format=%s"); log != "on the branch" {
		t.Errorf("HEAD = %q", log)
	}
	if status, _ := git.Run(path, "status", "--porcelain"); !strings.Contains(status, "M a.txt") || !strings.Contains(status, "?? c.txt") {
		t.Errorf("status:\n%s", status)
	}
	if note := a.resumeNote(); !strings.Contains(note, "started on box") {
		t.Errorf("note = %q", note)
	}

	// The start failed (at herdr): the work is still on origin.
	if found, err := git.ListWip(r.Primary); err != nil || len(found) != 1 {
		t.Fatalf("after a failed start, on origin: %v %v", found, err)
	}
	// The branch has a worktree here now: --wip is refused, not ignored.
	captureStdout(t, func() { err = a.launch(Task{}) })
	if err == nil || !strings.Contains(err.Error(), "has a worktree here already") {
		t.Errorf("launch into a worktree that is there: %v", err)
	}

	// The branch is there now, at the same commits: it is taken as it is.
	if _, err := wipBranch(r.Primary, "you/feat", ref); err != nil {
		t.Errorf("again: %v", err)
	}
}

// -n only shows what would happen: the work stays on origin.
func TestResumeDryRunKeepsWip(t *testing.T) {
	_, wt, run := worktreeConfigEnv(t)
	run(wt, "checkout", "-q", "-b", "you/dry")
	os.WriteFile(filepath.Join(wt, "d.txt"), []byte("d\n"), 0o644)
	w, err := git.WipCommit(wt, "wip", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ref := git.WipRef("box", "you/dry")
	if err := git.PushWip(wt, w.Commit, ref); err != nil {
		t.Fatal(err)
	}
	r, err := git.Find(wt)
	if err != nil {
		t.Fatal(err)
	}
	o := startOptions(t, "-n", "-b", "you/dry2", "--wip", ref)
	cfg, err := o.startConfig(r)
	if err != nil {
		t.Fatal(err)
	}
	a := &app{o: o, r: r, cfg: cfg, h: openMux{err: errors.New("no herdr")}}
	captureStdout(t, func() { err = a.launch(Task{}) })
	if err != nil {
		t.Fatalf("launch -n: %v", err)
	}
	if found, err := git.ListWip(r.Primary); err != nil || len(found) != 1 {
		t.Fatalf("after -n, on origin: %v %v", found, err)
	}
}

func TestResumeFlags(t *testing.T) {
	got := resumeFlags([]string{"--on", "vm", "resume", "eng-1", "-H", "codex", "--force"}, "eng-1")
	if want := []string{"--on", "vm", "-H", "codex"}; !slices.Equal(got, want) {
		t.Errorf("resumeFlags = %q, want %q", got, want)
	}
}

// wipGitHub makes origin of the worktree a GitHub repo over ssh, whose
// pushes land in bare repos under a temp folder instead (a recording
// transport). It gives the worktree, a function that tells which repos
// git pushed to, and the visibility GitHub says each repo has.
func wipGitHub(t *testing.T) (primary, root string, wt fleet.RemoteWorktree, pushes func() []string, vis map[string]string) {
	t.Helper()
	primary, path, run := worktreeConfigEnv(t)
	root = t.TempDir()
	for _, name := range []string{"private", "public", "other"} {
		run(root, "init", "-q", "--bare", filepath.Join(root, "acme", name+".git"))
	}
	log := filepath.Join(root, "pushes.log")
	ssh := filepath.Join(root, "ssh")
	// git runs: ssh [options] git@github.com "git-receive-pack 'acme/x.git'"
	script := `#!/bin/sh
for last; do :; done
eval "set -- $last"
echo "$2" >> "` + log + `"
exec "$1" "` + root + `/$2"
`
	if err := os.WriteFile(ssh, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_SSH_COMMAND", ssh)
	t.Setenv("GIT_SSH_VARIANT", "simple")
	run(primary, "remote", "set-url", "origin", "git@github.com:acme/private.git")

	vis = map[string]string{"acme/private": "private", "acme/public": "public", "acme/other": "private"}
	old := askVisibility
	askVisibility = func(slug string) (string, error) {
		v, ok := vis[slug]
		if !ok {
			return "", errors.New("could not resolve to a Repository")
		}
		return v, nil
	}
	resetVisibilities := func() {
		visibilities.Lock()
		visibilities.m = map[string]visibilityAt{}
		visibilities.Unlock()
	}
	resetVisibilities()
	t.Cleanup(func() { askVisibility = old; resetVisibilities() })

	pushes = func() []string {
		data, _ := os.ReadFile(log)
		return strings.Fields(string(data))
	}
	os.WriteFile(filepath.Join(path, "draft.txt"), []byte("not committed\n"), 0o644)
	return primary, root, fleet.RemoteWorktree{Name: "feat", Path: path, Primary: primary, Branch: "you/feat"}, pushes, vis
}

// The work goes only where git push sends it, and only when each of
// those places is a private GitHub repo: a pushurl or pushInsteadOf
// that points elsewhere than the fetch URL counts (#226).
func TestPushWipOnlyToPrivate(t *testing.T) {
	primary, root, wt, pushes, _ := wipGitHub(t)
	for _, tc := range []struct {
		name   string
		config [][]string
		want   string
	}{
		{"pushurl to a public repo", [][]string{{"remote.origin.pushurl", "git@github.com:acme/public.git"}}, "acme/public is public"},
		{"one of two pushurls public", [][]string{{"remote.origin.pushurl", "git@github.com:acme/other.git"}, {"--add", "remote.origin.pushurl", "git@github.com:acme/public.git"}}, "acme/public is public"},
		{"pushInsteadOf", [][]string{{"url.git@github.com:acme/public.git.pushInsteadOf", "git@github.com:acme/private.git"}}, "acme/public is public"},
		{"not GitHub", [][]string{{"remote.origin.pushurl", "https://user:s3cret@git.example.com/acme/private.git"}}, "https://git.example.com/acme/private.git, which is not a GitHub repo"},
		{"GitHub does not know it", [][]string{{"remote.origin.pushurl", "git@github.com:acme/gone.git"}}, "cannot tell whether acme/gone is private"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, c := range tc.config {
				if _, err := git.Run(primary, append([]string{"config"}, c...)...); err != nil {
					t.Fatal(err)
				}
			}
			defer func() {
				git.Run(primary, "config", "--unset-all", "remote.origin.pushurl")
				git.Run(primary, "config", "--remove-section", "url.git@github.com:acme/public.git")
			}()
			_, ok, err := pushWip(wt, wipPushed{}, "box", true)
			if ok || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("pushWip = %v, %v; want an error with %q", ok, err, tc.want)
			}
			if strings.Contains(fmt.Sprint(err), "s3cret") {
				t.Errorf("the password is in the error: %v", err)
			}
			if got := pushes(); len(got) > 0 {
				t.Errorf("pushed to %q", got)
			}
		})
	}

	// Fetch URL and push URL the same private repo: it goes there, and
	// only there.
	got, ok, err := pushWip(wt, wipPushed{}, "box", true)
	if err != nil || !ok {
		t.Fatalf("pushWip = %v, %v", ok, err)
	}
	if p := pushes(); !slices.Equal(p, []string{"acme/private.git"}) {
		t.Errorf("pushed to %q", p)
	}
	if _, err := git.Run(primary, "--git-dir", filepath.Join(root, "acme", "private.git"), "rev-parse", "--verify", got.Ref); err != nil {
		t.Errorf("not on origin: %v", err)
	}
}

// A repo made public gets no more work once GitHub's answer is old, and
// an answer GitHub cannot give, or gives empty, pushes nothing.
func TestPushWipVisibilityChanges(t *testing.T) {
	_, _, wt, pushes, vis := wipGitHub(t)
	asked := 0
	ask := askVisibility
	askVisibility = func(slug string) (string, error) { asked++; return ask(slug) }
	if _, ok, err := pushWip(wt, wipPushed{}, "box", true); err != nil || !ok {
		t.Fatalf("private: %v, %v", ok, err)
	}
	vis["acme/private"] = "public"
	if _, ok, err := pushWip(wt, wipPushed{}, "box", true); err != nil || !ok || asked != 1 {
		t.Fatalf("within the TTL: %v, %v, asked %d times", ok, err, asked)
	}
	age := func() {
		visibilities.Lock()
		for k, v := range visibilities.m {
			v.at = time.Now().Add(-visibilityTTL)
			visibilities.m[k] = v
		}
		visibilities.Unlock()
	}
	age()
	if _, ok, err := pushWip(wt, wipPushed{}, "box", true); ok || err == nil || !strings.Contains(err.Error(), "acme/private is public") {
		t.Errorf("made public: %v, %v", ok, err)
	}
	for _, v := range []string{"", "internal", "PRIVATE"} {
		vis["acme/private"] = v
		age()
		if _, ok, err := pushWip(wt, wipPushed{}, "box", true); ok || err == nil {
			t.Errorf("visibility %q: pushed", v)
		}
	}
	delete(vis, "acme/private")
	age()
	if _, ok, err := pushWip(wt, wipPushed{}, "box", true); ok || err == nil || !strings.Contains(err.Error(), "cannot tell") {
		t.Errorf("gh fails: %v, %v", ok, err)
	}
	if n := len(pushes()); n != 2 {
		t.Errorf("%d pushes, want the 2 while it was private", n)
	}
}

// Under autonomy = "local" the work stays here: no commit is made and
// GitHub is not asked.
func TestPushWipLocalAutonomy(t *testing.T) {
	primary, _, wt, pushes, _ := wipGitHub(t)
	os.WriteFile(filepath.Join(primary, ".hagos.toml"), []byte("autonomy = \"local\"\n"), 0o644)
	asked := false
	askVisibility = func(string) (string, error) { asked = true; return "private", nil }
	objects := func() string { out, _ := git.Run(primary, "count-objects", "-v"); return out }
	before := objects()
	_, ok, err := pushWip(wt, wipPushed{}, "box", true)
	if ok || err == nil || !strings.Contains(err.Error(), "autonomy = local") {
		t.Errorf("pushWip = %v, %v", ok, err)
	}
	if asked || len(pushes()) > 0 || objects() != before {
		t.Errorf("asked GitHub %v, pushed %q, objects %q -> %q", asked, pushes(), before, objects())
	}

	// A config that does not load allows no push either.
	os.WriteFile(filepath.Join(primary, ".hagos.toml"), []byte("autonomy = \n"), 0o644)
	if _, ok, err := pushWip(wt, wipPushed{}, "box", true); ok || err == nil || !strings.Contains(err.Error(), "does not load") {
		t.Errorf("broken config: %v, %v", ok, err)
	}
}

// The watch says why a worktree's work is not pushed once, and again
// only when that changes.
func TestWipWatchSaysOnce(t *testing.T) {
	w := &wipWatch{}
	out := captureStdout(t, func() {
		w.report([]string{"a: public", "b: local"})
		w.report([]string{"a: public", "b: local"})
		w.report([]string{"a: public"})
		w.report([]string{"a: public", "b: local"})
	})
	if n := strings.Count(out, "a: public"); n != 1 {
		t.Errorf("a said %d times:\n%s", n, out)
	}
	if n := strings.Count(out, "b: local"); n != 2 {
		t.Errorf("b said %d times, want again after it was fine:\n%s", n, out)
	}
}
