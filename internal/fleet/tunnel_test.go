package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestTunnelEndToEndNoTailnet(t *testing.T) {
	shortState(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HAGOS_MACHINES", "[]")

	// Simulate no Tailscale at all: whoIs and selfID always fail.
	oldWho, oldSelf := whoIs, selfID
	t.Cleanup(func() { whoIs, selfID = oldWho, oldSelf })
	whoIs = func(context.Context, string) (Caller, error) {
		return Caller{}, errors.New("tailscale not installed")
	}
	selfID = func(context.Context) (string, error) {
		return "", errors.New("tailscale not installed")
	}

	// Create a 1-use invite on the hub.
	token, _, err := NewInvite(Invite{Uses: 1, Forget: 600, Group: "sandbox"}, time.Hour)
	if err != nil {
		t.Fatalf("NewInvite: %v", err)
	}

	fw := NewWatch()
	t.Cleanup(fw.Stop)

	hubAPI := NewAPIServer(APIDeps{
		Tunnels: fw.Tunnels(),
		Taken:   func() []string { return []string{"hub"} },
		Setup: SetupDeps{
			Setup: func(m Member) (Setup, error) {
				return Setup{Config: "harness = \"claude-code\"\n"}, nil
			},
			Binary: func(goos, goarch string) (string, string, error) {
				return "", "dev", errors.New("no dist")
			},
		},
	})
	hubAPI.whois = whoIs

	srv := httptest.NewServer(hubAPI.Handler())
	t.Cleanup(srv.Close)

	viewCtx, viewCancel := context.WithCancel(context.Background())
	t.Cleanup(viewCancel)
	go func() { _ = fw.ServeView(viewCtx) }()

	// Wait for watch.sock to come up.
	deadline := time.Now().Add(3 * time.Second)
	for LoadView() == nil && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if LoadView() == nil {
		t.Fatal("watch.sock did not come up")
	}

	// 1. Join with --tunnel without Tailscale.
	ctx := context.Background()
	ans, hub, err := JoinHub(ctx, srv.URL, JoinRequest{
		Token:   token,
		Name:    "box-1",
		Version: "test-1",
		Tunnel:  true,
	})
	if err != nil {
		t.Fatalf("JoinHub(--tunnel): %v", err)
	}
	if ans.Name != "box-1" || ans.Token == "" || !hub.Tunnel || hub.Token != ans.Token {
		t.Fatalf("unexpected join answer/hub: ans=%+v hub=%+v", ans, hub)
	}

	// Re-joining with the member token keeps the name even though the 1-use invite is spent.
	ans2, _, err := JoinHub(ctx, srv.URL, JoinRequest{
		Token:       token,
		Name:        "box-1",
		Version:     "test-1",
		Tunnel:      true,
		MemberToken: ans.Token,
	})
	if err != nil || ans2.Name != "box-1" || ans2.Token != ans.Token {
		t.Fatalf("re-join failed: ans=%+v err=%v", ans2, err)
	}

	// 2. Setup works with the member bearer token and fails without it.
	if _, err := FetchSetup(ctx, srv.URL, "linux", "amd64"); err == nil {
		t.Error("expected FetchSetup without token to fail when tailscale is absent")
	}
	setup, err := FetchSetupWithToken(ctx, srv.URL, hub.Token, "linux", "amd64")
	if err != nil || !strings.Contains(setup.Config, "claude-code") {
		t.Fatalf("FetchSetupWithToken: %+v, %v", setup, err)
	}

	// 3. Open the outbound tunnel from the machine to the hub.
	nodeAPI := NewAPIServer(APIDeps{
		Info: func() NodeInfo {
			return NodeInfo{Protocol: ProtocolVersion, Version: "test-1", OS: "linux", Arch: "amd64", Hostname: "box-1", Watch: true, Agents: 1}
		},
		Rows: func() ([]ListRow, error) {
			return []ListRow{{Name: "wt-1", Repo: "app", Status: "working"}}, nil
		},
		Keep: func(files []AttachFile) ([]string, error) {
			return []string{"/tmp/" + files[0].Name}, nil
		},
		Phone: http.RedirectHandler("/v1/machines", http.StatusFound),
	})

	var cancelled atomic.Bool
	tunCtx, tunCancel := context.WithCancel(context.Background())
	t.Cleanup(tunCancel)
	tc, err := DialTunnel(tunCtx, hub)
	if err != nil {
		t.Fatalf("DialTunnel: %v", err)
	}
	go func() {
		_ = ServeTunnelConn(tunCtx, tc, TunnelClientDeps{
			Events: func(ctx context.Context, emit func([]byte) error) error {
				rows := []ListRow{{Name: "wt-1", Repo: "app", Status: "working"}}
				ev := NodeEvent{
					Protocol: ProtocolVersion,
					Rows:     &rows,
					Info:     &NodeInfo{Protocol: ProtocolVersion, Agents: 1, CPUs: 4},
				}
				line, _ := json.Marshal(ev)
				if err := emit(line); err != nil {
					return err
				}
				<-ctx.Done()
				return ctx.Err()
			},
			Exec: func(ctx context.Context, args []string, env map[string]string, stdin []byte, stdout, stderr io.Writer) (int, error) {
				if len(args) > 0 && args[0] == "fail" {
					_, _ = stderr.Write([]byte("hagos: boom\n"))
					return 2, nil
				}
				if len(args) > 0 && args[0] == "hang" {
					<-ctx.Done()
					cancelled.Store(true)
					return 1, ctx.Err()
				}
				_, _ = stdout.Write([]byte("ran:" + strings.Join(args, ",") + " in:" + string(stdin) + " mach:" + env["HAGOS_MACHINE"]))
				return 0, nil
			},
			APIHandler: nodeAPI.LocalHandler(),
		})
	}()

	// Wait until the hub's Watch receives the event and marks box-1 online.
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		v := LoadView()
		if mv, ok := v["box-1"]; ok && mv.Online && mv.Rows != nil && len(*mv.Rows) == 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	v := LoadView()
	mv, ok := v["box-1"]
	if !ok || !mv.Online || mv.Rows == nil || len(*mv.Rows) != 1 || (*mv.Rows)[0].Machine != "box-1" {
		t.Fatalf("hub view did not receive tunnel event: %+v", v)
	}

	// Build the Machine record as the hub sees it.
	members := Members()
	if len(members) != 1 || !members[0].Tunnel {
		t.Fatalf("expected 1 tunneled member, got %+v", members)
	}
	m := members[0].Machine()

	// 4. Commands down: Output (success, stdin, non-zero exit, cancel).
	out, err := m.Output(ctx, strings.NewReader("payload"), "prompt", "hi")
	if err != nil {
		t.Fatalf("m.Output: %v", err)
	}
	if string(out) != "ran:prompt,hi in:payload mach:box-1" {
		t.Errorf("unexpected output: %q", string(out))
	}
	if _, err := m.Output(ctx, nil, "fail"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("expected boom error, got %v", err)
	}
	cancelCtx, cancelCmd := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancelCmd()
	if _, err := m.Output(cancelCtx, nil, "hang"); err == nil {
		t.Errorf("expected timeout/cancel error on hanging command")
	}
	// Give the cancel frame a moment to propagate.
	deadline = time.Now().Add(time.Second)
	for !cancelled.Load() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !cancelled.Load() {
		t.Errorf("expected cmd_cancel to cancel remote command")
	}

	// Sh on a tunneled machine fails clearly.
	if _, err := m.Sh(ctx, nil, "true"); err == nil || !strings.Contains(err.Error(), "tunnel") {
		t.Errorf("expected tunnel ssh error, got %v", err)
	}

	// 5. Node API over tunnel: FetchInfo & SendAttachments.
	info, err := FetchInfo(ctx, m, "test-1")
	if err != nil {
		t.Fatalf("FetchInfo over tunnel: %v", err)
	}
	if info.Via != "tunnel" || info.Hostname != "box-1" || info.Agents != 1 {
		t.Errorf("unexpected FetchInfo: %+v", info)
	}
	paths, err := SendAttachments(ctx, m, []AttachFile{{Name: "pic.png", Data: []byte("png")}})
	if err != nil || len(paths) != 1 || paths[0] != "/tmp/pic.png" {
		t.Errorf("SendAttachments over tunnel: %v, %v", paths, err)
	}

	// A node's redirect must not send the client to another watch.sock route.
	resp, err := m.API(ctx, http.MethodGet, "/v1/phone/api/state", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Errorf("redirect over tunnel: got %s, want the original 302", resp.Status)
	}

	// 6. Reconnect replaces old connection without marking offline.
	tc2, err := DialTunnel(tunCtx, hub)
	if err != nil {
		t.Fatalf("DialTunnel 2: %v", err)
	}
	go func() {
		_ = ServeTunnelConn(tunCtx, tc2, TunnelClientDeps{
			APIHandler: nodeAPI.LocalHandler(),
		})
	}()
	time.Sleep(100 * time.Millisecond)
	if !fw.Tunnels().Connected("box-1") {
		t.Errorf("expected box-1 still connected after replacement")
	}

	// 7. Disconnect marks offline and commands fail cleanly.
	tunCancel()
	deadline = time.Now().Add(3 * time.Second)
	for fw.Tunnels().Connected("box-1") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if fw.Tunnels().Connected("box-1") {
		t.Fatal("expected box-1 disconnected")
	}
	if _, err := m.Output(ctx, nil, "version"); err == nil {
		t.Error("expected error running command on disconnected tunneled machine")
	}

	// 8. Leave with member token removes the member.
	if err := LeaveHubWithToken(ctx, srv.URL, hub.Token); err != nil {
		t.Fatalf("LeaveHubWithToken: %v", err)
	}
	if len(Members()) != 0 {
		t.Errorf("expected 0 members after leave, got %+v", Members())
	}
}

func TestTunnelAuthFailures(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	oldWho := whoIs
	t.Cleanup(func() { whoIs = oldWho })
	whoIs = func(context.Context, string) (Caller, error) {
		return Caller{}, errors.New("no tailscale")
	}

	fw := NewWatch()
	t.Cleanup(fw.Stop)
	api := NewAPIServer(APIDeps{Tunnels: fw.Tunnels()})
	api.whois = whoIs
	srv := httptest.NewServer(api.Handler())
	t.Cleanup(srv.Close)

	// Invalid bearer token -> refused.
	if _, err := DialTunnel(context.Background(), Hub{Addr: srv.URL, Token: "bogus"}); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("expected 403 for bogus token, got %v", err)
	}

	// Normal node API endpoint without tailscale is still strictly refused.
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/info", nil)
	req.Header.Set(ProtocolHeader, strconv.Itoa(ProtocolVersion))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("expected 403 on /v1/info without tailscale, got %d", resp.StatusCode)
	}

	// Non-upgrade GET /v1/tunnel with valid member -> 426 Upgrade Required.
	tok, _, _ := NewInvite(Invite{Uses: 1}, time.Hour)
	ans, err := Join(Caller{}, "", JoinRequest{Token: tok, Name: "m1", Tunnel: true}, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	req2, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/tunnel", nil)
	req2.Header.Set(ProtocolHeader, strconv.Itoa(ProtocolVersion))
	req2.Header.Set("Authorization", "Bearer "+ans.Token)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUpgradeRequired {
		t.Errorf("expected 426 without Upgrade header, got %d", resp2.StatusCode)
	}

	// Plain http:// non-tailnet, non-loopback --tunnel join must be refused.
	if _, _, err := JoinHub(context.Background(), "http://hub.example.com:8401", JoinRequest{Token: tok, Name: "m2", Tunnel: true}); err == nil || !strings.Contains(err.Error(), "https://") {
		t.Errorf("expected https:// requirement for non-tailnet http:// tunnel, got %v", err)
	}
}

func TestDNSRebindingBlockedOnJoinRoutes(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	// Even when tailscale whois identifies the caller as a real member, a
	// non-IP / non-.ts.net Host header without a Bearer token must be refused
	// (stops browser DNS rebinding against /v1/join/setup and /v1/leave).
	memberCaller := Caller{NodeID: "node-member-1", Node: "box.tail.ts.net"}
	tok, _, err := NewInvite(Invite{Uses: 1, Account: "personal", Tokens: true}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Join(memberCaller, "100.64.0.2", JoinRequest{Token: tok, Name: "box", User: "dev"}, nil, time.Now()); err != nil {
		t.Fatal(err)
	}

	api := NewAPIServer(APIDeps{
		Setup: SetupDeps{
			Setup:  func(m Member) (Setup, error) { return Setup{Tokens: map[string]string{"GH_TOKEN": "secret"}}, nil },
			Binary: func(goos, goarch string) (string, string, error) { return "", "dev", errors.New("none") },
		},
	})
	api.whois = func(context.Context, string) (Caller, error) { return memberCaller, nil }
	srv := httptest.NewServer(api.Handler())
	t.Cleanup(srv.Close)

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/join/setup?os=linux&arch=amd64", nil)
	req.Host = "evil.example.com"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("expected 403 for DNS-rebound GET /v1/join/setup, got %d", resp.StatusCode)
	}

	reqLeave, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/leave", strings.NewReader("{}"))
	reqLeave.Host = "evil.example.com"
	reqLeave.Header.Set("Content-Type", "application/json")
	reqLeave.Header.Set(ProtocolHeader, strconv.Itoa(ProtocolVersion))
	respLeave, err := http.DefaultClient.Do(reqLeave)
	if err != nil {
		t.Fatal(err)
	}
	respLeave.Body.Close()
	if respLeave.StatusCode != http.StatusForbidden {
		t.Errorf("expected 403 for DNS-rebound POST /v1/leave, got %d", respLeave.StatusCode)
	}
	if len(Members()) != 1 {
		t.Errorf("member should still exist after refused DNS-rebound leave")
	}

	// DNS-rebound POST /v1/join (both tunnel and non-tunnel) must not match
	// the existing member via whois or mint a token.
	for _, body := range []string{`{"tunnel":true,"name":"box"}`, `{"name":"box","user":"evil"}`} {
		reqJoin, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/join", strings.NewReader(body))
		reqJoin.Host = "evil.example.com"
		reqJoin.Header.Set("Content-Type", "application/json")
		reqJoin.Header.Set(ProtocolHeader, strconv.Itoa(ProtocolVersion))
		respJoin, err := http.DefaultClient.Do(reqJoin)
		if err != nil {
			t.Fatal(err)
		}
		respJoin.Body.Close()
		if respJoin.StatusCode != http.StatusForbidden {
			t.Errorf("expected 403 for DNS-rebound POST /v1/join (%s), got %d", body, respJoin.StatusCode)
		}
	}
	ms := Members()
	if len(ms) != 1 || ms[0].Tunnel || ms[0].Target != "dev@100.64.0.2" {
		t.Errorf("member was modified by DNS-rebound POST /v1/join: %+v", ms)
	}
}

func TestHubBaseURL(t *testing.T) {
	cases := []struct {
		in, scheme, hostPort, base string
	}{
		{"100.64.0.1", "http", "100.64.0.1:8401", "http://100.64.0.1:8401"},
		{"100.64.0.1:9000", "http", "100.64.0.1:9000", "http://100.64.0.1:9000"},
		{"http://hub.local:8401/", "http", "hub.local:8401", "http://hub.local:8401"},
		{"https://hub.example.com", "https", "hub.example.com:443", "https://hub.example.com"},
		{"https://hub.example.com:8443", "https", "hub.example.com:8443", "https://hub.example.com:8443"},
	}
	for _, tc := range cases {
		s, hp, b, err := HubBaseURL(tc.in)
		if err != nil || s != tc.scheme || hp != tc.hostPort || b != tc.base {
			t.Errorf("HubBaseURL(%q) = (%q, %q, %q, %v), want (%q, %q, %q, nil)", tc.in, s, hp, b, err, tc.scheme, tc.hostPort, tc.base)
		}
	}
	if _, _, _, err := HubBaseURL(""); err == nil {
		t.Error("expected error for empty addr")
	}
	if _, _, _, err := HubBaseURL("http://hub.local/path"); err == nil {
		t.Error("expected error for addr with path")
	}
	_ = bytes.NewReader
}
