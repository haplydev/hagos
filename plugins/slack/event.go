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
	"strings"
)

// event is what agentctl's event hook sends on stdin (the fields we use).
type event struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Task *struct {
		Kind   string `json:"kind"`
		Plugin string `json:"plugin"`
		ID     string `json:"id"`
		Link   string `json:"link"` // the thread, when the task is an issue found in it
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
//
// The task comes from a file in the worktree, which the agent can write. So
// it only answers in a thread that resolve read for work (threads.json),
// never in any channel a link names.
func handleEvent(c *client, cfg config, r io.Reader) error {
	var ev event
	if err := json.NewDecoder(r).Decode(&ev); err != nil {
		return fmt.Errorf("reading the event: %w", err)
	}
	if ev.Task == nil || ev.Task.Plugin != "slack" || ev.PR == nil {
		return nil // not ours
	}
	if !(ev.Type == "pr" && cfg.Reply) && !(ev.Type == "merged" && cfg.MergedEmoji != "") {
		return nil
	}
	thread := firstNonEmpty(ev.Task.Link, ev.Task.ID)
	l, err := parseLink(thread)
	if err != nil {
		return nil // not a Slack message
	}
	done, err := load(doneEventsFile())
	if err != nil {
		return err
	}
	// agentctl sends again when unsure, and a worktree it could not see for
	// a while comes back with new events: one answer per PR and type.
	doneKey := ev.Type + " " + ev.PR.URL
	if slices.Contains(done, ev.ID) || slices.Contains(done, doneKey) {
		return nil
	}
	threads, err := load(threadsFile())
	if err != nil {
		return err
	}
	root := l.ThreadTS
	if root == "" && !slices.Contains(threads, l.Channel+"/"+l.TS) {
		// A link to a reply may lack thread_ts: Slack wants the root.
		msgs, err := c.thread(l.Channel, l.TS)
		if _, ok := errors.AsType[*slackError](err); ok {
			// Gone or not ours (a deleted message, a made-up link): trying
			// again only holds back the events after this one.
			fmt.Fprintf(os.Stderr, "not answering in %s: %v\n", thread, err)
			return nil
		}
		if err != nil {
			return err
		}
		if len(msgs) > 0 {
			root = msgs[0].ThreadTS
		}
	}
	root = firstNonEmpty(root, l.TS)
	if !slices.Contains(threads, l.Channel+"/"+root) {
		fmt.Fprintf(os.Stderr, "not answering in %s: no work started from that thread here\n", thread)
		return nil
	}
	switch ev.Type {
	case "pr":
		text := fmt.Sprintf("Opened a PR: <%s|#%d %s>", ev.PR.URL, ev.PR.Number, mrkdwnEscape(ev.PR.Title))
		err = c.call("chat.postMessage", url.Values{"channel": {l.Channel}, "thread_ts": {root},
			"text": {text}, "unfurl_links": {"false"}}, nil)
	case "merged":
		err = c.call("reactions.add", url.Values{"channel": {l.Channel}, "timestamp": {l.TS}, "name": {cfg.MergedEmoji}}, nil)
		var se *slackError
		if errors.As(err, &se) && se.Code == "already_reacted" {
			err = nil
		}
	}
	if err != nil {
		return err
	}
	return remember(doneEventsFile(), doneEventsKept, ev.ID, doneKey)
}

// mrkdwnEscape makes text safe in Slack's mrkdwn: &, < and > are its own.
func mrkdwnEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

const (
	doneEventsKept = 2000
	threadsKept    = 2000
)

func doneEventsFile() string { return filepath.Join(stateDir(), "events-done.json") }
func threadsFile() string    { return filepath.Join(stateDir(), "threads.json") }

// load reads a list of keys, oldest first.
func load(path string) ([]string, error) {
	var keys []string
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(data, &keys)
	return keys, nil
}

// remember adds keys to the list in path, and keeps the newest kept.
func remember(path string, kept int, keys ...string) error {
	list, err := load(path)
	if err != nil {
		return err
	}
	for _, k := range keys {
		if !slices.Contains(list, k) {
			list = append(list, k)
		}
	}
	if len(list) > kept {
		list = list[len(list)-kept:]
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, _ := json.Marshal(list)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
