package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/git"
)

// A value over more lines stays one piece, also with a bracket or a #
// in a string.
func TestStatements(t *testing.T) {
	text := "# top\nat = [\n  \"09:00\", # morning\n  \"14:00\",\n]\nprompt = '''\nFix [it].\n# not a comment\n'''\ncheck = \"grep -q '[' x # y\"\n[extra]\na = 1"
	want := []string{
		"# top",
		"at = [\n  \"09:00\", # morning\n  \"14:00\",\n]",
		"prompt = '''\nFix [it].\n# not a comment\n'''",
		"check = \"grep -q '[' x # y\"",
		"[extra]",
		"a = 1",
	}
	if got := Statements(text); !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

// A key changes in place with the comment above it, goes as a whole when
// taken out, and a new one goes after the last key, before a table.
func TestSetKeys(t *testing.T) {
	body := "# when\nat = [\n  \"07:00\",\n]\nmodel = \"x\" # cheap\n\n[extra]\nmodel = \"y\""
	got := SetKeys(body, [][2]string{{"every", `"2h"`}, {"at", ""}, {"model", `"z"`}, {"days", ""}})
	want := "# when\nmodel = \"z\" # cheap\nevery = \"2h\"\n\n[extra]\nmodel = \"y\""
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}

	// The comment at the end of a line stays, not one in a string or the
	// old array.
	body = "check = \"a # b\" # c\nat = [\n  \"07:00\", # early\n] # d"
	got = SetKeys(body, [][2]string{{"check", `"e"`}, {"at", `["09:00"]`}})
	if want := "check = \"e\" # c\nat = [\"09:00\"] # d"; got != want {
		t.Errorf("comments:\n%s\nwant\n%s", got, want)
	}

	if got := SetKeys("", [][2]string{{"every", `"2h"`}, {"model", ""}}); got != "every = \"2h\"\n" {
		t.Errorf("empty: %q", got)
	}
	if got := SetKeys("a = 1\n\n# end\n", [][2]string{{"b", "2"}}); got != "a = 1\nb = 2\n\n# end\n" {
		t.Errorf("after the last key: %q", got)
	}
}

// A table is changed where it is, or added after its repo; the rest of
// the file stays as it was.
func TestSetTableKeys(t *testing.T) {
	text := "harness = \"claude\"\n\n[repos.app]\nharness = \"codex\"\n\n# ux\n[repos.app.loops.ux]\n\non = true\nevery = \"72h\"\n\n[repos.web]\nharness = \"pi\"\n"
	got := SetTableKeys(text, "repos.app.loops.ux", "repos.app", [][2]string{{"every", ""}, {"at", `["09:00"]`}})
	want := "harness = \"claude\"\n\n[repos.app]\nharness = \"codex\"\n\n# ux\n[repos.app.loops.ux]\non = true\nat = [\"09:00\"]\n\n[repos.web]\nharness = \"pi\"\n"
	if got != want {
		t.Errorf("change:\n%s\nwant\n%s", got, want)
	}
	got = SetTableKeys(text, "repos.web.loops.deps", "repos.web", [][2]string{{"on", "false"}, {"model", `"m"`}})
	if want := text + "\n[repos.web.loops.deps]\non = false\nmodel = \"m\"\n"; got != want {
		t.Errorf("new after the last table:\n%q\nwant\n%q", got, want)
	}
	got = SetTableKeys(text, "repos.app.loops.deps", "repos.app", [][2]string{{"max_open", "2"}})
	if want := "[repos.app.loops.deps]\nmax_open = 2\n\n[repos.web]"; !strings.Contains(got, want) {
		t.Errorf("new after its repo:\n%s", got)
	}
	got = SetTableKeys("", "repos.x.loops.y", "repos.x", [][2]string{{"every", `"1h"`}})
	if got != "[repos.x.loops.y]\nevery = \"1h\"\n" {
		t.Errorf("new file: %q", got)
	}
	if err := ValidTOML(SetTableKeys(text, "repos.app.loops.ux", "repos.app", [][2]string{{"on", ""}, {"every", ""}})); err != nil {
		t.Errorf("empty table: %v", err)
	}
}

// Inherited is the loop without config.toml: the repo's hagos.toml, then
// the template. SetElsewhere names the keys hagos.toml sets, also the ones
// config.toml overrides.
func TestLoopInherited(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "hagos", "loops"), 0o755)
	os.WriteFile(filepath.Join(home, "hagos", "loops", "ux.md"), []byte("+++\nevery = \"72h\"\nmodel = \"opus\"\nmax_waiting = 1\n+++\nImprove the UX.\n"), 0o644)
	os.WriteFile(filepath.Join(home, "hagos", "config.toml"), []byte("[repos.app.loops.ux]\nprompt_file = \"loops/ux.md\"\nevery = \"2h\"\nmax_open = 2\nmodel = \"haiku\"\n"), 0o644)
	repo := t.TempDir()
	os.WriteFile(filepath.Join(repo, "hagos.toml"), []byte("[loops.ux]\nmax_open = 3\nbackoff = true\n"), 0o644)

	cfg, err := Load(&git.Repo{Primary: repo, Name: "app"})
	if err != nil {
		t.Fatal(err)
	}
	l := cfg.Loops["ux"]
	if l.Every != "2h" || l.MaxOpen != 2 || l.Model != "haiku" || !l.Backoff || l.MaxWaiting != 1 {
		t.Errorf("merged: %+v", l)
	}
	in := l.Inherited()
	if in.Every != "72h" || in.MaxOpen != 3 || in.Model != "opus" || !in.Backoff || in.MaxWaiting != 1 {
		t.Errorf("inherited: %+v", in)
	}
	if !l.SetElsewhere("max_open") || !l.SetElsewhere("backoff") || l.SetElsewhere("every") || l.SetElsewhere("model") {
		t.Error("SetElsewhere: only the keys of hagos.toml")
	}
}

// One change of the home config at a time, also from another open file
// (another process): the second one gives up with a reason.
func TestLockHome(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	lockWait = 100 * time.Millisecond
	t.Cleanup(func() { lockWait = 10 * time.Second })

	unlock, err := LockHome()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LockHome(); err == nil || !strings.Contains(err.Error(), "another hagos") {
		t.Errorf("second: %v", err)
	}

	unlock()
	again, err := LockHome()
	if err != nil {
		t.Fatal(err)
	}
	again()
}
