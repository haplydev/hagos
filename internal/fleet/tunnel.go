package fleet

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// Outbound tunnel (step 6 of docs/fleet-scale-plan.md): for machines the hub
// cannot reach inbound (a sandbox behind NAT/firewall, Tailscale userspace
// mode, or no tailnet at all). The machine opens one HTTP/1.1 Upgrade
// connection to the hub (GET /v1/tunnel), sends its NodeEvent lines up it,
// and receives commands (hagos <args...>) and node API HTTP requests down it.

const (
	tunnelPath           = "/v1/tunnel"
	tunnelUpgrade        = "hagos-tunnel"
	maxTunnelFrame       = 96 << 20  // 96 MiB: fits MaxAttachBody (64 MiB) base64-encoded
	maxTunnelWaiterBytes = 128 << 20 // 128 MiB cap per in-flight waiter
)

// tunnelMsg is one NDJSON frame on a tunnel connection.
type tunnelMsg struct {
	Type string `json:"type"` // event, ping, pong, cmd, cmd_out, cmd_done, cmd_cancel, http_req, http_resp
	ID   string `json:"id,omitempty"`

	// event (machine -> hub)
	Event json.RawMessage `json:"event,omitempty"`

	// cmd (hub -> machine)
	Args  []string          `json:"args,omitempty"`
	Env   map[string]string `json:"env,omitempty"`
	Stdin []byte            `json:"stdin,omitempty"`

	// cmd_out (machine -> hub)
	Stdout []byte `json:"stdout,omitempty"`
	Stderr []byte `json:"stderr,omitempty"`

	// cmd_done (machine -> hub)
	ExitCode int    `json:"exit_code,omitempty"`
	Err      string `json:"err,omitempty"`

	// http_req (hub -> machine) & http_resp (machine -> hub)
	Method  string              `json:"method,omitempty"`
	Path    string              `json:"path,omitempty"`
	Headers map[string][]string `json:"headers,omitempty"`
	Body    []byte              `json:"body,omitempty"`
	Status  int                 `json:"status,omitempty"`
}

// tunnelConn frames NDJSON messages over a hijacked net.Conn.
type tunnelConn struct {
	conn net.Conn
	br   *bufio.Reader
	wmu  sync.Mutex
}

func (c *tunnelConn) send(msg tunnelMsg) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err = c.conn.Write(data)
	return err
}

func (c *tunnelConn) recv() (tunnelMsg, error) {
	line, err := readLineLimited(c.br, maxTunnelFrame)
	if err != nil {
		return tunnelMsg{}, err
	}
	var msg tunnelMsg
	if err := json.Unmarshal(line, &msg); err != nil {
		return tunnelMsg{}, fmt.Errorf("tunnel frame: %w", err)
	}
	return msg, nil
}

func (c *tunnelConn) close() error { return c.conn.Close() }

// readLineLimited reads a single '\n'-terminated line up to limit bytes.
func readLineLimited(br *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	for {
		frag, err := br.ReadSlice('\n')
		if len(buf)+len(frag) > limit {
			return nil, errors.New("tunnel frame too large")
		}
		buf = append(buf, frag...)
		if err == nil {
			return bytes.TrimSpace(buf), nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if len(buf) > 0 && errors.Is(err, io.EOF) {
			return bytes.TrimSpace(buf), nil
		}
		return nil, err
	}
}

// --- Hub side ---

// tunnelWaiter is a lossless, non-blocking FIFO for frames routed to one
// in-flight command or HTTP request, capped at maxTunnelWaiterBytes. Closing
// peer.done wakes waiters without ever closing a channel that deliver writes to.
type tunnelWaiter struct {
	mu       sync.Mutex
	queue    []tunnelMsg
	buffered int
	overflow bool
	ready    chan struct{}
}

func newTunnelWaiter() *tunnelWaiter {
	return &tunnelWaiter{ready: make(chan struct{}, 1)}
}

func tunnelMsgSize(msg tunnelMsg) int {
	return len(msg.Stdout) + len(msg.Stderr) + len(msg.Body) + len(msg.Event) + 64
}

func (w *tunnelWaiter) push(msg tunnelMsg) {
	sz := tunnelMsgSize(msg)
	w.mu.Lock()
	if !w.overflow {
		if w.buffered+sz > maxTunnelWaiterBytes {
			w.overflow = true
			w.queue = nil
			w.buffered = 0
		} else {
			w.queue = append(w.queue, msg)
			w.buffered += sz
		}
	}
	w.mu.Unlock()
	select {
	case w.ready <- struct{}{}:
	default:
	}
}

func (w *tunnelWaiter) pop(ctx context.Context, done <-chan struct{}) (tunnelMsg, bool, error) {
	for {
		w.mu.Lock()
		if w.overflow {
			w.mu.Unlock()
			return tunnelMsg{}, false, errors.New("tunnel output buffer limit exceeded")
		}
		if len(w.queue) > 0 {
			msg := w.queue[0]
			w.queue = w.queue[1:]
			w.buffered -= tunnelMsgSize(msg)
			w.mu.Unlock()
			return msg, true, nil
		}
		w.mu.Unlock()
		select {
		case <-w.ready:
		case <-done:
			return tunnelMsg{}, false, nil
		case <-ctx.Done():
			return tunnelMsg{}, false, ctx.Err()
		}
	}
}

type tunnelPeer struct {
	member Member
	tc     *tunnelConn
	done   chan struct{}

	mu      sync.Mutex
	waiters map[string]*tunnelWaiter
	closed  bool
}

func newTunnelPeer(m Member, tc *tunnelConn) *tunnelPeer {
	return &tunnelPeer{
		member:  m,
		tc:      tc,
		done:    make(chan struct{}),
		waiters: map[string]*tunnelWaiter{},
	}
}

func (p *tunnelPeer) register(id string) (*tunnelWaiter, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, errors.New("tunnel disconnected")
	}
	w := newTunnelWaiter()
	p.waiters[id] = w
	return w, nil
}

func (p *tunnelPeer) unregister(id string) {
	p.mu.Lock()
	delete(p.waiters, id)
	p.mu.Unlock()
}

func (p *tunnelPeer) deliver(msg tunnelMsg) {
	p.mu.Lock()
	w := p.waiters[msg.ID]
	p.mu.Unlock()
	if w != nil {
		w.push(msg)
	}
}

func (p *tunnelPeer) closeAll() {
	p.mu.Lock()
	if !p.closed {
		p.closed = true
		clear(p.waiters)
		close(p.done)
	}
	p.mu.Unlock()
	_ = p.tc.close()
}

// TunnelHub holds the active outbound tunnel connections on a hub.
type TunnelHub struct {
	mu      sync.Mutex
	peers   map[string]*tunnelPeer
	seq     atomic.Uint64
	onEvent func(Member, NodeEvent)
	onState func(Member, bool, string)
}

// NewTunnelHub creates a TunnelHub.
func NewTunnelHub(onEvent func(Member, NodeEvent), onState func(Member, bool, string)) *TunnelHub {
	return &TunnelHub{
		peers:   map[string]*tunnelPeer{},
		onEvent: onEvent,
		onState: onState,
	}
}

// Connected reports whether machine name currently has an open tunnel.
func (h *TunnelHub) Connected(name string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.peers[name]
	return ok
}

// Disconnect closes the active tunnel for machine name, if any.
func (h *TunnelHub) Disconnect(name string) {
	h.mu.Lock()
	p := h.peers[name]
	delete(h.peers, name)
	h.mu.Unlock()
	if p != nil {
		p.closeAll()
	}
}

// Close closes every active tunnel connection (called on watch shutdown).
func (h *TunnelHub) Close() {
	h.mu.Lock()
	peers := make([]*tunnelPeer, 0, len(h.peers))
	for name, p := range h.peers {
		peers = append(peers, p)
		delete(h.peers, name)
	}
	h.mu.Unlock()
	for _, p := range peers {
		p.closeAll()
	}
}

func (h *TunnelHub) peer(name string) (*tunnelPeer, error) {
	h.mu.Lock()
	p := h.peers[name]
	h.mu.Unlock()
	if p == nil {
		return nil, fmt.Errorf("cannot reach %s: not connected to the hub's watch service", name)
	}
	return p, nil
}

func (h *TunnelHub) nextID(prefix string) string {
	return prefix + "-" + strconv.FormatUint(h.seq.Add(1), 10)
}

// Handle upgrades an authenticated HTTP request from member m to a tunnel
// connection and serves it until it closes.
func (h *TunnelHub) Handle(w http.ResponseWriter, r *http.Request, m Member) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), tunnelUpgrade) {
		http.Error(w, "upgrade required: "+tunnelUpgrade, http.StatusUpgradeRequired)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "tunnel not supported by this server", http.StatusInternalServerError)
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	if _, err := rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + tunnelUpgrade + "\r\n\r\n"); err != nil {
		conn.Close()
		return
	}
	if err := rw.Flush(); err != nil {
		conn.Close()
		return
	}

	tc := &tunnelConn{conn: conn, br: rw.Reader}
	p := newTunnelPeer(m, tc)

	h.mu.Lock()
	old := h.peers[m.Name]
	h.peers[m.Name] = p
	h.mu.Unlock()
	if old != nil {
		old.closeAll()
	}

	if h.onState != nil {
		h.onState(m, true, "")
	}

	// Send periodic pings so the machine's read deadline (and any intermediate
	// proxy idle timeout) sees hub-to-machine traffic even when idle.
	go func() {
		t := time.NewTicker(EventsHeartbeat)
		defer t.Stop()
		for {
			select {
			case <-p.done:
				return
			case <-t.C:
				if tc.send(tunnelMsg{Type: "ping"}) != nil {
					p.closeAll()
					return
				}
			}
		}
	}()

	var readErr error
	for {
		_ = conn.SetReadDeadline(time.Now().Add(3 * EventsHeartbeat))
		msg, err := tc.recv()
		if err != nil {
			readErr = err
			break
		}
		switch msg.Type {
		case "event":
			var ev NodeEvent
			if json.Unmarshal(msg.Event, &ev) == nil && h.onEvent != nil {
				h.onEvent(m, ev)
			}
		case "ping":
			_ = tc.send(tunnelMsg{Type: "pong", ID: msg.ID})
		case "pong":
			// Keeps read deadline refreshed.
		case "cmd_out", "cmd_done", "http_resp":
			p.deliver(msg)
		}
	}

	p.closeAll()
	h.mu.Lock()
	stillCurrent := h.peers[m.Name] == p
	if stillCurrent {
		delete(h.peers, m.Name)
	}
	h.mu.Unlock()

	if stillCurrent && h.onState != nil {
		why := "disconnected"
		if !errors.Is(readErr, io.EOF) && !errors.Is(readErr, net.ErrClosed) {
			why = readErr.Error()
		}
		h.onState(m, false, why)
	}
}

// Exec runs `hagos <args...>` on tunneled machine name, streaming stdout and
// stderr as they arrive.
func (h *TunnelHub) Exec(ctx context.Context, name string, args []string, env map[string]string, stdin []byte, stdout, stderr io.Writer) (int, error) {
	p, err := h.peer(name)
	if err != nil {
		return -1, err
	}
	id := h.nextID("cmd")
	w, err := p.register(id)
	if err != nil {
		return -1, err
	}
	defer p.unregister(id)

	if err := p.tc.send(tunnelMsg{
		Type:  "cmd",
		ID:    id,
		Args:  args,
		Env:   env,
		Stdin: stdin,
	}); err != nil {
		return -1, fmt.Errorf("cannot reach %s: %w", name, err)
	}

	for {
		msg, ok, err := w.pop(ctx, p.done)
		if err != nil {
			_ = p.tc.send(tunnelMsg{Type: "cmd_cancel", ID: id})
			return -1, err
		}
		if !ok {
			return -1, fmt.Errorf("%s disconnected while running command", name)
		}
		switch msg.Type {
		case "cmd_out":
			if len(msg.Stdout) > 0 && stdout != nil {
				_, _ = stdout.Write(msg.Stdout)
			}
			if len(msg.Stderr) > 0 && stderr != nil {
				_, _ = stderr.Write(msg.Stderr)
			}
		case "cmd_done":
			if msg.Err != "" {
				return msg.ExitCode, errors.New(msg.Err)
			}
			return msg.ExitCode, nil
		}
	}
}

// RoundTrip forwards one node API HTTP request over the tunnel to machine name.
func (h *TunnelHub) RoundTrip(ctx context.Context, name, method, path string, headers http.Header, body []byte) (int, http.Header, []byte, error) {
	p, err := h.peer(name)
	if err != nil {
		return 0, nil, nil, err
	}
	id := h.nextID("http")
	w, err := p.register(id)
	if err != nil {
		return 0, nil, nil, err
	}
	defer p.unregister(id)

	hdr := map[string][]string{}
	maps.Copy(hdr, headers)
	if err := p.tc.send(tunnelMsg{
		Type:    "http_req",
		ID:      id,
		Method:  method,
		Path:    path,
		Headers: hdr,
		Body:    body,
	}); err != nil {
		return 0, nil, nil, fmt.Errorf("cannot reach %s: %w", name, err)
	}

	msg, ok, err := w.pop(ctx, p.done)
	if err != nil {
		return 0, nil, nil, err
	}
	if !ok {
		return 0, nil, nil, fmt.Errorf("%s disconnected", name)
	}
	if msg.Err != "" {
		return 0, nil, nil, errors.New(msg.Err)
	}
	rh := http.Header{}
	maps.Copy(rh, msg.Headers)
	return msg.Status, rh, msg.Body, nil
}

// --- Machine (client) side ---

// TunnelClientDeps are the local capabilities a tunneled machine exposes to its hub.
type TunnelClientDeps struct {
	// Events streams NodeEvent JSON lines until ctx ends or emit returns an error.
	Events func(ctx context.Context, emit func(line []byte) error) error
	// Exec runs a hagos command locally on this machine, streaming stdout/stderr.
	Exec func(ctx context.Context, args []string, env map[string]string, stdin []byte, stdout, stderr io.Writer) (int, error)
	// APIHandler serves local node API endpoints (/v1/info, /v1/list, /v1/claim, /v1/attach, /v1/phone/...).
	APIHandler http.Handler
}

// HubBaseURL parses a hub address into scheme ("http" or "https"), host:port,
// and base URL ("http://..." or "https://...").
func HubBaseURL(addr string) (scheme, hostPort, base string, err error) {
	s := strings.TrimSuffix(strings.TrimSpace(addr), "/")
	if s == "" || strings.ContainsAny(s, " \t") {
		return "", "", "", fmt.Errorf("%q is not a hub address", addr)
	}
	scheme = "http"
	defaultPort := strconv.Itoa(APIPort)
	switch {
	case strings.HasPrefix(s, "https://"):
		scheme = "https"
		defaultPort = "443"
		s = strings.TrimPrefix(s, "https://")
	case strings.HasPrefix(s, "http://"):
		s = strings.TrimPrefix(s, "http://")
	}
	if strings.Contains(s, "/") {
		return "", "", "", fmt.Errorf("%q is not a hub address (give host or host:port)", addr)
	}
	host := s
	port := defaultPort
	if h, p, splitErr := net.SplitHostPort(s); splitErr == nil {
		host, port = h, p
	} else {
		host = strings.Trim(s, "[]")
	}
	if host == "" {
		return "", "", "", fmt.Errorf("%q is not a hub address", addr)
	}
	hostPort = net.JoinHostPort(host, port)
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		base = scheme + "://" + host
	} else {
		base = scheme + "://" + hostPort
	}
	return scheme, hostPort, base, nil
}

// DialTunnel opens and upgrades one tunnel connection to hub.
func DialTunnel(ctx context.Context, hub Hub) (*tunnelConn, error) {
	scheme, hostPort, base, err := HubBaseURL(hub.Addr)
	if err != nil {
		return nil, err
	}
	conn, err := dialTailnet(ctx, &net.Dialer{Timeout: 10 * time.Second}, hostPort)
	if err != nil {
		return nil, fmt.Errorf("connect to hub %s: %w", hub.Addr, err)
	}
	if scheme == "https" {
		host, _, _ := net.SplitHostPort(hostPort)
		tc := tls.Client(conn, &tls.Config{ServerName: host})
		hctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := tc.HandshakeContext(hctx)
		cancel()
		if err != nil {
			conn.Close()
			return nil, fmt.Errorf("connect to hub %s: %w", hub.Addr, err)
		}
		conn = tc
	}

	u, err := url.Parse(base + tunnelPath)
	if err != nil {
		conn.Close()
		return nil, err
	}
	req := &http.Request{
		Method: http.MethodGet,
		URL:    u,
		Host:   u.Host,
		Header: http.Header{
			"Connection":   {"Upgrade"},
			"Upgrade":      {tunnelUpgrade},
			ProtocolHeader: {strconv.Itoa(ProtocolVersion)},
			"User-Agent":   {"hagos-tunnel"},
		},
	}
	if hub.Token != "" {
		req.Header.Set("Authorization", "Bearer "+hub.Token)
	}

	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	}
	if err := req.Write(conn); err != nil {
		conn.Close()
		return nil, fmt.Errorf("tunnel handshake to %s: %w", hub.Addr, err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("tunnel handshake from %s: %w", hub.Addr, err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		conn.Close()
		return nil, fmt.Errorf("hub %s refused tunnel (%s): %s", hub.Addr, resp.Status, config.FirstNonEmpty(strings.TrimSpace(string(body)), resp.Status))
	}
	_ = conn.SetDeadline(time.Time{})
	return &tunnelConn{conn: conn, br: br}, nil
}

// ServeTunnelConn runs the machine side of an established tunnel connection
// until ctx ends or the connection drops.
func ServeTunnelConn(ctx context.Context, tc *tunnelConn, deps TunnelClientDeps) error {
	connCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	var cmdMu sync.Mutex
	cmdCancels := map[string]context.CancelFunc{}

	// Close the connection when connCtx ends so tc.recv unblocks.
	go func() {
		<-connCtx.Done()
		_ = tc.close()
	}()

	// Stream events up the tunnel.
	if deps.Events != nil {
		wg.Go(func() {
			err := deps.Events(connCtx, func(line []byte) error {
				return tc.send(tunnelMsg{
					Type:  "event",
					Event: json.RawMessage(bytes.TrimSpace(line)),
				})
			})
			if err != nil {
				cancel()
			}
		})
	}

	// Read commands and HTTP requests from the hub. The hub pings every
	// EventsHeartbeat, so 3*EventsHeartbeat detects a dead hub or NAT drop.
	var readErr error
	for {
		_ = tc.conn.SetReadDeadline(time.Now().Add(3 * EventsHeartbeat))
		msg, err := tc.recv()
		if err != nil {
			readErr = err
			break
		}
		switch msg.Type {
		case "ping":
			_ = tc.send(tunnelMsg{Type: "pong", ID: msg.ID})
		case "pong":
		case "cmd":
			if deps.Exec == nil {
				_ = tc.send(tunnelMsg{Type: "cmd_done", ID: msg.ID, ExitCode: 1, Err: "commands not enabled on this node"})
				continue
			}
			cmdCtx, cmdCancel := context.WithCancel(connCtx)
			cmdMu.Lock()
			cmdCancels[msg.ID] = cmdCancel
			cmdMu.Unlock()
			wg.Go(func() {
				defer func() {
					cmdCancel()
					cmdMu.Lock()
					delete(cmdCancels, msg.ID)
					cmdMu.Unlock()
				}()
				stdout := &tunnelChunkWriter{tc: tc, id: msg.ID, stderr: false}
				stderr := &tunnelChunkWriter{tc: tc, id: msg.ID, stderr: true}
				code, err := deps.Exec(cmdCtx, msg.Args, msg.Env, msg.Stdin, stdout, stderr)
				done := tunnelMsg{Type: "cmd_done", ID: msg.ID, ExitCode: code}
				if err != nil {
					done.Err = err.Error()
				}
				_ = tc.send(done)
			})
		case "cmd_cancel":
			cmdMu.Lock()
			if c := cmdCancels[msg.ID]; c != nil {
				c()
			}
			cmdMu.Unlock()
		case "http_req":
			wg.Go(func() {
				resp := serveTunnelHTTP(connCtx, deps.APIHandler, msg)
				_ = tc.send(resp)
			})
		}
	}

	cancel()
	wg.Wait()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return readErr
}

type tunnelChunkWriter struct {
	tc     *tunnelConn
	id     string
	stderr bool
}

func (w *tunnelChunkWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	msg := tunnelMsg{Type: "cmd_out", ID: w.id}
	if w.stderr {
		msg.Stderr = bytes.Clone(p)
	} else {
		msg.Stdout = bytes.Clone(p)
	}
	if err := w.tc.send(msg); err != nil {
		return 0, err
	}
	return len(p), nil
}

type memResponseWriter struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (w *memResponseWriter) Header() http.Header { return w.header }
func (w *memResponseWriter) WriteHeader(code int) {
	if w.code == 0 {
		w.code = code
	}
}
func (w *memResponseWriter) Write(p []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return w.body.Write(p)
}
func (w *memResponseWriter) Flush() {}

func serveTunnelHTTP(ctx context.Context, handler http.Handler, msg tunnelMsg) tunnelMsg {
	if handler == nil {
		return tunnelMsg{Type: "http_resp", ID: msg.ID, Status: http.StatusNotFound, Body: []byte("no API handler\n")}
	}
	req, err := http.NewRequestWithContext(ctx, msg.Method, "http://tunnel"+msg.Path, bytes.NewReader(msg.Body))
	if err != nil {
		return tunnelMsg{Type: "http_resp", ID: msg.ID, Err: err.Error()}
	}
	maps.Copy(req.Header, msg.Headers)
	rec := &memResponseWriter{header: http.Header{}}
	handler.ServeHTTP(rec, req)
	status := rec.code
	if status == 0 {
		status = http.StatusOK
	}
	hdr := map[string][]string{}
	maps.Copy(hdr, rec.header)
	return tunnelMsg{
		Type:    "http_resp",
		ID:      msg.ID,
		Status:  status,
		Headers: hdr,
		Body:    rec.body.Bytes(),
	}
}

// RunTunnel keeps an outbound tunnel open to hub with exponential backoff
// until ctx ends.
func RunTunnel(ctx context.Context, hub Hub, deps TunnelClientDeps) {
	backoff := time.Second
	lastErr := ""
	for ctx.Err() == nil {
		start := time.Now()
		tc, err := DialTunnel(ctx, hub)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if err.Error() != lastErr {
				fmt.Printf("%s  tunnel to %s: %v\n", time.Now().Format("15:04:05"), config.FirstNonEmpty(hub.Name, hub.Addr), err)
				lastErr = err.Error()
			}
		} else {
			lastErr = ""
			fmt.Printf("%s  tunnel connected to %s\n", time.Now().Format("15:04:05"), config.FirstNonEmpty(hub.Name, hub.Addr))
			err = ServeTunnelConn(ctx, tc, deps)
			if ctx.Err() != nil {
				return
			}
			if time.Since(start) > 10*time.Second {
				backoff = time.Second
			}
			fmt.Printf("%s  tunnel to %s dropped: %v\n", time.Now().Format("15:04:05"), config.FirstNonEmpty(hub.Name, hub.Addr), err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

// --- Hub CLI -> watch.sock -> TunnelHub ---

type viewExecRequest struct {
	Args  []string          `json:"args"`
	Env   map[string]string `json:"env,omitempty"`
	Stdin []byte            `json:"stdin,omitempty"`
}

type viewExecChunk struct {
	Stdout   []byte `json:"stdout,omitempty"`
	Stderr   []byte `json:"stderr,omitempty"`
	Done     bool   `json:"done,omitempty"`
	ExitCode int    `json:"exit_code,omitempty"`
	Err      string `json:"err,omitempty"`
}

func watchSockClient(timeout time.Duration) *http.Client {
	path := ViewSocket()
	return &http.Client{
		Timeout:       timeout,
		CheckRedirect: stopRedirect,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", path)
			},
		},
	}
}

// tunnelExec runs `hagos <args...>` on tunneled machine m via the hub's watch
// service Unix socket.
func (m Machine) tunnelExec(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, args []string) (int, error) {
	var inBytes []byte
	if stdin != nil {
		var err error
		inBytes, err = io.ReadAll(io.LimitReader(stdin, MaxAttachBody))
		if err != nil {
			return -1, err
		}
	}
	env := map[string]string{
		"HAGOS_PROTOCOL":      strconv.Itoa(ProtocolVersion),
		"HAGOS_MACHINE":       m.Name,
		"HAGOS_BRANCH_PREFIX": config.UserPrefix(),
	}
	if m.Session != "" && m.Session != "default" {
		env["HAGOS_HERDR_SESSION"] = m.Session
	}
	payload, err := json.Marshal(viewExecRequest{Args: args, Env: env, Stdin: inBytes})
	if err != nil {
		return -1, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://watch/v1/tunnel/"+url.PathEscape(m.Name)+"/exec", bytes.NewReader(payload))
	if err != nil {
		return -1, err
	}
	req.Header.Set("Content-Type", "application/json")
	client := watchSockClient(0) // ctx controls timeout
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return -1, fmt.Errorf("cannot reach %s: the hub's watch service does not answer (start it with hagos watch)", m.Name)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return -1, fmt.Errorf("%s: %s", m.Name, apiError(resp))
	}
	br := bufio.NewReader(resp.Body)
	for {
		line, err := readLineLimited(br, maxTunnelFrame)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return -1, fmt.Errorf("%s: tunnel stream ended unexpectedly", m.Name)
			}
			return -1, err
		}
		if len(line) == 0 {
			continue
		}
		var chunk viewExecChunk
		if err := json.Unmarshal(line, &chunk); err != nil {
			return -1, err
		}
		if len(chunk.Stdout) > 0 && stdout != nil {
			_, _ = stdout.Write(chunk.Stdout)
		}
		if len(chunk.Stderr) > 0 && stderr != nil {
			_, _ = stderr.Write(chunk.Stderr)
		}
		if chunk.Done {
			if chunk.Err != "" {
				return chunk.ExitCode, errors.New(chunk.Err)
			}
			return chunk.ExitCode, nil
		}
	}
}

// tunnelAPI forwards a node API request to tunneled machine m via watch.sock.
func (m Machine) tunnelAPI(ctx context.Context, method, path string, body io.Reader, header http.Header) (*http.Response, error) {
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://watch/v1/tunnel/"+url.PathEscape(m.Name)+"/api"+path, body)
	if err != nil {
		return nil, err
	}
	maps.Copy(req.Header, header)
	req.Header.Set(ProtocolHeader, strconv.Itoa(ProtocolVersion))
	client := watchSockClient(0)
	resp, err := client.Do(req)
	if err != nil {
		client.CloseIdleConnections()
		return nil, fmt.Errorf("cannot reach %s: the hub's watch service does not answer (start it with hagos watch)", m.Name)
	}
	return resp, nil
}
