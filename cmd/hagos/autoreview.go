package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/harness"
	"github.com/haplydev/hagos/internal/mux"
)

// Automatic review, run by the watch service for repos with auto_review:
//
//  1. The branch gets a new commit (a commit is the agent's "this part is
//     done"; ends of turns are far too frequent).
//  2. Once the author agent has been idle for a while, a reviewer starts.
//  3. When it is done, findings go straight to the author, who fixes and
//     commits, which starts the next round.
//
// At most auto_review_rounds rounds per branch, so reviewer and author cannot
// loop forever. Then one check of the fixes for the last findings
// (auto_review_fixes), which reports nothing else. A manual `hagos review`
// starts the count again.

const (
	autoStateFile  = ".hagos/auto.json"
	authorSettle   = 30 * time.Second
	autoReviewTick = 5 // watch loops (of watchInterval) between auto-review checks
)

type autoState struct {
	ReviewedHead  string `json:"reviewed_head"`  // last commit a review started for
	Rounds        int    `json:"rounds"`         // automatic rounds so far
	Pending       bool   `json:"pending"`        // started by auto review, result not handled yet
	SendWaiting   bool   `json:"send_waiting"`   // findings to hand over when the author is free
	LimitNotified bool   `json:"limit_notified"` // told the user that no more reviews come by themselves
	FixCheck      bool   `json:"fix_check"`      // the last review started only checks the fixes
	FixesOpen     bool   `json:"fixes_open"`     // that check did not say that all is fixed: the user decides
}

// nextReview is the kind of review auto review starts for the next commit.
type nextReview int

const (
	noReview nextReview = iota
	fullReview
	fixReview // only the fixes for the last review's findings
)

// next says which review a commit after the last reviewed one gets.
func (st autoState) next(t *target) nextReview {
	switch {
	case !t.cfg.AutoReview:
		return noReview
	case st.Rounds < t.cfg.AutoRounds:
		return fullReview
	case !t.cfg.AutoCheckFixes || st.Rounds == 0 || st.ReviewedHead == "":
		return noReview // off, or no automatic review to check the fixes of
	case st.FixCheck || st.FixesOpen || st.LimitNotified:
		return noReview // done: one check per branch, so it ends
	case seriousFindings(t.path):
		return fixReview
	}
	return noReview
}

// due says whether head is a commit auto review is to start a review for.
func (st autoState) due(t *target, head string) bool {
	return st.ReviewedHead != head && st.next(t) != noReview
}

// seriousFindings says whether the last review has findings that are worth a
// check of their fixes: not only low ones. One without a severity counts.
func seriousFindings(worktree string) bool {
	data, err := git.ReadIn(worktree, reviewFile)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(parseReview(string(data)).Findings, func(f fleet.ReviewFinding) bool {
		return f.Severity != "low"
	})
}

// unchecked is why auto merge waits when nobody has said that the
// fixes for the last findings hold, or the zero value. It goes away with a
// new review (hagos review), which starts over.
func (st autoState) unchecked(t *target) mergeBlock {
	if !t.cfg.AutoReview || !t.cfg.AutoCheckFixes || !st.FixesOpen {
		return mergeBlock{}
	}
	return mergeBlock{reason: "the last fixes after the review are not checked",
		next: fmt.Sprintf("Look at them and merge it yourself, or run hagos review %s.", filepath.Base(t.path))}
}

func loadAuto(worktree string) autoState {
	var st autoState
	if data, err := os.ReadFile(filepath.Join(worktree, autoStateFile)); err == nil {
		_ = json.Unmarshal(data, &st)
	}
	return st
}

func saveAuto(worktree string, st autoState) {
	data, _ := json.MarshalIndent(st, "", "  ")
	_ = git.WriteIn(worktree, autoStateFile, append(data, '\n'), 0o644)
}

// targetFor builds the target for an open worktree workspace.
func targetFor(w mux.Workspace) (*target, error) {
	r, err := git.Find(w.Worktree.CheckoutPath)
	if err != nil {
		return nil, err
	}
	cfg, err := config.Load(r)
	if err != nil {
		return nil, err
	}
	return &target{repo: r, cfg: cfg, path: r.Checkout, branch: r.Branch, ws: w.WorkspaceID}, nil
}

// reviewTabIDs returns the ids of all "review" tabs in worktree workspaces.
func (a *app) reviewTabIDs(wss []mux.Workspace, agents []mux.Agent) map[string]bool {
	return reviewTabsOf(worktreeTabs(a.h, wss, agents))
}

// reviewTabsOf returns the ids of the "review" tabs in tabs.
func reviewTabsOf(tabs []mux.Tab) map[string]bool {
	ids := map[string]bool{}
	for _, tab := range tabs {
		if tab.Label == "review" {
			ids[tab.TabID] = true
		}
	}
	return ids
}

// The phone omits review tabs. Open the author visible in this workspace
// or the hub if the author is gone.
func reviewAuthorPane(workspace string, agents []mux.Agent, reviewTabs map[string]bool) string {
	for _, ag := range agents {
		if ag.WorkspaceID == workspace && !reviewTabs[ag.TabID] {
			return ag.PaneID
		}
	}
	return ""
}

// reviewFinished runs when a reviewer agent finishes its turn: tell the user
// what it found and, for automatic reviews, hand the findings to the author.
func (a *app) reviewFinished(w mux.Workspace, label, pane string) {
	t, err := targetFor(w)
	if err != nil {
		return
	}
	name := filepath.Base(t.path)
	st := loadAuto(t.path)
	defer func() { saveAuto(t.path, st) }()
	auto := st.Pending && t.cfg.AutoReview
	st.Pending = false

	n, err := countFindings(t.path)
	check := auto && st.FixCheck

	clean, sending := "No findings.", "It is fixing them now."
	if check {
		st.FixesOpen = err != nil || n > 0
		clean = "It checked the last fixes, and they hold."
		sending = "Not all of its last fixes hold. It tries once more, then you look at them."
	}

	switch {
	case err != nil:
		tellReview(label+" review finished", "No review file was written. Check the review tab.", "Ping", name, pane)
	case n == 0:
		tellReview(label+" review is clean", clean, "Glass", name, pane)
	case !auto:
		tellReview(fmt.Sprintf("%s review: %s", label, config.Plural(n, "finding")), "Read them with: hagos review "+name+" --show", "Glass", name, pane)
	default:
		author := a.authorAgent(t, "")
		if author != nil && (author.AgentStatus == "idle" || author.AgentStatus == "done") {
			if a.sendFindings(t, author) == nil {
				tellReview(fmt.Sprintf("%s review: %s, sent to the agent", label, config.Plural(n, "finding")), sending, "Glass", name, author.PaneID)
				return
			}
		}
		st.SendWaiting = true
		tellReview(fmt.Sprintf("%s review: %s", label, config.Plural(n, "finding")), "They go to the agent when it is free.", "Glass", name, pane)
	}
}

// autoReview checks every worktree with auto_review and starts reviews or
// hands over waiting findings.
func (a *app) autoReview(wss []mux.Workspace, agents []mux.Agent, reviewTabs map[string]bool, since map[string]time.Time) {
	for _, w := range wss {
		if w.Worktree == nil || !w.Worktree.IsLinked {
			continue
		}
		var author *mux.Agent
		reviewing := false
		for i, ag := range agents {
			if ag.WorkspaceID != w.WorkspaceID {
				continue
			}
			if reviewTabs[ag.TabID] {
				reviewing = reviewing || ag.AgentStatus == "working" || ag.AgentStatus == "blocked"
			} else if author == nil {
				author = &agents[i]
			}
		}
		if author == nil || reviewing {
			continue
		}
		t, err := targetFor(w)
		if err != nil {
			a.tellBroken(w.Worktree.CheckoutPath, err)
			continue
		}
		if !t.cfg.AutoReview {
			continue
		}
		label := config.FirstNonEmpty(w.Label, filepath.Base(t.path))
		st := loadAuto(t.path)
		if st.Pending {
			// The reviewer is gone or finished while we were not looking.
			a.reviewFinished(w, label, author.PaneID)
			continue
		}
		settled := (author.AgentStatus == "idle" || author.AgentStatus == "done") &&
			time.Since(since[author.PaneID+"|"+author.Kind]) >= authorSettle
		if !settled {
			continue
		}
		if st.SendWaiting {
			if a.sendFindings(t, author) == nil {
				st.SendWaiting = false
				saveAuto(t.path, st)
				tellReview(label+" review sent to the agent", "It is fixing the findings now.", "Glass", filepath.Base(t.path), author.PaneID)
			}
			continue
		}
		head, err := git.Run(t.path, "rev-parse", "HEAD")
		if err != nil || head == st.ReviewedHead {
			continue
		}
		if ahead, _ := git.Run(t.path, "rev-list", "--count", reviewBase(t)+"..HEAD"); ahead == "0" || ahead == "" {
			continue
		}
		next := st.next(t)
		if next == noReview {
			if !st.LimitNotified {
				st.LimitNotified = true
				saveAuto(t.path, st)
				title, body := label+" auto review paused", fmt.Sprintf("After %d rounds. Run hagos review %s yourself.", st.Rounds, filepath.Base(t.path))
				if st.FixesOpen {
					title = label + ": the last fixes are not checked"
					body = fmt.Sprintf("Look at them yourself, or run hagos review %s.", filepath.Base(t.path))
				}
				tellReview(title, body, "Ping", filepath.Base(t.path), author.PaneID)
			}
			continue
		}
		if next == fixReview {
			a.startFixCheck(t, label, author.PaneID, st.ReviewedHead)
			continue
		}
		rv, err := a.startReview(t, "", "")
		st = loadAuto(t.path) // startReview recorded the head
		st.ReviewedHead = head
		if err != nil {
			saveAuto(t.path, st) // do not retry the same commit
			fmt.Printf("%s  %s: auto review not started: %v\n", time.Now().Format("15:04:05"), label, err)
			if held := (*harness.HeldError)(nil); errors.As(err, &held) {
				// Else the branch looks reviewed: nobody tries this commit again.
				tellReview(label+" was not reviewed", fmt.Sprintf("%v. Then run hagos review %s", err, filepath.Base(t.path)), "Ping", filepath.Base(t.path), author.PaneID)
			}
			continue
		}
		st.Rounds++
		st.Pending = true
		saveAuto(t.path, st)
		fmt.Printf("%s  %s: auto review %d started (%s)\n", time.Now().Format("15:04:05"), label, st.Rounds, rv.kind)
	}
}

// startFixCheck starts the check of the fixes since reviewed, the commit the
// last review looked at. When it cannot start, the user looks at them: it is
// not tried again, and auto merge waits.
func (a *app) startFixCheck(t *target, label, pane, reviewed string) {
	rv, err := a.startReview(t, "", reviewed)
	st := loadAuto(t.path)
	if err != nil {
		st.FixesOpen, st.LimitNotified = true, true
		saveAuto(t.path, st)
		name := filepath.Base(t.path)
		tellReview(label+": the last fixes are not checked", fmt.Sprintf("%v. Look at them yourself, or run hagos review %s", err, name), "Ping", name, pane)
		return
	}

	st.Pending = true
	saveAuto(t.path, st)
	fmt.Printf("%s  %s: check of the last fixes started (%s)\n", time.Now().Format("15:04:05"), label, rv.kind)
}

func tellReview(title, body, sound, target, pane string) {
	fmt.Printf("%s  %s (%s)\n", time.Now().Format("15:04:05"), title, body)
	notifyAgent("review", pane, title, body, sound, target)
}

// tell logs and shows a notification that jumps to the worktree on click.
func (a *app) tell(title, body, sound, target string) {
	fmt.Printf("%s  %s (%s)\n", time.Now().Format("15:04:05"), title, body)
	notifyPrinted(title, body, sound, target)
}

// destroyRequested carries out destroy requests that agents left in their
// worktree (hagos destroy run inside it, possibly in a sandbox).
func (a *app) destroyRequested(wss []mux.Workspace) {
	self, err := os.Executable()
	if err != nil {
		return
	}
	for _, w := range wss {
		if w.Worktree == nil || !w.Worktree.IsLinked {
			continue
		}
		dir := w.Worktree.CheckoutPath
		req, ok := takeDestroyRequest(dir)
		if !ok {
			continue
		}
		args := []string{"destroy", dir}
		if req.KeepBranch {
			args = append(args, "--keep-branch")
		}
		if req.Force {
			args = append(args, "--force")
		}
		if a.o.session != "" {
			args = append(args, "--session", a.o.session)
		}
		fmt.Printf("%s  destroying %s (asked from inside)\n", time.Now().Format("15:04:05"), filepath.Base(w.Worktree.CheckoutPath))
		if err := startDestroy(self, w.Worktree.RepoRoot, args, "0s"); err != nil {
			fmt.Printf("%s  could not destroy %s: %v\n", time.Now().Format("15:04:05"), filepath.Base(w.Worktree.CheckoutPath), err)
		}
	}
}

// takeDestroyRequest returns the destroy request in a worktree once it is
// due, and removes it.
//
// Anything in the worktree can write the request, the branch too, so it is
// not trusted: it must be new and not tracked by git, and destroy checks for
// lost work again. A forced one saves that work in a ref before it removes
// anything, so a request can never lose work for good.
func takeDestroyRequest(dir string) (destroyRequest, bool) {
	var req destroyRequest
	data, err := git.ReadIn(dir, destroyRequestFile)
	if err != nil {
		return req, false
	}
	if _, err := git.Run(dir, "ls-files", "--error-unmatch", destroyRequestFile); err == nil {
		return req, false // checked in, so not asked by anyone here
	}
	now := time.Now().Unix()
	if json.Unmarshal(data, &req) != nil || req.NotBefore < now-destroyRequestTTL || req.NotBefore > now+destroyRequestTTL {
		_ = git.RemoveIn(dir, destroyRequestFile)
		return req, false
	}
	if now < req.NotBefore {
		return req, false
	}
	_ = git.RemoveIn(dir, destroyRequestFile)
	return req, true
}
