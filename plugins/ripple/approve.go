package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

var errAlreadyApproved = errors.New("already approved")

// Only consider branches this watcher asked Hagos to start. Look them up
// even on quiet npm rounds. Hagos' list may have no PR cache, and a job
// may have gone to a different machine.
func (r *round) approvals(ctx context.Context, apps map[string]use) {
	if r.cfg.ApproveAs == "" {
		r.st.Reviews = nil
		r.w.approvalWait = nil
		return
	}

	// Only carry forward reasons that still apply this round. A new push
	// after approval can make the same wait worth reporting again.
	previous := r.w.approvalWait
	if !r.dryRun {
		r.w.approvalWait = make(map[string]string)
	}
	reviewerToken := r.w.reviewerTokens(ctx, r.cfg)
	for _, branch := range slices.Sorted(maps.Keys(r.st.Reviews)) {
		task := r.st.Reviews[branch]
		app := apps[task.App]
		key := task.App + " " + branch
		waitf := func(format string, args ...any) {
			line := key + ": " + fmt.Sprintf(format, args...)
			if !r.dryRun {
				r.w.approvalWait[branch] = line
				if previous[branch] == line {
					return
				}
			}
			r.logf("%s", line)
		}

		if time.Since(task.Started) > 30*24*time.Hour || !task.allowed(r.cfg) {
			r.logf("%s: no approval, upgrade expired or no longer allowed by packages or repos", key)
			delete(r.st.Reviews, branch)
			continue
		}
		p, err := r.w.pull(ctx, task.GitHub, branch)
		if err != nil {
			waitf("cannot check PR: %v", err)
			continue
		}
		if p == nil {
			if time.Since(task.Started) > 24*time.Hour {
				r.logf("%s: no approval, no PR after a day", key)
				delete(r.st.Reviews, branch)
			} else {
				waitf("waiting for a PR")
			}
			continue
		}
		if p.State == "CLOSED" || p.State == "MERGED" {
			delete(r.st.Reviews, branch)
			continue
		}
		key = fmt.Sprintf("%s#%d", task.GitHub, p.Number)
		readyErr := p.ready(branch, r.cfg.ApproveAs)
		if errors.Is(readyErr, errAlreadyApproved) {
			r.skipf("%s: %v", key, readyErr)
			continue
		}

		// hagos repos reports local if it cannot load the repo config.
		// Keep checking for closure, but wait to review until it recovers.
		if app.Name != task.App {
			waitf("no approval, app missing from hagos repos")
			continue
		}
		if app.Autonomy != "automerge" {
			waitf("no approval, repo autonomy = %q (needs automerge)", app.Autonomy)
			continue
		}
		if readyErr != nil {
			waitf("no approval, %v", readyErr)
			continue
		}
		if err := r.w.checkWork(ctx, branch, task, p.HeadRefOid); err != nil {
			waitf("no approval, %v", err)
			continue
		}
		if err := r.w.checkUpgrade(ctx, app.Path, task, p.BaseRefOid, p.HeadRefOid); err != nil {
			waitf("no approval, %v", err)
			continue
		}
		if r.dryRun {
			r.logf("%s: would approve %s as %s", key, p.HeadRefOid, r.cfg.ApproveAs)
			continue
		}
		token, err := reviewerToken(task.GitHub)
		if err != nil {
			waitf("no approval, %v", err)
			continue
		}
		if err := r.w.approve(ctx, task.GitHub, branch, r.cfg.ApproveAs, token, p); err != nil {
			if !errors.Is(err, errAlreadyApproved) {
				waitf("not approved: %v", err)
			}
			continue
		}

		// A push can race the POST even with commit_id. The review is
		// already on GitHub, so warn instead of treating it as a failed POST.
		current, err := r.w.pull(ctx, task.GitHub, branch)
		switch {
		case err != nil:
			r.logf("%s: WARNING: posted approval for %s but cannot verify the PR head: %v. Check the review on GitHub", key, p.HeadRefOid, err)
		case !current.sameRevision(p):
			r.logf("%s: WARNING: the PR changed while posting approval for %s. Check the review on GitHub", key, p.HeadRefOid)
		case r.cfg.appConfig.ID != 0 && current.ReviewDecision == "REVIEW_REQUIRED":
			r.logf("%s: posted approval for %s as %s, GitHub still requires review. Check the branch rules and the App's repository permissions", key, p.HeadRefOid, r.cfg.ApproveAs)
		default:
			r.logf("%s: approved %s as %s", key, p.HeadRefOid, r.cfg.ApproveAs)
		}
		if current != nil && current.Number == p.Number && (current.State == "CLOSED" || current.State == "MERGED") {
			delete(r.st.Reviews, branch)
		}
	}
}

func (t reviewTask) allowed(c config) bool {
	if t.App == "" || !c.app(t.App) || len(t.Packages) == 0 ||
		t.GitHub == "" || githubRepo(t.GitHub) != t.GitHub {
		return false
	}
	for pkg, v := range t.Packages {
		if !npmNameRe.MatchString(pkg) || !c.follows(pkg) || !versionRe.MatchString(v) {
			return false
		}
	}
	return true
}

func (w *world) origin(ctx context.Context, dir string) string {
	out, err := w.run(ctx, dir, "", "git", "remote", "get-url", "origin")
	if err != nil {
		return ""
	}
	url := strings.TrimSpace(out)
	if !strings.HasPrefix(url, "git@github.com:") && !strings.HasPrefix(url, "https://github.com/") && !strings.HasPrefix(url, "ssh://git@github.com/") {
		return ""
	}
	return githubRepo(url)
}

// Ask the machine doing the work about its own autonomy (including -c)
// and compare its latest non-merge commit with the PR's actual head.
func (w *world) checkWork(ctx context.Context, branch string, task reviewTask, head string) error {
	out, err := w.run(ctx, "", "", hagos(), "info", task.App+"/"+branch, "-o", "json")
	if err != nil {
		return err
	}
	var info struct {
		Repo, Branch, GitHub, Autonomy string
		Task                           struct{ Labels map[string]string }
		Agent                          struct{ Status string }
		Reviewing                      bool
		ReviewWaiting                  bool `json:"review_waiting"`
		Work                           struct {
			Commits     []struct{ SHA string }
			Uncommitted int
		}
	}
	if err := json.Unmarshal([]byte(out), &info); err != nil {
		return fmt.Errorf("hagos info: %w", err)
	}

	var names []string
	for _, pkg := range slices.Sorted(maps.Keys(task.Packages)) {
		names = append(names, pkg+"@"+task.Packages[pkg])
	}
	switch {
	case info.Repo != task.App || info.Branch != branch || !strings.EqualFold(info.GitHub, task.GitHub) ||
		info.Task.Labels["plugin"] != "ripple" || info.Task.Labels["ripple"] != rippleLabel(names):
		return fmt.Errorf("the Ripple worktree does not match")
	case info.Autonomy != "automerge":
		return fmt.Errorf("worktree autonomy = %q (needs automerge)", info.Autonomy)
	case info.Reviewing || info.ReviewWaiting || info.Agent.Status == "working" || info.Agent.Status == "blocked":
		return fmt.Errorf("the agent or reviewer is not done")
	case info.Work.Uncommitted != 0 || len(info.Work.Commits) == 0 || info.Work.Commits[0].SHA != head:
		return fmt.Errorf("the worktree is dirty or its latest commit differs from the PR head")
	}
	return nil
}

const pullQuery = `query($owner: String!, $repo: String!, $branch: String!) {
  repository(owner: $owner, name: $repo) {
    defaultBranchRef { name }
    pullRequests(headRefName: $branch, first: 2) {
      nodes {
        number state viewerDidAuthor isDraft isCrossRepository headRefName headRefOid baseRefName baseRefOid
        baseRef { ` + reviewRuleFields + ` }
        reviewDecision
        commits(last: 1) { nodes { commit { oid statusCheckRollup { state contexts(first: 1) { totalCount } } } } }
        reviews(last: 100) { totalCount nodes { author { login } state commit { oid } } }
        reviewThreads(first: 100) { totalCount nodes { isResolved } }
      }
    }
  }
}`

type pull struct {
	Number                                                                  int
	State, HeadRefName, HeadRefOid, BaseRefName, BaseRefOid, ReviewDecision string
	ViewerDidAuthor, IsDraft, IsCrossRepository                             bool
	BaseRef                                                                 reviewRules
	Commits                                                                 struct {
		Nodes []struct {
			Commit struct {
				OID               string
				StatusCheckRollup struct {
					State    string
					Contexts struct{ TotalCount int }
				}
			}
		}
	}
	Reviews struct {
		TotalCount int
		Nodes      []struct {
			Author struct{ Login string }
			State  string
			Commit struct{ OID string }
		}
	}
	ReviewThreads struct {
		TotalCount int
		Nodes      []struct{ IsResolved bool }
	}
}

func (w *world) pull(ctx context.Context, gh, branch string) (*pull, error) {
	owner, repo, _ := strings.Cut(gh, "/")
	out, err := w.run(ctx, "", "", "gh", "api", "graphql", "--hostname", "github.com", "-f", "query="+pullQuery,
		"-f", "owner="+owner, "-f", "repo="+repo, "-f", "branch="+branch)
	var res struct {
		Data struct {
			Repository struct {
				DefaultBranchRef struct{ Name string }
				PullRequests     struct{ Nodes []pull }
			}
		}
		Errors []struct{ Path []any }
	}
	parseErr := json.Unmarshal([]byte(out), &res)
	if err != nil && (parseErr != nil || len(res.Errors) == 0) {
		return nil, err
	}
	if parseErr != nil {
		return nil, parseErr
	}

	r := res.Data.Repository
	// gh exits nonzero even when only the rules were unreadable. Use a
	// partial answer solely to retire a known closed or merged PR.
	if len(res.Errors) > 0 {
		for _, problem := range res.Errors {
			path := problem.Path
			if len(path) < 5 || path[0] != "repository" || path[1] != "pullRequests" ||
				path[2] != "nodes" || path[3] != float64(0) || path[4] != "baseRef" {
				if err != nil {
					return nil, err
				}
				return nil, fmt.Errorf("incomplete response from GitHub")
			}
		}
		if nodes := r.PullRequests.Nodes; len(nodes) == 1 {
			p := &nodes[0]
			if p.Number > 0 && p.HeadRefName == branch && (p.State == "CLOSED" || p.State == "MERGED") {
				return p, nil
			}
		}
		return nil, fmt.Errorf("cannot read base branch rules, check the active gh login's access to %s", gh)
	}

	if r.DefaultBranchRef.Name == "" || r.PullRequests.Nodes == nil {
		return nil, fmt.Errorf("incomplete response from GitHub")
	}
	if len(r.PullRequests.Nodes) == 0 {
		return nil, nil
	}
	p := &r.PullRequests.Nodes[0]
	if len(r.PullRequests.Nodes) != 1 || (p.State == "OPEN" && p.BaseRefName != r.DefaultBranchRef.Name) {
		return nil, fmt.Errorf("expected one PR against the default branch")
	}
	return p, nil
}

func (p *pull) ready(branch, login string) error {
	switch {
	case p.Number <= 0 || p.State != "OPEN" || p.IsDraft:
		return fmt.Errorf("not an open, ready PR")
	case !p.ViewerDidAuthor || p.IsCrossRepository || p.HeadRefName != branch:
		return fmt.Errorf("not your PR from the original branch")
	case p.ReviewDecision == "APPROVED":
		return errAlreadyApproved
	case p.ReviewDecision != "REVIEW_REQUIRED":
		return fmt.Errorf("GitHub review decision is %q", p.ReviewDecision)
	case !p.BaseRef.dismissesStale():
		return fmt.Errorf("cannot confirm that rules on %s dismiss stale approvals on push", p.BaseRefName)
	case !shaRe.MatchString(p.HeadRefOid) || !shaRe.MatchString(p.BaseRefOid) || len(p.Commits.Nodes) != 1:
		return fmt.Errorf("missing PR commits")
	}
	c := p.Commits.Nodes[0].Commit
	if c.OID != p.HeadRefOid || c.StatusCheckRollup.State != "SUCCESS" || c.StatusCheckRollup.Contexts.TotalCount == 0 {
		return fmt.Errorf("waiting for green checks on the head commit")
	}
	if p.Reviews.Nodes == nil || len(p.Reviews.Nodes) != p.Reviews.TotalCount ||
		p.ReviewThreads.Nodes == nil || len(p.ReviewThreads.Nodes) != p.ReviewThreads.TotalCount {
		return fmt.Errorf("incomplete reviews or review threads")
	}
	for _, thread := range p.ReviewThreads.Nodes {
		if !thread.IsResolved {
			return fmt.Errorf("an unresolved review thread")
		}
	}
	// GraphQL can report a bot as its slug. Also recognize the REST
	// login and avoid a second vote when migrating a same-named user.
	reviewer := strings.TrimPrefix(login, "app/")
	for _, review := range p.Reviews.Nodes {
		if review.Commit.OID == p.HeadRefOid && strings.EqualFold(strings.TrimSuffix(review.Author.Login, "[bot]"), reviewer) {
			return fmt.Errorf("%s already reviewed this commit", login)
		}
		if review.State == "CHANGES_REQUESTED" {
			return fmt.Errorf("changes requested")
		}
	}
	return nil
}

// gh can use an environment token instead of the selected login. Check
// both identities before giving the reviewer a write.
func (w *world) reviewer(ctx context.Context, login string) (string, error) {
	who := []string{"api", "user", "--hostname", "github.com", "--jq", ".login"}
	active, err := w.run(ctx, "", "", "gh", who...)
	if err != nil || strings.TrimSpace(active) == "" {
		return "", fmt.Errorf("cannot identify the active gh login on github.com")
	}
	if strings.EqualFold(strings.TrimSpace(active), login) {
		return "", fmt.Errorf("approve_as must differ from the active gh login (%s)", login)
	}

	out, err := w.run(ctx, "", "", "gh", "auth", "token", "--hostname", "github.com", "--user", login)
	token := strings.TrimSpace(out)
	if err != nil || token == "" {
		return "", fmt.Errorf("cannot get a gh token for %s", login)
	}
	actual, err := w.ghAs(ctx, token, who...)
	if err != nil || !strings.EqualFold(strings.TrimSpace(actual), login) {
		return "", fmt.Errorf("cannot verify the gh token belongs to %s", login)
	}
	return token, nil
}

func (p *pull) sameRevision(checked *pull) bool {
	return p != nil && p.Number == checked.Number && p.HeadRefName == checked.HeadRefName &&
		p.HeadRefOid == checked.HeadRefOid && p.BaseRefName == checked.BaseRefName && p.BaseRefOid == checked.BaseRefOid
}

// Recheck after inspecting the diff and pin the approval to that commit.
// GitHub's reviews also deduplicate retries after an ambiguous POST.
func (w *world) approve(ctx context.Context, gh, branch, login, token string, checked *pull) error {
	p, err := w.pull(ctx, gh, branch)
	if err != nil {
		return err
	}
	if !p.sameRevision(checked) {
		return fmt.Errorf("the PR moved since it was checked")
	}
	if err := p.ready(branch, login); err != nil {
		return err
	}
	_, err = w.ghAs(ctx, token, "api", "--hostname", "github.com", "--method", "POST",
		"repos/"+gh+"/pulls/"+strconv.Itoa(p.Number)+"/reviews", "-f", "event=APPROVE", "-f", "commit_id="+p.HeadRefOid)
	if err != nil {
		return fmt.Errorf("%s", strings.ReplaceAll(err.Error(), token, "[redacted]"))
	}
	return nil
}
