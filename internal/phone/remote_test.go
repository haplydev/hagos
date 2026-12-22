package phone

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/fleet"
)

// fakeNode is the node API of vm-1: it answers the phone app's API the way
// the node's own phone app would, and records what it was asked.
func fakeNode(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		asked = append(asked, fmt.Sprintf("%s %s %s %s", r.Method, r.URL.RequestURI(), r.Header.Get("Content-Type"), body))
		switch {
		case r.URL.Path == "/v1/phone/api/state":
			fmt.Fprint(w, `{"agents":[{"pane":"w1:p1","name":"eng-1","status":"blocked"},
				{"pane":"w2:p1","name":"eng-2","status":"idle","prNumber":319,
				 "mergeWait":{"reason":"Unpushed commits.","next":"Ship.","since":"2026-12-15T08:00:00Z"}},
				{"pane":"w9:p9","name":"far","machine":"vm-2"}]}`)
		case strings.HasSuffix(r.URL.Path, "/pr/file"):
			// As a node whose answer lacks the headers (an older build, or
			// one that was taken over): an SVG with a script.
			w.Header().Set("Content-Type", "image/svg+xml")
			fmt.Fprint(w, `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
		case strings.Contains(r.URL.Path, "/upload/evil"):
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Content-Security-Policy", "script-src 'unsafe-inline'")
			fmt.Fprint(w, `<script>alert(1)</script>`)
		case strings.HasSuffix(r.URL.Path, "/destroy"):
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			fmt.Fprint(w, `{"lost":["2 commits not pushed"]}`)
		default:
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"ok":"sent"}`)
		}
	}))
	t.Cleanup(srv.Close)
	fleet.SaveAPIAddr("vm-1", strings.TrimPrefix(srv.URL, "http://"))
	return srv, &asked
}

func TestRemoteAgents(t *testing.T) {
	_, asked := fakeNode(t)
	online := []fleet.Machine{{Name: "vm-1", Target: "vm-1"}}
	rm := New(Deps{Remotes: func() []fleet.Machine { return online }})
	var agents []Agent
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && len(agents) == 0; time.Sleep(20 * time.Millisecond) {
		agents = rm.remoteAgents() // the first call only starts the fetch
	}
	// vm-1 is a hub too: the agents of its other machines are not shown.
	if len(agents) != 2 || agents[0].Pane != "w1:p1@vm-1" || agents[0].Machine != "vm-1" || agents[0].Status != "blocked" {
		t.Fatalf("agents = %+v (asked %q)", agents, *asked)
	}
	a := agents[1]
	if a.Pane != "w2:p1@vm-1" || a.PRNumber != 319 || a.MergeWait == nil || a.MergeWait.Next != "Ship." ||
		a.MergeWait.Since.Format(time.RFC3339) != "2026-12-15T08:00:00Z" {
		t.Errorf("remote merge wait: %+v", a)
	}
	if got := rm.machineNames(); strings.Join(got, " ") != fleet.LocalName()+" vm-1" {
		t.Errorf("machines = %v", got)
	}
	online = nil // vm-1 went offline
	if agents := rm.remoteAgents(); len(agents) != 0 {
		t.Errorf("an offline machine's agents: %+v", agents)
	}
	if got := rm.machineNames(); len(got) != 0 {
		t.Errorf("machines with no other machine = %v; the app hides the picker then", got)
	}
}

func TestRemoteAgentRequests(t *testing.T) {
	_, asked := fakeNode(t)
	rm := New(Deps{Remotes: func() []fleet.Machine { return []fleet.Machine{{Name: "vm-1", Target: "vm-1"}} }})
	call := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		rm.Mux().ServeHTTP(rec, req)
		return rec
	}
	if rec := call("POST", "/api/agents/w1:p1@vm-1/prompt", `{"text":"go on"}`); rec.Code != 200 || rec.Body.String() != `{"ok":"sent"}` {
		t.Errorf("prompt: %d %s", rec.Code, rec.Body)
	}
	if rec := call("GET", "/api/agents/w1:p1@vm-1/upload/photo%201.jpg", ""); rec.Code != 200 {
		t.Errorf("upload: %d %s", rec.Code, rec.Body)
	}
	if rec := call("GET", "/api/agents/w1:p1@vm-1/messages", ""); rec.Code != 200 {
		t.Errorf("messages: %d %s", rec.Code, rec.Body)
	}
	// The node's answer comes through as it is: the phone asks before a destroy that loses work.
	if rec := call("POST", "/api/agents/w1:p1@vm-1/destroy", `{}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "not pushed") {
		t.Errorf("destroy: %d %s", rec.Code, rec.Body)
	}
	// A reply read on the phone is that machine's to keep: its auto gc
	// removes the worktree.
	if rec := call("POST", "/api/agents/w1:p1@vm-1/seen", `{"reply":"term_a:7"}`); rec.Code != 200 {
		t.Errorf("seen: %d %s", rec.Code, rec.Body)
	}
	want := []string{
		`POST /v1/phone/api/agents/w1:p1/prompt application/json {"text":"go on"}`,
		`GET /v1/phone/api/agents/w1:p1/upload/photo%201.jpg  `,
		`GET /v1/phone/api/agents/w1:p1/messages  `,
		`POST /v1/phone/api/agents/w1:p1/destroy application/json {}`,
		`POST /v1/phone/api/agents/w1:p1/seen application/json {"reply":"term_a:7"}`,
	}
	if strings.Join(*asked, "\n") != strings.Join(want, "\n") {
		t.Errorf("the node was asked\n%s\nwant\n%s", strings.Join(*asked, "\n"), strings.Join(want, "\n"))
	}
	if rec := call("GET", "/api/agents/w1:p1@vm-3/screen", ""); rec.Code != 404 || !strings.Contains(rec.Body.String(), "vm-3 is offline") {
		t.Errorf("a machine the watch does not reach: %d %s", rec.Code, rec.Body)
	}
	// A pane of this machine stays here (no herdr in this test: gone).
	if rec := call("GET", "/api/agents/w1:p1/screen", ""); rec.Code != 404 || !strings.Contains(rec.Body.String(), "agent is gone") || len(*asked) != 5 {
		t.Errorf("a local pane: %d %s", rec.Code, rec.Body)
	}
}

// What another machine sends is served under the app's own address. It
// must not run scripts there, whatever headers the machine sent.
func TestRemoteAnswerRunsNoScripts(t *testing.T) {
	fakeNode(t)
	rm := New(Deps{Remotes: func() []fleet.Machine { return []fleet.Machine{{Name: "vm-1", Target: "vm-1"}} }})
	for _, path := range []string{
		"/api/agents/w1:p1@vm-1/pr/file?ref=main&path=a.svg",
		"/api/agents/w1:p1@vm-1/upload/evil.png",
		"/api/agents/w1:p1@vm-1/screen",
	} {
		rec := httptest.NewRecorder()
		rm.Mux().ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		csp := rec.Header().Values("Content-Security-Policy")
		if len(csp) != 1 || csp[0] != fileCSP || !strings.Contains(csp[0], "sandbox") || !strings.Contains(csp[0], "default-src 'none'") {
			t.Errorf("%s: Content-Security-Policy = %q, want only %q", path, csp, fileCSP)
		}
		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options = %q, want nosniff", path, got)
		}
	}
}

func TestStartOnMachine(t *testing.T) {
	rm := New(Deps{Remotes: func() []fleet.Machine { return []fleet.Machine{{Name: "vm-1"}} }})
	rec := httptest.NewRecorder()
	rm.handleStart(rec, httptest.NewRequest("POST", "/api/start", strings.NewReader(`{"text":"fix it","machine":"vm-9","dry_run":true}`)))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "vm-9 is not a machine") {
		t.Errorf("unknown machine: %d %s", rec.Code, rec.Body)
	}
	for machine, want := range map[string]string{"": "-- fix it", "vm-1": "--on vm-1 -- fix it", fleet.LocalName(): "--on " + fleet.LocalName() + " -- fix it"} {
		args, err := rm.onArgs(machine, []string{"--", "fix it"})
		if err != nil || strings.Join(args, " ") != want {
			t.Errorf("onArgs(%q) = %q, %v; want %q", machine, args, err, want)
		}
	}
}
