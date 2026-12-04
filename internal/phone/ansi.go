package phone

import (
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
)

// SGR is how a piece of terminal text looks.
type SGR struct {
	fg, bg                                    string // CSS colors; "" is the default
	bold, dim, italic, underline, strike, inv bool
}

// Piece is a styled run of text on a terminal line.
type Piece struct {
	text string
	st   SGR
}

// TermLine is one line of terminal text. bar is the background of a line that
// is filled to the edge with color, like a diff line or a sent prompt. A line
// that stands alone is never joined to the one before it.
type TermLine struct {
	runs  []Piece
	bar   string
	alone bool
}

// String returns the plain unstyled text of the line.
func (l TermLine) String() string {
	var b strings.Builder
	for _, r := range l.runs {
		b.WriteString(r.text)
	}
	return b.String()
}

// The 16 basic colors, made to read well on the dark screen.
var basicColors = [16]string{
	"#484f58", "#ff7b72", "#3fb950", "#d29922", "#58a6ff", "#bc8cff", "#39c5cf", "#b1bac4",
	"#6e7681", "#ffa198", "#56d364", "#e3b341", "#79c0ff", "#d2a8ff", "#56d4dd", "#ffffff",
}

func color256(n int) string {
	switch {
	case n < 16:
		return basicColors[n]
	case n < 232:
		n -= 16
		level := func(v int) int {
			if v == 0 {
				return 0
			}
			return 55 + v*40
		}
		return fmt.Sprintf("#%02x%02x%02x", level(n/36), level(n/6%6), level(n%6))
	case n < 256:
		g := 8 + (n-232)*10
		return fmt.Sprintf("#%02x%02x%02x", g, g, g)
	}
	return ""
}

// extColor reads a 38/48 color: 5;n or 2;r;g;b. It returns the color and how
// many params it used.
func extColor(p []int) (string, int) {
	if len(p) >= 2 && p[0] == 5 && p[1] >= 0 {
		return color256(p[1]), 2
	}
	if len(p) >= 4 && p[0] == 2 {
		return fmt.Sprintf("#%02x%02x%02x", p[1]&255, p[2]&255, p[3]&255), 4
	}
	return "", len(p)
}

func (s *SGR) apply(params string) {
	var p []int
	for _, f := range strings.FieldsFunc(params, func(r rune) bool { return r == ';' || r == ':' }) {
		n, _ := strconv.Atoi(f)
		p = append(p, n)
	}
	if len(p) == 0 {
		p = []int{0}
	}
	for i := 0; i < len(p); i++ {
		switch n := p[i]; {
		case n == 0:
			*s = SGR{}
		case n == 1:
			s.bold = true
		case n == 2:
			s.dim = true
		case n == 3:
			s.italic = true
		case n == 4:
			s.underline = true
		case n == 7:
			s.inv = true
		case n == 9:
			s.strike = true
		case n == 22:
			s.bold, s.dim = false, false
		case n == 23:
			s.italic = false
		case n == 24:
			s.underline = false
		case n == 27:
			s.inv = false
		case n == 29:
			s.strike = false
		case n >= 30 && n <= 37:
			s.fg = basicColors[n-30]
		case n >= 90 && n <= 97:
			s.fg = basicColors[n-90+8]
		case n == 39:
			s.fg = ""
		case n >= 40 && n <= 47:
			s.bg = basicColors[n-40]
		case n >= 100 && n <= 107:
			s.bg = basicColors[n-100+8]
		case n == 49:
			s.bg = ""
		case n == 38 || n == 48:
			c, used := extColor(p[i+1:])
			if n == 38 {
				s.fg = c
			} else {
				s.bg = c
			}
			i += used
		}
	}
}

// ParseANSI splits terminal output into lines of styled text. Colors and
// text styles are kept; other escape codes are dropped.
func ParseANSI(text string) []TermLine {
	var lines []TermLine
	var cur TermLine
	var st SGR
	var b strings.Builder
	flush := func() {
		if b.Len() == 0 {
			return
		}
		if n := len(cur.runs); n > 0 && cur.runs[n-1].st == st {
			cur.runs[n-1].text += b.String()
		} else {
			cur.runs = append(cur.runs, Piece{b.String(), st})
		}
		b.Reset()
	}
	for i := 0; i < len(text); i++ {
		switch c := text[i]; c {
		case '\n':
			flush()
			lines = append(lines, cur)
			cur = TermLine{}
		case '\r':
		case 0x1b:
			flush()
			if i+1 >= len(text) {
				continue
			}
			switch text[i+1] {
			case '[': // CSI: params, then a final byte
				j := i + 2
				for j < len(text) && (text[j] < 0x40 || text[j] > 0x7e) {
					j++
				}
				if j < len(text) && text[j] == 'm' {
					st.apply(text[i+2 : j])
				}
				i = j
			case ']': // OSC, ends with BEL or ESC \
				j := i + 2
				for j < len(text) && text[j] != 0x07 && !(text[j] == 0x1b && j+1 < len(text) && text[j+1] == '\\') {
					j++
				}
				if j < len(text) && text[j] == 0x1b {
					j++
				}
				i = j
			default:
				i++
			}
		default:
			if c == '\t' || c >= 0x20 {
				b.WriteByte(c)
			}
		}
	}
	flush()
	if len(cur.runs) > 0 {
		lines = append(lines, cur)
	}
	return lines
}

// trimRight drops spaces at the end of the line. Spaces filled with color
// make the line a bar.
func (l *TermLine) trimRight() {
	colored := 0
	for len(l.runs) > 0 {
		r := &l.runs[len(l.runs)-1]
		t := strings.TrimRight(r.text, " \t")
		if r.st.bg != "" && !r.st.inv && l.bar == "" {
			colored += len(r.text) - len(t)
			if colored >= 3 {
				l.bar = r.st.bg
			}
		}
		if t != "" {
			r.text = t
			return
		}
		l.runs = l.runs[:len(l.runs)-1]
	}
}

// trimLeft drops n spaces at the start of the line, or all of them if n < 0.
func (l *TermLine) trimLeft(n int) {
	for len(l.runs) > 0 && n != 0 {
		r := &l.runs[0]
		t := strings.TrimLeft(r.text, " \t")
		if drop := len(r.text) - len(t); n > 0 && drop > n {
			t = r.text[n:]
		}
		n -= len(r.text) - len(t)
		if t != "" {
			r.text = t
			return
		}
		l.runs = l.runs[1:]
	}
}

var urlRe = regexp.MustCompile(`https?://[^\s<>"'` + "`" + `]+[^\s<>"'` + "`" + `.,;:!?)\]]`)

func (s SGR) css() string {
	fg, bg := s.fg, s.bg
	if s.inv {
		fg, bg = fallback(bg, "var(--screen)"), fallback(fg, "var(--screen-text)")
	}
	var b []string
	if fg != "" {
		b = append(b, "color:"+fg)
	}
	if bg != "" {
		b = append(b, "background:"+bg)
	}
	if s.bold {
		b = append(b, "font-weight:600")
	}
	if s.dim {
		b = append(b, "opacity:.6")
	}
	if s.italic {
		b = append(b, "font-style:italic")
	}
	if s.underline || s.strike {
		d := "underline"
		if !s.underline {
			d = "line-through"
		} else if s.strike {
			d += " line-through"
		}
		b = append(b, "text-decoration:"+d)
	}
	return strings.Join(b, ";")
}

func fallback(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// linked escapes text for HTML and makes web addresses into links.
func linked(text string) string {
	var b strings.Builder
	last := 0
	for _, m := range urlRe.FindAllStringIndex(text, -1) {
		b.WriteString(html.EscapeString(text[last:m[0]]))
		u := html.EscapeString(text[m[0]:m[1]])
		fmt.Fprintf(&b, `<a href="%s" target="_blank" rel="noopener">%s</a>`, u, u)
		last = m[1]
	}
	b.WriteString(html.EscapeString(text[last:]))
	return b.String()
}

// hangRe finds where a line's text starts: after its indent and a bullet, a
// list number or a code line number.
var hangRe = regexp.MustCompile(`^ *(?:[●⏺•*❯›>⎿└-] +|\d+[.)] +|\d+ [-+]? ?)?`)

// UploadRe finds the pictures of .agentctl/uploads that a line talks about.
var UploadRe = regexp.MustCompile(`\.agentctl/uploads/([\w.-]+\.(?:jpe?g|png|gif|webp))`)

// ScreenHTML renders lines for the phone's screen. Each line is a block, and
// a line that wraps goes on under where its text starts. A line that names a
// picture in the uploads folder gets the picture under it, the first time
// the screen names it. photo gives the address of a picture, or "" when
// there is none to show; nil shows no pictures.
func ScreenHTML(lines []TermLine, photo func(name string) string) string {
	var b strings.Builder
	shown := map[string]bool{}
	for _, l := range lines {
		var shots []string
		if photo != nil {
			for _, m := range UploadRe.FindAllStringSubmatch(l.String(), -1) {
				if shown[m[1]] {
					continue
				}
				shown[m[1]] = true
				if src := photo(m[1]); src != "" {
					shots = append(shots, fmt.Sprintf(`<img src="%s" alt="%s" loading="lazy">`, html.EscapeString(src), html.EscapeString(m[1])))
				}
			}
		}
		b.WriteString("<div")
		if l.bar != "" {
			fmt.Fprintf(&b, ` class="bar"`)
		}
		var style []string
		if l.bar != "" {
			style = append(style, "background:"+l.bar)
		}
		if h := len([]rune(hangRe.FindString(l.String()))); h > 0 {
			style = append(style, fmt.Sprintf("--h:%dch", min(h, 16)))
		}
		if len(style) > 0 {
			fmt.Fprintf(&b, ` style="%s"`, strings.Join(style, ";"))
		}
		b.WriteString(">")
		for _, r := range l.runs {
			st := r.st
			if l.bar != "" && st.bg == l.bar {
				st.bg = ""
			}
			if css := st.css(); css != "" {
				fmt.Fprintf(&b, `<span style="%s">%s</span>`, css, linked(r.text))
			} else {
				b.WriteString(linked(r.text))
			}
		}
		b.WriteString("</div>")
		if len(shots) > 0 {
			b.WriteString(`<div class="shots">`)
			for _, shot := range shots {
				b.WriteString(shot)
			}
			b.WriteString(`</div>`)
		}
	}
	return b.String()
}
