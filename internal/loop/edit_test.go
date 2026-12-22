package loop

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
)

// values is v as the phone sends it.
func values(t *testing.T, v string) Values {
	t.Helper()
	var out Values
	if err := json.Unmarshal([]byte(v), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// editHome is a home config with loop ux of app from the template ux, and
// a repo whose hagos.toml runs ux at 07:00 and has a loop deps that is off.
func editHome(t *testing.T, conf string) (r *git.Repo, path string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "hagos", "loops"), 0o755)
	os.WriteFile(filepath.Join(home, "hagos", "loops", "ux.md"), []byte("+++\nat = [\"09:00\"]\ndays = [\"sat\"]\nmodel = \"opus\"\n+++\nImprove the UX.\n"), 0o644)
	path = filepath.Join(home, "hagos", "config.toml")
	if conf != "" {
		os.WriteFile(path, []byte(conf), 0o644)
	}
	repo := t.TempDir()
	os.WriteFile(filepath.Join(repo, "hagos.toml"), []byte("[loops.ux]\nat = [\"07:00\"]\n\n[loops.deps]\nevery = \"24h\"\nprompt = \"Upgrade the deps.\"\n"), 0o644)
	return &git.Repo{Primary: repo, Name: "app"}, path
}

func loadLoop(t *testing.T, r *git.Repo, name string) config.LoopConfig {
	t.Helper()
	cfg, err := config.Load(r)
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Loops[name]
}

func read(path string) string { b, _ := os.ReadFile(path); return string(b) }

// defsOf lists the loops of r, as the phone's hub does for a template.
func defsOf(r *git.Repo) func() ([]Def, []error) {
	return func() ([]Def, []error) { return (&Finder{}).Defs(r) }
}

// A new schedule replaces the one of hagos.toml and the template: the
// keys it does not use are set empty where a key left out would bring
// them back. The rest of your table, and of the file, stays.
func TestEditSchedule(t *testing.T) {
	conf := "harness = \"claude-code\"\n\n[repos.app.loops.ux]\n# from the template\nprompt_file = \"loops/ux.md\"\nmax_open = 2\n"
	r, path := editHome(t, conf)

	msg, err := Edit(r, "ux", values(t, `{"every": "2h", "at": null, "days": null}`))
	if err != nil {
		t.Fatal(err)
	}
	want := "harness = \"claude-code\"\n\n[repos.app.loops.ux]\n# from the template\nprompt_file = \"loops/ux.md\"\nmax_open = 2\nevery = \"2h\"\nat = []\n"
	if read(path) != want || !strings.Contains(msg, "every 2h") {
		t.Errorf("every: %s\n%s", msg, read(path))
	}
	if l := loadLoop(t, r, "ux"); l.Schedule() != "every 2h" {
		t.Errorf("schedule = %s", l.Schedule())
	}

	// At with no days: every day, not the template's Saturday.
	if _, err := Edit(r, "ux", values(t, `{"every": null, "at": ["10:00", " "], "days": []}`)); err != nil {
		t.Fatal(err)
	}
	if l := loadLoop(t, r, "ux"); l.Schedule() != "at 10:00" || l.Every != "" {
		t.Errorf("at: %s\n%s", l.Schedule(), read(path))
	}

	// All three out: hagos.toml's time again, and the template's day.
	if _, err := Edit(r, "ux", values(t, `{"every": null, "at": null, "days": null}`)); err != nil {
		t.Fatal(err)
	}
	if l := loadLoop(t, r, "ux"); l.Schedule() != "at 07:00 on sat" || read(path) != conf {
		t.Errorf("inherit: %s\n%s", l.Schedule(), read(path))
	}

	for _, bad := range []string{`{"every": "2h", "at": ["09:00"]}`, `{"days": ["sat"]}`, `{"every": "soon"}`, `{"at": ["9am"]}`, `{"max_open": -1}`, `{"ship": "maybe"}`, `{"on": true}`, `{"max_open": "2"}`} {
		if _, err := Edit(r, "ux", values(t, bad)); err == nil {
			t.Errorf("%s: no error", bad)
		}
		if read(path) != conf {
			t.Fatalf("%s changed the file:\n%s", bad, read(path))
		}
	}
}

// Other keys are set and taken out; a model that does not go with the
// harness puts the file back as it was. A harness of your own drops the
// template's model and effort, like a harness for one run.
func TestEditKeys(t *testing.T) {
	conf := "[repos.app.loops.ux]\nprompt_file = \"loops/ux.md\"\n"
	r, path := editHome(t, conf)
	os.WriteFile(TemplatePath("ux"), []byte("+++\nat = [\"09:00\"]\nmodel = \"opus\"\neffort = \"max\"\n+++\nImprove the UX.\n"), 0o644)

	if _, err := Edit(r, "ux", values(t, `{"harness": "codex", "model": null, "ship": "draft", "backoff": false, "max_waiting": 1, "check": " true "}`)); err != nil {
		t.Fatal(err)
	}
	l := loadLoop(t, r, "ux")
	if l.Harness != "codex" || l.Model != "" || l.Effort != "" || l.Ship != "draft" || l.Backoff || l.MaxWaiting != 1 || l.Check != "true" {
		t.Errorf("set: %+v\n%s", l, read(path))
	}
	if !strings.Contains(read(path), "model = \"\"\n") || !strings.Contains(read(path), "effort = \"\"\n") {
		t.Errorf("the template's model and effort are not kept out:\n%s", read(path))
	}

	if _, err := Edit(r, "ux", values(t, `{"ship": false, "model": "gpt-5", "check": ""}`)); err != nil {
		t.Fatal(err)
	}
	if l := loadLoop(t, r, "ux"); l.Ship != "false" || l.Model != "gpt-5" || l.Check != "" || !strings.Contains(read(path), "ship = false\n") {
		t.Errorf("change: %+v\n%s", l, read(path))
	}

	// Back to the repo's harness: the template's model and effort again.
	if _, err := Edit(r, "ux", values(t, `{"harness": null, "model": null}`)); err != nil {
		t.Fatal(err)
	}
	if l := loadLoop(t, r, "ux"); l.Harness != "" || l.Model != "opus" || l.Effort != "max" || strings.Contains(read(path), "model") || strings.Contains(read(path), "effort") {
		t.Errorf("back: %+v\n%s", l, read(path))
	}

	before, bak := read(path), read(path+".bak")
	if _, err := Edit(r, "ux", values(t, `{"effort": "warp"}`)); err == nil || !strings.Contains(err.Error(), "nothing changed") {
		t.Errorf("bad effort: %v", err)
	}
	if read(path) != before || read(path+".bak") != bak {
		t.Errorf("not put back:\n%s\n.bak:\n%s", read(path), read(path+".bak"))
	}

	if _, err := Edit(r, "ux", values(t, `{"prompt": "Mine."}`)); err == nil || !strings.Contains(err.Error(), "ux.md") {
		t.Errorf("prompt over a prompt file: %v", err)
	}
	if msg, err := Edit(r, "ux", Values{}); err != nil || read(path) != before {
		t.Errorf("nothing: %s %v", msg, err)
	}
}

// A loop of hagos.toml that is off stays off when you change it: the
// table loop add writes would turn it on. With no config.toml, an edit
// that fails leaves none.
func TestEditOffLoop(t *testing.T) {
	r, path := editHome(t, "")

	if _, err := Edit(r, "deps", values(t, `{"effort": "warp"}`)); err == nil {
		t.Error("bad effort: no error")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("a failed edit left %s: %s", path, read(path))
	}
	if _, err := os.Stat(path + ".bak"); !os.IsNotExist(err) {
		t.Error("a failed edit left a .bak")
	}

	msg, err := Edit(r, "deps", values(t, `{"prompt": "Upgrade one dep.", "max_open": 2}`))
	if err != nil {
		t.Fatal(err)
	}
	l := loadLoop(t, r, "deps")
	if l.IsOn() || l.MaxOpen != 2 || l.Prompt != "Upgrade one dep." || !strings.Contains(msg, "It is off") {
		t.Errorf("%s\n%+v\n%s", msg, l, read(path))
	}
	if want := "[repos.app.loops.deps]\non = false\nprompt = \"Upgrade one dep.\"\nmax_open = 2\n"; read(path) != want {
		t.Errorf("file:\n%s", read(path))
	}
	if _, err := Edit(r, "nope", values(t, `{"max_open": 2}`)); err == nil {
		t.Error("unknown loop: no error")
	}
}

// An edit that leaves the harness alone keeps the model and effort the
// loop gets from the template, also with a harness of your own.
func TestEditKeepsInheritedAgent(t *testing.T) {
	conf := "harness = \"codex\"\n\n[repos.app.loops.ux]\nprompt_file = \"loops/ux.md\"\nharness = \"claude-code\"\n"
	r, path := editHome(t, conf)
	os.WriteFile(TemplatePath("ux"), []byte("+++\nat = [\"09:00\"]\nmodel = \"opus\"\neffort = \"max\"\n+++\nImprove the UX.\n"), 0o644)

	if _, err := Edit(r, "ux", values(t, `{"max_open": 2}`)); err != nil {
		t.Fatal(err)
	}
	if want := conf + "max_open = 2\n"; read(path) != want {
		t.Errorf("file:\n%s\nwant\n%s", read(path), want)
	}
	if l := loadLoop(t, r, "ux"); l.Model != "opus" || l.Effort != "max" {
		t.Errorf("model %q, effort %q", l.Model, l.Effort)
	}
}

// Picking a harness of your own writes the model and effort empty, also
// one nothing has yet: a template changed later does not give it one.
func TestEditHarnessPinsAgent(t *testing.T) {
	r, path := editHome(t, "[repos.app.loops.ux]\nprompt_file = \"loops/ux.md\"\n")

	if _, err := Edit(r, "ux", values(t, `{"harness": "codex"}`)); err != nil {
		t.Fatal(err)
	}
	if want := "[repos.app.loops.ux]\nprompt_file = \"loops/ux.md\"\nharness = \"codex\"\nmodel = \"\"\neffort = \"\"\n"; read(path) != want {
		t.Errorf("file:\n%s\nwant\n%s", read(path), want)
	}
}

// A loop only hub.toml has stays as machine sync wrote it: a table here
// would run it on this machine too.
func TestEditHubLoop(t *testing.T) {
	r, path := editHome(t, "")
	os.WriteFile(filepath.Join(config.ConfigHome(), config.HubConfigFile), []byte("[repos.app.loops.ux]\nprompt_file = \"loops/ux.md\"\n"), 0o644)
	cfg, err := config.Load(r)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := Edit(r, "ux", values(t, `{"max_open": 2}`)); err == nil || !strings.Contains(err.Error(), "hub.toml") {
		t.Errorf("edit: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("wrote %s:\n%s", path, read(path))
	}
	s, err := SettingsOf(Def{Repo: r, Cfg: cfg, Name: "ux", Loop: cfg.Loops["ux"]})
	if err != nil || !strings.Contains(s.ReadOnly, "machine sync") {
		t.Errorf("settings: %+v %v", s, err)
	}
}

// A failed edit of a file with no .bak yet leaves none.
func TestEditUndoBak(t *testing.T) {
	r, path := editHome(t, "[repos.app.loops.ux]\nprompt_file = \"loops/ux.md\"\n")

	if _, err := Edit(r, "ux", values(t, `{"effort": "warp"}`)); err == nil {
		t.Fatal("bad effort: no error")
	}
	if _, err := os.Stat(path + ".bak"); !os.IsNotExist(err) {
		t.Errorf("a failed edit left a .bak: %s", read(path+".bak"))
	}
}

// A repo with a file of its own gets the change there.
func TestEditRepoFile(t *testing.T) {
	r, _ := editHome(t, "")
	path := config.RepoFile("app")
	os.MkdirAll(filepath.Dir(path), 0o755)
	os.WriteFile(path, []byte("harness = \"codex\"\n\n[loops.ux]\nprompt_file = \"loops/ux.md\"\n"), 0o644)

	if _, err := Edit(r, "ux", values(t, `{"max_open": 3}`)); err != nil {
		t.Fatal(err)
	}
	if want := "harness = \"codex\"\n\n[loops.ux]\nprompt_file = \"loops/ux.md\"\nmax_open = 3\n"; read(path) != want {
		t.Errorf("file:\n%s", read(path))
	}
}

// The editor gets your keys, what the loop has without them and where
// its prompt is.
func TestSettingsOf(t *testing.T) {
	r, _ := editHome(t, "harness = \"codex\"\n\n[repos.app.loops.ux]\nprompt_file = \"loops/ux.md\"\nship = false\nmodel = \"gpt-5\"\n")
	cfg, err := config.Load(r)
	if err != nil {
		t.Fatal(err)
	}

	s, err := SettingsOf(Def{Repo: r, Cfg: cfg, Name: "ux", Loop: cfg.Loops["ux"]})
	if err != nil {
		t.Fatal(err)
	}
	if s.Mine["ship"] != "false" || s.Mine["model"] != "gpt-5" || s.Template != "ux" || s.RepoHarness != "codex" || !s.On {
		t.Errorf("settings: %+v", s)
	}
	if at, _ := s.Inherited["at"].([]string); !slices.Equal(at, []string{"07:00"}) || s.Inherited["model"] != "opus" || s.Inherited["prompt"] != nil {
		t.Errorf("inherited: %v", s.Inherited)
	}
}

// A template's settings change with the comments in them; it must still
// have a schedule and a prompt.
func TestEditTemplate(t *testing.T) {
	r, _ := editHome(t, "[repos.app.loops.ux]\nprompt_file = \"loops/ux.md\"\n")
	path := TemplatePath("ux")
	os.WriteFile(path, []byte("+++\n# nightly\nat = [\"01:00\"]\nmodel = \"opus\"\n+++\nImprove the UX.\n"), 0o644)

	msg, err := EditTemplate("ux", values(t, `{"every": "72h", "at": null, "days": null, "model": null, "max_waiting": 1, "prompt": "  Make one screen better.\n"}`), defsOf(r))
	if err != nil {
		t.Fatal(err)
	}
	if want := "+++\n# nightly\nevery = \"72h\"\nmax_waiting = 1\n+++\nMake one screen better.\n"; read(path) != want || !strings.Contains(msg, "every 72h") {
		t.Errorf("%s\n%s", msg, read(path))
	}
	if l := loadLoop(t, r, "ux"); l.Schedule() != "at 07:00" || l.MaxWaiting != 1 {
		t.Errorf("the repo's loop: %s %+v", l.Schedule(), l)
	}

	before := read(path)
	for _, bad := range []string{`{"every": null}`, `{"prompt": " "}`, `{"every": "2h", "at": ["01:00"]}`, `{"prompt": 3}`, `{"harness": 1}`} {
		if _, err := EditTemplate("ux", values(t, bad), defsOf(r)); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
	if read(path) != before {
		t.Errorf("a bad edit changed it:\n%s", read(path))
	}

	// A template with no settings gets them.
	os.WriteFile(path, []byte("Just a prompt.\n"), 0o644)
	if _, err := EditTemplate("ux", values(t, `{"every": "24h"}`), defsOf(r)); err != nil || read(path) != "+++\nevery = \"24h\"\n+++\nJust a prompt.\n" {
		t.Errorf("no settings: %v\n%s", err, read(path))
	}
	if _, err := EditTemplate("../ux", values(t, `{"every": "24h"}`), defsOf(r)); err == nil {
		t.Error("a path as name: no error")
	}
	if _, err := EditTemplate("gone", values(t, `{"every": "24h"}`), defsOf(r)); !os.IsNotExist(err) {
		t.Errorf("missing: %v", err)
	}
}

// A template change that breaks a loop that uses it goes back: the loop's
// own days need the template's at, its own harness has no model the
// template names, and the template's harness has no model the loop names.
func TestEditTemplateBreaksLoop(t *testing.T) {
	r, _ := editHome(t, "[repos.app.loops.nightly]\nprompt_file = \"loops/ux.md\"\ndays = [\"mon\"]\n\n[repos.app.loops.late]\nprompt_file = \"loops/ux.md\"\nharness = \"codex\"\n\n[repos.app.loops.picky]\nprompt_file = \"loops/ux.md\"\nmodel = \"anthropic/claude-opus-4-5\"\n")
	path := TemplatePath("ux")
	before := read(path)

	for _, bad := range []string{`{"every": "2h", "at": null, "days": null}`, `{"model": "anthropic/claude-opus-4-5"}`, `{"harness": "codex"}`} {
		_, err := EditTemplate("ux", values(t, bad), defsOf(r))
		if err == nil || !strings.Contains(err.Error(), "would break") {
			t.Errorf("%s: %v", bad, err)
		}
		if read(path) != before {
			t.Fatalf("%s changed it:\n%s", bad, read(path))
		}
	}

	if _, err := EditTemplate("ux", values(t, `{"at": ["10:00"]}`), defsOf(r)); err != nil {
		t.Errorf("a change that breaks nothing: %v", err)
	}
}

// A template a loop reads stays; one nobody reads goes.
func TestRemoveTemplate(t *testing.T) {
	r, _ := editHome(t, "[repos.app.loops.ux]\nprompt_file = \"loops/ux.md\"\n")
	defs, errs := (&Finder{}).Defs(r)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if users := TemplateUsers("ux", defs); !slices.Equal(users, []string{"app/ux"}) {
		t.Errorf("users = %v", users)
	}

	list := func(defs []Def, errs ...error) func() ([]Def, []error) {
		return func() ([]Def, []error) { return defs, errs }
	}

	if _, err := RemoveTemplate("ux", list(defs)); err == nil || !strings.Contains(err.Error(), "app/ux") {
		t.Errorf("in use: %v", err)
	}
	if _, err := RemoveTemplate("ux", list(nil, errors.New("other: bad config"))); err == nil || !strings.Contains(err.Error(), "other: bad config") {
		t.Errorf("a repo that does not load: %v", err)
	}
	if _, err := os.Stat(TemplatePath("ux")); err != nil {
		t.Fatal("removed a template that may be in use")
	}

	if _, err := RemoveTemplate("ux", list(nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(TemplatePath("ux")); !os.IsNotExist(err) {
		t.Error("not removed")
	}
	if _, err := RemoveTemplate("ux", list(nil)); err == nil || !strings.Contains(err.Error(), "no template") {
		t.Errorf("twice: %v", err)
	}
}
