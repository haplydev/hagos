package fleet

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// connectProxy is a fake tailscaled --outbound-http-proxy-listen: it takes
// HTTP CONNECT and pipes bytes to the target. It answers refuse with 502.
type connectProxy struct {
	ln     net.Listener
	mu     sync.Mutex
	seen   []string
	refuse bool
}

func newConnectProxy(t *testing.T) *connectProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &connectProxy{ln: ln}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go p.serve(c)
		}
	}()
	return p
}

func (p *connectProxy) url() string { return "http://" + p.ln.Addr().String() }

func (p *connectProxy) targets() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.seen)
}

func (p *connectProxy) serve(c net.Conn) {
	defer c.Close()
	br := bufio.NewReader(c)
	req, err := http.ReadRequest(br)
	if err != nil || req.Method != http.MethodConnect {
		_, _ = io.WriteString(c, "HTTP/1.1 405 Method Not Allowed\r\n\r\n")
		return
	}
	p.mu.Lock()
	p.seen = append(p.seen, req.Host)
	refuse := p.refuse
	p.mu.Unlock()
	if refuse {
		_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
		return
	}
	up, err := net.Dial("tcp", req.Host)
	if err != nil {
		_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
		return
	}
	defer up.Close()
	_, _ = io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
	go func() { _, _ = io.Copy(up, br) }()
	_, _ = io.Copy(c, up)
}

// A machine in Tailscale's userspace mode joins and opens its tunnel
// through HAGOS_TAILNET_PROXY: both the join (apiClient) and the tunnel go
// through the proxy.
func TestTailnetProxyJoinAndTunnel(t *testing.T) {
	shortState(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HAGOS_MACHINES", "[]")
	oldWho, oldSelf := whoIs, selfID
	t.Cleanup(func() { whoIs, selfID = oldWho, oldSelf })
	whoIs = func(context.Context, string) (Caller, error) { return Caller{}, errors.New("no tailscale") }
	selfID = func(context.Context) (string, error) { return "", errors.New("no tailscale") }

	token, _, err := NewInvite(Invite{Uses: 1, Forget: 600, Group: "modal"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	fw := NewWatch()
	t.Cleanup(fw.Stop)
	hubAPI := NewAPIServer(APIDeps{Tunnels: fw.Tunnels(), Taken: func() []string { return []string{"hub"} }})
	hubAPI.whois = whoIs
	srv := httptest.NewServer(hubAPI.Handler())
	t.Cleanup(srv.Close)
	hubAddr := strings.TrimPrefix(srv.URL, "http://")

	proxy := newConnectProxy(t)
	t.Setenv(TailnetProxyEnv, proxy.url())

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ans, hub, err := JoinHub(ctx, srv.URL, JoinRequest{Token: token, Name: "modal-1", Version: "test", Tunnel: true})
	if err != nil {
		t.Fatalf("JoinHub through the proxy: %v", err)
	}
	if ans.Name != "modal-1" || hub.Token == "" {
		t.Fatalf("join answer %+v, hub %+v", ans, hub)
	}
	tc, err := DialTunnel(ctx, hub)
	if err != nil {
		t.Fatalf("DialTunnel through the proxy: %v", err)
	}
	tc.close()
	if got := proxy.targets(); len(got) < 2 || slices.ContainsFunc(got, func(h string) bool { return h != hubAddr }) {
		t.Errorf("the proxy saw %q, want the join and the tunnel to %s", got, hubAddr)
	}
}

func TestDialTailnetErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(srv.Close)
	target := strings.TrimPrefix(srv.URL, "http://")
	d := &net.Dialer{Timeout: 2 * time.Second}
	ctx := context.Background()

	// Not set: direct.
	t.Setenv(TailnetProxyEnv, "")
	c, err := dialTailnet(ctx, d, target)
	if err != nil {
		t.Fatalf("direct dial: %v", err)
	}
	c.Close()

	for _, bad := range []string{"socks5://localhost:1080", "localhost:1055", "http://", "http://localhost:1055/x"} {
		t.Setenv(TailnetProxyEnv, bad)
		if _, err := dialTailnet(ctx, d, target); err == nil || !strings.Contains(err.Error(), TailnetProxyEnv) {
			t.Errorf("%s=%q: got %v, want an error that names it", TailnetProxyEnv, bad, err)
		}
	}

	proxy := newConnectProxy(t)
	proxy.mu.Lock()
	proxy.refuse = true
	proxy.mu.Unlock()
	t.Setenv(TailnetProxyEnv, proxy.url())
	if _, err := dialTailnet(ctx, d, target); err == nil || !strings.Contains(err.Error(), "could not reach "+target) {
		t.Errorf("refused: got %v", err)
	}

	// Nothing listens at the proxy's address.
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	dead := ln.Addr().String()
	ln.Close()
	t.Setenv(TailnetProxyEnv, "http://"+dead)
	if _, err := dialTailnet(ctx, d, target); err == nil || !strings.Contains(err.Error(), "tailnet proxy "+dead) {
		t.Errorf("dead proxy: got %v", err)
	}
}
