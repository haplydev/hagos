package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

const (
	learnedLinesMax = 30   // lines of one learned.md kept
	messagesMax     = 30   // of your messages to one agent, the last ones
	messageMax      = 1500 // runes of one message the model reads
)

// handleDestroyed reads the archive of a removed worktree: the lines of
// its learned.md are kept as facts at once, and what you wrote to its
// agent waits for the watch, which asks the model which of it holds beyond
// that task. It only returns an error when asking again can help (the
// machine is away), as agentctl holds the plugin's next events until then.
func handleDestroyed(ctx context.Context, w *world, ev event, log io.Writer) error {
	name, err := ev.target()
	if err != nil {
		fmt.Fprintf(log, "%s: not read: %v\n", ev.Worktree, err)
		return nil
	}
	a, err := w.archive(ctx, name)
	if errors.Is(err, errNotArchived) {
		fmt.Fprintf(log, "%s: nothing to learn, it is not in the archive\n", ev.Worktree)
		return nil
	}
	if err != nil {
		return err
	}
	// The newest record by that name. A worktree removed by hand has none,
	// and an older one by the same name may be there: not that one.
	if a.ID == "" || (ev.Branch != "" && a.Branch != ev.Branch) ||
		!(strings.EqualFold(a.GitHub, ev.Repo) || strings.EqualFold(a.Repo, ev.Repo)) {
		fmt.Fprintf(log, "%s: nothing to learn, the archive by that name is of another worktree\n", ev.Worktree)
		return nil
	}
	now := time.Now()
	facts := learnedFacts(ev, a, now)
	p := yourMessages(a, now)
	if len(facts) == 0 && p == nil {
		return nil // the most common case: nothing written
	}
	unlock, err := lock()
	if err != nil {
		return err
	}
	defer unlock()
	rs, err := loadRepo(ev.Repo)
	if err != nil {
		return err
	}
	if _, ok := rs.Archives[a.ID]; ok {
		return nil // the same event again
	}
	if rs.Archives == nil {
		rs.Archives = map[string]time.Time{}
	}
	rs.Archives[a.ID] = now
	n := rs.add(facts)
	if p != nil {
		rs.Pending = append(rs.Pending, *p)
	}
	if err := rs.save(now); err != nil {
		return err
	}
	if n > 0 {
		fmt.Fprintf(log, "%s: kept %s from the learned.md of %s\n", ev.Repo, count(n, "new fact"), ev.Worktree)
	}
	if p != nil {
		fmt.Fprintf(log, "%s: %s to %s wait for the model\n", ev.Repo, count(len(p.Messages), "message"), ev.Worktree)
	}
	return nil
}

// listMark is the mark of a list item: "- ", "* ", "1. ".
var listMark = regexp.MustCompile(`^([-*+]|\d+[.)])\s+`)

// learnedFacts are the lines of the archived learned.md, without list
// marks, headings and fences. Each is a fact, from the agent.
func learnedFacts(ev event, a *archived, now time.Time) []finding {
	var fs []finding
	for line := range strings.SplitSeq(a.Learned, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") || strings.HasPrefix(line, "```") {
			continue
		}
		line = oneLine(listMark.ReplaceAllString(line, ""))
		if line == "" || len(fs) == learnedLinesMax {
			continue
		}
		f := finding{
			// Per branch: one fact that two agents had to find out counts
			// twice, which tells the weekly agent it matters.
			ID: hash("learned", ev.Repo, a.Branch, strings.ToLower(line))[:16], At: now, Kind: kindFact,
			From: fromAgent, Branch: a.Branch, Title: line,
		}
		if a.PR != nil {
			f.PR = a.PR.Number
		}
		if len([]rune(line)) > titleMax {
			f.Body = line
		}
		fs = append(fs, f)
	}
	return fs
}

// yourMessages is what you wrote to the agent, for the model; nil when you
// wrote nothing after the task.
func yourMessages(a *archived, now time.Time) *pending {
	var msgs []string
	for _, m := range a.YourMessages {
		if t := strings.TrimSpace(printable(m.Text)); t != "" {
			msgs = append(msgs, truncate(t, messageMax))
		}
	}
	if len(msgs) == 0 {
		return nil
	}
	p := &pending{Archive: a.ID, At: now, Branch: a.Branch, Messages: msgs[max(0, len(msgs)-messagesMax):]}
	if a.PR != nil {
		p.PR = a.PR.Number
	}
	if a.Task != nil {
		p.Task = truncate(oneLine(printable(firstNonEmpty(a.Task.Title, a.Task.Text))), 300)
	}
	return p
}
