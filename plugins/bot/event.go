package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
)

// event is what Hagos' event hook sends on stdin (the fields we use).
type event struct {
	Type  string `json:"type"`
	Start string `json:"start"` // failed: what was to start
	Task  *struct {
		ID   string `json:"id"`
		Link string `json:"link"` // our link, when the task is the issue
	} `json:"task"`
}

// requestID is the bot's request the event is about, or "".
func (ev event) requestID() string {
	links := []string{ev.Start}
	if ev.Task != nil {
		links = []string{ev.Task.Link, ev.Task.ID, ev.Start}
	}
	for _, l := range links {
		if id, ok := strings.CutPrefix(l, requestURLPrefix); ok {
			return id
		}
	}
	return ""
}

// handleEvent answers on GitHub for work the bot started: 🚀 when there is a
// PR (or a split, or the agent's turn on a PR, is done), 😕 and a comment when it could not start.
//
// The task comes from a file in the worktree, which the agent can write. So
// it answers only where the watch kept a request, never where a link says.
func handleEvent(ctx context.Context, w *world, cfg config, in io.Reader, log io.Writer) error {
	var ev event
	if err := json.NewDecoder(in).Decode(&ev); err != nil {
		return fmt.Errorf("reading the event: %w", err)
	}
	req, err := loadRequest(ev.requestID())
	if err != nil || req == nil {
		return err // not ours, or too old
	}

	content, answer := rocket, toldReady
	switch {
	case ev.Type == "failed":
		content, answer = confused, toldFailed
	case ev.Type == "pr" && !req.Split && !req.PR, ev.Type == "done" && (req.Split || req.PR):
	default:
		return nil
	}
	// Hagos sends an event again when unsure, and done comes for each turn.
	if slices.Contains(req.Told, answer) {
		return nil
	}

	// An error Hagos may try again holds back the events after this one,
	// so what will never work is only logged.
	bot := w.bot(cfg.Login)
	try := func(err error) error {
		if err != nil && permanent(err) {
			fmt.Fprintf(log, "%s: could not answer: %v\n", req.Issue, err)
			return nil
		}
		return err
	}
	for _, a := range req.Asks {
		if err := try(bot.react(ctx, a.Node, content)); err != nil {
			return err
		}
	}
	if ev.Type == "failed" && req.Comment {
		// Not the error itself: it can have paths of your machine. Hagos
		// shows you that in a notification.
		text := "I could not start on this. The machine that runs me has a notification with the reason. To try again, ask me in a new comment."
		if err := try(bot.comment(ctx, req.Asks[0].IssueNode, text)); err != nil {
			return err
		}
	}
	req.Told = append(req.Told, answer)
	return req.save()
}
