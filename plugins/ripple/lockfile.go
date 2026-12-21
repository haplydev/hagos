package main

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Recognize HTTPS downloads in npm and Yarn resolved fields, pnpm tarball
// fields and Bun package tuples. A funding URL does not establish a registry.
// Include the slash after the host and optional port to match the whole origin.
const (
	lockField = `(?:^|[\s,{])["']?(?:resolved|tarball)["']?(?:\s*:\s*|\s+)["']?`
	bunURL    = `\[\s*"(?:@[\w.~\-]+/)?[\w.~\-]+@[0-9][\w.+-]*"\s*,\s*"`
)

var lockDownload = regexp.MustCompile(`(?i)(?:` + lockField + `|` + bunURL + `)(https://[a-z0-9._-]+(?::[0-9]+)?/)`)

// After removing known downloads, leave other sources, ambiguous resolution
// fields and escapes that could hide a protocol for a person to review.
var otherLockSource = regexp.MustCompile(`(?i)` + lockField +
	`|\\|://|(?:^|[\s"'])//|git@[^/\s:]+:` +
	`|(?:^|[^\w.-])exec:\S` +
	`|(?:^|[^\w.-])(?:git(?:\+[\w.-]+)?|github|gitlab|bitbucket|gist|ssh|file|link|portal|patch|workspace|https?|data):`)

// pnpm can put the type and path on separate lines. Without a directory
// resolution, a directory key can just name a registry dependency.
var (
	directoryType = regexp.MustCompile(`(?im)(?:^|[\s,{])["']?type["']?\s*:\s*["']?directory(?:$|[\s,"'}])`)
	directoryPath = regexp.MustCompile(`(?i)(?:^|[\s,{])["']?directory["']?\s*:`)
)

// Count old lines so copying an existing non-registry source also needs review.
func checkLockSources(before, after []byte) error {
	for _, data := range [][]byte{before, after} {
		if data == nil || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return fmt.Errorf("cannot read both lockfiles as text")
		}
	}

	old := map[string]int{}
	origins := map[string]bool{}
	for line := range strings.SplitSeq(string(before), "\n") {
		old[line]++
		if !strings.Contains(line, "://") {
			continue
		}
		for _, match := range lockDownload.FindAllStringSubmatch(line, -1) {
			origins[strings.ToLower(match[1])] = true
		}
	}
	hasDirectories := directoryType.Match(after)
	for line := range strings.SplitSeq(string(after), "\n") {
		if old[line] > 0 {
			old[line]--
			continue
		}
		if hasDirectories && (directoryType.MatchString(line) || directoryPath.MatchString(line)) {
			return fmt.Errorf("lockfile source uses a local directory")
		}
		if strings.Contains(line, "://") {
			for _, match := range lockDownload.FindAllStringSubmatch(line, -1) {
				if !origins[strings.ToLower(match[1])] {
					return fmt.Errorf("lockfile source uses a new download host")
				}
			}
			line = lockDownload.ReplaceAllString(line, "")
		}
		if otherLockSource.MatchString(line) {
			return fmt.Errorf("lockfile source needs manual review")
		}
	}
	return nil
}
