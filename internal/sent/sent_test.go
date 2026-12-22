package sent

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// gitWorktree is a git repo with one commit.
func gitWorktree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	return dir
}

func TestRecordAndHashes(t *testing.T) {
	wt := gitWorktree(t)
	if got := Hashes(wt); len(got) != 0 {
		t.Errorf("no file: %v, want none", got)
	}
	if err := Record(wt, FromPrompt, "Fix the bug.\n\nThen   ship it."); err != nil {
		t.Fatal(err)
	}
	if err := Record(wt, FromPhone, "ship it"); err != nil {
		t.Fatal(err)
	}
	if from := Sources(wt); len(from) != 2 || from[Hash("ship it")] != FromPhone {
		t.Errorf("Sources = %v", from)
	}
	got := Hashes(wt)
	// herdr and the harness may change line breaks and spaces.
	for _, text := range []string{"Fix the bug. Then ship it.", " Fix the bug.\nThen ship it.\n", "ship it"} {
		if !got[Hash(text)] {
			t.Errorf("%q is not in the list", text)
		}
	}
	if got[Hash("Fix the bug.")] || got[Hash("Ship it")] {
		t.Error("other words match")
	}

	// Each line is when, from where and the hash; never the text.
	data, _ := os.ReadFile(filepath.Join(wt, File))
	if strings.Contains(string(data), "ship it") {
		t.Errorf("the text is in the file: %s", data)
	}
	var e Entry
	first, _, _ := strings.Cut(string(data), "\n")
	if err := json.Unmarshal([]byte(first), &e); err != nil || e.From != FromPrompt || e.At.IsZero() || len(e.SHA256) != 64 {
		t.Errorf("first line %q: %+v %v", first, e, err)
	}

	// Kept out of git.
	out, _ := exec.Command("git", "-C", wt, "status", "--porcelain").Output()
	if strings.TrimSpace(string(out)) != "" {
		t.Errorf("git sees it: %s", out)
	}
}

// Nothing to write: no file, no error.
func TestRecordNothing(t *testing.T) {
	wt := t.TempDir()
	if err := Record(wt, FromPrompt, " \n "); err != nil {
		t.Fatal(err)
	}
	if err := Record("", FromPrompt, "text"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(wt, File)); err == nil {
		t.Error("an empty prompt is written")
	}
}

// A worktree that is gone, an .hagos that is a file or a link out of
// the worktree: an error, and nothing written outside.
func TestRecordFails(t *testing.T) {
	if err := Record(filepath.Join(t.TempDir(), "gone"), FromPrompt, "text"); err == nil {
		t.Error("no error for a worktree that is gone")
	}
	wt := t.TempDir()
	os.WriteFile(filepath.Join(wt, ".hagos"), []byte("a file"), 0o644)
	if err := Record(wt, FromPrompt, "text"); err == nil {
		t.Error("no error when .hagos is a file")
	}

	wt, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(wt, ".hagos")); err != nil {
		t.Fatal(err)
	}
	if err := Record(wt, FromPrompt, "text"); err == nil {
		t.Error("no error for a link out of the worktree")
	}
	if _, err := os.Stat(filepath.Join(outside, "sent.jsonl")); err == nil {
		t.Error("written through the link")
	}
}

// Lines that are not entries are skipped, the rest still count.
func TestHashesSkipsJunk(t *testing.T) {
	wt := t.TempDir()
	if err := Record(wt, FromPrompt, "one"); err != nil {
		t.Fatal(err)
	}
	f, _ := os.OpenFile(filepath.Join(wt, File), os.O_APPEND|os.O_WRONLY, 0o644)
	f.WriteString("not json\n{\"sha256\":\"\"}\n[1,2]\n")
	f.Close()
	if err := Record(wt, FromPrompt, "two"); err != nil {
		t.Fatal(err)
	}
	got := Hashes(wt)
	if len(got) != 2 || !got[Hash("one")] || !got[Hash("two")] {
		t.Errorf("Hashes = %v, want one and two", got)
	}
}

// The agent can put a pipe there: opening it would hang all chats.
func TestPipeDoesNotHang(t *testing.T) {
	wt := t.TempDir()
	if err := os.MkdirAll(filepath.Join(wt, ".hagos"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(wt, File), 0o644); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() {
		Sources(wt)
		done <- Record(wt, FromPrompt, "one")
	}()

	select {
	case err := <-done:
		if err == nil {
			t.Error("Record says it wrote to a pipe")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("hangs on a pipe")
	}
}

// Two at once (the phone and a plugin) do not mix their lines.
func TestRecordAtOnce(t *testing.T) {
	wt := t.TempDir()
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() {
			if err := Record(wt, FromPrompt, fmt.Sprintf("prompt %d", i)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	f, err := os.Open(filepath.Join(wt, File))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	n := 0
	for sc := bufio.NewScanner(f); sc.Scan(); n++ {
		var e Entry
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Errorf("line %d: %v: %s", n, err, sc.Bytes())
		}
	}
	if n != 50 || len(Hashes(wt)) != 50 {
		t.Errorf("%d lines, %d hashes, want 50", n, len(Hashes(wt)))
	}
}

func TestLast(t *testing.T) {
	wt := t.TempDir()
	if got := Last(wt); !got.IsZero() {
		t.Errorf("no list: %v", got)
	}
	os.MkdirAll(filepath.Join(wt, ".hagos"), 0o755)
	lines := `{"at":"2026-12-01T10:00:00Z","sha256":"a"}` + "\nnot json\n" + `{"at":"2026-12-01T12:00:00Z","sha256":"b"}` + "\n" + `{"at":"2026-12-01T11:00:00Z","sha256":"c"}` + "\n" + `{"at":"2026-12-01T13:00:00Z","from":"reviewer","sha256":"d"}` + "\n"
	os.WriteFile(filepath.Join(wt, File), []byte(lines), 0o644)
	if got := Last(wt); !got.Equal(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("last: %v, want the last one not to a reviewer", got)
	}
	if h := Hashes(wt); len(h) != 4 || !h["b"] || !h["d"] {
		t.Errorf("hashes: %v", h)
	}
}
