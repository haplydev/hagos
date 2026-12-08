package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A kind of mistake with a rule in 3 repos or more is suggested once as a
// line for the agents' global instructions; a line that is in a global
// file already, a group from 2 repos, and kinds the model made up are not
// (#145).
func TestSuggestGlobal(t *testing.T) {
	cfg := setup(t, "")
	home := t.TempDir()
	t.Setenv("HOME", home)
	os.MkdirAll(filepath.Join(home, ".claude"), 0o755)
	os.WriteFile(filepath.Join(home, ".claude", "CLAUDE.md"), []byte("- Run the tests before you say you are done.\n"), 0o644)
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local) // a Monday
	for repo, kind := range map[string]string{"o/a": "README not updated", "o/b": "docs left old", "o/c": "README stale", "o/d": "tests not run"} {
		rs, err := loadRepo(repo)
		if err != nil {
			t.Fatal(err)
		}
		rs.Rules = []rule{{Kind: kind, Landed: now.AddDate(0, 0, -14)}, {Kind: "tests not run", Landed: now.AddDate(0, 0, -14)}}
		if err := rs.save(now); err != nil {
			t.Fatal(err)
		}
	}
	answer := func(name string) string {
		return `{"groups": [
 {"name": "` + name + `", "line": "Update the README when you change what a command does.",
  "kinds": [{"repo": "o/a", "kind": "README not updated"}, {"repo": "o/b", "kind": "docs left old"}, {"repo": "o/c", "kind": "README stale"}, {"repo": "o/x", "kind": "made up"}]},
 {"name": "tests not run", "line": "Run the tests before you say you are done.",
  "kinds": [{"repo": "o/a", "kind": "tests not run"}, {"repo": "o/b", "kind": "tests not run"}, {"repo": "o/c", "kind": "tests not run"}]},
 {"name": "only two", "line": "Something.", "kinds": [{"repo": "o/a", "kind": "README not updated"}, {"repo": "o/b", "kind": "docs left old"}]}]}`
	}
	f := &fake{model: answer("README not updated")}
	var log bytes.Buffer
	tk := &ticker{w: f.world(), cfg: cfg, log: &log, failed: map[string]time.Time{}}
	slot := lastSlot(now, time.Monday, 9)
	tk.suggestGlobal(context.Background(), slot, now)

	if len(f.notified) != 1 || !strings.Contains(f.notified[0], "Update the README") || !strings.Contains(f.notified[0], "~/.claude/CLAUDE.md") {
		t.Fatalf("notified %q\nlog: %s", f.notified, log.String())
	}
	if strings.Contains(f.notified[0], "o/x") {
		t.Error("a repo the model made up is in the suggestion")
	}
	gs, _ := loadGlobal()
	if len(gs.Suggestions) != 2 || gs.Suggestions[0].State != "sent" || gs.Suggestions[1].State != "in" {
		t.Fatalf("suggestions = %+v", gs.Suggestions)
	}

	// The same week again: nothing. Next week, under another name: nothing.
	tk.suggestGlobal(context.Background(), slot, now.Add(time.Hour))
	f.model = answer("README out of date")
	next := now.AddDate(0, 0, 7)
	tk.suggestGlobal(context.Background(), lastSlot(next, time.Monday, 9), next)
	if len(f.notified) != 1 {
		t.Fatalf("suggested again: %q", f.notified)
	}

	// You say no; show lists it.
	var out bytes.Buffer
	if err := sayNo(gs.Suggestions[0].ID, &out); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := showGlobal(&out); err != nil || !strings.Contains(out.String(), "no") || !strings.Contains(out.String(), "Update the README") {
		t.Fatalf("show: %v\n%s", err, out.String())
	}
	if err := sayNo("nothere", &out); err == nil {
		t.Error("no for a suggestion that is not there")
	}
}

// Fewer than 3 repos with rules: no model, no suggestion.
func TestSuggestGlobalNeedsThreeRepos(t *testing.T) {
	cfg := setup(t, "")
	t.Setenv("HOME", t.TempDir())
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)
	for _, repo := range []string{"o/a", "o/b"} {
		rs, _ := loadRepo(repo)
		rs.Rules = []rule{{Kind: "x", Landed: now}}
		rs.save(now)
	}
	f := &fake{}
	tk := &ticker{w: f.world(), cfg: cfg, log: &bytes.Buffer{}, failed: map[string]time.Time{}}
	tk.suggestGlobal(context.Background(), lastSlot(now, time.Monday, 9), now)
	if len(f.asked)+len(f.notified) != 0 {
		t.Fatalf("asked %d, notified %d", len(f.asked), len(f.notified))
	}
}

// The watch stops during the weekly run: the week is not used up.
func TestSuggestGlobalStopped(t *testing.T) {
	cfg := setup(t, "")
	t.Setenv("HOME", t.TempDir())
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)
	for _, repo := range []string{"o/a", "o/b", "o/c"} {
		rs, _ := loadRepo(repo)
		rs.Rules = []rule{{Kind: "x", Landed: now}}
		rs.save(now)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := &fake{}
	tk := &ticker{w: f.world(), cfg: cfg, log: &bytes.Buffer{}, failed: map[string]time.Time{}}
	tk.suggestGlobal(ctx, lastSlot(now, time.Monday, 9), now)
	if gs, _ := loadGlobal(); !gs.LastRun.IsZero() {
		t.Errorf("last run = %v, want none", gs.LastRun)
	}
}
