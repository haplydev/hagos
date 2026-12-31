package phone

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/draft"
)

// QueueItem is one item of the queue (hagos queue): new work that waits
// for room on a machine, or a due loop run that waits for its turn.
type QueueItem struct {
	ID       int       `json:"id"` // its number in hagos queue
	Added    time.Time `json:"added"`
	Repo     string    `json:"repo"`
	On       string    `json:"on,omitempty"` // the machine it must go to (--on)
	Task     string    `json:"task"`
	Status   string    `json:"status"`            // waiting, starting, failed
	Waits    string    `json:"waits,omitempty"`   // why it waits, when not for room
	Failed   string    `json:"failed,omitempty"`  // why it could not start
	Version  string    `json:"version,omitempty"` // guards against stale actions and reused numbers
	Editable bool      `json:"editable,omitempty"`
	Loop     bool      `json:"loop,omitempty"`
	Needed   bool      `json:"needed,omitempty"` // other pieces wait for it
}

func (rm *Server) handleQueueChange(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id <= 0 {
		http.Error(w, "no such queue item", http.StatusNotFound)
		return
	}

	var body struct {
		Version string `json:"version"`
		Text    string `json:"text"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 6*draft.MaxText+1024))
	dec.DisallowUnknownFields()
	if dec.Decode(&body) != nil || dec.Decode(&struct{}{}) != io.EOF || body.Version == "" {
		http.Error(w, "send the queue item's version and, for an edit, the new prompt", http.StatusBadRequest)
		return
	}
	action := r.PathValue("action")
	switch action {
	case "edit":
		body.Text = strings.TrimSpace(body.Text)
		if body.Text == "" || strings.ContainsRune(body.Text, 0) || len(body.Text) > draft.MaxText {
			http.Error(w, "enter a prompt of at most 64 KB without NUL characters", http.StatusBadRequest)
			return
		}
	case "remove", "front", "up", "down":
		if body.Text != "" {
			http.Error(w, "only an edit takes a prompt", http.StatusBadRequest)
			return
		}
	default:
		http.Error(w, "unknown queue action", http.StatusBadRequest)
		return
	}

	msg, err := rm.deps.ChangeQueue(id, action, body.Version, body.Text)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	writeJSON(w, map[string]string{"message": msg})
}

// queueState is the queue for GET /api/state, and the error when it could
// not be read, so the app says so instead of showing an empty queue.
func (rm *Server) queueState() ([]QueueItem, string) {
	if rm.deps.Queue == nil {
		return []QueueItem{}, ""
	}
	items, err := rm.deps.Queue()
	if err != nil {
		return []QueueItem{}, "Could not read the queue: " + err.Error()
	}
	if items == nil {
		items = []QueueItem{}
	}
	return items, ""
}
