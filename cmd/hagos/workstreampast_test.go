package main

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/workstream"
)

// past makes a workstream whose lead left notes, and ends it on day with a
// merged piece in each repo.
func (st *streamTest) past(name, goal, repos string, day time.Time) workstream.Workstream {
	st.t.Helper()
	st.must(goal, "-b", name, "--repos", repos, "--go")
	w := st.get(name)
	st.write(w, workstreamFile, "Notes of "+name+".", time.Now())
	st.must("end", name)

	st.change(name, func(w *workstream.Workstream) {
		w.Ended, w.Pieces = day, nil
		for repo := range strings.SplitSeq(repos, ",") {
			w.Pieces = append(w.Pieces, workstream.Piece{Repo: repo, Status: "merged"})
		}
	})
	return w
}

// wantEarlier starts a workstream with args, and looks for the names of the
// earlier ones in the lead's prompt, in that order.
func (st *streamTest) wantEarlier(name string, want []string, args ...string) string {
	st.t.Helper()
	out := st.must(append([]string{args[0], "-b", name}, args[1:]...)...)

	text := st.leadPrompt(st.get(name))
	line := ""
	for l := range strings.Lines(text) {
		if strings.HasPrefix(l, "- Earlier workstreams") {
			line = l
		}
	}
	var got []string
	for i, part := range strings.Split(line, "`") {
		if i%2 == 1 && !strings.HasPrefix(part, "hagos ") {
			got = append(got, part)
		}
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		st.t.Errorf("the lead of %s is told of %q, want %q:\n%s", name, got, want, line)
	}

	says := "reads      the plan and notes of " + strings.Join(want, ", ") + "\n"
	if strings.Contains(out, "reads  ") != (len(want) > 0) || (len(want) > 0 && !strings.Contains(out, says)) {
		st.t.Errorf("output, want %q:\n%s", says, out)
	}
	st.must("forget", name)
	return line
}

func TestLeadReadsEarlierWorkstreams(t *testing.T) {
	st := newStreamTest(t)
	day := time.Date(2026, 12, 3, 12, 0, 0, 0, time.Local)
	st.wantEarlier("first", nil, "something in the shop", "--repos", "shop,deploy")

	st.past("previews", "preview deploys\n\nfor each PR", "shop,deploy", day)
	line := st.wantEarlier("two", []string{"previews"}, "a faster rollout", "--repos", "shop,deploy,ui")
	if !strings.Contains(line, "`previews`: \"preview deploys for each PR\" (Dec 3). ") {
		t.Errorf("the line: %s", line)
	}

	// One repo of more says little, but it is all there is with one repo.
	st.wantEarlier("other", nil, "a faster rollout", "--repos", "shop,ui")
	st.wantEarlier("one", []string{"previews"}, "a faster rollout", "--repos", "shop")
	st.wantEarlier("goal", []string{"previews"}, "Preview deploys, for each PR of ours", "--repos", "ui")

	// The repo of --from is on the list already: still one repo.
	st.worktree("shop", "eng-1")
	st.wantEarlier("from", nil, "a faster rollout", "--repos", "shop,ui", "--from", "eng-1")

	// The lead can read it with the command it gets.
	st.must("a faster rollout", "-b", "now", "--repos", "shop,deploy")
	st.asLead(func() {
		if out := st.must("show", "previews"); !strings.Contains(out, "Notes of previews.") {
			t.Errorf("show previews, by another lead:\n%s", out)
		}
	})
	st.must("forget", "now")

	st.must("forget", "previews")
	st.wantEarlier("forgotten", nil, "a faster rollout", "--repos", "shop,deploy")
	st.wantEarlier("like", []string{"previews"}, "a faster rollout", "--like", "previews") // you ask for it
}

func TestLeadReadsNewestWorkstreams(t *testing.T) {
	st := newStreamTest(t)
	day := time.Date(2026, 12, 3, 12, 0, 0, 0, time.Local)
	for i, name := range []string{"a", "c", "b", "d"} {
		st.past(name, "work number "+name, "shop,ui", day.AddDate(0, 0, i))
	}
	st.wantEarlier("newest", []string{"d", "b", "c"}, "the next thing", "--repos", "shop,ui")
	st.wantEarlier("like", []string{"a", "d", "b"}, "the next thing", "--like", "a")

	// Nothing to read: its folder is not in the archive any more.
	if err := os.RemoveAll(archiveRoot()); err != nil {
		t.Fatal(err)
	}
	st.wantEarlier("gone", nil, "the next thing", "--repos", "shop,ui")

	// One that runs counts when its lead wrote something.
	st.must("the big one", "-b", "big", "--repos", "shop,ui")
	st.wantEarlier("empty", nil, "the next thing", "--repos", "shop,ui")
	st.write(st.get("big"), planFile, "First ui.\nrepos: shop, ui\n", time.Now())
	if line := st.wantEarlier("running", []string{"big"}, "the next thing", "--repos", "shop,ui"); !strings.Contains(line, "), has not ended. ") {
		t.Errorf("the line: %s", line)
	}

	// A dry run says it too, and makes nothing.
	out := st.must("-n", "the next thing", "-b", "dry", "--repos", "shop,ui")
	if !strings.Contains(out, "reads      the plan and notes of big\n") {
		t.Errorf("dry run:\n%s", out)
	}
}

func TestSameRepoNow(t *testing.T) {
	old := workstream.Repo{Name: "ui", Path: "/r/ui", GitHub: "acme/ui", Root: "abc"}
	for _, c := range []struct {
		what string
		repo workstream.Repo
		want bool
	}{
		{"the same", old, true},
		{"moved and renamed", workstream.Repo{Name: "design", Path: "/r/design", GitHub: "new/design", Root: "abc"}, true},
		{"another clone, with a new history", workstream.Repo{Name: "ui2", Path: "/r/ui2", GitHub: "Acme/UI", Root: "def"}, true},
		{"another repo with its name", workstream.Repo{Name: "ui", Path: "/r/other/ui", GitHub: "other/ui", Root: "def"}, false},
		{"both know nothing but a path", workstream.Repo{Name: "x", Path: "/r/x"}, false},
	} {
		if got := sameRepoNow(c.repo, old); got != c.want {
			t.Errorf("%s: %v", c.what, got)
		}
	}
	if sameRepoNow(workstream.Repo{Name: "a", Path: "/r/a"}, workstream.Repo{Name: "b", Path: "/r/b"}) {
		t.Error("two repos with no origin and no commit are the same")
	}
}

// A lead that starts again has its own plan and notes.
func TestLeadAgainReadsItsOwn(t *testing.T) {
	st := newStreamTest(t)
	st.past("previews", "preview deploys", "shop,deploy", time.Now())
	st.must("a faster rollout", "-b", "now", "--repos", "shop,deploy")

	var task Task
	carryStream(&task, st.get("now").Lead)
	if note := task.Stream.note(); !task.Stream.Again || strings.Contains(note, "Earlier workstreams") || !strings.Contains(note, "a later workstream with these repos should know") {
		t.Errorf("the note:\n%s", note)
	}
}
