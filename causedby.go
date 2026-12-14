package main

// What each PR broke (#275). The PR text of a fix ends with a line that
// names the PR that caused the bug: "Caused by #241", or "Caused by: none"
// when it was never right, or "Caused by: unknown" when the agent could
// not tell. The watch reads that line once, when the fix merges, and puts
// it in the merged event. hagos stats joins the two from the event log.

import (
	"context"
	"errors"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// The values of eventPR.Cause.
const (
	causePR      = "pr"      // caused_by has the PRs
	causeNone    = "none"    // it was never right: no PR caused it
	causeUnknown = "unknown" // the agent could not tell
)

// causedByMax is how many PRs one fix can name. More is not a cause.
const causedByMax = 10

var (
	causedByLine = regexp.MustCompile(`(?im)^[ \t>*_-]*caused by\b[*_: \t]*(.*)$`)
	// #241, owner/repo#241, https://github.com/owner/repo/pull/241
	causedByRef = regexp.MustCompile(`(?i)(?:(?:https?://github\.com/)?([\w.-]+/[\w.-]+)(?:#|/pull/)|(?:^|[^\w/&])#)(\d{1,9})\b`)
	slugRe      = regexp.MustCompile(`^[\w.-]+/[\w.-]+$`)
)

// parseCausedBy reads the Caused by lines in a PR text. slug is the
// repo (owner/name): a PR in another repo does not count, and nor does
// self, the PR's own number. cause is "" when there is no such line.
func parseCausedBy(body, slug string, self int) (prs []int, cause string) {
	for _, m := range causedByLine.FindAllStringSubmatch(body, -1) {
		rest := strings.TrimSpace(strings.Trim(m[1], "*_` "))
		word := strings.ToLower(strings.TrimRight(strings.Fields(rest + " .")[0], ".,;:*_`"))
		for _, r := range causedByRef.FindAllStringSubmatch(rest, -1) {
			n, err := strconv.Atoi(r[2])
			if err != nil || n <= 0 || n == self || (r[1] != "" && !strings.EqualFold(r[1], slug)) {
				continue
			}
			if !slices.Contains(prs, n) && len(prs) < causedByMax {
				prs = append(prs, n)
			}
		}
		switch {
		case len(prs) > 0:
			cause = causePR
		case cause == "" && word == causeNone:
			cause = causeNone
		case cause == "" && word == causeUnknown:
			cause = causeUnknown
		}
	}
	slices.Sort(prs)
	return prs, cause
}

// lookupPRBody is the text of a PR on GitHub (a variable for tests: they
// must not ask GitHub).
var lookupPRBody = func(slug string, number int) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gh", "api", "repos/"+slug+"/pulls/"+strconv.Itoa(number), "--jq", ".body // \"\"").Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			return "", errors.New(config.LastLine(strings.TrimSpace(string(ee.Stderr))))
		}
		if ctx.Err() != nil {
			return "", errors.New("no answer from gh in 30s")
		}
		return "", err
	}
	return string(out), nil
}

// addCauses fills in what each merged PR in evs says it fixed: one GitHub
// call per merged PR, once, as the event is made. When GitHub does not
// give one, that PR and the rest of this tick's stay without, so a slow
// GitHub holds up the watch once, not once per PR. The warning goes to the
// watch log.
func (ew *eventWatcher) addCauses(evs []pluginEvent) {
	for i := range evs {
		ev := &evs[i]
		if ev.Type != "merged" || ev.PR == nil || !slugRe.MatchString(ev.Repo) {
			continue
		}
		body, err := lookupPRBody(ev.Repo, ev.PR.Number)
		if err != nil {
			// One wait for GitHub per tick at most (30s each): the rest
			// stay without, as this one does.
			ew.warnOnce("events: the text of merged PRs (for its Caused by line): " + err.Error())
			return
		}
		ev.PR.CausedBy, ev.PR.Cause = parseCausedBy(body, ev.Repo, ev.PR.Number)
	}
}

// causeText is what the Caused by line said, for people: "caused by #241,
// #250", "cause: none".
func (p eventPR) causeText() string {
	if p.Cause != causePR {
		return "cause: " + p.Cause
	}
	nums := make([]string, len(p.CausedBy))
	for i, n := range p.CausedBy {
		nums[i] = "#" + strconv.Itoa(n)
	}
	return "caused by " + strings.Join(nums, ", ")
}
