package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

// Auto merge (auto_merge = true): ship marks a new PR, and the watch service
// merges it once it is settled.
//
// It does not turn on GitHub's auto-merge. That merges as soon as the checks
// pass, often while a reviewer's comments are on their way or the agent is
// fixing them, and the agent then pushes to a merged PR. The watch merges
// only when it sees nothing more coming: see mergeFacts.blocker.

const mergeFile = ".hagos/merge.json"

type mergeMark struct {
	PR string `json:"pr"` // the PR ship opened
}

// markForMerge tells the watch to merge the PR at url once it is settled.
func markForMerge(t *target, url string) error {
	data, _ := json.Marshal(mergeMark{PR: url})
	if err := git.WriteIn(t.path, mergeFile, append(data, '\n'), 0o644); err != nil {
		return err
	}
	_ = t.repo.ExcludePath(t.path, ".hagos/")
	return nil
}

// markedForMerge is the PR the watch is to merge, or "".
func markedForMerge(worktree string) string {
	var m mergeMark
	if data, err := git.ReadIn(worktree, mergeFile); err == nil {
		_ = json.Unmarshal(data, &m)
	}
	return m.PR
}

// mergePlan says what ship does about auto_merge for a new PR: mark it for
// the watch to merge, or not, and the line to print.
func mergePlan(cfg config.Config, repo string, draft bool, findings string) (mark bool, note string) {
	switch {
	case !cfg.AutoMerge:
		return false, ""
	case !cfg.AutoMergeOn():
		return false, fmt.Sprintf("auto_merge is on, but autonomy = %s for %s, so Hagos does not merge it (it needs autonomy = automerge).", cfg.AutonomyLevel(), repo)
	case draft:
		return false, "auto_merge is on, but Hagos does not merge a draft."
	case findings != "":
		return false, fmt.Sprintf("Hagos does not merge this PR: the last review found %s. Fix them, or merge it yourself.", findings)
	}
	return true, "The watch service merges it once it is settled: the checks pass, every PR comment is handled and the agent is done."
}

// mergeFacts is what the watch knows about a marked PR when it decides.
type mergeFacts struct {
	pull      *ghPullFeedback // just fetched
	feedback  int             // PR comments and merge conflicts the agent has not had
	agentBusy bool            // the author works, waits for you, or went idle less than authorSettle ago
	head      string          // the worktree's HEAD
	prAhead   bool            // the PR has commits HEAD does not (Update branch on GitHub)
	dirty     bool            // uncommitted changes
	replies   bool            // replies to PR comments written, but not posted: the agent has not shipped
	reviewDue bool            // a review runs, or auto review is to start one for HEAD
	findings  string          // the last review's findings on this code, "" for none
}

// blocker is why the PR must not merge now, or "" when it is settled.
func (f mergeFacts) blocker() string {
	// With auto_fix_checks we also know about optional checks, even if
	// the PR's merge state already says CLEAN.
	if failed, pending := f.pull.failedChecks(); pending {
		return "checks are still running"
	} else if len(failed) > 0 {
		return config.Plural(len(failed), "check") + " failed"
	}
	switch {
	case f.pull.IsDraft:
		return "it is a draft"
	case f.feedback > 0:
		return "the agent has not had all PR comments"
	case f.agentBusy:
		return "the agent is not done"
	case f.prAhead:
		return "the PR has commits the worktree does not have (Update branch on GitHub?): pull them"
	case f.head != f.pull.HeadRefOid:
		return "the branch has commits that are not pushed"
	case f.dirty:
		return "the worktree has uncommitted changes"
	case f.replies:
		return "the agent's replies to PR comments are not posted yet"
	case f.reviewDue:
		return "a review is running or due"
	case f.findings != "":
		return "the last review found " + f.findings
	case f.pull.MergeStateStatus != "CLEAN" && f.pull.MergeStateStatus != "HAS_HOOKS":
		// Checks running or failed, threads unresolved, conflicts, ...
		return "GitHub cannot merge it yet (" + strings.ToLower(f.pull.MergeStateStatus) + ")"
	}
	return ""
}

// Per worktree path, only for prFeedback's goroutine (under feedbackRunning):
var (
	// mergeTried is the PR commit GitHub refused to merge (or the setup
	// cannot merge): not tried again until the next push.
	mergeTried = map[string]string{}
	// mergeTold is the PR commit you were told a merge failed for. An error
	// that may pass (network, GitHub 5xx) is tried again at the next fetch,
	// but told only once.
	mergeTold = map[string]string{}
	// mergeWait is why a marked PR waits, as last printed to the watch log.
	mergeWait = map[string]string{}
)

// mergeError is a failed merge. final: GitHub refused, or the repo cannot
// merge this way; trying again before the next push does not help.
type mergeError struct {
	msg   string
	final bool
}

func (e *mergeError) Error() string { return e.msg }

// mergeIfSettled merges a worktree's marked PR when nothing more is coming.
// pull was fetched just now; feedback is what the agent has not had of it.
// It tells whether it merged.
func (a *app) mergeIfSettled(t *target, label, url string, pull *ghPullFeedback, author *mux.Agent, settled bool, feedback int) bool {
	if markedForMerge(t.path) != url || mergeTried[t.path] == pull.HeadRefOid {
		return false
	}
	// First what GitHub and the agent say, so git runs only when that is
	// settled: not every minute while CI runs.
	f := mergeFacts{pull: pull, feedback: feedback, agentBusy: author != nil && !settled, head: pull.HeadRefOid}
	if a.mergeWaits(t, label, f.blocker()) {
		return false
	}
	f.head, _ = git.Run(t.path, "rev-parse", "HEAD")
	if f.head != pull.HeadRefOid {
		// Not an ancestor of HEAD (or not here at all): pushed by someone else.
		_, err := git.Run(t.path, "merge-base", "--is-ancestor", pull.HeadRefOid, "HEAD")
		f.prAhead = err != nil
	}
	f.dirty = len(changedFiles(t)) > 0
	f.replies = len(pendingReplies(t.path)) > 0
	st := loadAuto(t.path)
	f.reviewDue = st.Pending || (t.cfg.AutoReview && author != nil && st.ReviewedHead != f.head && st.Rounds < t.cfg.AutoRounds)
	if state := reviewState(t, false); strings.HasSuffix(state, "finding") || strings.HasSuffix(state, "findings") {
		f.findings = state
	}
	if a.mergeWaits(t, label, f.blocker()) {
		return false
	}
	delete(mergeWait, t.path) // if it waits again after this try, say so again
	name := filepath.Base(t.path)
	method, err := mergePR(t.path, url, pull)
	if err != nil {
		if me, ok := errors.AsType[*mergeError](err); ok && me.final {
			mergeTried[t.path] = pull.HeadRefOid
		}
		if mergeTold[t.path] != pull.HeadRefOid {
			mergeTold[t.path] = pull.HeadRefOid
			a.tell(label+": not merged", err.Error()+". Merge it on GitHub.", "Ping", name)
		} else {
			fmt.Printf("%s  %s: not merged: %v\n", time.Now().Format("15:04:05"), label, err)
		}
		return false
	}
	_ = git.RemoveIn(t.path, mergeFile)
	forgetCheckFixes(url, "MERGED")
	fmt.Printf("%s  %s: merged %s (%s)\n", time.Now().Format("15:04:05"), label, url, method)
	notify(label+": merged", url, "Glass", name)
	return true
}

// mergeWaits prints why a marked PR waits to the watch log, when the
// reason changes, so a PR that waits for long says why. It tells whether
// there is a reason.
func (a *app) mergeWaits(t *target, label, reason string) bool {
	if reason == "" {
		return false
	}
	if reason != mergeWait[t.path] {
		fmt.Printf("%s  %s: not merged yet: %s\n", time.Now().Format("15:04:05"), label, reason)
		mergeWait[t.path] = reason
	}
	return true
}

// mergePR merges a PR GitHub says can merge (CLEAN), but only the commit
// that was checked: a push since makes GitHub refuse. It squashes when the
// repo allows that, else it rebases; never a merge commit. The base branch
// must have required checks: without them CLEAN can come before CI has
// started. It returns the method.
func mergePR(dir, url string, pull *ghPullFeedback) (string, error) {
	m := prURLPath.FindStringSubmatch(url)
	if m == nil {
		return "", &mergeError{msg: "not a GitHub pull request: " + url, final: true}
	}
	method := autoMergeMethod(pull.Repo.Squash, pull.Repo.Rebase)
	if method == "" {
		return "", &mergeError{msg: "the repo allows only merge commits, and auto_merge never makes one. Allow squash or rebase merging in its settings", final: true}
	}
	n, noRules, err := requiredChecks(m[1]+"/"+m[2], pull.BaseRefName)
	if err != nil {
		return "", err // may pass: try again
	}
	if n == 0 {
		hint := "Add required status checks to it (branch protection or a ruleset)"
		if noRules {
			hint = noRulesHint
		}
		return "", &mergeError{msg: pull.BaseRefName + " has no required checks, so nothing tells that CI ran. " + hint, final: true}
	}
	const mutation = `mutation($id: ID!, $method: PullRequestMergeMethod!, $head: GitObjectID!) {
  mergePullRequest(input: {pullRequestId: $id, mergeMethod: $method, expectedHeadOid: $head}) { clientMutationId }
}`
	cmd := exec.Command("gh", "api", "graphql", "-f", "query="+mutation, "-f", "id="+pull.ID, "-f", "method="+method, "-f", "head="+pull.HeadRefOid)
	cmd.Dir = dir
	if out, err := cmd.Output(); err != nil {
		return "", &mergeError{msg: strings.TrimSpace(strings.TrimPrefix(git.GHError(err), "gh:")), final: refused(out)}
	}
	return strings.ToLower(method), nil
}

// refused tells whether GitHub's answer to a merge (as gh prints it) is a
// refusal that holds until the next push. No answer (network, 5xx) is not,
// and neither are errors that pass: a rate limit, a timeout, or a race
// that says to try again ("Base branch was modified. Review and try the
// merge again.").
func refused(answer []byte) bool {
	var res struct {
		Errors []struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if json.Unmarshal(answer, &res) != nil || len(res.Errors) == 0 {
		return false
	}
	for _, e := range res.Errors {
		msg := strings.ToLower(e.Message)
		if e.Type == "RATE_LIMITED" || strings.Contains(msg, "timeout") || strings.Contains(msg, "try again") || strings.Contains(msg, "try the merge again") {
			return false
		}
	}
	return true
}

// autoMergeMethod picks how a PR merges: squash when the repo allows it,
// else rebase. Never a merge commit: "" when neither is allowed.
func autoMergeMethod(squash, rebase bool) string {
	switch {
	case squash:
		return "SQUASH"
	case rebase:
		return "REBASE"
	}
	return ""
}
