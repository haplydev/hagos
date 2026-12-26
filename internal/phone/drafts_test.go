package phone

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/draft"
)

func draftCall(t *testing.T, rm *Server, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rm.Mux().ServeHTTP(rec, req)
	return rec
}

func listDrafts(t *testing.T) []draft.Draft {
	t.Helper()
	db, err := draft.DB()
	if err != nil {
		t.Fatal(err)
	}
	list, err := draft.List(db)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func TestDraftAPI(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	rm := New(Deps{})

	// Only the text: no repo.
	rec := draftCall(t, rm, "/api/drafts", `{"text": "  an idea in the shower "}`)
	if rec.Code != 200 {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	}
	var got struct{ Draft draft.Draft }
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.Draft.ID != 1 || got.Draft.Text != "an idea in the shower" || got.Draft.Repo != "" {
		t.Errorf("add = %s, %v", rec.Body, err)
	}
	for name, body := range map[string]string{"empty": `{"text": " "}`, "not json": `idea`, "too long": `{"text": "` + strings.Repeat("x", draft.MaxText+1) + `"}`} {
		if rec := draftCall(t, rm, "/api/drafts", body); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}

	if rec := draftCall(t, rm, "/api/drafts/1", `{"text": "a better idea", "repo": "me/app"}`); rec.Code != 200 {
		t.Fatalf("update: %d %s", rec.Code, rec.Body)
	}
	if list := listDrafts(t); len(list) != 1 || list[0].Text != "a better idea" || list[0].Repo != "me/app" {
		t.Errorf("after update: %+v", list)
	}
	for _, path := range []string{"/api/drafts/9", "/api/drafts/x"} {
		if rec := draftCall(t, rm, path, `{"text": "x"}`); rec.Code != http.StatusNotFound {
			t.Errorf("update %s: %d %s", path, rec.Code, rec.Body)
		}
	}

	// GET /api/state has them; its agents need herdr, so look at the list
	// it uses.
	if d := drafts(); len(d) != 1 || d[0].ID != 1 {
		t.Errorf("drafts() = %+v", d)
	}

	if rec := draftCall(t, rm, "/api/drafts/1/delete", `{}`); rec.Code != 200 {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	// Twice is fine.
	if rec := draftCall(t, rm, "/api/drafts/1/delete", `{}`); rec.Code != 200 {
		t.Errorf("delete again: %d %s", rec.Code, rec.Body)
	}
	if list := listDrafts(t); len(list) != 0 {
		t.Errorf("after delete: %+v", list)
	}
}

// waitJob waits until job id has ended.
func waitJob(t *testing.T, rm *Server, id string) Job {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		rm.mu.Lock()
		for _, j := range rm.jobs {
			if j.ID == id && (j.Status == "done" || j.Status == "failed" || j.Status == "queued") {
				done := *j
				rm.mu.Unlock()
				// then runs after the status is set.
				time.Sleep(50 * time.Millisecond)
				return done
			}
		}
		rm.mu.Unlock()
	}
	t.Fatal("the job did not end")
	return Job{}
}

func TestStartDraft(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	rm := New(Deps{})
	var ran [][]string
	result := "false"
	rm.hagosCmd = func(args []string) *exec.Cmd {
		ran = append(ran, args)
		return exec.Command(result)
	}
	db, _ := draft.DB()
	d, _ := draft.Add(db, "idea", "")

	start := func(body string) (*httptest.ResponseRecorder, string) {
		rec := draftCall(t, rm, "/api/start", body)
		var r struct{ ID string }
		_ = json.Unmarshal(rec.Body.Bytes(), &r)
		return rec, r.ID
	}

	// A failed start puts the draft back, with what was started.
	rec, id := start(`{"text": "idea\n  - with more", "repo": "me/app", "draft": 1}`)
	if rec.Code != 200 {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	if j := waitJob(t, rm, id); j.Status != "failed" {
		t.Fatalf("job = %+v", j)
	}
	if list := listDrafts(t); len(list) != 1 || list[0].ID != d.ID || list[0].Text != "idea\n  - with more" || list[0].Repo != "me/app" {
		t.Fatalf("after a failed start: %+v", list)
	}
	if want := []string{"--repo", "me/app", "--work", "--", "idea\n  - with more"}; len(ran) != 1 || !slices.Equal(ran[0], want) {
		t.Errorf("ran %q, want %q", ran, want)
	}

	// Started: gone, right when the start is taken.
	result = "true"
	rec, id = start(`{"text": "idea", "draft": 1}`)
	if rec.Code != 200 {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	if list := listDrafts(t); len(list) != 0 {
		t.Errorf("while starting: %+v", list)
	}
	if j := waitJob(t, rm, id); j.Status != "done" {
		t.Fatalf("job = %+v", j)
	}
	if list := listDrafts(t); len(list) != 0 {
		t.Errorf("after the start: %+v", list)
	}

	// Again (another phone started it meanwhile): not started twice.
	if rec, _ := start(`{"text": "idea", "draft": 1}`); rec.Code != http.StatusConflict {
		t.Errorf("start again: %d %s", rec.Code, rec.Body)
	}
	if len(ran) != 2 {
		t.Errorf("ran %d times, want 2", len(ran))
	}
	// A bad start takes nothing out.
	d2, _ := draft.Add(db, "kept", "")
	if rec, _ := start(`{"text": " ", "draft": ` + strconv.Itoa(d2.ID) + `}`); rec.Code != http.StatusBadRequest {
		t.Errorf("empty start: %d %s", rec.Code, rec.Body)
	}
	if list := listDrafts(t); len(list) != 1 {
		t.Errorf("after a bad start: %+v", list)
	}
}
