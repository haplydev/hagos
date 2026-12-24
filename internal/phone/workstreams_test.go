package phone

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

func TestWorkstreamState(t *testing.T) {
	if s := New(Deps{}).workstreams(); s.items == nil || s.err != "" {
		t.Errorf("no workstreams: %+v, want [] and no error", s)
	}
	s := New(Deps{Workstreams: func() ([]Workstream, error) { return nil, nil }}).workstreams()
	if s.items == nil || s.err != "" {
		t.Errorf("none: %+v, want []", s)
	}
	s = New(Deps{Workstreams: func() ([]Workstream, error) { return nil, errors.New("database is locked") }}).workstreams()
	if s.items == nil || s.err != "Could not read the workstreams: database is locked" {
		t.Errorf("broken: %+v", s)
	}
}

func TestWorkstreamRoutes(t *testing.T) {
	at := time.Date(2026, 12, 23, 10, 0, 0, 123456789, time.UTC)
	status := "planning"
	rm := New(Deps{
		Workstreams: func() ([]Workstream, error) { return []Workstream{{Name: "vipps", Status: status}}, nil },
		WorkstreamPlan: func(name string) (WorkstreamPlan, error) {
			if name != "vipps" {
				return WorkstreamPlan{}, fmt.Errorf("%w: %s", ErrNoWorkstream, name)
			}
			return WorkstreamPlan{Status: status, Plan: "do it", At: at}, nil
		},
		WorkstreamGo: func(name string, plan time.Time) (string, error) {
			switch {
			case name != "vipps":
				return "", fmt.Errorf("%w: %s", ErrNoWorkstream, name)
			case !plan.Equal(at):
				return "", errors.New("the plan changed")
			}
			status = "active"
			return "go", nil
		},
	})
	call := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		rm.Mux().ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w
	}
	if s := rm.workstreams(); s.items[0].Status != "planning" {
		t.Fatalf("before: %+v", s)
	}

	if w := call("GET", "/api/workstreams/nope", ""); w.Code != http.StatusNotFound {
		t.Errorf("GET nope: %d", w.Code)
	}
	w := call("GET", "/api/workstreams/vipps", "")
	var seen struct{ Plan, At string }
	if json.Unmarshal(w.Body.Bytes(), &seen) != nil || seen.Plan != "do it" {
		t.Fatalf("GET: %d %s", w.Code, w.Body)
	}

	for _, tt := range []struct {
		name, body string
		code       int
	}{
		{"vipps", `{}`, http.StatusBadRequest},
		{"vipps", `{"plan":"yes"}`, http.StatusBadRequest},
		{"vipps", `{"plan":"2026-12-23T09:00:00Z"}`, http.StatusConflict},
		{"nope", `{"plan":"` + seen.At + `"}`, http.StatusNotFound},
	} {
		if w := call("POST", "/api/workstreams/"+tt.name+"/go", tt.body); w.Code != tt.code {
			t.Errorf("POST %s %s: %d, want %d", tt.name, tt.body, w.Code, tt.code)
		}
	}
	if status != "planning" {
		t.Fatal("a refused go went through")
	}

	// The time goes through JSON and back whole, and the state has the
	// change at once.
	if w := call("POST", "/api/workstreams/vipps/go", `{"plan":"`+seen.At+`"}`); w.Code != http.StatusOK {
		t.Errorf("go: %d %s", w.Code, w.Body)
	}
	if s := rm.workstreams(); s.items[0].Status != "active" {
		t.Errorf("after go the state has %q", s.items[0].Status)
	}
}

// A look in the background from before a change must not hide the change.
func TestKeptRenew(t *testing.T) {
	var c kept[string]
	c.get(time.Minute, func() string { return "first" })
	started, finish := make(chan bool), make(chan bool)
	c.get(0, func() string {
		started <- true
		<-finish
		return "old"
	})
	<-started

	c.renew(func() string { return "new" })
	finish <- true
	for range 200 {
		c.mu.Lock()
		busy := c.busy
		c.mu.Unlock()
		if !busy {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if v := c.get(time.Minute, func() string { return "again" }); v != "new" {
		t.Errorf("got %q, want new", v)
	}
}

func TestWorkstreamNew(t *testing.T) {
	var asked string
	var gotRepos, gotLeft []string
	started := make(chan string, 1)
	refuse := errors.New("this machine is full")
	rm := New(Deps{
		Cfg: config.Config{Harness: "claude-code"},
		WorkstreamRepos: func(goal string) ([]WorkRepo, error) {
			asked = goal
			return []WorkRepo{{Path: "~/dev/shop", Name: "shop", Ticked: true, Why: "named in the goal"}}, nil
		},
		WorkstreamStart: func(goal string, repos, left []string) ([]string, func(string), error) {
			gotRepos, gotLeft = repos, left
			return []string{"workstream", "--repos", "/dev/shop"}, func(name string) { started <- name }, refuse
		},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var args []string
	log := "  worktree   ~/state/workstreams/.worktrees/new-login\n"
	fail := false
	rm.hagosCmd = func(a []string) *exec.Cmd {
		args = a
		if fail {
			return exec.CommandContext(ctx, "false")
		}
		return exec.CommandContext(ctx, "printf", "%s", log)
	}
	mux := rm.Mux()
	post := func(path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader(body)))
		return w
	}

	w := post("/api/workstreams/repos", `{"goal":" a new login "}`)
	if w.Code != http.StatusOK || asked != "a new login" || !strings.Contains(w.Body.String(), `"ticked":true`) {
		t.Errorf("repos for %q: %d %s", asked, w.Code, w.Body)
	}
	for _, path := range []string{"/api/workstreams/repos", "/api/workstreams"} {
		for _, body := range []string{``, `{"goal":" "}`, `{"goal":"` + strings.Repeat("x", maxGoalBody) + `"}`} {
			if w := post(path, body); w.Code != http.StatusBadRequest {
				t.Errorf("POST %s %.30s: %d", path, body, w.Code)
			}
		}
	}

	// What is wrong is said at once, and no job starts.
	const body = `{"goal":"--go a\nnew login","repos":["~/dev/shop"],"left":["~/dev/ui"],"harness":"claude-code","effort":"high"}`
	if w := post("/api/workstreams", body); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "full") || len(rm.jobs) != 0 {
		t.Errorf("refused: %d %s, %d jobs", w.Code, w.Body, len(rm.jobs))
	}
	if w := post("/api/workstreams", strings.Replace(body, "high", "huge", 1)); w.Code != http.StatusBadRequest {
		t.Errorf("an effort that is not there: %d %s", w.Code, w.Body)
	}

	refuse = nil
	start := func() Job {
		t.Helper()
		w := post("/api/workstreams", body)
		var res struct{ ID string }
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &res) != nil {
			t.Fatalf("start: %d %s", w.Code, w.Body)
		}
		return waitJob(t, rm, res.ID)
	}
	if j := start(); j.Status != "done" || j.Name != "new-login" {
		t.Errorf("job: %+v", j)
	}
	if want := []string{"workstream", "--repos", "/dev/shop", "--harness", "claude-code", "--effort", "high", "--", "--go a\nnew login"}; !slices.Equal(args, want) {
		t.Errorf("args %q, want %q", args, want)
	}
	if !slices.Equal(gotRepos, []string{"~/dev/shop"}) || !slices.Equal(gotLeft, []string{"~/dev/ui"}) {
		t.Errorf("repos %q, left %q", gotRepos, gotLeft)
	}
	select {
	case name := <-started:
		if name != "new-login" {
			t.Errorf("started: %q", name)
		}
	case <-ctx.Done():
		t.Fatal("nobody was told that it started")
	}

	fail = true
	if j := start(); j.Status != "failed" {
		t.Errorf("a start that fails: %+v", j)
	}
	if len(started) != 0 {
		t.Error("a start that failed counts as started")
	}
}

// Without the two calls the app must not show the button.
func TestWorkstreamNewOff(t *testing.T) {
	rm := New(Deps{WorkstreamRepos: func(string) ([]WorkRepo, error) { return nil, nil }})
	if rm.startsWorkstreams() {
		t.Error("it says it starts workstreams")
	}
	w := httptest.NewRecorder()
	rm.Mux().ServeHTTP(w, httptest.NewRequest("POST", "/api/workstreams", strings.NewReader(`{"goal":"a b"}`)))
	if w.Code == http.StatusOK {
		t.Errorf("POST: %d", w.Code)
	}
}

func TestWorkstreamChange(t *testing.T) {
	repos := []string{"shop"}
	var added, removed []string
	var refuse error
	rm := New(Deps{
		Workstreams: func() ([]Workstream, error) { return []Workstream{{Name: "vipps", Repos: repos}}, nil },
		WorkstreamList: func(name string) ([]WorkRepo, error) {
			if name != "vipps" {
				return nil, fmt.Errorf("%w: %s", ErrNoWorkstream, name)
			}
			return []WorkRepo{{Path: "~/dev/shop", Name: "shop", Ticked: true, Open: "button (shop)"}}, nil
		},
		WorkstreamChange: func(name string, add, remove []string) (string, error) {
			if name != "vipps" {
				return "", fmt.Errorf("%w: %s", ErrNoWorkstream, name)
			}
			if refuse != nil {
				return "", refuse
			}
			added, removed, repos = add, remove, []string{"ui"}
			return "Repos: ui.", nil
		},
	})
	mux := rm.Mux()
	call := func(method, name, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, "/api/workstreams/"+name+"/repos", strings.NewReader(body)))
		return w
	}
	if s := rm.workstreams(); !slices.Equal(s.items[0].Repos, []string{"shop"}) {
		t.Fatalf("before: %+v", s)
	}

	if w := call("GET", "vipps", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ticked":true,"open":"button (shop)"`) {
		t.Errorf("GET: %d %s", w.Code, w.Body)
	}
	const body = `{"add":["~/dev/ui"],"remove":["~/dev/shop"]}`
	if w := call("GET", "nope", ""); w.Code != http.StatusNotFound {
		t.Errorf("GET nope: %d", w.Code)
	}
	if w := call("POST", "nope", body); w.Code != http.StatusNotFound {
		t.Errorf("POST nope: %d", w.Code)
	}
	for _, bad := range []string{``, `{}`, `{"add":[]}`, `{"add":"ui"}`} {
		if w := call("POST", "vipps", bad); w.Code != http.StatusBadRequest {
			t.Errorf("POST %s: %d", bad, w.Code)
		}
	}
	refuse = errors.New("open work in shop")
	if w := call("POST", "vipps", body); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "open work") {
		t.Errorf("refused: %d %s", w.Code, w.Body)
	}

	// The state has the change at once.
	refuse = nil
	if w := call("POST", "vipps", body); w.Code != http.StatusOK || !slices.Equal(added, []string{"~/dev/ui"}) || !slices.Equal(removed, []string{"~/dev/shop"}) {
		t.Errorf("POST: %d %s, added %q, removed %q", w.Code, w.Body, added, removed)
	}
	if s := rm.workstreams(); !slices.Equal(s.items[0].Repos, []string{"ui"}) {
		t.Errorf("after: %+v", s)
	}
}

// Without the two calls the app must not show the button.
func TestWorkstreamChangeOff(t *testing.T) {
	rm := New(Deps{WorkstreamList: func(string) ([]WorkRepo, error) { return nil, nil }})
	if rm.changesWorkstreams() {
		t.Error("it says it changes workstreams")
	}
	w := httptest.NewRecorder()
	rm.Mux().ServeHTTP(w, httptest.NewRequest("GET", "/api/workstreams/vipps/repos", nil))
	if w.Code != http.StatusNotFound {
		t.Errorf("GET: %d", w.Code)
	}
}
