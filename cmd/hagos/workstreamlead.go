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
	"github.com/haplydev/hagos/internal/workstream"
)

// A new lead (#364). When there are news and no agent leads the workstream
// (you closed it, it crashed, the Mac started again), the watch service starts
// one in the same folder. It gets the news as the old one would, once it is
// idle, so a start that fails loses nothing.

const (
	leadStartsMax = 2               // starts before you are told instead
	leadStartWait = 2 * time.Minute // for one start
	leadRoomWait  = 10 * time.Minute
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

// noLead starts a lead for w, which has none, to take the news. When it
// cannot, it tells you why, once for each reason.
func (n *newsWatcher) noLead(db *sql.DB, l *watchLook, w workstream.Workstream, ready []newsItem, now time.Time) error {
	if n.gone[w.Name].IsZero() {
		n.gone[w.Name] = now
	}
	gone := now.Sub(n.gone[w.Name])
	if gone < noLeadAfter {
		return nil
	}

	if !config.DirExists(w.Lead) {
		return n.sayNoLead(db, w, leadNoFolder, fmt.Sprintf("%s. The lead's folder is gone (%s), so none can start. End the workstream: hagos workstream end %s",
			newsShort(ready), config.Tilde(w.Lead), w.Name))
	}
	if w.LeadStarts >= leadStartsMax {
		return n.sayNoLead(db, w, leadFailed, fmt.Sprintf("%s. Hagos started a lead %d times, the last time: %s. Start it yourself: %s",
			newsShort(ready), w.LeadStarts, leadFailure(w), leadCommand(w, false)))
	}
	if here := n.here(l); here.Full() {
		if gone < leadRoomWait {
			return nil
		}
		return n.sayNoLead(db, w, leadFull, fmt.Sprintf("%s. This machine is full: %s. The lead starts when there is room. Start it now: %s",
			newsShort(ready), here.Describe(), leadCommand(w, true)))
	}
	return n.newLead(db, w)
}

// here is this machine with the agents of the look. As for other work that
// has its folder already, only the number of agents counts, not the load.
func (n *newsWatcher) here(l *watchLook) fleet.Candidate {
	cfg, err := config.Load(&git.Repo{}) // as it is now, not when the watch started
	if err != nil {
		cfg = n.a.cfg
	}
	return fleet.Candidate{Machine: fleet.LocalMachine(cfg),
		Info: &fleet.NodeInfo{Agents: len(l.agents), Working: fleet.CountWorking(l.agents), Load: fleet.LoadAverage(), CPUs: fleet.NumCPU()}}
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
		w.LeadError = ""
		return nil
	})
	if errors.Is(err, errNotActive) {
		return nil
	}
	if err != nil {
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
	logf("workstream %s: the lead could not start: %v", w.Name, err)
	why := config.Truncate(oneLine(termSafe(err.Error())), 300)
	return n.save(db, w.Name, func(w *workstream.Workstream) { w.LeadError = why })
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
