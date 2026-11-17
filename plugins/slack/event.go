package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
)

// event is what agentctl's event hook sends on stdin (the fields we use).
type event struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Task *struct {
		Kind   string `json:"kind"`
		Plugin string `json:"plugin"`
		ID     string `json:"id"`
	} `json:"task"`
	PR *struct {
		Number int    `json:"number"`
		URL    string `json:"url"`
		Title  string `json:"title"`
	} `json:"pr"`
}

// events are the event types the config wants: none unless it posts.
func (c config) events() []string {
	var out []string
	if c.Reply {
		out = append(out, "pr")
	}
	if c.MergedEmoji != "" {
		out = append(out, "merged")
	}
	return out
}

// handleEvent answers in Slack for work that came from Slack: a reply in
// the thread with the PR, and an emoji on the message when it is merged.
func handleEvent(c *client, cfg config, r io.Reader) error {
	var ev event
	if err := json.NewDecoder(r).Decode(&ev); err != nil {
		return fmt.Errorf("reading the event: %w", err)
	}
	if ev.Task == nil || ev.Task.Plugin != "slack" || ev.PR == nil {
		return nil // not ours
	}
	l, err := parseLink(ev.Task.ID)
	if err != nil {
		return nil // not a Slack message
	}
	done, err := loadDoneEvents()
	if err != nil {
		return err
	}
	if slices.Contains(done, ev.ID) {
		return nil // agentctl sends again when unsure
	}
	switch {
	case ev.Type == "pr" && cfg.Reply:
		root := l.ThreadTS
		if root == "" {
			// A link to a reply may lack thread_ts: Slack wants the root.
			if msgs, err := c.thread(l.Channel, l.TS); err == nil && len(msgs) > 0 {
				root = msgs[0].ThreadTS
			}
		}
		text := fmt.Sprintf("Opened a PR: <%s|#%d %s>", ev.PR.URL, ev.PR.Number, ev.PR.Title)
		err = c.call("chat.postMessage", url.Values{"channel": {l.Channel}, "thread_ts": {firstNonEmpty(root, l.TS)},
			"text": {text}, "unfurl_links": {"false"}}, nil)
	case ev.Type == "merged" && cfg.MergedEmoji != "":
		err = c.call("reactions.add", url.Values{"channel": {l.Channel}, "timestamp": {l.TS}, "name": {cfg.MergedEmoji}}, nil)
		var se *slackError
		if errors.As(err, &se) && se.Code == "already_reacted" {
			err = nil
		}
	default:
		return nil
	}
	if err != nil {
		return err
	}
	return saveDoneEvents(append(done, ev.ID))
}

const doneEventsKept = 1000

func doneEventsFile() string { return filepath.Join(stateDir(), "events-done.json") }

func loadDoneEvents() ([]string, error) {
	var ids []string
	data, err := os.ReadFile(doneEventsFile())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(data, &ids)
	return ids, nil
}

func saveDoneEvents(ids []string) error {
	if len(ids) > doneEventsKept {
		ids = ids[len(ids)-doneEventsKept:]
	}
	if err := os.MkdirAll(stateDir(), 0o700); err != nil {
		return err
	}
	data, _ := json.Marshal(ids)
	tmp := doneEventsFile() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, doneEventsFile())
}
