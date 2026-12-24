package main

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/phone"
	"github.com/haplydev/hagos/internal/sent"
)

func commentFiles(wt string) []string {
	files, _ := filepath.Glob(filepath.Join(wt, commentsDir, "*.md"))
	return files
}

func sampleComments() []phone.DiffComment {
	return []phone.DiffComment{
		{Path: "a.go", Line: 12, End: 14, Code: "x := 1\n```\n## Comment 9\n> not mine", Text: "Why 1?\n\n## Comment 8"},
		{Path: "old.go", Line: 3, Old: true, Code: "gone()", Text: "Keep this."},
	}
}

// The comments go into a file, the agent gets one line that names it, and
// the Chat tab shows them as a card.
func TestPhoneComment(t *testing.T) {
	_, wt, _ := gitRepoWithOrigin(t)
	tg := diffTarget(t, wt)
	h := newPromptMux("idle")

	msg, err := (&app{h: h}).phoneComment(tg, &h.author, sampleComments())
	if err != nil {
		t.Fatal(err)
	}

	if msg != "Sent 2 comments to claude in feat." {
		t.Errorf("message = %q", msg)
	}
	files := commentFiles(wt)
	if len(files) != 1 || len(h.prompts) != 1 {
		t.Fatalf("files %v, prompts %v", files, h.prompts)
	}
	rel, _ := filepath.Rel(wt, files[0])
	prompt := strings.TrimPrefix(h.prompts[0], "w1:p1: ")
	if !strings.Contains(prompt, rel) || strings.Contains(prompt, "\n") || strings.Contains(prompt, "Why 1?") {
		t.Errorf("prompt = %q", prompt)
	}
	if from := sent.Sources(tg.path)[sent.Hash(prompt)]; from != sent.FromComments {
		t.Errorf("recorded as %q", from)
	}

	chat := &chatLog{dir: tg.path}
	m := phone.Message{From: "you", Text: prompt}
	chat.addCard(&m)
	if m.Card == nil || m.Card.Kind != phone.CardComments || len(m.Card.Items) != 2 {
		t.Fatalf("card = %+v", m.Card)
	}
	if it := m.Card.Items[0]; it.Where != "a.go:12-14" || it.Text != "Why 1?\n\n## Comment 8" {
		t.Errorf("first = %+v", it)
	}
	if it := m.Card.Items[1]; !strings.HasPrefix(it.Where, "old.go:3 (removed") || it.Text != "Keep this." {
		t.Errorf("second = %+v", it)
	}

	// Herdr may not show it as working yet.
	if _, err := (&app{h: h}).phoneComment(tg, &h.author, sampleComments()); err == nil || !strings.Contains(err.Error(), "just now") {
		t.Errorf("right after: %v", err)
	}
}

// When it cannot go out, the app hears why and keeps the comments, and no
// file stays.
func TestPhoneCommentRefused(t *testing.T) {
	_, wt, _ := gitRepoWithOrigin(t)
	tg := diffTarget(t, wt)

	for status, want := range map[string]string{
		"working": "still working; send the comments again when it is done",
		"blocked": "waiting for your input",
	} {
		h := newPromptMux(status)
		_, err := (&app{h: h}).phoneComment(tg, &h.author, sampleComments())
		if _, ok := errors.AsType[phone.CommentRefusal](err); !ok || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", status, err)
		}
		if len(h.prompts) > 0 {
			t.Errorf("%s: sent %v", status, h.prompts)
		}
	}

	unlock, err := lockComments(tg)
	if err != nil {
		t.Fatal(err)
	}
	h := newPromptMux("idle")
	if _, err := (&app{h: h}).phoneComment(tg, &h.author, sampleComments()); err == nil || !strings.Contains(err.Error(), "right now") {
		t.Errorf("two at once: %v", err)
	}
	unlock()

	fails := &pickMux{promptMux: newPromptMux("idle"), fail: errors.New("herdr is gone")}
	if _, err := (&app{h: fails}).phoneComment(tg, &fails.author, sampleComments()); err == nil || !strings.Contains(err.Error(), "herdr is gone") {
		t.Errorf("failed send: %v", err)
	}
	if files := commentFiles(wt); len(files) > 0 {
		t.Errorf("left behind: %v", files)
	}
	// The same comments go out on the next try.
	if _, err := (&app{h: h}).phoneComment(tg, &h.author, sampleComments()); err != nil {
		t.Errorf("next try: %v", err)
	}
}

// An agent that works in another folder than the checkout gets the whole
// path, and old comments do not pile up in a main checkout.
func TestCommentsInMainCheckout(t *testing.T) {
	primary, _, _ := gitRepoWithOrigin(t)
	tg := diffTarget(t, primary)
	writeFile(t, primary, commentsDir+"/old.md", "x")
	writeFile(t, primary, commentsDir+"/new.md", "x")
	long := time.Now().Add(-commentsKept - time.Hour)
	if err := os.Chtimes(filepath.Join(primary, commentsDir, "old.md"), long, long); err != nil {
		t.Fatal(err)
	}
	h := newPromptMux("idle")
	h.author.Cwd = filepath.Join(primary, "sub")

	if _, err := (&app{h: h}).phoneComment(tg, &h.author, sampleComments()); err != nil {
		t.Fatal(err)
	}

	files := commentFiles(primary)
	if len(files) != 2 || slices.ContainsFunc(files, func(f string) bool { return filepath.Base(f) == "old.md" }) {
		t.Errorf("files = %v", files)
	}
	if !strings.Contains(h.prompts[0], filepath.Join(tg.path, commentsDir)) {
		t.Errorf("prompt = %q", h.prompts[0])
	}
	if out, _ := git.Run(primary, "status", "--porcelain"); strings.Contains(out, ".hagos") {
		t.Errorf("git sees Hagos' files: %q", out)
	}
}

// fakeHunk has one open diff, in repo, with notes.
type fakeHunk struct {
	repo      string
	notes     string // the comments, as JSON
	review    func() // runs while hunk gives the patches
	reviewErr error
	rmErr     error
	calls     []string
}

func (f *fakeHunk) use(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "hunk"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	old := runHunk
	t.Cleanup(func() { runHunk = old })
	runHunk = func(args ...string) (string, error) {
		call := strings.Join(args, " ")
		f.calls = append(f.calls, call)
		switch {
		case call == "session list --json":
			return `{"sessions":[{"sessionId":"other","repoRoot":"/elsewhere"},{"sessionId":"s1","repoRoot":"` + f.repo + `"}]}`, nil
		case strings.HasPrefix(call, "session comment list s1 "):
			return `{"comments":[` + f.notes + `]}`, nil
		case call == "session review s1 --include-patch --json":
			if f.review != nil {
				f.review()
			}
			return hunkReview, f.reviewErr
		case strings.HasPrefix(call, "session comment rm s1 "):
			return "{}", f.rmErr
		}
		t.Errorf("hunk %s", call)
		return "", errors.New("unexpected")
	}
}

// commentsMux knows which workspace the worktree is in.
type commentsMux struct {
	*promptMux
	path string
}

func (m commentsMux) Workspaces() ([]mux.Workspace, error) {
	return []mux.Workspace{{WorkspaceID: "w1", Worktree: &mux.WorkspaceWorktree{CheckoutPath: m.path, IsLinked: true}}}, nil
}

// The comments are newer than the files of the test.
const hunkSample = `{"noteId":"user:1","filePath":"a.txt","newRange":[1,2],"body":"Both\nlines","createdAt":"2999-01-01T10:00:00.123Z"},
	{"noteId":"user:2","filePath":"new.txt","oldRange":[20,20],"body":"Why?","createdAt":"2999-01-01T10:00:00.123Z"}`

// hunkReview has a file that was moved: base has no new.txt.
const hunkReview = `{"review":{"files":[
	{"path":"a.txt","patch":"diff --git a/a.txt b/a.txt\n--- a/a.txt\n+++ b/a.txt\n@@ -1 +1,3 @@\n-a\n+one\n+two\n+three\n"},
	{"path":"new.txt","previousPath":"old.txt","patch":"diff --git a/old.txt b/new.txt\nrename from old.txt\nrename to new.txt\n--- a/old.txt\n+++ b/new.txt\n@@ -2,2 +2,2 @@ x\n two\n-three\n+drei\n@@ -19,3 +19,2 @@ y\n nineteen\n-bye\n last\n"}]}}`

func TestCommentsCmd(t *testing.T) {
	_, wt, _ := gitRepoWithOrigin(t)
	tg := diffTarget(t, wt)
	hunk := &fakeHunk{repo: tg.path, notes: hunkSample}
	hunk.use(t)
	comments := func(h *promptMux, o options) (string, error) {
		var err error
		out := captureStdout(t, func() { err = (&app{h: commentsMux{h, tg.path}, r: tg.repo, o: o}).commentsCmd(nil) })
		return out, err
	}

	// --show only prints them.
	h := newPromptMux("working")
	out, err := comments(h, options{show: true})
	if err != nil || !strings.Contains(out, "> Both\n> lines\n") || !strings.Contains(out, "a.txt:1-2") ||
		!strings.Contains(out, "one\ntwo\n") || !strings.Contains(out, "new.txt:20 (removed") || !strings.Contains(out, "\nbye\n") {
		t.Errorf("--show: %v\n%s", err, out)
	}
	if slices.ContainsFunc(hunk.calls, func(c string) bool { return strings.Contains(c, " rm ") }) {
		t.Errorf("--show removed them: %v", hunk.calls)
	}

	// A busy agent: they stay in hunk.
	if _, err := comments(h, options{}); err == nil || !strings.Contains(err.Error(), "run hagos comments feat when it is done") {
		t.Errorf("busy: %v", err)
	}

	// You send them, and they leave the tab.
	h = newPromptMux("idle")
	out, err = comments(h, options{})
	if err != nil || out != "Sent 2 comments to claude in feat.\n" || len(h.prompts) != 1 {
		t.Errorf("send: %v, %q, prompts %v", err, out, h.prompts)
	}
	files := commentFiles(wt)
	if len(files) != 1 {
		t.Errorf("files = %v", files)
	}
	if last := hunk.calls[len(hunk.calls)-2:]; !slices.Equal(last, []string{"session comment rm s1 user:1", "session comment rm s1 user:2"}) {
		t.Errorf("after the send: %v", last)
	}

	// The agent asks for them itself.
	h.here, h.prompts = "w1:p1", nil
	out, err = comments(h, options{})
	if err != nil || len(h.prompts) > 0 || !strings.Contains(out, "> Why?") {
		t.Errorf("from the agent: %v, prompts %v\n%s", err, h.prompts, out)
	}
	// They are out of hunk now, so they are in a file too.
	file := regexp.MustCompile(`\.hagos/comments/\S+\.md`).FindString(out)
	if text, err := git.ReadIn(wt, file); err != nil || !strings.Contains(string(text), "> Why?") {
		t.Errorf("the file %q: %v\n%s", file, err, text)
	}

	hunk.rmErr = errors.New("no such comment")
	h.here = ""
	if _, err := comments(h, options{}); err == nil || !strings.Contains(err.Error(), "they are still in hunk") {
		t.Errorf("cannot take them out: %v", err)
	}
}

func TestCommentsCmdNothing(t *testing.T) {
	_, wt, _ := gitRepoWithOrigin(t)
	tg := diffTarget(t, wt)
	h := newPromptMux("idle")
	a := &app{h: commentsMux{h, tg.path}, r: tg.repo}

	(&fakeHunk{repo: tg.path}).use(t)
	var err error
	out := captureStdout(t, func() { err = a.commentsCmd(nil) })
	if err != nil || !strings.Contains(out, "No comments in the diff tab of feat.") || len(h.prompts) > 0 {
		t.Errorf("no comments: %v, %q", err, out)
	}

	(&fakeHunk{repo: "/nowhere"}).use(t)
	if err := a.commentsCmd(nil); err == nil || !strings.HasSuffix(err.Error(), "no diff is open in feat; run this in a tab there: hunk diff") {
		t.Errorf("no diff open: %v", err)
	}
	if err := setDiffBase(tg, true); err != nil {
		t.Fatal(err)
	}
	if err := a.commentsCmd(nil); err == nil || !strings.HasSuffix(err.Error(), diffCommand) {
		t.Errorf("no diff open, with a base: %v", err)
	}
}

// The agent starts to work while hunk answers: the comments stay in hunk.
func TestCommentsCmdLateStatus(t *testing.T) {
	_, wt, _ := gitRepoWithOrigin(t)
	tg := diffTarget(t, wt)
	h := newPromptMux("idle")
	hunk := &fakeHunk{repo: tg.path, notes: hunkSample, review: func() { h.author.AgentStatus = "working" }}
	hunk.use(t)

	err := (&app{h: commentsMux{h, tg.path}, r: tg.repo}).commentsCmd(nil)

	if err == nil || !strings.Contains(err.Error(), "still working") || len(h.prompts) > 0 {
		t.Errorf("%v, prompts %v", err, h.prompts)
	}
	if slices.ContainsFunc(hunk.calls, func(c string) bool { return strings.Contains(c, " rm ") }) {
		t.Errorf("removed them: %v", hunk.calls)
	}
}

// hunk keeps the number of a comment when the file changes under it. Then the
// code on that number is not what the comment is about.
func TestHunkCommentsStale(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.txt", "one\n")
	written := time.Now().Add(-time.Minute)
	if err := os.Chtimes(filepath.Join(dir, "a.txt"), written, written); err != nil {
		t.Fatal(err)
	}
	const patch = "@@ -1 +1 @@\n-old\n+one\n"
	at := func(d time.Duration) string { return written.Add(d).UTC().Format("2006-01-02T15:04:05.000Z") }

	for name, c := range map[string]struct {
		note  hunkNote
		stale bool
		code  string
	}{
		"newer than the file":    {hunkNote{Path: "a.txt", NewRange: []int{1, 1}, Created: at(time.Second)}, false, "one"},
		"older than the file":    {hunkNote{Path: "a.txt", NewRange: []int{1, 1}, Created: at(-time.Second)}, true, ""},
		"no time":                {hunkNote{Path: "a.txt", NewRange: []int{1, 1}}, true, ""},
		"added line, file gone":  {hunkNote{Path: "b.txt", NewRange: []int{1, 1}, Created: at(0)}, true, ""},
		"removed line of a file": {hunkNote{Path: "b.txt", OldRange: []int{1, 1}, Created: at(0)}, false, "old"},
	} {
		c.note.patch = patch
		got := hunkComments(dir, []hunkNote{c.note})
		if got[0].Stale != c.stale || got[0].Code != c.code {
			t.Errorf("%s: stale %v, code %q", name, got[0].Stale, got[0].Code)
		}
		if text := renderComments("feat", got, written); strings.Contains(text, "may have changed") != c.stale {
			t.Errorf("%s:\n%s", name, text)
		}
	}
}

// Without the code, the file and the line still say what a comment is about.
func TestCommentsCmdNoPatch(t *testing.T) {
	_, wt, _ := gitRepoWithOrigin(t)
	tg := diffTarget(t, wt)
	(&fakeHunk{repo: tg.path, notes: hunkSample, reviewErr: errors.New("hunk did not answer in 10s")}).use(t)
	h := newPromptMux("idle")

	var err error
	out := captureStdout(t, func() { err = (&app{h: commentsMux{h, tg.path}, r: tg.repo}).commentsCmd(nil) })

	if err != nil || out != "Sent 2 comments to claude in feat.\n" || len(h.prompts) != 1 {
		t.Errorf("%v, %q, prompts %v", err, out, h.prompts)
	}
}

// Code from a file cannot send commands to your terminal.
func TestCommentsCmdShowIsSafe(t *testing.T) {
	_, wt, _ := gitRepoWithOrigin(t)
	tg := diffTarget(t, wt)
	(&fakeHunk{repo: tg.path, notes: `{"noteId":"user:1","filePath":"a\u001b]0;x\u0007.txt","newRange":[1,1],"body":"Hi"}`}).use(t)

	var err error
	out := captureStdout(t, func() {
		err = (&app{h: commentsMux{newPromptMux("idle"), tg.path}, r: tg.repo, o: options{show: true}}).commentsCmd(nil)
	})

	if err != nil || strings.ContainsAny(out, "\x1b\a") || !strings.Contains(out, "a]0;x.txt:1") {
		t.Errorf("%v, %q", err, out)
	}
}

func TestPatchCode(t *testing.T) {
	const patch = "diff --git a/a b/a\n--- a/a\n+++ b/a\n@@ -3,4 +3,4 @@ f\n three\n-- four\n+++ vier\n\n six\n@@ -20 +20,2 @@\n-old\n+new\n+@@ -1 +1 @@\n\\ No newline at end of file\n"
	const link = "diff --git a/a b/a\n--- a/a\n+++ /dev/null\n@@ -1 +0,0 @@\n-text\ndiff --git a/a b/a\n--- /dev/null\n+++ b/a\n@@ -0,0 +1 @@\n+target\n"
	for _, c := range []struct {
		patch       string
		old         bool
		first, last int
		want        string
	}{
		{patch, false, 3, 4, "three\n++ vier"},
		{patch, true, 4, 4, "- four"},
		{patch, false, 5, 6, "\nsix"},
		{patch, true, 20, 20, "old"},
		{patch, false, 20, 21, "new\n@@ -1 +1 @@"},
		{patch, false, 10, 12, ""},
		{link, true, 1, 1, "text"},
		{link, false, 1, 1, "target"},
		{"", false, 1, 1, ""},
	} {
		if got := patchCode(c.patch, c.old, c.first, c.last); got != c.want {
			t.Errorf("lines %d-%d, old %v: %q, want %q", c.first, c.last, c.old, got, c.want)
		}
	}
}

// A comment with no line is about the file, not about a line 0.
func TestCommentsCmdOnFile(t *testing.T) {
	_, wt, _ := gitRepoWithOrigin(t)
	tg := diffTarget(t, wt)
	(&fakeHunk{repo: tg.path, notes: `{"noteId":"user:1","filePath":"a.txt","body":"Split this file."}`}).use(t)

	var err error
	out := captureStdout(t, func() {
		err = (&app{h: commentsMux{newPromptMux("idle"), tg.path}, r: tg.repo, o: options{show: true}}).commentsCmd(nil)
	})

	if err != nil || !strings.Contains(out, "\na.txt\n") || strings.Contains(out, "removed") {
		t.Errorf("%v\n%s", err, out)
	}
}

// While comments go to the agent, a second run sends nothing. --show may run.
func TestCommentsCmdAtOnce(t *testing.T) {
	_, wt, _ := gitRepoWithOrigin(t)
	tg := diffTarget(t, wt)
	hunk := &fakeHunk{repo: tg.path, notes: hunkSample}
	hunk.use(t)
	h := newPromptMux("idle")
	a := &app{h: commentsMux{h, tg.path}, r: tg.repo}
	unlock, err := lockComments(tg)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()

	if err := a.commentsCmd(nil); err == nil || !strings.Contains(err.Error(), "right now; try again") {
		t.Errorf("second run: %v", err)
	}
	if len(h.prompts) > 0 || len(hunk.calls) > 0 {
		t.Errorf("sent %v, asked hunk %v", h.prompts, hunk.calls)
	}

	a.o.show = true
	captureStdout(t, func() { err = a.commentsCmd(nil) })
	if err != nil {
		t.Errorf("--show: %v", err)
	}
}

// hunk writes to a pipe without waiting for it, so only what fits in the pipe
// arrives. Give it a file.
func TestRunHunk(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("TMPDIR", t.TempDir())
	fake := func(script string) {
		if err := os.WriteFile(filepath.Join(bin, "hunk"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	fake(`[ -p /dev/stdout ] && { echo cut; exit; }; echo "all of $*"`)
	if out, err := runHunk("session", "list"); err != nil || out != "all of session list\n" {
		t.Errorf("output = %q, %v", out, err)
	}

	fake("echo 'hunk: No active session' >&2; echo more >&2; exit 1")
	if _, err := runHunk(); err == nil || err.Error() != "No active session" {
		t.Errorf("error = %v", err)
	}
	fake("exit 3")
	if _, err := runHunk(); err == nil || err.Error() != "exit status 3" {
		t.Errorf("error with no text = %v", err)
	}

	fake("sleep 20 & echo fine")
	start := time.Now()
	if out, err := runHunk(); err != nil || out != "fine\n" || time.Since(start) > 8*time.Second {
		t.Errorf("hunk's daemon holds stderr: %q, %v after %s", out, err, time.Since(start))
	}

	if left, _ := os.ReadDir(os.Getenv("TMPDIR")); len(left) > 0 {
		t.Errorf("left %v", left)
	}
}
