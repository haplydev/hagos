package phone

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The Mac key lets a program of yours in without tailscale serve and its
// login; without it, or with another key, the app stays closed.
func TestMacKey(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	rm := New(Deps{})
	rm.owner, rm.ownerAt = "me@github", time.Now()
	h := rm.Handler()
	call := func(method, host, remote, auth, ctype string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/jobs/x", strings.NewReader("{}"))
		req.Host, req.RemoteAddr = host, remote
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	// No key yet: a made up one does not get in.
	if rec := call("GET", "127.0.0.1:8399", "127.0.0.1:5000", "Bearer "+strings.Repeat("0", 64), ""); rec.Code != http.StatusForbidden {
		t.Errorf("with no key file: %d %s", rec.Code, rec.Body)
	}
	key, err := MakeMacKey()
	if err != nil || len(key) != 64 {
		t.Fatalf("MakeMacKey = %q, %v", key, err)
	}
	if again, _ := MakeMacKey(); again != key {
		t.Errorf("a second MakeMacKey = %q, want the same key", again)
	}
	if fi, err := statMode(MacKeyFile()); err != nil || fi != 0o600 {
		t.Errorf("key file: %v %o, want mode 0600", err, fi)
	}
	if pk, _ := ReadPathKey(); pk != "" {
		t.Errorf("the Mac key made a path key: %q", pk)
	}
	for _, tt := range []struct {
		name, method, host, remote, auth, ctype string
		want                                    int
	}{
		{"the key", "GET", "127.0.0.1:8399", "127.0.0.1:5000", "Bearer " + key, "", http.StatusNotFound}, // in: no such job
		{"localhost", "GET", "localhost:8399", "127.0.0.1:5000", "Bearer " + key, "", http.StatusNotFound},
		{"no key", "GET", "127.0.0.1:8399", "127.0.0.1:5000", "", "", http.StatusForbidden},
		{"another key", "GET", "127.0.0.1:8399", "127.0.0.1:5000", "Bearer " + strings.Repeat("0", 64), "", http.StatusForbidden},
		{"part of the key", "GET", "127.0.0.1:8399", "127.0.0.1:5000", "Bearer " + key[:63], "", http.StatusForbidden},
		{"not a bearer", "GET", "127.0.0.1:8399", "127.0.0.1:5000", "Basic " + key, "", http.StatusForbidden},
		{"DNS rebinding", "GET", "evil.example", "127.0.0.1:5000", "Bearer " + key, "", http.StatusForbidden},
		{"the tailnet name", "GET", "mac.tail1234.ts.net", "127.0.0.1:5000", "Bearer " + key, "", http.StatusForbidden},
		{"from another machine", "GET", "127.0.0.1:8399", "10.0.0.2:5000", "Bearer " + key, "", http.StatusForbidden},
		{"a POST that is not JSON", "POST", "127.0.0.1:8399", "127.0.0.1:5000", "Bearer " + key, "text/plain", http.StatusUnsupportedMediaType},
	} {
		if rec := call(tt.method, tt.host, tt.remote, tt.auth, tt.ctype); rec.Code != tt.want {
			t.Errorf("%s: %d %s, want %d", tt.name, rec.Code, rec.Body, tt.want)
		}
	}
	rec := call("GET", "127.0.0.1:8399", "127.0.0.1:5000", "Bearer "+key, "")
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Errorf("headers: %v", rec.Header())
	}
}

func TestMachines(t *testing.T) {
	var asked atomic.Int32
	rm := New(Deps{Machines: func() []MachineRow {
		asked.Add(1)
		return []MachineRow{
			{Name: "mac", Local: true, Status: "online", Via: "", Agents: 3, Working: 1, MaxAgents: 10, MaxWorking: 5, Load: 2.3, CPUs: 8, Version: "v1", Repos: []string{"hagos"}},
			{Name: "vm-1", Status: "offline", Repos: []string{}},
		}
	}})
	get := func() map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		rm.Mux().ServeHTTP(rec, httptest.NewRequest("GET", "/api/machines", nil))
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 {
			t.Fatalf("%d %s: %v", rec.Code, rec.Body, err)
		}
		return out
	}
	out := get()
	ms := out["machines"].([]any)
	if len(ms) != 2 {
		t.Fatalf("machines = %v", ms)
	}
	first := ms[0].(map[string]any)
	for k, want := range map[string]any{"name": "mac", "local": true, "status": "online", "via": "", "agents": 3.0, "working": 1.0,
		"maxAgents": 10.0, "maxWorking": 5.0, "load": 2.3, "cpus": 8.0, "version": "v1"} {
		if first[k] != want {
			t.Errorf("%s = %v, want %v", k, first[k], want)
		}
	}
	if got := ms[1].(map[string]any)["repos"]; got == nil {
		t.Errorf("repos of an offline machine is null, want []")
	}
	// Kept a while: polling does not ask the machines again.
	get()
	if n := asked.Load(); n != 1 {
		t.Errorf("asked %d times, want 1", n)
	}
	// Old: the kept answer now, a new look in the background.
	rm.machines.mu.Lock()
	rm.machines.at = time.Now().Add(-time.Minute)
	rm.machines.mu.Unlock()
	get()
	for i := 0; i < 100 && asked.Load() < 2; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if n := asked.Load(); n != 2 {
		t.Errorf("asked %d times after it got old, want 2", n)
	}
	// No machines: an empty list, not null.
	rec := httptest.NewRecorder()
	New(Deps{}).Mux().ServeHTTP(rec, httptest.NewRequest("GET", "/api/machines", nil))
	if strings.TrimSpace(rec.Body.String()) != `{"machines":[]}` {
		t.Errorf("no machines: %s", rec.Body)
	}
}

func statMode(path string) (uint32, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return uint32(fi.Mode().Perm()), nil
}
