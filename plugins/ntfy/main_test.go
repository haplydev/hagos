package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeNtfy is an ntfy server. It answers status until it is changed.
type fakeNtfy struct {
	mu     sync.Mutex
	status int
	got    []*http.Request
	bodies []string
}

func (f *fakeNtfy) serve(t *testing.T) string {
	t.Helper()
	f.status = http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.got = append(f.got, r)
		f.bodies = append(f.bodies, string(body))
		w.WriteHeader(f.status)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/mytopic"
}

func notifyEvent(title, body string) *strings.Reader {
	data, _ := json.Marshal(map[string]string{"id": "1", "type": "notify", "title": title, "body": body})
	return strings.NewReader(string(data))
}

func TestEvent(t *testing.T) {
	old := away
	defer func() { away = old }()
	away = func() bool { return true }
	f := &fakeNtfy{}
	cfg := config{TopicURL: f.serve(t)}

	if err := handleEvent(cfg, notifyEvent("eng-1 is done", "myapp · you/eng-1 · claude")); err != nil {
		t.Fatal(err)
	}
	if len(f.got) != 1 {
		t.Fatalf("sent %d", len(f.got))
	}
	r := f.got[0]
	if r.Method != "POST" || r.URL.Path != "/mytopic" || r.Header.Get("Title") != "eng-1 is done" ||
		r.Header.Get("Tags") != "robot" || f.bodies[0] != "myapp · you/eng-1 · claude" {
		t.Errorf("sent %s %s title %q tags %q body %q", r.Method, r.URL.Path, r.Header.Get("Title"), r.Header.Get("Tags"), f.bodies[0])
	}

	// Other events are not for ntfy.
	if err := handleEvent(cfg, strings.NewReader(`{"id":"2","type":"pr"}`)); err != nil || len(f.got) != 1 {
		t.Errorf("a pr event: %v, sent %d", err, len(f.got))
	}

	// ntfy fails: an error, so agentctl tries again.
	f.status = http.StatusInternalServerError
	if err := handleEvent(cfg, notifyEvent("t", "b")); err == nil || !strings.Contains(err.Error(), "500") {
		t.Errorf("a 500 gave %v", err)
	}

	// No topic: an error too, and doctor says so.
	if err := handleEvent(config{}, notifyEvent("t", "b")); err == nil {
		t.Error("no topic_url gave no error")
	}
}

func TestOnlyWhenAway(t *testing.T) {
	old := away
	defer func() { away = old }()
	away = func() bool { return false } // someone sits at this Mac
	f := &fakeNtfy{}
	u := f.serve(t)

	if err := handleEvent(config{TopicURL: u}, notifyEvent("t", "b")); err != nil || len(f.got) != 0 {
		t.Errorf("sent while in use (the default): %v, sent %d", err, len(f.got))
	}
	t.Setenv("AGENTCTL_PLUGIN_CONFIG", `{"topic_url":"`+u+`","only_when_away":false}`)
	cfg, err := loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := handleEvent(cfg, notifyEvent("t", "b")); err != nil || len(f.got) != 1 {
		t.Errorf("only_when_away = false: %v, sent %d", err, len(f.got))
	}
}

func TestDescribeAndDoctor(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"describe"}, nil, &out); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(out.String()); got != `{"events":["notify"],"hooks":["event","doctor"]}` {
		t.Errorf("describe = %s", got)
	}
	for u, ok := range map[string]bool{
		"https://ntfy.sh/mytopic":   true,
		"http://ntfy.local:8080/x":  true,
		"":                          false,
		"ntfy.sh/mytopic":           false,
		"https://ntfy.sh/":          false,
		"ftp://ntfy.sh/mytopic":     false,
		"https://ntfy.sh/my topic%": false,
	} {
		if l := doctor(config{TopicURL: u}); l.OK != ok || (!ok && l.Fix == "") {
			t.Errorf("doctor(%q) = %+v", u, l)
		}
	}
}
