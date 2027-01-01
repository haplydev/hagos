package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// TestNoOldNames fails when a file names what the project no longer uses:
// the short command hag (the command is hagos; people make their own
// aliases), the repo before it moved to haplydev/hagos, or a site domain
// other than hagos.dev. Untracked files too, so a new file is checked
// before it is added.
func TestNoOldNames(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}
	checks := []struct {
		re   *regexp.Regexp
		want string
	}{
		{regexp.MustCompile(`\bhag\b`), "the command is hagos, not hag"},
		{regexp.MustCompile(`\bhanse/(agentctl|hagos)\b|github\.com/[\w-]+/agentctl\b`), "the repo is haplydev/hagos"},
		{regexp.MustCompile(`\bagentctl\.(dev|io|com|sh|app)\b|\bhagos\.(io|com|app|org|net)\b`), "the site is hagos.dev"},
		{regexp.MustCompile(`agent<span[^>]*>ctl<`), "the app is called Hagos, not agentctl (a span split the old name)"},
	}
	out, err := exec.Command("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", ":/").Output()
	if err != nil {
		t.Skipf("not a git checkout: %v", err)
	}
	found := map[string][]string{}
	for name := range strings.SplitSeq(strings.TrimRight(string(out), "\x00"), "\x00") {
		if name == "names_test.go" {
			continue // the patterns above
		}
		data, err := os.ReadFile(name)
		if err != nil || bytes.IndexByte(data, 0) >= 0 {
			continue // removed but not staged, or binary
		}
		var hit []int
		for idx, c := range checks {
			if c.re.Match(data) {
				hit = append(hit, idx)
			}
		}
		if len(hit) == 0 {
			continue
		}
		for i, line := range strings.Split(string(data), "\n") {
			for _, idx := range hit {
				c := checks[idx]
				if c.re.MatchString(line) {
					found[c.want] = append(found[c.want], fmt.Sprintf("%s:%d: %s", name, i+1, strings.TrimSpace(line)))
				}
			}
		}
	}
	for _, c := range checks {
		if lines := found[c.want]; len(lines) > 0 {
			t.Errorf("%s:\n%s", c.want, strings.Join(lines, "\n"))
		}
	}
}
