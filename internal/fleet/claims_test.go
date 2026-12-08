package fleet

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func noLock() (func(), error) { return func() {}, nil }

func counts(agents, working int) func() (int, int, error) {
	return func() (int, int, error) { return agents, working, nil }
}

func TestTakeRoom(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	lim := Limits{MaxAgents: 2}
	first, err := TakeRoom(lim, noLock, counts(1, 0))
	if err != nil || first.ID == "" || first.Full != "" {
		t.Fatalf("room for one: %+v %v", first, err)
	}
	// The room it gave counts: the second start finds it full.
	second, err := TakeRoom(lim, noLock, counts(1, 0))
	if err != nil || second.ID != "" || second.Full != "full (2/2 agents)" {
		t.Fatalf("second: %+v %v", second, err)
	}
	// A new agent works, so a claim counts for max_working too.
	if ans, _ := TakeRoom(Limits{MaxWorking: 2}, noLock, counts(5, 1)); ans.Full != "full (2/2 working)" {
		t.Errorf("max_working with a claim: %+v", ans)
	}
	// Given back: room again.
	if ans, _ := AnswerClaim(ClaimRequest{Release: first.ID}, noLock, counts(1, 0)); ans.ID != "" || ans.Full != "" {
		t.Errorf("release answers %+v", ans)
	}
	if ans, _ := TakeRoom(lim, noLock, counts(1, 0)); ans.ID == "" {
		t.Errorf("after the release: %+v", ans)
	}
	// No limits: always room.
	if ans, _ := TakeRoom(Limits{}, noLock, counts(100, 100)); ans.ID == "" {
		t.Errorf("no limits: %+v", ans)
	}
}

func TestClaimsRunOut(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	lim := Limits{MaxAgents: 1}
	ans, _ := TakeRoom(lim, noLock, counts(0, 0))
	if ans.ID == "" {
		t.Fatal("no claim")
	}
	// Nobody took it over, and it is old: it counts no more.
	if err := saveClaim(claim{ID: ans.ID, At: time.Now().Add(-claimTTL - time.Second)}); err != nil {
		t.Fatal(err)
	}
	if again, _ := TakeRoom(lim, noLock, counts(0, 0)); again.ID == "" {
		t.Fatalf("an old claim still counts: %+v", again)
	}

	// Taken over by a start: it counts while that start runs, also when
	// it is old, and not after.
	ans, _ = TakeRoom(Limits{MaxAgents: 3}, noLock, counts(0, 0))
	release := AdoptClaim(ans.ID)
	c := readClaim(t, ans.ID)
	if c.PID != os.Getpid() {
		t.Fatalf("adopted claim %+v", c)
	}
	c.At = time.Now().Add(-time.Hour)
	_ = saveClaim(c)
	if n := len(liveClaims(time.Now())); n != 2 {
		t.Errorf("live claims with a running start = %d, want 2", n)
	}
	// No start runs for hours: by then the process ID is someone else's.
	c.At = time.Now().Add(-claimMaxStart)
	_ = saveClaim(c)
	if n := len(liveClaims(time.Now())); n != 1 {
		t.Errorf("live claims with a start of hours ago = %d, want 1", n)
	}
	release() // removed already: nothing happens
	ans, _ = TakeRoom(Limits{MaxAgents: 3}, noLock, counts(0, 0))
	release = AdoptClaim(ans.ID)
	c = readClaim(t, ans.ID)
	gone := exec.Command("true")
	_ = gone.Run()
	c.PID = gone.Process.Pid
	_ = saveClaim(c)
	if n := len(liveClaims(time.Now())); n != 1 {
		t.Errorf("live claims after the start ended = %d, want 1", n)
	}
	release() // already gone: nothing happens

	// A claim that is not there, or not a claim ID, changes nothing.
	AdoptClaim("0123456789abcdef")()
	AdoptClaim("../../x")()
	DropClaim("../../x")
	_ = os.WriteFile(filepath.Join(claimsDir(), "junk.json"), []byte("x"), 0o600)
	if n := len(liveClaims(time.Now())); n != 1 {
		t.Errorf("live claims = %d, want 1", n)
	}
}

func readClaim(t *testing.T, id string) claim {
	t.Helper()
	var c claim
	data, err := os.ReadFile(filepath.Join(claimsDir(), id+".json"))
	if err != nil || json.Unmarshal(data, &c) != nil {
		t.Fatalf("claim %s: %v", id, err)
	}
	return c
}

// Many asks at once, under one lock: exactly as many get room as there is.
func TestTakeRoomAtOnce(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var mu sync.Mutex
	lock := func() (func(), error) { mu.Lock(); return mu.Unlock, nil }
	var wg sync.WaitGroup
	var got sync.Map
	for i := range 20 {
		wg.Go(func() {
			ans, err := TakeRoom(Limits{MaxAgents: 5}, lock, counts(1, 0))
			if err != nil {
				t.Error(err)
			}
			if ans.ID != "" {
				got.Store(i, ans.ID)
			}
		})
	}
	wg.Wait()
	n := 0
	got.Range(func(any, any) bool { n++; return true })
	if n != 4 {
		t.Errorf("%d starts got room, want 4 (5 agents, 1 there)", n)
	}
}

func TestClaimOverAPI(t *testing.T) {
	var asked []ClaimRequest
	s := testAPIServer(APIDeps{Claim: func(req ClaimRequest) (ClaimAnswer, error) {
		asked = append(asked, req)
		if req.MaxAgents == 1 {
			return ClaimAnswer{Full: "full (1/1 agents)"}, nil
		}
		return ClaimAnswer{ID: "0123456789abcdef"}, nil
	}})
	srv := newTailnetServer(t, s)
	m := apiMachine(t, srv, "")
	if ans, err := ClaimRoom(t.Context(), m, Limits{MaxAgents: 1}); err != nil || ans.Full == "" {
		t.Errorf("full: %+v %v", ans, err)
	}
	if ans, err := ClaimRoom(t.Context(), m, Limits{MaxAgents: 2, MaxWorking: 1}); err != nil || ans.ID != "0123456789abcdef" {
		t.Errorf("room: %+v %v", ans, err)
	}
	ReleaseClaim(m, "0123456789abcdef")
	if len(asked) != 3 || asked[1].MaxWorking != 1 || asked[2].Release != "0123456789abcdef" {
		t.Errorf("asked %+v", asked)
	}
	if sshCalls() != 0 {
		t.Errorf("%d ssh calls", sshCalls())
	}

	// An older node: its API has no /v1/claim.
	old := apiMachine(t, httptest.NewServer(http.NotFoundHandler()), "")
	if _, err := ClaimRoom(t.Context(), old, Limits{MaxAgents: 2}); err == nil || !strings.Contains(err.Error(), "older agentctl") || !strings.Contains(err.Error(), "machine sync vm-1") {
		t.Errorf("an older node over the API: %v", err)
	}
}

func TestClaimOverSSH(t *testing.T) {
	m := apiMachine(t, nil, `{"id":"0123456789abcdef","agents":1,"working":0}`)
	ans, err := ClaimRoom(t.Context(), m, Limits{MaxAgents: 2})
	if err != nil || ans.ID != "0123456789abcdef" || sshCalls() != 1 {
		t.Errorf("over ssh: %+v %v (%d ssh calls)", ans, err, sshCalls())
	}
	old := apiMachine(t, nil, "")
	t.Setenv("AGENTCTL_SSH", writeScript(t, "#!/bin/sh\ncat >/dev/null; echo 'agentctl: unknown node command \"claim\"' >&2; exit 1\n"))
	if _, err := ClaimRoom(t.Context(), old, Limits{MaxAgents: 2}); err == nil || !strings.Contains(err.Error(), "older agentctl") {
		t.Errorf("an older agentctl: %v", err)
	}
}

// newTailnetServer serves s as if every request came from the hub hub-1
// over the tailnet.
func newTailnetServer(t *testing.T, s *APIServer) *httptest.Server {
	t.Helper()
	h := s.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr, r.Host = "100.64.0.1:5000", "100.64.0.9:8401"
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}
