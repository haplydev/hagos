package config

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// The site's Autonomy section shows what hagos config prints for each
// level. It keeps a copy of the text, so check that the copy still matches.
func TestSiteAutonomyText(t *testing.T) {
	data, err := os.ReadFile("../../site/index.html")
	if err != nil {
		t.Fatal(err)
	}
	site := string(data)
	// below[key] is how many levels, from the lowest, print a line for key.
	// The site shows that line when the level's index i < below[key].
	below := map[string]int{}
	for _, level := range AutonomyLevels {
		if want := level + `: "` + autonomyText[level] + `"`; !strings.Contains(site, want) {
			t.Errorf("site/index.html does not have the text for %s: %s", level, want)
		}
		c := Config{Autonomy: level, AutonomyFrom: "config.toml [repos.myapp]", AutoShip: "true", AutoMerge: true, AutoPRFeedback: true}
		if want := "(from config.toml [repos.myapp]): unattended work ${text[level]}"; !strings.HasPrefix(c.AutonomyLine(), level+" "+strings.TrimSuffix(want, "${text[level]}")) || !strings.Contains(site, want) {
			t.Errorf("hagos config prints %q, the site builds it from %q", c.AutonomyLine(), want)
		}
		for _, over := range c.OverAutonomy() {
			key, _, _ := strings.Cut(over, " ")
			if below[key] != AutonomyRank(level) {
				t.Fatalf("%s: %s is printed, but not under a lower level; the site cannot show that", level, key)
			}
			below[key]++
			// The site fills in the level and what auto_ship works as.
			tmpl := strings.ReplaceAll(over, "autonomy = "+level, "autonomy = ${level}")
			tmpl = strings.Replace(tmpl, "works as false", "works as ${i === 0 ? \"false\" : \"draft\"}", 1)
			tmpl = strings.Replace(tmpl, "works as draft", "works as ${i === 0 ? \"false\" : \"draft\"}", 1)
			if !strings.Contains(site, tmpl) {
				t.Errorf("site/index.html does not have the line %q (as %q)", over, tmpl)
			}
		}
	}
	// The site's conditions: one per key, and the same levels as Go.
	if got := strings.Count(site, "over.push("); got != len(below) {
		t.Errorf("site/index.html has %d over.push lines, hagos config has %d kinds of line", got, len(below))
	}
	for key, n := range below {
		if want := fmt.Sprintf("if (i < %d) over.push(`%s ", n, key); !strings.Contains(site, want) {
			t.Errorf("site/index.html should show the %s line for the %d lowest levels: %q", key, n, want)
		}
	}
}
