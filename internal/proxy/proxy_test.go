package proxy

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// Another process on the IPv4 port (puma-dev on 80) must make the proxy
// fail, not leave it on IPv6 only while 127.0.0.1 reaches the other process.
func TestListenAllIPv4Taken(t *testing.T) {
	other, err := net.Listen("tcp4", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	port := other.Addr().(*net.TCPAddr).Port
	if ls, err := ListenAll(port); err == nil {
		for _, l := range ls {
			l.Close()
		}
		t.Fatalf("ListenAll(%d) succeeded with the IPv4 port taken", port)
	}
	other.Close()
	ls, err := ListenAll(port)
	if err != nil {
		t.Fatalf("ListenAll(%d) on a free port: %v", port, err)
	}
	for _, l := range ls {
		l.Close()
	}
}

// Vite on Node 17+ listens on localhost, which macOS resolves to ::1, so
// the app answers on ::1 only. The proxy and the index page must find it.
func TestProxyIPv6App(t *testing.T) {
	l, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skip("no IPv6 loopback:", err)
	}
	app := &httptest.Server{Listener: l, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "ipv6 app")
	})}}
	app.Start()
	defer app.Close()
	port := l.Addr().(*net.TCPAddr).Port

	r := NewStaticRouter(map[string]Route{
		"eng-1.myapp.local": {Host: "eng-1.myapp.local", Name: "eng-1", Repo: "myapp", Port: port},
		"myapp.local":       {Host: "myapp.local", Repo: "myapp", Index: true},
	}, nil)
	do := func(host string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "http://"+host+"/", nil)
		req.RemoteAddr = "127.0.0.1:5000"
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	if rec := do("eng-1.myapp.local"); rec.Code != 200 || rec.Body.String() != "ipv6 app" {
		t.Errorf("proxied: %d %q", rec.Code, rec.Body.String())
	}
	if body := do("myapp.local").Body.String(); !strings.Contains(body, `class="on">running`) {
		t.Errorf("index page does not show the app running:\n%s", body)
	}
}

func TestProxy(t *testing.T) {
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "host=%s", r.Host)
	}))
	defer app.Close()
	port, _ := strconv.Atoi(app.URL[strings.LastIndex(app.URL, ":")+1:])

	r := NewStaticRouter(map[string]Route{
		"eng-1.myapp.local": {Host: "eng-1.myapp.local", Name: "eng-1", Port: port},
		"eng-2.myapp.local": {Host: "eng-2.myapp.local", Name: "eng-2", Port: 1},
	}, nil)
	do := func(host, remote string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "http://"+host+"/x", nil)
		req.RemoteAddr = remote
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	if rec := do("eng-1.myapp.local", "127.0.0.1:5000"); rec.Code != 200 || rec.Body.String() != "host=eng-1.myapp.local" {
		t.Errorf("proxied: %d %q", rec.Code, rec.Body.String())
	}
	r.routes["sb-1.lib.local"] = Route{Host: "sb-1.lib.local", Name: "sb-1", Port: port, Localhost: true}
	if rec := do("sb-1.lib.local", "127.0.0.1:5000"); rec.Body.String() != "host=localhost:"+strconv.Itoa(port) {
		t.Errorf("proxy_localhost: %q", rec.Body.String())
	}
	if rec := do("eng-1.myapp.local", "192.168.1.20:5000"); rec.Code != http.StatusForbidden {
		t.Errorf("remote client: got %d, want 403", rec.Code)
	}
	if rec := do("eng-2.myapp.local", "127.0.0.1:5000"); rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "hagos dev eng-2") {
		t.Errorf("not running: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do("nope.myapp.local", "[::1]:5000"); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "eng-1.myapp.local") {
		t.Errorf("unknown host: %d", rec.Code)
	}
	r.routes["myapp.local"] = Route{Host: "myapp.local", Repo: "myapp", Index: true}
	r.routes["eng-1.myapp.local"] = Route{Host: "eng-1.myapp.local", Name: "eng-1", Repo: "myapp", Port: port, Agent: "working"}
	r.routes["web-1.other.local"] = Route{Host: "web-1.other.local", Name: "web-1", Repo: "other", Port: 1}
	body := do("myapp.local", "127.0.0.1:5000").Body.String()
	if !strings.Contains(body, "eng-1.myapp.local") || !strings.Contains(body, "working") || !strings.Contains(body, "running") || strings.Contains(body, "web-1") {
		t.Errorf("index page:\n%s", body)
	}
}

// Vite 6 and newer refuse names they do not know: the proxy says what to
// add instead of Vite's bare text, and leaves other 403s alone (#179).
func TestProxyHostBlocked(t *testing.T) {
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusForbidden)
		if r.URL.Path == "/vite" {
			fmt.Fprintf(w, "Blocked request. This host (%q) is not allowed.\nTo allow this host, add %q to `server.allowedHosts` in vite.config.js.", r.Host, r.Host)
			return
		}
		fmt.Fprint(w, "no entry")
	}))
	defer app.Close()
	port, _ := strconv.Atoi(app.URL[strings.LastIndex(app.URL, ":")+1:])
	r := NewStaticRouter(map[string]Route{
		"web-1.app.local": {Host: "web-1.app.local", Name: "web-1", Repo: "app", Port: port},
	}, nil)
	do := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "http://web-1.app.local"+path, nil)
		req.RemoteAddr = "127.0.0.1:5000"
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	rec := do("/vite")
	body := rec.Body.String()
	if rec.Code != http.StatusForbidden || !strings.Contains(body, `allowedHosts: [".hagos.local"]`) || !strings.Contains(body, "proxy_localhost") || !strings.Contains(body, "web-1.app.local") {
		t.Errorf("vite's refusal: %d\n%s", rec.Code, body)
	}
	if rec := do("/other"); rec.Code != http.StatusForbidden || rec.Body.String() != "no entry" {
		t.Errorf("another 403 was changed: %d %q", rec.Code, rec.Body.String())
	}
}

func TestProxyShared(t *testing.T) {
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "host=%s proto=%s", r.Host, r.Header.Get("X-Forwarded-Proto"))
	}))
	defer app.Close()
	port, _ := strconv.Atoi(app.URL[strings.LastIndex(app.URL, ":")+1:])

	t.Setenv("XDG_STATE_HOME", t.TempDir())
	wt, other, sneaky := t.TempDir(), t.TempDir(), t.TempDir()
	_ = config.SaveShare(config.ShareState{Path: wt, URL: "https://mac.tail1.ts.net:8443", Port: 8443, Backend: port, Proxy: true})
	// Without proxy_localhost, share goes straight to the app, not here.
	_ = config.SaveShare(config.ShareState{Path: other, URL: "https://mac.tail1.ts.net:8444", Port: 8444, Backend: port})
	// A share.json a worktree writes itself is not a share.
	_ = os.MkdirAll(filepath.Join(sneaky, ".hagos"), 0o755)
	_ = os.WriteFile(filepath.Join(sneaky, config.ShareFile), []byte(`{"url":"https://mac.tail1.ts.net:8443","port":8443}`), 0o644)
	shares := SharedRoutes(map[string]Route{
		// The worktree's env file names another port now: the share keeps
		// the one it was made with.
		"sb-1.lib.local":    {Host: "sb-1.lib.local", Name: "sb-1", Path: wt, Port: 22, Localhost: true, HTTPS: true},
		"eng-1.myapp.local": {Host: "eng-1.myapp.local", Name: "eng-1", Path: other, Port: port},
		"x.lib.local":       {Host: "x.lib.local", Name: "x", Path: sneaky, Port: 22, Localhost: true},
	})
	r := NewStaticRouter(map[string]Route{}, shares)
	if len(r.shares) != 1 {
		t.Fatalf("shares = %v", r.shares)
	}
	req := httptest.NewRequest("GET", "http://mac.tail1.ts.net:8443/x", nil)
	req.RemoteAddr = "127.0.0.1:5000"
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if want := fmt.Sprintf("host=localhost:%d proto=https", port); rec.Code != 200 || rec.Body.String() != want {
		t.Errorf("shared: %d %q, want %q", rec.Code, rec.Body.String(), want)
	}
}

func TestHTTPRedirectsToHTTPS(t *testing.T) {
	r := NewStaticRouter(map[string]Route{
		"eng-1.myapp.local": {Host: "eng-1.myapp.local", Name: "eng-1", Port: 1, HTTPS: true, HTTPSPort: 443},
		"eng-2.other.local": {Host: "eng-2.other.local", Name: "eng-2", Port: 1},
	}, nil)
	req := httptest.NewRequest("POST", "http://eng-1.myapp.local/admin/login/?next=/app", nil)
	req.RemoteAddr = "127.0.0.1:5000"
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != "https://eng-1.myapp.local/admin/login/?next=/app" {
		t.Errorf("redirect: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	req = httptest.NewRequest("GET", "http://eng-2.other.local/", nil)
	req.RemoteAddr = "127.0.0.1:5000"
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code == http.StatusTemporaryRedirect {
		t.Error("redirected a repo without https")
	}
}

// variants.<repo>.local goes to Router.Variants, not to an app, and is not
// a row of the index page.
func TestVariantsRoute(t *testing.T) {
	r := NewStaticRouter(map[string]Route{
		"variants.myapp.local": {Host: "variants.myapp.local", Repo: "myapp", Variants: true},
		"myapp.local":          {Host: "myapp.local", Repo: "myapp", Index: true},
	}, nil)
	do := func(host string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "http://"+host+"/pricing", nil)
		req.RemoteAddr = "127.0.0.1:5000"
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}
	if rec := do("variants.myapp.local"); rec.Code != 404 {
		t.Errorf("no handler: %d", rec.Code)
	}
	var got Route
	r.Variants = func(w http.ResponseWriter, req *http.Request, rt Route) {
		got = rt
		fmt.Fprint(w, "variants of "+rt.Repo+" at "+req.URL.Path)
	}
	if rec := do("variants.myapp.local"); rec.Body.String() != "variants of myapp at /pricing" || rec.Header().Get(ProxyHeader) != "1" || !got.Variants {
		t.Errorf("page: %d %q", rec.Code, rec.Body.String())
	}
	if body := do("myapp.local").Body.String(); strings.Contains(body, "variants.myapp.local") {
		t.Errorf("the index lists the variants page:\n%s", body)
	}
}

// Used counts who has an app open: a request that runs (an open page's
// websocket does for long), and when the last one ended.
func TestUsed(t *testing.T) {
	release := make(chan struct{})
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/socket" {
			<-release
		}
	}))
	defer app.Close()
	dir := t.TempDir()
	port := app.Listener.Addr().(*net.TCPAddr).Port
	r := NewStaticRouter(map[string]Route{"a.myapp.local": {Host: "a.myapp.local", Path: dir, Port: port}},
		map[string]Route{SharePrefix + "k": {Path: dir, Port: port, Shared: true}})
	get := func(url string) {
		req := httptest.NewRequest("GET", url, nil)
		req.RemoteAddr = "127.0.0.1:5000"
		r.ServeHTTP(httptest.NewRecorder(), req)
	}

	if open, last := r.Used(dir); open != 0 || !last.IsZero() {
		t.Errorf("before: %d %s", open, last)
	}
	get("http://a.myapp.local/")
	first := time.Now()
	if open, last := r.Used(dir); open != 0 || last.IsZero() || last.After(first) {
		t.Errorf("by its local name: %d %s", open, last)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		get("http://127.0.0.1/__hagos/share/k/socket")
	}()
	for open := 0; open != 1; open, _ = r.Used(dir) {
		time.Sleep(time.Millisecond)
	}
	r.forgetUnused() // still open, so it stays also with no route
	if open, _ := r.Used(dir); open != 1 {
		t.Errorf("a page is open: %d", open)
	}
	close(release)
	<-done
	if open, last := r.Used(dir); open != 0 || !last.After(first) {
		t.Errorf("closed: %d %s", open, last)
	}

	r.forgetUnused(map[string]Route{"a": {Path: dir}})
	if len(r.used) != 1 {
		t.Error("forgot a worktree that has a route")
	}
	r.forgetUnused()
	if len(r.used) != 0 {
		t.Error("kept the count of a worktree that is gone")
	}
}
