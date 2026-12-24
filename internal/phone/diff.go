package phone

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

// The Diff page of an agent: GET /api/agents/{pane}/diff is what its branch
// changed, and POST /api/agents/{pane}/comments sends what you wrote on the
// lines to the agent.

// Diff is what a branch changed since it left Base: its commits, the edits
// not committed yet and the new files.
type Diff struct {
	Name   string        `json:"name"`             // the worktree's folder
	Base   string        `json:"base"`             // the branch it is compared with: main
	Files  []DiffFile    `json:"files"`            // in git's order
	Review *ReviewOnDiff `json:"review,omitempty"` // nil: no review, or it found nothing
}

// DiffFile is one changed file.
type DiffFile struct {
	Path    string `json:"path"`
	Old     string `json:"old,omitempty"` // its path before, when it was moved
	Added   int    `json:"added"`
	Deleted int    `json:"deleted"`
	Binary  bool   `json:"binary,omitempty"`
	Patch   string `json:"patch,omitempty"`  // from git, with the "diff --git" line
	TooBig  bool   `json:"tooBig,omitempty"` // Patch is left out
}

// ReviewOnDiff is the newest review (hagos review) of the branch.
type ReviewOnDiff struct {
	Outdated bool          `json:"outdated,omitempty"` // the branch changed after it
	Findings []DiffFinding `json:"findings"`
	More     int           `json:"more,omitempty"` // findings left out
}

// DiffFinding is a finding and the lines it is about, in the changed file.
// Path is "" when the review does not say, and Line is 0 when it is about
// the whole file.
type DiffFinding struct {
	CardItem
	Path string `json:"path,omitempty"`
	Line int    `json:"line,omitempty"`
	End  int    `json:"end,omitempty"` // the last line; Line when it is one
}

// DiffComment is what you wrote on a line of the diff.
type DiffComment struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	End  int    `json:"end,omitempty"` // the last line, when it is on more
	Old  bool   `json:"old,omitempty"` // a removed line: Line counts in the file before the change
	Code string `json:"code"`          // the line itself, which stays right when the numbers move
	Text string `json:"text"`
	// Stale: the file may have changed after the comment was written, so Line
	// may be another line now, and Code is not known. Never from the app, which
	// finds the line again.
	Stale bool `json:"-"`
}

const (
	maxComments    = 100
	maxCommentText = 10_000 // characters
	maxCommentCode = 2000   // characters; the rest is cut
	maxCommentBody = 8 << 20
)

// CommentRefusal is why the comments did not go out now, like an agent that
// works. The app keeps them.
type CommentRefusal string

func (e CommentRefusal) Error() string { return string(e) }

func (rm *Server) handleDiff(w http.ResponseWriter, r *http.Request) {
	ag, repo, ok := rm.checkout(w, r)
	if !ok {
		return
	}

	diff, err := rm.deps.Diff(ag, repo)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, diff)
}

// handleComments sends {"comments": [...]} to the agent as one prompt.
func (rm *Server) handleComments(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Comments []DiffComment `json:"comments"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxCommentBody)
	if json.NewDecoder(r.Body).Decode(&body) != nil {
		http.Error(w, `send {"comments": [...]}`, http.StatusBadRequest)
		return
	}
	if err := cleanComments(body.Comments); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	ag, repo, ok := rm.checkout(w, r)
	if !ok {
		return
	}
	msg, err := rm.deps.Comment(ag, repo, body.Comments)
	if err != nil {
		code := http.StatusBadGateway
		if _, ok := errors.AsType[CommentRefusal](err); ok {
			code = http.StatusConflict
		}
		http.Error(w, err.Error(), code)
		return
	}
	writeJSON(w, map[string]string{"message": msg})
}

// cleanComments checks the comments and cuts long lines of code.
func cleanComments(comments []DiffComment) error {
	if len(comments) == 0 {
		return errors.New("no comments to send")
	}
	if len(comments) > maxComments {
		return fmt.Errorf("%d comments are too many for one prompt; send up to %d", len(comments), maxComments)
	}

	for i := range comments {
		c := &comments[i]
		c.Text = strings.TrimSpace(c.Text)
		switch {
		case c.Text == "":
			return fmt.Errorf("comment %d is empty", i+1)
		case utf8.RuneCountInString(c.Text) > maxCommentText:
			return fmt.Errorf("comment %d is too long (over %d characters)", i+1, maxCommentText)
		case c.Path == "" || c.Line < 1 || (c.End != 0 && c.End < c.Line):
			return fmt.Errorf("comment %d is on no line", i+1)
		}
		if code := []rune(c.Code); len(code) > maxCommentCode {
			c.Code = string(code[:maxCommentCode]) + " …"
		}
	}
	return nil
}

// checkout finds the agent and the checkout it works in, or answers why it
// cannot. The repo need not be on GitHub.
func (rm *Server) checkout(w http.ResponseWriter, r *http.Request) (mux.Agent, *git.Repo, bool) {
	ag, ok := rm.agentFor(r.PathValue("pane"))
	if !ok {
		http.Error(w, errNotFound.Error(), http.StatusNotFound)
		return mux.Agent{}, nil, false
	}

	repo, err := rm.checkoutOf(ag)
	if err != nil {
		http.Error(w, "the agent's folder is not in a git repository", http.StatusBadRequest)
		return mux.Agent{}, nil, false
	}
	return ag, repo, true
}
