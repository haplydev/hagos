package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/workstream"
)

// A new lead (#364). When there are news and no agent leads the workstream
// (you closed it, it crashed, the Mac started again), the watch service starts
// one in the same folder. It gets the news as the old one would, once it is
// idle, so a start that fails loses nothing.
//
// The other way round: an idle agent takes memory and one of max_agents, and a
// workstream can go on for months. When nothing runs and nothing has happened
// for a day, the watch service closes the lead's agent. The next news start a
// new one.
//
// A lead that a usage limit stopped is idle too, but it goes on by itself when
// the limit resets. Until then its news wait, and it is not closed.

const (
	leadStartsMax = 2               // starts before you are told instead
	leadStartWait = 2 * time.Minute // for one start
	leadRoomWait  = 10 * time.Minute

	leadQuietAfter = 24 * time.Hour // since its last reply: close it
	leadQuietLook  = time.Hour      // between looks at that, which read its session log

	leadLimitLook = time.Minute     // between looks at whether it is still at its usage limit
	leadLimitWait = 5 * time.Minute // after the reset, for it to go on by itself before it gets news
)

// Why no lead starts, as you were told (Workstream.LeadSaid).
const (
	leadFailed   = "failed"
	leadFull     = "full"
	leadNoFolder = "no folder"
)

// newLeadPrompt is what a lead the watch service starts gets, before the note
// of a lead that starts again (leadNote). The news are not in it.
const newLeadPrompt = "Go on with this workstream. No agent led it any more when something happened to its pieces, so Hagos started you. " +
	"First only read where the work is now, and then end your turn: start nothing and answer no piece yet. Hagos sends you what happened right after that."

// leadArgs are the options that choose the lead's agent. The ones of -c are
// saved in its folder.
func (o options) leadArgs() []string {
	var args []string
	for _, f := range []struct{ flag, value string }{{"-H", o.harness}, {"-m", o.model}, {"-e", o.effort}} {
		if f.value != "" {
			args = append(args, f.flag, f.value)
		}
	}
	return args
}

// leadCommand is what you run to start a lead of w. A full machine takes it
// only when it is named.
func leadCommand(w workstream.Workstream, full bool) string {
	parts := []string{"hagos --repo workstreams"}
	if full {
		parts = append(parts, "--on local")
	}
	parts = append(parts, "-b "+w.Name)
	for _, arg := range w.LeadArgs {
		if !strings.HasPrefix(arg, "-") {
			arg = config.ShellQuote(arg)
		}
		parts = append(parts, arg)
	}
	return strings.Join(parts, " ")
}

// leadFailure is why the last start of a lead gave none that took the news.
func leadFailure(w workstream.Workstream) string {
	return config.FirstNonEmpty(w.LeadError, "it was gone before it was told the news")
}

// noLeadWaits says for hagos workstream show what the news wait for when no
// lead runs.
func noLeadWaits(w workstream.Workstream) string {
	switch w.LeadSaid {
	case leadFailed:
		return fmt.Sprintf("no lead runs, and Hagos could not start one (%s): %s", leadFailure(w), leadCommand(w, false))
	case leadFull:
		return "no lead runs, and this machine is full: " + leadCommand(w, true)
	case leadNoFolder:
		return "no lead runs, and its folder is gone: hagos workstream end " + w.Name
	}
	return "no lead runs; the watch service starts one"
}

// leadReturns tells whether the watch service starts a lead for w by itself
// when none runs and there are news.
func leadReturns(w workstream.Workstream) bool {
	return w.Status() == workstream.Active && w.LeadSaid != leadFailed && w.LeadSaid != leadNoFolder
}

// noLead starts a lead for w, which has none, to take the news. When it
// cannot, it tells you why, once for each reason.
func (n *newsWatcher) noLead(db *sql.DB, w workstream.Workstream, ready []newsItem, now time.Time) error {
	if n.gone[w.Name].IsZero() {
		n.gone[w.Name] = now
	}
	gone := now.Sub(n.gone[w.Name])
	if gone < noLeadAfter {
		return nil
	}
	n.freeRoom(w.Name) // of a lead that did not come

	if !config.DirExists(w.Lead) {
		return n.sayNoLead(db, w, leadNoFolder, fmt.Sprintf("%s. The lead's folder is gone (%s), so none can start. End the workstream: hagos workstream end %s",
			newsShort(ready), config.Tilde(w.Lead), w.Name))
	}
	if w.LeadStarts >= leadStartsMax {
		return n.sayNoLead(db, w, leadFailed, fmt.Sprintf("%s. Hagos started a lead %d times, the last time: %s. Start it yourself: %s",
			newsShort(ready), w.LeadStarts, leadFailure(w), leadCommand(w, false)))
	}

	full, err := n.takeRoom(w.Name)
	if err != nil {
		return err
	}
	if full != "" {
		if gone < leadRoomWait {
			return nil
		}
		return n.sayNoLead(db, w, leadFull, fmt.Sprintf("%s. %s. The lead starts when there is room. Start it now: %s",
			newsShort(ready), full, leadCommand(w, true)))
	}
	return n.newLead(db, w)
}

// takeRoom takes room on this machine for a new lead of the workstream called
// name, or says that it is full. As for other work that has its folder
// already, only the number of agents counts, not the load. The start does not
// get the claim: it would give the room back when it returns, and Herdr shows
// the agent only seconds later.
func (n *newsWatcher) takeRoom(name string) (full string, err error) {
	cfg, err := config.Load(&git.Repo{}) // as it is now, not when the watch started
	if err != nil {
		cfg = n.a.cfg
	}
	m := fleet.LocalMachine(cfg)
	if !m.Cfg.Limited() {
		return "", nil
	}

	ans, err := n.a.takeRoom(fleet.LimitsOf(m))
	if err != nil {
		return "", fmt.Errorf("could not ask for room for a lead: %w", err)
	}
	if ans.Full != "" {
		return m.Name + " is " + ans.Full, nil
	}
	n.rooms[name] = ans.ID
	return "", nil
}

// freeRoom gives back the room taken for a lead: it is there now and counts
// itself, or it does not come.
func (n *newsWatcher) freeRoom(name string) {
	if id := n.rooms[name]; id != "" {
		fleet.DropClaim(id)
		delete(n.rooms, name)
	}
}

// sayNoLead tells you why no lead of w starts, when that is another reason
// than you were told last.
func (n *newsWatcher) sayNoLead(db *sql.DB, w workstream.Workstream, reason, text string) error {
	if w.LeadSaid == reason {
		return nil
	}
	if err := n.save(db, w.Name, func(w *workstream.Workstream) { w.LeadSaid = reason }); err != nil {
		return err
	}
	n.notify(w, w.Name+": news, and no lead runs", text)
	return nil
}

var errNotActive = errors.New("it does not run now")

// newLead starts an agent in w's folder. The start is counted before it is
// made, so a watch service that stops in the middle does not start for ever.
func (n *newsWatcher) newLead(db *sql.DB, w workstream.Workstream) error {
	w, err := workstream.Update(db, w.Name, func(w *workstream.Workstream) error {
		if w.Status() != workstream.Active {
			return errNotActive // you paused or ended it just now
		}
		w.LeadStarts++
		w.LeadError, w.LeadSaid = "", "" // there is room now, so what you were told is over
		w.LeadClosed = time.Time{}
		return nil
	})
	if err != nil {
		n.freeRoom(w.Name)
		if errors.Is(err, errNotActive) {
			return nil
		}
		return fmt.Errorf("could not save that a lead starts: %w", err)
	}

	args := append([]string{"--repo", config.LeadsRepo(), "--on", "local", "-b", w.Name}, w.LeadArgs...)
	if n.a.o.session != "" {
		args = append(args, "--session", n.a.o.session)
	}
	logf("workstream %s: news, and no lead runs: starting one (%d of %d)", w.Name, w.LeadStarts, leadStartsMax)
	err = startLead(append(args, "--", newLeadPrompt))
	n.gone[w.Name] = time.Now() // it needs a moment before Herdr shows it
	if err == nil {
		return nil
	}
	n.freeRoom(w.Name)
	logf("workstream %s: the lead could not start: %v", w.Name, err)
	why := config.Truncate(oneLine(termSafe(err.Error())), 300)
	return n.save(db, w.Name, func(w *workstream.Workstream) { w.LeadError = why })
}

// closeQuiet closes the agent of w's lead when nothing runs and nothing has
// happened for a day. The caller knows that no news wait. Its tab closes and
// not the workspace, where you may have a shell of your own.
func (n *newsWatcher) closeQuiet(db *sql.DB, l *watchLook, w workstream.Workstream, lead *mux.Agent, now time.Time) error {
	if now.Sub(n.looked[w.Name]) < leadQuietLook {
		return nil
	}
	n.looked[w.Name] = now

	// You may have it open, or have started it again just now.
	if !agentIdle(lead) || lead.Focused || now.Sub(l.since[lead.PaneID+"|"+lead.Kind]) < leadQuietLook {
		return nil
	}
	if n.pieceRuns(l, w) || !n.a.leadCanGo(w, lead.Kind, now) {
		return nil
	}

	// As it is now, and not at the last look.
	t, err := n.a.resolve(w.Lead)
	if err != nil {
		return err
	}
	author := n.a.authorAgent(t, "")
	if author == nil || author.PaneID != lead.PaneID || !agentIdle(author) {
		return nil
	}
	if author.AgentStatus == "done" && n.a.unseenReply(t.ws, []mux.Agent{*author}) {
		return nil
	}

	_, err = workstream.Update(db, w.Name, func(w *workstream.Workstream) error {
		if w.Status() != workstream.Active {
			return errNotActive // you paused or ended it just now
		}
		w.LeadClosed = now
		return nil
	})
	if errors.Is(err, errNotActive) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("could not save that its lead closes: %w", err)
	}

	if err := n.a.h.TabClose(author.TabID); err != nil {
		return errors.Join(err, n.save(db, w.Name, func(w *workstream.Workstream) { w.LeadClosed = time.Time{} }))
	}
	logf("workstream %s: nothing happened for a day, so its lead is closed. It starts again when there are news", w.Name)
	return nil
}

func agentIdle(ag *mux.Agent) bool { return ag.AgentStatus == "idle" || ag.AgentStatus == "done" }

// pieceRuns tells whether the agent or a reviewer of a piece of w works, also
// when that is not known.
func (n *newsWatcher) pieceRuns(l *watchLook, w workstream.Workstream) bool {
	seen, ok := loadEventState()
	if !ok {
		return true // after a long sleep: until the watch has looked at the worktrees again
	}

	mine, status := map[string]string{workstreamLabel: w.Name}, l.pieceStatus(n.machines())
	for _, wt := range seen.Worktrees {
		if !hasLabels(wt.Task, mine) {
			continue
		}
		if agent, reviewing := pieceStatusNow(wt, status); agent == "working" || reviewing {
			return true
		}
	}
	return false
}

// leadCanGo tells whether a new lead of w can take over from the one of kind
// that is there: its last reply is a day old and asks you nothing, and it left
// notes. A reply Hagos cannot read (Codex) may ask something. One that a usage
// limit stopped is not done with its turn.
func (a *app) leadCanGo(w workstream.Workstream, kind string, now time.Time) bool {
	if readText(w.Lead, workstreamFile) == "" {
		return false
	}
	last := latestReply(kind, w.Lead, reviewMark(a.leadConfig(w)))
	return last != nil && !last.limit.hit && last.At != nil && now.Sub(*last.At) >= leadQuietAfter && asks(last.Text) == ""
}

// leadLimit gives when the usage limit that stopped the lead of w resets, or
// zero: it is at none, or Hagos cannot tell. kind is its harness. Ask only for
// a lead that is idle: one that works again may have said nothing yet.
func (a *app) leadLimit(w workstream.Workstream, kind string) time.Time {
	last := latestReply(kind, w.Lead, reviewMark(a.leadConfig(w)))
	if last == nil {
		return time.Time{}
	}
	return last.limit.resets
}

// limitLook is what a look at a lead that is at its usage limit saw.
type limitLook struct {
	at     time.Time
	resets time.Time
}

// atLimit gives when the usage limit of w's idle lead resets, or zero when it
// can take news. A lead at a limit can be there for days, so its session log
// is not read at each tick.
func (n *newsWatcher) atLimit(w workstream.Workstream, kind string, now time.Time) time.Time {
	before := n.limits[w.Name]
	if limitHolds(before.resets, now) && now.Sub(before.at) < leadLimitLook {
		return before.resets
	}

	resets := n.a.leadLimit(w, kind)
	if !limitHolds(resets, now) {
		delete(n.limits, w.Name)
		return time.Time{}
	}
	n.limits[w.Name] = limitLook{now, resets}
	if !resets.Equal(before.resets) {
		logf("workstream %s: news, but the lead is %s: they wait", w.Name, limitText(resets, now))
	}
	return resets
}

// limitHolds tells whether news wait for a lead whose usage limit resets then
// (zero: it is at none).
func limitHolds(resets, now time.Time) bool {
	return !resets.IsZero() && now.Before(resets.Add(leadLimitWait))
}

// limitText says that a lead is at its usage limit, and until when. After the
// reset it says so too: the lead goes on by itself, or gets the news soon.
func limitText(resets, now time.Time) string {
	if !now.Before(resets) {
		return "stopped at its usage limit, which has reset"
	}
	return "at its usage limit until " + resets.Local().Format("Jan 2 15:04")
}

// leadIsClosed tells whether the watch service closed the lead of w, and none
// runs since. status is of the lead's row.
func leadIsClosed(w workstream.Workstream, status string) bool {
	runs := status != "" && status != "stopped" && status != "no agent"
	return !w.LeadClosed.IsZero() && w.Ended.IsZero() && !runs
}

// closedLead says for hagos workstream show that the lead is closed, and what
// starts it again.
func closedLead(w workstream.Workstream) string {
	s := "closed on " + w.LeadClosed.Local().Format("Jan 2 15:04") + ", as nothing had happened for a day. "
	if leadReturns(w) {
		s += "It starts again when there are news. "
	}
	return s + "Start it now: " + leadCommand(w, false)
}

// startLead runs hagos with args through your login shell, as the queue does
// (a variable for tests).
var startLead = func(args []string) error {
	self, err := os.Executable()
	if err != nil {
		self = "hagos"
	}
	command := []string{"exec", config.ShellQuote(self)}
	for _, arg := range args {
		command = append(command, config.ShellQuote(arg))
	}

	ctx, cancel := context.WithTimeout(context.Background(), leadStartWait)
	defer cancel()
	out, err := config.LoginShell(ctx, strings.Join(command, " ")).CombinedOutput()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("the start took more than %s", leadStartWait)
	}
	why, _ := config.StartError(strings.TrimSpace(config.ShellNoise.ReplaceAllString(string(out), "")))
	return errors.New(config.FirstNonEmpty(why, err.Error()))
}
