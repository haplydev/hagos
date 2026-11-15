package main

import (
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
)

// The summary is Markdown, and the digest's page shows it as HTML. This is
// only the little Markdown the summary has: headings, bullets (one level in),
// bold, code and links. Everything else is text, escaped.

// prLinker gives the link to PR n of a repo, or "" when the digest does not know it.
type prLinker func(repo string, n int) string

// summaryHTML is the Markdown summary as HTML. A "(#41)" under a repo's
// heading links to that PR.
func summaryHTML(md string, link prLinker) string {
	var b strings.Builder
	var para []string
	depth := 0 // how many lists are open
	repo := ""
	endPara := func() {
		if len(para) > 0 {
			fmt.Fprintf(&b, "<p>%s</p>\n", strings.Join(para, "<br>\n"))
			para = nil
		}
	}
	closeLists := func(to int) {
		for ; depth > to; depth-- {
			b.WriteString("</li></ul>\n")
		}
	}
	inline := func(s string) string { return mdInline(s, func(n int) string { return link(repo, n) }) }
	for line := range strings.SplitSeq(md, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			endPara()
			continue
		}
		if m := mdHeading.FindString(trimmed); m != "" {
			endPara()
			closeLists(0)
			text := strings.TrimSpace(trimmed[len(m):])
			repo, _, _ = strings.Cut(strings.Trim(text, "*"), " (")
			level := min(max(strings.Count(m, "#"), 2), 4) // # and ## are both h2
			fmt.Fprintf(&b, "<h%d>%s</h%d>\n", level, inline(text), level)
			continue
		}
		if item, ok := strings.CutPrefix(trimmed, "- "); ok || strings.HasPrefix(trimmed, "* ") {
			if !ok {
				item = trimmed[2:]
			}
			endPara()
			want := 1
			if len(line)-len(strings.TrimLeft(line, " \t")) >= 2 && depth > 0 {
				want = 2
			}
			switch {
			case want > depth:
				for ; depth < want; depth++ {
					b.WriteString("<ul>\n<li>")
				}
			default:
				closeLists(want)
				b.WriteString("</li>\n<li>")
			}
			b.WriteString(inline(item))
			continue
		}
		if depth > 0 && line != trimmed {
			// A bullet that goes on, on the next line.
			b.WriteString(" ")
			b.WriteString(inline(trimmed))
			continue
		}
		closeLists(0)
		para = append(para, inline(trimmed))
	}
	endPara()
	closeLists(0)
	return b.String()
}

var mdInlineRe = regexp.MustCompile("`([^`]+)`" + `|\*\*(.+?)\*\*|\[([^\]]+)\]\((https?://[^)\s]+)\)|#(\d+)\b`)

// mdInline is one line of Markdown as HTML: code, bold, links, and PR
// numbers that pr gives a link for.
func mdInline(s string, pr func(n int) string) string {
	var b strings.Builder
	last := 0
	for _, m := range mdInlineRe.FindAllStringSubmatchIndex(s, -1) {
		start, end := m[0], m[1]
		group := func(i int) string { return s[m[2*i]:m[2*i+1]] }
		var out string
		switch {
		case m[2] >= 0:
			out = "<code>" + html.EscapeString(group(1)) + "</code>"
		case m[4] >= 0:
			out = "<strong>" + mdInline(group(2), pr) + "</strong>"
		case m[6] >= 0:
			out = fmt.Sprintf(`<a href="%s">%s</a>`, html.EscapeString(group(4)), html.EscapeString(group(3)))
		default:
			// Not in a word (abc#1) or an HTML entity (&#39;).
			n, _ := strconv.Atoi(group(5))
			if link := pr(n); link != "" && (start == 0 || !isWordByte(s[start-1])) {
				out = fmt.Sprintf(`<a href="%s">#%d</a>`, html.EscapeString(link), n)
			} else {
				out = html.EscapeString(s[start:end])
			}
		}
		b.WriteString(html.EscapeString(s[last:start]))
		b.WriteString(out)
		last = end
	}
	b.WriteString(html.EscapeString(s[last:]))
	return b.String()
}

func isWordByte(c byte) bool {
	return c == '_' || c == '&' || '0' <= c && c <= '9' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
}
