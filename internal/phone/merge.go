package phone

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

// The Merge button on an agent's PR page: GET /api/agents/{pane}/merge tells
// whether the PR can merge now, and why not. POST merges it.

// MergeState is the answer of GET /api/agents/{pane}/merge. The PR can merge
// when State is open and Blocks is empty.
type MergeState struct {
	Number int          `json:"number"`
	State  string       `json:"state"`  // open, merged or closed
	Head   string       `json:"head"`   // the PR's last commit; POST sends it back
	Base   string       `json:"base"`   // the branch it merges into
	Method string       `json:"method"` // squash, rebase or merge
	Blocks []MergeBlock `json:"blocks"`
	Notes  []string     `json:"notes,omitempty"` // to know before you merge; they do not stop it
}

// MergeBlock is one reason the PR cannot merge now, and what to do about it
// ("" when it goes away by itself).
type MergeBlock struct {
	Reason      string `json:"reason"`
	Next        string `json:"next,omitempty"`
	NeedsReview bool   `json:"needsReview,omitempty"`
}

// MergeResult is what a merge did. Merged is false when GitHub merges the PR
// later (a merge queue).
type MergeResult struct {
	Merged  bool   `json:"merged"`
	Message string `json:"message"`
}

// ErrNoPR is when the agent's branch has no PR.
var ErrNoPR = errors.New("GitHub shows no PR for the branch")

// MergeRefusal is why Merge did not try: the PR is not ready, or not any more.
type MergeRefusal string

func (e MergeRefusal) Error() string { return string(e) }

func (rm *Server) handleMergeState(w http.ResponseWriter, r *http.Request) {
	ag, repo, ok := rm.mergeRepo(w, r)
	if !ok {
		return
	}
	st, err := rm.deps.MergeLook(ag, repo)
	if err != nil {
		mergeError(w, err)
		return
	}
	writeJSON(w, st)
}

// handleMerge merges the PR, {"head": "..."} as GET gave it, so you never
// merge a commit you did not see.
func (rm *Server) handleMerge(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Head string `json:"head"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if json.NewDecoder(r.Body).Decode(&body) != nil || !commitRef.MatchString(body.Head) {
		http.Error(w, `send {"head": "..."} from GET merge`, http.StatusBadRequest)
		return
	}

	ag, repo, ok := rm.mergeRepo(w, r)
	if !ok {
		return
	}
	res, err := rm.deps.Merge(ag, repo, body.Head)
	if err != nil {
		mergeError(w, err)
		return
	}
	if res.Merged {
		rm.notePRMerged(repo.Checkout)
	}
	writeJSON(w, res)
}

// mergeRepo finds the agent and its repo, or answers why it cannot.
func (rm *Server) mergeRepo(w http.ResponseWriter, r *http.Request) (mux.Agent, *git.Repo, bool) {
	pane := r.PathValue("pane")
	ag, found := rm.agentFor(pane)
	repo, _, err := rm.agentRepo(pane)
	switch {
	case !found || errors.Is(err, errNotFound):
		http.Error(w, errNotFound.Error(), http.StatusNotFound)
	case err != nil:
		http.Error(w, err.Error(), http.StatusBadRequest)
	case repo.Branch == "":
		http.Error(w, "the agent is on no branch", http.StatusNotFound)
	default:
		return ag, repo, true
	}
	return mux.Agent{}, nil, false
}

func mergeError(w http.ResponseWriter, err error) {
	code := http.StatusBadGateway
	if _, ok := errors.AsType[MergeRefusal](err); ok {
		code = http.StatusConflict
	} else if errors.Is(err, ErrNoPR) {
		code = http.StatusNotFound
	}
	http.Error(w, strings.TrimSpace(err.Error()), code)
}

// notePRMerged shows the PR of the worktree at path as merged at once, not
// when the cached answers of GitHub run out.
func (rm *Server) notePRMerged(path string) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.merged = mergedCache{}
	if c, ok := rm.prs[path]; ok && c.pr != nil {
		pr := *c.pr
		pr.Status, pr.Wait = "merged", nil
		rm.prs[path] = prCache{pr: &pr, checked: time.Now(), busy: c.busy}
	}
}
