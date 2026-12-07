package main

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// window is one plan limit of one tool.
type window struct {
	Tool     string // claude-code, or antigravity (pro)
	Name     string // 5h, 7d
	Used     float64
	ResetsAt time.Time
}

func (w window) String() string { return fmt.Sprintf("%s %s", w.Tool, w.Name) }

// windows is the plan limits of the tools cfg counts.
func windows(cfg config, limits []planLimits) []window {
	var ws []window
	for _, l := range limits {
		if !cfg.counts(l.Tool) {
			continue
		}
		tool := l.Tool
		if l.Plan != "" {
			tool += " (" + l.Plan + ")"
		}
		for _, w := range l.Windows {
			ws = append(ws, window{Tool: tool, Name: w.Name, Used: w.Used, ResetsAt: w.ResetsAt})
		}
	}
	return ws
}

// usedNow is how full w is at now: a window whose reset has passed is
// empty, though nobody has used the agent since to say so.
func (w window) usedNow(now time.Time) float64 {
	if !w.ResetsAt.IsZero() && !w.ResetsAt.After(now) {
		return 0
	}
	return w.Used
}

// full is the windows at pause_at or more.
func full(cfg config, ws []window, now time.Time) []window {
	var f []window
	for _, w := range ws {
		if w.usedNow(now) >= cfg.PauseAt {
			f = append(f, w)
		}
	}
	return f
}

// why says which limits are full: "claude-code 5h at 84% until 14:00".
func why(ws []window, now time.Time) string {
	parts := make([]string, len(ws))
	for i, w := range ws {
		parts[i] = fmt.Sprintf("%s at %.0f%%", w, w.Used)
		if !w.ResetsAt.IsZero() {
			parts[i] += " until " + when(w.ResetsAt, now)
		}
	}
	return strings.Join(parts, ", ")
}

// when writes a time near now short: 14:05 today, else Mon 14:05.
func when(t, now time.Time) string {
	t = t.In(now.Location())
	if t.Format(time.DateOnly) == now.Format(time.DateOnly) {
		return t.Format("15:04")
	}
	return t.Format("Mon 15:04")
}

// round looks at the limits once, and pauses or resumes the loops.
type round struct {
	w      *world
	cfg    config
	log    io.Writer
	dryRun bool // check: say what it would do
}

func (r *round) logf(format string, args ...any) { fmt.Fprintf(r.log, format+"\n", args...) }

func (r *round) run(ctx context.Context, now time.Time) error {
	unlock, err := lock()
	if err != nil {
		return err
	}
	defer unlock()
	st, err := loadState()
	if err != nil {
		return err
	}
	if st.pruneNotified(now) && !r.dryRun {
		if err := st.save(); err != nil {
			return err
		}
	}
	limits, err := r.w.limits(ctx)
	if err != nil {
		return err
	}
	loops, err := r.w.loops(ctx)
	if err != nil {
		return err
	}
	if f := full(r.cfg, windows(r.cfg, limits), now); len(f) > 0 {
		return r.hold(ctx, st, loops, why(f, now), now)
	}
	return r.release(ctx, st, loops, now)
}

// hold pauses each loop this machine runs that is not paused. The state
// is saved before the pause, with the loop pending, so a crash between
// them leaves a loop it knows it paused, not one paused for good; the next
// round pauses it again.
func (r *round) hold(ctx context.Context, st *state, loops []loop, reason string, now time.Time) error {
	for _, l := range loops {
		_, ours := st.Paused[l.Key]
		switch {
		case ours && !l.Paused && st.pending(l.Key):
			if r.dryRun {
				r.logf("%s: would pause it again; the last pause did not finish (%s)", l.Key, reason)
				continue
			}
			if err := r.pauseLoop(ctx, st, l.Key, reason, now); err != nil {
				return err
			}
		case ours && !l.Paused:
			// You resumed it: that is your call until the limits are
			// under pause_at again.
			if r.dryRun {
				r.logf("%s: you resumed it, so it is left alone", l.Key)
				continue
			}
			st.forget(l.Key)
			st.Spared = append(st.Spared, l.Key)
			if err := st.save(); err != nil {
				return err
			}
			r.logf("%s: you resumed it, so it is left alone until the limits are under %v%%", l.Key, r.cfg.PauseAt)
		case ours && r.dryRun: // check: why are my loops paused?
			r.logf("%s: paused by budget since %s (%s)", l.Key, when(st.Paused[l.Key], now), reason)
		case ours && st.pending(l.Key):
			// The pause went through; a crash came before the mark was dropped.
			st.Pending = slices.DeleteFunc(st.Pending, func(k string) bool { return k == l.Key })
			if err := st.save(); err != nil {
				return err
			}
		case ours:
		case l.Paused, !l.On, !l.CanRun, st.spared(l.Key):
		case r.dryRun:
			r.logf("%s: would pause it (%s)", l.Key, reason)
		default:
			if err := r.pauseLoop(ctx, st, l.Key, reason, now); err != nil {
				return err
			}
		}
	}
	return nil
}

// pauseLoop saves key as paused and pending, pauses it, and then drops
// the pending mark, or the loop when the pause failed. Only a state it
// cannot save is an error.
func (r *round) pauseLoop(ctx context.Context, st *state, key, reason string, now time.Time) error {
	if _, ok := st.Paused[key]; !ok {
		st.Paused[key] = now
	}
	if !st.pending(key) {
		st.Pending = append(st.Pending, key)
	}
	if err := st.save(); err != nil {
		return err
	}
	if err := r.w.pause(ctx, key, true); err != nil {
		if ctx.Err() != nil {
			// Stopped mid-pause: it may have gone through. Keep it
			// pending; the next round sees in loop list what happened.
			return ctx.Err()
		}
		r.logf("%s: could not pause it: %v", key, err)
		st.forget(key)
		return st.save()
	}
	st.Pending = slices.DeleteFunc(st.Pending, func(k string) bool { return k == key })
	r.logf("%s: paused it (%s)", key, reason)
	return st.save()
}

// release resumes the loops it paused. One it cannot resume is tried
// again next round.
func (r *round) release(ctx context.Context, st *state, loops []loop, now time.Time) error {
	byKey := map[string]loop{}
	for _, l := range loops {
		byKey[l.Key] = l
	}
	changed := len(st.Spared) > 0
	st.Spared = nil
	for _, key := range sortedKeys(st.Paused) {
		l, ok := byKey[key]
		switch {
		case !ok && now.Sub(st.Paused[key]) > goneAfter:
			st.forget(key)
			changed = true
		case !ok:
			if r.dryRun { // not each round in the watch log
				r.logf("%s: not in agentctl loop list; it resumes it when it is back", key)
			}
		case !l.Paused: // you resumed it, or a pause that did not finish
			st.forget(key)
			changed = true
		case r.dryRun:
			r.logf("%s: would resume it", key)
		default:
			if err := r.w.pause(ctx, key, false); err != nil {
				r.logf("%s: could not resume it: %v", key, err)
				continue
			}
			st.forget(key)
			changed = true
			r.logf("%s: resumed it, the plan limits are under %v%%", key, r.cfg.PauseAt)
		}
	}
	if changed && !r.dryRun {
		return st.save()
	}
	return nil
}

// watch runs a round every poll seconds. A round that fails is logged and
// tried again next time; only a stop ends it.
func watch(ctx context.Context, w *world, cfg config, log io.Writer) error {
	fmt.Fprintf(log, "pauses the loops at %v%% of a plan limit of %s, looks every %ds\n", cfg.PauseAt, strings.Join(cfg.Tools, ", "), cfg.Poll)
	r := &round{w: w, cfg: cfg, log: log}
	for {
		if err := r.run(ctx, time.Now()); err != nil && ctx.Err() == nil {
			r.logf("%v", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Duration(cfg.Poll) * time.Second):
		}
	}
}

// check shows the limits, and what a round would do now.
func check(ctx context.Context, w *world, cfg config, out io.Writer, now time.Time) error {
	limits, err := w.limits(ctx)
	if err != nil {
		return err
	}
	ws := windows(cfg, limits)
	if len(ws) == 0 {
		fmt.Fprintln(out, "No plan limits seen. agentctl usage --install, then use the agent once.")
	}
	for _, win := range ws {
		line := fmt.Sprintf("%s: %.0f%%", win, win.usedNow(now))
		if !win.ResetsAt.IsZero() {
			line += ", resets " + when(win.ResetsAt, now)
		}
		if win.usedNow(now) >= cfg.PauseAt {
			line += " (full)"
		}
		fmt.Fprintln(out, line)
	}
	if cfg.MaxWorktreeUSD > 0 {
		line := "A notification when a worktree costs more than " + usd(cfg.MaxWorktreeUSD)
		if st, err := loadState(); err == nil && len(st.Notified) > 0 {
			line += "; sent for " + strings.Join(sortedKeys(st.Notified), ", ")
		}
		fmt.Fprintln(out, line+".")
	}
	var buf strings.Builder
	r := &round{w: w, cfg: cfg, log: &buf, dryRun: true}
	if err := r.run(ctx, now); err != nil {
		return err
	}
	if buf.Len() == 0 {
		buf.WriteString("Nothing to do now.\n")
	}
	fmt.Fprint(out, buf.String())
	return nil
}

// resumeAll resumes the loops it paused, and forgets them: for when you
// turn the plugin off. While it is on, the next round may pause them again.
// A loop that is gone from the config is forgotten: there is nothing to
// resume.
func resumeAll(ctx context.Context, w *world, out io.Writer) error {
	unlock, err := lock()
	if err != nil {
		return err
	}
	defer unlock()
	st, err := loadState()
	if err != nil {
		return err
	}
	if len(st.Paused) == 0 {
		fmt.Fprintln(out, "It has no loops paused.")
		return nil
	}
	loops, err := w.loops(ctx)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, l := range loops {
		known[l.Key] = true
	}
	var failed []string
	for _, key := range sortedKeys(st.Paused) {
		if !known[key] {
			st.forget(key)
			fmt.Fprintf(out, "%s: not in agentctl loop list any more; forgot it\n", key)
			continue
		}
		if err := w.pause(ctx, key, false); err != nil {
			fmt.Fprintf(out, "%s: could not resume it: %v\n", key, err)
			failed = append(failed, key)
			continue
		}
		st.forget(key)
		fmt.Fprintf(out, "%s: resumed\n", key)
	}
	if err := st.save(); err != nil {
		return err
	}
	if len(failed) > 0 {
		return fmt.Errorf("could not resume %s; run it again, or agentctl loop resume <loop>", strings.Join(failed, ", "))
	}
	return nil
}
