package main

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// shareIdle is how long nobody has an app shared with --stop-idle open before
// the watch turns it off.
const shareIdle = 30 * time.Minute

// shareIdleOpen is the same for an app with a connection that is open but
// does nothing: a phone that went out of reach can leave one behind.
const shareIdleOpen = 3 * time.Hour

// idleShares turns off the shares with StopIdle nobody uses, with the dev
// servers share started for them. The Open app button of the phone app makes
// such shares: a dev server you forget would use memory for good.
type idleShares struct {
	a     *app
	used  func(path string) (open int, last time.Time) // proxy.Router.Used
	start time.Time                                    // when the watch started: it does not know of use before
	told  map[string]string                            // the last problem told, by the worktree's path
}

// tick turns off what is idle at now. l is what the watch saw last: while the
// agent works, the server stays, as the agent may use it too.
func (w *idleShares) tick(l *watchLook, now time.Time) {
	working := map[string]bool{}
	for _, ag := range l.agents {
		if ag.AgentStatus == "working" {
			working[ag.WorkspaceID] = true
		}
	}
	busy := func(path string) bool {
		for _, ws := range l.wss {
			if ws.Worktree != nil && working[ws.WorkspaceID] && config.SamePath(ws.Worktree.CheckoutPath, path) {
				return true
			}
		}
		return false
	}

	for _, st := range config.Shares() {
		if !st.StopIdle || !st.Started || !config.DirExists(st.Path) || !w.idle(st, now) || busy(st.Path) {
			continue
		}
		if err := w.stop(st); err != nil {
			if w.told == nil {
				w.told = map[string]string{}
			}
			if w.told[st.Path] != err.Error() {
				logf("the app of %s has nobody who uses it, but does not stop: %v; trying again", filepath.Base(st.Path), err)
				w.told[st.Path] = err.Error()
			}
			continue
		}
		delete(w.told, st.Path)
	}
}

// idle tells whether nobody has had the app of st open for long enough.
func (w *idleShares) idle(st config.ShareState, now time.Time) bool {
	open, last := w.used(st.Path)
	for _, t := range []time.Time{st.Since, w.start} {
		if t.After(last) {
			last = t
		}
	}
	if open > 0 {
		return now.Sub(last) >= shareIdleOpen
	}
	return now.Sub(last) >= shareIdle
}

// stop unshares st, unless that changed since the tick read it.
func (w *idleShares) stop(st config.ShareState) error {
	unlock, err := shareLock(0)
	if err != nil {
		return err
	}
	defer unlock()
	if now, ok := config.LoadShare(st.Path); !ok || !now.StopIdle || !now.Since.Equal(st.Since) {
		return nil
	}

	b := *w.a
	b.anyOptions = true // the options of a worktree may not load
	t, err := b.resolve(st.Path)
	if err != nil {
		return err
	}
	fmt.Printf("%s  nobody has the app of %s open, so it stops\n", time.Now().Format("15:04:05"), filepath.Base(st.Path))
	return b.unshare(t)
}
