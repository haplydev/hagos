package phone

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

func TestMergeErrors(t *testing.T) {
	for _, c := range []struct {
		err  error
		code int
	}{
		{MergeRefusal("Not merged."), 409},
		{ErrNoPR, 404},
		{errors.New("GitHub did not answer"), 502},
	} {
		rec := httptest.NewRecorder()
		mergeError(rec, c.err)
		if rec.Code != c.code || strings.TrimSpace(rec.Body.String()) != c.err.Error() {
			t.Errorf("%v: %d %s", c.err, rec.Code, rec.Body)
		}
	}
}

// A bad request never gets to Merge.
func TestMergeNeedsTheHead(t *testing.T) {
	rm := New(Deps{
		MergeLook: func(mux.Agent, *git.Repo) (*MergeState, error) { return nil, ErrNoPR },
		Merge: func(mux.Agent, *git.Repo, string) (MergeResult, error) {
			t.Error("merged")
			return MergeResult{}, nil
		},
	})
	for _, body := range []string{"", "{}", `{"head":""}`, `{"head":"main"}`, `{"head":"--admin"}`, `{"head":7}`} {
		rec := httptest.NewRecorder()
		rm.Mux().ServeHTTP(rec, httptest.NewRequest("POST", "/api/agents/p1/merge", strings.NewReader(body)))
		if rec.Code != 400 {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}

	rec := httptest.NewRecorder()
	rm.Mux().ServeHTTP(rec, httptest.NewRequest("GET", "/api/agents/gone/merge", nil))
	if rec.Code != 404 {
		t.Errorf("an agent that is gone: %d %s", rec.Code, rec.Body)
	}
}

// The agent list shows the merge at once, without asking GitHub again.
func TestNotePRMerged(t *testing.T) {
	rm := New(Deps{FindPR: func(string, string) *PRSummary { t.Error("asked GitHub"); return nil }})
	old := &PRSummary{Number: 7, Status: "approved", Wait: &MergeWait{Reason: "Stalled."}}
	rm.prs = map[string]prCache{"work": {pr: old, checked: time.Now().Add(-time.Hour)}}
	rm.merged = mergedCache{at: time.Now()}

	rm.notePRMerged("work")
	rm.notePRMerged("not cached yet")

	if pr := rm.branchPR("work", "feat"); pr.Status != "merged" || pr.Number != 7 || pr.Wait != nil {
		t.Errorf("PR = %+v", pr)
	}
	if old.Status != "approved" || !rm.merged.at.IsZero() || len(rm.prs) != 1 {
		t.Errorf("changed the shared summary, or kept old lists: %+v %+v", old, rm.merged)
	}
}
