package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// enableAutoMerge turns on GitHub's auto-merge for a new PR (auto_merge =
// true), so GitHub merges it when the required checks pass. It returns the
// merge method it picked.
//
// It calls the GraphQL API, not gh pr merge --auto: gh merges at once when
// GitHub sees nothing to wait for, and right after the PR is opened the
// checks may not have started yet.
func enableAutoMerge(dir, url string) (string, error) {
	const query = `query($url: URI!) { resource(url: $url) { ... on PullRequest {
  id
  repository { autoMergeAllowed squashMergeAllowed mergeCommitAllowed rebaseMergeAllowed }
} } }`
	cmd := exec.Command("gh", "api", "graphql", "-f", "query="+query, "-f", "url="+url)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("could not read the PR: %s", ghError(err))
	}
	var res struct {
		Data struct {
			Resource struct {
				ID   string `json:"id"`
				Repo struct {
					AutoMerge bool `json:"autoMergeAllowed"`
					Squash    bool `json:"squashMergeAllowed"`
					Merge     bool `json:"mergeCommitAllowed"`
					Rebase    bool `json:"rebaseMergeAllowed"`
				} `json:"repository"`
			} `json:"resource"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &res); err != nil || res.Data.Resource.ID == "" {
		return "", errors.New("could not read the PR")
	}
	pr := res.Data.Resource
	if !pr.Repo.AutoMerge {
		return "", errors.New(`auto-merge is off for this repo. Turn on "Allow auto-merge" in its settings on GitHub`)
	}
	method := autoMergeMethod(pr.Repo.Squash, pr.Repo.Rebase)
	if method == "" {
		return "", errors.New("the repo allows only merge commits, and auto_merge never makes one. Allow squash or rebase merging in its settings")
	}

	const mutation = `mutation($id: ID!, $method: PullRequestMergeMethod!) {
  enablePullRequestAutoMerge(input: {pullRequestId: $id, mergeMethod: $method}) { clientMutationId }
}`
	cmd = exec.Command("gh", "api", "graphql", "-f", "query="+mutation, "-f", "id="+pr.ID, "-f", "method="+method)
	cmd.Dir = dir
	if _, err := cmd.Output(); err != nil {
		msg := strings.TrimSpace(strings.TrimPrefix(ghError(err), "gh:"))
		if strings.Contains(msg, "clean status") || strings.Contains(msg, "unstable status") {
			return "", errors.New("GitHub has no required checks to wait for, so it would merge the PR now. Add required status checks to the base branch (branch protection or a ruleset)")
		}
		return "", errors.New(msg)
	}
	return strings.ToLower(method), nil
}

// autoMergeMethod picks how GitHub merges: squash when the repo allows it,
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
