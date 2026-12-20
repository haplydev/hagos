package loop

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
)

// A Tuesday, 09:40.
var oftenAt = time.Date(2026, 12, 15, 9, 40, 0, 0, time.Local)

// The schedule you picked goes over the keys the helper wrote for it,
// also over a value on more lines, and before a table.
func TestSetOften(t *testing.T) {
	draft := "+++\nevery = \"72h\"\nbackoff = true\nat = [\n  \"07:00\",\n]\ncheck = \"true\"\nmax_waiting = 1\n+++\nReview the components.\n"
	tests := []struct {
		o    Often
		want string
	}{
		{Often{Every: "day", At: oftenAt},
			"+++\nbackoff = true\ncheck = \"true\"\nmax_waiting = 1\nat = [\"09:00\"]\n+++\nReview the components.\n"},
		{Often{Every: "week", At: oftenAt},
			"+++\nbackoff = true\ncheck = \"true\"\nmax_waiting = 1\nat = [\"09:00\"]\ndays = [\"tue\"]\n+++\nReview the components.\n"},
		{Often{Every: "merge", Branch: "main", Loop: "review"},
			"+++\nmax_waiting = 1\nevery = \"1h\"\ncheck = " + config.TOMLString((Often{Branch: "main", Loop: "review"}).mergeCheck()) + "\n+++\nReview the components.\n"},
		{Often{}, draft},
	}
	for _, tt := range tests {
		got, err := SetOften(draft, tt.o)
		if err != nil || got != tt.want {
			t.Errorf("%s: got\n%s\nwant\n%s(err %v)", tt.o.Every, got, tt.want, err)
			continue
		}
		if err := CheckTemplate(got); tt.o.Every != "" && err != nil {
			t.Errorf("%s: %v", tt.o.Every, err)
		}
	}

	got, err := SetOften("+++\nmodel = \"x\"\n[extra]\na = 1\n+++\nHi.\n", Often{Every: "day", At: oftenAt})
	if err != nil || got != "+++\nmodel = \"x\"\nat = [\"09:00\"]\n[extra]\na = 1\n+++\nHi.\n" {
		t.Errorf("with a table: %q, %v", got, err)
	}
	if _, err := SetOften("Hi.\n", Often{Every: "day"}); err == nil {
		t.Error("no settings: no error")
	}
}

// The merge check passes after a commit in the last hour, and not when
// the branch has none: run in a real repo, as the loop runs it.
func TestOftenMergeCheck(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	origin, clone := filepath.Join(dir, "origin"), filepath.Join(dir, "clone")
	gitIn := func(dir string, env []string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t"), env...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	os.MkdirAll(origin, 0o755)
	gitIn(origin, nil, "init", "-q", "-b", "trunk")
	old := []string{"GIT_COMMITTER_DATE=2020-01-01T00:00:00Z", "GIT_AUTHOR_DATE=2020-01-01T00:00:00Z"}
	gitIn(origin, old, "commit", "-q", "--allow-empty", "-m", "old")
	gitIn(dir, nil, "clone", "-q", origin, clone)

	o, err := NewOften(&git.Repo{Primary: clone}, "review", "merge", time.Time{})
	if err != nil || o.Branch != "trunk" {
		t.Fatalf("NewOften = %+v, %v; want the default branch trunk", o, err)
	}
	text, err := SetOften("+++\n+++\nHi.\n", o)
	if err != nil {
		t.Fatal(err)
	}
	front, _ := config.SplitFrontMatter(text)
	l, err := config.ParseLoopTemplate(front)
	if err != nil {
		t.Fatal(err)
	}
	check := func() bool {
		cmd := exec.Command("sh", "-c", l.Check)
		cmd.Dir = clone
		return cmd.Run() == nil
	}
	// The first look notes the commit: turning the loop on starts no run.
	if check() {
		t.Error("the first look passes")
	}
	if check() {
		t.Error("the check passes with no new commit")
	}
	// One merge is one run, also when it is old (a Mac that slept).
	gitIn(origin, old, "commit", "-q", "--allow-empty", "-m", "merged while asleep")
	if !check() {
		t.Error("the check does not pass after a merge")
	}
	if check() {
		t.Error("the same merge passes twice")
	}
	if data, err := os.ReadFile(filepath.Join(clone, ".git", "hagos-loop-review-seen")); err != nil || len(strings.TrimSpace(string(data))) != 40 {
		t.Errorf("seen = %q, %v", data, err)
	}
	// A fetch that fails keeps what was seen.
	os.RemoveAll(origin)
	if check() {
		t.Error("the check passes when the fetch fails")
	}
	if data, _ := os.ReadFile(filepath.Join(clone, ".git", "hagos-loop-review-seen")); len(strings.TrimSpace(string(data))) != 40 {
		t.Errorf("after a failed fetch, seen = %q", data)
	}
}

func TestNewOften(t *testing.T) {
	if _, err := NewOften(&git.Repo{}, "review", "hourly", time.Time{}); err == nil || !strings.Contains(err.Error(), "day, week, merge") {
		t.Errorf("hourly: %v", err)
	}
	if _, err := NewOften(&git.Repo{}, "Bad Name", "merge", time.Time{}); err == nil || !strings.Contains(err.Error(), "cannot be the name") {
		t.Errorf("bad name: %v", err)
	}
	for _, every := range []string{"", "day", "week"} {
		if o, err := NewOften(&git.Repo{}, "review", every, oftenAt); err != nil || o.Every != every {
			t.Errorf("%q: %+v, %v", every, o, err)
		}
	}
	if got := (Often{Every: "week", At: oftenAt}).Label(); got != "every Tuesday at 09:00" {
		t.Errorf("label = %q", got)
	}
}

// DraftTemplate tells the helper the schedule, and writes it in the draft
// itself: a draft without every or at is no problem then.
func TestDraftTemplateOften(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	var asked []string
	deps := TemplateDeps{
		HelperHarness: func(config.Config) string { return "claude" },
		AskHelper: func(_ context.Context, _, _, prompt string, _ io.Writer) (string, error) {
			asked = append(asked, prompt)
			return "```\n+++\nbackoff = true\n+++\nReview the components.\n```", nil
		},
	}
	r := &git.Repo{Primary: t.TempDir(), Name: "app"}
	text, err := DraftTemplate(context.Background(), r, "review", "Review the components", Often{Every: "day", At: oftenAt}, Agent{}, io.Discard, deps)
	if err != nil || text != "+++\nbackoff = true\nat = [\"09:00\"]\n+++\nReview the components.\n" {
		t.Fatalf("draft = %q, %v", text, err)
	}
	if len(asked) != 1 || !strings.Contains(asked[0], "It runs every day at 09:00. Hagos writes every, at, days in the settings itself") {
		t.Errorf("asked %d times:\n%s", len(asked), strings.Join(asked, "\n---\n"))
	}
	// Without a schedule, the helper must give one.
	if _, err := DraftTemplate(context.Background(), r, "review", "x", Often{}, Agent{}, io.Discard, deps); err == nil || !strings.Contains(err.Error(), "every or at") {
		t.Errorf("no schedule: %v", err)
	}
}

// loop add and loop remove forget the commit the merge check saw last:
// a loop that comes back starts no run at once.
func TestTurnForgetsTheSeenCommit(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", home)
	os.MkdirAll(filepath.Join(home, "hagos", "loops"), 0o755)
	os.WriteFile(filepath.Join(home, "hagos", "loops", "review.md"), []byte("+++\nevery = \"1h\"\n+++\nReview.\n"), 0o644)
	repo := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Skipf("git init: %v %s", err, out)
	}
	r := &git.Repo{Primary: repo, Name: "myrepo"}
	seen := filepath.Join(repo, ".git", seenFile("review"))
	other := filepath.Join(repo, ".git", seenFile("other"))
	os.WriteFile(other, []byte("abc\n"), 0o644)
	for _, on := range []bool{true, false} {
		os.WriteFile(seen, []byte("abc\n"), 0o644)
		if _, err := Turn(r, "review", on, false); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(seen); !os.IsNotExist(err) {
			t.Errorf("on=%v: the seen file is left (%v)", on, err)
		}
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("another loop's seen file went too: %v", err)
	}
}
