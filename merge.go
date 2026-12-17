package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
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

// A reason goes to the watch log. Only a wait with a next step needs
// the owner. Give an unexplained GitHub block time to clear on its own.
type mergeBlock struct {
	reason, next string
	after        time.Duration
}

const (
	githubBlockDelay = 15 * time.Minute
	mergeWaitStale   = 3 * feedbackEvery // allow a missed fetch
)

// blocker is why the PR must not merge now, or the zero value when settled.
func (f mergeFacts) blocker() mergeBlock {
	// With auto_fix_checks we also know about optional checks, even if
	// the PR's merge state already says CLEAN.
	if failed, pending := f.pull.failedChecks(); pending {
		return mergeBlock{reason: "checks are still running"}
	} else if len(failed) > 0 {
		// Give auto_fix_checks a turn before asking the owner.
		return mergeBlock{reason: config.Plural(len(failed), "check") + " failed",
			next: "Check the failures and ask the agent to fix them.", after: feedbackEvery}
	}
	switch {
	case f.pull.IsDraft:
		return mergeBlock{reason: "it is a draft", next: "Mark the PR ready for review."}
	case f.feedback > 0:
		return mergeBlock{reason: "the agent has not had all PR comments"}
	case f.agentBusy:
		return mergeBlock{reason: "the agent is not done"}
	case f.prAhead:
		return mergeBlock{reason: "the PR has new commits, possibly from Update branch on GitHub",
			next: "Ask the agent to pull them into the worktree."}
	case f.head != f.pull.HeadRefOid:
		return mergeBlock{reason: "the branch has commits that are not pushed", next: "Ask the agent to run hagos ship."}
	case f.dirty:
		return mergeBlock{reason: "the worktree has uncommitted changes", next: "Review the changes with the agent before shipping."}
	case f.replies:
		return mergeBlock{reason: "the agent's replies to PR comments are not posted yet", next: "Ask the agent to run hagos ship to post them."}
	case f.reviewDue:
		return mergeBlock{reason: "a review is running or due"}
	case f.findings != "":
		return mergeBlock{reason: "the last review found " + f.findings, next: "Ask the agent to address the findings."}
	case f.pull.MergeStateStatus == "CLEAN" || f.pull.MergeStateStatus == "HAS_HOOKS":
		return mergeBlock{}
	}
	switch f.pull.MergeStateStatus {
	case "DIRTY":
		return mergeBlock{reason: "the PR has merge conflicts", next: "Ask the agent to resolve the conflicts."}
	case "BEHIND":
		return mergeBlock{reason: "the PR is behind its base branch", next: "Ask the agent to merge the base branch and ship."}
	}
	// Without auto_fix_checks, the rollup can explain a GitHub block.
	// It does not change what Hagos merges.
	if len(f.pull.Commits.Nodes) > 0 {
		switch f.pull.Commits.Nodes[0].Commit.Rollup.State {
		case "PENDING", "EXPECTED":
			return mergeBlock{reason: "checks are still running"}
		case "FAILURE", "ERROR":
			return mergeBlock{reason: "PR checks failed", next: "Check the failures and ask the agent to fix them."}
		}
	}
	state := config.FirstNonEmpty(f.pull.MergeStateStatus, "UNKNOWN")
	return mergeBlock{reason: "GitHub cannot merge it yet (" + strings.ToLower(state) + ")",
		next: "Check the merge requirements on GitHub.", after: githubBlockDelay}
}

// Per worktree path, only for prFeedback's goroutine (under feedbackRunning):
var (
	// A refusal is final until the next push. Keep why for the phone, too.
	mergeTried = map[string]mergeRefusal{}
	// mergeTold is the PR commit you were told a merge failed for. An error
	// that may pass (network, GitHub 5xx) is tried again at the next fetch,
	// but told only once.
	mergeTold = map[string]string{}
)

type mergeRefusal struct {
	url, head, reason string
}

// prFeedback is the only writer. The phone reads immutable observations
// without taking feedbackRunning, which can be held across many gh calls.
var mergeWait sync.Map // worktree path → mergeObservation

type mergeObservation struct {
	url, branch, head, pane string
	number                  int
	block                   mergeBlock
	since, at               time.Time // first and latest observation of this wait
}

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
	if markedForMerge(t.path) != url || pull.HeadRefOid == "" {
		mergeWait.Delete(t.path)
		return false
	}
	w := mergeObservation{url: url, number: pull.Number, branch: t.branch, head: pull.HeadRefOid}
	if author != nil {
		w.pane = author.PaneID
	}
	if tried := mergeTried[t.path]; tried.url == url && tried.head == w.head {
		w.refused(t.path, tried.reason)
		return false
	}
	// First what GitHub and the agent say, so git runs only when that is
	// settled: not every minute while CI runs.
	f := mergeFacts{pull: pull, feedback: feedback, agentBusy: author != nil && !settled, head: pull.HeadRefOid}
	if w.mergeWaits(t.path, label, f.blocker()) {
		return false
	}
	f.head, _ = git.RunCtx(t.path, "rev-parse", "HEAD")
	if f.head != pull.HeadRefOid {
		// Not an ancestor of HEAD (or not here at all): pushed by someone else.
		_, err := git.RunCtx(t.path, "merge-base", "--is-ancestor", pull.HeadRefOid, "HEAD")
		f.prAhead = err != nil
	}
	f.dirty = len(changedFiles(t)) > 0
	f.replies = len(pendingReplies(t.path)) > 0
	st := loadAuto(t.path)
	f.reviewDue = st.Pending || (t.cfg.AutoReview && author != nil && st.ReviewedHead != f.head && st.Rounds < t.cfg.AutoRounds)
	if state := reviewState(t, false); strings.HasSuffix(state, "finding") || strings.HasSuffix(state, "findings") {
		f.findings = state
	}
	if w.mergeWaits(t.path, label, f.blocker()) {
		return false
	}
	mergeWait.Delete(t.path)
	name := filepath.Base(t.path)
	method, err := mergePR(t.path, url, pull)
	if err != nil {
		if me, ok := errors.AsType[*mergeError](err); ok && me.final {
			mergeTried[t.path] = mergeRefusal{url, w.head, me.msg}
			w.refused(t.path, me.msg)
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

func (w mergeObservation) refused(path, reason string) {
	w.block = mergeBlock{reason: config.Truncate(reason, 400), next: "Check the PR and merge it on GitHub."}
	w.record(path, time.Now())
}

// mergeWaits records every observation but logs only changes. A clear
// first pass still has to check the worktree before clearing a wait.
func (w mergeObservation) mergeWaits(path, label string, block mergeBlock) bool {
	if block.reason == "" {
		return false
	}
	w.block = block
	now := time.Now()
	if w.record(path, now) {
		fmt.Printf("%s  %s: not merged yet: %s\n", now.Format("15:04:05"), label, block.reason)
	}
	return true
}

func (w mergeObservation) record(path string, now time.Time) bool {
	prev, _ := mergeWait.Load(path)
	old, _ := prev.(mergeObservation)
	w.since, w.at = now, now
	if old.url == w.url && old.head == w.head && old.branch == w.branch && old.pane == w.pane &&
		old.block == w.block && now.Sub(old.at) <= mergeWaitStale {
		w.since = old.since
	}
	mergeWait.Store(path, w)
	return old.url != w.url || old.block.reason != w.block.reason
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
	if out, err := ghOutput(dir, "api", "graphql", "-f", "query="+mutation, "-f", "id="+pull.ID, "-f", "method="+method, "-f", "head="+pull.HeadRefOid); err != nil {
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
