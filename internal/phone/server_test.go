package phone

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/loop"
)

func TestForPhone(t *testing.T) {
	full := strings.Repeat("word ", 20) // 100 wide: the terminal
	text := full + "\n  goes on here.\n\n  - a list item\n" + full + "\n" + strings.Repeat(" ", 80) + "notice\n" + strings.Repeat("─", 100) + "\n❯ prompt"
	var got []string
	for _, l := range ForPhone(text) {
		got = append(got, l.String())
	}
	want := strings.TrimSpace(full) + " goes on here.\n\n  - a list item\n" + strings.TrimSpace(full) + "\nnotice\n" + strings.Repeat("─", 30) + "\n❯ prompt"
	if strings.Join(got, "\n") != want {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), want)
	}
}

func TestScreenLines(t *testing.T) {
	text := "\x1b[0m\x1b[1m\x1b[38;2;255;0;0mred\x1b[0m <b> https://x.dev/pr/1.\r\n" +
		"  \x1b[48;2;61;1;0m - gone          \x1b[0m\r\n" +
		"\x1b[32mok\x1b[0m\x1b]0;title\x07 \x1b[7minv\x1b[0m\r\n\r\n"
	got, err := json.Marshal(ScreenLines(ForPhone(text), nil))
	if err != nil {
		t.Fatal(err)
	}
	// Text stays text: the app puts it on the screen with text nodes.
	want := `[{"runs":[{"t":"red","fg":"#ff0000","b":true},{"t":" \u003cb\u003e "},{"t":"https://x.dev/pr/1","link":true},{"t":"."}]},` +
		`{"runs":[{"t":"   - gone"}],"bar":"#3d0100","hang":5},` +
		`{"runs":[{"t":"ok","fg":"#3fb950"},{"t":" "},{"t":"inv","fg":"screen","bg":"screen-text"}]}]`
	if string(got) != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestStartArgs(t *testing.T) {
	isIssue := func(w string) bool { return w == "ENG-123" }
	subs := map[string]bool{"review": true}
	cases := []struct {
		text, repo, model, effort string
		ship                      bool
		want                      string
	}{
		{"ENG-123", "", "", "", false, "--work -- ENG-123"},
		{"  ENG-123 backend only ", "myapp", "", "", false, "--repo myapp --work -- ENG-123|backend only"},
		{"https://linear.app/x/issue/ENG-1/foo please", "", "", "", false, "--work -- https://linear.app/x/issue/ENG-1/foo|please"},
		{"  review the login code\n\n- first\n  - nested  item\n", "", "", "", false, "--work -- review the login code\n\n- first\n  - nested  item"},
		{"ENG-123\u00a0check this:\n\tif x:\n\t    return x", "", "", "", false, "--work -- ENG-123|check this:\n\tif x:\n\t    return x"},
		{"https://example.com/a\r\nfix  it\r\n--ship", "", "", "", false, "--work -- https://example.com/a|fix  it\r\n--ship"},
		{"--ship\n  is a flag", "", "", "", false, "--work -- --ship\n  is a flag"},
		{"ENG-123", "", "", "", true, "--ship --work -- ENG-123"},
		{"ENG-123", "", "opus", "high", false, "--model opus --effort high --work -- ENG-123"},
		// Without --work, Hagos would take these for a mistyped command.
		{"cleanup", "myapp", "", "", false, "--repo myapp --work -- cleanup"},
		{"http timeouts", "", "", "", false, "--work -- http|timeouts"},
	}
	for _, c := range cases {
		args, err := StartArgs(c.text, c.repo, "", c.model, c.effort, c.ship, isIssue, subs)
		if err != nil {
			t.Fatalf("%q: %v", c.text, err)
		}
		i := slices.Index(args, "--")
		got := strings.Join(args[:i+1], " ") + " " + strings.Join(args[i+1:], "|")
		if got != c.want {
			t.Errorf("%q: got %q, want %q", c.text, got, c.want)
		}
	}
	for _, bad := range []string{"", "   ", "review", "\n ReView\t"} {
		if _, err := StartArgs(bad, "", "", "", "", false, isIssue, subs); err == nil {
			t.Errorf("%q: want an error", bad)
		}
	}
}

func TestPhoneLoopTurn(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "hagos", "loops"), 0o755)
	path := filepath.Join(home, "hagos", "config.toml")
	os.WriteFile(filepath.Join(home, "hagos", "loops", "deps.md"), []byte("+++\nevery = \"24h\"\n+++\nUpgrade the deps.\n"), 0o644)
	orig := "[repos.myrepo.loops.test]\nevery = \"1h\"\nprompt = \"Test.\"\n"
	os.WriteFile(path, []byte(orig), 0o644)
	rm := New(Deps{})
	call := func(method, targetURL, body string) map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		rm.Mux().ServeHTTP(rec, httptest.NewRequest(method, targetURL, strings.NewReader(body)))
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s %s: %d %s", method, targetURL, rec.Code, rec.Body)
		}
		return out
	}

	if got := fmt.Sprint(call("GET", "/api/loops/choices?repo=myrepo", "")["loops"]); got != "[map[name:deps schedule:every 24h template:true]]" {
		t.Errorf("choices: %s", got)
	}
	if msg := fmt.Sprint(call("POST", "/api/loops", `{"repo":"myrepo","name":"deps","on":true}`)["message"]); !strings.HasPrefix(msg, "myrepo/deps is on: every 24h") {
		t.Errorf("add: %s", msg)
	}
	b, _ := os.ReadFile(path)
	os.WriteFile(path, append(b, "max_open = 2\n"...), 0o644)
	if out := call("POST", "/api/loops", `{"repo":"myrepo","name":"deps"}`); !strings.Contains(fmt.Sprint(out["confirm"]), "max_open") {
		t.Errorf("remove without force: %v", out)
	}
	if msg := call("POST", "/api/loops", `{"repo":"myrepo","name":"deps","force":true}`)["message"]; msg != "myrepo/deps is removed" {
		t.Errorf("remove: %v", msg)
	}
	if b, _ := os.ReadFile(path); string(b) != orig {
		t.Errorf("config after remove:\n%s", b)
	}
}

// The loop editor reads and changes a repo's loop and a template. A
// change that cannot work answers 400 and leaves the files as they were.
func TestPhoneLoopEdit(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	os.MkdirAll(filepath.Dir(loop.TemplatePath("ux")), 0o755)
	conf := filepath.Join(config.ConfigHome(), "config.toml")
	os.WriteFile(conf, []byte("[repos.app.loops.ux]\nprompt_file = \"loops/ux.md\"\n"), 0o644)
	os.WriteFile(loop.TemplatePath("ux"), []byte("+++\nevery = \"72h\"\n+++\nImprove the UX.\n"), 0o644)
	rm := New(Deps{})
	call := func(method, path, body string, status int) map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		rm.Mux().ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		if rec.Code != status {
			t.Fatalf("%s %s: %d %s, want %d", method, path, rec.Code, rec.Body, status)
		}
		out := map[string]any{"error": rec.Body.String()}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	read := func(path string) string { b, _ := os.ReadFile(path); return string(b) }

	s := call("GET", "/api/loops/app/ux/settings", "", 200)
	if s["template"] != "ux" || fmt.Sprint(s["inherited"]) != "map[every:72h]" || fmt.Sprint(s["mine"]) != "map[prompt_file:loops/ux.md]" {
		t.Errorf("settings: %v", s)
	}
	msg := call("POST", "/api/loops/app/ux/settings", `{"every": "2h", "at": null, "days": null}`, 200)["message"]
	if !strings.Contains(fmt.Sprint(msg), "every 2h") || !strings.Contains(read(conf), "every = \"2h\"") {
		t.Errorf("edit: %v\n%s", msg, read(conf))
	}
	before := read(conf)
	if e := call("POST", "/api/loops/app/ux/settings", `{"every": "soon"}`, 400)["error"]; !strings.Contains(fmt.Sprint(e), "soon") || read(conf) != before {
		t.Errorf("bad every: %v\n%s", e, read(conf))
	}
	call("POST", "/api/loops/app/ux/settings", `["every"]`, 400)
	call("POST", "/api/loops/app/nope/settings", `{"every": "2h"}`, 404)

	tm := call("GET", "/api/loop-templates/ux", "", 200)
	if fmt.Sprint(tm["used_by"]) != "[app/ux]" || tm["prompt"] != "Improve the UX." || fmt.Sprint(tm["mine"]) != "map[every:72h]" {
		t.Errorf("template: %v", tm)
	}
	call("POST", "/api/loop-templates/ux", `{"every": "24h", "prompt": "Fix one screen."}`, 200)
	if read(loop.TemplatePath("ux")) != "+++\nevery = \"24h\"\n+++\nFix one screen.\n" {
		t.Errorf("template edit:\n%s", read(loop.TemplatePath("ux")))
	}
	call("POST", "/api/loop-templates/ux", `{"every": null}`, 400)
	call("GET", "/api/loop-templates/gone", "", 404)
	call("POST", "/api/loop-templates/gone", `{"every": "1h"}`, 404)
	call("GET", "/api/loop-templates/..%2Fconfig", "", 400)

	if e := call("POST", "/api/loop-templates/ux/remove", "", 400)["error"]; !strings.Contains(fmt.Sprint(e), "app/ux") {
		t.Errorf("remove in use: %v", e)
	}
	call("POST", "/api/loops", `{"repo":"app","name":"ux","force":true}`, 200)
	call("POST", "/api/loop-templates/ux/remove", "", 200)
	if _, err := os.Stat(loop.TemplatePath("ux")); !os.IsNotExist(err) {
		t.Error("template not removed")
	}
}

func TestPhoneLoopPrompt(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	if err := os.MkdirAll(filepath.Dir(loop.TemplatePath("audit")), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(config.ConfigHome(), name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("config.toml", `[repos.app.loops.audit]
prompt = "  Repo <audit>.  "
on = false
[repos.app.loops.daily]
every = "1h"
prompt = "The file wins."
prompt_file = "loops/audit.md"
[repos.app.loops.missing]
prompt_file = "missing.md"
`)
	write("loops/audit.md", "+++\nevery = \"24h\"\n+++\n\nShared audit.\n  Second line.\n")
	write("private.md", "Private")
	rm := New(Deps{})
	mux := rm.Mux()
	get := func(path string, status int, want string) {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/loops/"+path, nil))
		if rec.Code != status {
			t.Fatalf("%s: %d %s, want %d", path, rec.Code, rec.Body, status)
		}
		if status != http.StatusOK {
			if !strings.Contains(rec.Body.String(), want) {
				t.Errorf("%s: %q, want error containing %q", path, rec.Body, want)
			}
			return
		}
		var res struct{ Prompt string }
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || res.Prompt != want {
			t.Errorf("%s: %q, want prompt %q", path, rec.Body, want)
		}
	}
	get("app/audit/prompt", http.StatusOK, "Repo <audit>.")
	get("templates/audit", http.StatusOK, "Shared audit.\n  Second line.")
	get("app/daily/prompt", http.StatusOK, "Shared audit.\n  Second line.")
	get("other/audit/prompt", http.StatusNotFound, "no loop")
	get("app/missing/prompt", http.StatusNotFound, "missing.md")
	get("templates/missing", http.StatusNotFound, "missing.md")
	get("templates/..%2Fprivate", http.StatusBadRequest, "loop")
	write("loops/audit.md", "+++\nevery = \"24h\"\n+++\n \n")
	get("app/daily/prompt", http.StatusBadRequest, "empty prompt")
	write("loops/audit.md", "Revised.")
	get("templates/audit", http.StatusOK, "Revised.")
	if len(rm.jobs) != 0 || len(loop.Load().Loops) != 0 {
		t.Error("viewing a prompt started a job or changed loop state")
	}

	// The same lookup serves actions. A paused loop still has a prompt.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/loops/app/daily/pause", nil))
	get("app/daily/prompt", http.StatusOK, "Revised.")
	if rec.Code != http.StatusOK || !loop.Load().Entry("app/daily").Paused {
		t.Errorf("loop did not stay paused: %d %s", rec.Code, rec.Body)
	}
}

func TestPhoneLoopRunNow(t *testing.T) {
	gitTestEnv(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HAGOS_MACHINE", "")
	dir := t.TempDir()
	if _, err := CreateRepo(dir, "app"); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(config.ConfigHome(), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(config.ConfigHome(), "config.toml")
	const original = "[repos.app.loops.audit]\nevery = \"1h\"\nprompt = \"Audit.\"\nharness = \"codex\"\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	rm := New(Deps{Cfg: config.Config{ReposDirs: []string{dir}}})
	mux := rm.Mux()
	run := func(body string, status int) {
		t.Helper()
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/loops/app/audit/run", strings.NewReader(body)))
		if rec.Code != status {
			t.Fatalf("run %s: got %d %s, want %d", body, rec.Code, rec.Body, status)
		}
	}

	for _, body := range []string{`null`, `{"harness":3}`, `{}{}`, `{"harness":"unknown"}`,
		`{"harness":"claude-code","model":"openai/gpt"}`, `{"harness":"claude-code","effort":"huge"}`} {
		run(body, http.StatusBadRequest)
	}
	if e := loop.Load().Entry("app/audit"); e.Due || !e.DueAgent.IsZero() {
		t.Fatalf("invalid request queued a run: %+v", e)
	}

	run(`{"harness":"claude-code","model":"anthropic/opus","effort":"high"}`, http.StatusOK)
	want := loop.Agent{Harness: "claude-code", Model: "anthropic/opus", Effort: "high"}
	if e := loop.Load().Entry("app/audit"); !e.Due || e.DueAgent != want || len(rm.jobs) != 0 {
		t.Fatalf("wanted a scheduled run, got %+v and %d jobs", e, len(rm.jobs))
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != original {
		t.Fatalf("changed the config: %s, %v", b, err)
	}

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/loops", strings.NewReader(`{"repo":"app","name":"audit","on":false,"force":true}`)))
	if e := loop.Load().Entry("app/audit"); rec.Code != http.StatusOK || e.Due || !e.DueAgent.IsZero() {
		t.Fatalf("remove left a pending run: %d %s, %+v", rec.Code, rec.Body, e)
	}
	run(`{}`, http.StatusNotFound)

	// Older pages send no options.
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	run("", http.StatusOK)
	run(`{}`, http.StatusOK)
	if e := loop.Load().Entry("app/audit"); !e.Due || !e.DueAgent.IsZero() {
		t.Fatalf("old page: %+v", e)
	}
}

func TestPhoneLoopTemplates(t *testing.T) {
	gitTestEnv(t)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := t.TempDir()
	if _, err := CreateRepo(filepath.Join(dir, "owner"), "app"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(config.ConfigHome(), "config.toml")
	orig := fmt.Sprintf("repos_dirs = [%q]\n", dir)
	if err := os.MkdirAll(filepath.Dir(loop.TemplatePath("audit")), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(path, orig)
	write(loop.TemplatePath("audit"), "+++\nship = false\n+++\nAudit the deps.")
	write(loop.TemplatePath("Bad Name"), "Ignored.")
	rm := New(Deps{Cfg: config.Config{ReposDirs: []string{dir}}})
	mux := rm.Mux()
	t.Run("no loops configured", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir()) // no installed harnesses to query
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/state", nil))
		var state struct {
			Repos, LoopTemplates []string
			Loops                []loop.Row
			LoopRunAgent         bool
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &state); err != nil {
			t.Fatal(err)
		}
		if !state.LoopRunAgent || !slices.Equal(state.Repos, []string{"owner/app"}) || len(state.Loops) != 0 || !slices.Equal(state.LoopTemplates, []string{"audit"}) {
			t.Errorf("state = %+v", state)
		}
		if strings.Contains(rec.Body.String(), "Audit the deps.") {
			t.Error("state poll included the template prompt")
		}
	})

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var args []string
	rm.hagosCmd = func(a []string) *exec.Cmd {
		args = a
		return exec.CommandContext(ctx, "true")
	}
	once := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/loops/once", strings.NewReader(body)))
		return rec
	}
	run := func(body, want string) {
		t.Helper()
		rec := once(body)
		var res struct{ ID string }
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &res) != nil || res.ID == "" {
			t.Fatalf("once: %d %s", rec.Code, rec.Body)
		}
		if j := waitJob(t, rm, res.ID); j.Status != "done" || len(args) < 3 || args[0] != "--repo" || args[1] != "app" || !strings.HasPrefix(args[len(args)-1], want) {
			t.Fatalf("job = %+v, args = %q, want %q", j, args, want)
		}
		if b, err := os.ReadFile(path); err != nil || string(b) != orig {
			t.Fatalf("one run changed the config: %s, %v", b, err)
		}
	}
	const template = `{"repo":"owner/app","name":"audit","template":true}`
	run(template, "Audit the deps.")
	if !strings.Contains(args[len(args)-1], "change no code") {
		t.Error("lost the template's ship setting")
	}

	// A loop using this template can override its settings. A different
	// loop of the same name must not replace the selected prompt.
	base := orig + "\n[repos.app.loops.audit]\nevery = \"1h\"\n"
	orig = base + "prompt_file = \"loops/audit.md\"\nmodel = \"opus\"\n"
	write(path, orig)
	run(template, "Audit the deps.")
	if !slices.Contains(args, "opus") {
		t.Errorf("lost the repo's model: %q", args)
	}
	// The harness and model you pick replace the loop's for this run.
	run(`{"repo":"owner/app","name":"audit","template":true,"harness":"codex","model":"openai/gpt-5.2-codex"}`, "Audit the deps.")
	if i := slices.Index(args, "--harness"); i < 0 || args[i+1] != "codex" || !slices.Contains(args, "openai/gpt-5.2-codex") || slices.Contains(args, "opus") {
		t.Errorf("picked harness and model: %q", args)
	}
	if j := rm.jobs[len(rm.jobs)-1]; j.Harness != "codex" {
		t.Errorf("job harness = %q", j.Harness)
	}
	if rec := once(`{"repo":"owner/app","name":"audit","template":true,"harness":"claude-code","model":"openai/gpt-5.2-codex"}`); rec.Code != http.StatusBadRequest {
		t.Errorf("a model the harness cannot run: %d %s", rec.Code, rec.Body)
	}
	orig = base + "prompt = \"Repo prompt.\"\n"
	write(path, orig)
	run(template, "Audit the deps.")
	run(`{"repo":"owner/app","name":"audit"}`, "Repo prompt.")

	reject := func(body, want string) {
		t.Helper()
		if rec := once(body); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("%s: %d %s, want error containing %q", body, rec.Code, rec.Body, want)
		}
	}
	reject(`{"repo":"owner/app","name":"../audit","template":true}`, "not a loop name")
	reject(`{"repo":"missing","name":"audit","template":true}`, "no repo")
	// The file can change or disappear between the state poll and the tap.
	write(loop.TemplatePath("audit"), "+++\nship = false\n+++\n\n")
	reject(template, "empty prompt")
	if err := os.Remove(loop.TemplatePath("audit")); err != nil {
		t.Fatal(err)
	}
	reject(template, "cannot open template")
	if len(rm.jobs) != 5 {
		t.Errorf("started %d jobs, want only the five valid requests", len(rm.jobs))
	}
}

func TestPhoneLoopNewAndSave(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	text := "+++\nevery = \"24h\"\n+++\nHi.\n"

	// An unknown repo is an error, not a crash.
	rm := New(Deps{})
	w := httptest.NewRecorder()
	rm.handleLoopNew(w, httptest.NewRequest("POST", "/api/loops/new", strings.NewReader(`{"repo": "nope", "name": "deps", "want": "x"}`)))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "no repo called") {
		t.Errorf("unknown repo: %d %s", w.Code, w.Body)
	}

	rm.jobs = []*Job{
		{ID: "a", Loop: "deps", Status: "running"},
		{ID: "b", Loop: "deps2", Status: "done", Draft: text},
		{ID: "c", Status: "done"},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/loops/new/{id}", rm.handleLoopSave)
	post := func(id string) int {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/loops/new/"+id, strings.NewReader("{}")))
		return w.Code
	}
	for id, want := range map[string]int{"a": http.StatusConflict, "c": http.StatusNotFound, "b": 200} {
		if got := post(id); got != want {
			t.Errorf("save %s: %d, want %d", id, got, want)
		}
	}
	if !rm.jobs[1].Saved || post("b") != 200 {
		t.Error("b is not saved, or a second save failed")
	}

	// A new try waits while one runs, and replaces a draft that is not saved.
	if err := rm.AddDraft(&Job{ID: "d", Loop: "deps", Status: "running"}); err == nil {
		t.Error("a second draft of deps while one runs")
	}
	rm.jobs[0].Status, rm.jobs[0].Draft = "done", text
	if err := rm.AddDraft(&Job{ID: "e", Loop: "deps", Status: "running"}); err != nil {
		t.Error(err)
	}
	var ids []string
	for _, j := range rm.jobs {
		ids = append(ids, j.ID)
	}
	if got := strings.Join(ids, " "); got != "b c e" {
		t.Errorf("jobs = %s, want b c e", got)
	}
}

func TestHooksSkipTheTailnetLogin(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	hooks := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusAccepted) })
	h := New(Deps{Hooks: hooks}).Handler()
	tests := []struct {
		name, path, host, ctype, remote string
		want                            int
	}{
		{"a hook from localhost", "/hooks/deploy", "localhost:8399", "application/json", "127.0.0.1:5000", http.StatusAccepted},
		{"through tailscale serve", "/hooks/deploy", "mac.tail1.ts.net", "application/json; charset=utf-8", "127.0.0.1:5000", http.StatusAccepted},
		{"DNS rebinding", "/hooks/deploy", "evil.example", "application/json", "127.0.0.1:5000", http.StatusForbidden},
		{"from another machine", "/hooks/deploy", "localhost", "application/json", "10.0.0.2:5000", http.StatusForbidden},
		{"a form from another site", "/hooks/deploy", "localhost", "text/plain", "127.0.0.1:5000", http.StatusUnsupportedMediaType},
		{"the app still needs the login", "/api/start", "localhost", "application/json", "127.0.0.1:5000", http.StatusForbidden},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tt.path, strings.NewReader("{}"))
			req.Host, req.RemoteAddr = tt.host, tt.remote
			req.Header.Set("Content-Type", tt.ctype)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tt.want {
				t.Errorf("status = %d, want %d (%s)", rec.Code, tt.want, rec.Body.String())
			}
		})
	}
}

// A program on this Mac can send any Tailscale-User-Login it likes to
// 127.0.0.1, also the owner's. Only requests under the path key, which
// tailscale serve adds, get to the app.
func TestAppNeedsThePathKey(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	hooks := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, r.URL.Path)
	})
	rm := New(Deps{Hooks: hooks})
	rm.owner, rm.ownerAt = "me@github", time.Now()
	h := rm.Handler()
	call := func(path, login string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host, req.RemoteAddr = "mac.tail1.ts.net:8400", "127.0.0.1:5000"
		if login != "" {
			req.Header.Set("Tailscale-User-Login", login)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if strings.Contains(rec.Body.String(), "me@github") {
			t.Errorf("%s as %q: the answer names the owner: %s", path, login, rec.Body)
		}
		return rec
	}

	// No key yet (hagos phone was never run): the app does not answer.
	if rec := call("/api/jobs/x", "me@github"); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "hagos phone") {
		t.Errorf("with no key: %d %s", rec.Code, rec.Body)
	}
	key, err := MakePathKey()
	if err != nil || len(key) != 64 {
		t.Fatalf("MakePathKey = %q, %v", key, err)
	}
	if again, err := MakePathKey(); again != key || err != nil {
		t.Errorf("a second MakePathKey = %q, %v; want the same key", again, err)
	}
	if fi, err := os.Stat(PathKeyFile()); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("key file: %v, want mode 0600", err)
	}
	other := strings.Repeat("0", 64)
	for _, tt := range []struct {
		path, login string
		want        int
	}{
		{"/api/jobs/x", "me@github", http.StatusForbidden},               // the owner's login, without the key
		{"/" + other + "/api/jobs/x", "me@github", http.StatusForbidden}, // another key
		{"/" + key[:63] + "/api/jobs/x", "me@github", http.StatusForbidden},
		{"/" + key + "/api/jobs/x", "you@github", http.StatusForbidden}, // the key, another user
		{"/" + key + "/api/jobs/x", "", http.StatusForbidden},
		{"/" + key + "/api/jobs/x", "me@github", http.StatusNotFound}, // in: no such job
	} {
		if rec := call(tt.path, tt.login); rec.Code != tt.want {
			t.Errorf("%s as %q: %d %s, want %d", tt.path, tt.login, rec.Code, rec.Body, tt.want)
		}
	}
	// Hooks have a token of their own: with or without the key.
	for _, path := range []string{"/hooks/deploy", "/" + key + "/hooks/deploy"} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
		req.Host, req.RemoteAddr = "localhost", "127.0.0.1:5000"
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted || rec.Body.String() != "/hooks/deploy" {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	if err := RemovePathKey(); err != nil {
		t.Fatal(err)
	}
	if rec := call("/"+key+"/api/jobs/x", "me@github"); rec.Code != http.StatusForbidden {
		t.Errorf("a removed key still works: %d %s", rec.Code, rec.Body)
	}
}

// The owner lookup runs tailscale, outside the server's lock: a failure is
// not tried again on every request, and a known login is used at once
// while it is looked up again.
func TestOwnerLogin(t *testing.T) {
	old := ownerLookup
	t.Cleanup(func() { ownerLookup = old })
	calls := 0
	ownerLookup = func() (string, bool) { calls++; return "", false }
	rm := &Server{}
	for range 5 {
		if got := rm.OwnerLogin(); got != "" {
			t.Fatalf("owner = %q", got)
		}
	}
	if calls != 1 {
		t.Errorf("a failed lookup ran %d times, want 1", calls)
	}

	// Known but old: answered at once, looked up beside it.
	release, done := make(chan struct{}), make(chan struct{})
	ownerLookup = func() (string, bool) {
		<-release
		defer close(done)
		return "new@github", true
	}
	rm = &Server{owner: "me@github", ownerAt: time.Now().Add(-ownerFresh), ownerTried: time.Now().Add(-ownerFresh)}
	if got := rm.OwnerLogin(); got != "me@github" {
		t.Errorf("owner while looking up = %q", got)
	}
	// The lookup waits for release, and does not hold mu meanwhile.
	if !rm.mu.TryLock() {
		t.Fatal("the lookup holds the server's lock while tailscale answers")
	}
	rm.mu.Unlock()
	close(release)
	<-done
	for range 100 {
		if rm.OwnerLogin() == "new@github" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("owner = %q after the lookup", rm.OwnerLogin())
}

// A "Make it a loop?" notification opens the sheet with the prompt, and
// how often you pick goes in the draft.
func TestPhoneLoopRepeatAndOften(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	repo := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Skipf("git init: %v %s", err, out)
	}
	call := func(rm *Server, method, target, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		rm.Mux().ServeHTTP(rec, httptest.NewRequest(method, target, strings.NewReader(body)))
		return rec
	}

	if rec := call(New(Deps{}), "GET", "/api/loops/repeat/1-a", ""); rec.Code != http.StatusNotFound {
		t.Errorf("no LoopRepeat: %d", rec.Code)
	}
	at := time.Date(2026, 12, 15, 9, 40, 0, 0, time.Local)
	rm := New(Deps{
		LoopRepeat: func(id string) (LoopRepeat, error) {
			if id != "1-a" {
				return LoopRepeat{}, errors.New("no event " + id)
			}
			return LoopRepeat{Repo: repo, Name: "review", Prompt: "Review the components", At: at}, nil
		},
		LoopTemplate: loop.TemplateDeps{
			HelperHarness: func(config.Config) string { return "claude" },
			AskHelper: func(context.Context, string, string, string, io.Writer) (string, error) {
				return "+++\nbackoff = true\n+++\nReview the components.\n", nil
			},
		},
	})
	var rep LoopRepeat
	if rec := call(rm, "GET", "/api/loops/repeat/1-a", ""); rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &rep) != nil || rep.Name != "review" || !rep.At.Equal(at) {
		t.Errorf("repeat: %d %s", rec.Code, rec.Body)
	}
	if rec := call(rm, "GET", "/api/loops/repeat/2-b", ""); rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "no event 2-b") {
		t.Errorf("unknown id: %d %s", rec.Code, rec.Body)
	}

	harness, model := "", ""
	body := func(every string) string {
		b, _ := json.Marshal(map[string]any{"repo": repo, "name": "review", "want": rep.Prompt, "every": every, "at": rep.At, "harness": harness, "model": model})
		return string(b)
	}
	if rec := call(rm, "POST", "/api/loops/new", body("hourly")); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "day, week, merge") {
		t.Errorf("hourly: %d %s", rec.Code, rec.Body)
	}
	harness, model = "claude-code", "openai/gpt-5.2-codex"
	if rec := call(rm, "POST", "/api/loops/new", body("week")); rec.Code != http.StatusBadRequest {
		t.Errorf("a model the harness cannot run: %d %s", rec.Code, rec.Body)
	}
	harness, model = "claude", "anthropic/haiku"
	if rec := call(rm, "POST", "/api/loops/new", body("week")); rec.Code != 200 {
		t.Fatalf("week: %d %s", rec.Code, rec.Body)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		var j Job
		rm.update(func() { j = *rm.jobs[len(rm.jobs)-1] })
		if j.Status == "done" {
			if want := "+++\nbackoff = true\nat = [\"09:00\"]\ndays = [\"tue\"]\nharness = \"claude-code\"\nmodel = \"anthropic/haiku\"\n+++\nReview the components.\n"; j.Draft != want {
				t.Errorf("draft = %q, want %q", j.Draft, want)
			}
			break
		}
		if j.Status != "running" || time.Now().After(deadline) {
			t.Fatalf("job = %+v", j)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
