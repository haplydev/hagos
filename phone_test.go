package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hanse/agentctl/internal/config"
	"github.com/hanse/agentctl/internal/git"
	"github.com/hanse/agentctl/internal/mux"
)

func TestToPhoneGCItemsUsesOwnerName(t *testing.T) {
	items := []gcItem{
		{
			t: &target{
				repo: &git.Repo{
					Primary: "/Users/me/dev/github.com/hanse/agentctl",
					Name:    "agentctl",
				},
				path: "/Users/me/dev/github.com/hanse/agentctl/.worktrees/fix-bug",
			},
			reason: "PR #101 merged",
		},
	}
	got := toPhoneGCItems(items)
	if len(got) != 1 {
		t.Fatalf("len = %d, want 1", len(got))
	}
	if got[0].Name != "fix-bug" || got[0].Repo != "hanse/agentctl" || got[0].Why != "PR #101 merged" {
		t.Errorf("got %+v, want Name=fix-bug Repo=hanse/agentctl", got[0])
	}
}

func TestNewPhoneServerServesEmbeddedApp(t *testing.T) {
	a := &app{cfg: config.Default(), h: mux.Herdr{}}
	rm := newPhoneServer(a, nil, nil)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rm.Mux().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "agentctl") {
		t.Errorf("GET / body missing expected app content")
	}
}
