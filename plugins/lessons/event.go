package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"
)

// event is what Hagos' event hook sends on stdin (the fields we use).
type event struct {
	ID       string    `json:"id"`
	Type     string    `json:"type"`
	At       time.Time `json:"at"`
	Machine  string    `json:"machine"`
	Repo     string    `json:"repo"`
	Worktree string    `json:"worktree"`
	Branch   string    `json:"branch"`
	PR       *struct {
		Number   int    `json:"number"`
		URL      string `json:"url"`
		CausedBy []int  `json:"caused_by"` // merged: the PRs that caused what this one fixed
	} `json:"pr"`
	Task *struct {
		Kind   string `json:"kind"`
		ID     string `json:"id"` // a plugin's task: the link it resolved
		Plugin string `json:"plugin"`
	} `json:"task"`
	Review *struct {
		State    string          `json:"state"`
		Count    int             `json:"count"`
		Findings []reviewFinding `json:"findings"`
	} `json:"review"`
}

// target is how Hagos finds the worktree: name@machine, on any machine.
func (ev event) target() (string, error) {
	name := ev.Worktree
	if name == "" || strings.HasPrefix(name, "-") || strings.ContainsAny(name, " \t\n@") {
		return "", fmt.Errorf("no worktree name I can pass on: %q", name)
	}
	if ev.Machine != "" {
		name += "@" + ev.Machine
	}
	return name, nil
}

func (ev event) prNumber() int {
	if ev.PR == nil {
		return 0
	}
	return ev.PR.Number
}

// hookBudget is what we take of the 30 seconds the watch gives the event
// hook. A variable for tests.
var hookBudget = 25 * time.Second

// handleEvent keeps the findings of a review event. Of a PR that was merged
// it keeps the bots' and people's comments, and what an earlier PR broke
// when this one fixed it. What it does goes to log (the watch log). An
// error makes Hagos try the event again later, so it only returns one
// when that can help. Each finding has an ID from what it is, so an event
// that comes twice, or a review that finds the same again, counts once.
func handleEvent(ctx context.Context, w *world, cfg config, r io.Reader, log io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, hookBudget)
	defer cancel()
	var ev event
	if err := json.NewDecoder(r).Decode(&ev); err != nil {
		return fmt.Errorf("reading the event: %w", err)
	}
	if ev.Repo == "" || !cfg.wants(ev.Repo) {
		return nil
	}
	var fs []finding
	var from string // where fs is from, for the log
	switch ev.Type {
	case "destroyed":
		if err := handleDestroyed(ctx, w, ev, log); err != nil {
			return err
		}
		return forgetBranch(ev)
	case "started":
		return handleStarted(ev)
	case "review":
		fs = reviewFindings(ctx, w, ev, log)
		from = "the review of " + ev.Worktree
	case "merged":
		if err := landRules(ev, log); err != nil {
			return err
		}
		if ev.prNumber() == 0 || !ghRepo.MatchString(ev.Repo) {
			return nil // not a GitHub PR
		}
		comments, err := w.prComments(ctx, ev.Repo, ev.prNumber())
		if err != nil {
			return err // GitHub keeps them; the next try reads them
		}
		fs = commentFindings(cfg, ev, comments)
		from = fmt.Sprintf("the bots and people on #%d", ev.prNumber())

		broke, err := brokeFindings(ctx, w, ev, log)
		if err != nil {
			return err
		}
		for _, f := range broke {
			from += fmt.Sprintf(", and what %s broke", f.causedBy())
		}
		fs = append(fs, broke...)
	default:
		return nil
	}
	if len(fs) == 0 {
		return nil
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
	n := rs.add(fs)
	if n == 0 {
		return nil
	}
	if err := rs.save(time.Now()); err != nil {
		return err
	}
	fmt.Fprintf(log, "%s: kept %s from %s\n", ev.Repo, count(n, "new finding"), from)
	return nil
}

// handleStarted keeps when the work on a branch started, so a rule that
// lands after it is not held against it. Only for a repo it keeps
// something of: a repo with a weekly PR has that.
func handleStarted(ev event) error {
	if ev.Branch == "" {
		return nil
	}
	at := ev.At
	if at.IsZero() {
		at = time.Now()
	}
	unlock, err := lock()
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := os.Stat(repoFile(ev.Repo)); err != nil {
		return nil
	}
	rs, err := loadRepo(ev.Repo)
	if err != nil {
		return err
	}
	if !rs.started(ev.Branch, at) {
		return nil
	}
	return rs.save(time.Now())
}

// forgetBranch drops when the work on a removed worktree's branch
// started: the branch is deleted with it, and new work may get the same
// name later. Its findings keep the start, as the weekly run sorts them
// later. The merged event of that worktree comes before this.
func forgetBranch(ev event) error {
	if ev.Branch == "" {
		return nil
	}
	unlock, err := lock()
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := os.Stat(repoFile(ev.Repo)); err != nil {
		return nil
	}
	rs, err := loadRepo(ev.Repo)
	if err != nil {
		return err
	}
	if !rs.forget(ev.Branch) {
		return nil
	}
	return rs.save(time.Now())
}

// landRules keeps when the rules of a weekly PR landed, when ev is the
// merge of one: per kind of mistake and fault the run had, so the next
// weekly runs can tell if the rule worked. All the run's kinds count; the
// agent may have found a kind already had a rule, and that rule now counts
// from here.
func landRules(ev event, log io.Writer) error {
	if ev.Task == nil || ev.Task.Plugin != "lessons" {
		return nil
	}
	id, ok := strings.CutPrefix(ev.Task.ID, runURLPrefix)
	if !ok || !runIDRe.MatchString(id) {
		return nil
	}
	run, err := loadRun(id)
	if err != nil {
		// Gone after keepFor, or removed by hand: nothing to tell from.
		fmt.Fprintf(log, "%s: the rules of #%d are not counted: %v\n", ev.Repo, ev.prNumber(), err)
		return nil
	}
	kinds := slices.Concat(run.Groups, run.Broke)
	if len(kinds) == 0 {
		return nil // only facts and corrections: no kind to count
	}
	at := ev.At
	if at.IsZero() {
		at = time.Now()
	}
	unlock, err := lock()
	if err != nil {
		return err
	}
	defer unlock()
	// The run's repo, as the findings were kept under it.
	rs, err := loadRepo(run.Repo)
	if err != nil {
		return err
	}
	var landed []string
	for _, g := range kinds {
		if rs.land(g.Name, id, ev.prNumber(), at) {
			landed = append(landed, g.Name)
		}
	}
	if len(landed) == 0 {
		return nil // the same event again
	}
	if err := rs.save(time.Now()); err != nil {
		return err
	}
	fmt.Fprintf(log, "%s: the rules of #%d landed, for %s\n", run.Repo, ev.prNumber(), count(len(landed), "kind"))
	return nil
}

// reviewFindings are the findings of a review event, with their text from
// the review file when it is still the one the event is about. The file may
// be gone (the worktree was removed) or replaced: then only the titles in
// the event are kept, which is most of what a rule needs.
func reviewFindings(ctx context.Context, w *world, ev event, log io.Writer) []finding {
	if ev.Review == nil || ev.Review.State != "findings" || len(ev.Review.Findings) == 0 {
		return nil
	}
	got := ev.Review.Findings
	if name, err := ev.target(); err != nil {
		fmt.Fprintf(log, "%s: only the titles: %v\n", ev.Worktree, err)
	} else if full, err := w.review(ctx, name); err != nil {
		fmt.Fprintf(log, "%s: only the titles, the review file could not be read: %v\n", ev.Worktree, err)
	} else if !sameReview(got, full) {
		fmt.Fprintf(log, "%s: only the titles, the review file is a newer review\n", ev.Worktree)
	} else {
		got = full // also the findings past the event's 20
	}
	var fs []finding
	for _, f := range got {
		fs = append(fs, finding{
			ID: hash("review", ev.Repo, ev.Branch, strings.ToLower(oneLine(f.Title)))[:16], At: time.Now(),
			From: "review", Branch: ev.Branch, PR: ev.prNumber(),
			Title: f.Title, Severity: f.Severity, Where: f.Where, Body: f.Body,
		})
	}
	return fs
}

// sameReview tells if the file's findings are the ones the event has (the
// event has at most 20).
func sameReview(ev, file []reviewFinding) bool {
	if len(file) < len(ev) {
		return false
	}
	for i, f := range ev {
		if oneLine(f.Title) != oneLine(file[i].Title) {
			return false
		}
	}
	return true
}

// replyMark ends every reply Hagos posts for an agent, as you.
const replyMark = "<!-- hagos:reply -->"

// oldReplyMark ends the replies posted before the rename (agentctl).
const oldReplyMark = "<!-- agentctl:reply -->"

// trusted are the people whose PR comments and fixes count: not anyone who can
// comment on a public repo, as the weekly agent edits AGENTS.md with them.
var trusted = []string{"OWNER", "MEMBER", "COLLABORATOR"}

// commentFindings are the comments the reviewing bots left on the PR, and
// the ones people of the repo left that start a thread. A reply in a
// thread is most often an agent's answer, posted as you by Hagos
// feedback. A comment
// may also be praise or a summary; the weekly grouping drops those.
func commentFindings(cfg config, ev event, cs []comment) []finding {
	var fs []finding
	for _, c := range cs {
		body := strings.TrimSpace(c.Body)
		if body == "" || strings.Contains(body, replyMark) || strings.Contains(body, oldReplyMark) {
			continue
		}
		person := c.User.Type == "User" && c.InReplyTo == 0 && slices.Contains(trusted, c.Association)
		if !cfg.reviewer(c.User.Login, c.User.Type) && !person {
			continue
		}
		where := c.Path
		if where != "" && c.Line > 0 {
			where += fmt.Sprintf(":%d", c.Line)
		}
		fs = append(fs, finding{
			ID: hash("pr", ev.Repo, c.kind, fmt.Sprint(c.ID))[:16], At: time.Now(),
			From: c.User.Login, Branch: ev.Branch, PR: ev.prNumber(), URL: c.URL,
			Title: commentTitle(body), Where: where, Body: body,
		})
	}
	return fs
}

// commentTitle is the first line of a comment that says something, without
// Markdown marks.
func commentTitle(body string) string {
	for line := range strings.SplitSeq(body, "\n") {
		line = strings.NewReplacer("**", "", "__", "").Replace(line)
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#*>-_ \t"))
		line = strings.TrimSpace(strings.TrimRight(line, "*_ "))
		if line != "" && !strings.HasPrefix(line, "<!--") && !strings.HasPrefix(line, "```") {
			return line
		}
	}
	return ""
}
