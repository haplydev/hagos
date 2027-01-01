package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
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
	note = "The watch service merges it once it is settled: the checks pass, every PR comment is handled and the agent is done."
	if cfg.MergeCommand != "" {
		note += " Then it runs " + commandName(cfg.MergeCommand) + " (merge_command), which must pass too."
	}
	return true, note
}

// mergeFacts is what the watch knows about a marked PR when it decides.
type mergeFacts struct {
	pull      *ghPullFeedback // just fetched
	feedback  int             // PR comments and merge conflicts the agent has not had, 0 for onlyApprovals
	agentBusy bool            // the author works, waits for you, or went idle less than authorSettle ago
	head      string          // the worktree's HEAD
	prAhead   bool            // the PR has commits HEAD does not (Update branch on GitHub)
	dirty     []string        // files with uncommitted changes
	unread    bool            // git could not tell which files changed
	replies   bool            // replies to PR comments written, but not posted: the agent has not shipped
	reviewDue bool            // a review runs, or auto review is to start one for HEAD
	findings  string          // the last review's findings on this code, "" for none
	unchecked mergeBlock      // the check of the last fixes did not say that they hold (autoreview.go)
	steps     mergeBlock      // steps only you can do, to do before the merge (todo.go)
	order     mergeBlock      // a piece of a workstream that must merge after another one

	// needChecks: only merge with green checks on GitHub. For the Merge
	// button; the watch wants required checks instead (mergePR).
	needChecks bool

	// What you want instead of required checks (OwnMergeRule).
	checks  []string // merge_checks: these must pass
	command string   // merge_command: Hagos runs it on the commit itself, after all else is settled
}

// A reason goes to the watch log. Only a wait with a next step needs
// the owner. Give an unexplained GitHub block time to clear on its own.
type mergeBlock struct {
	reason, next string
	detail       string // which files or checks, for the Merge button
	after        time.Duration
}

const (
	githubBlockDelay = 15 * time.Minute
	mergeWaitStale   = 3 * feedbackEvery // allow a missed fetch
)

// blocker is why the PR must not merge now, or the zero value when settled.
// It has no detail: a wait is the same wait when another file changes.
func (f mergeFacts) blocker() mergeBlock {
	all := f.blockers()
	if len(all) == 0 {
		return mergeBlock{}
	}

	b := all[0]
	b.detail = ""
	return b
}

// blockers are all the reasons the PR must not merge now.
func (f mergeFacts) blockers() []mergeBlock {
	var out []mergeBlock
	add := func(stops bool, b mergeBlock) {
		if stops {
			out = append(out, b)
		}
	}

	// With auto_fix_checks we also know about optional checks, even if
	// the PR's merge state already says CLEAN.
	failed, pending := f.pull.failedChecks()
	add(pending, mergeBlock{reason: "checks are still running"})
	// Give auto_fix_checks a turn before asking the owner.
	add(len(failed) > 0, mergeBlock{reason: config.Plural(len(failed), "check") + " failed", detail: checkNames(failed),
		next: "Check the failures and ask the agent to fix them.", after: feedbackEvery})

	unstarted := f.pull.notStarted()
	stops := len(unstarted) > 0 && !f.runsAnyway()
	add(stops, notStartedBlock(unstarted))
	if !pending && len(failed) == 0 && !stops {
		out = append(out, f.namedChecks()...)
	}

	add(f.pull.IsDraft, mergeBlock{reason: "it is a draft", next: "Mark the PR ready for review."})
	add(f.feedback > 0, mergeBlock{reason: "the agent has not had all PR comments"})
	add(f.agentBusy, mergeBlock{reason: "the agent is not done"})
	add(f.prAhead, mergeBlock{reason: "the PR has new commits, possibly from Update branch on GitHub",
		next: "Ask the agent to pull them into the worktree."})
	add(!f.prAhead && f.head != f.pull.HeadRefOid, mergeBlock{reason: "the branch has commits that are not pushed", next: "Ask the agent to run hagos ship."})
	add(f.unread, mergeBlock{reason: "Hagos cannot see if all work is committed (git status failed)", next: "Run git status in the worktree."})
	add(len(f.dirty) > 0, mergeBlock{reason: "the worktree has uncommitted changes", detail: shortList(f.dirty),
		next: "Review the changes with the agent before shipping."})
	add(f.replies, mergeBlock{reason: "the agent's replies to PR comments are not posted yet", next: "Ask the agent to run hagos ship to post them."})
	add(f.reviewDue, mergeBlock{reason: "a review is running or due"})
	add(f.findings != "", mergeBlock{reason: "the last review found " + f.findings, next: "Ask the agent to address the findings."})
	add(f.unchecked.reason != "", f.unchecked)

	checksTold := pending || len(failed) > 0 || stops
	out = append(out, f.githubBlockers(checksTold)...)

	// Last: these can take days, and what is wrong with the PR can be fixed
	// meanwhile.
	add(f.steps.reason != "", f.steps)
	add(f.order.reason != "", f.order)
	return out
}

// runsAnyway tells whether it does not matter that GitHub did not start some
// checks: merge_command tests the commit instead. BLOCKED: GitHub's own rules
// may want those checks.
func (f mergeFacts) runsAnyway() bool {
	return f.command != "" && f.pull.MergeStateStatus != "BLOCKED"
}

// notStartedBlock is the wait for checks GitHub did not start.
func notStartedBlock(checks []ghCheck) mergeBlock {
	if len(checks) == 0 {
		return mergeBlock{}
	}
	return mergeBlock{reason: "GitHub did not start " + config.Plural(len(checks), "check"), detail: checkNames(checks),
		next: "GitHub says: " + checks[0].notStarted}
}

// namedChecks are the reasons to wait in merge_checks, when no check runs or
// failed. A skipped check is not enough: GitHub also skips a job when the one
// it needs did not run.
func (f mergeFacts) namedChecks() []mergeBlock {
	var all []ghCheck
	if len(f.pull.Commits.Nodes) > 0 {
		all = f.pull.Commits.Nodes[0].Commit.Rollup.Contexts.Nodes
	}

	var out []mergeBlock
	for _, name := range f.checks {
		var found []ghCheck
		for _, c := range all {
			if (c.Name == name || c.Context == name) && c.State != "EXPECTED" {
				found = append(found, c)
			}
		}
		switch i := slices.IndexFunc(found, func(c ghCheck) bool { return c.notStarted != "" }); {
		case i >= 0:
			out = append(out, notStartedBlock(found[i:i+1]))
		case len(found) == 0:
			out = append(out, mergeBlock{reason: "the check " + name + " is not there yet",
				next: "Look at the PR's checks on GitHub, and at the name in merge_checks.", after: githubBlockDelay})
		case !slices.ContainsFunc(found, ghCheck.passed):
			out = append(out, mergeBlock{reason: "the check " + name + " was skipped or cancelled",
				next: "Run it again on GitHub, or merge the PR there."})
		}
	}
	return out
}

// githubBlockers are the reasons in the PR's merge state. checksTold: the
// checks are a reason already.
func (f mergeFacts) githubBlockers(checksTold bool) []mergeBlock {
	if f.pull.InMergeQueue {
		return []mergeBlock{{reason: "it is in GitHub's merge queue"}}
	}

	state := config.FirstNonEmpty(f.pull.MergeStateStatus, "UNKNOWN")
	clean := state == "CLEAN" || state == "HAS_HOOKS" ||
		state == "UNSTABLE" && f.runsAnyway() && f.pull.onlyNotStarted()
	if clean && !f.needChecks {
		return nil
	}

	var out []mergeBlock
	switch state {
	case "DIRTY":
		out = append(out, mergeBlock{reason: "the PR has merge conflicts", next: "Ask the agent to resolve the conflicts."})
	case "BEHIND":
		out = append(out, mergeBlock{reason: "the PR is behind its base branch", next: "Ask the agent to merge the base branch and ship."})
	}

	// Without auto_fix_checks, the rollup can explain a GitHub block.
	// It does not change what the watch merges.
	if !checksTold && !f.pull.onlyNotStarted() {
		switch rollup := f.pull.rollupState(); {
		case rollup == "PENDING" || rollup == "EXPECTED":
			out = append(out, mergeBlock{reason: "checks are still running"})
		case rollup == "FAILURE" || rollup == "ERROR":
			out = append(out, mergeBlock{reason: "PR checks failed", next: "Check the failures and ask the agent to fix them."})
		case rollup != "SUCCESS" && f.needChecks:
			out = append(out, mergeBlock{reason: "GitHub has no checks for the last commit, so nothing says it is green",
				next: "Wait for them to start. If the repo has no checks, merge it on GitHub."})
		}
	}

	// The button lists every reason, so you can ask for a review while the
	// checks still run. GitHub only says this when its rules need one.
	if f.needChecks && !clean && f.pull.ReviewDecision == "REVIEW_REQUIRED" {
		return append(out, needsReview)
	}

	if clean || len(out) > 0 || checksTold || f.pull.IsDraft {
		return out
	}
	return []mergeBlock{f.pull.unexplainedBlock(state)}
}

var needsReview = mergeBlock{reason: "the PR needs an approving review", next: "Ask someone to review it on GitHub.", after: githubBlockDelay}

// unexplainedBlock is why GitHub does not merge a PR with green checks and
// no conflicts, as far as we can tell. Bots may still approve or resolve
// by themselves, so the watch gives it time.
func (p *ghPullFeedback) unexplainedBlock(state string) mergeBlock {
	b := mergeBlock{after: githubBlockDelay}
	open := p.openThreads()
	switch {
	case state == "UNKNOWN":
		b.reason = "GitHub cannot merge it yet (it is still checking)"
		b.next = "Wait a moment. If it stays like this, look at the PR on GitHub."
	case p.ReviewDecision == "REVIEW_REQUIRED":
		return needsReview
	case p.ReviewDecision == "CHANGES_REQUESTED":
		b.reason, b.next = "a reviewer asked for changes", "Ask the agent to make them, then ask for a new review."
	case open > 0:
		b.reason = "GitHub blocks it, and " + openThreadsText(open)
		b.next = "Resolve what is done on GitHub."
	default:
		b.reason = "GitHub cannot merge it yet (" + strings.ToLower(state) + ")"
		b.next = "Check the merge requirements on GitHub."
	}
	return b
}

// openThreads counts the review threads nobody has resolved.
func (p *ghPullFeedback) openThreads() int {
	n := 0
	for _, th := range p.ReviewThreads.Nodes {
		if !th.IsResolved {
			n++
		}
	}
	return n
}

func openThreadsText(n int) string {
	if n == 1 {
		return "1 review thread is not resolved"
	}
	return fmt.Sprintf("%d review threads are not resolved", n)
}

// checkNames names the checks. Anyone who runs a check picks its name.
func checkNames(checks []ghCheck) string {
	var names []string
	for _, c := range checks {
		name := config.FirstNonEmpty(c.Name, c.Context, "unnamed check")
		names = append(names, config.Truncate(strings.Join(strings.Fields(name), " "), 60))
	}
	return shortList(names)
}

// shortList is the first 3 names, and how many more there are.
func shortList(names []string) string {
	if len(names) <= 3 {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:3], ", "), len(names)-3)
}

// readWorktree adds what git and Hagos' files say of the worktree. author
// tells whether an agent works there, which auto review needs.
func (f *mergeFacts) readWorktree(t *target, author bool) {
	pr := f.pull.HeadRefOid
	f.head, _ = git.RunCtx(t.path, "rev-parse", "HEAD")
	if f.head != pr {
		// Pushed by someone else when git does not know the PR's commit, or
		// when HEAD is in it. After a rebase neither holds: HEAD is not pushed.
		_, unknown := git.RunCtx(t.path, "cat-file", "-e", pr+"^{commit}")
		_, notIn := git.RunCtx(t.path, "merge-base", "--is-ancestor", "HEAD", pr)
		f.prAhead = unknown != nil || notIn == nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var err error
	if f.dirty, err = lookChanged(ctx, t); err != nil {
		f.unread = true
		return // the rest needs git status too
	}

	f.replies = len(pendingReplies(t.path)) > 0

	st := loadAuto(t.path)
	f.reviewDue = st.Pending || author && st.due(t, f.head)
	switch state := reviewState(t, false); {
	case strings.HasSuffix(state, "finding") || strings.HasSuffix(state, "findings"):
		f.findings = state
	case state != "clean": // you can ask the reviewer in its tab to look again
		f.unchecked = st.unchecked(t)
	}
}

// Per worktree path, only for prFeedback's goroutine (under feedbackRunning):
var (
	// A refusal is final until the next push. Keep why for the phone, too.
	mergeTried = map[string]mergeRefusal{}
	// mergeTold is the PR commit you were told a merge failed for. An error
	// that may pass (network, GitHub 5xx) is tried again at the next fetch,
	// but told only once.
	mergeTold = map[string]string{}
	// mergeOrders keeps what git said of the deploys a merge waits for.
	mergeOrders orderWatch
)

type mergeRefusal struct {
	url, head, reason string
	ownRule           bool // OwnMergeRule then: setting one takes away the need for required checks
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
	if tried := mergeTried[t.path]; tried.url == url && tried.head == w.head && tried.ownRule == t.cfg.OwnMergeRule() {
		w.refused(t.path, tried.reason)
		return false
	}
	// First what GitHub and the agent say, so git runs only when that is
	// settled: not every minute while CI runs.
	f := mergeFacts{pull: pull, feedback: feedback, agentBusy: author != nil && !settled, head: pull.HeadRefOid,
		checks: t.cfg.MergeChecks, command: t.cfg.MergeCommand}
	if w.mergeWaits(t.path, label, f.blocker()) {
		return false
	}
	f.readWorktree(t, author != nil)
	f.steps = stepsBlock(t.path, url)
	f.order = mergeOrders.mergeBlock(t.path)
	if w.mergeWaits(t.path, label, f.blocker()) {
		return false
	}

	// Last, as it can take minutes and load the machine.
	if t.cfg.MergeCommand != "" {
		block, why := mergeCommands.look(t, label, url, w.head)
		if w.mergeWaits(t.path, label, block) {
			if why != "" {
				a.mergeCommandFailed(t, label, url, pull, author, settled, why)
			}
			return false
		}
	}
	mergeWait.Delete(t.path)

	merging.Lock()
	defer merging.Unlock()
	if markedForMerge(t.path) != url {
		return false // you merged it on the phone just now
	}

	name := filepath.Base(t.path)
	method, err := mergePR(t.path, url, pull, t.cfg.OwnMergeRule())
	if err != nil {
		if me, ok := errors.AsType[*mergeError](err); ok && me.final {
			mergeTried[t.path] = mergeRefusal{url: url, head: w.head, reason: me.msg, ownRule: t.cfg.OwnMergeRule()}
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
	forgetMerged(t.path, url)
	fmt.Printf("%s  %s: merged %s (%s)\n", time.Now().Format("15:04:05"), label, url, method)
	notifyPrinted(label+": merged", url, "Glass", name)
	return true
}

// merging lets one merge run at a time: the watch's, or the Merge button's.
var merging sync.Mutex

// forgetMerged removes what Hagos kept for the open PR at url, now merged.
func forgetMerged(worktree, url string) {
	_ = git.RemoveIn(worktree, mergeFile)
	forgetPRState(url, "MERGED")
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
// repo allows that, else it rebases; never a merge commit. Without a rule of
// your own (OwnMergeRule) the base branch must have required checks: else
// CLEAN can come before CI has started. It returns the method.
func mergePR(dir, url string, pull *ghPullFeedback, ownRule bool) (string, error) {
	m := prURLPath.FindStringSubmatch(url)
	if m == nil {
		return "", &mergeError{msg: "not a GitHub pull request: " + url, final: true}
	}
	method := autoMergeMethod(pull.Repo.Squash, pull.Repo.Rebase)
	if method == "" {
		return "", &mergeError{msg: "the repo allows only merge commits, and auto_merge never makes one. Allow squash or rebase merging in its settings", final: true}
	}
	if !ownRule {
		n, noRules, err := requiredChecks(m[1]+"/"+m[2], pull.BaseRefName)
		if err != nil {
			return "", err // may pass: try again
		}
		if n == 0 {
			hint := "Add required status checks to it (branch protection or a ruleset)"
			if noRules {
				hint = noRulesHint
			}
			return "", &mergeError{msg: pull.BaseRefName + " has no required checks, so nothing tells that CI ran. " + hint + ownRuleHint, final: true}
		}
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
