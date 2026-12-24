package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/phone"
)

func diffTarget(t *testing.T, wt string) *target {
	t.Helper()
	r, err := git.Find(wt)
	if err != nil {
		t.Fatal(err)
	}
	return &target{repo: r, cfg: config.Default(), path: r.Checkout, branch: r.Branch, ws: "w1"}
}

func writeFile(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := git.WriteIn(dir, name, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Commits, edits and new files, with names git writes in its own way.
func TestAgentDiff(t *testing.T) {
	primary, wt, run := gitRepoWithOrigin(t)
	for name, text := range map[string]string{
		"moved.txt": "same\n", "gone.txt": "bye\n", "pic.bin": "\x00\x01", "blåbær og te.txt": "a\n", "kind.txt": "a file\n",
	} {
		writeFile(t, wt, name, text)
	}
	run(wt, "add", ".")
	run(wt, "commit", "-qm", "More files")
	run(wt, "push", "-q", "origin", "HEAD:main")
	run(primary, "fetch", "-q")

	// A config that changes how diffs look must not matter.
	for _, kv := range [][2]string{{"diff.noprefix", "true"}, {"diff.mnemonicPrefix", "true"}, {"color.diff", "always"}, {"diff.suppressBlankEmpty", "true"}} {
		run(primary, "config", kv[0], kv[1])
	}
	run(wt, "mv", "moved.txt", "new name.txt")
	run(wt, "rm", "-q", "gone.txt")
	run(wt, "commit", "-qam", "Move and remove")
	writeFile(t, wt, "a.txt", "a\ndiff --git a/fake b/fake\n")
	writeFile(t, wt, "pic.bin", "\x00\x02")
	writeFile(t, wt, "blåbær og te.txt", "b\n")
	writeFile(t, wt, "tab\tand \"quote\".txt", "new\n")
	writeFile(t, wt, ".env", "SECRET=1\n")
	writeFile(t, wt, ".hagos/task", "the task\n")
	os.Remove(filepath.Join(wt, "kind.txt"))
	os.Symlink("a.txt", filepath.Join(wt, "kind.txt"))

	d, err := agentDiff(diffTarget(t, wt))
	if err != nil {
		t.Fatal(err)
	}

	if d.Name != "feat" || d.Base != "main" || d.Review != nil {
		t.Errorf("diff = %q against %q, review %v", d.Name, d.Base, d.Review)
	}
	files := map[string]phone.DiffFile{}
	for _, f := range d.Files {
		files[f.Path] = f
		if !strings.HasPrefix(f.Patch, "diff --git ") || f.TooBig {
			t.Errorf("%s has the patch %q", f.Path, f.Patch)
		}
	}
	if len(files) != 7 {
		t.Errorf("files = %v", files)
	}
	if f := files["a.txt"]; f.Added != 1 || f.Deleted != 0 || !strings.HasSuffix(f.Patch, "--- a/a.txt\n+++ b/a.txt\n@@ -1 +1,2 @@\n a\n+diff --git a/fake b/fake\n") {
		t.Errorf("a.txt = %+v", f)
	}
	if f := files["new name.txt"]; f.Old != "moved.txt" || !strings.Contains(f.Patch, "rename to new name.txt") {
		t.Errorf("moved = %+v", f)
	}
	if f := files["gone.txt"]; f.Deleted != 1 {
		t.Errorf("removed = %+v", f)
	}
	if f := files["pic.bin"]; !f.Binary || f.Added != 0 {
		t.Errorf("binary = %+v", f)
	}
	if f := files["blåbær og te.txt"]; f.Added != 1 || !strings.Contains(f.Patch, "+++ b/blåbær og te.txt") {
		t.Errorf("name with letters like å = %+v", f)
	}
	if f := files["tab\tand \"quote\".txt"]; f.Added != 1 {
		t.Errorf("name with a tab = %+v", f)
	}
	if f := files["kind.txt"]; strings.Count(f.Patch, "diff --git ") != 2 {
		t.Errorf("a file that is now a link = %+v", f)
	}
}

// Git does not read a file whose time and size are as in the index, unless
// the index is as old as the file: then the edit may be from the same second.
// So the copy of the index needs the time of the real one.
func TestAgentDiffSameSecond(t *testing.T) {
	_, wt, run := gitRepoWithOrigin(t)
	run(wt, "config", "core.trustctime", "false")
	file := filepath.Join(wt, "a.txt")

	second := time.Now().Add(-time.Hour).Truncate(time.Second)
	stamp := func(path string) {
		t.Helper()
		if err := os.Chtimes(path, second, second); err != nil {
			t.Fatal(err)
		}
	}

	stamp(file)
	run(wt, "add", "a.txt")
	index, err := git.Run(wt, "rev-parse", "--path-format=absolute", "--git-path", "index")
	if err != nil {
		t.Fatal(err)
	}
	stamp(index)
	if err := os.WriteFile(file, []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stamp(file)

	d, err := agentDiff(diffTarget(t, wt))
	if err != nil {
		t.Fatal(err)
	}

	if len(d.Files) != 1 || !strings.Contains(d.Files[0].Patch, "+b\n") {
		t.Errorf("files = %+v", d.Files)
	}
}

// Looking at the diff leaves nothing behind in the repo.
func TestAgentDiffLeavesNothing(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	primary, wt, _ := gitRepoWithOrigin(t)
	writeFile(t, wt, "new.txt", "brand new, and never added\n")
	count := func() string {
		out, err := git.Run(primary, "count-objects")
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := count()

	d, err := agentDiff(diffTarget(t, wt))
	if err != nil || len(d.Files) != 1 {
		t.Fatalf("diff = %+v, %v", d, err)
	}

	if after := count(); after != before {
		t.Errorf("objects in the repo: %s, before %s", after, before)
	}
	if out, _ := git.Run(wt, "status", "--porcelain", "new.txt"); out != "?? new.txt" {
		t.Errorf("status = %q", out)
	}
	if left, _ := filepath.Glob(filepath.Join(tmp, "hagos-diff-*")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestAgentDiffEmpty(t *testing.T) {
	_, wt, _ := gitRepoWithOrigin(t)
	d, err := agentDiff(diffTarget(t, wt))
	if err != nil || d.Files == nil || len(d.Files) != 0 {
		t.Errorf("no change: %+v, %v", d, err)
	}

	dir := t.TempDir()
	if _, err := git.Run(dir, "init", "-q", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	if _, err := agentDiff(diffTarget(t, dir)); err == nil || !strings.Contains(err.Error(), "no commits yet") {
		t.Errorf("a new repo: %v", err)
	}
}

// A filter that git started may hold the output open after git is gone.
func TestOutputUpTo(t *testing.T) {
	for _, c := range []struct {
		script string
		limit  int64
		want   string
		cut    bool
		err    string
	}{
		{"echo hello", 0, "hello\n", false, ""},
		{"echo hello", 6, "hello\n", false, ""},
		{"echo hello", 5, "hello", true, ""},
		{"yes", 10, "y\ny\ny\ny\ny\n", true, ""},
		{"sleep 20 & echo hello", 0, "hello\n", false, ""},
		{"echo bad >&2; echo more >&2; exit 1", 10, "", false, "bad"},
		{"sleep 20 & sleep 20", 0, "", false, "signal: killed"},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		start := time.Now()

		out, cut, err := outputUpTo(exec.CommandContext(ctx, "sh", "-c", c.script), c.limit)

		cancel()
		got := ""
		if err != nil {
			got = err.Error()
		}
		if out != c.want || cut != c.cut || got != c.err {
			t.Errorf("%s, up to %d: %q, cut %v, %v", c.script, c.limit, out, cut, err)
		}
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("%s took %s", c.script, took)
		}
	}
}

func TestParseDiffCut(t *testing.T) {
	const head = "1\t0\ta\x001\t0\tb\x00\x00"
	const a, b = "diff --git a/a b/a\n+x\n", "diff --git a/b b/b\n+y\n"

	files, err := parseDiff(head+a+b, false)
	if err != nil || len(files) != 2 || files[0].Patch != a || files[1].Patch != b {
		t.Errorf("whole: %+v, %v", files, err)
	}

	files, err = parseDiff(head+a+b[:len(b)-2], true)
	if err != nil || files[0].Patch != a || files[1].Patch != "" || !files[1].TooBig {
		t.Errorf("cut: %+v, %v", files, err)
	}

	for _, bad := range []string{"1\t0\ta", "what\x00\x00", "0\t0\t\x00old\x00", head + a, head + a + b + "diff --git a/c b/c\n"} {
		if files, err := parseDiff(bad, false); err == nil {
			t.Errorf("%q gave %+v", bad, files)
		}
	}
}

func TestLeaveOutBig(t *testing.T) {
	size := func(n int) phone.DiffFile { return phone.DiffFile{Patch: strings.Repeat("x", n)} }
	left := func(files []phone.DiffFile) (out []int) {
		leaveOutBig(files)
		for i, f := range files {
			if f.TooBig {
				out = append(out, i)
			}
		}
		return out
	}

	if got := left([]phone.DiffFile{size(10), size(diffFileMax + 1), size(diffFileMax)}); !slices.Equal(got, []int{1}) {
		t.Errorf("one big file: left out %v", got)
	}
	many := []phone.DiffFile{size(5)}
	for range diffTotalMax/diffFileMax + 1 {
		many = append(many, size(diffFileMax))
	}
	if got := left(many); len(got) != 2 || slices.Contains(got, 0) {
		t.Errorf("too much together: left out %v", got)
	}
}

func TestPlaceOf(t *testing.T) {
	for where, want := range map[string]struct {
		path      string
		line, end int
	}{
		"path/to/file.py:120-140":     {"path/to/file.py", 120, 140},
		"a.go:12":                     {"a.go", 12, 12},
		"./a.go:12:5":                 {"a.go", 12, 12},
		"a.go:3; b.go:9":              {"a.go", 3, 3},
		"a.go:12, 30":                 {"a.go", 12, 12},
		"a.go, b.go:9":                {"a.go", 0, 0},
		"a.go:140-120":                {"a.go", 140, 140},
		"my docs/read me.md:4–6":      {"my docs/read me.md", 4, 6},
		"the whole PR":                {"the whole PR", 0, 0},
		"a.go:99999999999999999999-1": {"a.go", 1<<63 - 1, 1<<63 - 1},
		"":                            {},
	} {
		if path, line, end := placeOf(where); path != want.path || line != want.line || end != want.end {
			t.Errorf("%q = %q %d-%d", where, path, line, end)
		}
	}
}

// The review's findings come with the diff, and it says when the branch
// changed after the review.
func TestReviewOnDiff(t *testing.T) {
	_, wt, _ := gitRepoWithOrigin(t)
	writeFile(t, wt, "a.txt", "a\nb\n")
	writeFile(t, wt, reviewFile, "# Review\n\nTwo things.\n\n## 1. Wrong letter\n**Severity:** high · **Where:** `a.txt:2`\n\nIt is c.\n\n## 2. No tests\n**Severity:** low · **Where:** `-`\n")
	tg := diffTarget(t, wt)

	rv := reviewOnDiff(tg)
	if rv == nil || rv.Outdated || len(rv.Findings) != 2 {
		t.Fatalf("review = %+v", rv)
	}
	if f := rv.Findings[0]; f.Title != "Wrong letter" || f.Severity != "high" || f.Path != "a.txt" || f.Line != 2 || f.Text != "It is c." {
		t.Errorf("finding = %+v", f)
	}

	old := git.InRoot(wt, func(root *os.Root) error {
		info, err := root.Stat("a.txt")
		if err != nil {
			return err
		}
		before := info.ModTime().Add(-60e9)
		return root.Chtimes(reviewFile, before, before)
	})
	if old != nil {
		t.Fatal(old)
	}
	if rv := reviewOnDiff(tg); rv == nil || !rv.Outdated {
		t.Errorf("changed after the review: %+v", rv)
	}
}
