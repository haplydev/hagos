package loop

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/hanse/agentctl/internal/config"
)

// A loop's check is a cheap shell command that runs when the timer fires,
// before the run is due. When it does not exit 0 (or takes too long), the
// run is skipped: no worktree, no agent, no tokens. A skip counts as
// nothing for backoff. Runs you ask for with loop run do not check.

// CheckTimeout is how long a loop's check may take.
var CheckTimeout = time.Minute

// checkKeep is how long a check's answer is good for: the next tick uses it.
const checkKeep = 5 * time.Minute

// RunCheck runs the loop's check in the repo's primary checkout, through
// your login shell, so it finds gh. ok is exit 0; else why says what went
// wrong, for loop list and the phone.
func RunCheck(d Def) (ok bool, why string) {
	ctx, cancel := context.WithTimeout(context.Background(), CheckTimeout)
	defer cancel()
	cmd := config.LoginShell(ctx, d.Loop.Check)
	cmd.Dir = d.Repo.Primary
	out, err := cmd.CombinedOutput()
	if err == nil {
		return true, ""
	}
	if ctx.Err() != nil {
		return false, "check took over " + config.ShortDuration(CheckTimeout) + ", and was stopped"
	}
	why = "check failed"
	if exit, ok := errors.AsType[*exec.ExitError](err); ok && exit.ExitCode() >= 0 {
		why += fmt.Sprintf(" (exit %d)", exit.ExitCode())
	} else {
		why += ": " + err.Error()
	}
	if line := config.LastLine(config.ShellNoise.ReplaceAllString(string(out), "")); line != "" {
		why += ": " + config.Truncate(line, 100)
	}
	return false, why
}

// checkRun is one check of a loop, for the run due at Due.
type checkRun struct {
	due  time.Time
	done bool
	at   time.Time // when it ended
	ok   bool
	why  string
}

// checked is what the loop's check said for its run due at due. It is nil
// while the check runs, and starts one when none does: the check runs
// outside the state lock, and the next tick takes its answer.
func (lr *Runner) checked(d Def, due time.Time) *checkRun {
	lr.checkMu.Lock()
	defer lr.checkMu.Unlock()
	key := d.Key()
	c := lr.checks[key]
	switch {
	case c != nil && !c.done:
		return nil // also one for an older time: the next tick starts a new one
	case c != nil && c.due.Equal(due) && time.Since(c.at) < checkKeep:
		delete(lr.checks, key)
		return c
	}
	c = &checkRun{due: due}
	lr.checks[key] = c
	run := lr.runCheck
	go func() {
		ok, why := run(d)
		lr.checkMu.Lock()
		defer lr.checkMu.Unlock()
		c.ok, c.why, c.done, c.at = ok, why, true, time.Now()
	}()
	return nil
}

// fire is what happens when the loop's timer went off: the run is due, or
// skipped when its check fails. While the check runs, nothing changes.
func (lr *Runner) fire(d Def, e *Entry, now time.Time) {
	l := d.Loop
	if strings.TrimSpace(l.Check) != "" && !e.Due {
		c := lr.checked(d, e.Next)
		if c == nil {
			return
		}
		if !c.ok {
			if c.why != e.SkipWhy {
				fmt.Printf("%s  loop %s: skipped: %s\n", now.Format("15:04:05"), d.Key(), c.why)
			}
			e.Nothing++
			e.Next = l.Next(now, e.Nothing)
			e.Skipped, e.SkipWhy = now, c.why
			return
		}
		e.Skipped, e.SkipWhy = time.Time{}, ""
	}
	e.Due = true
	e.Next = l.Next(now, e.Nothing)
}

// Skip says when and why the timer's last run was skipped, or "".
func (e *Entry) Skip(now time.Time) string {
	if e.Skipped.IsZero() {
		return ""
	}
	when := e.Skipped.Format("Jan 2 15:04")
	if e.Skipped.YearDay() == now.YearDay() && e.Skipped.Year() == now.Year() {
		when = e.Skipped.Format("15:04")
	}
	return "skipped " + when + ": " + e.SkipWhy
}
