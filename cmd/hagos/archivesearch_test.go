package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/phone"
	"github.com/haplydev/hagos/internal/proxy"
)

// saveArchived puts rec in the archive, removed on that day of December,
// with these files from .hagos.
func saveArchived(t *testing.T, rec archived, day int, files map[string]string) {
	t.Helper()
	rec.Removed = time.Date(2026, 12, day, 12, 0, 0, 0, time.UTC)
	dir := filepath.Join(archiveRoot(), rec.Repo, fmt.Sprintf("%s-202612%02d-120000", rec.Name, day))
	for name, text := range files {
		rec.Files = append(rec.Files, name)
		file := filepath.Join(dir, archiveFilesDir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(rec.Files)

	data, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, archiveRecord), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// foundIn are the places search finds args in, as <name>:<in>.
func foundIn(args ...string) []string {
	var got []string
	for _, r := range searchArchive(loadArchive(""), searchWords(args)) {
		for _, m := range r.Matches {
			got = append(got, r.Name+":"+m.In)
		}
	}
	return got
}

func TestSearchArchive(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	saveArchived(t, archived{Name: "header", Repo: "shop", Issue: &infoIssue{Kind: "linear", ID: "ENG-7"},
		PR:           &archivedPR{Number: 4, State: "MERGED", Title: "Drop the old header"},
		Task:         &fleet.EventTask{Kind: "prompt", Text: "make the top smaller"},
		YourMessages: []yourMessage{{Text: "No, NOT like that.\nKeep the Blåbær colour"}},
		Work:         workSummary{Commits: []workCommit{{Subject: "Drop the old header", Body: "It wrapped\non phones."}}},
		LastReply:    &infoReply{Text: "Shipped with a sticky bar."},
	}, 2, map[string]string{
		"learned.md":     "# Learned\n\n- the queue is slow\n- tests need TZ=UTC\n",
		"pr.md":          "# Drop the old header\n\nNobody clicked it.\n",
		"reviews/old.md": "## 1. Missing alt text\n",
		"prompt-x.md":    "how Hagos wants it: zebra\n",
		"build.log":      "zebra\n",
		"uploads/a.md":   "zebra\n",
	})
	saveArchived(t, archived{Name: "footer", Repo: "shop", PR: &archivedPR{Title: "Old links in the header and footer"}}, 5, nil)
	saveArchived(t, archived{Name: "run", Repo: "shop", Task: &fleet.EventTask{Text: "pick a giraffe", Labels: map[string]string{"loop": "shop/pick"}}}, 6, nil)

	for _, c := range []struct {
		args []string
		want []string
	}{
		// Newest first. The title is told once, not again from the commit and pr.md.
		{[]string{"old", "header"}, []string{"footer:title", "header:title"}},
		{[]string{"old header"}, []string{"header:title"}},
		{[]string{"OLD  header"}, []string{"header:title"}},
		{[]string{"eng-7"}, []string{"header:issue"}},
		{[]string{"smaller"}, []string{"header:task"}},
		{[]string{"BLÅBÆR"}, []string{"header:your_messages"}},
		{[]string{"that. keep"}, []string{"header:your_messages"}}, // over two lines
		{[]string{"wrapped on phones"}, []string{"header:commit"}},
		{[]string{"sticky"}, []string{"header:last_reply"}},
		{[]string{"clicked"}, []string{"header:pr.md"}},
		{[]string{"alt text"}, []string{"header:reviews/old.md"}},
		{[]string{"tz=utc"}, []string{"header:learned.md"}},
		{[]string{"queue", "tests"}, nil}, // two list items
		{[]string{"zebra"}, nil},          // a prompt, a log and an upload
		{[]string{"giraffe"}, nil},        // the task of a loop
	} {
		if got := foundIn(c.args...); !slices.Equal(got, c.want) {
			t.Errorf("search %q = %q, want %q", c.args, got, c.want)
		}
	}
}

// The record has the start of a long task; the task file has all of it.
func TestSearchLongTask(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	task := &fleet.EventTask{Text: "a long story…"}
	saveArchived(t, archived{Name: "long", Repo: "shop", Task: task}, 1, map[string]string{"task": "a long story with a giraffe"})
	saveArchived(t, archived{Name: "no-file", Repo: "shop", Task: task}, 2, nil)

	if got := foundIn("giraffe"); !slices.Equal(got, []string{"long:task"}) {
		t.Errorf("the end of the task: %q", got)
	}
	if got := foundIn("story"); !slices.Equal(got, []string{"no-file:task", "long:task"}) {
		t.Errorf("the start of the task: %q", got)
	}
}

// Your comments on the diff and your notes on the app are your words; the
// code and the page around them are not.
func TestSearchNotes(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	at := time.Now()
	comments := renderComments("you/x", []phone.DiffComment{
		{Path: "giraffe.go", Line: 3, Text: "No owls here.\nUse a list", Code: "zebra\n```\n> zebra"},
		{Path: "b.go", Line: 4, Text: "why a fox?"},
	}, at)
	picks := renderPicks(proxy.Picks{Notes: []proxy.Note{{Note: "bigger badger", HTML: "<p>\n> zebra</p>"}}}, nil, nil, []string{""}, at)
	saveArchived(t, archived{Name: "x", Repo: "shop"}, 1, map[string]string{
		"comments/1.md":    comments,
		"picks/1/notes.md": picks,
		"picks/1/other.md": "zebra",
	})

	for word, want := range map[string][]string{
		"owls here. use": {"x:comments/1.md"},
		"fox":            {"x:comments/1.md"},
		"badger":         {"x:picks/1/notes.md"},
		"zebra":          nil,
		"giraffe":        nil,
	} {
		if got := foundIn(word); !slices.Equal(got, want) {
			t.Errorf("search %q = %q, want %q", word, got, want)
		}
	}
}

func TestSearchMatchesLimit(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	saveArchived(t, archived{Name: "a", Repo: "shop"}, 1, map[string]string{"learned.md": "- owl 1\n- owl 2\n- owl 3\n- owl 4\n- owl 5\n- owl 5\n"})

	got := searchArchive(loadArchive(""), []string{"owl"})
	if len(got) != 1 || len(got[0].Matches) != searchMatches || got[0].More != 2 {
		t.Errorf("search = %+v, want %d matches and 2 more", got, searchMatches)
	}
}

func TestCutAround(t *testing.T) {
	long := strings.Repeat("ÆØÅ word ", 100)
	text := "owl first. " + long + "then the owl and the fox meet. " + long

	got := findWords(text, []string{"fox", "owl"})
	if len(got) != 1 || !strings.Contains(got[0], "the owl and the fox meet") {
		t.Fatalf("findWords = %q, want the place where both are", got)
	}
	if n := utf8.RuneCountInString(got[0]); n > searchTextMax || !strings.HasPrefix(got[0], "…") || !strings.HasSuffix(got[0], "…") {
		t.Errorf("%d characters: %q", n, got[0])
	}

	// At the very end, in one word that is longer than all we give, and in
	// text that is not UTF-8.
	for _, text := range []string{long + "owl", strings.Repeat("x", 1000) + "owl", strings.Repeat("\xff ", 500) + "owl"} {
		if got := findWords(text, []string{"owl"}); len(got) != 1 || !strings.HasSuffix(got[0], "owl") || utf8.RuneCountInString(got[0]) > searchTextMax {
			t.Errorf("findWords = %q, want the end", got)
		}
	}
}

func TestArchiveSearchCmd(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	a := &app{r: &git.Repo{Name: "shop"}}
	search := func(args ...string) string {
		t.Helper()
		return captureStdout(t, func() {
			if err := a.archiveCmd(append([]string{"search"}, args...)); err != nil {
				t.Error(err)
			}
		})
	}

	if out := search("owl"); !strings.Contains(out, "Nothing in shop's archive") {
		t.Errorf("empty archive: %s", out)
	}
	for _, args := range [][]string{{"search"}, {"search", " "}} {
		if err := a.archiveCmd(args); err == nil || !strings.Contains(err.Error(), "usage: hagos archive search") {
			t.Errorf("%q: %v, want the usage", args, err)
		}
	}

	saveArchived(t, archived{Name: "a", Repo: "shop", YourMessages: []yourMessage{{Text: "an \x1b[31mowl"}},
		PR: &archivedPR{Number: 4, URL: "https://github.com/o/shop/pull/4", State: "MERGED", Title: "Birds"}}, 1, nil)
	saveArchived(t, archived{Name: "secret", Repo: "private", YourMessages: []yourMessage{{Text: "owl"}}}, 2, nil)

	out := search("owl")
	want := "2026-12-01  shop/a-20261201-120000\n  Birds\n  https://github.com/o/shop/pull/4 (merged)\n  your messages: an [31mowl\n"
	if out != want {
		t.Errorf("search = %q, want %q (only this repo's)", out, want)
	}
	if out := search("fox"); !strings.Contains(out, "Nothing in 1 removed worktree has all of that") || !strings.Contains(out, "--all") {
		t.Errorf("nothing found: %s", out)
	}

	a.o.all = true
	if out := search("owl"); !strings.Contains(out, "private/secret-20261202-120000") || !strings.Contains(out, "shop/a-") {
		t.Errorf("--all: %s", out)
	}

	a.o.output = "json"
	var got struct{ Results []searchResult }
	if err := json.Unmarshal([]byte(search("owl")), &got); err != nil || len(got.Results) != 2 || got.Results[1].PR.Number != 4 || got.Results[1].Matches[0].In != "your_messages" {
		t.Errorf("-o json: %v %+v", err, got)
	}
	if out := search("fox"); strings.TrimSpace(out) != "{\n  \"results\": []\n}" {
		t.Errorf("nothing found with -o json: %s", out)
	}
}

func TestArchiveSearchShown(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	for day := 1; day <= searchShown+2; day++ {
		saveArchived(t, archived{Name: "owl", Repo: "shop"}, day, nil)
	}
	a := &app{}
	search := func() string {
		return captureStdout(t, func() {
			if err := a.archiveCmd([]string{"search", "owl"}); err != nil {
				t.Error(err)
			}
		})
	}

	out := search()
	if n := strings.Count(out, "shop/owl-"); n != searchShown || !strings.Contains(out, "2 older not shown") {
		t.Errorf("%d shown, want %d and a line about the other 2:\n%s", n, searchShown, out)
	}

	a.o.output = "json"
	if n := strings.Count(search(), `"id"`); n != searchShown+2 {
		t.Errorf("-o json gives %d, want all", n)
	}
}

// --repo is the archive of another repo, also one with no checkout here.
func TestArchiveRepoFlag(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	saveArchived(t, archived{Name: "here", Repo: "shop"}, 1, nil)
	saveArchived(t, archived{Name: "there", Repo: "gone"}, 2, nil)
	a := &app{r: &git.Repo{Name: "shop"}, o: options{repo: "gone"}}

	for _, args := range [][]string{{"list"}, {"search", "here"}, {"show", "there"}} {
		out := captureStdout(t, func() {
			if err := a.archiveCmd(args); err != nil {
				t.Error(args, err)
			}
		})
		if !strings.Contains(out, "there") || strings.Contains(out, "shop") {
			t.Errorf("%q --repo gone: %s", args, out)
		}
	}
	if err := a.archiveCmd([]string{"show", "here"}); err == nil {
		t.Error("show --repo gone found another repo's")
	}

	a.o.all = true
	if err := a.archiveCmd([]string{"search", "here"}); err == nil || !strings.Contains(err.Error(), "--all") {
		t.Errorf("--repo with --all: %v", err)
	}

	// A Mac's disk finds the folder gone as Gone too, but no record is in it.
	for _, repo := range []string{"nope", "Gone"} {
		a.o = options{repo: repo}
		if err := a.archiveCmd([]string{"search", "here"}); err == nil || !strings.Contains(err.Error(), repo) {
			t.Errorf("--repo %s: %v", repo, err)
		}
	}
}

// On another machine the command does not run in our repo, so it is told
// which one.
func TestArchiveOnMachine(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	ssh := filepath.Join(dir, "ssh")
	if err := os.WriteFile(ssh, []byte("#!/bin/sh\necho \"$*\" > "+calls+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HAGOS_SSH", ssh)
	t.Setenv("HAGOS_MACHINE", "mac")
	t.Setenv("HAGOS_PROTOCOL", "")
	cfg := config.Default()
	cfg.Machines = map[string]config.MachineConfig{"vm-1": {Target: "vm-1"}}

	for _, c := range []struct {
		argv []string
		repo *git.Repo
		want bool
	}{
		{[]string{"archive", "search", "owl"}, &git.Repo{Name: "shop"}, true},
		{[]string{"archive"}, &git.Repo{Name: "shop"}, true},
		{[]string{"archive", "show", "owl"}, &git.Repo{Name: "shop"}, false},
		{[]string{"archive", "search", "owl", "--all"}, &git.Repo{Name: "shop"}, false},
		{[]string{"archive", "search", "owl", "--repo", "ui"}, &git.Repo{Name: "shop"}, false},
		{[]string{"archive", "search", "owl"}, nil, false},
	} {
		argv := append(c.argv, "--on", "vm-1")
		o, err := parseArgs(argv)
		if err != nil {
			t.Fatal(err)
		}

		a := &app{o: o, r: c.repo, cfg: cfg}
		if routed, err := a.route(argv); !routed || err != nil {
			t.Fatalf("%q: route = %v, %v", argv, routed, err)
		}

		got, _ := os.ReadFile(calls)
		if !strings.Contains(string(got), "archive") || strings.Contains(string(got), "shop") != c.want {
			t.Errorf("%q in %v runs %s, want the repo in it: %v", argv, c.repo, got, c.want)
		}
	}
}
