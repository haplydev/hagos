package phone

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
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
