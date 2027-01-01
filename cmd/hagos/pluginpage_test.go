package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/phone"
)

func TestCleanNotice(t *testing.T) {
	n, err := cleanNotice(pluginNotice{Title: "  3 changes ", Body: strings.Repeat("é", noticeBodyMax), Page: "2026-11-13-0700/"})
	if err != nil || n.Title != "3 changes" || n.Sound != "Glass" || len(n.Body) > noticeBodyMax || !strings.HasSuffix(n.Body, "…") {
		t.Errorf("notice = %q %q %d, %v", n.Title, n.Sound, len(n.Body), err)
	}
	for _, bad := range []pluginNotice{
		{Body: "no title"},
		{Title: "x", Page: "../other/index.html"},
		{Title: "x", Page: "/etc/passwd"},
		{Title: "x", Sound: "Glass; rm -rf"},
	} {
		if _, err := cleanNotice(bad); err == nil {
			t.Errorf("%+v: no error", bad)
		}
	}
	// A page must be there, and only a plugin has one.
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := pluginNotify("digest", pluginNotice{Title: "x", Page: "gone/"}); err == nil || !strings.Contains(err.Error(), "gone/") {
		t.Errorf("missing page: %v", err)
	}
	if err := pluginNotify("", pluginNotice{Title: "x", Page: "a/"}); err == nil || !strings.Contains(err.Error(), "plugin") {
		t.Errorf("page without a plugin: %v", err)
	}
}

func TestServePage(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "2026-11-13-0700"), 0o755)
	os.WriteFile(filepath.Join(dir, "index.html"), []byte("<p>newest</p>"), 0o644)
	os.WriteFile(filepath.Join(dir, "2026-11-13-0700", "index.html"), []byte("<p>the page</p>"), 0o644)
	os.WriteFile(filepath.Join(dir, "2026-11-13-0700", "shot.png"), []byte("png"), 0o644)
	secret := filepath.Join(t.TempDir(), "secret.txt")
	os.WriteFile(secret, []byte("secret"), 0o644)
	os.Symlink(secret, filepath.Join(dir, "link.txt"))

	get := func(file string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/api/plugins/digest/"+file, nil)
		r.SetPathValue("file", file)
		servePage(w, r, dir, file)
		return w
	}
	if w := get(""); w.Code != 200 || w.Body.String() != "<p>newest</p>" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
		t.Errorf("index: %d %q", w.Code, w.Body.String())
	}
	if w := get("2026-11-13-0700/"); w.Code != 200 || w.Body.String() != "<p>the page</p>" {
		t.Errorf("page: %d %q", w.Code, w.Body.String())
	}
	// Without the slash its relative links would point one folder up.
	if w := get("2026-11-13-0700"); w.Code != http.StatusFound || w.Header().Get("Location") != "2026-11-13-0700/" {
		t.Errorf("folder: %d %q", w.Code, w.Header().Get("Location"))
	}
	if w := get("2026-11-13-0700/shot.png"); w.Code != 200 || w.Body.String() != "png" ||
		!strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("picture: %d %q %v", w.Code, w.Body.String(), w.Header())
	}
	for _, bad := range []string{"missing.png", "../secret.txt", "2026-11-13-0700/../../x", "link.txt", "/etc/passwd"} {
		if w := get(bad); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d %q", bad, w.Code, w.Body.String())
		}
	}
	// A plugin without a pages folder has none.
	w := httptest.NewRecorder()
	servePage(w, httptest.NewRequest("GET", "/", nil), filepath.Join(dir, "nope"), "")
	if w.Code != http.StatusNotFound {
		t.Errorf("no folder: %d", w.Code)
	}
}

func TestPluginPages(t *testing.T) {
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	path := filepath.Join(t.TempDir(), "hagos-pager")
	os.WriteFile(path, []byte("#!/bin/sh\n[ \"$1\" = describe ] && echo '{\"hooks\":[],\"page\":\"Summary\"}'\n"), 0o755)
	os.MkdirAll(filepath.Join(home, "hagos"), 0o755)
	os.WriteFile(filepath.Join(home, "hagos", "config.toml"), []byte("[plugins.pager]\ncommand = \""+path+"\"\n"), 0o644)

	pluginPages.at = time.Time{} // the first look waits for the list
	if pages := listPluginPages(); len(pages) != 0 {
		t.Errorf("pages without an index.html: %+v", pages)
	}
	os.MkdirAll(pagesDir("pager"), 0o755)
	os.WriteFile(filepath.Join(pagesDir("pager"), "index.html"), []byte("hi"), 0o644)
	// A later look gets the last list at once, and a new one comes in the
	// background.
	pluginPages.at = time.Now().Add(-time.Minute)
	if pages := listPluginPages(); len(pages) != 0 {
		t.Errorf("not the last list: %+v", pages)
	}
	var pages []phone.Page
	for range 100 {
		if pages = listPluginPages(); len(pages) > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(pages) != 1 || pages[0].Plugin != "pager" || pages[0].Title != "Summary" || pages[0].Href != "api/plugins/pager/" {
		t.Fatalf("pages = %+v", pages)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/api/plugins/pager/", nil)
	r.SetPathValue("plugin", "pager")
	handlePluginPage(w, r)
	if w.Code != 200 || w.Body.String() != "hi" {
		t.Errorf("page: %d %q", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Permissions-Policy"); got != "microphone=()" {
		t.Errorf("a plugin's page can listen in the app's name: %q", got)
	}
	// Only plugins that are on, not any folder under plugins/.
	w = httptest.NewRecorder()
	r = httptest.NewRequest("GET", "/api/plugins/slack/", nil)
	r.SetPathValue("plugin", "slack")
	handlePluginPage(w, r)
	if w.Code != http.StatusNotFound {
		t.Errorf("a plugin that is not on: %d", w.Code)
	}
	pluginPages.at = time.Time{}
}

func TestDigestCmd(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "hagos-digest")
	os.WriteFile(path, []byte("#!/bin/sh\necho \"$HAGOS_PLUGIN $HAGOS_PLUGIN_ON $*\"\n"), 0o755)
	cfg := config.Default()
	cfg.Plugins = map[string]map[string]any{"digest": {"command": path}}
	run := func(a *app, args ...string) string {
		return captureStdout(t, func() {
			if err := a.digestCmd(args); err != nil {
				t.Fatal(err)
			}
		})
	}
	if out := run(&app{cfg: cfg}); out != "digest true show\n" {
		t.Errorf("digest = %q", out)
	}
	if out := run(&app{cfg: cfg, o: options{output: "json"}}, "show", "2026-11-13-0700"); out != "digest true show 2026-11-13-0700 -o json\n" {
		t.Errorf("digest show -o json = %q", out)
	}
	if out := run(&app{cfg: cfg, o: options{dryRun: true}}, "send"); out != "digest true send --dry-run\n" {
		t.Errorf("digest send --dry-run = %q", out)
	}
	// Off in the config: its own commands still run, and it knows.
	cfg.Plugins["digest"]["on"] = false
	if out := run(&app{cfg: cfg}, "list"); out != "digest false list\n" {
		t.Errorf("off = %q", out)
	}
}

func TestAskCmd(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "hagos-ask")
	os.WriteFile(path, []byte("#!/bin/sh\necho \"$HAGOS_PLUGIN $HAGOS_PLUGIN_ON $*\"\n"), 0o755)
	cfg := config.Default()
	cfg.Plugins = map[string]map[string]any{"ask": {"command": path}}
	run := func(a *app, args ...string) string {
		return captureStdout(t, func() {
			if err := a.askCmd(args); err != nil {
				t.Fatal(err)
			}
		})
	}
	if out := run(&app{cfg: cfg}, "where", "is", "it?"); out != "ask true ask -- where is it?\n" {
		t.Errorf("ask = %q", out)
	}
	// --repo and -o are Hagos' flags, so it passes them on; the words
	// after -- are the question, also one that starts with a dash.
	if out := run(&app{cfg: cfg, o: options{repo: "api", output: "json"}}, "-v?"); out != "ask true ask --repo api -o json -- -v?\n" {
		t.Errorf("ask --repo -o = %q", out)
	}
	// Not in the config: asking still works.
	delete(cfg.Plugins, "ask")
	t.Setenv("PATH", filepath.Dir(path)+":"+os.Getenv("PATH"))
	if out := run(&app{cfg: cfg}, "hi"); out != "ask false ask -- hi\n" {
		t.Errorf("not in the config = %q", out)
	}
}

func TestPluginAction(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	path := filepath.Join(t.TempDir(), "hagos-asker")
	os.WriteFile(path, []byte(`#!/bin/sh
case "$1" in
describe) echo '{"hooks":["watch"],"page":"Ask","actions":["phone","broken","text","watch"]}' ;;
phone) printf '{"got":%s}\n' "$(cat)" ;;
broken) echo "no question" >&2; exit 1 ;;
text) echo "not json" ;;
watch) echo '{"ran":"watch"}' ;;
*) echo '{"ran":"other"}' ;;
esac
`), 0o755)
	os.MkdirAll(filepath.Join(home, "hagos"), 0o755)
	os.WriteFile(filepath.Join(home, "hagos", "config.toml"), []byte("[plugins.asker]\ncommand = \""+path+"\"\n[plugins.offed]\non = false\ncommand = \""+path+"\"\n"), 0o644)

	post := func(plugin, action, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/plugins/"+plugin+"/actions/"+action, strings.NewReader(body))
		r.SetPathValue("plugin", plugin)
		r.SetPathValue("action", action)
		handlePluginAction(w, r)
		return w
	}
	if w := post("asker", "phone", `{"question":"hi"}`); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"got":{"question":"hi"}}` || w.Header().Get("Content-Type") != "application/json" {
		t.Errorf("phone: %d %q", w.Code, w.Body.String())
	}
	for _, c := range []struct {
		plugin, action, body string
		code                 int
	}{
		{"asker", "other", `{}`, http.StatusNotFound},  // not in its actions
		{"asker", "watch", `{}`, http.StatusNotFound},  // a hook, whatever describe says
		{"asker", "../x", `{}`, http.StatusNotFound},   // no action name
		{"offed", "phone", `{}`, http.StatusNotFound},  // not on
		{"nobody", "phone", `{}`, http.StatusNotFound}, // not in the config
		{"asker", "phone", `not json`, http.StatusBadRequest},
		{"asker", "phone", `"` + strings.Repeat("x", actionBodyMax) + `"`, http.StatusRequestEntityTooLarge},
		{"asker", "broken", `{}`, http.StatusBadGateway},
		{"asker", "text", `{}`, http.StatusBadGateway},
	} {
		if w := post(c.plugin, c.action, c.body); w.Code != c.code {
			t.Errorf("%s %s: %d %q, want %d", c.plugin, c.action, w.Code, w.Body.String(), c.code)
		}
	}
	if w := post("asker", "broken", `{}`); !strings.Contains(w.Body.String(), "no question") {
		t.Errorf("the plugin's error: %q", w.Body.String())
	}
}

// ask reads this machine's repos: --on does not send it to a machine,
// whose older Hagos would start a task called "ask ...".
func TestAskNotRouted(t *testing.T) {
	t.Setenv("HAGOS_MACHINE", "mac")
	a := &app{o: options{args: []string{"ask", "where?"}, on: "vm-1"}, cfg: config.Default()}
	a.cfg.Machines = map[string]config.MachineConfig{"vm-1": {Target: "vm-1"}}
	if routed, err := a.route(a.o.args); routed || err != nil {
		t.Errorf("route = %v, %v; want ask here", routed, err)
	}
}

func TestPhonePluginInventory(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", bin)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())

	marker := filepath.Join(bin, "ran")
	for _, name := range []string{"ask", "off", "broken"} {
		script := "#!/bin/sh\necho " + name + " >> " + marker + "\necho secret >&2\nexit 1\n"
		if err := os.WriteFile(filepath.Join(bin, "hagos-"+name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(config.ConfigHome(), 0o755); err != nil {
		t.Fatal(err)
	}
	const text = "[plugins.off]\non=false\n[plugins.broken]\n[plugins.gone]\n[plugins.Bad_Name]\n"
	if err := os.WriteFile(filepath.Join(config.ConfigHome(), "config.toml"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatal(err)
	}

	findPluginPages()
	t.Cleanup(func() {
		pluginPages.Lock()
		defer pluginPages.Unlock()
		pluginPages.at = time.Time{}
		pluginPages.broken = nil
	})
	rows := map[string]phone.Plugin{}
	for _, p := range phonePlugins(cfg.Plugins) {
		rows[p.Name] = p
	}
	for name, state := range map[string]string{"ask": "installed", "off": "off", "broken": "broken", "gone": "not installed", "digest": "available"} {
		if rows[name].State != state {
			t.Errorf("%s: %+v", name, rows[name])
		}
	}
	if !rows["Bad_Name"].Invalid || !rows["off"].Installed || rows["gone"].Installed || rows["ask"].About == "" {
		t.Errorf("wrong plugin details: %+v", rows)
	}
	if got, err := os.ReadFile(marker); err != nil || string(got) != "broken\n" {
		t.Fatalf("only the page scan should run the enabled plugin: %q, %v", got, err)
	}
}
