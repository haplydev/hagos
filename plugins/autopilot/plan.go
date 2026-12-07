package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The plan gate. Under plan_gate the agent writes .agentctl/plan.md and
// waits. On its done event the model judges the plan with the repo's notes
// (from the lessons plugin), and autopilot sends a go-ahead with the notes
// that fit, or asks you with a notification. What you answer the agent is a
// correction, and lessons picks it up when the worktree is removed.

// planApproved is the go-ahead. The notes that fit come below it.
const planApproved = "Plan approved. Go on."

const (
	notesSent   = 10  // notes a go-ahead hands on, at most
	noteTextMax = 300 // characters of each
)

// planQuestion is what the model judges. It goes as JSON, so text in it
// cannot end the data and start what looks like our instructions.
type planQuestion struct {
	Task       string      `json:"task"`
	Plan       string      `json:"plan"`
	Confidence int         `json:"confidence"`
	Notes      []modelNote `json:"notes"`
}

type modelNote struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	From string `json:"from"`
	Text string `json:"text"`
}

// planVerdict is what the model answers.
type planVerdict struct {
	Go    bool     `json:"go"`
	Why   string   `json:"why"`
	Notes []string `json:"notes"`
}

// planDecision is what autopilot does with a plan.
type planDecision struct {
	Go    bool
	Why   string // for you: in the notification, or the log
	Notes []note // the notes that fit, for the go-ahead
	Asked bool   // the model was asked
}

// decidePlan judges p. A plan below min_confidence is for you, without a
// model call. Notes it cannot get are no reason to stop: the gate works
// without them, and says why in log. An error is only the model's.
func decidePlan(ctx context.Context, w *world, cfg config, task, repo string, p *plan, log io.Writer) (planDecision, error) {
	if p.Confidence < cfg.MinConfidence {
		why := fmt.Sprintf("confidence %d/5 is below %d", p.Confidence, cfg.MinConfidence)
		if p.Confidence == 0 {
			why = "the plan gives no confidence: N/5"
		}
		return planDecision{Why: why}, nil
	}
	if p.Truncated {
		// The model would see only the start, but confidence is from
		// the end: a go would be for work it never read.
		return planDecision{Why: "the plan is longer than agentctl gives (64 KB), so a person reads it all"}, nil
	}
	notes, err := w.notes(ctx, repo)
	if err != nil {
		fmt.Fprintf(log, "no notes for %s, judging the plan without them: %s\n", repo, truncate(oneLine(err.Error()), 200))
	}
	q := planQuestion{Task: task, Plan: p.Text, Confidence: p.Confidence, Notes: []modelNote{}}
	for _, n := range notes {
		q.Notes = append(q.Notes, modelNote{ID: n.ID, Kind: n.Kind, From: n.From, Text: n.Text})
	}
	prompt := strings.ReplaceAll(planPrompt, "{min_confidence}", strconv.Itoa(cfg.MinConfidence))
	said, err := w.model(ctx, cfg, prompt, q)
	if err != nil {
		return planDecision{}, err
	}
	v, ok := parseVerdict(said)
	if !ok {
		return planDecision{Why: fmt.Sprintf("the model gave no answer I can read (%q)", truncate(oneLine(said), 100)), Asked: true}, nil
	}
	d := planDecision{Go: v.Go, Why: truncate(oneLine(v.Why), 300), Asked: true}
	if d.Why == "" {
		d.Why = "the model gave no reason"
	}
	if d.Go {
		// Only notes the model was given, once each, in their order:
		// what goes to the agent is their text, never the model's words.
		for _, n := range notes {
			if slices.Contains(v.Notes, n.ID) && n.ID != "" && strings.TrimSpace(n.Text) != "" && len(d.Notes) < notesSent {
				d.Notes = append(d.Notes, n)
			}
		}
	}
	return d, nil
}

// parseVerdict reads the model's JSON, also inside a ```json fence or with
// words around it. Only a real true is a go.
func parseVerdict(said string) (planVerdict, bool) {
	var v planVerdict
	start, end := strings.Index(said, "{"), strings.LastIndex(said, "}")
	if start < 0 || end < start {
		return v, false
	}
	var raw struct {
		Go    *bool    `json:"go"`
		Why   string   `json:"why"`
		Notes []string `json:"notes"`
	}
	if err := json.Unmarshal([]byte(said[start:end+1]), &raw); err != nil || raw.Go == nil {
		return v, false
	}
	return planVerdict{Go: *raw.Go, Why: raw.Why, Notes: raw.Notes}, true
}

// goAhead is the text a go-ahead sends: planApproved, and the notes.
func goAhead(notes []note) string {
	if len(notes) == 0 {
		return planApproved
	}
	lines := []string{planApproved, "", "Notes from earlier work in this repo:"}
	for _, n := range notes {
		lines = append(lines, "- "+truncate(oneLine(n.Text), noteTextMax))
	}
	return strings.Join(lines, "\n")
}

// handlePlan is handleEvent for an agent that waits on its plan. Each plan
// is judged once, and a start gets at most one go-ahead: a new plan after
// that is for a person. The plan answer does not count against max.
func handlePlan(ctx context.Context, w *world, cfg config, st *state, wt *worktreeState, ev event, in *info, name string, deadline time.Time, log io.Writer) error {
	skip := func(format string, args ...any) error {
		fmt.Fprintf(log, "%s: plan not answered: %s\n", ev.Worktree, fmt.Sprintf(format, args...))
		return nil
	}
	if !cfg.plans() {
		return skip("plan = false, so a person answers it")
	}
	id := replyID(in.Plan.Text, &in.Plan.At)
	if wt.judged(id) {
		return nil // done also comes when you look at the agent
	}
	if wt.PlanGo {
		return skip("a plan got a go-ahead already in this start, so a person answers a new one")
	}
	askCtx, cancelAsk := context.WithDeadline(ctx, deadline.Add(-promptReserve))
	d, err := decidePlan(askCtx, w, cfg, taskText(ev.Task, in.Task), firstNonEmpty(ev.Repo, in.GitHub), in.Plan, log)
	cancelAsk()
	if err != nil {
		return err
	}
	if time.Until(deadline) < promptReserve {
		// No time left to send it: mark nothing, so agentctl's next try
		// of this event judges it again.
		return fmt.Errorf("%s: the model took too long to leave time for the answer; trying again later", ev.Worktree)
	}
	// Mark it before it is sent: a crash after the prompt must not give
	// a second go-ahead.
	wt.Plans, wt.At = append(wt.Plans, id), time.Now()
	wt.PlanGo = d.Go
	if err := st.save(); err != nil {
		return err
	}
	if !d.Go {
		// Best effort: agentctl notify shows it at once, then waits for
		// the phone pushes, and may be stopped then. A try again would
		// show it twice, and the watch's "has a plan ready" is there too.
		if err := w.notify(ctx, "Plan for "+ev.Worktree+" needs you", d.Why); err != nil {
			fmt.Fprintf(log, "%s: plan for you (%s), but the notification: %s\n", ev.Worktree, d.Why, truncate(oneLine(err.Error()), 200))
			return nil
		}
		fmt.Fprintf(log, "%s: plan sent to you: %s\n", ev.Worktree, d.Why)
		return nil
	}
	if err := w.prompt(ctx, name, goAhead(d.Notes)); err != nil {
		// Not sent: take it back, so the next try of this event sends it.
		wt.Plans, wt.PlanGo = wt.Plans[:len(wt.Plans)-1], false
		if serr := st.save(); serr != nil {
			return fmt.Errorf("%w (and the state: %v)", err, serr)
		}
		return err
	}
	fmt.Fprintf(log, "%s: plan approved with %d notes (%s), work by %s\n", ev.Worktree, len(d.Notes), d.Why, firstNonEmpty(ev.Task.startedBy(), "you"))
	return nil
}
