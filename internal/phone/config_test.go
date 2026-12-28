package phone

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/harness"
)

func TestConfigEditor(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	root := t.TempDir()
	app := filepath.Join(root, "me", "my.app")
	if err := os.MkdirAll(filepath.Join(app, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(config.RepoFilesDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	const original = `# private
auto_review = true # keep
harness = "claude"

[repos."my.app"]
auto_ship = "draft"
dev = "secret command"

[repos."my.app".env]
KEY = "secret key"

[plugins.test]
token = "secret token"
`
	path := filepath.Join(config.ConfigHome(), "config.toml")
	for name, text := range map[string]string{
		path: original,
		filepath.Join(config.ConfigHome(), config.HubConfigFile): "auto_review = false\n[repos.\"my.app\"]\nplan_gate = \"unattended\"\n",
		filepath.Join(app, "hagos.toml"):                         "auto_merge = true\n",
	} {
		if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rm := New(Deps{Cfg: config.Config{ReposDirs: []string{root}}})
	hub := http.NewServeMux()
	rm.hubRoutes(hub)
	call := func(url, body string) *httptest.ResponseRecorder {
		method := http.MethodGet
		if body != "" {
			method = http.MethodPost
		}
		rec := httptest.NewRecorder()
		hub.ServeHTTP(rec, httptest.NewRequest(method, url, strings.NewReader(body)))
		return rec
	}
	read := func(url string) configSettings {
		t.Helper()
		rec := call(url, "")
		var s configSettings
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &s) != nil || s.Version == "" || strings.Contains(rec.Body.String(), "secret") {
			t.Fatalf("read %s: %d %s", url, rec.Code, rec.Body)
		}
		return s
	}

	const global, local = "/api/config", "/api/config?repo=me%2Fmy.app"
	for _, method := range []string{"GET", "POST"} {
		rec := httptest.NewRecorder()
		rm.Mux().ServeHTTP(rec, httptest.NewRequest(method, global, nil))
		if rec.Code != 404 {
			t.Errorf("node or Mac API serves %s config: %d", method, rec.Code)
		}
	}
	if rec := call(global+"?repo=../other", ""); rec.Code != 400 {
		t.Fatalf("unknown repo: %d", rec.Code)
	}
	g, s := read(global), read(local)
	if g.File != "config.toml" || g.Mine["auto_review"] != "true" || g.Inherited["auto_review"] != "false" || g.Mine["harness"] != "claude-code" {
		t.Fatalf("hub settings: %+v", g)
	}
	if s.Table != `repos."my.app"` || s.Mine["auto_ship"] != "draft" || s.Inherited["auto_review"] != "true" || s.Inherited["plan_gate"] != "unattended" || s.Local["auto_merge"] != "true" {
		t.Fatalf("repo settings: %+v", s)
	}

	const update = `{"version":"%s","changes":%s}`
	for _, changes := range []string{
		`{}`, `{"dev":"bad"}`, `{"setup":null}`, `{"auto_gc":false}`, `{"auto_gc":"1"}`,
		`{"auto_gc":"true","plan_gate":"some"}`, `{"autonomy":""}`, `{"harness":"bad"}`,
		`{"auto_review_rounds":"-1"}`, `{"max_children":"999999999999999999999"}`,
		`{"default_repo":"my.app"}`, `{"auto_ship":"yes"}`, `{"auto_ship":"draft\n[plugins.x]"}`,
	} {
		if rec := call(local, fmt.Sprintf(update, s.Version, changes)); rec.Code != 400 {
			t.Errorf("bad edit %s: %d %s", changes, rec.Code, rec.Body)
		}
	}
	for _, body := range []string{`{}`, `{"changes":{"auto_gc":"true"}}`, fmt.Sprintf(update, g.Version, `{"auto_gc":"true"}`) + "{}", strings.Repeat(" ", 16<<10) + "{}"} {
		if rec := call(global, body); rec.Code != 400 {
			t.Errorf("bad body: %d %s", rec.Code, rec.Body)
		}
	}
	if rec := call(global, fmt.Sprintf(update, s.Version, `{"auto_gc":"true"}`)); rec.Code != 409 {
		t.Fatalf("wrong scope: %d", rec.Code)
	}
	if text, _ := os.ReadFile(path); string(text) != original {
		t.Fatalf("invalid request changed the file: %s", text)
	}

	// A change elsewhere in the same file stays. Explicit false and zero
	// must win over the defaults. null removes a setting.
	other := "\n[repos.other]\nauto_review = true\n"
	if err := os.WriteFile(path, []byte(original+other), 0o600); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(update, s.Version, `{"auto_review":"false","auto_ship":null,"max_children":"0","auto_review_rounds":"12"}`)
	if rec := call(local, body); rec.Code != 200 {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	cfg, err := config.Load(&git.Repo{Name: "my.app", Primary: app})
	if err != nil || cfg.AutoReview || cfg.AutoShip != "" || cfg.MaxChildren != 0 || cfg.AutoRounds != 12 || !cfg.AutoMerge {
		t.Fatalf("saved repo: %+v %v", cfg, err)
	}
	if rec := call(local, body); rec.Code != 409 {
		t.Fatalf("stale edit: %d %s", rec.Code, rec.Body)
	}

	body = fmt.Sprintf(update, g.Version, `{"auto_review":"false","harness":"codex","default_repo":"my.app","auto_ship":"draft"}`)
	if rec := call(global, body); rec.Code != 200 {
		t.Fatalf("save global: %d %s", rec.Code, rec.Body)
	}
	t.Setenv("PATH", t.TempDir()) // no model lookups
	rm.askModels = func(string) (harness.AgentChoices, bool) { return harness.AgentChoices{}, true }
	for _, h := range []*http.ServeMux{hub, rm.Mux()} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/state", nil))
		var state struct {
			DefaultRepo, Harness string
			EditConfig           bool
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil || state.DefaultRepo != "my.app" || state.Harness != "codex" || state.EditConfig != (h == hub) || strings.Contains(rec.Body.String(), "secret") {
			t.Fatalf("dashboard after save: %s", rec.Body)
		}
	}
	if got := read(local).Inherited["auto_ship"]; got != "draft" {
		t.Errorf("inherited ship: %s", got)
	}
	data, _ := os.ReadFile(path)
	for _, keep := range []string{"# private", "auto_review = false # keep", "secret command", "secret key", "secret token", other} {
		if !strings.Contains(string(data), keep) {
			t.Errorf("lost %q: %s", keep, data)
		}
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("config permissions: %v %v", info, err)
	}
}

func TestConfigEditorNewFiles(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	root := t.TempDir()
	for _, name := range []string{"one", "two"} {
		if err := os.MkdirAll(filepath.Join(root, "me", name, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	hub := http.NewServeMux()
	New(Deps{Cfg: config.Config{ReposDirs: []string{root}}}).hubRoutes(hub)
	for _, name := range []string{"one", "two"} {
		if name == "two" {
			if err := os.MkdirAll(config.RepoFilesDir(), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		url := "/api/config?repo=me/" + name
		rec := httptest.NewRecorder()
		hub.ServeHTTP(rec, httptest.NewRequest("GET", url, nil))
		var s configSettings
		if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
			t.Fatal(rec.Body)
		}
		if (s.File == "repos/two.toml") != (name == "two") {
			t.Fatal(s.File)
		}

		// Two devices opened the same version. Only one can save it.
		var wg sync.WaitGroup
		var status [2]int
		for i := range status {
			wg.Go(func() {
				body := fmt.Sprintf(`{"version":"%s","changes":{"auto_ship":"%t"}}`, s.Version, i == 0)
				rec := httptest.NewRecorder()
				hub.ServeHTTP(rec, httptest.NewRequest("POST", url, strings.NewReader(body)))
				status[i] = rec.Code
			})
		}
		wg.Wait()
		if status != [2]int{200, 409} && status != [2]int{409, 200} {
			t.Fatalf("concurrent edits: %v", status)
		}
		cfg, err := config.Load(&git.Repo{Name: name})
		if err != nil || cfg.AutoShip != fmt.Sprint(status[0] == 200) {
			t.Fatalf("ship = %q, %v", cfg.AutoShip, err)
		}
	}
}

func TestConfigEditorLeavesFileAlone(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := os.MkdirAll(config.ConfigHome(), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(config.ConfigHome(), "config.toml")
	repo := &git.Repo{}
	on := "true"
	change := map[string]*string{"auto_review": &on}

	// No error from the parser should send the contents of a bad file.
	if err := os.WriteFile(path, []byte("private_token = 'secret'"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readConfigEdit(repo); err == nil || strings.Contains(err.Error(), "private_token") {
		t.Errorf("invalid config: %v", err)
	}

	// If SetKeys cannot safely change a spelling, it must fail.
	const quoted = `"auto_review" = false`
	if err := os.WriteFile(path, []byte(quoted), 0o600); err != nil {
		t.Fatal(err)
	}
	e, err := readConfigEdit(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.save(change, nil); err == nil {
		t.Fatal("saved a duplicate key")
	}
	if data, _ := os.ReadFile(path); string(data) != quoted {
		t.Fatalf("changed file after failure: %s", data)
	}

	if err := os.WriteFile(path, []byte("auto_review = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e, err = readConfigEdit(repo)
	if err != nil {
		t.Fatal(err)
	}
	const other = "auto_review = false # added by an editor\n"
	if err := os.WriteFile(path, []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.save(change, nil); err != errConfigChanged {
		t.Fatalf("concurrent change: %v", err)
	}
	if data, _ := os.ReadFile(path); string(data) != other {
		t.Fatalf("overwrote another editor: %s", data)
	}

	e, err = readConfigEdit(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.save(map[string]*string{"auto_review": nil}, nil); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || len(data) != 0 {
		t.Fatalf("removing the last key: %q %v", data, err)
	}
}
