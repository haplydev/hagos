package phone

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
)

func TestParseMerged(t *testing.T) {
	out := `{"data":{"search":{"pageInfo":{"hasNextPage":true,"endCursor":"Y3Vyc29yOjM="},"nodes":[
		{"number":33,"title":"Older","url":"https://github.com/o/b/pull/33","mergedAt":"2026-11-14T21:06:05Z","updatedAt":"2026-11-15T09:00:00Z","additions":62,"deletions":3,"repository":{"nameWithOwner":"o/b"}},
		{},
		{"number":46,"title":"Newer","url":"https://github.com/o/a/pull/46","mergedAt":"2026-11-15T06:30:02Z","updatedAt":"2026-11-15T06:30:03Z","additions":393,"deletions":38,"repository":{"nameWithOwner":"o/a"}},
		{"number":7,"title":"Not merged","url":"https://github.com/o/a/pull/7","mergedAt":null,"repository":{"nameWithOwner":"o/a"}}]}}}`
	page, err := ParseMerged([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	if len(page.PRs) != 2 || page.PRs[0].Number != 46 || page.PRs[1].Number != 33 {
		t.Fatalf("want #46 then #33, got %+v", page.PRs)
	}
	if p := page.PRs[0]; p.Repo != "o/a" || p.Title != "Newer" || p.Additions != 393 || p.Deletions != 38 {
		t.Errorf("first PR = %+v", p)
	}
	if page.Next != "Y3Vyc29yOjM=" {
		t.Errorf("next = %q", page.Next)
	}
	// The oldest update on the page: later pages hold only PRs merged before it.
	if want := time.Date(2026, 11, 15, 6, 30, 3, 0, time.UTC); !page.Until.Equal(want) {
		t.Errorf("until = %v, want %v", page.Until, want)
	}

	last, err := ParseMerged([]byte(`{"data":{"search":{"pageInfo":{"hasNextPage":false,"endCursor":"eA=="},"nodes":[]}}}`))
	if err != nil || last.Next != "" || !last.Until.IsZero() || last.PRs == nil {
		t.Errorf("last page = %+v, %v; want no next, no until and an empty list", last, err)
	}
}

func TestHandleMergedCursor(t *testing.T) {
	rm := New(Deps{})
	for _, after := range []string{"a%20b", "x%22%3B"} {
		w := httptest.NewRecorder()
		rm.handleMerged(w, httptest.NewRequest("GET", "/api/merged?after="+after, nil))
		if w.Code != http.StatusBadRequest {
			t.Errorf("after=%s: status %d, want 400", after, w.Code)
		}
	}
}

func TestMergedQuery(t *testing.T) {
	got := MergedQuery([]string{"work/b", "", "work/a", "work/b", "x/y repo:other/z", "nope", "a/b/c"})
	if want := "is:pr is:merged author:@me sort:updated-desc repo:work/a repo:work/b"; got != want {
		t.Errorf("query = %q, want %q", got, want)
	}
	// No repos must not become a search of every repo.
	if got := MergedQuery([]string{"", "local-only"}); got != "" {
		t.Errorf("no repos: %q, want \"\"", got)
	}
	if page, err := FetchMerged("", ""); err != nil || page.PRs == nil || len(page.PRs) != 0 || page.Next != "" {
		t.Errorf("no repos: %+v, %v; want an empty list and no GitHub", page, err)
	}
}

// The query names the repos this Mac knows by their origin on GitHub, not by
// folder, and leaves out repos that are not on GitHub.
func TestServerMergedQuery(t *testing.T) {
	root := t.TempDir()
	repo := func(dir, origin string) {
		t.Helper()
		path := filepath.Join(root, dir)
		args := [][]string{{"init", "-q", path}}
		if origin != "" {
			args = append(args, []string{"-C", path, "remote", "add", "origin", origin})
		}
		for _, a := range args {
			if out, err := exec.Command("git", a...).CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v %s", a, err, out)
			}
		}
	}
	repo("mine/app", "git@github.com:work-org/App.git")
	repo("mine/site", "https://github.com/work-org/site")
	repo("mine/local", "")
	repo("mine/lab", "https://gitlab.com/work-org/lab.git")

	rm := New(Deps{Cfg: config.Config{ReposDirs: []string{root}}})
	got, here := rm.mergedQuery()
	if want := "is:pr is:merged author:@me sort:updated-desc repo:work-org/App repo:work-org/site"; got != want {
		t.Errorf("query = %q, want %q", got, want)
	}
	if want := (checkouts{"work-org/app": "mine/app", "work-org/site": "mine/site"}); !maps.Equal(here, want) {
		t.Errorf("checkouts = %v, want %v", here, want)
	}

	empty := New(Deps{Cfg: config.Config{ReposDirs: []string{t.TempDir()}}})
	if got, _ := empty.mergedQuery(); got != "" {
		t.Errorf("no repos: %q", got)
	}
	w := httptest.NewRecorder()
	empty.handleMerged(w, httptest.NewRequest("GET", "/api/merged", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"prs":[]`) {
		t.Errorf("no repos: %d %s, want an empty list", w.Code, w.Body)
	}
}

func TestNewCheckouts(t *testing.T) {
	paths := []string{"/dev/me/app-old", "/dev/work/app", "/dev/me/app", "/dev/me/local"}
	slugs := []string{"Work/App", "work/app", "work/app", ""}

	// The one in the folder of the same name, wherever it is in the list.
	if got, want := newCheckouts(paths, slugs), (checkouts{"work/app": "work/app"}); !maps.Equal(got, want) {
		t.Errorf("checkouts = %v, want %v", got, want)
	}

	// None has the name: the first.
	paths[1] = "/dev/other/app"
	if got, want := newCheckouts(paths, slugs), (checkouts{"work/app": "me/app-old"}); !maps.Equal(got, want) {
		t.Errorf("checkouts = %v, want %v", got, want)
	}
}

// Each merged PR says which repo here a follow-up starts in, on the first
// page, from the cache and on the next pages.
func TestMergedCheckout(t *testing.T) {
	root, bin := t.TempDir(), t.TempDir()
	path := filepath.Join(root, "mine", "app")
	for _, args := range [][]string{{"init", "-q", path}, {"-C", path, "remote", "add", "origin", "https://github.com/work-org/App"}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}

	answer := `{"data":{"search":{"pageInfo":{"hasNextPage":true,"endCursor":"eA=="},"nodes":[
		{"number":2,"title":"Here","url":"https://github.com/work-org/app/pull/2","mergedAt":"2026-11-15T06:30:02Z","repository":{"nameWithOwner":"work-org/app"}},
		{"number":1,"title":"Moved","url":"https://github.com/new-org/app/pull/1","mergedAt":"2026-11-14T06:30:02Z","repository":{"nameWithOwner":"new-org/app"}}]}}}`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\ncat <<'EOF'\n"+answer+"\nEOF\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	rm := New(Deps{Cfg: config.Config{ReposDirs: []string{root}}})
	for _, url := range []string{"/api/merged", "/api/merged", "/api/merged?after=eA=="} {
		w := httptest.NewRecorder()
		rm.handleMerged(w, httptest.NewRequest("GET", url, nil))

		var page MergedPage
		if err := json.Unmarshal(w.Body.Bytes(), &page); w.Code != 200 || err != nil || len(page.PRs) != 2 {
			t.Fatalf("%s: %d %s", url, w.Code, w.Body)
		}
		if a, b := page.PRs[0].Checkout, page.PRs[1].Checkout; a != "mine/app" || b != "" {
			t.Errorf("%s: checkouts %q and %q, want mine/app and none", url, a, b)
		}
	}
}

func TestStartFollowUp(t *testing.T) {
	rm := New(Deps{Remotes: func() []fleet.Machine { return []fleet.Machine{{Name: "vm-1"}} }})
	var ran [][]string
	rm.hagosCmd = func(args []string) *exec.Cmd {
		ran = append(ran, args)
		return exec.Command("true")
	}
	start := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		rm.handleStart(w, httptest.NewRequest("POST", "/api/start", strings.NewReader(body)))
		return w
	}

	w := start(`{"text":"the comments are lost","repo":"me/app","machine":"vm-1","follow_up":"https://github.com/me/app/pull/399"}`)
	var res struct{ ID string }
	if err := json.Unmarshal(w.Body.Bytes(), &res); w.Code != 200 || err != nil {
		t.Fatalf("start: %d %s", w.Code, w.Body)
	}
	waitJob(t, rm, res.ID)
	want := []string{"--follow-up", "https://github.com/me/app/pull/399", "--on", "vm-1", "--repo", "me/app", "--work", "--", "the comments are lost"}
	if len(ran) != 1 || !slices.Equal(ran[0], want) {
		t.Errorf("ran %q, want %q", ran, want)
	}

	for _, bad := range []string{"399", "--here", "https://github.com/me/app/issues/399", "https://github.com/me/app/pull/399 --here", "https://evil.example/me/app/pull/399"} {
		if w := start(`{"text":"fix it","follow_up":"` + bad + `"}`); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "follow_up") {
			t.Errorf("%q: %d %s", bad, w.Code, w.Body)
		}
	}
	if len(ran) != 1 {
		t.Errorf("a refused start ran: %q", ran)
	}
}
