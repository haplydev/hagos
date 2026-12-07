package phone

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hanse/agentctl/internal/config"
)

func TestParseIssues(t *testing.T) {
	out := `[
		{"number":88,"title":"Plugin: <b>sentry</b>","url":"https://github.com/o/r/issues/88","author":{"login":"ann"},
		 "assignees":[{"login":"bob"}],"labels":[{"name":"bug","color":"D73A4A"},{"name":"x","color":"red;background:url(x)"}],
		 "updatedAt":"2026-11-30T20:19:25Z"},
		{"number":0,"title":"broken"},
		{"number":7,"title":"","url":"javascript:alert(1)","author":{},"assignees":[],"labels":[]}]`
	issues, err := ParseIssues([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	if len(issues) != 2 || issues[0].Number != 88 || issues[1].Number != 7 {
		t.Fatalf("want #88 and #7, got %+v", issues)
	}
	is := issues[0]
	if is.Title != "Plugin: <b>sentry</b>" || is.Author != "ann" || len(is.Assignees) != 1 || is.Assignees[0] != "bob" {
		t.Errorf("issue = %+v", is)
	}
	if !is.UpdatedAt.Equal(time.Date(2026, 11, 30, 20, 19, 25, 0, time.UTC)) {
		t.Errorf("updatedAt = %v", is.UpdatedAt)
	}
	// A color that is not 6 hex digits is dropped: the phone puts it in a style.
	if len(is.Labels) != 2 || is.Labels[0] != (IssueLabel{"bug", "d73a4a"}) || is.Labels[1] != (IssueLabel{"x", ""}) {
		t.Errorf("labels = %+v", is.Labels)
	}

	if issues[1].URL != "" {
		t.Errorf("a link that is not https: %q, want none", issues[1].URL)
	}

	empty, err := ParseIssues([]byte(`[]`))
	if err != nil || empty == nil || len(empty) != 0 {
		t.Errorf("no issues = %#v, %v; want an empty list", empty, err)
	}
	if _, err := ParseIssues([]byte(`not json`)); err == nil {
		t.Error("bad JSON: no error")
	}
}

func TestMarkIssueAgents(t *testing.T) {
	issues := []Issue{
		{Number: 3, URL: "https://github.com/Up/r/issues/3"},
		{Number: 30, URL: "https://github.com/Up/r/issues/30"},
		{Number: 31, URL: "https://github.com/Up/r/issues/31"},
		{Number: 32, URL: "https://github.com/Up/r/issues/32"},
		{Number: 33, URL: "https://github.com/Up/r/issues/33"},
	}
	agents := []Agent{
		{Pane: "p1", Name: "gh-30-fix", Repo: "me/r", Issue: "#30"},
		{Pane: "p2", Name: "gh-31-other", Repo: "me/other", Issue: "#31"},     // another repo's #31
		{Pane: "p3", Name: "gh-32-there", Repo: "me/other", Issue: "up/R#32"}, // this issue, from another repo
		{Pane: "p4", Name: "main", Repo: "me/r", Issue: "#33", Main: true},    // a main checkout is not work on it
		{Pane: "p5", Name: "prompt", Repo: "me/r"},
	}
	MarkIssueAgents("me/r", issues, agents)
	want := map[int]string{3: "", 30: "p1", 31: "", 32: "p3", 33: ""}
	for _, is := range issues {
		if is.Pane != want[is.Number] {
			t.Errorf("#%d: pane %q, want %q", is.Number, is.Pane, want[is.Number])
		}
	}
	if issues[1].Agent != "gh-30-fix" {
		t.Errorf("#30: agent %q", issues[1].Agent)
	}
}

func TestIssueSlug(t *testing.T) {
	for rawURL, want := range map[string]string{
		"https://github.com/o/r/issues/12":  "o/r",
		"https://github.com/o/r/pull/12":    "",
		"https://example.com/o/r/issues/12": "",
		"":                                  "",
	} {
		if got := IssueSlug(rawURL); got != want {
			t.Errorf("IssueSlug(%q) = %q, want %q", rawURL, got, want)
		}
	}
}

func TestHandleIssuesRepo(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "me", "app", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	rm := New(Deps{Cfg: config.Config{ReposDirs: []string{root}}})
	for q, code := range map[string]int{
		"":                 http.StatusBadRequest,
		"?repo=":           http.StatusBadRequest,
		"?repo=me/nope":    http.StatusNotFound,
		"?repo=..%2F..%2F": http.StatusNotFound,
	} {
		w := httptest.NewRecorder()
		rm.handleIssues(w, httptest.NewRequest("GET", "/api/issues"+q, nil))
		if w.Code != code {
			t.Errorf("%q: status %d, want %d", q, w.Code, code)
		}
	}
	if p, ok := rm.repoPath("me/app"); !ok || p != filepath.Join(root, "me", "app") {
		t.Errorf("repoPath(me/app) = %q, %v", p, ok)
	}
}

func TestParseIssueCount(t *testing.T) {
	for out, want := range map[string]struct {
		open    int
		off, ok bool
	}{
		`{"hasIssuesEnabled":true,"issues":{"totalCount":12}}`: {12, false, true},
		`{"hasIssuesEnabled":true,"issues":{"totalCount":0}}`:  {0, false, true},
		`{"hasIssuesEnabled":false,"issues":{"totalCount":0}}`: {0, true, true},
		`{"issues":{"totalCount":3}}`:                          {ok: false}, // gh left out a field we asked for
		`{"hasIssuesEnabled":true}`:                            {ok: false},
		`not json`:                                             {ok: false},
	} {
		open, off, err := ParseIssueCount([]byte(out))
		if (err == nil) != want.ok || open != want.open || off != want.off {
			t.Errorf("%s: %d, %v, %v; want %d, %v, ok %v", out, open, off, err, want.open, want.off, want.ok)
		}
	}
}

// issueCountServer is a Server with the repos me/a, me/b and me/c, where
// each gh call answers from counts, and waits for release when it is set.
func issueCountServer(t *testing.T, calls *atomic.Int32, release chan struct{}) *Server {
	t.Helper()
	root := t.TempDir()
	for _, name := range []string{"a", "b", "c"} {
		if err := os.MkdirAll(filepath.Join(root, "me", name, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rm := New(Deps{Cfg: config.Config{ReposDirs: []string{root}}})
	rm.issueCount = func(dir string) (int, bool, error) {
		calls.Add(1)
		if release != nil {
			<-release
		}
		switch filepath.Base(dir) {
		case "a":
			return 3, false, nil
		case "b":
			return 0, true, nil
		}
		return 0, false, errors.New("none of the git remotes point to a known GitHub host")
	}
	return rm
}

func getIssueCounts(t *testing.T, rm *Server) IssueCounts {
	t.Helper()
	w := httptest.NewRecorder()
	rm.Mux().ServeHTTP(w, httptest.NewRequest("GET", "/api/issues/counts", nil))
	var page IssueCounts
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	return page
}

func TestHandleIssueCounts(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	rm := issueCountServer(t, &calls, release)

	// The first ask starts the count and answers at once; a second ask
	// while it runs does not start another.
	for range 2 {
		if page := getIssueCounts(t, rm); !page.Loading || len(page.Repos) != 0 {
			t.Fatalf("while counting: %+v, want loading and no repos", page)
		}
	}
	close(release)
	var page IssueCounts
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if page = getIssueCounts(t, rm); !page.Loading {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("still counting")
		}
	}
	want := []IssueCount{
		{Repo: "me/a", Open: 3},
		{Repo: "me/b", Off: true},
		{Repo: "me/c", Error: "none of the git remotes point to a known GitHub host"},
	}
	if !slices.Equal(page.Repos, want) {
		t.Errorf("counts = %+v, want %+v", page.Repos, want)
	}
	if n := calls.Load(); n != 3 {
		t.Errorf("gh asked %d times, want once for each repo", n)
	}

	// Within issueCountTTL the counts come from the cache.
	if page := getIssueCounts(t, rm); page.Loading || len(page.Repos) != 3 || calls.Load() != 3 {
		t.Errorf("second ask: %+v after %d gh calls, want the cache", page, calls.Load())
	}
	// Once they are old, a new count starts, and the old counts show meanwhile.
	rm.countsMu.Lock()
	rm.countsAt = time.Now().Add(-issueCountTTL)
	rm.countsMu.Unlock()
	if page := getIssueCounts(t, rm); !page.Loading || len(page.Repos) != 3 {
		t.Errorf("old counts: %+v, want them while a new count runs", page)
	}
}
