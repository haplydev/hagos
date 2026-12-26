package proxy

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// The watch service serves each worktree's app on a local name:
// http://eng-123.myapp.local -> localhost:<web_port of that worktree>.
//
//   - Names: one `dns-sd -lo -P` process per name publishes it through
//     mDNS on the local-only interface, so macOS resolves it to 127.0.0.1
//     without /etc/hosts or sudo, and nothing is announced on the network.
//   - Port 80: macOS lets normal users listen on low ports only on the
//     wildcard address, so the proxy refuses anything not from this machine.

const mdnsServicePrefix = "hagos-"

// Route is one local name: a worktree's app, or (Index) the list of all
// worktrees of a repo on <repo>.local.
type Route struct {
	Host, Name, Repo string
	Path             string
	Port             int
	Index            bool
	Agent            string // agent status, "" when no agent runs
	Localhost        bool   // send Host: localhost:<port> (proxy_localhost)
	HTTPS            bool   // the repo has https = true: send http to https
	HTTPSPort        int
	Machine          string                                                // the app runs on another machine ("" when local)
	DialRemote       func(ctx context.Context, port int) (net.Conn, error) // dials Machine when Machine != ""
	Shared           bool                                                  // reached through tailscale serve (hagos share)
	Pick             bool                                                  // a worktree, not the main checkout: its pages get the element picker (pick.go)
	Variants         bool                                                  // variants.<repo>.local: the page of the repo's hagos variants (Router.Variants)
}

// Router serves local HTTP/HTTPS reverse-proxy requests and manages mDNS
// announcements for active routes.
type Router struct {
	// BranchOf returns the checked-out git branch of a local directory for
	// the index page table. Optional.
	BranchOf func(dir string) string
	// Pick takes the notes from the element picker. nil: no picker.
	Pick PickFunc
	// Variants serves the page of a repo's hagos variants, on a route
	// with Variants. nil: no such page.
	Variants func(w http.ResponseWriter, req *http.Request, rt Route)
	// Owner is the Tailscale login of this Mac's user: on a share, only
	// that user gets the picker. nil or "": nobody on a share.
	Owner func() string

	pickTokenOnce sync.Once
	pickTokenVal  string

	usedMu sync.Mutex
	used   map[string]*use // by the worktree's canonical path, see Used

	mu           sync.RWMutex
	routes       map[string]Route
	shares       map[string]Route // by tailnet host:port, see SharedRoutes
	mdns         map[string][]*publisher
	transportsMu sync.Mutex
	transports   map[string]*http.Transport // reused SSH tunnel transports by machine name
}

// publisher is one dns-sd process announcing a name.
type publisher struct {
	cmd  *exec.Cmd
	done chan struct{} // closed when it exits
}

func (p *publisher) exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// NewRouter creates a Router and cleans up any leftover dns-sd processes from
// a previous watcher that exited abruptly.
func NewRouter() *Router {
	// dns-sd processes left over from a watcher that was killed hard.
	_ = exec.Command("pkill", "-f", "dns-sd -lo -P "+mdnsServicePrefix).Run()
	return &Router{
		routes:     map[string]Route{},
		mdns:       map[string][]*publisher{},
		transports: map[string]*http.Transport{},
	}
}

// NewStaticRouter creates a Router with pre-populated routes and no mDNS side
// effects (useful for tests).
func NewStaticRouter(routes, shares map[string]Route) *Router {
	return &Router{
		routes:     routes,
		shares:     shares,
		mdns:       map[string][]*publisher{},
		transports: map[string]*http.Transport{},
	}
}

// publish announces host on this machine only. Both an IPv4 and an IPv6
// record are needed: with only one, lookups wait 5s for the other to time out.
func publish(host string) []*publisher {
	var ps []*publisher
	for _, ip := range []string{"127.0.0.1", "::1"} {
		cmd := exec.Command("dns-sd", "-lo", "-P", mdnsServicePrefix+host, "_http._tcp", "local", "80", host, ip)
		if err := cmd.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "publish %s: %v\n", host, err)
			continue
		}
		p := &publisher{cmd: cmd, done: make(chan struct{})}
		go func() {
			_ = cmd.Wait()
			close(p.done)
		}()
		ps = append(ps, p)
	}
	return ps
}

func unpublish(ps []*publisher) {
	for _, p := range ps {
		_ = p.cmd.Process.Kill()
	}
}

// SharedRoutes are the shared apps tailscale serve sends through this
// proxy: those that only accept localhost (tailscale serve keeps the
// tailnet name in Host and cannot change it; this proxy can), and
// worktrees shared while the proxy ran, for the element picker (KeepHost:
// the app sees the tailnet name, as with tailscale serve alone). They are
// kept apart from the routes: their names are not published or listed.
//
// A share goes to the port its record (in Hagos' state folder) kept when it
// was shared, not to the port the worktree's env file says now: the env
// file is the worktree's to edit, and must not point a share at another
// program.
//
// It reads the share records, not a file per route: it runs on every
// refresh, and there are seldom any.
func SharedRoutes(routes map[string]Route) map[string]Route {
	shares := map[string]Route{}
	var proxied []config.ShareState
	for _, st := range config.Shares() {
		if st.Proxy && st.Backend != 0 {
			proxied = append(proxied, st)
		}
	}
	if len(proxied) == 0 {
		return shares
	}
	byPath := map[string]Route{}
	for _, rt := range routes {
		if !rt.Index && rt.Machine == "" && rt.Path != "" {
			byPath[config.CanonicalPath(rt.Path)] = rt
		}
	}
	for _, st := range proxied {
		rt, ok := byPath[config.CanonicalPath(st.Path)]
		if !ok && st.KeepHost && st.Key != "" {
			// Only worktrees keep the host. A share must not stop when the
			// worktree's Herdr workspace is closed: tailscale serve sent it
			// straight to the app before.
			rt, ok = Route{Name: filepath.Base(st.Path), Path: st.Path, Pick: true}, true
		}
		u, err := url.Parse(st.URL)
		if !ok || err != nil || u.Host == "" {
			continue
		}
		rt.Host, rt.HTTPS, rt.Shared, rt.Port, rt.Localhost = u.Host, false, true, st.Backend, !st.KeepHost
		if st.Key != "" {
			shares[SharePrefix+st.Key] = rt
		} else {
			shares[strings.ToLower(u.Host)] = rt
		}
	}
	return shares
}

// SharePrefix is the path tailscale serve sends a share to on this proxy,
// with the share's key after it (config.ShareState.Key). Only tailscale
// serve and you know the key, and every request from the tailnet comes with
// it: a caller there cannot reach a local name by setting Host.
const SharePrefix = "/__hagos/share/"

// ShareUpstream is what tailscale serve sends a share with key to.
func ShareUpstream(port int, key string) string {
	return fmt.Sprintf("http://127.0.0.1:%d%s%s", port, SharePrefix, key)
}

// shareKey cuts the share's key off a request's path. ok is false when the
// path is not a share's.
func shareKey(u *url.URL) (key string, rest url.URL, ok bool) {
	after, ok := strings.CutPrefix(u.Path, SharePrefix)
	if !ok {
		return "", url.URL{}, false
	}
	key, path, _ := strings.Cut(after, "/")
	rest = *u
	rest.Path = "/" + path
	if u.RawPath != "" {
		if raw, found := strings.CutPrefix(u.RawPath, SharePrefix+key); found && strings.HasPrefix(raw, "/") {
			rest.RawPath = raw
		} else {
			rest.RawPath = ""
		}
	}
	return key, rest, true
}

// use is who has the app of a worktree open through this proxy.
type use struct {
	open int       // requests that run now, also websockets of open pages
	last time.Time // when the last one started or ended
}

// Used tells how many requests to the app of the worktree at path run now
// (an open page often keeps a websocket), and when the last one started or
// ended: zero when there was none since the proxy started. Requests that do
// not go through this proxy (http://localhost:<port>) are not in it.
func (r *Router) Used(path string) (open int, last time.Time) {
	r.usedMu.Lock()
	defer r.usedMu.Unlock()
	if u := r.used[config.CanonicalPath(path)]; u != nil {
		return u.open, u.last
	}
	return 0, time.Time{}
}

// using counts a request to rt's app until done is called.
func (r *Router) using(rt Route) (done func()) {
	if rt.Path == "" || rt.Machine != "" {
		return func() {}
	}
	path := config.CanonicalPath(rt.Path)
	count := func(n int) {
		r.usedMu.Lock()
		defer r.usedMu.Unlock()
		u := r.used[path]
		if u == nil {
			if r.used == nil {
				r.used = map[string]*use{}
			}
			u = &use{}
			r.used[path] = u
		}
		u.open += n
		u.last = time.Now()
	}
	count(1)
	return func() { count(-1) }
}

// forgetUnused drops the counts of worktrees with no route any more.
func (r *Router) forgetUnused(tables ...map[string]Route) {
	live := map[string]bool{}
	for _, table := range tables {
		for _, rt := range table {
			if rt.Path != "" {
				live[config.CanonicalPath(rt.Path)] = true
			}
		}
	}
	r.usedMu.Lock()
	defer r.usedMu.Unlock()
	maps.DeleteFunc(r.used, func(path string, u *use) bool { return u.open == 0 && !live[path] })
}

// Update replaces the route table and starts/stops name publishing to match.
func (r *Router) Update(routes map[string]Route) {
	shares := SharedRoutes(routes)
	r.forgetUnused(routes, shares)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.routes = routes
	r.shares = shares
	for host, ps := range r.mdns {
		// Gone, or a dns-sd that died (killed from outside): publish again.
		if _, ok := routes[host]; !ok || slices.ContainsFunc(ps, (*publisher).exited) {
			unpublish(ps)
			delete(r.mdns, host)
		}
	}
	for host := range routes {
		if _, ok := r.mdns[host]; !ok && runtime.GOOS == "darwin" {
			r.mdns[host] = publish(host)
		}
	}
}

// Stop terminates all active mDNS publisher processes.
func (r *Router) Stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ps := range r.mdns {
		unpublish(ps)
	}
	r.mdns = map[string][]*publisher{}
}

// Lookup looks up a route by lowercase host name.
func (r *Router) Lookup(host string) (Route, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	rt, ok := r.routes[host]
	return rt, ok
}

// List returns all routes sorted by Host.
func (r *Router) List() []Route {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []Route
	for _, rt := range r.routes {
		out = append(out, rt)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out
}

func (r *Router) remoteTransport(rt Route) *http.Transport {
	r.transportsMu.Lock()
	defer r.transportsMu.Unlock()
	if r.transports == nil {
		r.transports = map[string]*http.Transport{}
	}
	if t, ok := r.transports[rt.Machine]; ok {
		return t
	}
	dial := rt.DialRemote
	t := &http.Transport{
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			if dial == nil {
				return nil, fmt.Errorf("no remote dialer for %s", rt.Machine)
			}
			_, p, _ := net.SplitHostPort(addr)
			port, _ := strconv.Atoi(p)
			return dial(ctx, port)
		},
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
	}
	r.transports[rt.Machine] = t
	return t
}

func (r *Router) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if ip, _, err := net.SplitHostPort(req.RemoteAddr); err != nil || !net.ParseIP(ip).IsLoopback() {
		http.Error(w, "Hagos only serves this machine", http.StatusForbidden)
		return
	}
	host := strings.ToLower(req.Host)
	if key, rest, isShare := shareKey(req.URL); isShare {
		r.mu.RLock()
		rt, ok := r.shares[SharePrefix+key]
		r.mu.RUnlock()
		if !ok || key == "" {
			// From the tailnet: no list of the worktrees here. The header
			// tells hagos share that this is not the app's own 404.
			w.Header().Set(ProxyHeader, "1")
			http.NotFound(w, req)
			return
		}
		req = req.Clone(req.Context())
		req.URL = &rest
		r.serveApp(w, req, rt)
		return
	}
	r.mu.RLock()
	rt, ok := r.shares[host] // a share from an older Hagos: by the tailnet name, with its port
	r.mu.RUnlock()
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if !ok {
		rt, ok = r.Lookup(host)
	}
	if ok && rt.HTTPS && req.TLS == nil {
		// 307: browsers do not remember it, so turning https off works at once.
		target := "https://" + host
		if rt.HTTPSPort != 443 && rt.HTTPSPort != 0 {
			target += ":" + strconv.Itoa(rt.HTTPSPort)
		}
		http.Redirect(w, req, target+req.URL.RequestURI(), http.StatusTemporaryRedirect)
		return
	}
	if !ok {
		page(w, http.StatusNotFound, "No worktree called "+host, r.table("", scheme(req)))
		return
	}
	if rt.Index {
		page(w, http.StatusOK, rt.Repo+" worktrees", r.table(rt.Repo, scheme(req)))
		return
	}
	if rt.Variants {
		if r.Variants == nil {
			page(w, http.StatusNotFound, "No variants here", "")
			return
		}
		w.Header().Set(ProxyHeader, "1")
		r.Variants(w, req, rt)
		return
	}
	r.serveApp(w, req, rt)
}

// serveApp sends req to rt's app, or answers the picker's own paths.
func (r *Router) serveApp(w http.ResponseWriter, req *http.Request, rt Route) {
	// picks may ask tailscale who calls (Owner): only for a page load or the
	// picker's own paths, not for every script and picture.
	ownPath := r.Pick != nil && rt.Pick && strings.HasPrefix(req.URL.Path, PickPrefix)
	if ownPath && r.servePick(w, req, rt, r.picks(rt, req)) {
		return
	}
	defer r.using(rt)()
	inject := injects(req) && r.picks(rt, req)
	// localhost, not 127.0.0.1: Node dev servers (Vite) often listen on ::1 only.
	target := &url.URL{Scheme: "http", Host: "localhost:" + strconv.Itoa(rt.Port)}
	where := ""
	var transport http.RoundTripper
	if rt.Machine != "" {
		where = "@" + rt.Machine
		transport = r.remoteTransport(rt)
	}
	rp := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = pr.In.Host // the app sees its own name (CSRF, links)
			if rt.Localhost {
				// For apps that only accept localhost (Storybook's host check).
				pr.Out.Host = "localhost:" + strconv.Itoa(rt.Port)
			}
			pr.SetXForwarded()
			if rt.Shared {
				pr.Out.Header.Set("X-Forwarded-Proto", "https") // tailscale serve ends the TLS
			}
			if inject {
				// With no Accept-Encoding, Go's transport asks for gzip itself and
				// unpacks it, so the page comes plain and the script can go in.
				pr.Out.Header.Del("Accept-Encoding")
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			if host, ok := hostBlocked(resp); ok {
				body := fmt.Sprintf(`<p>The dev server of %s refuses the name <code>%s</code>: Vite 6 and newer only answer names they know.</p>
<p>Add it in <code>vite.config</code>, for every worktree at once:</p>
<pre>server: { allowedHosts: [".hagos.local"] }</pre>
<p>Or set <code>proxy_localhost = true</code> in the repo's <code>hagos.toml</code>: the proxy then sends <code>localhost</code> as the name.</p>`,
					html.EscapeString(rt.Name+where), html.EscapeString(host))
				replaceWithPage(resp, http.StatusForbidden, rt.Name+"."+rt.Repo+": the dev server refuses this name", body)
				return nil
			}
			if inject {
				addPickScript(resp, r.pickToken())
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			start := fmt.Sprintf("<pre>hagos dev %s</pre>", html.EscapeString(rt.Name+where))
			if rt.Name == "main" {
				start = "<p>its dev server in the main checkout (" + html.EscapeString(config.Tilde(rt.Path)) + "), the way you usually do.</p>"
			}
			page(w, http.StatusBadGateway, rt.Name+"."+rt.Repo+" is not running",
				fmt.Sprintf("<p>Nothing answers on port %d. Start %s</p><p>This page reloads by itself.</p>", rt.Port, start))
		},
	}
	rp.ServeHTTP(w, req)
}

func scheme(req *http.Request) string {
	if req.TLS != nil {
		return "https"
	}
	return "http"
}

// table lists the worktrees of one repo ("" = all repos) with their state.
func (r *Router) table(repo, scheme string) string {
	var rows []string
	for _, rt := range r.List() {
		if rt.Index || rt.Variants || (repo != "" && rt.Repo != repo) {
			continue
		}
		branch := "-"
		if rt.Machine != "" {
			branch = ""
		} else if r.BranchOf != nil {
			if b := r.BranchOf(rt.Path); b != "" {
				branch = b
			}
		}
		app := `<span class="off">stopped</span> <code>hagos dev ` + html.EscapeString(rt.Name) + `</code>`
		if rt.Machine != "" {
			app = `on ` + html.EscapeString(rt.Machine)
		} else if c, err := net.DialTimeout("tcp", fmt.Sprintf("localhost:%d", rt.Port), 200*time.Millisecond); err == nil {
			c.Close()
			app = `<span class="on">running</span>`
		}
		agent := `<span class="off">no agent</span>`
		if rt.Agent != "" {
			agent = html.EscapeString(rt.Agent)
		}
		rows = append(rows, fmt.Sprintf(`<tr><td><a href="%[6]s://%[1]s">%[1]s</a></td><td>%[2]s</td><td>%[3]s</td><td>%[4]s</td><td>:%[5]d</td></tr>`,
			html.EscapeString(rt.Host), html.EscapeString(branch), agent, app, rt.Port, scheme))
	}
	if len(rows) == 0 {
		return "<p>No worktrees yet. Start one with <code>hagos ENG-123</code>.</p>"
	}
	return `<table><tr><th>Worktree</th><th>Branch</th><th>Agent</th><th>App</th><th>Port</th></tr>` + strings.Join(rows, "") + `</table>`
}

// ProxyHeader is on the proxy's own pages, so hagos share can tell that the
// proxy answers on its port, not another program.
const ProxyHeader = "Hagos-Proxy"

func page(w http.ResponseWriter, status int, title, body string) {
	w.Header().Set(ProxyHeader, "1")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, pageHTML(status, title, body))
}

func pageHTML(status int, title, body string) string {
	refresh := ""
	if status == http.StatusBadGateway {
		refresh = `<meta http-equiv="refresh" content="2">`
	}
	return fmt.Sprintf(`<!doctype html><html><head><meta charset="utf-8">%s<title>%s</title>
<style>body{font-family:system-ui,sans-serif;max-width:56rem;margin:4rem auto;padding:0 1rem;color:#222}pre,code{background:#f3f3f3;padding:.1rem .3rem}pre{padding:.6rem}table{border-collapse:collapse;width:100%%}td,th{text-align:left;padding:.45rem .6rem;border-bottom:1px solid #e5e5e5}.on{color:#1a7f37}.off{color:#888}</style>
</head><body><h1>%s</h1>%s</body></html>`, refresh, html.EscapeString(title), html.EscapeString(title), body)
}

// replaceWithPage makes resp one of the proxy's own pages.
func replaceWithPage(resp *http.Response, status int, title, body string) {
	text := pageHTML(status, title, body)
	_ = resp.Body.Close()
	resp.StatusCode, resp.Status = status, http.StatusText(status)
	resp.Body, resp.ContentLength = io.NopCloser(strings.NewReader(text)), int64(len(text))
	resp.Header.Del("Content-Encoding")
	resp.Header.Set("Content-Type", "text/html; charset=utf-8")
	resp.Header.Set("Content-Length", strconv.Itoa(len(text)))
}

// viteBlocked starts the answer of Vite 6 and newer to a name that is not in
// its server.allowedHosts.
const viteBlocked = `Blocked request. This host ("`

// hostBlocked tells whether resp is a dev server refusing the name it was
// asked by, and which name. It reads only small, plain 403 answers, and
// leaves the body as it was when it is not that.
func hostBlocked(resp *http.Response) (string, bool) {
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get("Content-Encoding") != "" || resp.ContentLength > 4096 {
		return "", false
	}
	head, _ := io.ReadAll(io.LimitReader(resp.Body, 4097))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), resp.Body), resp.Body}
	rest, ok := strings.CutPrefix(string(head), viteBlocked)
	if !ok {
		return "", false
	}
	host, _, _ := strings.Cut(rest, `"`)
	return host, true
}

// Known tells whether the proxy has an app or a repo for a local name, so
// that a certificate is made only for those: one per repo, so another
// worktree of a known repo gets one too, and sees the "no worktree" page.
func (r *Router) Known(name string) bool {
	repo, err := repoLabel(name)
	if err != nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for host := range r.routes {
		if l, err := repoLabel(host); err == nil && l == repo {
			return true
		}
	}
	return false
}

// TLSConfig is the proxy's TLS setup: certificates from ca, only for the
// names it knows.
func (r *Router) TLSConfig(ca *LocalCA) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if !r.Known(hello.ServerName) {
				return nil, fmt.Errorf("no app called %q", hello.ServerName)
			}
			return ca.CertFor(hello.ServerName)
		},
	}
}

// localOnly closes connections from other machines as they come, before a
// TLS handshake or a request is read. macOS lets normal users listen on low
// ports only on the wildcard address, so the proxy listens there, but it
// serves only this machine.
type localOnly struct{ net.Listener }

func (l localOnly) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if a, ok := c.RemoteAddr().(*net.TCPAddr); ok && a.IP.IsLoopback() {
			return c, nil
		}
		_ = c.Close()
	}
}

// ServeTLS listens for HTTPS proxy requests on port. Failure is not fatal.
func (r *Router) ServeTLS(port int, ca *LocalCA) {
	srv := &http.Server{Handler: r, TLSConfig: r.TLSConfig(ca), ReadHeaderTimeout: 10 * time.Second}
	ls, err := ListenAll(port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "https proxy on port %d: %v\n", port, err)
		return
	}
	for _, l := range ls {
		go func() {
			if err := srv.ServeTLS(localOnly{l}, "", ""); err != nil {
				fmt.Fprintf(os.Stderr, "https proxy on port %d: %v\n", port, err)
			}
		}()
	}
}

// Serve listens for HTTP proxy requests on port. Failure is not fatal.
func (r *Router) Serve(port int) {
	srv := &http.Server{Handler: r, ReadHeaderTimeout: 10 * time.Second}
	ls, err := ListenAll(port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "proxy on port %d: %v (local names will not work)\n", port, err)
		return
	}
	for _, l := range ls {
		go func() {
			if err := srv.Serve(localOnly{l}); err != nil {
				fmt.Fprintf(os.Stderr, "proxy on port %d: %v (local names will not work)\n", port, err)
			}
		}()
	}
}

// ListenAll listens on port on all IPv4 and IPv6 addresses. It does not use
// one dual-stack listener: macOS lets that bind even when another process
// (puma-dev, say) holds the IPv4 port, and then 127.0.0.1 reaches the other
// process. A separate IPv4 listener fails instead. IPv6 counts only when the
// port is taken there, not when the machine has no IPv6.
func ListenAll(port int) ([]net.Listener, error) {
	l4, err := net.Listen("tcp4", fmt.Sprintf(":%d", port))
	if err != nil {
		return nil, err
	}
	ls := []net.Listener{l4}
	if l6, err := net.Listen("tcp6", fmt.Sprintf(":%d", port)); err == nil {
		ls = append(ls, l6)
	} else if errors.Is(err, syscall.EADDRINUSE) {
		l4.Close()
		return nil, err
	}
	return ls, nil
}
