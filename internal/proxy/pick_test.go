package proxy

import (
	"compress/gzip"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/config"
)

func pickScriptTag(r *Router) string {
	return `<script src="/__hagos/pick.js" data-hagos-pick="` + r.pickToken() + `"></script>`
}

// pickApp is an app with an HTML page (gzipped when the request allows),
// a text file, and a page with a nonce CSP.
func pickApp(t *testing.T) int {
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/text":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "plain")
		case "/download":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Content-Disposition", `attachment; filename="report.html"`)
			fmt.Fprint(w, "<p>report</p>")
		case "/moved":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Location", "/")
			w.WriteHeader(http.StatusFound)
			fmt.Fprint(w, "<a href=/>moved</a>")
		case "/csp":
			w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'nonce-abc123' 'strict-dynamic'")
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, "<p>csp</p>")
		case "/__hagos/pick.js":
			fmt.Fprint(w, "the app's own file")
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
				w.Header().Set("Content-Encoding", "gzip")
				gz := gzip.NewWriter(w)
				fmt.Fprint(gz, "<html><body>app</body></html>")
				_ = gz.Close()
				return
			}
			w.Header().Set("Content-Length", "29")
			fmt.Fprint(w, "<html><body>app</body></html>")
		}
	}))
	t.Cleanup(app.Close)
	port, _ := strconv.Atoi(app.URL[strings.LastIndex(app.URL, ":")+1:])
	return port
}

func pickRouter(port int, pick PickFunc) *Router {
	r := NewStaticRouter(map[string]Route{
		"eng-1.myapp.local": {Host: "eng-1.myapp.local", Name: "eng-1", Repo: "myapp", Port: port, Pick: true},
		"main.myapp.local":  {Host: "main.myapp.local", Name: "main", Repo: "myapp", Port: port},
	}, nil)
	r.Pick = pick
	return r
}

func navigate(r *Router, host, path string, header map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "http://"+host+path, nil)
	req.RemoteAddr = "127.0.0.1:5000"
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

var pageLoad = map[string]string{"Sec-Fetch-Dest": "document", "Sec-Fetch-Mode": "navigate", "Accept-Encoding": "gzip, br"}

// A page the browser loads gets the script at its end, also when the app
// would have gzipped it; nothing else does.
func TestPickScriptAdded(t *testing.T) {
	port := pickApp(t)
	r := pickRouter(port, func(Route, Picks) (string, error) { return "", nil })

	rec := navigate(r, "eng-1.myapp.local", "/", pageLoad)
	if body := rec.Body.String(); rec.Code != 200 || body != "<html><body>app</body></html>"+pickScriptTag(r) {
		t.Errorf("page load: %d %q", rec.Code, body)
	}
	if rec.Header().Get("Content-Length") != "" || rec.Header().Get("Content-Encoding") != "" {
		t.Errorf("headers of the changed page: %v", rec.Header())
	}
	for _, c := range []struct {
		name, host, path string
		header           map[string]string
	}{
		{"a fetch of HTML (htmx, Turbo)", "eng-1.myapp.local", "/", map[string]string{"Sec-Fetch-Dest": "empty", "Sec-Fetch-Mode": "cors"}},
		{"a frame", "eng-1.myapp.local", "/", map[string]string{"Sec-Fetch-Dest": "iframe", "Sec-Fetch-Mode": "navigate"}},
		{"a browser without Sec-Fetch", "eng-1.myapp.local", "/", nil},
		{"not HTML", "eng-1.myapp.local", "/text", pageLoad},
		{"a download", "eng-1.myapp.local", "/download", pageLoad},
		{"a redirect", "eng-1.myapp.local", "/moved", pageLoad},
		{"the main checkout", "main.myapp.local", "/", pageLoad},
	} {
		if body := navigate(r, c.host, c.path, c.header).Body.String(); strings.Contains(body, "pick.js") {
			t.Errorf("%s got the script: %q", c.name, body)
		}
	}
	// Turned off: no PickFunc.
	r.Pick = nil
	if body := navigate(r, "eng-1.myapp.local", "/", pageLoad).Body.String(); strings.Contains(body, "pick.js") {
		t.Errorf("no PickFunc, but the script: %q", body)
	}
}

// A CSP that lets scripts in by nonce lets ours in with the page's nonce.
func TestPickScriptNonce(t *testing.T) {
	r := pickRouter(pickApp(t), func(Route, Picks) (string, error) { return "", nil })
	body := navigate(r, "eng-1.myapp.local", "/csp", pageLoad).Body.String()
	if want := `<script src="/__hagos/pick.js" data-hagos-pick="` + r.pickToken() + `" nonce="abc123"></script>`; !strings.HasSuffix(body, want) {
		t.Errorf("csp page: %q, want it to end in %q", body, want)
	}
	if got := pickTag([]string{"script-src 'self'; style-src 'nonce-zzz'"}, r.pickToken()); got != pickScriptTag(r) {
		t.Errorf("a style nonce went on the script: %q", got)
	}
}

// The script is served on a worktree's name; on the main checkout's the
// path is the app's.
func TestPickScriptServed(t *testing.T) {
	r := pickRouter(pickApp(t), func(Route, Picks) (string, error) { return "", nil })
	rec := navigate(r, "eng-1.myapp.local", "/__hagos/pick.js", nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "__hagosPick") || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") {
		t.Errorf("pick.js: %d %s %.80q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
	}
	if body := navigate(r, "main.myapp.local", "/__hagos/pick.js", nil).Body.String(); body != "the app's own file" {
		t.Errorf("main checkout: %q", body)
	}
}

func postPicks(r *Router, host, origin, body string, header ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "http://"+host+"/__hagos/pick", strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:5000"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(pickTokenHeader, r.pickToken())
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	req.AddCookie(&http.Cookie{Name: "session", Value: "s3"})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// Notes from the app's own page reach the PickFunc, checked and cut;
// others are refused before it.
func TestPickSend(t *testing.T) {
	var got []Picks
	var gotRoute Route
	pickErr := error(nil)
	r := pickRouter(1, func(rt Route, p Picks) (string, error) {
		gotRoute = rt
		got = append(got, p)
		if pickErr != nil {
			return "", pickErr
		}
		return "Sent the note to claude in eng-1.", nil
	})
	long := strings.Repeat("é", 3000) // 6000 bytes
	good := `{"notes":[{"note":"too close to the title","url":"http://eng-1.myapp.local/settings","selector":"main > h1","html":"` + long + `","styles":{"color":"red"},"source":"src/App.tsx:12"}],"width":390,"height":844,"scale":3}`
	rec := postPicks(r, "eng-1.myapp.local", "http://eng-1.myapp.local", good)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"message":"Sent the note to claude in eng-1."`) {
		t.Fatalf("send: %d %q", rec.Code, rec.Body.String())
	}
	if len(got) != 1 || gotRoute.Name != "eng-1" {
		t.Fatalf("picks = %+v, route %+v", got, gotRoute)
	}
	p := got[0]
	n := p.Notes[0]
	if p.Origin != "http://eng-1.myapp.local" || p.Width != 390 || p.Height != 844 || p.Scale != 3 ||
		len(p.Cookies) != 1 || p.Cookies[0].Value != "s3" {
		t.Errorf("picks = %+v", p)
	}
	if n.Note != "too close to the title" || n.Selector != "main > h1" || n.Styles["color"] != "red" || n.Source != "src/App.tsx:12" {
		t.Errorf("note = %+v", n)
	}
	if len(n.HTML) > pickHTMLMax+len("…") || !strings.HasSuffix(n.HTML, "…") {
		t.Errorf("html not cut: %d bytes", len(n.HTML))
	}

	got = nil
	for _, c := range []struct{ name, host, origin, body, want string }{
		{"no Origin", "eng-1.myapp.local", "", good, "only from the app's own pages"},
		{"another site", "eng-1.myapp.local", "https://evil.example", good, "only from the app's own pages"},
		{"another worktree's page", "eng-1.myapp.local", "http://eng-2.myapp.local", good, "only from the app's own pages"},
		{"no notes", "eng-1.myapp.local", "http://eng-1.myapp.local", `{"notes":[]}`, "no notes"},
		{"an empty note", "eng-1.myapp.local", "http://eng-1.myapp.local", `{"notes":[{"note":"  ","url":"http://eng-1.myapp.local/"}]}`, "note 1 is empty"},
		{"a page on another name", "eng-1.myapp.local", "http://eng-1.myapp.local", `{"notes":[{"note":"x","url":"https://evil.example/"}]}`, "another name"},
		{"another scheme", "eng-1.myapp.local", "http://eng-1.myapp.local", `{"notes":[{"note":"x","url":"file://eng-1.myapp.local/etc/passwd"}]}`, "another name"},
		{"not JSON", "eng-1.myapp.local", "http://eng-1.myapp.local", `notes`, "not readable"},
		{"too many", "eng-1.myapp.local", "http://eng-1.myapp.local", `{"notes":[` + strings.TrimSuffix(strings.Repeat(`{"note":"x","url":"http://eng-1.myapp.local/"},`, pickNotesMax+1), ",") + `]}`, "too many"},
	} {
		rec := postPicks(r, c.host, c.origin, c.body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s: %d %q, want 400 %q", c.name, rec.Code, rec.Body.String(), c.want)
		}
	}
	// No token, or one from an older run: a program that never loaded a page.
	for _, token := range []string{"", "0123"} {
		if rec := postPicks(r, "eng-1.myapp.local", "http://eng-1.myapp.local", good, pickTokenHeader, token); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "reload it") {
			t.Errorf("token %q: %d %q", token, rec.Code, rec.Body.String())
		}
	}
	if len(got) != 0 {
		t.Errorf("refused sends reached the PickFunc: %+v", got)
	}

	// The PickFunc refuses (the agent works): the page gets the reason.
	pickErr = errors.New("the agent in eng-1 is still working; send the notes again when it is done")
	if rec := postPicks(r, "eng-1.myapp.local", "http://eng-1.myapp.local", good); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "still working") {
		t.Errorf("refused: %d %q", rec.Code, rec.Body.String())
	}
	// GET is no send.
	if rec := navigate(r, "eng-1.myapp.local", "/__hagos/pick", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", rec.Code)
	}
}

// A worktree shared while the proxy ran comes through it with the tailnet
// name kept, also when its Herdr workspace is closed (no route). Only this
// Mac's Tailscale user gets the picker there. A proxy_localhost share still
// gets localhost.
func TestPickShared(t *testing.T) {
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, "host=%s", r.Host)
	}))
	defer app.Close()
	port, _ := strconv.Atoi(app.URL[strings.LastIndex(app.URL, ":")+1:])
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	wt, closed, sb := t.TempDir(), t.TempDir(), t.TempDir()
	_ = config.SaveShare(config.ShareState{Path: wt, URL: "https://mac.tail1.ts.net:8443", Port: 8443, Backend: port, Proxy: true, KeepHost: true})
	_ = config.SaveShare(config.ShareState{Path: closed, URL: "https://mac.tail1.ts.net:8445", Port: 8445, Backend: port, Proxy: true, KeepHost: true})
	_ = config.SaveShare(config.ShareState{Path: sb, URL: "https://mac.tail1.ts.net:8444", Port: 8444, Backend: port, Proxy: true})
	r := NewStaticRouter(map[string]Route{}, SharedRoutes(map[string]Route{
		"eng-1.myapp.local": {Host: "eng-1.myapp.local", Name: "eng-1", Path: wt, Port: 22, Pick: true},
		"sb-1.lib.local":    {Host: "sb-1.lib.local", Name: "sb-1", Path: sb, Port: 22, Localhost: true},
	}))
	var sends int
	r.Pick = func(Route, Picks) (string, error) { sends++; return "sent", nil }
	owners := 0
	r.Owner = func() string { owners++; return "you@github" }
	you := map[string]string{"Tailscale-User-Login": "you@github"}
	maps.Copy(you, pageLoad)
	other := map[string]string{"Tailscale-User-Login": "friend@github"}
	maps.Copy(other, pageLoad)
	for _, host := range []string{"mac.tail1.ts.net:8443", "mac.tail1.ts.net:8445"} {
		if body := navigate(r, host, "/", you).Body.String(); body != "host="+host+pickScriptTag(r) {
			t.Errorf("%s for you: %q", host, body)
		}
		if body := navigate(r, host, "/", other).Body.String(); body != "host="+host {
			t.Errorf("%s for another tailnet user: %q", host, body)
		}
		if body := navigate(r, host, "/", pageLoad).Body.String(); body != "host="+host {
			t.Errorf("%s with no login: %q", host, body)
		}
	}
	note := `{"notes":[{"note":"x","url":"https://mac.tail1.ts.net:8443/"}]}`
	if rec := postPicks(r, "mac.tail1.ts.net:8443", "https://mac.tail1.ts.net:8443", note, "Tailscale-User-Login", "friend@github"); rec.Code != http.StatusForbidden {
		t.Errorf("another tailnet user sent notes: %d %q", rec.Code, rec.Body.String())
	}
	if sends != 0 {
		t.Errorf("another tailnet user reached the PickFunc")
	}
	if rec := postPicks(r, "mac.tail1.ts.net:8443", "https://mac.tail1.ts.net:8443", note, "Tailscale-User-Login", "you@github"); rec.Code != 200 || sends != 1 {
		t.Errorf("you: %d %q", rec.Code, rec.Body.String())
	}
	// Scripts and pictures do not ask who calls (it runs tailscale).
	owners = 0
	navigate(r, "mac.tail1.ts.net:8443", "/src/main.js", map[string]string{"Tailscale-User-Login": "you@github", "Sec-Fetch-Dest": "script"})
	if owners != 0 {
		t.Errorf("a script load asked for the owner %d times", owners)
	}
	if body := navigate(r, "mac.tail1.ts.net:8444", "/", you).Body.String(); body != fmt.Sprintf("host=localhost:%d", port) {
		t.Errorf("proxy_localhost share: %q", body)
	}
}

// The proxy's own pages say they are the proxy's, for hagos share.
func TestProxyHeader(t *testing.T) {
	r := NewStaticRouter(map[string]Route{}, nil)
	if rec := navigate(r, "hagos-share-check.invalid", "/", nil); rec.Code != http.StatusNotFound || rec.Header().Get(ProxyHeader) == "" {
		t.Errorf("unknown name: %d %v", rec.Code, rec.Header())
	}
}
