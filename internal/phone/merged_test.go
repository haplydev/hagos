package phone

import (
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hanse/agentctl/internal/config"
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
	if got, want := rm.mergedQuery(), "is:pr is:merged author:@me sort:updated-desc repo:work-org/App repo:work-org/site"; got != want {
		t.Errorf("query = %q, want %q", got, want)
	}
	empty := New(Deps{Cfg: config.Config{ReposDirs: []string{t.TempDir()}}})
	if got := empty.mergedQuery(); got != "" {
		t.Errorf("no repos: %q", got)
	}
	w := httptest.NewRecorder()
	empty.handleMerged(w, httptest.NewRequest("GET", "/api/merged", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"prs":[]`) {
		t.Errorf("no repos: %d %s, want an empty list", w.Code, w.Body)
	}
}
