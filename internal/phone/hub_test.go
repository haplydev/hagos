package phone

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestHubInfo(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	key, err := MakePathKey()
	if err != nil {
		t.Fatal(err)
	}
	rm := New(Deps{Name: func() string { return "  work‮mac\n " }, Version: "20261212.1200-abc"})
	rm.owner, rm.ownerAt = "me@github", time.Now()
	h := rm.Handler()
	call := func(h http.Handler, method, path, login string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, nil)
		req.Host, req.RemoteAddr = "mac.tail1.ts.net:8400", "127.0.0.1:5000"
		if login != "" {
			req.Header.Set("Tailscale-User-Login", login)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	rec := call(h, http.MethodGet, "/"+key+"/api/hub", "me@github")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/hub: %d %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	if rec.Header().Get("X-Frame-Options") != "DENY" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("the answer misses Guard's headers: %v", rec.Header())
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["app"] != "hagos" || got["name"] != "workmac" || got["version"] != "20261212.1200-abc" {
		t.Errorf("got %v", got)
	}
	if f, ok := got["features"].([]any); !ok || len(f) != 0 {
		t.Errorf("features = %#v, want an empty list (not null)", got["features"])
	}

	// Only the owner, through tailscale serve.
	for _, tt := range []struct{ path, login string }{
		{"/api/hub", "me@github"},
		{"/" + key + "/api/hub", "you@github"},
		{"/" + key + "/api/hub", ""},
	} {
		if rec := call(h, http.MethodGet, tt.path, tt.login); rec.Code != http.StatusForbidden {
			t.Errorf("%s as %q: %d, want 403", tt.path, tt.login, rec.Code)
		}
	}
	// Other hubs reach Mux through the node API: /api/hub is not there.
	if rec := call(rm.Mux(), http.MethodGet, "/api/hub", ""); rec.Code == http.StatusOK {
		t.Errorf("the node API's mux serves /api/hub: %s", rec.Body)
	}
	// The Mac key gets the app's API, not /api/hub.
	macKey, err := MakeMacKey()
	if err != nil {
		t.Fatal(err)
	}
	macCall := func(path string) int {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host, req.RemoteAddr = "127.0.0.1:8399", "127.0.0.1:5000"
		req.Header.Set("Authorization", "Bearer "+macKey)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := macCall("/api/hub"); code == http.StatusOK {
		t.Errorf("the Mac key reaches /api/hub")
	}
	if code := macCall("/api/jobs/x"); code != http.StatusNotFound {
		t.Errorf("Mac key GET /api/jobs/x: %d, want 404 (in, no such job)", code)
	}
	// The rest of the app is still there.
	if rec := call(h, http.MethodGet, "/"+key+"/api/jobs/x", "me@github"); rec.Code != http.StatusNotFound {
		t.Errorf("GET /api/jobs/x: %d %s, want 404", rec.Code, rec.Body)
	}

	// No name: the app uses the host.
	rec = call(New(Deps{}).Handler(), http.MethodGet, "/"+key+"/api/hub", "")
	if rec.Code != http.StatusForbidden {
		t.Errorf("without an owner: %d", rec.Code)
	}
	rm2 := New(Deps{})
	rm2.owner, rm2.ownerAt = "me@github", time.Now()
	rec = call(rm2.Handler(), http.MethodGet, "/"+key+"/api/hub", "me@github")
	if !strings.Contains(rec.Body.String(), `"name":""`) {
		t.Errorf("no Name: %s", rec.Body)
	}
}

func TestHubName(t *testing.T) {
	long := strings.Repeat("é", 50)
	for _, tt := range []struct{ in, want string }{
		{"work", "work"},
		{"  home   mac \t", "home mac"},
		{"home\nmac\u2028x", "home mac x"},
		{"a\x00b\x1b[31mc", "ab[31mc"},
		{"bad‮gnp.exe", "badgnp.exe"},
		{"x\xffy", "xy"},
		{"", ""},
		{"   ", ""},
		{long, strings.Repeat("é", 40)},
		{strings.Repeat("a", 39) + " b", strings.Repeat("a", 39)},
		{strings.Repeat("a", 38) + " b", strings.Repeat("a", 38) + " b"},
	} {
		got := hubName(tt.in)
		if got != tt.want {
			t.Errorf("hubName(%q) = %q, want %q", tt.in, got, tt.want)
		}
		if utf8.RuneCountInString(got) > maxHubName {
			t.Errorf("hubName(%q) is %d characters", tt.in, utf8.RuneCountInString(got))
		}
	}
}

func TestRouteOnlyPreviewsOnHub(t *testing.T) {
	var calls int
	rm := New(Deps{RepoChoices: func(text string) (RepoChoices, error) {
		calls++
		if text != "check the cart" {
			t.Errorf("preview text %q", text)
		}
		return RepoChoices{Repos: []string{"o/app"}, Repo: "o/app", Reason: "Matched cart"}, nil
	}})
	hub := http.NewServeMux()
	rm.hubRoutes(hub)
	const valid = `{"text":"check the cart"}`

	for _, tc := range []struct {
		handler http.Handler
		body    string
		want    int
	}{
		{hub, valid, 200},
		{hub, "{", 400},
		{hub, `{"text":"` + strings.Repeat("a", 65536) + `"}`, 400},
		{rm.Mux(), valid, 404},
	} {
		rec := httptest.NewRecorder()
		tc.handler.ServeHTTP(rec, httptest.NewRequest("POST", "/api/route", strings.NewReader(tc.body)))

		if rec.Code != tc.want || tc.want == 200 && !strings.Contains(rec.Body.String(), `"repo":"o/app"`) {
			t.Errorf("route: %d %s, want %d", rec.Code, rec.Body, tc.want)
		}
	}
	if calls != 1 || len(rm.jobs) != 0 {
		t.Errorf("got %d previews and %d starts", calls, len(rm.jobs))
	}
}
