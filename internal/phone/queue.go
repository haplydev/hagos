package phone

import "time"

// QueueItem is one item of the queue (hagos queue): new work that waits
// for room on a machine, or a due loop run that waits for its turn.
type QueueItem struct {
	ID     int       `json:"id"` // its number in hagos queue
	Added  time.Time `json:"added"`
	Repo   string    `json:"repo"`
	On     string    `json:"on,omitempty"` // the machine it must go to (--on)
	Task   string    `json:"task"`
	Status string    `json:"status"`           // waiting, starting, failed
	Waits  string    `json:"waits,omitempty"`  // why it waits, when not for room
	Failed string    `json:"failed,omitempty"` // why it could not start
	Loop   string    `json:"loop,omitempty"`   // a due run of this loop (repo/loop)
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
