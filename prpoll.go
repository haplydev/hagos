package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/git"
)

// The watch needs the newest PR of a branch for events, auto gc, PR
// feedback, loops and the phone. Only this summary is shared. A command
// like ship still asks gh itself, as do checks and comments on an open PR.
type prKey struct {
	slug, branch string
}

type ghPR struct {
	Number         int      `json:"number"`
	State          string   `json:"state"`
	URL            string   `json:"url"`
	Title          string   `json:"title"`
	BaseRefName    string   `json:"baseRefName"`
	HeadOid        string   `json:"headRefOid"`
	ReviewDecision string   `json:"reviewDecision"`
	FromFork       bool     `json:"isCrossRepository"`
	Author         ghAuthor `json:"author"`
	MergeCommit    struct {
		OID string `json:"oid"`
	} `json:"mergeCommit"`
}

func (pr ghPR) summary() *pullRequest {
	if pr.Number == 0 {
		return nil
	}
	return &pullRequest{
		Number: pr.Number, State: pr.State, URL: pr.URL, HeadOid: pr.HeadOid,
		ReviewDecision: pr.ReviewDecision,
		Author:         prAuthor{Login: pr.Author.Login, IsBot: pr.Author.Typename == "Bot"},
	}
}

type prAnswer struct {
	at  time.Time // when the request started, also for a deploy waiting on it
	pr  ghPR      // Number 0 without an error means there was no PR
	err error
}

type prPoller struct {
	sidebar bool       // gh pr view, which prefers an open PR
	refresh sync.Mutex // only one batch at a time, even when events and feedback tick together
	mu      sync.Mutex
	cache   map[prKey]prAnswer
	limit   prAnswer // the last rate limit from a batch or feedback fetch
}

// Stop the rest of a round too, even if more branches arrive or a
// deploy asks for an immediate refresh. Don't block interactive commands.
func (p *prPoller) noteRateLimit(err error) {
	if p == nil || err == nil {
		return
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "rate limit") || strings.Contains(msg, "http 429") {
		p.mu.Lock()
		p.limit = prAnswer{at: time.Now(), err: err}
		p.mu.Unlock()
	}
}

func (p *prPoller) paused() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return time.Since(p.limit.at) < prLookEvery
}

// look asks about all due branches together, even from different repos.
// Keep errors for a minute too: on a failure, don't retry every watch tick
// or fall back to a separate gh call for each branch.
func (p *prPoller) look(keys []prKey, force map[string]bool) map[prKey]prAnswer {
	p.refresh.Lock()
	defer p.refresh.Unlock()

	p.mu.Lock()
	if p.cache == nil {
		p.cache = map[prKey]prAnswer{}
	}
	maps.DeleteFunc(p.cache, func(_ prKey, a prAnswer) bool { return time.Since(a.at) >= prLookEvery })
	out := map[prKey]prAnswer{}
	var due []prKey
	for _, k := range keys {
		if _, dup := out[k]; dup {
			continue
		}
		a, ok := p.cache[k]
		if !ok || force[k.slug] {
			due = append(due, k)
		}
		out[k] = a
	}
	p.mu.Unlock()

	for chunk := range slices.Chunk(due, 50) {
		p.mu.Lock()
		if time.Since(p.limit.at) < prLookEvery {
			for _, k := range chunk {
				out[k] = p.limit
			}
			p.mu.Unlock()
			continue
		}
		p.mu.Unlock()

		start := time.Now()
		found, err := lookupPRs(chunk, p.sidebar)
		p.noteRateLimit(err)
		p.mu.Lock()
		for _, k := range chunk {
			pr, ok := found[k]
			a := prAnswer{at: start, pr: pr}
			if !ok {
				a.err = err
				if a.err == nil {
					a.err = errors.New("incomplete GitHub reply")
				}
			}
			p.cache[k], out[k] = a, a
		}
		p.mu.Unlock()
	}
	return out
}

// Only substitute an origin lookup for gh pr list when the checkout
// unambiguously uses that repo. Let gh resolve forks and overrides itself.
func pollKey(dir, branch string) prKey {
	if os.Getenv("GH_REPO") != "" || os.Getenv("GH_HOST") != "" || branch == "" {
		return prKey{}
	}
	remotes, err := git.RunCtx(dir, "remote", "-v")
	if err != nil {
		return prKey{}
	}
	var slug string
	for line := range strings.SplitSeq(remotes, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] != "origin" {
			return prKey{}
		}
		s := git.GitHubSlug(fields[1])
		if s == "" || (slug != "" && s != slug) {
			return prKey{}
		}
		slug = s
	}
	if resolved, err := git.RunCtx(dir, "config", "--get", "remote.origin.gh-resolved"); err == nil && resolved != "base" {
		return prKey{}
	}
	return prKey{slug, branch}
}

// The phone and loops ask about one branch at a time. Use a recent
// answer when available, without waiting for a batch in progress.
func (a *app) watchPR(dir, branch string) *pullRequest {
	if p := a.prs; p != nil {
		k := pollKey(dir, branch)
		p.mu.Lock()
		ans, ok := p.cache[k]
		p.mu.Unlock()
		if ok && time.Since(ans.at) < prLookEvery {
			return ans.pr.summary()
		}
		if k.slug != "" && p.paused() {
			return nil
		}
	}
	return findPR(dir, branch)
}

// Each alias stands for one repo and branch. Keep all names in
// variables, including branch names supplied by a different machine.
var lookupPRs = func(keys []prKey, sidebar bool) (map[prKey]ghPR, error) {
	const latest = `pullRequests(headRefName:$h%[1]d, first:1, orderBy:{field:CREATED_AT, direction:DESC}) {
		nodes { number state url title baseRefName mergeCommit { oid } headRefOid reviewDecision author { login __typename } }
	}`
	const view = `defaultBranchRef { name }
	pullRequests(headRefName:$h%[1]d, first:30, orderBy:{field:CREATED_AT, direction:DESC}) {
		nodes { number state url reviewDecision isCrossRepository }
	}`
	pulls := latest
	if sidebar {
		pulls = view
	}

	var vars, fields []string
	args := []string{"api", "graphql"}
	for i, k := range keys {
		owner, repo, _ := strings.Cut(k.slug, "/")
		vars = append(vars, fmt.Sprintf("$o%[1]d: String!, $r%[1]d: String!, $h%[1]d: String!", i))
		fields = append(fields, fmt.Sprintf("b%[1]d: repository(owner:$o%[1]d, name:$r%[1]d) { "+pulls+" }", i))
		args = append(args, "-f", fmt.Sprintf("o%d=%s", i, owner), "-f", fmt.Sprintf("r%d=%s", i, repo), "-f", fmt.Sprintf("h%d=%s", i, k.branch))
	}
	args = append(args, "-f", "query=query("+strings.Join(vars, ", ")+") { "+strings.Join(fields, " ")+" }")
	data, err := ghOutput("", args...)
	return decodePRs(keys, sidebar, data, err)
}

// gh exits non-zero also for partial GraphQL replies (e.g. one private
// repo it cannot see). Use only complete answers for unaffected aliases.
func decodePRs(keys []prKey, sidebar bool, data []byte, runErr error) (map[prKey]ghPR, error) {
	var resp struct {
		Data map[string]struct {
			Default struct {
				Name string `json:"name"`
			} `json:"defaultBranchRef"`
			Pulls struct {
				Nodes []ghPR `json:"nodes"`
			} `json:"pullRequests"`
		} `json:"data"`
		Errors []struct {
			Type    string `json:"type"`
			Path    []any  `json:"path"`
			Message string `json:"message"`
		} `json:"errors"`
	}

	err := json.Unmarshal(data, &resp)
	if runErr != nil && (err != nil || len(resp.Errors) == 0) {
		return nil, errors.New(git.GHError(runErr))
	}
	if err != nil {
		return nil, err
	}
	for _, e := range resp.Errors {
		if e.Type == "RATE_LIMITED" {
			return nil, fmt.Errorf("GitHub rate limit: %s", e.Message)
		}
		err = errors.New(e.Message)
		if len(e.Path) == 0 {
			return nil, err
		}
		alias, ok := e.Path[0].(string)
		if !ok {
			return nil, err
		}
		delete(resp.Data, alias)
	}

	found := map[prKey]ghPR{}
	for i, k := range keys {
		repo := resp.Data[fmt.Sprintf("b%d", i)]
		nodes := repo.Pulls.Nodes
		if nodes == nil || (!sidebar && len(nodes) > 1) {
			continue
		}
		if slices.ContainsFunc(nodes, func(pr ghPR) bool {
			return pr.Number <= 0 || pr.URL == "" || (pr.State != "OPEN" && pr.State != "CLOSED" && pr.State != "MERGED")
		}) {
			continue
		}
		var pr ghPR
		for _, n := range nodes {
			// As gh pr view: prefer an open PR, ignore forks with
			// the same branch name and hide ended PRs on main.
			if sidebar && (n.FromFork || (k.branch == repo.Default.Name && n.State != "OPEN")) {
				continue
			}
			if pr.Number == 0 || n.State == "OPEN" {
				pr = n
			}
			if pr.State == "OPEN" {
				break
			}
		}
		found[k] = pr
	}
	return found, err
}
