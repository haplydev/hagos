// Package mention finds what people ask a bot on GitHub. The bot plugin and
// hagos-connect must agree on it.
package mention

import (
	"regexp"
	"strings"
)

var (
	htmlComment = regexp.MustCompile(`(?s)<!--.*?(?:-->|$)`)
	backticks   = regexp.MustCompile("`+")
	fence       = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})(.*)$")
)

// In tells whether body asks the bot for something: @login as a word
// of its own, outside code, quotes and HTML comments. rest is what follows
// the first mention on its line.
func In(body, login string) (rest string, ok bool) {
	re := named(login)
	for line := range strings.SplitSeq(ownText(body), "\n") {
		if at := re.FindStringIndex(line); at != nil {
			from := at[0] + strings.Index(line[at[0]:], "@") + 1 + len(login)
			return strings.TrimSpace(line[from:]), true
		}
	}
	return "", false
}

// named finds @login as a word of its own.
func named(login string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(?:^|[^\w@/.+-])@` + regexp.QuoteMeta(login) + `(?:$|[^\w/-])`)
}

// Text is what the writer says in body, without @login, code, quotes and HTML
// comments.
func Text(body, login string) string {
	re := named(login)
	return strings.TrimSpace(re.ReplaceAllStringFunc(ownText(body), func(m string) string {
		at := strings.Index(m, "@")
		return m[:at] + m[at+1+len(login):]
	}))
}

// ownText is what the writer says in body: without code, quoted lines and
// HTML comments, which only show or repeat a mention.
func ownText(body string) string {
	body = strings.ReplaceAll(body, "\r\n", "\n")

	var lines []string
	open := "" // the fence the code block began with
	for line := range strings.SplitSeq(body, "\n") {
		m := fence.FindStringSubmatch(line)
		switch {
		case open != "":
			if m != nil && m[1][0] == open[0] && len(m[1]) >= len(open) && strings.TrimSpace(m[2]) == "" {
				open = ""
			}
			line = ""
		case m != nil && !(m[1][0] == '`' && strings.Contains(m[2], "`")):
			open, line = m[1], ""
		case strings.HasPrefix(strings.TrimLeft(line, " \t"), ">"):
			line = ""
		}
		lines = append(lines, line)
	}

	return htmlComment.ReplaceAllString(withoutCodeSpans(strings.Join(lines, "\n")), " ")
}

// withoutCodeSpans takes `code` out of text. A span ends at the next run of
// as many backticks as it began with; without one it is no code.
func withoutCodeSpans(text string) string {
	var b strings.Builder
	runs := backticks.FindAllStringIndex(text, -1)
	at := 0
	for i := 0; i < len(runs); i++ {
		size := runs[i][1] - runs[i][0]
		for j := i + 1; j < len(runs); j++ {
			if runs[j][1]-runs[j][0] == size {
				b.WriteString(text[at:runs[i][0]])
				b.WriteString(" ")
				at, i = runs[j][1], j
				break
			}
		}
	}
	return b.String() + text[at:]
}

// IsWord tells whether the mention is the command word (split, review): the
// word alone. "split the parser in two files" is a request like any other.
func IsWord(rest, word string) bool {
	return strings.EqualFold(strings.Trim(rest, " \t:,.!"), word)
}
