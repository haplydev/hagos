package phone

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hanse/agentctl/internal/fleet"
)

// fakeNode is the node API of vm-1: it answers the phone app's API the way
// the node's own phone app would, and records what it was asked.
func fakeNode(t *testing.T) (*httptest.Server, *[]string) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		asked = append(asked, fmt.Sprintf("%s %s %s %s %s", r.Method, r.URL.RequestURI(), r.Header.Get(fleet.PaneSuffixHeader), r.Header.Get("Content-Type"), body))
		switch {
		case r.URL.Path == "/v1/phone/api/state":
			fmt.Fprint(w, `{"agents":[{"pane":"w1:p1","name":"eng-1","status":"blocked"},{"pane":"w9:p9","name":"far","machine":"vm-2"}]}`)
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
	if len(agents) != 1 || agents[0].Pane != "w1:p1@vm-1" || agents[0].Machine != "vm-1" || agents[0].Status != "blocked" {
		t.Fatalf("agents = %+v (asked %q)", agents, *asked)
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
	// The node's answer comes through as it is: the phone asks before a destroy that loses work.
	if rec := call("POST", "/api/agents/w1:p1@vm-1/destroy", `{}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "not pushed") {
		t.Errorf("destroy: %d %s", rec.Code, rec.Body)
	}
	want := []string{
		`POST /v1/phone/api/agents/w1:p1/prompt @vm-1 application/json {"text":"go on"}`,
		`GET /v1/phone/api/agents/w1:p1/upload/photo%201.jpg @vm-1  `,
		`POST /v1/phone/api/agents/w1:p1/destroy @vm-1 application/json {}`,
	}
	if strings.Join(*asked, "\n") != strings.Join(want, "\n") {
		t.Errorf("the node was asked\n%s\nwant\n%s", strings.Join(*asked, "\n"), strings.Join(want, "\n"))
	}
	if rec := call("GET", "/api/agents/w1:p1@vm-3/screen", ""); rec.Code != 404 || !strings.Contains(rec.Body.String(), "vm-3 is offline") {
		t.Errorf("a machine the watch does not reach: %d %s", rec.Code, rec.Body)
	}
	// A pane of this machine stays here (no herdr in this test: gone).
	if rec := call("GET", "/api/agents/w1:p1/screen", ""); rec.Code != 404 || !strings.Contains(rec.Body.String(), "agent is gone") || len(*asked) != 3 {
		t.Errorf("a local pane: %d %s", rec.Code, rec.Body)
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

func TestPaneSuffixOf(t *testing.T) {
	for in, want := range map[string]string{"@vm-1": "@vm-1", "": "", "vm-1": "", "@a/b": "", `@"><img>`: ""} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set(fleet.PaneSuffixHeader, in)
		if got := paneSuffixOf(r); got != want {
			t.Errorf("paneSuffixOf(%q) = %q, want %q", in, got, want)
		}
	}
}
