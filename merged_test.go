package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseMerged(t *testing.T) {
	out := `{"data":{"search":{"pageInfo":{"hasNextPage":true,"endCursor":"Y3Vyc29yOjM="},"nodes":[
		{"number":33,"title":"Older","url":"https://github.com/o/b/pull/33","mergedAt":"2026-11-14T21:06:05Z","additions":62,"deletions":3,"repository":{"nameWithOwner":"o/b"}},
		{},
		{"number":46,"title":"Newer","url":"https://github.com/o/a/pull/46","mergedAt":"2026-11-15T06:30:02Z","additions":393,"deletions":38,"repository":{"nameWithOwner":"o/a"}},
		{"number":7,"title":"Not merged","url":"https://github.com/o/a/pull/7","mergedAt":null,"repository":{"nameWithOwner":"o/a"}}]}}}`
	page, err := parseMerged([]byte(out))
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

	last, err := parseMerged([]byte(`{"data":{"search":{"pageInfo":{"hasNextPage":false,"endCursor":"eA=="},"nodes":[]}}}`))
	if err != nil || last.Next != "" || last.PRs == nil {
		t.Errorf("last page = %+v, %v; want no next and an empty list", last, err)
	}
}

func TestHandleMergedCursor(t *testing.T) {
	rm := &remote{}
	for _, after := range []string{"a%20b", "x%22%3B"} {
		w := httptest.NewRecorder()
		rm.handleMerged(w, httptest.NewRequest("GET", "/api/merged?after="+after, nil))
		if w.Code != http.StatusBadRequest {
			t.Errorf("after=%s: status %d, want 400", after, w.Code)
		}
	}
}
