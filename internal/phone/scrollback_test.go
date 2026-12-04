package phone

import (
	"strings"
	"testing"
)

func TestMergeScreen(t *testing.T) {
	lines := func(s ...string) []screenLine { return screenLines(strings.Join(s, "\n")) }
	text := func(ls []screenLine) string {
		var out []string
		for _, l := range ls {
			out = append(out, l.plain)
		}
		return strings.Join(out, "|")
	}
	chrome := []string{"✻ Working…", "──────", "❯", "──────", "auto mode on"}
	screen := func(s ...string) []screenLine { return lines(append(s, chrome...)...) }

	old := screen("⏺ one", "  ⎿ a", "", "⏺ two", "  ⎿ b", "")
	tests := []struct {
		name string
		cur  []screenLine
		want string
	}{
		{"same screen", screen("⏺ one", "  ⎿ a", "", "⏺ two", "  ⎿ b", ""),
			"⏺ one|  ⎿ a||⏺ two|  ⎿ b||✻ Working…|──────|❯|──────|auto mode on"},
		{"scrolled on", screen("⏺ two", "  ⎿ b", "", "⏺ three", "  ⎿ c", ""),
			"⏺ one|  ⎿ a||⏺ two|  ⎿ b||⏺ three|  ⎿ c||✻ Working…|──────|❯|──────|auto mode on"},
		// The agent redraws a line that is still on the screen.
		{"redrawn", screen("⏺ one", "  ⎿ a", "", "⏺ two", "  ⎿ b and more", ""),
			"⏺ one|  ⎿ a||⏺ two|  ⎿ b and more||✻ Working…|──────|❯|──────|auto mode on"},
		{"missed some", screen("⏺ four", "  ⎿ d", "", "⏺ five", "  ⎿ e", ""),
			"⏺ one|  ⎿ a||⏺ two|  ⎿ b|⋯|⏺ four|  ⎿ d||⏺ five|  ⎿ e||✻ Working…|──────|❯|──────|auto mode on"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := text(mergeScreen(old, tt.cur)); got != tt.want {
				t.Errorf("got\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
	if got := text(mergeScreen(nil, old)); got != text(old) {
		t.Errorf("first read: got %s", got)
	}
	// The old lines are not changed by a merge.
	before := text(old)
	mergeScreen(old, screen("⏺ two", "  ⎿ b", "", "⏺ x", "  ⎿ y", ""))
	if text(old) != before {
		t.Errorf("old changed to %s", text(old))
	}
}

func TestMergeScreenKeepsMax(t *testing.T) {
	var big []string
	for i := range scrollbackMax + 50 {
		big = append(big, strings.Repeat("x", i%7+1))
	}
	if got := len(mergeScreen(nil, screenLines(strings.Join(big, "\n")))); got != scrollbackMax {
		t.Errorf("kept %d lines, want %d", got, scrollbackMax)
	}
}
