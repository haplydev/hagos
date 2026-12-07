package main

import (
	"regexp"
	"slices"
	"strings"
)

// Issue links agentctl knows, as Slack writes them in a message
// (<https://...|label>) or in an app's attachment. The match is the link
// without ?query or #anchor.
var issueLinks = []struct {
	re  *regexp.Regexp
	key func(m []string) string // the same issue gives the same key
}{
	// https://linear.app/<workspace>/issue/ENG-123[/title-slug]
	{regexp.MustCompile(`https://linear\.app/[\w.-]+/issue/([A-Za-z][A-Za-z0-9]*-[0-9]+)(?:/[\w%.-]*)?`),
		func(m []string) string { return "linear " + strings.ToUpper(m[1]) }},
	// https://<org>.sentry.io/issues/123/, https://sentry.io/organizations/<org>/issues/123/
	{regexp.MustCompile(`https://(?:[\w-]+\.)?sentry\.io/(?:organizations/[\w-]+/)?issues/([0-9]+)/?`),
		func(m []string) string { return "sentry " + m[1] }},
	// https://github.com/<owner>/<repo>/issues/12
	{regexp.MustCompile(`https://github\.com/([\w.-]+/[\w.-]+)/issues/([0-9]+)`),
		func(m []string) string { return "github " + strings.ToLower(m[1]) + "#" + m[2] }},
}

// issueLinksIn lists the issue links in m, one per issue, in order.
func issueLinksIn(m message) (links, keys []string) {
	texts := []string{m.Text}
	for _, a := range m.Attachments {
		texts = append(texts, a.TitleLink, a.FromURL, a.OriginalURL)
	}
	for _, text := range texts {
		for _, il := range issueLinks {
			for _, idx := range il.re.FindAllStringSubmatchIndex(text, -1) {
				// Only a link of its own, not one inside another
				// (https://x.example/?u=https://linear.app/...).
				if idx[0] > 0 && !strings.ContainsRune(" \t\n<(|", rune(text[idx[0]-1])) {
					continue
				}
				match := make([]string, len(idx)/2)
				for i := range match {
					if idx[2*i] >= 0 {
						match[i] = text[idx[2*i]:idx[2*i+1]]
					}
				}
				if k := il.key(match); !slices.Contains(keys, k) {
					links, keys = append(links, match[0]), append(keys, k)
				}
			}
		}
	}
	return links, keys
}

// threadIssue is the one Linear, Sentry or GitHub issue the thread is
// about, or "": the one in the message the link points to, else the one in
// the first message, else the one in the whole thread. Two issues where it
// looks means it cannot tell, and the agent gets the thread as it is.
func threadIssue(msgs []message, marked string) string {
	var places [][]message
	for _, m := range msgs {
		if m.TS == marked && marked != msgs[0].TS {
			places = append(places, []message{m})
		}
	}
	places = append(places, msgs[:1], msgs)
	for _, place := range places {
		var links, keys []string
		for _, m := range place {
			l, k := issueLinksIn(m)
			for i := range k {
				if !slices.Contains(keys, k[i]) {
					links, keys = append(links, l[i]), append(keys, k[i])
				}
			}
		}
		switch len(links) {
		case 0:
			continue
		case 1:
			return links[0]
		}
		return ""
	}
	return ""
}
