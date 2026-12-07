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
	"time"
)

// start is one line for agentctl's watch service.
type start struct {
	Start string `json:"start"`
	Key   string `json:"key"`
	Ship  bool   `json:"ship,omitempty"`
}

// seen is the threads we have already reacted to, by channel/thread_ts, in
// the order we saw them.
type seen struct {
	Keys []string `json:"keys"`
}

const seenKept = 2000

func seenFile() string { return filepath.Join(stateDir(), "seen.json") }

// loadSeen returns what we saw, and false the first time, when there is
// nothing yet.
func loadSeen() (seen, bool) {
	var s seen
	data, err := os.ReadFile(seenFile())
	if err != nil {
		return s, false
	}
	_ = json.Unmarshal(data, &s)
	return s, true
}

func (s *seen) add(key string) bool {
	if slices.Contains(s.Keys, key) {
		return false
	}
	s.Keys = append(s.Keys, key)
	if len(s.Keys) > seenKept {
		s.Keys = s.Keys[len(s.Keys)-seenKept:]
	}
	return true
}

func (s seen) save() error {
	if err := os.MkdirAll(stateDir(), 0o700); err != nil {
		return err
	}
	data, _ := json.Marshal(s)
	tmp := seenFile() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, seenFile())
}

// watch checks your reactions every cfg.Poll seconds and prints a line for
// each new thread you reacted to with cfg.Emoji. The first time, it only
// notes the reactions you have, so old ones start nothing.
func watch(c *client, cfg config, out io.Writer) error {
	me, _, _, err := c.me()
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "watching for :%s: reactions every %ds\n", cfg.Emoji, cfg.Poll)
	for {
		if err := poll(c, cfg, me, out); err != nil {
			var se *slackError
			if errors.As(err, &se) && se.fatal() {
				return err
			}
			if errors.Is(err, errOutput) {
				return err
			}
			fmt.Fprintln(os.Stderr, err) // try again next time
		}
		time.Sleep(time.Duration(cfg.Poll) * time.Second)
	}
}

var errOutput = errors.New("agentctl stopped reading")

// poll checks once.
func poll(c *client, cfg config, me string, out io.Writer) error {
	items, err := reactedTo(c, me)
	if err != nil {
		return err
	}
	st, ok := loadSeen()
	first := !ok
	var starts []start
	// Oldest first, so work starts in the order you reacted.
	for _, it := range slices.Backward(items) {
		m := it.Message
		if !hasReaction(m, cfg.Emoji, me) {
			continue
		}
		key := it.Channel + "/" + firstNonEmpty(m.ThreadTS, m.TS)
		if !st.add(key) || first {
			continue
		}
		ch, err := c.channel(it.Channel)
		if err != nil {
			return err
		}
		if ch.IsExtShared && !cfg.External {
			fmt.Fprintf(os.Stderr, "skipped a reaction in #%s: it is shared with another company (external = true allows it)\n", ch.Name)
			continue
		}
		href := m.Permalink
		if href == "" {
			if href, err = c.permalink(it.Channel, m.TS); err != nil {
				return err
			}
		}
		// No repo here: resolve gives the channel's, and the repo of an
		// issue the thread names wins over it. --repo would win over both.
		starts = append(starts, start{Start: href, Key: key, Ship: cfg.Ship})
	}
	if err := st.save(); err != nil {
		return err
	}
	if first {
		fmt.Fprintf(os.Stderr, "first run: %d earlier reactions will not start anything\n", len(st.Keys))
	}
	enc := json.NewEncoder(out)
	for _, s := range starts {
		if err := enc.Encode(s); err != nil {
			return fmt.Errorf("%w: %v", errOutput, err)
		}
	}
	return nil
}

type reactedItem struct {
	Type    string  `json:"type"`
	Channel string  `json:"channel"`
	Message message `json:"message"`
}

// reactedTo is the newest messages you reacted to.
func reactedTo(c *client, me string) ([]reactedItem, error) {
	var r struct {
		Items []reactedItem `json:"items"`
	}
	if err := c.call("reactions.list", url.Values{"user": {me}, "full": {"true"}, "limit": {"100"}}, &r); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(r.Items, func(it reactedItem) bool { return it.Type != "message" }), nil
}

// hasReaction says if me reacted to m with emoji (any skin tone).
func hasReaction(m message, emoji, me string) bool {
	return slices.ContainsFunc(m.Reactions, func(r reaction) bool {
		return (r.Name == emoji || strings.HasPrefix(r.Name, emoji+"::")) && slices.Contains(r.Users, me)
	})
}
