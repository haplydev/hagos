package phone

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestQueueState(t *testing.T) {
	items, msg := New(Deps{}).queueState()
	if items == nil || len(items) != 0 || msg != "" {
		t.Errorf("no queue: %v %q, want [] and no error", items, msg)
	}
	items, msg = New(Deps{Queue: func() ([]QueueItem, error) { return nil, nil }}).queueState()
	if items == nil || msg != "" {
		t.Errorf("empty queue: %v %q, want []", items, msg)
	}
	items, msg = New(Deps{Queue: func() ([]QueueItem, error) { return nil, errors.New("database is locked") }}).queueState()
	if items == nil || msg != "Could not read the queue: database is locked" {
		t.Errorf("broken queue: %v %q", items, msg)
	}
	want := []QueueItem{{ID: 3, Repo: "me/app", Task: "fix it", Status: "waiting"}}
	items, msg = New(Deps{Queue: func() ([]QueueItem, error) { return want, nil }}).queueState()
	if len(items) != 1 || items[0] != want[0] || msg != "" {
		t.Errorf("queue: %v %q", items, msg)
	}
}

// A start that found no room notes its queue number, so the app shows it
// in the Queue section instead of twice.
func TestQueuedJobNumber(t *testing.T) {
	for _, tt := range []struct {
		out    string
		status string
		queue  int
	}{
		{"Queued as #12 (job ab12). The watch service starts it within about 10 seconds when there is room.\n", "queued", 12},
		{"Queued as #3 (on any machine). The watch service starts it when there is room.\n", "queued", 3},
		{"worktree /tmp/x\nmentions Queued as #4 later on the line\n", "done", 0},
	} {
		rm := New(Deps{})
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		rm.hagosCmd = func([]string) *exec.Cmd { return exec.CommandContext(ctx, "printf", "%s", tt.out) }
		j := &Job{ID: "j"}
		rm.run(j, nil)
		cancel()
		if j.Status != tt.status || j.Queue != tt.queue {
			t.Errorf("%q: status %q, queue %d; want %q, %d", tt.out, j.Status, j.Queue, tt.status, tt.queue)
		}
	}
}

func TestQueueChangesOnHub(t *testing.T) {
	var calls int
	rm := New(Deps{ChangeQueue: func(id int, action, version, text string) (string, error) {
		calls++
		if version != "current" {
			return "", errors.New("queue changed")
		}
		if id != 12 || action != "edit" || text != "fix it" {
			t.Errorf("unexpected change: %d %s %q", id, action, text)
		}
		return "Saved", nil
	}})
	hub := http.NewServeMux()
	rm.hubRoutes(hub)
	node := rm.Mux()

	const valid = `{"version":"current","text":" fix it "}`
	for _, tc := range []struct {
		handler    http.Handler
		path, body string
		status     int
	}{
		{node, "12/edit", valid, 404},
		{hub, "-1/edit", valid, 404},
		{hub, "12/start", valid, 400},
		{hub, "12/front", valid, 400},
		{hub, "12/remove", `{}`, 400},
		{hub, "12/remove", `{"version":"current","force":true}`, 400},
		{hub, "12/remove", `{"version":"current"}{}`, 400},
		{hub, "12/edit", `{"version":"current","text":" "}`, 400},
		{hub, "12/edit", `{"version":"current","text":"x\u0000"}`, 400},
		{hub, "12/edit", `{"version":"current","text":"` + strings.Repeat("x", 65537) + `"}`, 400},
		{hub, "12/up", `{"version":"stale"}`, 409},
		{hub, "12/edit", valid, 200},
	} {
		rec := httptest.NewRecorder()
		tc.handler.ServeHTTP(rec, httptest.NewRequest("POST", "/api/queue/"+tc.path, strings.NewReader(tc.body)))
		if rec.Code != tc.status {
			t.Errorf("%s: got %d %s, want %d", tc.path, rec.Code, rec.Body, tc.status)
		}
	}
	if calls != 2 {
		t.Fatalf("%d changes reached the queue, want 2", calls)
	}
}
