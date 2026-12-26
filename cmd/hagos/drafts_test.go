package main

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/draft"
	"github.com/haplydev/hagos/internal/git"
)

func draftList(t *testing.T) []draft.Draft {
	t.Helper()
	db, err := draft.DB()
	if err != nil {
		t.Fatal(err)
	}
	list, err := draft.List(db)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

func TestDraftAddHasNoRepo(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	// Inside a repo, the draft is still only the idea: no repo.
	a := &app{r: &git.Repo{Name: "app", Primary: "/dev/me/app"}}
	out := captureStdout(t, func() {
		if err := a.draftAdd([]string{"make", "the", "login", "faster"}); err != nil {
			t.Fatal(err)
		}
	})
	list := draftList(t)
	if len(list) != 1 || list[0].Text != "make the login faster" || list[0].Repo != "" {
		t.Fatalf("drafts = %+v", list)
	}
	if !strings.Contains(out, "#1") || strings.Contains(out, " for ") {
		t.Errorf("out = %q", out)
	}
	// --repo with a repo this machine does not have: kept as given.
	a.o.repo = "other/thing"
	captureStdout(t, func() {
		if err := a.draftAdd([]string{"idea"}); err != nil {
			t.Fatal(err)
		}
	})
	if list := draftList(t); len(list) != 2 || list[0].Repo != "other/thing" {
		t.Errorf("drafts = %+v", list)
	}
	if err := (&app{}).draftAdd([]string{" "}); err == nil {
		t.Error("an empty draft is saved")
	}
}

func TestDraftsCmd(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	db, _ := draft.DB()
	one, _ := draft.Add(db, "first\nmore lines", "")
	two, _ := draft.Add(db, "second", "me/app")
	a := &app{}
	out := captureStdout(t, func() {
		if err := a.draftsCmd(nil, nil); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "first …") || !strings.Contains(out, "me/app") || strings.Index(out, "second") > strings.Index(out, "first") {
		t.Errorf("list = %q", out)
	}
	if out := captureStdout(t, func() { _ = a.draftsCmd(nil, []string{"show", "1"}) }); out != "first\nmore lines\n" {
		t.Errorf("show = %q", out)
	}
	if err := a.draftsCmd(nil, []string{"rm", "#1", "9"}); err == nil || !strings.Contains(err.Error(), "#9") {
		t.Errorf("rm with a missing one: %v", err)
	}
	if list := draftList(t); len(list) != 1 || list[0].ID != two.ID {
		t.Errorf("after rm: %+v (removed %d)", list, one.ID)
	}
	for _, bad := range [][]string{{"rm"}, {"rm", "x"}, {"rm", "0"}, {"start"}, {"start", "1", "2"}, {"nope"}} {
		if err := a.draftsCmd(nil, bad); err == nil {
			t.Errorf("drafts %v works", bad)
		}
	}
	a.o.all = true
	captureStdout(t, func() {
		if err := a.draftsCmd(nil, []string{"rm"}); err != nil {
			t.Fatal(err)
		}
	})
	if list := draftList(t); len(list) != 0 {
		t.Errorf("after rm --all: %+v", list)
	}
}

func TestPrintDraftsEmpty(t *testing.T) {
	var b bytes.Buffer
	if err := printDrafts(&b, nil, time.Now()); err != nil || !strings.Contains(b.String(), "No drafts") {
		t.Errorf("%q, %v", b.String(), err)
	}
}

func TestDraftStart(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	db, _ := draft.DB()
	d, _ := draft.Add(db, "ENG-123 look at the logs too", "me/app")
	var ran [][]string
	fail := errors.New("no room at all")
	var result error
	old := runHagos
	runHagos = func(args []string) error { ran = append(ran, args); return result }
	t.Cleanup(func() { runHagos = old })

	// A failed start keeps the draft, with its number.
	a := &app{}
	argv := []string{"-H", "codex", "drafts", "start", "1", "-o", "json"}
	result = fail
	if err := a.draftStart(db, argv, d.ID); !errors.Is(err, fail) {
		t.Fatalf("err = %v", err)
	}
	want := []string{"-H", "codex", "--repo", "me/app", "--work", "--", "ENG-123", "look at the logs too"}
	if len(ran) != 1 || !slices.Equal(ran[0], want) {
		t.Errorf("ran %q, want %q", ran, want)
	}
	if list := draftList(t); len(list) != 1 || list[0].ID != d.ID {
		t.Fatalf("after a failed start: %+v", list)
	}

	// Started: gone. --repo given overrides the draft's.
	result = nil
	a.o.repo = "me/other"
	if err := a.draftStart(db, []string{"drafts", "start", "#1", "--repo", "me/other"}, d.ID); err != nil {
		t.Fatal(err)
	}
	if want := []string{"--repo", "me/other", "--work", "--", "ENG-123", "look at the logs too"}; !slices.Equal(ran[1], want) {
		t.Errorf("ran %q, want %q", ran[1], want)
	}
	if list := draftList(t); len(list) != 0 {
		t.Errorf("after the start: %+v", list)
	}
	// Twice: the second finds nothing to start.
	if err := a.draftStart(db, nil, d.ID); !errors.Is(err, draft.ErrNotFound) || len(ran) != 2 {
		t.Errorf("start again: %v, ran %d", err, len(ran))
	}
}

// Inside an agent's worktree, a draft is not a child start.
func TestDraftIsNotAStart(t *testing.T) {
	for _, argv := range [][]string{{"draft", "an", "idea"}, {"drafts"}, {"drafts", "start", "3"}} {
		o, err := parseArgs(argv)
		if err != nil {
			t.Fatal(err)
		}
		if isStart(o) {
			t.Errorf("%q is a start", argv)
		}
	}
}

// A dry run starts nothing, so it keeps the draft.
func TestDraftStartDryRun(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	db, _ := draft.DB()
	d, _ := draft.Add(db, "an idea", "")
	var ran [][]string
	old := runHagos
	runHagos = func(args []string) error { ran = append(ran, args); return nil }
	t.Cleanup(func() { runHagos = old })
	a := &app{}
	a.o.dryRun = true
	if err := a.draftStart(db, []string{"-n", "drafts", "start", "1"}, d.ID); err != nil {
		t.Fatal(err)
	}
	if want := []string{"-n", "--work", "--", "an idea"}; len(ran) != 1 || !slices.Equal(ran[0], want) {
		t.Errorf("ran %q, want %q", ran, want)
	}
	if list := draftList(t); len(list) != 1 || list[0].ID != d.ID {
		t.Errorf("after a dry run: %+v", list)
	}
}

// A draft of more lines starts with its line breaks, like hagos "<text>".
func TestDraftArgsKeepLines(t *testing.T) {
	for _, c := range []struct {
		text string
		want []string
	}{
		{"try sqlite for the cache\nand drop redis", []string{"--work", "--", "try sqlite for the cache\nand drop redis"}},
		{"ENG-123 look at\n- the logs\n- the db", []string{"--work", "--", "ENG-123", "look at\n- the logs\n- the db"}},
		{"ENG-123", []string{"--work", "--", "ENG-123"}},
		{"https://linear.app/x/issue/ENG-1\nnotes", []string{"--work", "--", "https://linear.app/x/issue/ENG-1", "notes"}},
	} {
		got, err := draftArgs(draft.Draft{Text: c.text, Repo: "me/app"}, false)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%q: %q, %v; want %q", c.text, got, err, c.want)
		}
	}
	if got, _ := draftArgs(draft.Draft{Text: "x y", Repo: "me/app"}, true); !slices.Equal(got, []string{"--repo", "me/app", "--work", "--", "x y"}) {
		t.Errorf("with the repo: %q", got)
	}
	if _, err := draftArgs(draft.Draft{Text: "list"}, false); err == nil {
		t.Error("a draft that is only a command name starts")
	}
}
