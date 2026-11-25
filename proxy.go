package main

import (
	"context"
	"errors"
	"fmt"
	"html"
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
)

// The watch service also serves each worktree's app on a local name:
// http://eng-123.myapp.local -> localhost:<web_port of that worktree>.
//
//   - Names: one `dns-sd -lo -P` process per name publishes it through
//     mDNS on the local-only interface, so macOS resolves it to 127.0.0.1
//     without /etc/hosts or sudo, and nothing is announced on the network.
//   - Port 80: macOS lets normal users listen on low ports only on the
//     wildcard address, so the proxy refuses anything not from this machine.

const mdnsServicePrefix = "agentctl-"

// route is one local name: a worktree's app, or (index) the list of all
// worktrees of a repo on <repo>.local.
type route struct {
	host, name, repo string
	path             string
	port             int
	index            bool
	agent            string // agent status, "" when no agent runs
	localhost        bool   // send Host: localhost:<port> (proxy_localhost)
	https            bool   // the repo has https = true: send http to https
	httpsPort        int
	machine          Machine // the app runs on another machine (Name != "")
	shared           bool    // reached through tailscale serve (agentctl share)
}

type router struct {
	mu     sync.RWMutex
	routes map[string]route
	shares map[string]route // by tailnet host:port, see sharedRoutes
	mdns   map[string][]*publisher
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

func newRouter() *router {
	// dns-sd processes left over from a watcher that was killed hard.
	_ = exec.Command("pkill", "-f", "dns-sd -lo -P "+mdnsServicePrefix).Run()
	return &router{routes: map[string]route{}, mdns: map[string][]*publisher{}}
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

// sharedRoutes are the shared apps that only accept localhost. tailscale
// serve keeps the tailnet name in Host and cannot change it, so agentctl
// share sends these apps through this proxy, which can. They are kept apart
// from the routes: their names are not published or listed.
func sharedRoutes(routes map[string]route) map[string]route {
	shares := map[string]route{}
	for _, rt := range routes {
		if !rt.localhost || rt.index || rt.machine.Name != "" {
			continue
		}
		st, ok := loadShare(rt.path)
		if !ok {
			continue
		}
		u, err := url.Parse(st.URL)
		if err != nil || u.Host == "" {
			continue
		}
		rt.host, rt.https, rt.shared = u.Host, false, true
		shares[strings.ToLower(u.Host)] = rt
	}
	return shares
}

// update replaces the route table and starts/stops name publishing to match.
func (r *router) update(routes map[string]route) {
	shares := sharedRoutes(routes)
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

func (r *router) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, ps := range r.mdns {
		unpublish(ps)
	}
	r.mdns = map[string][]*publisher{}
}

func (r *router) lookup(host string) (route, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	rt, ok := r.routes[host]
	return rt, ok
}

func (r *router) list() []route {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []route
	for _, rt := range r.routes {
		out = append(out, rt)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].host < out[j].host })
	return out
}

func (r *router) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if ip, _, err := net.SplitHostPort(req.RemoteAddr); err != nil || !net.ParseIP(ip).IsLoopback() {
		http.Error(w, "agentctl only serves this machine", http.StatusForbidden)
		return
	}
	host := strings.ToLower(req.Host)
	r.mu.RLock()
	rt, ok := r.shares[host] // the tailnet name keeps its port
	r.mu.RUnlock()
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	if !ok {
		rt, ok = r.lookup(host)
	}
	if ok && rt.https && req.TLS == nil {
		// 307: browsers do not remember it, so turning https off works at once.
		target := "https://" + host
		if rt.httpsPort != 443 && rt.httpsPort != 0 {
			target += ":" + strconv.Itoa(rt.httpsPort)
		}
		http.Redirect(w, req, target+req.URL.RequestURI(), http.StatusTemporaryRedirect)
		return
	}
	if !ok {
		page(w, http.StatusNotFound, "No worktree called "+host, r.table("", scheme(req)))
		return
	}
	if rt.index {
		page(w, http.StatusOK, rt.repo+" worktrees", r.table(rt.repo, scheme(req)))
		return
	}
	// localhost, not 127.0.0.1: Node dev servers (Vite) often listen on ::1 only.
	target := &url.URL{Scheme: "http", Host: "localhost:" + strconv.Itoa(rt.port)}
	where := ""
	var transport http.RoundTripper
	if rt.machine.Name != "" {
		where = "@" + rt.machine.Name
		transport = remoteTransport(rt.machine)
	}
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = pr.In.Host // the app sees its own name (CSRF, links)
			if rt.localhost {
				// For apps that only accept localhost (Storybook's host check).
				pr.Out.Host = "localhost:" + strconv.Itoa(rt.port)
			}
			pr.SetXForwarded()
			if rt.shared {
				pr.Out.Header.Set("X-Forwarded-Proto", "https") // tailscale serve ends the TLS
			}
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			start := fmt.Sprintf("<pre>agentctl dev %s</pre>", html.EscapeString(rt.name+where))
			if rt.name == "main" {
				start = "<p>its dev server in the main checkout (" + html.EscapeString(tilde(rt.path)) + "), the way you usually do.</p>"
			}
			page(w, http.StatusBadGateway, rt.name+"."+rt.repo+" is not running",
				fmt.Sprintf("<p>Nothing answers on port %d. Start %s</p><p>This page reloads by itself.</p>", rt.port, start))
		},
	}
	proxy.ServeHTTP(w, req)
}

// table lists the worktrees of one repo ("" = all repos) with their state.
func scheme(req *http.Request) string {
	if req.TLS != nil {
		return "https"
	}
	return "http"
}

func (r *router) table(repo, scheme string) string {
	var rows []string
	for _, rt := range r.list() {
		if rt.index || (repo != "" && rt.repo != repo) {
			continue
		}
		branch := "-"
		if rt.machine.Name != "" {
			branch = ""
		} else if gr, err := findRepo(rt.path); err == nil && gr.Branch != "" {
			branch = gr.Branch
		}
		app := `<span class="off">stopped</span> <code>agentctl dev ` + html.EscapeString(rt.name) + `</code>`
		if rt.machine.Name != "" {
			app = `on ` + html.EscapeString(rt.machine.Name)
		} else if c, err := net.DialTimeout("tcp", fmt.Sprintf("localhost:%d", rt.port), 200*time.Millisecond); err == nil {
			c.Close()
			app = `<span class="on">running</span>`
		}
		agent := `<span class="off">no agent</span>`
		if rt.agent != "" {
			agent = html.EscapeString(rt.agent)
		}
		rows = append(rows, fmt.Sprintf(`<tr><td><a href="%[6]s://%[1]s">%[1]s</a></td><td>%[2]s</td><td>%[3]s</td><td>%[4]s</td><td>:%[5]d</td></tr>`,
			html.EscapeString(rt.host), html.EscapeString(branch), agent, app, rt.port, scheme))
	}
	if len(rows) == 0 {
		return "<p>No worktrees yet. Start one with <code>agentctl ENG-123</code>.</p>"
	}
	return `<table><tr><th>Worktree</th><th>Branch</th><th>Agent</th><th>App</th><th>Port</th></tr>` + strings.Join(rows, "") + `</table>`
}

func page(w http.ResponseWriter, status int, title, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	refresh := ""
	if status == http.StatusBadGateway {
		refresh = `<meta http-equiv="refresh" content="2">`
	}
	fmt.Fprintf(w, `<!doctype html><html><head><meta charset="utf-8">%s<title>%s</title>
<style>body{font-family:system-ui,sans-serif;max-width:56rem;margin:4rem auto;padding:0 1rem;color:#222}pre,code{background:#f3f3f3;padding:.1rem .3rem}pre{padding:.6rem}table{border-collapse:collapse;width:100%%}td,th{text-align:left;padding:.45rem .6rem;border-bottom:1px solid #e5e5e5}.on{color:#1a7f37}.off{color:#888}</style>
</head><body><h1>%s</h1>%s</body></html>`, refresh, html.EscapeString(title), html.EscapeString(title), body)
}

// serveTLS and serve listen on the proxy ports. Failure is not fatal:
// notifications keep working and the apps stay reachable on localhost:<port>.
func (r *router) serveTLS(port int, ca *localCA) {
	srv := &http.Server{Handler: r, TLSConfig: ca.tlsConfig(), ReadHeaderTimeout: 10 * time.Second}
	ls, err := listenAll(port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "https proxy on port %d: %v\n", port, err)
		return
	}
	for _, l := range ls {
		go func() {
			if err := srv.ServeTLS(l, "", ""); err != nil {
				fmt.Fprintf(os.Stderr, "https proxy on port %d: %v\n", port, err)
			}
		}()
	}
}

func (r *router) serve(port int) {
	srv := &http.Server{Handler: r, ReadHeaderTimeout: 10 * time.Second}
	ls, err := listenAll(port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "proxy on port %d: %v (local names will not work)\n", port, err)
		return
	}
	for _, l := range ls {
		go func() {
			if err := srv.Serve(l); err != nil {
				fmt.Fprintf(os.Stderr, "proxy on port %d: %v (local names will not work)\n", port, err)
			}
		}()
	}
}

// listenAll listens on port on all IPv4 and IPv6 addresses. It does not use
// one dual-stack listener: macOS lets that bind even when another process
// (puma-dev, say) holds the IPv4 port, and then 127.0.0.1 reaches the other
// process. A separate IPv4 listener fails instead. IPv6 counts only when the
// port is taken there, not when the machine has no IPv6.
func listenAll(port int) ([]net.Listener, error) {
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

// discoverRoutes finds the open herdr worktree workspaces whose repo has a
// web_port configured and whose env file sets it.
type routeCache struct {
	global  Config            // home config, to find repos (repos_dirs)
	configs map[string]Config // by checkout
	repos   []knownRepo       // repos with a web_port, for main.<repo>.local
	loaded  time.Time
}

// configFor is the config of a checkout of the repo at root.
func (c *routeCache) configFor(root, checkout string) Config {
	cfg, ok := c.configs[checkout]
	if !ok {
		cfg = (&app{}).cfgFor(&Repo{Primary: root, Checkout: checkout, Name: filepath.Base(root)})
		c.configs[checkout] = cfg
	}
	return cfg
}

func (c *routeCache) routes(wss []Workspace, agents []Agent) map[string]route {
	agentByWS := map[string]string{}
	for _, ag := range agents {
		agentByWS[ag.WorkspaceID] = ag.AgentStatus
	}
	if time.Since(c.loaded) > 30*time.Second {
		c.configs, c.loaded, c.repos = map[string]Config{}, time.Now(), nil
		for _, kr := range knownRepos(c.global) {
			if c.configFor(kr.Path, kr.Path).WebPort != "" {
				c.repos = append(c.repos, kr)
			}
		}
	}
	routes := map[string]route{}

	// main.<repo>.local: the main checkout, on the port it uses (its env
	// file, else the configured base port, which is what main runs on).
	for _, kr := range c.repos {
		cfg := c.configFor(kr.Path, kr.Path)
		port, err := strconv.Atoi(readEnv(filepath.Join(kr.Path, cfg.EnvFile))[cfg.WebPort])
		if err != nil {
			if port = cfg.Ports[cfg.WebPort]; port == 0 {
				continue
			}
		}
		repo := filepath.Base(kr.Path)
		host := mainHostName(repo)
		routes[host] = route{host: host, name: "main", repo: repo, path: kr.Path, port: port, localhost: cfg.ProxyLocalhost,
			https: cfg.HTTPS, httpsPort: cfg.HTTPSPort}
		index := slugify(repo, 30) + ".local"
		routes[index] = route{host: index, repo: repo, index: true, https: cfg.HTTPS, httpsPort: cfg.HTTPSPort}
	}

	for _, w := range wss {
		if w.Worktree == nil || !w.Worktree.IsLinked {
			continue
		}
		root := w.Worktree.RepoRoot
		path := w.Worktree.CheckoutPath
		cfg := c.configFor(root, path)
		if cfg.WebPort == "" {
			continue
		}
		port, err := strconv.Atoi(readEnv(filepath.Join(path, cfg.EnvFile))[cfg.WebPort])
		if err != nil {
			continue
		}
		repo := filepath.Base(root)
		host := hostName(repo, path)
		if _, taken := routes[host]; taken {
			continue // a worktree named "main" does not replace the main checkout
		}
		routes[host] = route{host: host, name: filepath.Base(path), repo: repo, path: path, port: port,
			agent: agentByWS[w.WorkspaceID], localhost: cfg.ProxyLocalhost, https: cfg.HTTPS, httpsPort: cfg.HTTPSPort}
		index := slugify(repo, 30) + ".local"
		routes[index] = route{host: index, repo: repo, index: true, https: cfg.HTTPS, httpsPort: cfg.HTTPSPort}
	}
	return routes
}

// remoteTransports reuse connections per machine: one ssh -W stream can
// carry many requests.
var (
	remoteTransportsMu sync.Mutex
	remoteTransports   = map[string]*http.Transport{}
)

func remoteTransport(m Machine) *http.Transport {
	remoteTransportsMu.Lock()
	defer remoteTransportsMu.Unlock()
	if t, ok := remoteTransports[m.Name]; ok {
		return t
	}
	t := &http.Transport{
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			_, p, _ := net.SplitHostPort(addr)
			port, _ := strconv.Atoi(p)
			return dialSSH(ctx, m, port)
		},
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
	}
	remoteTransports[m.Name] = t
	return t
}

// watchServiceRunning tells whether some `agentctl watch` holds the lock.
func watchServiceRunning() bool {
	unlock, err := watchLock()
	if err != nil {
		return true
	}
	unlock()
	return false
}
