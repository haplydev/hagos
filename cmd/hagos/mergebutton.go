package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
	"github.com/haplydev/hagos/internal/phone"
)

// The Merge button on the phone's PR page. It has the same rules as auto
// merge (mergeFacts.blockers), with two differences: the checks must be
// green on GitHub also when none is required, and you decide about review
// findings yourself, so those are only shown. It works at any autonomy level:
// you merge, not Hagos.

func (a *app) agentTarget(ag mux.Agent, r *git.Repo) *target {
	return &target{repo: r, cfg: a.cfgFor(r), path: r.Checkout, branch: r.Branch, ws: ag.WorkspaceID}
}

// buttonPR is the branch's newest PR, or nil. What the watch knows can be a
// minute old, so it only counts when that PR is open.
func (a *app) buttonPR(dir, branch string) *pullRequest {
	if pr := a.watchPR(dir, branch); pr != nil && pr.State == "OPEN" {
		return pr
	}
	return findPR(dir, branch)
}

// mergeLook asks GitHub, git and the agents now whether pr can merge.
func (a *app) mergeLook(t *target, pr *pullRequest) (*phone.MergeState, error) {
	if pr == nil {
		return nil, phone.ErrNoPR
	}

	feedbackOn := t.cfg.PRFeedbackOn()
	// The watch sends no agent the comments on another person's PR
	// (watchSkips), so waiting for that would never end.
	if other, err := someoneElses(t.path, pr.Author); other && err == nil {
		feedbackOn = false
	}

	pull, err := fetchPullFeedback(t.path, pr.URL, feedbackFields{comments: feedbackOn, checks: true, merge: true})
	if err != nil {
		return nil, err
	}

	st := &phone.MergeState{
		Number: pull.Number, State: strings.ToLower(pull.State), Head: pull.HeadRefOid, Base: pull.BaseRefName,
		Method: buttonMethod(pull), Blocks: []phone.MergeBlock{},
	}
	if pull.State != "OPEN" {
		return st, nil
	}

	f := mergeFacts{pull: pull, needChecks: true}
	if feedbackOn {
		had := loadFeedback(t.path)
		items := feedbackItems(pull, slices.Concat(had.Sent, postedBefore(t.path, pull)), t.cfg.PRFeedbackBots)
		if !had.onlyApprovals(items, "") {
			f.feedback = len(items)
		}
	}

	blocks, author, reviewing, err := a.agentBlocks(t)
	if err != nil {
		return nil, err
	}
	f.readWorktree(t, author)
	f.steps = stepsBlock(t.path, pr.URL)
	// You can say that it does not matter. The watch only waits.
	if f.order = (&orderWatch{}).mergeBlock(t.path); f.order.reason != "" {
		f.order.next = letGoNext(t.path)
	}
	f.reviewDue = f.reviewDue || reviewing
	findings, unchecked := f.findings, f.unchecked.reason
	f.findings, f.unchecked = "", mergeBlock{}

	for _, b := range append(blocks, f.blockers()...) {
		reason := b.reason
		if b.detail != "" {
			reason += ": " + b.detail
		}
		// Two agents in the worktree can both be working. Say it once.
		block := phone.MergeBlock{Reason: sentence(reason), Next: b.next, NeedsReview: b == needsReview}
		if !slices.Contains(st.Blocks, block) {
			st.Blocks = append(st.Blocks, block)
		}
	}
	st.Notes = mergeNotes(pull, findings, unchecked)
	return st, nil
}

// agentBlocks are the reasons to wait for the agents in t's workspace.
// author tells whether one works on the code, reviewing whether a reviewer
// is busy.
func (a *app) agentBlocks(t *target) (blocks []mergeBlock, author, reviewing bool, err error) {
	agents, err := a.h.Agents()
	if err != nil {
		return nil, false, false, fmt.Errorf("cannot see if the agent is done: %w", err)
	}
	tabs, _ := a.h.Tabs(t.ws)
	reviewTabs := reviewTabsOf(tabs)

	for _, ag := range agents {
		if ag.WorkspaceID != t.ws {
			continue
		}
		if reviewTabs[ag.TabID] {
			reviewing = reviewing || ag.AgentStatus == "working" || ag.AgentStatus == "blocked"
			continue
		}
		author = true
		switch ag.AgentStatus {
		case "idle", "done":
		case "working":
			blocks = append(blocks, mergeBlock{reason: "the agent is still working"})
		case "blocked":
			blocks = append(blocks, mergeBlock{reason: "the agent waits for your answer", next: "Answer it first."})
		default:
			blocks = append(blocks, mergeBlock{reason: "Hagos cannot tell if the agent is done", next: "Look at its terminal."})
		}
	}

	if reviewWaiting(t) {
		blocks = append(blocks, mergeBlock{reason: "the agent has not had the review's findings yet"})
	}
	return blocks, author, reviewing, nil
}

// mergeNotes is what you should know before you merge, but may ignore.
func mergeNotes(pull *ghPullFeedback, findings, unchecked string) []string {
	var notes []string
	if findings != "" {
		notes = append(notes, "The last review found "+findings+".")
	} else if unchecked != "" {
		notes = append(notes, sentence(unchecked))
	}
	if pull.ReviewDecision == "CHANGES_REQUESTED" {
		notes = append(notes, "A reviewer asked for changes.")
	}
	if n := pull.openThreads(); n > 0 {
		notes = append(notes, sentence(openThreadsText(n)))
	}
	return notes
}

// buttonMethod is how the button merges, as gh pr merge names it: as auto
// merge does, or with a merge commit when the repo allows nothing else.
func buttonMethod(pull *ghPullFeedback) string {
	if m := autoMergeMethod(pull.Repo.Squash, pull.Repo.Rebase); m != "" {
		return strings.ToLower(m)
	}
	return "merge"
}

// mergeByHand merges pr with gh when it can merge now. head is the commit
// you saw on the phone; a push since then stops it.
func (a *app) mergeByHand(t *target, pr *pullRequest, head string) (phone.MergeResult, error) {
	merging.Lock()
	defer merging.Unlock()

	st, err := a.mergeLook(t, pr)
	if err != nil {
		return phone.MergeResult{}, err
	}
	name := fmt.Sprintf("PR #%d", st.Number)
	switch {
	case st.State == "merged":
		forgetMerged(t.path, pr.URL)
		return phone.MergeResult{Merged: true, Message: name + " is merged already."}, nil
	case st.State != "open":
		return phone.MergeResult{}, phone.MergeRefusal(name + " is " + st.State + ".")
	case st.Head != head:
		return phone.MergeResult{}, phone.MergeRefusal("Not merged: the PR has new commits since you looked.")
	case len(st.Blocks) > 0:
		return phone.MergeResult{}, phone.MergeRefusal("Not merged. " + st.Blocks[0].Reason)
	}

	_, mergeErr := ghOutput(t.path, "pr", "merge", pr.URL, "--"+st.Method, "--match-head-commit", head)

	// gh says nothing when it only puts the PR in a merge queue, and an
	// error or a timeout can come after GitHub merged it. So look.
	state, stateErr := prState(t.path, pr.URL)
	label := filepath.Base(t.path)
	switch {
	case state == "MERGED":
		forgetMerged(t.path, pr.URL)
		fmt.Printf("%s  %s: merged %s (%s, from the phone)\n", time.Now().Format("15:04:05"), label, pr.URL, st.Method)
		return phone.MergeResult{Merged: true, Message: "Merged " + name + "."}, nil
	case errors.Is(mergeErr, context.DeadlineExceeded):
		return phone.MergeResult{}, errors.New("GitHub did not answer in time. The merge may still go through, so look again in a moment")
	case mergeErr != nil:
		why := strings.TrimPrefix(git.GHError(mergeErr), "X ")
		fmt.Printf("%s  %s: not merged from the phone: %s\n", time.Now().Format("15:04:05"), label, why)
		return phone.MergeResult{}, errors.New("GitHub did not merge it: " + why)
	case stateErr != nil:
		return phone.MergeResult{Message: "GitHub took the merge, but does not say if it is done. Look again in a moment."}, nil
	}
	return phone.MergeResult{Message: name + " is not merged yet. GitHub merges it later, as with a merge queue."}, nil
}

// prState is OPEN, MERGED or CLOSED, asked now.
func prState(dir, url string) (string, error) {
	out, err := ghOutput(dir, "pr", "view", url, "--json", "state")
	if err != nil {
		return "", err
	}
	var pr struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(out, &pr); err != nil {
		return "", err
	}
	if pr.State == "" {
		return "", errors.New("GitHub gave no state for " + url)
	}
	return pr.State, nil
}
