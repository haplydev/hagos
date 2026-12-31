package fleet

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// testAPIServer is the node API with a fake whois: 100.64.0.1 is the hub
// "hub-1", 100.64.0.2 another tailnet node, and anything else is not on
// the tailnet.
func testAPIServer(deps APIDeps) *APIServer {
	s := NewAPIServer(deps)
	s.whois = func(_ context.Context, addr string) (Caller, error) {
		switch {
		case strings.HasPrefix(addr, "100.64.0.1:"):
			return Caller{NodeID: "nHUB1", Node: "hub-1.tail.ts.net"}, nil
		case strings.HasPrefix(addr, "100.64.0.2:"):
			return Caller{NodeID: "nOTHER", Node: "laptop.tail.ts.net"}, nil
		}
		return Caller{}, errors.New("not a node on the tailnet")
	}
	s.hubs = func() []Hub { return []Hub{{ID: "nHUB1", Name: "hub-1"}} }
	return s
}

func TestAPIGuard(t *testing.T) {
	var kept []AttachFile
	s := testAPIServer(APIDeps{
		Info: func() NodeInfo { return NodeInfo{Protocol: ProtocolVersion, Version: "v1", Hostname: "vm-1"} },
		Rows: func() ([]ListRow, error) { return nil, nil },
		Keep: func(files []AttachFile) ([]string, error) {
			kept = files
			return []string{"/keep/a.png"}, nil
		},
		Phone:       http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprintf(w, "phone %s", r.URL.Path) }),
		Transcripts: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprintf(w, "transcripts %s", r.URL.Path) }),
	})
	h := s.Handler()
	proto := strconv.Itoa(ProtocolVersion)
	cases := []struct {
		name, method, path, remote, host, protocol, ctype, body string
		code                                                    int
		refused                                                 bool
		want                                                    string
	}{
		{"the hub", "GET", "/v1/info", "100.64.0.1:5000", "100.64.0.9:8401", proto, "", "", 200, false, `"hostname":"vm-1"`},
		{"a tailnet name", "GET", "/v1/info", "100.64.0.1:5000", "vm-1.tail.ts.net:8401", proto, "", "", 200, false, `"hostname"`},
		{"no rows is []", "GET", "/v1/list", "100.64.0.1:5000", "100.64.0.9:8401", proto, "", "", 200, false, "[]"},
		{"the phone app", "GET", "/v1/phone/api/state", "100.64.0.1:5000", "100.64.0.9:8401", proto, "", "", 200, false, "phone /api/state"},
		{"transcripts", "GET", "/v1/transcripts/list", "100.64.0.1:5000", "100.64.0.9:8401", proto, "", "", 200, false, "transcripts /list"},
		{"transcripts, not a hub", "GET", "/v1/transcripts/list", "100.64.0.2:5000", "100.64.0.9:8401", proto, "", "", 403, true, "not a hub"},
		{"DNS rebinding", "GET", "/v1/info", "100.64.0.1:5000", "evil.example:8401", proto, "", "", 403, true, "forbidden"},
		{"not on the tailnet", "GET", "/v1/info", "10.0.0.1:5000", "100.64.0.9:8401", proto, "", "", 403, true, "who is calling"},
		{"not a hub", "GET", "/v1/info", "100.64.0.2:5000", "100.64.0.9:8401", proto, "", "", 403, true, "laptop.tail.ts.net is not a hub"},
		{"another protocol", "GET", "/v1/info", "100.64.0.1:5000", "100.64.0.9:8401", "1", "", "", 412, true, "machine sync"},
		{"no protocol", "GET", "/v1/info", "100.64.0.1:5000", "100.64.0.9:8401", "", "", "", 412, true, "the hub none"},
		{"a form", "POST", "/v1/attach", "100.64.0.1:5000", "100.64.0.9:8401", proto, "text/plain", "x", 415, false, "send JSON"},
		{"attach", "POST", "/v1/attach", "100.64.0.1:5000", "100.64.0.9:8401", proto, "application/json",
			`{"files":[{"name":"../../etc/a.png","data":"aGk="}]}`, 200, false, `{"paths":["/keep/a.png"]}`},
		{"attach nothing", "POST", "/v1/attach", "100.64.0.1:5000", "100.64.0.9:8401", proto, "application/json", `{"files":[]}`, 400, false, "send"},
	}
	for _, c := range cases {
		req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
		req.RemoteAddr, req.Host = c.remote, c.host
		if c.protocol != "" {
			req.Header.Set(ProtocolHeader, c.protocol)
		}
		if c.ctype != "" {
			req.Header.Set("Content-Type", c.ctype)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.want) || (rec.Header().Get(refusedHeader) != "") != c.refused {
			t.Errorf("%s: %d %q (refused %q), want %d with %q", c.name, rec.Code, rec.Body, rec.Header().Get(refusedHeader), c.code, c.want)
		}
	}
	if len(kept) != 1 || kept[0].Name != "a.png" || string(kept[0].Data) != "hi" {
		t.Errorf("kept %+v: the name must lose its folders", kept)
	}
}

func TestAttachName(t *testing.T) {
	for in, want := range map[string]string{
		"shot.png": "shot.png", "../../x.png": "x.png", `C:\Users\me\x.png`: "x.png",
		"": "file", "..": "file", "/": "file", "a*b\n.png": "ab.png",
	} {
		if got := AttachName(in); got != want {
			t.Errorf("AttachName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestHubs(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := AddHub(Hub{Name: "x"}); err == nil {
		t.Error("a hub without a node ID")
	}
	for _, h := range []Hub{{ID: "n1", Name: "air"}, {ID: "n2", Name: "pro"}, {ID: "n3", Name: "air"}, {ID: "n2", Name: "pro"}} {
		if err := AddHub(h); err != nil {
			t.Fatal(err)
		}
	}
	var ids []string
	for _, h := range LoadHubs() {
		ids = append(ids, h.ID)
	}
	// air got a new tailnet node; pro synced twice.
	if strings.Join(ids, " ") != "n3 n2" {
		t.Errorf("hubs = %v", ids)
	}
	if info, err := os.Stat(HubsPath()); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("hubs.json: %v %v", info, err)
	}
	if err := RemoveHubs(); err != nil || LoadHubs() != nil {
		t.Errorf("after RemoveHubs: %v %v", err, LoadHubs())
	}
	if APIAddr(context.Background()) != "" {
		t.Error("an API address without hubs")
	}
}

// apiMachine is a machine whose node API is srv, and whose ssh is a script
// that prints sshOut (or fails when it is "").
func apiMachine(t *testing.T, srv *httptest.Server, sshOut string) Machine {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := t.TempDir()
	script := "#!/bin/sh\necho ssh >> " + filepath.Join(dir, "calls") + "\n"
	if sshOut == "" {
		script += "echo 'ssh: Could not resolve hostname' >&2; exit 255\n"
	} else {
		script += "cat <<'EOF'\n" + sshOut + "\nEOF\n"
	}
	ssh := filepath.Join(dir, "ssh")
	if err := os.WriteFile(ssh, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HAGOS_SSH", ssh)
	m := Machine{Name: "vm-1", Target: "vm-1"}
	if srv != nil {
		SaveAPIAddr(m.Name, strings.TrimPrefix(srv.URL, "http://"))
	}
	return m
}

func sshCalls() int {
	data, _ := os.ReadFile(filepath.Join(filepath.Dir(os.Getenv("HAGOS_SSH")), "calls"))
	return strings.Count(string(data), "ssh")
}

func TestFetchInfoOverAPI(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/info" || r.Header.Get(ProtocolHeader) != strconv.Itoa(ProtocolVersion) {
			http.Error(w, "bad request "+r.URL.Path, 400)
			return
		}
		fmt.Fprintf(w, `{"protocol":%d,"version":"v","api":%q}`, ProtocolVersion, r.Host)
	}))
	defer srv.Close()
	m := apiMachine(t, srv, "")
	info, err := FetchInfo(context.Background(), m, "v")
	if err != nil || info.Via != "api" || calls.Load() != 1 || sshCalls() != 0 {
		t.Fatalf("info %+v, %v; %d API calls, %d ssh", info, err, calls.Load(), sshCalls())
	}
	if via, _ := m.APIStatus(); via != "api" {
		t.Errorf("via %s", via)
	}
}

func TestAPIFallsBackToSSH(t *testing.T) {
	ssh := fmt.Sprintf(`{"protocol":%d,"version":"v"}`, ProtocolVersion)
	ctx := context.Background()

	t.Run("refused", func(t *testing.T) {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			refuse(w, "hub-2 is not a hub of vm-1: run hagos machine sync vm-1 there", http.StatusForbidden)
		}))
		defer srv.Close()
		m := apiMachine(t, srv, ssh)
		info, err := FetchInfo(ctx, m, "v")
		if err != nil || info.Via != "ssh" || sshCalls() != 1 {
			t.Fatalf("info %+v, %v, %d ssh", info, err, sshCalls())
		}
		// ssh said nothing of an API: the hub forgets it.
		if via, why := m.APIStatus(); via != "ssh" || why == "" {
			t.Errorf("after ssh without an API: %s %q", via, why)
		}
		if _, err := FetchInfo(ctx, m, "v"); err != nil || calls.Load() != 1 {
			t.Errorf("the API was asked again: %d calls, %v", calls.Load(), err)
		}
	})

	t.Run("not reachable", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		srv.Close() // nothing listens there now
		addr := strings.TrimPrefix(srv.URL, "http://")
		m := apiMachine(t, srv, fmt.Sprintf(`{"protocol":%d,"version":"v","api":%q}`, ProtocolVersion, addr))
		info, err := FetchInfo(ctx, m, "v")
		if err != nil || info.Via != "ssh" {
			t.Fatalf("info %+v, %v", info, err)
		}
		// Same address: it failed a moment ago, so ssh for a while.
		if via, why := m.APIStatus(); via != "ssh" || !strings.Contains(why, "refused") {
			t.Errorf("status %s %q", via, why)
		}
		if _, err := m.API(ctx, "GET", "/v1/info", nil, nil); !errors.Is(err, ErrNoAPI) {
			t.Errorf("API right after a failure: %v", err)
		}
	})

	t.Run("a handler's error is not the API failing", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "that agent is gone", http.StatusNotFound)
		}))
		defer srv.Close()
		m := apiMachine(t, srv, "")
		resp, err := m.API(ctx, "GET", "/v1/phone/api/agents/x/screen", nil, nil)
		if err != nil || resp.StatusCode != 404 {
			t.Fatalf("%v %v", resp, err)
		}
		resp.Body.Close()
		if via, _ := m.APIStatus(); via != "api" {
			t.Errorf("a 404 of a handler made the hub stop using the API")
		}
	})
}

func TestFleetRequestsDoNotFollowRedirects(t *testing.T) {
	t.Setenv(TailnetProxyEnv, "")
	var calls atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
	}))
	defer other.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", other.URL)
		switch r.URL.Path {
		case "/v1/join":
			w.WriteHeader(http.StatusTemporaryRedirect)
		case setupPath:
			w.WriteHeader(http.StatusFound)
		case "/v1/attach":
			w.WriteHeader(http.StatusPermanentRedirect)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	m := apiMachine(t, srv, "")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	err := postHub(ctx, srv.URL+"/v1/join", "", []byte(`{"token":"invite"}`), nil)
	if err == nil || !strings.Contains(err.Error(), "307") {
		t.Errorf("join: got %v, want the original 307", err)
	}
	if _, err := FetchSetupWithToken(ctx, srv.URL, "member", "linux", "amd64"); err == nil || !strings.Contains(err.Error(), "302") {
		t.Errorf("setup: got %v, want the original 302", err)
	}
	files := []AttachFile{{Name: "note.txt", Data: []byte("note")}}
	if _, err := SendAttachments(ctx, m, files); err == nil || !strings.Contains(err.Error(), "308") {
		t.Errorf("attach: got %v, want the original 308", err)
	}

	if n := calls.Load(); n != 0 {
		t.Errorf("the redirect target received %d requests", n)
	}
	if n := sshCalls(); n != 0 {
		t.Errorf("a redirect caused %d retries over ssh", n)
	}
}

func TestSendAttachments(t *testing.T) {
	var got []AttachFile
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Files []AttachFile }
		if r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(r.Body).Decode(&body) != nil {
			http.Error(w, "bad", 400)
			return
		}
		got = body.Files
		fmt.Fprint(w, `{"paths":["/state/a-1.png","/state/b-2.txt"]}`)
	}))
	defer srv.Close()
	m := apiMachine(t, srv, "")
	paths, err := SendAttachments(context.Background(), m, []AttachFile{{Name: "a.png", Data: []byte{1, 2}}, {Name: "b.txt", Data: []byte("b")}})
	if err != nil || strings.Join(paths, " ") != "/state/a-1.png /state/b-2.txt" || len(got) != 2 || string(got[1].Data) != "b" {
		t.Fatalf("paths %v, %v; got %+v", paths, err, got)
	}

	// An older Hagos over ssh says so, with what to do.
	m = apiMachine(t, nil, "")
	t.Setenv("HAGOS_SSH", writeScript(t, "#!/bin/sh\ncat >/dev/null; echo 'hagos: unknown node command \"put-attach\"' >&2; exit 1\n"))
	if _, err := SendAttachments(context.Background(), m, []AttachFile{{Name: "a", Data: []byte("a")}}); err == nil || !strings.Contains(err.Error(), "machine sync vm-1") {
		t.Errorf("older Hagos: %v", err)
	}
}

func writeScript(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "script")
	if err := os.WriteFile(p, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReadSSE(t *testing.T) {
	var got []string
	err := readSSE(strings.NewReader(": hi\n\ndata: {\"a\":1}\n\ndata:{\"b\":2}\nevent: x\n\n"), func(b []byte) { got = append(got, string(b)) })
	if err != nil || strings.Join(got, "|") != `{"a":1}|{"b":2}` {
		t.Errorf("got %q, %v", got, err)
	}
}

// The watch follows a machine's events from its node API, and says so.
func TestWatchFollowsAPI(t *testing.T) {
	events := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/events" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for {
			select {
			case ev := <-events:
				fmt.Fprintf(w, "data: %s\n\n", ev)
				w.(http.Flusher).Flush()
			case <-r.Context().Done():
				return
			}
		}
	}))
	defer srv.Close()
	m := apiMachine(t, srv, "") // ssh fails: only the API works
	line := func(status string) string {
		return fmt.Sprintf(`{"protocol":%d,"agents":[{"pane":"w1:p1","name":"eng-1","status":%q}],"routes":[]}`, ProtocolVersion, status)
	}
	events <- line("working")
	fw := NewWatch()
	fw.Sync([]Machine{m})
	defer fw.Stop()
	waitState := func(want string) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
			if st := fw.Snapshot(); len(st) == 1 && st[0].Online && st[0].Via == "api" && len(st[0].Event.Agents) == 1 && st[0].Event.Agents[0].Status == want {
				return
			}
		}
		t.Fatalf("no %s over the API: %+v", want, fw.Snapshot())
	}
	waitState("working")
	events <- line("blocked")
	waitState("blocked")
	if names := fw.Online(); len(names) != 1 || names[0].Name != "vm-1" {
		t.Errorf("online = %+v", names)
	}
	if n := sshCalls(); n != 0 {
		t.Errorf("%d ssh calls", n)
	}
}

func TestAPIClientHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, r.Header.Get("X-Test")+" "+r.Header.Get("Content-Type"))
	}))
	defer srv.Close()
	m := apiMachine(t, srv, "")
	h := JSONHeader()
	h.Set("X-Test", "@vm-1")
	resp, err := m.API(context.Background(), "POST", "/x", strings.NewReader("{}"), h)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if b, _ := io.ReadAll(resp.Body); string(b) != "@vm-1 application/json" {
		t.Errorf("headers: %q", b)
	}
}

// Over ssh, the watch moves to the API only when the hub would use it: not
// while it is waiting after a failure (that would reconnect ssh on every
// line), and right after the wait.
func TestSSHSwitchesToAPIWhenUsable(t *testing.T) {
	m := apiMachine(t, nil, "")
	addr := "100.64.0.9:8401"
	SaveAPIAddr(m.Name, addr)
	markAPIFailed(m.Name, "connection refused", time.Minute)
	fw := NewWatch()
	fw.state[m.Name] = &MachineState{Machine: m}
	line := fmt.Appendf(nil, `{"protocol":%d,"agents":[],"routes":[],"api":%q}`, ProtocolVersion, addr)
	run := func() streamEnd {
		lines := make(chan []byte, 3)
		lines <- line
		lines <- line
		close(lines)
		_, end := fw.readLines(context.Background(), m, "ssh", lines)
		return end
	}
	if end := run(); end != endClosed {
		t.Errorf("while waiting after a failure: end %d, want the ssh stream kept", end)
	}
	st := loadAPIState(m.Name)
	st.RetryAt = time.Now().Add(-time.Second)
	saveAPIState(m.Name, st)
	if end := run(); end != endSwitch {
		t.Errorf("after the wait: end %d, want a switch to the API", end)
	}
}

// At boot the watch service often starts before Tailscale has an address:
// the node API looks again soon, not after a minute (#176).
func TestServeRetry(t *testing.T) {
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, time.Minute, time.Minute, time.Minute}
	for tries, w := range want {
		if got := serveRetry(tries); got != w {
			t.Errorf("serveRetry(%d) = %s, want %s", tries, got, w)
		}
	}
	if got := serveRetry(-1); got != time.Minute {
		t.Errorf("listening: serveRetry(-1) = %s, want a minute", got)
	}
}
