package phone

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/config"
)

func TestPluginConfig(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := os.MkdirAll(config.ConfigHome(), 0o755); err != nil {
		t.Fatal(err)
	}

	const original = `[plugins.digest]
at = ["07:00", "12:45"] # keep
days = ["sun"]
model = "private-model"

[plugins.budget]
on = false
max_worktree_usd = 0
tools = ["private-tool"]

[plugins.custom]
command = "/private/path"
token = "private-token"

[plugins.custom.options]
on = false

[plugins.missing]
on = false

[repos.me]
dev = "private-command"
`
	path := filepath.Join(config.ConfigHome(), "config.toml")
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config.ConfigHome(), config.HubConfigFile), []byte("[plugins.synced]\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	rm := New(Deps{Plugins: func(tables map[string]map[string]any) []Plugin {
		list := []Plugin{{Name: "ask", State: "installed", Installed: true}}
		for _, name := range config.SortedKeys(tables) {
			list = append(list, Plugin{Name: name, Installed: name != "missing"})
		}
		return list
	}})
	hub := http.NewServeMux()
	rm.hubRoutes(hub)
	const base = "/api/config/plugins"
	call := func(name, body string, status int) string {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		rec := httptest.NewRecorder()
		hub.ServeHTTP(rec, httptest.NewRequest(method, base+name, strings.NewReader(body)))
		if rec.Code != status || strings.Contains(rec.Body.String(), "private") {
			t.Fatalf("%s %s: %d %s", method, name, rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	read := func() map[string]pluginSettings {
		t.Helper()
		var list []pluginSettings
		if err := json.Unmarshal([]byte(call("", "", 200)), &list); err != nil {
			t.Fatal(err)
		}
		out := map[string]pluginSettings{}
		for _, p := range list {
			out[p.Name] = p
		}
		return out
	}

	for method, suffix := range map[string]string{"GET": "", "POST": "/digest"} {
		rec := httptest.NewRecorder()
		rm.Mux().ServeHTTP(rec, httptest.NewRequest(method, base+suffix, nil))
		if rec.Code != 404 {
			t.Errorf("node or Mac API serves %s plugin settings: %d", method, rec.Code)
		}
	}

	list := read()
	d, b, c := list["digest"], list["budget"], list["custom"]
	if len(list) != 5 || list["ask"].On != nil || d.On == nil || !*d.On || b.On == nil || *b.On || len(c.Fields) != 0 {
		t.Fatalf("inventory: %+v", list)
	}
	if len(d.Fields) != 2 || d.Fields[0].Value != "07:00, 12:45" || d.Fields[1].Value != "sun" || len(b.Fields) != 2 || b.Fields[1].Value != "0" {
		t.Fatalf("plugin settings: %+v %+v", d.Fields, b.Fields)
	}

	const update = `{"version":"%s","changes":%s}`
	for _, change := range []string{
		`{"command":"bad"}`, `{"token":null}`, `{"at":true}`, `{"on":null}`, `{"on":"1"}`,
		`{"at":"24:00"}`, `{"at":"07:00, "}`, `{"days":"8"}`, `{"days":"mon, \\n[plugins.x]"}`,
		`{"on":"false","pause_at":"25"}`, `{"at":"08:00","z":null}`,
	} {
		call("/digest", fmt.Sprintf(update, d.Version, change), 400)
	}
	for _, change := range []string{`{"pause_at":"120"}`, `{"pause_at":"-1"}`, `{"max_worktree_usd":"NaN"}`, `{"max_worktree_usd":"-1"}`, `{"pause_at":"Inf"}`} {
		call("/budget", fmt.Sprintf(update, b.Version, change), 400)
	}
	enable := func(version string) string {
		return fmt.Sprintf(update, version, `{"on":"true"}`)
	}
	call("?repo=me", "", 400)
	call("/budget?repo=me", enable(b.Version), 400)
	call("/missing", enable(list["missing"].Version), 400)
	call("/ask", enable(b.Version), 400)
	call("/synced", enable(b.Version), 400)
	call("/custom", enable(b.Version), 409)
	call("/digest", "{}", 400)
	if data, err := os.ReadFile(path); err != nil || string(data) != original {
		t.Fatalf("failed save changed config: %v %s", err, data)
	}

	body := fmt.Sprintf(update, d.Version, `{"at":"08:00,18:30","days":null,"on":"false"}`)
	call("/digest", body, 200)
	call("/digest", body, 409)
	call("/budget", fmt.Sprintf(update, b.Version, `{"pause_at":"75.5","max_worktree_usd":"35","on":"true"}`), 200)
	call("/custom", fmt.Sprintf(update, c.Version, `{"on":"false"}`), 200)
	cfg, err := config.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	digest, budget := cfg.Plugins["digest"], cfg.Plugins["budget"]
	if !slices.Equal(digest["at"].([]any), []any{"08:00", "18:30"}) || digest["days"] != nil || digest["on"] != false || budget["on"] != true || budget["pause_at"] != 75.5 || budget["max_worktree_usd"] != int64(35) {
		t.Fatalf("saved tables: %+v", cfg.Plugins)
	}
	data, _ := os.ReadFile(path)
	for _, keep := range []string{"# keep", "private-model", "private-tool", "private-token", "/private/path", "private-command", "[plugins.custom.options]\non = false"} {
		if !strings.Contains(string(data), keep) {
			t.Fatalf("lost %q: %s", keep, data)
		}
	}

	// Changing the program while the editor is open invalidates even a
	// toggle. The browser never needs to know which program it was.
	old := read()["custom"]
	other := strings.Replace(string(data), "/private/path", "/private/new", 1)
	if err := os.WriteFile(path, []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	call("/custom", enable(old.Version), 409)
	if data, _ := os.ReadFile(path); string(data) != other {
		t.Fatalf("stale toggle changed config: %s", data)
	}
}

func TestPrivatePluginSettings(t *testing.T) {
	budget := settingsForPlugin(Plugin{Name: "budget"}, map[string]any{"pause_at": []any{"80"}})
	if !budget.BadFields || len(budget.Fields) != 0 {
		t.Errorf("array shown as a number: %+v", budget)
	}

	for _, table := range []map[string]any{
		{"command": "custom", "at": []any{"07:00"}},
		{"at": []any{"secret"}},
		{"days": []any{"mon, fri"}},
		{"days": map[string]any{"token": "secret"}},
		{"at": "secret"},
	} {
		s := settingsForPlugin(Plugin{Name: "digest"}, table)
		if len(s.Fields) != 0 || s.On == nil {
			t.Errorf("unsafe fields or missing toggle: %+v", s)
		}
	}
}
