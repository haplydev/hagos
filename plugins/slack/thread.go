package main

import (
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// resolved is what resolve answers Hagos.
type resolved struct {
	Title     string `json:"title"`
	RouteText string `json:"route_text,omitempty"`
	Repo      string `json:"repo,omitempty"`
	Context   string `json:"context"`
	// Task is the Linear, Sentry or GitHub issue the thread is about, if
	// it names one: Hagos then works on that issue, with the thread as
	// context, and picks the repo from the issue before Repo.
	Task string `json:"task,omitempty"`
}

// link is a Slack message link:
// https://x.slack.com/archives/C123/p1700000000123456[?thread_ts=1700000000.000100]
type link struct {
	Channel, TS, ThreadTS string
}

var permalinkTS = regexp.MustCompile(`^p([0-9]{7,})$`)

func parseLink(s string) (link, error) {
	u, err := url.Parse(s)
	if err != nil || !strings.HasSuffix(u.Host, ".slack.com") {
		return link{}, fmt.Errorf("%s is not a Slack link", s)
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 3 || parts[0] != "archives" {
		return link{}, fmt.Errorf("%s is not a link to a Slack message (Copy link on the message)", s)
	}
	m := permalinkTS.FindStringSubmatch(parts[2])
	if m == nil {
		return link{}, fmt.Errorf("%s is not a link to a Slack message (Copy link on the message)", s)
	}
	digits := m[1]
	return link{Channel: parts[1], TS: digits[:len(digits)-6] + "." + digits[len(digits)-6:], ThreadTS: u.Query().Get("thread_ts")}, nil
}

// resolve reads the thread a link points into and writes it as Markdown for
// the agent.
func resolve(c *client, cfg config, s string) (resolved, error) {
	l, err := parseLink(s)
	if err != nil {
		return resolved{}, err
	}
	ch, err := c.channel(l.Channel)
	if err != nil {
		return resolved{}, err
	}
	if ch.IsExtShared && !cfg.External {
		return resolved{}, fmt.Errorf("#%s is shared with another company (Slack Connect); set external = true in [plugins.slack] to allow it", ch.Name)
	}
	root := l.ThreadTS
	if root == "" {
		// The link may be to a reply without thread_ts: ask for the
		// message, and take its thread.
		msgs, err := c.thread(l.Channel, l.TS)
		if err != nil {
			return resolved{}, err
		}
		if len(msgs) == 0 {
			return resolved{}, fmt.Errorf("no message at %s", s)
		}
		root = firstNonEmpty(msgs[0].ThreadTS, msgs[0].TS)
	}
	msgs, err := c.thread(l.Channel, root)
	if err != nil {
		return resolved{}, err
	}
	if len(msgs) == 0 {
		return resolved{}, fmt.Errorf("no message at %s", s)
	}
	// Events answer only in threads work started from (event.go).
	if err := remember(threadsFile(), threadsKept, l.Channel+"/"+root); err != nil {
		return resolved{}, err
	}
	// Route on what people wrote, without our headings, author names or file names.
	var messages []string
	for _, m := range msgs {
		messages = append(messages, m.Text)
	}
	return resolved{
		RouteText: strings.Join(messages, "\n"),
		Title:     title(c, msgs[0].Text),
		Repo:      cfg.repoFor(ch),
		Context:   threadMarkdown(c, ch, s, l.TS, msgs),
		Task:      threadIssue(msgs, l.TS),
	}, nil
}

func channelName(c *client, ch channel) string {
	switch {
	case ch.IsIM:
		return "a direct message with " + c.userName(ch.User)
	case ch.IsMPIM:
		return "a group message"
	}
	return "#" + ch.Name
}

func threadMarkdown(c *client, ch channel, href, marked string, msgs []message) string {
	var b strings.Builder
	kind := "Slack thread"
	if len(msgs) == 1 {
		kind = "Slack message"
	}
	fmt.Fprintf(&b, "# %s in %s\n\n%s\n\n", kind, channelName(c, ch), href)
	if marked != msgs[0].TS {
		b.WriteString("The link points to the message marked with ▶.\n\n")
	}
	for _, m := range msgs {
		mark := ""
		if m.TS == marked && marked != msgs[0].TS {
			mark = "▶ "
		}
		fmt.Fprintf(&b, "## %s%s · %s\n\n", mark, author(c, m), tsTime(m.TS).Format("2006-01-02 15:04"))
		if text := strings.TrimSpace(plainText(c, m.Text)); text != "" {
			b.WriteString(text)
			b.WriteString("\n\n")
		}
		if len(m.Files) > 0 {
			var names []string
			for _, f := range m.Files {
				names = append(names, firstNonEmpty(f.Title, f.Name))
			}
			fmt.Fprintf(&b, "(Files, not included here: %s)\n\n", strings.Join(names, ", "))
		}
	}
	return b.String()
}

func author(c *client, m message) string {
	if m.User != "" {
		return c.userName(m.User)
	}
	if m.BotProfile != nil && m.BotProfile.Name != "" {
		return m.BotProfile.Name + " (bot)"
	}
	return firstNonEmpty(m.Username, "a bot") + " (bot)"
}

func tsTime(ts string) time.Time {
	sec, _, _ := strings.Cut(ts, ".")
	n, _ := strconv.ParseInt(sec, 10, 64)
	return time.Unix(n, 0)
}

// title is the first line of the first message, for the branch name.
func title(c *client, text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(plainText(c, text)), "\n")
	line = strings.TrimSpace(strings.Trim(line, "*_~`> "))
	if r := []rune(line); len(r) > 70 {
		line = string(r[:70])
	}
	return line
}

var slackTag = regexp.MustCompile(`<([^<>]+)>`)

// plainText turns Slack's markup into text: <@U1> becomes @Name, <url|label>
// becomes label (url).
func plainText(c *client, s string) string {
	s = slackTag.ReplaceAllStringFunc(s, func(tag string) string {
		inner := tag[1 : len(tag)-1]
		target, label, hasLabel := strings.Cut(inner, "|")
		switch {
		case strings.HasPrefix(target, "@"):
			if hasLabel {
				return "@" + strings.TrimPrefix(label, "@")
			}
			return "@" + c.userName(target[1:])
		case strings.HasPrefix(target, "#"):
			if hasLabel && label != "" {
				return "#" + label
			}
			if ch, err := c.channel(target[1:]); err == nil && ch.Name != "" {
				return "#" + ch.Name
			}
			return target
		case strings.HasPrefix(target, "!"):
			if hasLabel {
				return label
			}
			return "@" + strings.TrimPrefix(target, "!")
		case hasLabel && label != target:
			return label + " (" + target + ")"
		}
		return target
	})
	return html.UnescapeString(s)
}
