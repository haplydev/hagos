package main

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestParseCausedBy(t *testing.T) {
	tests := []struct {
		name  string
		body  string
		prs   []int
		cause string
	}{
		{"no line", "## Summary\n\nMakes the menu blue.", nil, ""},
		{"one PR", "## Summary\n\nFix.\n\nCaused by #241", []int{241}, causePR},
		{"colon and bold", "**Caused by:** #241", []int{241}, causePR},
		{"in a list", "- Caused by: #241, #250 and #241", []int{241, 250}, causePR},
		{"lower case", "caused by #7", []int{7}, causePR},
		{"a link to the PR", "Caused by https://github.com/o/app/pull/241", []int{241}, causePR},
		{"owner/repo#n", "Caused by o/app#241", []int{241}, causePR},
		{"another repo does not count", "Caused by o/other#241 and https://github.com/o/other/pull/9", nil, ""},
		{"same repo, other case", "Caused by O/App#3", []int{3}, causePR},
		{"none", "Caused by: none", nil, causeNone},
		{"none, with why", "Caused by: none. It was never right.", nil, causeNone},
		{"unknown", "Caused by: **unknown**", nil, causeUnknown},
		{"its own number", "Caused by #300", nil, ""},
		{"a sentence, not the line", "The bug was caused by the cache (#12).", nil, ""},
		{"words after caused by", "Caused by the cache", nil, ""},
		{"a PR wins over none", "Caused by: none\nCaused by #5", []int{5}, causePR},
		{"an issue link is no PR", "Caused by https://github.com/o/app/issues/4", nil, ""},
		{"an HTML entity is no PR", "Caused by &#39;x&#39;", nil, ""},
		{"too long a number", "Caused by #12345678901", nil, ""},
		{"zero", "Caused by #0", nil, ""},
		{"the line ends at the line", "Caused by\n#241 is the next line", nil, ""},
		{"indented, with Windows line ends", "Fix.\r\n  Caused by #8\r\n", []int{8}, causePR},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			prs, cause := parseCausedBy(tt.body, "o/app", 300)
			if !reflect.DeepEqual(prs, tt.prs) || cause != tt.cause {
				t.Errorf("parseCausedBy(%q) = %v, %q; want %v, %q", tt.body, prs, cause, tt.prs, tt.cause)
			}
		})
	}
	// Many PRs: only the first causedByMax.
	body := "Caused by"
	for i := 1; i <= 30; i++ {
		body += fmt.Sprintf(" #%d", 100+i)
	}
	if prs, _ := parseCausedBy(body, "o/app", 0); len(prs) != causedByMax {
		t.Errorf("%d PRs kept, want %d", len(prs), causedByMax)
	}
}

// A merged PR's text is read once, as its event is made, and its Caused by
// line goes in the event. A PR GitHub does not give, or a repo that is not
// on GitHub, stays without, and after a failure the rest of the tick too.
func TestAddCauses(t *testing.T) {
	old := lookupPRBody
	t.Cleanup(func() { lookupPRBody = old })
	var asked []string
	lookupPRBody = func(slug string, n int) (string, error) {
		asked = append(asked, fmt.Sprintf("%s#%d", slug, n))
		switch n {
		case 5:
			return "## Summary\n\nFix the sidebar.\n\nCaused by #3\n", nil
		case 6:
			return "Caused by: none", nil
		}
		return "", errors.New("HTTP 502")
	}
	evs := []pluginEvent{
		{Type: "pr", Repo: "o/app", PR: &eventPR{Number: 5}},
		{Type: "merged", Repo: "o/app", PR: &eventPR{Number: 5}},
		{Type: "merged", Repo: "o/app", PR: &eventPR{Number: 6}},
		{Type: "merged", Repo: "app", PR: &eventPR{Number: 8}}, // not on GitHub
		{Type: "merged", Repo: "o/app"},                        // no PR
		{Type: "merged", Repo: "o/app", PR: &eventPR{Number: 7}},
		// After a failure, GitHub is not asked again in the same tick.
		{Type: "merged", Repo: "o/app", PR: &eventPR{Number: 5}},
	}
	logs := captureStdout(t, func() { newEventWatcher().addCauses(evs) })
	if got := strings.Join(asked, " "); got != "o/app#5 o/app#6 o/app#7" {
		t.Errorf("asked GitHub about %q", got)
	}
	if p := evs[1].PR; p.Cause != causePR || !reflect.DeepEqual(p.CausedBy, []int{3}) {
		t.Errorf("#5 = %+v", p)
	}
	if p := evs[2].PR; p.Cause != causeNone || p.CausedBy != nil {
		t.Errorf("#6 = %+v", p)
	}
	if p := evs[5].PR; p.Cause != "" || p.CausedBy != nil {
		t.Errorf("#7 (GitHub failed) = %+v", p)
	}
	if p := evs[6].PR; p.Cause != "" {
		t.Errorf("#5 after the failure = %+v", p)
	}
	if !strings.Contains(logs, "HTTP 502") {
		t.Errorf("no warning in the watch log: %q", logs)
	}
	if evs[0].PR.Cause != "" {
		t.Error("a pr event got a cause")
	}
}

func TestDescribeMergedCause(t *testing.T) {
	ev := pluginEvent{Type: "merged", PR: &eventPR{Number: 9, Title: "Fix menu", Cause: causePR, CausedBy: []int{3, 4}}}
	if got := ev.describe(); got != "#9 Fix menu (caused by #3, #4)" {
		t.Errorf("describe = %q", got)
	}
	ev.PR.Cause, ev.PR.CausedBy = causeNone, nil
	if got := ev.describe(); got != "#9 Fix menu (cause: none)" {
		t.Errorf("describe = %q", got)
	}
	ev.PR.Cause = ""
	if got := ev.describe(); got != "#9 Fix menu" {
		t.Errorf("describe = %q", got)
	}
}
