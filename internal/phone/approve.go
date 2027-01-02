package phone

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/githubreview"
)

// GET offers approval to the hub owner for this revision. POST must give
// back the same PR, commit, target branch and reviewer. Neither the phone
// nor an agent machine chooses the credentials or the GitHub endpoint.
type approval struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Head   string `json:"head"`
	Base   string `json:"base"`
	Login  string `json:"login"`
}

type approvalRepo struct {
	name, slug, branch string
}

func (rm *Server) approvalRepo(pane string) (approvalRepo, error) {
	_, machine := fleet.SplitAt(pane)
	if machine == "" {
		repo, slug, err := rm.agentRepo(pane)
		if err != nil {
			return approvalRepo{}, err
		}
		return approvalRepo{repo.Name, slug, repo.Branch}, nil
	}

	// A node can name a checkout and branch. Resolve the origin on the
	// hub and read the PR from GitHub here, even for a remote agent.
	m, ok := rm.remoteMachine(machine)
	if !ok {
		return approvalRepo{}, fmt.Errorf("%s is offline", machine)
	}
	agents, _, err := remoteAgentsOf(m)
	if err != nil {
		return approvalRepo{}, fmt.Errorf("cannot check the agent on %s", machine)
	}
	for _, a := range agents {
		if a.Pane == pane {
			path, ok := rm.repoPath(a.Repo)
			if !ok {
				return approvalRepo{}, errors.New("the hub has no checkout for this repo")
			}
			return approvalRepo{filepath.Base(path), git.RepoSlug(path), a.Branch}, nil
		}
	}
	return approvalRepo{}, errNotFound
}

var botLogin = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)

// Only the hub's own [plugins.bot] login, within the plugin's repo list.
// Reload on confirmation so turning it off also stops an open page.
func approvalBot() (string, []string) {
	cfg, err := config.Load(nil)
	if err != nil {
		return "", nil
	}
	table := cfg.Plugins["bot"]
	if on, set := table["on"]; set && on != true {
		return "", nil
	}
	var bot struct {
		Login string
		Repos []string
	}
	data, err := json.Marshal(table)
	if err != nil || json.Unmarshal(data, &bot) != nil {
		return "", nil
	}
	login := strings.TrimPrefix(strings.TrimSpace(bot.Login), "@")
	if !botLogin.MatchString(login) {
		return "", nil
	}
	return login, bot.Repos
}

func (repo approvalRepo) allowed(repos []string) bool {
	owner, name, _ := strings.Cut(repo.slug, "/")
	if repo.branch == "" || !slugRe.MatchString(repo.slug) || !botLogin.MatchString(owner) || name == "." || strings.Contains(name, "..") {
		return false
	}
	return len(repos) == 0 || slices.ContainsFunc(repos, func(name string) bool {
		name = strings.TrimSpace(name)
		return name == repo.name || strings.EqualFold(name, repo.slug)
	})
}

const approvalQuery = `query($owner: String!, $repo: String!, $branch: String!, $login: String!) {
  repository(owner: $owner, name: $repo) {
    nameWithOwner
    pullRequests(headRefName: $branch, first: 1, orderBy: {field: CREATED_AT, direction: DESC}) {
      nodes {
        number state viewerDidAuthor isDraft isCrossRepository headRefName headRefOid baseRefName reviewDecision
        reviews(author: $login, last: 100) { totalCount nodes { state commit { oid } } }
      }
    }
  }
}`

type approvalPull struct {
	Number                                                      int
	State, HeadRefName, HeadRefOid, BaseRefName, ReviewDecision string
	ViewerDidAuthor                                             bool
	IsDraft, IsCrossRepository                                  *bool
	Reviews                                                     struct {
		TotalCount int
		Nodes      []struct {
			State  string
			Commit struct{ OID string }
		}
	}
}

func (repo approvalRepo) pull(ctx context.Context, login string) (approvalPull, error) {
	owner, name, _ := strings.Cut(repo.slug, "/")
	out, err := approvalGH(ctx, "", "api", "graphql", "--hostname", "github.com", "-f", "query="+approvalQuery,
		"-f", "owner="+owner, "-f", "repo="+name, "-f", "branch="+repo.branch, "-f", "login="+login)
	var res struct {
		Data struct {
			Repository struct {
				NameWithOwner string
				PullRequests  struct{ Nodes []approvalPull }
			}
		}
		Errors []json.RawMessage
	}
	if err != nil || json.Unmarshal([]byte(out), &res) != nil || len(res.Errors) != 0 {
		return approvalPull{}, errors.New("could not check the PR on GitHub with the hub's gh login")
	}
	r := res.Data.Repository
	if !strings.EqualFold(r.NameWithOwner, repo.slug) || len(r.PullRequests.Nodes) != 1 {
		return approvalPull{}, ErrNoPR
	}
	p := r.PullRequests.Nodes[0]
	if p.Number <= 0 || p.HeadRefName != repo.branch || !commitRef.MatchString(p.HeadRefOid) || p.BaseRefName == "" ||
		p.IsDraft == nil || p.IsCrossRepository == nil || p.Reviews.Nodes == nil || len(p.Reviews.Nodes) != p.Reviews.TotalCount {
		return approvalPull{}, errors.New("cannot confirm the PR and its reviews on GitHub")
	}
	return p, nil
}

// Even a dismissed review should not silently turn into a second vote.
func (p approvalPull) review() string {
	for _, review := range slices.Backward(p.Reviews.Nodes) {
		if review.Commit.OID == p.HeadRefOid {
			return config.FirstNonEmpty(review.State, "UNKNOWN")
		}
	}
	return ""
}

func approvalGH(ctx context.Context, token string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", args...)
	cmd.WaitDelay = time.Second
	cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1")
	if token != "" {
		cmd.Env = append(cmd.Env, "GH_TOKEN="+token)
	}
	// Never forward stderr from a credential lookup or write.
	out, err := cmd.Output()
	return string(out), err
}

func (rm *Server) handleApprove(w http.ResponseWriter, r *http.Request) {
	post := r.Method == http.MethodPost
	var seen approval
	if post {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		dec.DisallowUnknownFields()
		if dec.Decode(&seen) != nil || dec.Decode(&struct{}{}) != io.EOF || !commitRef.MatchString(seen.Head) ||
			seen.Number <= 0 || !slugRe.MatchString(seen.Repo) || seen.Base == "" || !botLogin.MatchString(seen.Login) {
			http.Error(w, "send the approval shown on the PR page", http.StatusBadRequest)
			return
		}
	}

	unavailable := func(reason string) {
		if post {
			http.Error(w, reason, http.StatusConflict)
		} else {
			writeJSON(w, nil)
		}
	}
	login, repos := approvalBot()
	if login == "" || post && login != seen.Login {
		unavailable("Check the bot login and [plugins.bot] on the hub, then reopen the PR.")
		return
	}
	repo, err := rm.approvalRepo(r.PathValue("pane"))
	if err != nil {
		mergeError(w, err)
		return
	}
	if !repo.allowed(repos) || post && repo.slug != seen.Repo {
		unavailable("The bot cannot approve in this repo. Check the agent and [plugins.bot] repos on the hub.")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), time.Minute)
	defer cancel()
	gh := githubreview.GH(approvalGH)
	var token string
	if post {
		lock, err := githubreview.Lock(filepath.Join(config.StateDir(), "plugins"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		defer lock.Close()

		token, err = gh.UserToken(ctx, login)
		if err != nil {
			http.Error(w, err.Error()+". Check the bot's gh login on the hub.", http.StatusBadGateway)
			return
		}
	}

	p, err := repo.pull(ctx, login)
	if err != nil {
		mergeError(w, err)
		return
	}
	current := approval{repo.slug, p.Number, p.HeadRefOid, p.BaseRefName, login}
	if post && seen != current {
		unavailable("The PR changed since you looked. Review it again before approving.")
		return
	}
	if p.State != "OPEN" || *p.IsDraft || !p.ViewerDidAuthor || *p.IsCrossRepository || p.ReviewDecision != "REVIEW_REQUIRED" {
		unavailable("Only your open, ready PRs in the same repo that need approval qualify.")
		return
	}
	if p.review() != "" {
		unavailable(login + " already reviewed this commit. Check the remaining requirements on GitHub.")
		return
	}
	if !post {
		writeJSON(w, current)
		return
	}

	// gh can fail after GitHub accepted the review. Check before telling
	// the owner what happened, and never retry the POST ourselves.
	postErr := gh.Approve(ctx, token, repo.slug, p.Number, p.HeadRefOid)
	after, checkErr := repo.pull(ctx, login)
	same := checkErr == nil && after.Number == p.Number && after.HeadRefOid == p.HeadRefOid && after.BaseRefName == p.BaseRefName
	message := fmt.Sprintf("Approved #%d as %s.", p.Number, login)
	switch {
	case postErr != nil && (!same || after.review() != "APPROVED"):
		http.Error(w, "Could not confirm approval. Check the review on GitHub and the bot's access before trying again.", http.StatusBadGateway)
		return
	case !same:
		message = "Approval posted, but the PR changed or could not be checked. Check the review on GitHub."
	case after.review() != "APPROVED":
		message = "Approval submitted. Check the review on GitHub."
	case after.ReviewDecision == "REVIEW_REQUIRED":
		message = "Approval posted. GitHub still requires review."
	}
	writeJSON(w, map[string]string{"message": message})
}
