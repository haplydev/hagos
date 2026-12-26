package phone

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/git"
)

// The phone app's list of merged PRs: yours, in the repos this Mac knows
// (as in hagos repos), newest first. So a work Mac shows work PRs and a
// home Mac home PRs. With auto_merge, Hagos merges the agents' PRs on its
// own, and the agent is gone from the list. This is where you find them again.

// MergedPR is one merged pull request.
type MergedPR struct {
	Repo      string    `json:"repo"` // owner/name
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	URL       string    `json:"url"`
	MergedAt  time.Time `json:"mergedAt"`
	Additions int       `json:"additions"`
	Deletions int       `json:"deletions"`
	// Checkout is the repo on this Mac, as in the state's repos: where a
	// follow-up on the PR starts. It is "" when this Mac has it no more.
	Checkout string `json:"checkout,omitempty"`
}

// MergedPage is one page of merged PRs, newest merge first. Next is the
// cursor for the next page, or "" when there are no more.
type MergedPage struct {
	PRs  []MergedPR `json:"prs"`
	Next string     `json:"next,omitempty"`
	// Until is the oldest update on the page, when there are more. Search
	// sorts by update, so every PR on later pages was merged before it.
	Until time.Time `json:"until,omitzero"`
}

// mergedPageSize is how many PRs one page has.
const mergedPageSize = 30

// slugRe is a GitHub owner/name. Anything else is left out of the query,
// so a strange remote cannot add its own search words.
var slugRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// prLinkRe is the link of a PR, as a follow-up on one gets it.
var prLinkRe = regexp.MustCompile(`^https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[1-9][0-9]{0,8}$`)

// MergedQuery finds your merged PRs in the GitHub repos slugs (owner/name).
// GitHub counts a PR in any of them, and skips repos that do not exist.
// It is "" when there are no repos, as without repo: search finds your PRs
// everywhere. Search cannot sort by when a PR was merged, so it goes by when
// it was last updated, which merging also sets.
func MergedQuery(slugs []string) string {
	var repos []string
	for _, s := range slugs {
		if slugRe.MatchString(s) {
			repos = append(repos, "repo:"+s)
		}
	}
	if len(repos) == 0 {
		return ""
	}
	slices.Sort(repos)
	return "is:pr is:merged author:@me sort:updated-desc " + strings.Join(slices.Compact(repos), " ")
}

// FetchMerged asks GitHub for a page of the merged PRs query (from
// MergedQuery) finds, after the cursor of the page before ("" for the first).
func FetchMerged(query, after string) (MergedPage, error) {
	if query == "" {
		return MergedPage{PRs: []MergedPR{}}, nil // no repos on GitHub
	}
	if _, err := exec.LookPath("gh"); err != nil {
		return MergedPage{}, errors.New("gh is not installed on your Mac")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	args := []string{"api", "graphql",
		"-f", "query=query($q: String!, $n: Int!, $after: String) { search(query: $q, type: ISSUE, first: $n, after: $after) {" +
			" pageInfo { hasNextPage endCursor }" +
			" nodes { ... on PullRequest { number title url mergedAt updatedAt additions deletions repository { nameWithOwner } } } } }",
		"-f", "q=" + query, "-F", fmt.Sprintf("n=%d", mergedPageSize)}
	if after != "" {
		args = append(args, "-f", "after="+after)
	}
	out, err := exec.CommandContext(ctx, "gh", args...).Output()
	if err != nil {
		return MergedPage{}, fmt.Errorf("%s", git.GHError(err))
	}
	return ParseMerged(out)
}

// ParseMerged reads gh's answer to the search, newest merge first.
func ParseMerged(out []byte) (MergedPage, error) {
	var res struct {
		Data struct {
			Search struct {
				PageInfo struct {
					HasNextPage bool   `json:"hasNextPage"`
					EndCursor   string `json:"endCursor"`
				} `json:"pageInfo"`
				Nodes []struct {
					Number     int       `json:"number"`
					Title      string    `json:"title"`
					URL        string    `json:"url"`
					MergedAt   time.Time `json:"mergedAt"`
					UpdatedAt  time.Time `json:"updatedAt"`
					Additions  int       `json:"additions"`
					Deletions  int       `json:"deletions"`
					Repository struct {
						NameWithOwner string `json:"nameWithOwner"`
					} `json:"repository"`
				} `json:"nodes"`
			} `json:"search"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return MergedPage{}, err
	}
	page := MergedPage{PRs: []MergedPR{}}
	var oldest time.Time
	for _, n := range res.Data.Search.Nodes {
		if !n.UpdatedAt.IsZero() && (oldest.IsZero() || n.UpdatedAt.Before(oldest)) {
			oldest = n.UpdatedAt
		}
		if n.Number == 0 || n.MergedAt.IsZero() {
			continue // not a PR, or not merged after all
		}
		page.PRs = append(page.PRs, MergedPR{Repo: n.Repository.NameWithOwner, Number: n.Number, Title: n.Title,
			URL: n.URL, MergedAt: n.MergedAt, Additions: n.Additions, Deletions: n.Deletions})
	}
	slices.SortStableFunc(page.PRs, func(a, b MergedPR) int { return b.MergedAt.Compare(a.MergedAt) })
	if res.Data.Search.PageInfo.HasNextPage {
		page.Next = res.Data.Search.PageInfo.EndCursor
		page.Until = oldest
	}
	return page, nil
}

// mergedCache keeps the first page a minute, so opening the app often
// does not ask GitHub each time. query is what it was asked with, so the
// next pages ask the same, and their cursor fits.
type mergedCache struct {
	page      MergedPage
	query     string
	checkouts checkouts
	at        time.Time
}

// checkouts has the repos on this Mac, as in the state's repos, by their
// owner/name on GitHub in lower case.
type checkouts map[string]string

// newCheckouts pairs the repos in paths with their GitHub slugs. With more
// than one checkout of a repo it takes the one in the folder of the same
// name, else the first.
func newCheckouts(paths, slugs []string) checkouts {
	c := checkouts{}
	for i, slug := range slugs {
		if slug == "" {
			continue
		}
		key, name := strings.ToLower(slug), git.OwnerName(paths[i])
		if c[key] == "" || strings.EqualFold(name, slug) {
			c[key] = name
		}
	}
	return c
}

// mark sets the Checkout of each PR.
func (c checkouts) mark(prs []MergedPR) {
	for i := range prs {
		prs[i].Checkout = c[strings.ToLower(prs[i].Repo)]
	}
}

// mergedQuery is the query for the repos this Mac knows, by their origin on
// GitHub: the folder names can differ from it, and repos not on GitHub have
// no PRs. It runs git once for each repo, so only when the first page is
// not cached.
func (rm *Server) mergedQuery() (string, checkouts) {
	rm.mu.Lock()
	rm.findRepos()
	paths := slices.Clone(rm.paths)
	rm.mu.Unlock()
	slugs := make([]string, len(paths))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8) // not hundreds of gits at once
	for i, p := range paths {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			slugs[i] = git.RepoSlug(p)
		})
	}
	wg.Wait()
	return MergedQuery(slugs), newCheckouts(paths, slugs)
}

// GitHub's cursors are short base64 strings.
var mergedCursorRe = regexp.MustCompile(`^[A-Za-z0-9+/=_-]{1,200}$`)

// handleMerged is GET /api/merged?after=<cursor>: a page of your merged PRs.
func (rm *Server) handleMerged(w http.ResponseWriter, r *http.Request) {
	after := strings.TrimSpace(r.URL.Query().Get("after"))
	if after != "" && !mergedCursorRe.MatchString(after) {
		http.Error(w, "bad cursor", http.StatusBadRequest)
		return
	}
	rm.mu.Lock()
	c := rm.merged
	rm.mu.Unlock()
	if after == "" && !c.at.IsZero() && time.Since(c.at) < time.Minute {
		writeJSON(w, c.page)
		return
	}
	query, here := c.query, c.checkouts
	if after == "" || c.at.IsZero() {
		query, here = rm.mergedQuery()
	}
	page, err := FetchMerged(query, after)
	if err != nil {
		http.Error(w, "GitHub: "+err.Error(), http.StatusBadGateway)
		return
	}
	here.mark(page.PRs)
	if after == "" {
		rm.mu.Lock()
		rm.merged = mergedCache{page: page, query: query, checkouts: here, at: time.Now()}
		rm.mu.Unlock()
	}
	writeJSON(w, page)
}
