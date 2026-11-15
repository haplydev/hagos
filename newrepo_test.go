package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func gitTestEnv(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir()) // git reads its ignore file from there too
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_NAME"} {
		t.Setenv(k, "t")
	}
	for _, k := range []string{"GIT_AUTHOR_EMAIL", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "t@t")
	}
}

func TestCreateRepo(t *testing.T) {
	gitTestEnv(t)
	dir := filepath.Join(t.TempDir(), "github.com", "me") // not there yet
	path, err := createRepo(dir, "my-app")
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(path, "README.md")); string(data) != "# my-app\n" {
		t.Errorf("README.md = %q", data)
	}
	if out, err := git(path, "log", "--format=%s"); err != nil || out != "Initial commit" {
		t.Errorf("log = %q, %v", out, err)
	}
	if out, _ := git(path, "status", "--porcelain"); out != "" {
		t.Errorf("not clean: %q", out)
	}
	if _, err := createRepo(dir, "my-app"); err == nil || !strings.Contains(err.Error(), "there already") {
		t.Errorf("second create: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Error("a failed create must not remove a repo that was there")
	}
}

func TestCheckRepoName(t *testing.T) {
	for _, name := range []string{"app", "my-app", "my_app.v2", "A1"} {
		if err := checkRepoName(name); err != nil {
			t.Errorf("%q: %v", name, err)
		}
	}
	for _, name := range []string{"", ".hidden", "-x", "a/b", "../up", "a..b", "x.git", "has space", strings.Repeat("a", 101)} {
		if checkRepoName(name) == nil {
			t.Errorf("%q should be refused", name)
		}
	}
}

func TestNewRepoDirs(t *testing.T) {
	repos := []knownRepo{
		{Path: "/d/github.com/me/a"}, {Path: "/d/github.com/me/b"}, {Path: "/d/github.com/me/c"},
		{Path: "/d/junk/x"}, {Path: "/d/github.com/work/y"}, {Path: "/d/github.com/work/z"},
	}
	got := newRepoDirs(Config{}, repos)
	want := []string{"/d/github.com/me", "/d/github.com/work", "/d/junk"}
	if !slices.Equal(got, want) {
		t.Errorf("most used first: %v, want %v", got, want)
	}
	got = newRepoDirs(Config{NewReposDir: "/d/junk/"}, repos)
	want = []string{"/d/junk", "/d/github.com/me", "/d/github.com/work"}
	if !slices.Equal(got, want) {
		t.Errorf("new_repos_dir first: %v, want %v", got, want)
	}
	root := t.TempDir()
	got = newRepoDirs(Config{ReposDirs: []string{filepath.Join(root, "missing"), root}}, nil)
	if !slices.Equal(got, []string{root}) {
		t.Errorf("no repos: %v, want the first repos_dirs folder there is", got)
	}
}

func TestGithubName(t *testing.T) {
	if got := githubName("/home/me/dev/github.com/acme", "app"); got != "acme/app" {
		t.Error(got)
	}
	if got := githubName("/home/me/code", "app"); got != "app" {
		t.Error(got)
	}
}

func TestHandleNewRepo(t *testing.T) {
	gitTestEnv(t)
	root := t.TempDir()
	mine := filepath.Join(root, "github.com", "me")
	if err := os.MkdirAll(filepath.Join(mine, "old", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	rm := &remote{a: &app{cfg: Config{ReposDirs: []string{root}}}}
	post := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		rm.handleNewRepo(w, httptest.NewRequest("POST", "/api/repos", strings.NewReader(body)))
		return w
	}
	if w := post(`{"name": "x", "dir": "/etc"}`); w.Code != http.StatusBadRequest {
		t.Errorf("a folder the phone was not shown: %d %s", w.Code, w.Body)
	}
	if w := post(`{"name": "../x"}`); w.Code != http.StatusBadRequest {
		t.Errorf("bad name: %d %s", w.Code, w.Body)
	}
	if w := post(`{"name": "old"}`); w.Code != http.StatusConflict {
		t.Errorf("a repo that is there: %d %s", w.Code, w.Body)
	}
	if w := post(`{"name": "fresh", "dir": "` + mine + `"}`); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		rm.mu.Lock()
		st, log := rm.jobs[0].Status, rm.jobs[0].Log
		rm.mu.Unlock()
		if st == "done" {
			break
		}
		if st == "failed" || time.Now().After(deadline) {
			t.Fatalf("job %s: %s", st, log)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(mine, "fresh", "README.md")); err != nil {
		t.Error(err)
	}
	if !slices.Contains(rm.repoNames(), "me/fresh") {
		t.Errorf("the new repo is not listed: %v", rm.repoNames())
	}
}

func TestUnpushedNewRepo(t *testing.T) {
	gitTestEnv(t)
	dir := t.TempDir()
	path, err := createRepo(dir, "app")
	if err != nil {
		t.Fatal(err)
	}
	if !unpushedNewRepo(path) {
		t.Error("a repo createRepo made, with no origin, can get its GitHub step again")
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if unpushedNewRepo(link) {
		t.Error("a symlink to a fresh repo must not be pushed")
	}
	if unpushedNewRepo(filepath.Join(path, "sub")) || unpushedNewRepo(filepath.Join(dir, "missing")) {
		t.Error("not a repo's top")
	}
	// gh made the GitHub repo and origin, but the push failed: a bare repo
	// stands in for GitHub.
	bare := filepath.Join(dir, "bare.git")
	if _, err := git(dir, "init", "-q", "--bare", bare); err != nil {
		t.Fatal(err)
	}
	if _, err := git(path, "remote", "add", "origin", bare); err != nil {
		t.Fatal(err)
	}
	if !unpushedNewRepo(path) {
		t.Error("an origin with no branches: the push is left")
	}
	if got := pushByHand(path, "me/app"); !strings.HasSuffix(got, "git push -u origin HEAD") {
		t.Errorf("by hand: %q", got)
	}
	if err := pushToGitHub(path, "me/app"); err != nil { // origin is there: only git push
		t.Fatal(err)
	}
	if heads, _ := git(bare, "branch", "--format=%(refname:short)"); heads == "" {
		t.Error("nothing was pushed")
	}
	if unpushedNewRepo(path) {
		t.Error("a pushed repo is done")
	}
	other, _ := createRepo(dir, "other")
	_ = os.WriteFile(filepath.Join(other, "x"), []byte("x"), 0o644)
	_, _ = git(other, "add", "x")
	_, _ = git(other, "-c", "commit.gpgsign=false", "commit", "-qm", "more")
	if unpushedNewRepo(other) {
		t.Error("a repo with more work in it is not a fresh one")
	}
}

// hereMux is a mux that runs agentctl in a pane of workspace w1.
type hereMux struct{ Mux }

func (hereMux) Here() string                     { return "w1" }
func (hereMux) Workspaces() ([]Workspace, error) { return nil, nil }

// With --repo, --here must not take the workspace agentctl runs in: it
// shows another checkout.
func TestLaunchHereWithRepo(t *testing.T) {
	r := &Repo{Checkout: "/x/app", Primary: "/x/app", Name: "app", Branch: "main"}
	for _, tc := range []struct{ repo, want string }{{"", "workspace w1"}, {"/x/app", "workspace -"}} {
		a := &app{o: options{here: true, dryRun: true, repo: tc.repo}, r: r, h: hereMux{}}
		out := captureStdout(t, func() {
			if err := a.launchHere(Task{Kind: "prompt"}); err != nil {
				t.Error(err)
			}
		})
		if !strings.Contains(out, tc.want) {
			t.Errorf("--repo %q: %q, want %q", tc.repo, out, tc.want)
		}
	}
}
