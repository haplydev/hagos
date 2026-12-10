package fleet

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// TailnetProxyEnv names an HTTP proxy (http://localhost:1055) that reaches
// the tailnet. A machine whose tailscaled runs in userspace mode (a sandbox
// with no TUN device, like Modal) has no route to tailnet addresses: Hagos
// reaches the hub through tailscaled's --outbound-http-proxy-listen then.
// HTTP_PROXY is not used for it: a proxy for the internet must never see
// tailnet traffic.
const TailnetProxyEnv = "HAGOS_TAILNET_PROXY"

// dialTailnet dials the TCP address addr, through HAGOS_TAILNET_PROXY with
// HTTP CONNECT when it is set.
func dialTailnet(ctx context.Context, d *net.Dialer, addr string) (net.Conn, error) {
	raw := strings.TrimSpace(os.Getenv(TailnetProxyEnv))
	if raw == "" {
		return d.DialContext(ctx, "tcp", addr)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Host == "" || (u.Path != "" && u.Path != "/") {
		return nil, fmt.Errorf("%s=%q is not an HTTP proxy like http://localhost:1055", TailnetProxyEnv, raw)
	}
	proxyAddr := u.Host
	if u.Port() == "" {
		proxyAddr = net.JoinHostPort(u.Hostname(), "80")
	}
	conn, err := d.DialContext(ctx, "tcp", proxyAddr)
	if err != nil {
		return nil, fmt.Errorf("the tailnet proxy %s (%s): %w", proxyAddr, TailnetProxyEnv, err)
	}
	deadline := time.Now().Add(15 * time.Second)
	if d.Timeout > 0 {
		deadline = time.Now().Add(d.Timeout)
	}
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	_ = conn.SetDeadline(deadline)
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: addr}, Host: addr, Header: http.Header{}}
	if err := req.Write(conn); err != nil {
		conn.Close()
		return nil, fmt.Errorf("the tailnet proxy %s: %w", proxyAddr, err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("the tailnet proxy %s: %w", proxyAddr, err)
	}
	// No resp.Body.Close: on 200 the body is the tunnel, and closing it
	// would read until the hub hangs up.
	if resp.StatusCode != http.StatusOK {
		conn.Close()
		return nil, fmt.Errorf("the tailnet proxy %s could not reach %s: %s", proxyAddr, addr, resp.Status)
	}
	_ = conn.SetDeadline(time.Time{})
	if br.Buffered() > 0 {
		return &bufferedConn{Conn: conn, r: br}, nil
	}
	return conn, nil
}

// bufferedConn reads what the proxy sent after its answer first.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }
