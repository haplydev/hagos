package usage

import (
	ord "cmp"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// The terminal output of hagos usage: tables with the numbers right
// aligned, tokens and cost in groups of their own, so you read a column
// down, and a bar for each plan limit.

// ColorOut is true when stdout is a terminal and NO_COLOR is not set.
func ColorOut() bool {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	fi, err := os.Stdout.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

const (
	sgrBold   = "1"
	sgrDim    = "2"
	sgrGreen  = "32"
	sgrYellow = "33"
	sgrRed    = "31"
)

// cell is one table cell; style is an SGR code, used only with color.
type cell struct {
	text  string
	style string
}

func c(text string) cell { return cell{text: text} }

// num is a number cell: "-" (nothing) is dimmed.
func num(text string) cell {
	if text == "-" {
		return cell{text, sgrDim}
	}
	return cell{text: text}
}

// group is a title over columns from..to (both included).
type group struct {
	title    string
	from, to int
}

type table struct {
	head   []string
	groups []group
	right  []bool // right aligned (numbers)
	rows   [][]cell
	rules  []int // a line before these rows
}

func width(s string) int { return utf8.RuneCountInString(s) }

func (t *table) render(b *strings.Builder, color bool) {
	paint := func(s, style string) string {
		if !color || style == "" {
			return s
		}
		return "\x1b[" + style + "m" + s + "\x1b[0m"
	}
	const gap = 3
	widths := make([]int, len(t.head))
	for i, h := range t.head {
		widths[i] = width(h)
	}
	for _, r := range t.rows {
		for i, cl := range r {
			widths[i] = max(widths[i], width(cl.text))
		}
	}
	// A group title (with a space on each side) may be wider than its
	// columns: the last one grows.
	span := func(from, to int) int {
		w := 0
		for i := from; i <= to; i++ {
			w += widths[i]
		}
		return w + gap*(to-from)
	}
	for _, g := range t.groups {
		if d := width(g.title) + 2 - span(g.from, g.to); d > 0 {
			widths[g.to] += d
		}
	}
	total := span(0, len(widths)-1)
	pad := func(s string, w int, right bool) string {
		if right {
			return strings.Repeat(" ", w-width(s)) + s
		}
		return s + strings.Repeat(" ", w-width(s))
	}
	line := func(cells []cell) {
		var l strings.Builder
		for i, cl := range cells {
			if i > 0 {
				l.WriteString(strings.Repeat(" ", gap))
			}
			l.WriteString(paint(pad(cl.text, widths[i], t.right[i]), cl.style))
		}
		b.WriteString(strings.TrimRight(l.String(), " "))
		b.WriteByte('\n')
	}

	if len(t.groups) > 0 {
		var l strings.Builder
		at := 0
		for _, g := range t.groups {
			start := span(0, g.from) - widths[g.from]
			l.WriteString(strings.Repeat(" ", start-at))
			// Centered over its columns, and underlined with a line.
			w := span(g.from, g.to)
			title := " " + g.title + " "
			left := (w - width(title)) / 2
			l.WriteString(paint(strings.Repeat("─", left)+title+strings.Repeat("─", w-left-width(title)), sgrDim))
			at = start + w
		}
		b.WriteString(l.String())
		b.WriteByte('\n')
	}
	head := make([]cell, len(t.head))
	for i, h := range t.head {
		head[i] = cell{h, sgrBold}
	}
	line(head)
	for i, r := range t.rows {
		if slices.Contains(t.rules, i) {
			b.WriteString(paint(strings.Repeat("─", total), sgrDim))
			b.WriteByte('\n')
		}
		line(r)
	}
}

// bar shows how much of a limit is used: ███████░░░ in green, yellow or red.
func bar(used float64) cell {
	const n = 10
	full := min(n, max(0, int(used/100*n+0.5)))
	style := sgrGreen
	switch {
	case used >= 90:
		style = sgrRed
	case used >= 70:
		style = sgrYellow
	}
	return cell{strings.Repeat("█", full) + strings.Repeat("░", n-full) + fmt.Sprintf(" %3.0f%%", used), style}
}

var windowTitles = map[string]string{"5h": "5 hours", "7d": "week"}

// WindowTitle names a limit's window for people: 5 hours, week. Other
// windows keep their name (1d).
func WindowTitle(name string) string { return ord.Or(windowTitles[name], name) }

// SortWindows puts the shortest window first: 5h before 7d.
func SortWindows(ws []PlanWindow) {
	slices.SortStableFunc(ws, func(a, b PlanWindow) int {
		return ord.Or(ord.Compare(windowMinutes(a.Name), windowMinutes(b.Name)), strings.Compare(a.Name, b.Name))
	})
}

// Title names the plan for people: Claude Code, Codex (plus).
func (l PlanLimits) Title() string {
	t := ord.Or(ToolTitles[l.Tool], l.Tool)
	if l.Plan != "" {
		t += " (" + l.Plan + ")"
	}
	return t
}

var limitStatus = map[string]string{
	"allowed":         "",
	"allowed_warning": "near the limit",
	"rejected":        "limit reached",
}

// StatusText is a plan's status for people: "" when all is well, near the
// limit, limit reached.
func StatusText(status string) string {
	if s, known := limitStatus[status]; known {
		return s
	}
	return strings.ReplaceAll(status, "_", " ")
}

func limitsTable(limits []PlanLimits, wantAgy bool, now time.Time) *table {
	var windows []string
	for _, l := range limits {
		for _, w := range l.Windows {
			if !slices.Contains(windows, w.Name) {
				windows = append(windows, w.Name)
			}
		}
	}
	slices.SortFunc(windows, func(a, b string) int { return windowMinutes(a) - windowMinutes(b) })
	t := &table{head: []string{"PLAN"}, right: []bool{false}}
	for _, w := range windows {
		t.head = append(t.head, strings.ToUpper(WindowTitle(w)), "RESETS")
		t.right = append(t.right, false, false)
	}
	t.head = append(t.head, "SEEN", "")
	t.right = append(t.right, false, false)

	missingRow := func(tool string) []cell {
		r := []cell{c(ToolTitles[tool])}
		for range windows {
			r = append(r, num("-"), c(""))
		}
		return append(r, num("-"), cell{"not seen yet: hagos usage --install", sgrYellow})
	}
	if !slices.ContainsFunc(limits, func(l PlanLimits) bool { return l.Tool == ToolClaude }) {
		t.rows = append(t.rows, missingRow(ToolClaude))
	}
	for _, l := range limits {
		r := []cell{c(l.Title())}
		for _, name := range windows {
			i := slices.IndexFunc(l.Windows, func(w PlanWindow) bool { return w.Name == name })
			if i < 0 {
				r = append(r, num("-"), c(""))
				continue
			}
			w := l.Windows[i]
			switch {
			case !w.ResetsAt.IsZero() && w.ResetsAt.Before(now):
				r = append(r, bar(0), cell{"reset since", sgrDim})
			case w.ResetsAt.IsZero() && w.Used == 0:
				r = append(r, bar(w.Used), num("-"))
			default:
				r = append(r, bar(w.Used), c(FormatWhen(w.ResetsAt, now)))
			}
		}
		status := StatusText(l.Status)
		style := sgrYellow
		if l.Status == "rejected" {
			style = sgrRed
		}
		t.rows = append(t.rows, append(r, c(FormatWhen(l.Seen, now)), cell{status, style}))
	}
	if wantAgy && !slices.ContainsFunc(limits, func(l PlanLimits) bool { return l.Tool == ToolAntigravity }) {
		t.rows = append(t.rows, missingRow(ToolAntigravity))
	}
	return t
}

// money writes a cost the same way in every row, so the points line up:
// $1,994.00, $8.92.
func money(usd float64) string {
	switch {
	case usd <= 0:
		return "-"
	case usd < 0.005:
		return "<$0.01"
	}
	s := fmt.Sprintf("%.2f", usd)
	whole, cents, _ := strings.Cut(s, ".")
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	return "$" + whole + "." + cents
}

type usageSum struct {
	tokens int64
	usd    float64
}

func (s *usageSum) add(r Row) {
	s.tokens += r.Tokens.Total()
	s.usd += r.USD
}

// Format writes the plan limits, the usage of each period, a row for
// each of the last days with usage (days of them), and the models.
func Format(rows []Row, limits []PlanLimits, now time.Time, days int, color bool) string {
	var b strings.Builder

	today := now.Format(time.DateOnly)
	since := func(days int) string { return now.AddDate(0, 0, 1-days).Format(time.DateOnly) }
	periods := []struct{ name, from string }{{"today", today}, {"7 days", since(7)}, {"30 days", since(30)}}
	month := periods[2].from

	// The tools with usage in the 30 days, in a fixed order.
	var tools []string
	for _, t := range []string{ToolClaude, ToolCodex, ToolPi, ToolAntigravity, ToolGrok} {
		if slices.ContainsFunc(rows, func(r Row) bool { return r.Tool == t && r.Day >= month && r.Day <= today }) {
			tools = append(tools, t)
		}
	}

	limitsTable(limits, slices.Contains(tools, ToolAntigravity), now).render(&b, color)

	if len(tools) == 0 {
		b.WriteString("\nNo usage in the last 30 days.\n")
		return b.String()
	}

	// Usage per tool: the tokens, then the cost, of each period.
	sums := map[string][]usageSum{}
	for _, t := range append(tools, "") {
		sums[t] = make([]usageSum, len(periods))
	}
	for _, r := range rows {
		for i, p := range periods {
			if r.Day >= p.from && r.Day <= today && sums[r.Tool] != nil {
				sums[r.Tool][i].add(r)
				sums[""][i].add(r)
			}
		}
	}
	ut := &table{head: []string{"USAGE"}, right: []bool{false}}
	for _, p := range periods {
		ut.head = append(ut.head, strings.ToUpper(p.name))
		ut.right = append(ut.right, true)
	}
	for _, p := range periods {
		ut.head = append(ut.head, strings.ToUpper(p.name))
		ut.right = append(ut.right, true)
	}
	n := len(periods)
	ut.groups = []group{{"tokens", 1, n}, {"cost", n + 1, 2 * n}}
	for _, t := range append(tools, "") {
		title := ToolTitles[t]
		if t == "" {
			if len(tools) == 1 {
				break // the total is the same row again
			}
			title = "Total"
			ut.rules = append(ut.rules, len(ut.rows))
		}
		r := []cell{c(title)}
		for _, s := range sums[t] {
			r = append(r, num(FormatTokens(s.tokens)))
		}
		for _, s := range sums[t] {
			r = append(r, num(money(s.usd)))
		}
		if t == "" {
			for i := range r {
				r[i].style = sgrBold
			}
		}
		ut.rows = append(ut.rows, r)
	}
	b.WriteString("\n")
	ut.render(&b, color)

	// A row per day with usage, the newest first.
	dt := &table{head: []string{"DAY"}, right: []bool{false}}
	cols := tools
	if len(tools) > 1 {
		cols = append(slices.Clone(tools), "")
	}
	for range 2 {
		for _, t := range cols {
			dt.head = append(dt.head, strings.ToUpper(ord.Or(ToolTitles[t], "Total")))
			dt.right = append(dt.right, true)
		}
	}
	dt.groups = []group{{"tokens", 1, len(cols)}, {"cost", len(cols) + 1, 2 * len(cols)}}
	for d := range days {
		day := now.AddDate(0, 0, -d)
		sums := map[string]*usageSum{}
		for _, t := range cols {
			sums[t] = &usageSum{}
		}
		for _, r := range rows {
			if r.Day == day.Format(time.DateOnly) && sums[r.Tool] != nil {
				sums[r.Tool].add(r)
				if len(cols) > 1 {
					sums[""].add(r)
				}
			}
		}
		if sums[cols[len(cols)-1]].tokens == 0 {
			continue
		}
		label := c(day.Format("Mon Jan 2"))
		if wd := day.Weekday(); wd == time.Saturday || wd == time.Sunday {
			label.style = sgrDim
		}
		r := []cell{label}
		for _, t := range cols {
			r = append(r, num(FormatTokens(sums[t].tokens)))
		}
		for _, t := range cols {
			r = append(r, num(money(sums[t].usd)))
		}
		dt.rows = append(dt.rows, r)
	}
	if len(dt.rows) > 0 {
		b.WriteString("\n")
		dt.render(&b, color)
	}

	// Models of the 30 days, the costliest first.
	type modelSum struct {
		tool, model string
		requests    int
		tokens      TokenCount
		usd         float64
		priced      bool
	}
	byModel := map[string]*modelSum{}
	for _, r := range rows {
		if r.Day < month || r.Day > today {
			continue
		}
		k := r.Tool + "\x00" + r.Model
		m := byModel[k]
		if m == nil {
			m = &modelSum{tool: r.Tool, model: r.Model, priced: true}
			byModel[k] = m
		}
		m.requests += r.Requests
		m.tokens.add(r.Tokens)
		m.usd += r.USD
		m.priced = m.priced && r.Priced
	}
	models := slices.SortedFunc(maps.Values(byModel), func(a, b *modelSum) int {
		return ord.Or(ord.Compare(b.usd, a.usd), ord.Compare(b.tokens.Total(), a.tokens.Total()), ord.Compare(a.model, b.model))
	})
	mt := &table{
		head:   []string{"MODEL, 30 DAYS", "TOOL", "REPLIES", "INPUT", "OUTPUT", "CACHE READ", "CACHE WRITE", "COST"},
		groups: []group{{"tokens", 3, 6}},
		right:  []bool{false, false, true, true, true, true, true, true},
	}
	for _, m := range models {
		cost := num(money(m.usd))
		if !m.priced {
			cost = cell{"no price", sgrYellow}
		}
		t := m.tokens
		mt.rows = append(mt.rows, []cell{c(m.model), c(ToolTitles[m.tool]), num(fmt.Sprint(m.requests)),
			num(FormatTokens(t.Input)), num(FormatTokens(t.Output)), num(FormatTokens(t.CacheRead)), num(FormatTokens(t.CacheWrite)), cost})
	}
	b.WriteString("\n")
	mt.render(&b, color)

	note := "\nTokens are what the API counted, cache reads included. Cost is the API list\nprice: on a subscription you pay the plan, not this.\n"
	if color {
		note = "\x1b[" + sgrDim + "m" + note + "\x1b[0m"
	}
	b.WriteString(note)
	return b.String()
}
