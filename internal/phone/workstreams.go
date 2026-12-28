package phone

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/harness"
)

// The workstreams (hagos workstream): a row each in GET /api/state, what the
// lead wrote at GET /api/workstreams/{name}, and your go to its plan with
// POST /api/workstreams/{name}/go. POST /api/workstreams starts one, in the
// repos you pick from POST /api/workstreams/repos. GET and POST
// /api/workstreams/{name}/repos change the repos of one that is there.

// Workstream is one goal with its pieces. The agents in it are in the agents
// of GET /api/state, with its name.
type Workstream struct {
	Name   string      `json:"name"`
	Goal   string      `json:"goal"`
	Status string      `json:"status"`          // planning, active, paused
	Waits  string      `json:"waits,omitempty"` // what it waits for, for people
	Go     bool        `json:"go,omitempty"`    // it waits for your go to the plan
	Done   int         `json:"done"`            // pieces with nothing left to do
	Pieces []WorkPiece `json:"pieces"`
	Repos  []string    `json:"repos"` // where the lead may start work

	LeadCommand string `json:"leadCommand"`           // starts its lead again, in a terminal
	LeadReturns bool   `json:"leadReturns,omitempty"` // Hagos starts one by itself when there are news
	LeadFull    bool   `json:"leadFull,omitempty"`    // there are news, and a new lead waits for room on this machine
}

// WorkPiece is one part of a workstream: an agent in one repo.
type WorkPiece struct {
	Name    string `json:"name,omitempty"` // its worktree; "" while it is queued
	Repo    string `json:"repo"`
	Machine string `json:"machine,omitempty"` // "": this one
	Pane    string `json:"pane,omitempty"`    // its agent in GET /api/state
	Task    string `json:"task,omitempty"`
	Status  string `json:"status"`          // the agent's status, queued, failed, merged, closed or removed
	Queue   int    `json:"queue,omitempty"` // its number in the queue
	Waits   string `json:"waits,omitempty"` // queued: why; failed: what went wrong
	PR      string `json:"pr,omitempty"`
	PRState string `json:"prState,omitempty"` // open, merged, closed
}

// WorkstreamPlan is what the lead wrote: GET /api/workstreams/{name}.
type WorkstreamPlan struct {
	Status    string    `json:"status"` // as in Workstream, or ended
	Plan      string    `json:"plan,omitempty"`
	Truncated bool      `json:"truncated,omitempty"` // Plan is only its start
	At        time.Time `json:"at,omitzero"`         // when the plan was written; POST go sends it back
	Notes     string    `json:"notes,omitempty"`     // the order, the decisions, what is next
}

// WorkRepo is a repo a workstream can have.
type WorkRepo struct {
	Path   string `json:"path"`             // what the POSTs take. Its name when only another machine has it
	Name   string `json:"name"`             // its folder name, and more when another repo has the same
	Ticked bool   `json:"ticked,omitempty"` // Hagos would take it; for a workstream that is there: it is on the list
	Open   string `json:"open,omitempty"`   // its open pieces: it cannot go off the list now
	Why    string `json:"why,omitempty"`    // "" when it knows nothing about it for this goal
}

// maxGoalBody is the most a goal with its repos may be.
const maxGoalBody = 64 << 10

// ErrNoWorkstream is for a name no workstream has.
var ErrNoWorkstream = errors.New("no such workstream")

// streamsTTL is how long the workstreams are kept: finding their pieces
// looks at all worktrees and the archive, and the app asks every 4 seconds.
const streamsTTL = 10 * time.Second

type streamsReply struct {
	items []Workstream
	err   string
}

// workstreams are the workstreams for GET /api/state, and the error when
// they could not be read, so the app says so.
func (rm *Server) workstreams() streamsReply {
	if rm.deps.Workstreams == nil {
		return streamsReply{items: []Workstream{}}
	}
	return rm.streams.get(streamsTTL, rm.fetchWorkstreams)
}

func (rm *Server) fetchWorkstreams() streamsReply {
	items, err := rm.deps.Workstreams()
	if err != nil {
		return streamsReply{items: []Workstream{}, err: "Could not read the workstreams: " + err.Error()}
	}
	if items == nil {
		items = []Workstream{}
	}
	return streamsReply{items: items}
}

func (rm *Server) handleWorkstream(w http.ResponseWriter, r *http.Request) {
	p, err := rm.deps.WorkstreamPlan(r.PathValue("name"))
	if err != nil {
		workstreamError(w, err)
		return
	}
	writeJSON(w, p)
}

// handleWorkstreamGo is your go to the plan, {"plan": "..."} with "at" as GET
// gave it, so you never say go to a plan you did not see.
func (rm *Server) handleWorkstreamGo(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Plan time.Time `json:"plan"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if json.NewDecoder(r.Body).Decode(&body) != nil || body.Plan.IsZero() {
		http.Error(w, `send {"plan": "..."} with "at" from GET workstreams`, http.StatusBadRequest)
		return
	}

	msg, err := rm.deps.WorkstreamGo(r.PathValue("name"), body.Plan)
	if err != nil {
		workstreamError(w, err)
		return
	}
	rm.streams.renew(rm.fetchWorkstreams) // the next poll shows it
	writeJSON(w, map[string]string{"message": msg})
}

func (rm *Server) startsWorkstreams() bool {
	return rm.deps.WorkstreamRepos != nil && rm.deps.WorkstreamStart != nil
}

// handleWorkstreamRepos gives the repos for {"goal": "..."}.
func (rm *Server) handleWorkstreamRepos(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Goal string `json:"goal"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxGoalBody)
	if json.NewDecoder(r.Body).Decode(&body) != nil || strings.TrimSpace(body.Goal) == "" {
		http.Error(w, `send {"goal": "..."}`, http.StatusBadRequest)
		return
	}

	rm.guessMu.Lock()
	defer rm.guessMu.Unlock()
	if r.Context().Err() != nil {
		return // you typed on while it waited
	}
	repos, err := rm.deps.WorkstreamRepos(strings.TrimSpace(body.Goal))
	if err != nil {
		http.Error(w, "could not look for the repos: "+err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"repos": repos})
}

// handleWorkstreamNew starts a workstream, as a job like other new work:
// {"goal", "repos", "left", "harness", "model", "effort"}. repos and left are
// paths from handleWorkstreamRepos: the ones you took, and the ones that were
// ticked and you did not.
func (rm *Server) handleWorkstreamNew(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Goal  string   `json:"goal"`
		Repos []string `json:"repos"`
		Left  []string `json:"left"`
		harnessBody
		Model  string `json:"model"`
		Effort string `json:"effort"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxGoalBody)
	if json.NewDecoder(r.Body).Decode(&body) != nil || strings.TrimSpace(body.Goal) == "" {
		http.Error(w, `send {"goal", "repos"}`, http.StatusBadRequest)
		return
	}
	if _, err := harness.ModelArgs(harness.Kind(config.FirstNonEmpty(body.harness(), rm.defaults.Load().harness)), body.Model, body.Effort); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	goal := strings.TrimSpace(body.Goal)
	args, started, err := rm.deps.WorkstreamStart(goal, body.Repos, body.Left)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}

	for _, opt := range [][2]string{{"--harness", body.harness()}, {"--model", body.Model}, {"--effort", body.Effort}} {
		if opt[1] != "" {
			args = append(args, opt[0], opt[1])
		}
	}
	args = append(args, "--", goal)
	j := rm.StartJobThen(goal, "", body.harness(), args, func(j *Job) {
		if j.Status != "done" {
			return
		}
		if j.Name != "" {
			started(j.Name)
		}
		if rm.deps.Workstreams != nil {
			rm.streams.renew(rm.fetchWorkstreams) // the next poll shows it
		}
	})
	writeJSON(w, map[string]string{"id": j.ID, "message": "Starting the lead. It writes a plan first, and waits for your go."})
}

func (rm *Server) changesWorkstreams() bool {
	return rm.deps.WorkstreamList != nil && rm.deps.WorkstreamChange != nil
}

func (rm *Server) handleWorkstreamList(w http.ResponseWriter, r *http.Request) {
	rm.guessMu.Lock()
	defer rm.guessMu.Unlock()
	if r.Context().Err() != nil {
		return
	}
	repos, err := rm.deps.WorkstreamList(r.PathValue("name"))
	if err != nil {
		workstreamError(w, err)
		return
	}
	writeJSON(w, map[string]any{"repos": repos})
}

// handleWorkstreamChange changes the repo list: {"add", "remove"}, paths from
// handleWorkstreamList.
func (rm *Server) handleWorkstreamChange(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Add    []string `json:"add"`
		Remove []string `json:"remove"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxGoalBody)
	if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Add)+len(body.Remove) == 0 {
		http.Error(w, `send {"add": ["<path>"], "remove": ["<path>"]}`, http.StatusBadRequest)
		return
	}

	msg, err := rm.deps.WorkstreamChange(r.PathValue("name"), body.Add, body.Remove)
	if err != nil {
		workstreamError(w, err)
		return
	}
	if rm.deps.Workstreams != nil {
		rm.streams.renew(rm.fetchWorkstreams) // the next poll shows it
	}
	writeJSON(w, map[string]string{"message": msg})
}

func workstreamError(w http.ResponseWriter, err error) {
	code := http.StatusConflict
	if errors.Is(err, ErrNoWorkstream) {
		code = http.StatusNotFound
	}
	http.Error(w, err.Error(), code)
}
