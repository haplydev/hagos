package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// What merged PRs broke (#450). The PR text of a fix names the PR that
// caused the bug ("Caused by #241"), and the merged event has its number.
// The fix and what caused it are kept as one finding. The tests, the self
// review and the reviewer all missed it, so it says more than a finding
// from before the merge.

const (
	brokePrefix    = "broke-" // starts the ID of a fault: a rule keeps only IDs
	causeFilesMax  = 30       // changed files of a cause that are kept
	brokeGroupText = 1000     // runes of a fix's text the model gets
)

// cause is a PR that broke something.
type cause struct {
	PR      int       `json:"pr"`
	Title   string    `json:"title"`
	Files   []string  `json:"files,omitempty"`         // at most causeFilesMax
	Changed int       `json:"changed_files,omitempty"` // how many files it changed in all
	Branch  string    `json:"branch,omitempty"`
	Created time.Time `json:"created,omitzero"`
}

// pullRequest is a PR as GitHub's GraphQL API gives it (the fields we use).
type pullRequest struct {
	Number       int       `json:"number"`
	Title        string    `json:"title"`
	Body         string    `json:"body"`
	URL          string    `json:"url"`
	HeadRefName  string    `json:"headRefName"`
	CreatedAt    time.Time `json:"createdAt"`
	ChangedFiles int       `json:"changedFiles"`
	Association  string    `json:"authorAssociation"` // as comment.Association
	Author       struct {
		Type  string `json:"__typename"` // User, Bot, ...
		Login string `json:"login"`      // a bot's has no [bot] here
	} `json:"author"`
	Files struct {
		Nodes []struct {
			Path string `json:"path"`
		} `json:"nodes"`
	} `json:"files"`
}

// lastingErrors are the errors GitHub gives again when asked again: a number
// that is no PR (an issue, a typo), or a login that may not read it.
var lastingErrors = []string{"NOT_FOUND", "FORBIDDEN", "INSUFFICIENT_SCOPES"}

// trustedAuthor tells if the text of pr may go to the weekly agent, as for
// comments: it edits AGENTS.md with it, and on a public repo anyone can send
// a fix. The text of an update bot's PR is most often release notes, which
// people outside the repo wrote.
func (pr pullRequest) trustedAuthor() bool {
	if pr.Author.Type == "Bot" {
		return !slices.Contains(notReviewers, strings.ToLower(pr.Author.Login)+"[bot]")
	}
	return slices.Contains(trusted, pr.Association)
}

// pulls reads PRs of repo (owner/name) in one call. A PR GitHub will not
// give (lastingErrors) is not in prs, and missing says why: an error makes
// Hagos hold the plugin's next events and try again, which would not help.
func (w *world) pulls(ctx context.Context, repo string, numbers []int) (prs map[int]pullRequest, missing string, err error) {
	owner, name, _ := strings.Cut(repo, "/")
	if !ghRepo.MatchString(repo) {
		return nil, "", fmt.Errorf("no GitHub repo: %q", repo)
	}

	var q strings.Builder
	q.WriteString("query($owner:String!,$name:String!){repository(owner:$owner,name:$name){")
	for i, n := range numbers {
		fmt.Fprintf(&q, "p%d:pullRequest(number:%d){number title body url headRefName createdAt changedFiles authorAssociation author{__typename login} files(first:%d){nodes{path}}} ", i, n, causeFilesMax)
	}
	q.WriteString("}}")

	// gh prints the answer and fails when one of the numbers is no PR, so
	// the answer is read first.
	out, runErr := w.run(ctx, "", "", "gh", "api", "graphql", "-f", "query="+q.String(), "-f", "owner="+owner, "-f", "name="+name)
	var answer struct {
		Data struct {
			Repository map[string]*pullRequest `json:"repository"`
		} `json:"data"`
		Errors []struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal([]byte(out), &answer); err != nil {
		if runErr != nil {
			return nil, "", runErr
		}
		return nil, "", fmt.Errorf("gh api graphql: %w", err)
	}
	var why []string
	for _, e := range answer.Errors {
		if !slices.Contains(lastingErrors, e.Type) {
			return nil, "", fmt.Errorf("gh api graphql: %s", e.Message)
		}
		why = append(why, oneLine(printable(e.Message)))
	}
	if runErr != nil && len(why) == 0 {
		return nil, "", runErr
	}

	prs = map[int]pullRequest{}
	for _, pr := range answer.Data.Repository {
		if pr != nil {
			prs[pr.Number] = *pr
		}
	}
	return prs, strings.Join(why, " "), nil
}

// brokeFindings is the fault the merged PR of ev fixed, with the PRs that
// caused it: one finding, or none when the PR text names no PR.
func brokeFindings(ctx context.Context, w *world, ev event, log io.Writer) ([]finding, error) {
	if len(ev.PR.CausedBy) == 0 {
		return nil, nil
	}
	prs, missing, err := w.pulls(ctx, ev.Repo, append([]int{ev.PR.Number}, ev.PR.CausedBy...))
	if err != nil {
		return nil, err
	}

	var causes []cause
	for _, n := range ev.PR.CausedBy {
		pr, ok := prs[n]
		if !ok || n == ev.PR.Number {
			continue
		}
		c := cause{PR: n, Title: truncate(oneLine(printable(pr.Title)), titleMax), Changed: pr.ChangedFiles, Branch: pr.HeadRefName, Created: pr.CreatedAt}
		for _, f := range pr.Files.Nodes {
			c.Files = append(c.Files, oneLine(printable(f.Path)))
		}
		causes = append(causes, c)
	}
	fix, ok := prs[ev.PR.Number]
	if !ok || len(causes) == 0 {
		fmt.Fprintf(log, "%s: what #%d fixed is not kept: %s\n", ev.Repo, ev.PR.Number, firstNonEmpty(missing, "GitHub gave no PR that caused it"))
		return nil, nil
	}

	if !fix.trustedAuthor() {
		fmt.Fprintf(log, "%s: what #%d fixed is not kept: its author (%s) does not work on the repo, or is a bot for builds, deploys and updates\n",
			ev.Repo, ev.PR.Number, oneLine(printable(fix.Author.Login)))
		return nil, nil
	}

	// The newest cause first: of the PRs that caused it, a rule had the
	// best chance to stop that one.
	slices.SortStableFunc(causes, func(a, b cause) int { return b.Created.Compare(a.Created) })
	return []finding{{
		ID: brokePrefix + hash("broke", ev.Repo, fmt.Sprint(fix.Number))[:16], At: time.Now(), Kind: kindBroke,
		From: fromFix, Branch: causes[0].Branch, Start: causes[0].Created, PR: fix.Number, URL: fix.URL,
		Title: fix.Title, Body: fix.Body, Causes: causes,
	}}, nil
}

// causedBy is "#241" or "#241, #250".
func (f finding) causedBy() string {
	var nums []string
	for _, c := range f.Causes {
		nums = append(nums, fmt.Sprintf("#%d", c.PR))
	}
	return strings.Join(nums, ", ")
}

// countBroke is how many of a rule's findings are faults.
func countBroke(ids []string) int {
	n := 0
	for _, id := range ids {
		if strings.HasPrefix(id, brokePrefix) {
			n++
		}
	}
	return n
}
