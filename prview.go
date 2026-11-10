package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"mime"
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// The phone app shows an agent's PR: its title, state and text as GitHub
// draws it. Images that are files in a private repo (agentctl upload once
// put them on an agentctl-assets branch) only load in a browser logged in
// to GitHub, so they come through the Mac instead, which fetches them with
// gh. Attachments need no help: GitHub signs their links in the text.

type phonePR struct {
	Number       int    `json:"number"`
	Title        string `json:"title"`
	URL          string `json:"url"`
	Status       string `json:"status"` // see pullRequest.status
	Draft        bool   `json:"draft,omitempty"`
	Additions    int    `json:"additions"`
	Deletions    int    `json:"deletions"`
	ChangedFiles int    `json:"changedFiles"`
	HTML         string `json:"html"` // the body, as GitHub renders it
}

const prQuery = `query($owner: String!, $name: String!, $branch: String!) {
  repository(owner: $owner, name: $name) {
    pullRequests(headRefName: $branch, first: 1, orderBy: {field: CREATED_AT, direction: DESC}) {
      nodes { number title url state isDraft reviewDecision additions deletions changedFiles bodyHTML }
    }
  }
}`

// agentRepo is the repo an agent works in, and its owner/name on GitHub.
func (rm *remote) agentRepo(pane string) (*Repo, string, error) {
	ag, ok := rm.agentFor(pane)
	if !ok {
		return nil, "", errNotFound
	}
	path := ag.Cwd
	if wss, err := rm.a.h.Workspaces(); err == nil {
		for _, w := range wss {
			if w.WorkspaceID == ag.WorkspaceID && w.Worktree != nil {
				path = w.Worktree.CheckoutPath
			}
		}
	}
	r, err := findRepo(path)
	if err != nil {
		return nil, "", err
	}
	origin, err := git(r.Checkout, "remote", "get-url", "origin")
	if err != nil {
		return nil, "", errors.New("the repo has no origin")
	}
	slug := githubSlug(origin)
	if slug == "" {
		return nil, "", errors.New("the repo is not on GitHub")
	}
	return r, slug, nil
}

var errNotFound = errors.New("that agent is gone")

func (rm *remote) handlePR(w http.ResponseWriter, r *http.Request) {
	pane := r.PathValue("pane")
	repo, slug, err := rm.agentRepo(pane)
	if errors.Is(err, errNotFound) {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if repo.Branch == "" {
		http.Error(w, "the agent is on no branch", http.StatusNotFound)
		return
	}
	owner, name, _ := strings.Cut(slug, "/")
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gh", "api", "graphql", "-f", "query="+prQuery,
		"-f", "owner="+owner, "-f", "name="+name, "-f", "branch="+repo.Branch).Output()
	if err != nil {
		http.Error(w, "could not ask GitHub for the PR: "+ghError(err), http.StatusBadGateway)
		return
	}
	var res struct {
		Data struct {
			Repository struct {
				PullRequests struct {
					Nodes []struct {
						Number         int    `json:"number"`
						Title          string `json:"title"`
						URL            string `json:"url"`
						State          string `json:"state"`
						IsDraft        bool   `json:"isDraft"`
						ReviewDecision string `json:"reviewDecision"`
						Additions      int    `json:"additions"`
						Deletions      int    `json:"deletions"`
						ChangedFiles   int    `json:"changedFiles"`
						BodyHTML       string `json:"bodyHTML"`
					} `json:"nodes"`
				} `json:"pullRequests"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		http.Error(w, "GitHub sent something odd", http.StatusBadGateway)
		return
	}
	nodes := res.Data.Repository.PullRequests.Nodes
	if len(nodes) == 0 {
		http.Error(w, "the branch has no PR", http.StatusNotFound)
		return
	}
	n := nodes[0]
	pr := pullRequest{State: n.State, ReviewDecision: n.ReviewDecision}
	writeJSON(w, phonePR{Number: n.Number, Title: n.Title, URL: n.URL, Status: pr.status(), Draft: n.IsDraft,
		Additions: n.Additions, Deletions: n.Deletions, ChangedFiles: n.ChangedFiles,
		HTML: proxyRepoFiles(n.BodyHTML, slug, "api/agents/"+url.PathEscape(pane)+"/pr/file")})
}

// ghError is the first line gh printed on stderr, or the error.
func ghError(err error) string {
	if ee := (*exec.ExitError)(nil); errors.As(err, &ee) && len(ee.Stderr) > 0 {
		line, _, _ := strings.Cut(strings.TrimSpace(string(ee.Stderr)), "\n")
		return line
	}
	return err.Error()
}

// repoFileLink is a src or href with a link to a file in a repo on GitHub:
// github.com/o/r/blob/<ref>/<path>?raw=true, .../raw/<ref>/<path>, or
// raw.githubusercontent.com/o/r/<ref>/<path>. The ref is one path segment,
// as in agentctl upload's old links, which name a commit.
var repoFileLink = regexp.MustCompile(`\b(src|href)="https://(?:github\.com/([\w.-]+/[\w.-]+)/(?:blob|raw)|raw\.githubusercontent\.com/([\w.-]+/[\w.-]+))/([^/"?#]+)/([^"?#]+)(?:\?raw=true)?"`)

// proxyRepoFiles points the links to images in repo slug at base, which
// serves them from the Mac. Other links stay as they are.
func proxyRepoFiles(body, slug, base string) string {
	return repoFileLink.ReplaceAllStringFunc(body, func(m string) string {
		g := repoFileLink.FindStringSubmatch(m)
		repo := firstNonEmpty(g[2], g[3])
		ref, path := html.UnescapeString(g[4]), html.UnescapeString(g[5])
		if !strings.EqualFold(repo, slug) || !isImage(path) {
			return m
		}
		if p, err := url.PathUnescape(path); err == nil {
			path = p
		}
		link := base + "?" + url.Values{"ref": {ref}, "path": {path}}.Encode()
		return g[1] + `="` + html.EscapeString(link) + `"`
	})
}

var commitRef = regexp.MustCompile(`^[0-9a-f]{40}$`)

// handlePRFile sends an image from the agent's repo, ?ref=&path=, as
// proxyRepoFiles links to it.
func (rm *remote) handlePRFile(w http.ResponseWriter, r *http.Request) {
	_, slug, err := rm.agentRepo(r.PathValue("pane"))
	if errors.Is(err, errNotFound) {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ref, path := r.URL.Query().Get("ref"), r.URL.Query().Get("path")
	if ref == "" || path == "" || strings.HasPrefix(path, "/") || strings.Contains("/"+path+"/", "/../") {
		http.Error(w, "send ?ref=&path=", http.StatusBadRequest)
		return
	}
	if !isImage(path) {
		http.Error(w, "only images", http.StatusUnsupportedMediaType)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	endpoint := fmt.Sprintf("repos/%s/contents/%s?%s", slug, escapePath(path), url.Values{"ref": {ref}}.Encode())
	data, err := exec.CommandContext(ctx, "gh", "api", "-H", "Accept: application/vnd.github.raw", endpoint).Output()
	if err != nil {
		http.Error(w, "could not get the file from GitHub: "+ghError(err), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", firstNonEmpty(mime.TypeByExtension(strings.ToLower(filepath.Ext(path))), "application/octet-stream"))
	// An SVG opened on its own must not run scripts as the app.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if commitRef.MatchString(ref) {
		w.Header().Set("Cache-Control", "private, max-age=604800, immutable") // a commit never changes
	}
	_, _ = w.Write(data)
}
