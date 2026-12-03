package phone

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/hanse/agentctl/internal/git"
)

// The phone app's list of a repo's open GitHub issues, so you can start an
// agent on one with a tap. The agent gets "#<number>", as if you typed it.

// issueLimit is how many open issues the list asks gh for.
const issueLimit = 100

// Issue is one open issue. Pane and Agent name the agent that works
// on it, when there is one.
type Issue struct {
	Number    int          `json:"number"`
	Title     string       `json:"title"`
	URL       string       `json:"url"`
	Author    string       `json:"author,omitempty"`
	Assignees []string     `json:"assignees,omitempty"`
	Labels    []IssueLabel `json:"labels,omitempty"`
	UpdatedAt time.Time    `json:"updatedAt"`
	Pane      string       `json:"pane,omitempty"`
	Agent     string       `json:"agent,omitempty"`
}

// IssueLabel is a GitHub label on an issue.
type IssueLabel struct {
	Name  string `json:"name"`
	Color string `json:"color,omitempty"` // 6 hex digits, or "" when GitHub sent something else
}

// IssuePage is what GET /api/issues answers. More is true when the repo
// has more open issues than the list shows.
type IssuePage struct {
	Repo   string  `json:"repo"`   // owner/name, as the phone knows it
	GitHub string  `json:"github"` // owner/name on GitHub
	Issues []Issue `json:"issues"`
	More   bool    `json:"more,omitempty"`
}

var (
	hexColor   = regexp.MustCompile(`^[0-9a-fA-F]{6}$`)
	digitsOnly = regexp.MustCompile(`^#?[0-9]+$`)
)

// FetchIssues asks gh for the open issues of the repo checked out in dir.
// gh finds the GitHub repo from the checkout's remotes, the same way the
// agent's gh issue view will.
func FetchIssues(dir string) ([]Issue, error) {
	if _, err := exec.LookPath("gh"); err != nil {
		return nil, errors.New("gh is not installed on your Mac")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", "issue", "list", "--state", "open", "--limit", fmt.Sprint(issueLimit+1),
		"--json", "number,title,url,author,assignees,labels,updatedAt")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%s", git.GHError(err))
	}
	return ParseIssues(out)
}

// ParseIssues reads gh issue list's JSON.
func ParseIssues(out []byte) ([]Issue, error) {
	var raw []struct {
		Number int    `json:"number"`
		Title  string `json:"title"`
		URL    string `json:"url"`
		Author struct {
			Login string `json:"login"`
		} `json:"author"`
		Assignees []struct {
			Login string `json:"login"`
		} `json:"assignees"`
		Labels []struct {
			Name  string `json:"name"`
			Color string `json:"color"`
		} `json:"labels"`
		UpdatedAt time.Time `json:"updatedAt"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("could not read gh's answer: %w", err)
	}
	issues := []Issue{}
	for _, r := range raw {
		if r.Number <= 0 {
			continue
		}
		is := Issue{Number: r.Number, Title: r.Title, URL: r.URL, Author: r.Author.Login, UpdatedAt: r.UpdatedAt}
		if !strings.HasPrefix(is.URL, "https://") {
			is.URL = "" // it goes into a link on the phone
		}
		for _, a := range r.Assignees {
			is.Assignees = append(is.Assignees, a.Login)
		}
		for _, l := range r.Labels {
			c := l.Color
			if !hexColor.MatchString(c) {
				c = "" // it goes into a style on the phone
			}
			is.Labels = append(is.Labels, IssueLabel{Name: l.Name, Color: strings.ToLower(c)})
		}
		issues = append(issues, is)
	}
	return issues, nil
}

// IssueSlug is owner/name of the GitHub repo an issue link points to, or "".
func IssueSlug(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host != "github.com" {
		return ""
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) >= 4 && parts[2] == "issues" && digitsOnly.MatchString(parts[3]) {
		return parts[0] + "/" + parts[1]
	}
	return ""
}

// MarkIssueAgents names, on each issue, the agent that was started on it.
// An agent counts when its task is "#<n>" in the same repo, or
// "<owner>/<name>#<n>" for the issue's GitHub repo, in any repo.
func MarkIssueAgents(repo string, issues []Issue, agents []Agent) {
	for i := range issues {
		is := &issues[i]
		slug := IssueSlug(is.URL)
		for _, a := range agents {
			if a.Issue == "" || a.Main {
				continue
			}
			other, num, ok := strings.Cut(a.Issue, "#")
			if !ok || num != fmt.Sprint(is.Number) {
				continue
			}
			if (other == "" && a.Repo == repo) || (other != "" && slug != "" && strings.EqualFold(other, slug)) {
				is.Pane, is.Agent = a.Pane, a.Name
				break
			}
		}
	}
}

// handleIssues is GET /api/issues?repo=<owner/name>: the repo's open
// GitHub issues, newest first, each with the agent that works on it.
// It is only asked when you open the list, so there is no cache.
func (rm *Server) handleIssues(w http.ResponseWriter, r *http.Request) {
	repo := strings.TrimSpace(r.URL.Query().Get("repo"))
	if repo == "" {
		http.Error(w, "say which repo: ?repo=owner/name", http.StatusBadRequest)
		return
	}
	dir, ok := rm.repoPath(repo)
	if !ok {
		http.Error(w, fmt.Sprintf("no repo %q on this Mac", repo), http.StatusNotFound)
		return
	}
	issues, err := FetchIssues(dir)
	if err != nil {
		http.Error(w, "GitHub: "+err.Error(), http.StatusBadGateway)
		return
	}
	page := IssuePage{Repo: repo, Issues: issues}
	if len(page.Issues) > issueLimit {
		page.Issues, page.More = page.Issues[:issueLimit], true
	}
	if len(page.Issues) > 0 {
		page.GitHub = IssueSlug(page.Issues[0].URL)
	}
	if page.GitHub == "" {
		page.GitHub = git.RepoSlug(dir)
	}
	// Without the agents the list still helps; it only cannot point to them.
	if agents, err := rm.agents(); err == nil {
		MarkIssueAgents(repo, page.Issues, agents)
	}
	writeJSON(w, page)
}
