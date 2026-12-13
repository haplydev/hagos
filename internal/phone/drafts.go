package phone

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"

	"github.com/haplydev/hagos/internal/draft"
)

// Drafts are ideas kept for later (internal/draft), the same ones hagos
// drafts lists. The app saves one with only its text; the repo is picked
// when it starts. GET /api/state has them as "drafts".
//
//	POST /api/drafts             {"text", "repo"?}  saves a new one
//	POST /api/drafts/{id}        {"text", "repo"?}  changes one
//	POST /api/drafts/{id}/delete                    removes one
//
// POST /api/start with "draft": <id> starts one: the draft is taken out
// when the start is taken, and put back (with the text that was started)
// when it fails.

func (rm *Server) draftRoutes(m *http.ServeMux) {
	m.HandleFunc("POST /api/drafts", rm.handleDraftAdd)
	m.HandleFunc("POST /api/drafts/{id}", rm.handleDraftUpdate)
	m.HandleFunc("POST /api/drafts/{id}/delete", rm.handleDraftDelete)
}

// drafts is the list for GET /api/state; none when the database cannot be
// read (the rest of the state still comes).
func drafts() []draft.Draft {
	db, err := draft.DB()
	if err != nil {
		return []draft.Draft{}
	}
	list, err := draft.List(db)
	if err != nil {
		return []draft.Draft{}
	}
	return list
}

type draftBody struct {
	Text string `json:"text"`
	Repo string `json:"repo"`
}

func readDraftBody(w http.ResponseWriter, r *http.Request) (draftBody, bool) {
	var body draftBody
	r.Body = http.MaxBytesReader(w, r.Body, draft.MaxText*2)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, `send {"text": "the idea"}`, http.StatusBadRequest)
		return body, false
	}
	return body, true
}

func draftID(w http.ResponseWriter, r *http.Request) (int, bool) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id <= 0 {
		http.Error(w, "no such draft", http.StatusNotFound)
		return 0, false
	}
	return id, true
}

// draftError answers err: 404 for a draft that is gone, 400 for bad text.
func draftError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, draft.ErrNotFound):
		http.Error(w, "this draft is gone: started or removed somewhere else", http.StatusNotFound)
	default:
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}

func (rm *Server) handleDraftAdd(w http.ResponseWriter, r *http.Request) {
	body, ok := readDraftBody(w, r)
	if !ok {
		return
	}
	db, err := draft.DB()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	d, err := draft.Add(db, body.Text, body.Repo)
	if err != nil {
		draftError(w, err)
		return
	}
	writeJSON(w, map[string]any{"draft": d, "message": "Saved as a draft."})
}

func (rm *Server) handleDraftUpdate(w http.ResponseWriter, r *http.Request) {
	id, ok := draftID(w, r)
	if !ok {
		return
	}
	body, ok := readDraftBody(w, r)
	if !ok {
		return
	}
	db, err := draft.DB()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	d, err := draft.Update(db, id, body.Text, body.Repo)
	if err != nil {
		draftError(w, err)
		return
	}
	writeJSON(w, map[string]any{"draft": d, "message": "Draft saved."})
}

func (rm *Server) handleDraftDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := draftID(w, r)
	if !ok {
		return
	}
	db, err := draft.DB()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// Gone already is fine: it is gone, as asked.
	if _, err := draft.Remove(db, id); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"message": "Draft removed."})
}

// takeDraft takes draft id out to start it, with what is started in place
// of its text and repo. It answers the request itself when it cannot.
func takeDraft(w http.ResponseWriter, id int, text, repo string) (draft.Draft, bool) {
	db, err := draft.DB()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return draft.Draft{}, false
	}
	d, err := draft.Take(db, id)
	if errors.Is(err, draft.ErrNotFound) {
		// Started from another phone or the Mac meanwhile: do not start
		// it twice. The app then starts it as plain text if you ask again.
		http.Error(w, "this draft was started or removed meanwhile; press Start again to start it anyway", http.StatusConflict)
		return draft.Draft{}, false
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return draft.Draft{}, false
	}
	d.Text, d.Repo = text, repo
	return d, true
}

// restoreDraft puts back a draft whose start failed.
func restoreDraft(d draft.Draft) {
	db, err := draft.DB()
	if err == nil {
		err = draft.Restore(db, d)
	}
	if err != nil {
		// The failed start on the phone still shows the text.
		fmt.Fprintf(os.Stderr, "phone app: could not put back draft #%d: %v\n", d.ID, err)
	}
}
