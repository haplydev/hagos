package phone

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/haplydev/hagos/internal/todo"
)

// Steps only you can do (internal/todo), the same ones hagos todo lists.
// GET /api/state has the open ones as "todos".
//
//	POST /api/todos/{id}/done  ticks one off

// todos is the list for GET /api/state, and why it could not be read.
func todos() ([]todo.Step, string) {
	db, err := todo.DB()
	if err != nil {
		return []todo.Step{}, "Could not read the steps for you: " + err.Error()
	}
	list, err := todo.List(db, false)
	if err != nil {
		return []todo.Step{}, "Could not read the steps for you: " + err.Error()
	}
	return list, ""
}

func (rm *Server) handleTodoDone(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || id <= 0 {
		http.Error(w, "no such step", http.StatusNotFound)
		return
	}

	db, err := todo.DB()
	if err == nil {
		err = todo.Tick(db, true, id)
	}
	switch {
	case errors.Is(err, todo.ErrNotFound):
		http.Error(w, "this step is gone", http.StatusNotFound)
	case err != nil:
		http.Error(w, err.Error(), http.StatusInternalServerError)
	default:
		writeJSON(w, map[string]string{"message": fmt.Sprintf("Ticked off. hagos todo reopen %d takes it back.", id)})
	}
}
