package phone

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/haplydev/hagos/internal/mux"
)

// screenMux is a mux whose agents can be changed, and whose screens read
// "the reply".
type screenMux struct {
	mux.Mux
	agents *[]mux.Agent
}

func (m screenMux) Agents() ([]mux.Agent, error) { return *m.agents, nil }
func (m screenMux) ReadScreen(string, bool, bool) ([]byte, error) {
	return []byte("the reply\n"), nil
}

// The screen names the finished reply on it, and POST seen keeps that
// reply, and only while it is the agent's last one.
func TestSeenReply(t *testing.T) {
	agents := []mux.Agent{
		{PaneID: "w1:p1", AgentStatus: "done", TerminalID: "term_a", CompletionSeq: 7},
		{PaneID: "w2:p1", AgentStatus: "working", TerminalID: "term_b"},
	}
	var saw []string
	fail := false
	rm := New(Deps{Mux: screenMux{agents: &agents}, SawReply: func(ag mux.Agent, live []mux.Agent) error {
		if fail {
			return errors.New("disk full")
		}
		if len(live) != len(agents) {
			t.Errorf("live = %v", live)
		}
		saw = append(saw, ag.PaneID+" "+ag.Reply())
		return nil
	}})
	h := rm.Mux()
	screen := func(pane string) map[string]any {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/agents/"+pane+"/screen", nil))
		var out map[string]any
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatalf("screen %s: %d %s", pane, w.Code, w.Body)
		}
		return out
	}
	seen := func(pane, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/agents/"+pane+"/seen", strings.NewReader(body)))
		return w
	}

	if got := screen("w1:p1")["reply"]; got != "term_a:7" {
		t.Errorf("done: reply %v", got)
	}
	if got, ok := screen("w2:p1")["reply"]; ok {
		t.Errorf("working: reply %v, want none", got)
	}

	if w := seen("w1:p1", `{"reply":"term_a:7"}`); w.Code != http.StatusNoContent {
		t.Fatalf("seen: %d %s", w.Code, w.Body)
	}
	if len(saw) != 1 || saw[0] != "w1:p1 term_a:7" {
		t.Errorf("saw %v", saw)
	}

	// Nothing is kept for a stale reply, another agent, bad input or a
	// working agent.
	saw = nil
	agents[0].CompletionSeq = 9 // it finished another reply since
	for _, c := range []struct {
		pane, body string
		code       int
	}{
		{"w1:p1", `{"reply":"term_a:7"}`, http.StatusConflict},
		{"w1:p1", `{"reply":"term_b:9"}`, http.StatusConflict},
		{"w2:p1", `{"reply":""}`, http.StatusBadRequest},
		{"w2:p1", `{"reply":"term_b:0"}`, http.StatusConflict},
		{"w1:p1", `not json`, http.StatusBadRequest},
		{"w1:p1", `{"reply":"` + strings.Repeat("x", 5000) + `"}`, http.StatusBadRequest},
		{"w9:p9", `{"reply":"term_a:9"}`, http.StatusNotFound},
	} {
		if w := seen(c.pane, c.body); w.Code != c.code {
			t.Errorf("%s %.40s: %d %s, want %d", c.pane, c.body, w.Code, w.Body, c.code)
		}
	}
	// Seen at the desk (idle): nothing to keep.
	agents[0].AgentStatus = "idle"
	if w := seen("w1:p1", `{"reply":"term_a:9"}`); w.Code != http.StatusConflict {
		t.Errorf("idle: %d %s", w.Code, w.Body)
	}
	if len(saw) != 0 {
		t.Errorf("saw %v after refusals", saw)
	}

	// When it cannot be kept, the app hears so and tries again.
	agents[0].AgentStatus, fail = "done", true
	if w := seen("w1:p1", `{"reply":"term_a:9"}`); w.Code != http.StatusInternalServerError {
		t.Errorf("failed write: %d %s", w.Code, w.Body)
	}
}
