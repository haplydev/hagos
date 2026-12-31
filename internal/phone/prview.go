package phone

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

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

// The phone app shows an agent's PR: its title, state and text as GitHub
// draws it. Images that are files in a private repo (hagos upload once
// put them on an hagos-assets branch) only load in a browser logged in
// to GitHub, so they come through the Mac instead, which fetches them with
// gh. Attachments need no help: GitHub signs their links in the text.

// PR is the JSON payload returned by GET /api/agents/{pane}/pr.
type PR struct {
	Number       int    `json:"number"`
	Title        string `json:"title"`
	Head         string `json:"head"`
	URL          string `json:"url"`
	Status       string `json:"status"` // see PRStatus
	Draft        bool   `json:"draft,omitempty"`
	Additions    int    `json:"additions"`
	Deletions    int    `json:"deletions"`
	ChangedFiles int    `json:"changedFiles"`
	HTML         string `json:"html"` // the body, as GitHub renders it
}

// PRStatus reduces a PR's GitHub state and review decision to one word:
// approved, waiting, changes, open, merged, or closed.
func PRStatus(state, reviewDecision string) string {
	switch {
	case state == "MERGED":
		return "merged"
	case state == "CLOSED":
		return "closed"
	case reviewDecision == "APPROVED":
		return "approved"
	case reviewDecision == "REVIEW_REQUIRED":
		return "waiting"
	case reviewDecision == "CHANGES_REQUESTED":
		return "changes"
	}
	return "open"
}

const prQuery = `query($owner: String!, $name: String!, $branch: String!) {
  repository(owner: $owner, name: $name) {
    pullRequests(headRefName: $branch, first: 1, orderBy: {field: CREATED_AT, direction: DESC}) {
      nodes { number title headRefOid url state isDraft reviewDecision additions deletions changedFiles bodyHTML }
    }
  }
}`

// agentRepo is the repo an agent works in, and its owner/name on GitHub.
func (rm *Server) agentRepo(pane string) (*git.Repo, string, error) {
	ag, ok := rm.agentFor(pane)
	if !ok {
		return nil, "", errNotFound
	}
	r, err := rm.checkoutOf(ag)
	if err != nil {
		return nil, "", err
	}
	origin, err := git.RunCtx(r.Checkout, "remote", "get-url", "origin")
	if err != nil {
		return nil, "", errors.New("the repo has no origin")
	}
	slug := git.GitHubSlug(origin)
	if slug == "" {
		return nil, "", errors.New("the repo is not on GitHub")
	}
	return r, slug, nil
}

// checkoutOf is the checkout ag works in: its workspace's worktree, else the
// repo its folder is in.
func (rm *Server) checkoutOf(ag mux.Agent) (*git.Repo, error) {
	path := ag.Cwd
	if wss, err := rm.deps.Mux.Workspaces(); err == nil {
		for _, w := range wss {
			if w.WorkspaceID == ag.WorkspaceID && w.Worktree != nil {
				path = w.Worktree.CheckoutPath
			}
		}
	}
	return git.Find(path)
}

var errNotFound = errors.New("that agent is gone")

func (rm *Server) handlePR(w http.ResponseWriter, r *http.Request) {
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
		http.Error(w, "could not ask GitHub for the PR: "+git.GHError(err), http.StatusBadGateway)
		return
	}
	var res struct {
		Data struct {
			Repository struct {
				PullRequests struct {
					Nodes []struct {
						Number         int    `json:"number"`
						Title          string `json:"title"`
						HeadRefOid     string `json:"headRefOid"`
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
	writeJSON(w, PR{Number: n.Number, Title: n.Title, Head: n.HeadRefOid, URL: n.URL, Status: PRStatus(n.State, n.ReviewDecision), Draft: n.IsDraft,
		Additions: n.Additions, Deletions: n.Deletions, ChangedFiles: n.ChangedFiles,
		HTML: ProxyRepoFiles(n.BodyHTML, slug, "api/agents/"+url.PathEscape(pane)+"/pr/file")})
}

// repoFile is a link to a file in a repo on GitHub:
// github.com/o/r/blob/<ref>/<path>?raw=true, .../raw/<ref>/<path>, or
// raw.githubusercontent.com/o/r/<ref>/<path>. The ref is one path segment,
// as in hagos upload's old links, which name a commit.
const repoFile = `https://(?:github\.com/([\w.-]+/[\w.-]+)/(?:blob|raw)|raw\.githubusercontent\.com/([\w.-]+/[\w.-]+))/([^/"?#]+)/([^"?#]+)(?:\?raw=true)?`

var (
	repoFileLink = regexp.MustCompile(`\b(src|href)="` + repoFile + `"`)
	repoFileURL  = regexp.MustCompile(`^` + repoFile + `$`)
)

// ProxyRepoFiles points the links to images in repo slug at base, which
// serves them from the Mac. Other links stay as they are.
func ProxyRepoFiles(body, slug, base string) string {
	return repoFileLink.ReplaceAllStringFunc(body, func(m string) string {
		g := repoFileLink.FindStringSubmatch(m)
		repo := config.FirstNonEmpty(g[2], g[3])
		ref, path := html.UnescapeString(g[4]), html.UnescapeString(g[5])
		if !strings.EqualFold(repo, slug) || !IsImage(path) {
			return m
		}
		if p, err := url.PathUnescape(path); err == nil {
			path = p
		}
		link := base + "?" + url.Values{"ref": {ref}, "path": {path}}.Encode()
		return g[1] + `="` + html.EscapeString(link) + `"`
	})
}

// IsImage reports whether path has an image file extension.
func IsImage(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".svg":
		return true
	}
	return false
}

// EscapePath URL-escapes a repository file path.
func EscapePath(p string) string { return (&url.URL{Path: p}).EscapedPath() }

// fileCSP goes on files that may be other people's: an image from a PR,
// and all that comes from another machine (remote.go). sandbox gives a
// file opened on its own an origin of its own, with no scripts; img-src
// and media-src 'self' let a picture opened on its own still show.
const fileCSP = "default-src 'none'; img-src 'self'; media-src 'self'; style-src 'unsafe-inline'; sandbox"

var commitRef = regexp.MustCompile(`^[0-9a-f]{40}$`)

// repoFileArgs are the arguments of gh api for a file in a repo on GitHub.
func repoFileArgs(slug, ref, path string) []string {
	return []string{"-H", "Accept: application/vnd.github.raw",
		fmt.Sprintf("repos/%s/contents/%s?%s", slug, EscapePath(path), url.Values{"ref": {ref}}.Encode())}
}

// handlePRFile sends an image from the agent's repo, ?ref=&path=, as
// ProxyRepoFiles links to it.
func (rm *Server) handlePRFile(w http.ResponseWriter, r *http.Request) {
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
	if !IsImage(path) {
		http.Error(w, "only images", http.StatusUnsupportedMediaType)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, "gh", append([]string{"api"}, repoFileArgs(slug, ref, path)...)...).Output()
	if err != nil {
		http.Error(w, "could not get the file from GitHub: "+git.GHError(err), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", config.FirstNonEmpty(mime.TypeByExtension(strings.ToLower(filepath.Ext(path))), "application/octet-stream"))
	// An SVG opened on its own must not run scripts as the app.
	w.Header().Set("Content-Security-Policy", fileCSP)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if commitRef.MatchString(ref) {
		w.Header().Set("Cache-Control", "private, max-age=604800, immutable") // a commit never changes
	}
	_, _ = w.Write(data)
}
