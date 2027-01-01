package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"
)

// state is what the watch knows between rounds. Only the watch writes it:
// resolve and event run next to it, and read the requests folder.
type state struct {
	// Since is when the watch first ran. What people asked before that
	// starts nothing.
	Since time.Time `json:"since,omitzero"`
	// Cursor and ETag are for the next look: the notifications updated at
	// or after Cursor, unless GitHub says nothing changed since ETag.
	Cursor time.Time `json:"cursor,omitzero"`
	ETag   string    `json:"etag,omitempty"`
	// Threads is when each notification it has read was updated, by its
	// ID. One GitHub gives again unchanged is not read again.
	Threads map[string]time.Time `json:"threads"`
	// Done is the asks it has seen, by ID, oldest first. An edited comment
	// comes back, and must not start twice.
	Done []string `json:"done"`
	// Pending is the asks it has not answered yet, oldest first.
	Pending []ask `json:"pending"`
	// Starts is the agents it started in the last hour, also for questions.
	Starts []started `json:"starts"`
	// Full is true once it has told that max_per_hour holds work back.
	Full bool `json:"full,omitempty"`

	// Offers is the events from Connect it has not read yet, oldest first.
	Offers []offer `json:"offers,omitempty"`
	// Stopped is why nothing from Connect can start, once it has told you.
	Stopped string `json:"stopped,omitempty"`
}

type started struct {
	Issue   string    `json:"issue"`   // lower-case owner/name#N
	Request string    `json:"request"` // its ID
	At      time.Time `json:"at"`
	// Question is that it only answers one: there is no request, and no work.
	Question bool `json:"question,omitempty"`
}

// failed tells whether event heard that it could not start.
func (s started) failed() bool {
	req, err := loadRequest(s.Request)
	return err == nil && req != nil && slices.Contains(req.Told, toldFailed)
}

// ask is one thing someone asked the bot: a comment or an issue text with a
// mention, an assignment, or with Connect the label on an issue.
type ask struct {
	ID     string    `json:"id"`    // c<comment>, r<review>, t<comment on a line>, i<issue>, a<assignment> or l<label>
	Issue  string    `json:"issue"` // owner/name#N of the issue or PR, as GitHub writes it
	Title  string    `json:"title"`
	Author string    `json:"author"`
	Editor string    `json:"editor,omitempty"` // who changed the text last, when that is someone else
	At     time.Time `json:"at"`
	URL    string    `json:"url"`
	Text   string    `json:"text,omitempty"` // what they wrote; "" for an assignment or a label
	Split  bool      `json:"split,omitempty"`
	Closed bool      `json:"closed,omitempty"` // the issue was closed when it was read

	PR       *pull `json:"pr,omitempty"`       // nil for an issue
	Review   bool  `json:"review,omitempty"`   // the word review alone
	Resolved bool  `json:"resolved,omitempty"` // its review thread was resolved

	Node      string `json:"node"`       // what the bot reacts to
	IssueNode string `json:"issue_node"` // where it comments
	// Ticket is what Connect gave to answer it with. Without one, the bot's
	// own login answers.
	Ticket string `json:"ticket,omitempty"`

	// Question is that it wants an answer, not work. Answer is that, until it
	// is on GitHub, and Posting that it may be there already.
	Question bool   `json:"question,omitempty"`
	Answer   string `json:"answer,omitempty"`
	Posting  bool   `json:"posting,omitempty"`

	Found time.Time `json:"found"`         // when the bot saw it
	Why   string    `json:"why,omitempty"` // why it waits, as it was logged
}

// pull is the PR an ask is on.
type pull struct {
	Author string `json:"author"`
	Bot    bool   `json:"bot,omitempty"` // an app opened it, like Renovate
	Branch string `json:"branch"`
	Draft  bool   `json:"draft,omitempty"`
	Fork   bool   `json:"fork,omitempty"`
}

const (
	doneKept    = 2000
	threadsKept = 1000
	requestKeep = 60 * 24 * time.Hour
)

func stateFile() string { return filepath.Join(stateDir(), "state.json") }

// loadState reads the state. One it cannot read is an error, not a fresh
// start: that would forget what waits.
func loadState() (*state, error) {
	st := &state{}
	data, err := os.ReadFile(stateFile())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil {
		if err := json.Unmarshal(data, st); err != nil {
			return nil, fmt.Errorf("%s: %w (fix or remove it; without it, the bot starts from now and forgets what waits)", stateFile(), err)
		}
	}
	if st.Threads == nil {
		st.Threads = map[string]time.Time{}
	}
	return st, nil
}

func (st *state) seen(id string) bool { return slices.Contains(st.Done, id) }

func (st *state) markSeen(id string) {
	if !st.seen(id) {
		st.Done = append(st.Done, id)
	}
}

// put saves what changed in an ask that waits.
func (st *state) put(a ask) {
	for i := range st.Pending {
		if st.Pending[i].ID == a.ID {
			st.Pending[i] = a
		}
	}
}

// drop takes the asks off the waiting list.
func (st *state) drop(asks []ask) {
	st.Pending = slices.DeleteFunc(st.Pending, func(p ask) bool {
		return slices.ContainsFunc(asks, func(a ask) bool { return a.ID == p.ID })
	})
}

func (st *state) save() error {
	st.Done = st.Done[max(0, len(st.Done)-doneKept):]
	if len(st.Threads) > threadsKept {
		// The oldest go: a notification from before the cursor does not
		// come back.
		var times []time.Time
		for _, t := range st.Threads {
			times = append(times, t)
		}
		slices.SortFunc(times, func(a, b time.Time) int { return b.Compare(a) })
		for id, t := range st.Threads {
			if t.Before(times[threadsKept-1]) {
				delete(st.Threads, id)
			}
		}
	}
	return writeJSON(stateFile(), st)
}

// writeJSON writes v through a temp file, so a crash leaves the old one.
// It holds what people wrote in private repos, so only you can read it.
func writeJSON(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// request is one start: what resolve gives Hagos, and where event answers.
type request struct {
	ID      string `json:"id"`
	Issue   string `json:"issue"`
	Repo    string `json:"repo"` // the name Hagos knows it by
	Split   bool   `json:"split,omitempty"`
	PR      bool   `json:"pr,omitempty"`      // Issue is a PR, and the work is on its branch
	Ship    bool   `json:"ship,omitempty"`    // for a PR: the agent pushes to it
	Comment bool   `json:"comment,omitempty"` // the repo's autonomy lets the bot comment
	Asks    []ask  `json:"asks"`
	// Told is the answers event has given.
	Told []string `json:"told,omitempty"`
}

const (
	toldReady  = "ready"
	toldFailed = "failed"
)

// requestURLPrefix is the link a start line has. Hagos asks resolve about
// it. hagos.invalid cannot exist, so nobody else's link looks like it.
const requestURLPrefix = "https://hagos.invalid/bot/"

var requestIDRe = regexp.MustCompile(`^[a-z][0-9a-f]+$`)

func requestsDir() string { return filepath.Join(stateDir(), "requests") }

func requestFile(id string) string { return filepath.Join(requestsDir(), id+".json") }

func (r *request) save() error { return writeJSON(requestFile(r.ID), r) }

// loadRequest reads a request by its ID, or nil when there is none. The ID
// may come from a file an agent can write, so only a real one becomes a path.
func loadRequest(id string) (*request, error) {
	if !requestIDRe.MatchString(id) {
		return nil, nil
	}
	data, err := os.ReadFile(requestFile(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r request
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("%s: %w", requestFile(id), err)
	}
	return &r, nil
}

// pruneRequests removes the requests nobody needs any more.
func pruneRequests(now time.Time) {
	files, _ := filepath.Glob(filepath.Join(requestsDir(), "*.json*"))
	for _, f := range files {
		if info, err := os.Stat(f); err == nil && now.Sub(info.ModTime()) > requestKeep {
			_ = os.Remove(f)
		}
	}
}
