package loop

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/usage"
)

func TestLoopRunCheck(t *testing.T) {
	t.Setenv("SHELL", "/bin/sh")
	repo := t.TempDir()
	os.WriteFile(filepath.Join(repo, "marker"), []byte("x"), 0o644)
	def := func(check string) Def {
		return Def{Repo: &git.Repo{Name: "r", Primary: repo}, Name: "l", Loop: config.LoopConfig{Check: check}}
	}

	// It runs in the primary checkout, and sh pipes work.
	if ok, why := RunCheck(def("test -f marker && echo 3 | grep -qv '^0$'")); !ok {
		t.Errorf("passing check failed: %s", why)
	}
	if ok, why := RunCheck(def("echo 0 | grep -qv '^0$'")); ok || why != "check failed (exit 1)" {
		t.Errorf("failing check = %v, %q", ok, why)
	}
	if ok, why := RunCheck(def("echo 'gh: not logged in' >&2; exit 4")); ok || why != "check failed (exit 4): gh: not logged in" {
		t.Errorf("check with output = %v, %q", ok, why)
	}

	// A check that hangs is stopped, with what it started, and skips.
	old := CheckTimeout
	CheckTimeout = 300 * time.Millisecond
	t.Cleanup(func() { CheckTimeout = old })
	start := time.Now()
	ok, why := RunCheck(def("sleep 30 & sleep 30"))
	if ok || !strings.Contains(why, "was stopped") {
		t.Errorf("hanging check = %v, %q", ok, why)
	}
	if time.Since(start) > 10*time.Second {
		t.Errorf("the timeout did not stop the check: %s", time.Since(start))
	}
}

func TestLoopCheckFire(t *testing.T) {
	now := time.Date(2026, 12, 9, 14, 5, 0, 0, time.Local)
	d := Def{Repo: &git.Repo{Name: "r"}, Name: "bugs", Loop: config.LoopConfig{Every: "1h", Backoff: true, Check: "gh issue list"}}
	answer := make(chan [2]string, 1)
	var calls atomic.Int32
	lr := NewRunner(config.Config{}, RunnerDeps{})
	lr.runCheck = func(Def) (bool, string) {
		calls.Add(1)
		a := <-answer
		return a[0] == "ok", a[1]
	}
	// fire until the check has answered.
	fireWith := func(e *Entry, ok bool, why string) {
		t.Helper()
		lr.fire(d, e, now)
		if e.Due || !e.Next.Equal(now) {
			t.Fatalf("the run is due before its check answered: %+v", e)
		}
		a := "fail"
		if ok {
			a = "ok"
		}
		answer <- [2]string{a, why}
		for { // the test's own timeout stops a hang
			lr.checkMu.Lock()
			done := lr.checks[d.Key()].done
			lr.checkMu.Unlock()
			if done {
				break
			}
			time.Sleep(time.Millisecond)
		}
		lr.fire(d, e, now)
	}

	// A failed check skips the run, and counts as nothing for backoff.
	e := &Entry{Next: now}
	fireWith(e, false, "check failed (exit 1)")
	if e.Due || e.Nothing != 1 || !e.Next.Equal(now.Add(2*time.Hour)) {
		t.Errorf("after a failed check: due=%v nothing=%d next=%s", e.Due, e.Nothing, e.Next)
	}
	if got := e.Skip(now); got != "skipped 14:05: check failed (exit 1)" {
		t.Errorf("Skip = %q", got)
	}
	if got := e.Skip(now.Add(24 * time.Hour)); got != "skipped Dec 9 14:05: check failed (exit 1)" {
		t.Errorf("Skip a day later = %q", got)
	}

	// A passing check makes the run due, and the skip is gone.
	e.Next = now
	fireWith(e, true, "")
	if !e.Due || e.Nothing != 1 || e.Skip(now) != "" || !e.Next.Equal(now.Add(2*time.Hour)) {
		t.Errorf("after a passing check: %+v", e)
	}

	// A run asked for (already due) does not check, nor does a loop without one.
	calls.Store(0)
	lr.fire(d, &Entry{Next: now, Due: true, Asked: 1}, now)
	plain := d
	plain.Loop.Check = ""
	e = &Entry{Next: now}
	lr.fire(plain, e, now)
	if calls.Load() != 0 || !e.Due {
		t.Errorf("checked %d times; plain loop due=%v", calls.Load(), e.Due)
	}

	// An answer for another time (the schedule changed) is not used.
	lr.checks[d.Key()] = &checkRun{due: now.Add(-time.Hour), done: true, at: time.Now(), ok: false, why: "old"}
	e = &Entry{Next: now}
	lr.fire(d, e, now)
	if e.Nothing != 0 || e.SkipWhy != "" {
		t.Errorf("used an old answer: %+v", e)
	}
	answer <- [2]string{"ok", ""}
}

// loop list and the phone show the check running, and why it skipped.
func TestLoopCheckRows(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	l := config.LoopConfig{Every: "1h", Prompt: "x", Check: "false"}
	l.SetOwn(true)
	d := Def{Repo: &git.Repo{Name: "r", Primary: t.TempDir()}, Name: "bugs", Loop: l}
	now := time.Now()
	Update(func(st *State) {
		st.Loops[d.Key()] = &Entry{Next: now.Add(-time.Minute), Skipped: now, SkipWhy: "check failed (exit 1)"}
	})
	rows := Rows([]Def{d}, usage.LoadCostCache())
	if len(rows) != 1 || rows[0].Next != "checks now" || rows[0].Skipped != "skipped "+now.Format("15:04")+": check failed (exit 1)" {
		t.Errorf("rows = %+v", rows)
	}
}
