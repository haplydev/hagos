package main

import (
	"database/sql"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/workstream"
)

// You hear from the lead only (#364). The lead is told when a piece is done,
// so you get no notification of it. But a question must not wait for ever:
// when the lead has not answered it in ten minutes, you get it.

const (
	answerWait  = 10 * time.Minute // for the lead to answer a piece
	questionLen = 300              // characters of a question you get
	questionIn  = 3                // paragraphs at the end of a reply that can have it
)

// leadHears tells whether the lead of a workstream is told that the work of
// task is done, so you need not be. When that is not known, you are told.
func leadHears(task *fleet.EventTask) bool {
	if task == nil || task.Labels[workstreamLabel] == "" {
		return false
	}
	db, err := workstream.DB()
	if err != nil {
		return false
	}

	// Before the watch has looked at it (Read), what happens is no news. When
	// no lead could be started (LeadSaid), nobody else hears of it.
	w, err := workstream.Get(db, task.Labels[workstreamLabel])
	return err == nil && w.Status() == workstream.Active && w.Read != 0 && w.LeadSaid == ""
}

// asksRE finds a sentence that ends with "?". A URL with a query is none.
var asksRE = regexp.MustCompile("\\?[\"'”’)*_`]*(\\s|$)")

var paragraphRE = regexp.MustCompile(`\n[ \t\r]*\n`)

// question is what a piece that stopped wants to know, on one line, or "".
func question(it newsItem, saw pieceNow) string {
	switch {
	case it.yours:
		return "" // you got a notification of that already
	case it.plan || saw.plan:
		return "it wrote a plan, and waits for an answer to it"
	case saw.away:
		return "it stopped, and Hagos could not ask its machine what it said"
	case saw.reply == "" && it.ev.PR == nil:
		return "it stopped with no PR, and Hagos cannot read its last reply"
	}
	return asks(saw.reply)
}

// asks is the question an agent's reply ends with, on one line, or "".
func asks(reply string) string {
	parts := paragraphRE.Split(reply, -1)
	parts = slices.DeleteFunc(parts, func(p string) bool { return oneLine(p) == "" })
	for _, p := range slices.Backward(parts[max(0, len(parts)-questionIn):]) {
		all := asksRE.FindAllStringIndex(p, -1)
		if len(all) == 0 {
			continue
		}

		// Of a long paragraph the end, as that has the question.
		q := []rune(oneLine(termSafe(strings.ToValidUTF8(p[:all[len(all)-1][1]], ""))))
		if len(q) > questionLen {
			q = append([]rune("…"), q[len(q)-questionLen+1:]...)
		}
		return string(q)
	}
	return ""
}

// lateQuestion is one you get, as the lead has not answered it.
type lateQuestion struct {
	ev   pluginEvent // of the piece
	text string
}

// tell gives it to you. A click goes to the piece, where you can answer.
func (q lateQuestion) tell(w workstream.Workstream, why string) {
	target := q.ev.Worktree
	if q.ev.Machine != fleet.LocalName() {
		target += "@" + q.ev.Machine
	}
	title := w.Name + ": a piece waits for an answer"
	body := fmt.Sprintf("%s: %s (%s)", newsWho(w, q.ev), q.text, why)
	logf("%s (%s)", title, body)
	workstreamNotify(title, body, target)
}

// newsPieceEvent has what newsPiece made key of.
func newsPieceEvent(key string) pluginEvent {
	parts := append(strings.SplitN(key, "|", 4), "", "", "")
	return pluginEvent{Machine: parts[0], Repo: parts[1], Worktree: parts[2], Branch: parts[3]}
}

// pieceWorktree is the worktree of the piece key, or nil: it is gone, or on
// another branch now.
func pieceWorktree(key string, worktrees map[string]worktreeState) *worktreeState {
	for _, wt := range worktrees {
		if newsPiece(wt.event("done")) == key {
			return &wt
		}
	}
	return nil
}

// openQuestions tells whether the lead of w was told a question that is not
// answered yet, as far as the watch knows.
func openQuestions(w workstream.Workstream) bool {
	for _, round := range w.Rounds {
		if round.Question != "" {
			return true
		}
	}
	return false
}

// unanswered gives you the questions the lead of w was told and has not
// answered in time, each once. evs are the events it was not told yet: a piece
// that has one went on. It changes w as it changes the saved one.
func (n *newsWatcher) unanswered(db *sql.DB, l *watchLook, w *workstream.Workstream, evs []pluginEvent, now time.Time) error {
	if !openQuestions(*w) {
		return nil
	}

	seen, ok := loadEventState()
	if !ok {
		return nil // after a long sleep: until the watch has looked at the worktrees again
	}

	newer := map[string]bool{}
	for _, ev := range evs {
		if ev.Type != "checks_failed" { // it can come while the question is open
			newer[newsPiece(ev)] = true
		}
	}
	status := l.pieceStatus(n.machines())

	rounds := maps.Clone(w.Rounds)
	var late []lateQuestion
	for _, key := range slices.Sorted(maps.Keys(rounds)) {
		round := rounds[key]
		if round.Question == "" {
			continue
		}

		ev := newsPieceEvent(key)
		agent, reviewing := "", false
		if wt := pieceWorktree(key, seen.Worktrees); wt != nil {
			agent, reviewing = pieceStatusNow(*wt, status)
		}

		switch {
		case newer[key] || agent == "working" || agent == "blocked":
			// It went on, or its PR or worktree ended: news of its own.
		case now.Sub(round.At) < answerWait, reviewing && now.Sub(round.At) < newsReviewMax:
			continue
		default:
			late = append(late, lateQuestion{ev, round.Question})
		}
		round.Question = ""
		rounds[key] = round
	}
	if maps.Equal(rounds, w.Rounds) {
		return nil
	}

	w.Rounds = rounds
	err := n.save(db, w.Name, func(w *workstream.Workstream) { w.Rounds = rounds })
	// Also when it was not saved: nothing more happens until it is, so you
	// get it once.
	for _, q := range late {
		q.tell(*w, fmt.Sprintf("the lead has not answered in %d minutes", int(answerWait.Minutes())))
	}
	return err
}

// waitingSince has since when each stop (its event) waits for a lead that
// cannot be told.
type waitingSince map[string]time.Time

// leadBusy gives you the questions that wait because the lead of w cannot be
// told now: it works, or waits for you itself. The time counts from when the
// lead could have had them: a review before that is no wait for the lead.
func (n *newsWatcher) leadBusy(db *sql.DB, w workstream.Workstream, ready []newsItem, leadStatus string, now time.Time) error {
	rounds := map[string]workstream.Round{}
	maps.Copy(rounds, w.Rounds)
	before, waits := n.busy[w.Name], waitingSince{}
	n.busy[w.Name] = waits // without the ones that are no news any more

	var late []lateQuestion
	for _, it := range ready {
		key := newsPiece(it.ev)
		round := rounds[key]
		if !it.stopped() || it.yours || round.Checked == it.ev.ID {
			continue
		}

		since, ok := before[it.ev.ID]
		if !ok {
			since = now
		}
		waits[it.ev.ID] = since
		if now.Sub(since) < answerWait {
			continue
		}

		saw := n.a.askPiece(it, round.At)
		if saw.away {
			waits[it.ev.ID] = now // ask again, but not at each look: it can take long
			continue
		}
		if q := question(it, saw); q != "" {
			late = append(late, lateQuestion{it.ev, q})
		}
		round.Checked = it.ev.ID
		rounds[key] = round
	}
	if maps.Equal(rounds, w.Rounds) {
		return nil
	}

	why := "the lead still works on something else"
	if leadStatus == "blocked" {
		why = "the lead waits for you too"
	}
	err := n.save(db, w.Name, func(w *workstream.Workstream) { w.Rounds = rounds })
	for _, q := range late {
		q.tell(w, why)
	}
	return err
}
