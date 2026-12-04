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
	"time"

	"github.com/hanse/agentctl/internal/git"
)

// The phone app's list of merged PRs: yours, in every repo, newest first.
// With auto_merge, GitHub merges the agents' PRs on its own, and the agent is
// gone from the list. This is where you find them again.

// MergedPR is one merged pull request.
type MergedPR struct {
	Repo      string    `json:"repo"` // owner/name
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	URL       string    `json:"url"`
	MergedAt  time.Time `json:"mergedAt"`
	Additions int       `json:"additions"`
	Deletions int       `json:"deletions"`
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

// mergedQuery finds your merged PRs. Search cannot sort by when a PR was
// merged, so it goes by when it was last updated, which merging also sets.
const mergedQuery = "is:pr is:merged author:@me sort:updated-desc"

// FetchMerged asks GitHub for a page of your merged PRs, after the cursor
// of the page before ("" for the first).
func FetchMerged(after string) (MergedPage, error) {
	if _, err := exec.LookPath("gh"); err != nil {
		return MergedPage{}, errors.New("gh is not installed on your Mac")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	args := []string{"api", "graphql",
		"-f", "query=query($q: String!, $n: Int!, $after: String) { search(query: $q, type: ISSUE, first: $n, after: $after) {" +
			" pageInfo { hasNextPage endCursor }" +
			" nodes { ... on PullRequest { number title url mergedAt updatedAt additions deletions repository { nameWithOwner } } } } }",
		"-f", "q=" + mergedQuery, "-F", fmt.Sprintf("n=%d", mergedPageSize)}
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
// does not ask GitHub each time.
type mergedCache struct {
	page MergedPage
	at   time.Time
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
	if after == "" {
		rm.mu.Lock()
		c := rm.merged
		rm.mu.Unlock()
		if !c.at.IsZero() && time.Since(c.at) < time.Minute {
			writeJSON(w, c.page)
			return
		}
	}
	page, err := FetchMerged(after)
	if err != nil {
		http.Error(w, "GitHub: "+err.Error(), http.StatusBadGateway)
		return
	}
	if after == "" {
		rm.mu.Lock()
		rm.merged = mergedCache{page: page, at: time.Now()}
		rm.mu.Unlock()
	}
	writeJSON(w, page)
}
