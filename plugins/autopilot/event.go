package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
)

// event is what agentctl's event hook sends on stdin (the fields we use).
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

// maxAge is how old a done event may be and still be answered. agentctl
// tries a failed event again for a day; by then someone has looked, or the
// stop is no longer the agent's last word.
const maxAge = 15 * time.Minute

// target is how agentctl finds the worktree: name@machine, on any machine.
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

// key is the worktree in the state: the same name on another branch, or
// another machine, is other work.
func (ev event) key() string {
	return ev.Machine + "|" + ev.Repo + "|" + ev.Worktree + "|" + ev.Branch
}

// handleEvent answers a done event's stop when it is an easy one. What it
// skips, and why, goes to log (the watch log). An error makes agentctl try
// the event again later, so it only returns one when that can help.
// agentctl sends a plugin one event at a time, so two of these never run
// at once.
func handleEvent(ctx context.Context, w *world, cfg config, r io.Reader, log io.Writer) error {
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
	name, err := ev.target()
	if err != nil {
		return skip("%v", err)
	}
	st, err := loadState()
	if err != nil {
		return err
	}
	wt := st.worktree(ev.key())
	if wt.Answers >= cfg.Max {
		return skip("answered %d times already (max = %d)", wt.Answers, cfg.Max)
	}

	in, err := w.info(ctx, name)
	if err != nil {
		return err // the machine may be away for a moment
	}
	switch {
	case in.Branch != ev.Branch:
		return skip("it is on %s now, not %s", in.Branch, ev.Branch)
	case in.Agent == nil:
		return skip("no agent runs there")
	case in.Agent.Status == "working" || in.Agent.Status == "blocked":
		return skip("the agent is %s again", in.Agent.Status) // someone answered it
	case in.LastReply == nil || strings.TrimSpace(in.LastReply.Text) == "":
		// Also what an agentctl from before last_reply gives.
		return skip("no reply from the %s agent (one agentctl cannot read the log of, or agentctl is older than this plugin: make install)", in.Agent.Kind)
	}
	// done also comes when you look at the agent: a reply we judged is no
	// new stop.
	seen := replyID(in.LastReply.Text, in.LastReply.At)
	if wt.seen(seen) {
		return nil
	}

	q := question{Task: taskText(ev.Task, in.Task), PR: ev.PR, Reply: in.LastReply.Text}
	yes, said, err := w.ask(ctx, cfg, q)
	if err != nil {
		return err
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

// check is `agentctl-autopilot check <name>`: what the model says about the
// agent's last reply now. It sends nothing, and does not count.
func check(ctx context.Context, w *world, cfg config, name string, out io.Writer) error {
	in, err := w.info(ctx, name)
	if err != nil {
		return err
	}
	if in.LastReply == nil || strings.TrimSpace(in.LastReply.Text) == "" {
		return fmt.Errorf("%s: no reply in the agent's session log", name)
	}
	by := in.Task.startedBy()
	if by == "" {
		by = "you"
		if !cfg.Own {
			by += " (autopilot leaves it alone; own = true changes that)"
		}
	}
	yes, said, err := w.ask(ctx, cfg, question{Task: taskText(in.Task, nil), Reply: in.LastReply.Text})
	if err != nil {
		return err
	}
	verdict := "no, a person answers it"
	if yes {
		verdict = fmt.Sprintf("yes, it would send %q", cfg.Answer)
	}
	fmt.Fprintf(out, "work by: %s\nreply:   %s\nmodel:   %s\nanswer:  %s\n", by, truncate(oneLine(in.LastReply.Text), 300), truncate(oneLine(said), 100), verdict)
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
