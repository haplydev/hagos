package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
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
	Task     *task     `json:"task"`
	PR       *pr       `json:"pr"`
}

// maxAge is how old a done event may be and still be answered. Hagos
// tries a failed event again for a day; by then someone has looked, or the
// stop is no longer the agent's last word.
const maxAge = 15 * time.Minute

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

// key is the agent's work in the state: the same name on another branch,
// or another machine, is other work, and so is a new start on the same
// branch (Renovate starts a new agent on renovate/<pkg> each time). started
// is info's started_at, when the worktree got its task.
func (ev event) key(started *time.Time) string {
	k := ev.Machine + "|" + ev.Repo + "|" + ev.Worktree + "|" + ev.Branch
	if started != nil {
		k += "|" + started.UTC().Format(time.RFC3339Nano)
	}
	return k
}

// The watch kills the event hook after 30 seconds. hookBudget is what we
// take of that, and promptReserve what hagos prompt (ssh to another
// machine, maybe) needs of it at the end. Variables for tests.
var (
	hookBudget    = 25 * time.Second
	promptReserve = 6 * time.Second
)

// handleEvent answers a done event's stop when it is an easy one. What it
// skips, and why, goes to log (the watch log). An error makes Hagos try
// the event again later, so it only returns one when that can help.
// Hagos sends a plugin one event at a time, so two of these never run
// at once.
func handleEvent(ctx context.Context, w *world, cfg config, r io.Reader, log io.Writer) error {
	// One deadline for the whole hook: a kill by the watch between counting
	// the answer and sending it would use up an answer and send nothing.
	ctx, cancel := context.WithTimeout(ctx, hookBudget)
	defer cancel()
	deadline, _ := ctx.Deadline()
	var ev event
	if err := json.NewDecoder(r).Decode(&ev); err != nil {
		return fmt.Errorf("reading the event: %w", err)
	}
	if ev.Type != "done" {
		return nil
	}
	skip := func(format string, args ...any) error {
		fmt.Fprintf(log, "%s: not answered: %s\n", ev.Worktree, fmt.Sprintf(format, args...))
		return nil
	}
	if !ev.At.IsZero() && time.Since(ev.At) > maxAge {
		return skip("the stop is from %s", ev.At.Local().Format("Jan 2 15:04"))
	}
	by := ev.Task.startedBy()
	if by == "" && !cfg.Own {
		return nil // your own work: you answer it (own = true changes that)
	}
	if ws := ev.Task.piece(); ws != "" {
		return skip("it is a piece of the workstream %s, and the lead answers", ws)
	}
	name, err := ev.target()
	if err != nil {
		return skip("%v", err)
	}
	st, err := loadState()
	if err != nil {
		return err
	}

	in, err := w.info(ctx, name)
	if err != nil {
		return err // the machine may be away for a moment
	}
	wt := st.worktree(ev.key(in.Started))
	switch {
	case !answersIn(in.Autonomy):
		return skip("autonomy = %s in this repo, so a person answers", in.Autonomy)
	case in.Branch != ev.Branch:
		return skip("it is on %s now, not %s", in.Branch, ev.Branch)
	case in.Agent == nil:
		return skip("no agent runs there")
	case in.Agent.Status == "working" || in.Agent.Status == "blocked":
		return skip("the agent is %s again", in.Agent.Status) // someone answered it
	case in.waitsOnPlan():
		// Never "ship it" to an agent that waits on its plan.
		return handlePlan(ctx, w, cfg, st, wt, ev, in, name, deadline, log)
	case wt.Answers >= cfg.Max:
		return skip("answered %d times already (max = %d)", wt.Answers, cfg.Max)
	case in.LastReply == nil || strings.TrimSpace(in.LastReply.Text) == "":
		// Also what a Hagos from before last_reply gives.
		return skip("no reply from the %s agent (one Hagos cannot read the log of, or Hagos is older than this plugin: brew upgrade hagos, or make install)", in.Agent.Kind)
	}
	// done also comes when you look at the agent: a reply we judged is no
	// new stop.
	seen := replyID(in.LastReply.Text, in.LastReply.At)
	if wt.seen(seen) {
		return nil
	}

	q := question{Task: taskText(ev.Task, in.Task), PR: ev.PR, Reply: in.LastReply.Text}
	askCtx, cancelAsk := context.WithDeadline(ctx, deadline.Add(-promptReserve))
	yes, said, err := w.ask(askCtx, cfg, q)
	cancelAsk()
	if err != nil {
		return err
	}
	if yes && time.Until(deadline) < promptReserve {
		// No time left to send it: count nothing and mark nothing, so
		// Hagos' next try of this event asks again.
		return fmt.Errorf("%s: the model took too long to leave time for hagos prompt; trying again later", ev.Worktree)
	}
	wt.Seen, wt.At = append(wt.Seen, seen), time.Now()
	if !yes {
		if err := st.save(); err != nil {
			return err
		}
		return skip("not an easy stop (the model said %q)", truncate(oneLine(said), 100))
	}
	// Count it before it is sent: a crash after the prompt must not give
	// the worktree one answer more than max.
	wt.Answers++
	if err := st.save(); err != nil {
		return err
	}
	if err := w.prompt(ctx, name, cfg.Answer); err != nil {
		// Not sent: take it back, so the next try of this event can send
		// it. By then the agent may work again, and info says so.
		wt.Answers--
		wt.Seen = wt.Seen[:len(wt.Seen)-1]
		if serr := st.save(); serr != nil {
			return fmt.Errorf("%w (and the state: %v)", err, serr)
		}
		return err
	}
	fmt.Fprintf(log, "%s: answered %q (%d of %d), work by %s\n", ev.Worktree, cfg.Answer, wt.Answers, cfg.Max, firstNonEmpty(by, "you"))
	return nil
}

// answersIn tells whether autopilot answers for work at an autonomy level.
// At local a person is in the loop, and the answer would only tell the
// agent to ship what it may not. A level it does not know may be lower.
func answersIn(level string) bool {
	return slices.Contains([]string{"", "draft", "pr", "automerge"}, level)
}

// check is `hagos-autopilot check <name>`: what the model says about the
// agent's last reply now. It sends nothing, and does not count.
func check(ctx context.Context, w *world, cfg config, name string, out io.Writer) error {
	in, err := w.info(ctx, name)
	if err != nil {
		return err
	}
	by := in.Task.startedBy()
	if by == "" {
		by = "you"
		if !cfg.Own {
			by += " (autopilot leaves it alone; own = true changes that)"
		}
	}
	if ws := in.Task.piece(); ws != "" {
		fmt.Fprintf(out, "work by: %s\nanswer:  none, it is a piece of the workstream %s, and the lead answers\n", by, ws)
		return nil
	}
	if in.waitsOnPlan() {
		return checkPlan(ctx, w, cfg, in, by, out)
	}
	if in.LastReply == nil || strings.TrimSpace(in.LastReply.Text) == "" {
		return fmt.Errorf("%s: no reply in the agent's session log", name)
	}
	yes, said, err := w.ask(ctx, cfg, question{Task: taskText(in.Task, nil), Reply: in.LastReply.Text})
	if err != nil {
		return err
	}
	verdict := "no, a person answers it"
	switch {
	case !answersIn(in.Autonomy):
		verdict = fmt.Sprintf("no, autonomy = %s in this repo, so a person answers it", in.Autonomy)
	case yes:
		verdict = fmt.Sprintf("yes, it would send %q", cfg.Answer)
	}
	fmt.Fprintf(out, "work by: %s\nreply:   %s\nmodel:   %s\nanswer:  %s\n", by, truncate(oneLine(in.LastReply.Text), 300), truncate(oneLine(said), 100), verdict)
	return nil
}

// checkPlan is check for an agent that waits on its plan.
func checkPlan(ctx context.Context, w *world, cfg config, in *info, by string, out io.Writer) error {
	fmt.Fprintf(out, "work by:    %s\nplan:       %s\nconfidence: %d/5\n", by, truncate(oneLine(in.Plan.Text), 300), in.Plan.Confidence)
	if !cfg.plans() {
		fmt.Fprintln(out, "answer:     none, plan = false, so a person answers it")
		return nil
	}
	d, err := decidePlan(ctx, w, cfg, taskText(in.Task, nil), in.GitHub, in.Plan, out)
	if err != nil {
		return err
	}
	switch {
	case !answersIn(in.Autonomy):
		fmt.Fprintf(out, "answer:     none, autonomy = %s in this repo, so a person answers it\n", in.Autonomy)
	case d.Go:
		fmt.Fprintf(out, "answer:     go (%s), it would send:\n%s\n", d.Why, goAhead(d.Notes))
	default:
		fmt.Fprintf(out, "answer:     ask you: %s\n", d.Why)
	}
	if !d.Asked {
		fmt.Fprintln(out, "model:      not asked")
	}
	return nil
}

// taskText is what the agent was asked, from the event or else from info.
func taskText(tasks ...*task) string {
	for _, t := range tasks {
		if t != nil {
			if s := firstNonEmpty(t.Text, t.Title, t.ID); s != "" {
				return s
			}
		}
	}
	return "(not known)"
}

// replyID tells one reply from the next. The same words at another time
// are a new stop.
func replyID(text string, at *time.Time) string {
	h := sha256.New()
	if at != nil {
		h.Write([]byte(at.UTC().Format(time.RFC3339Nano)))
	}
	h.Write([]byte{0})
	h.Write([]byte(text))
	return hex.EncodeToString(h.Sum(nil))[:16]
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
