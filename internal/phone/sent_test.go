package phone

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hanse/agentctl/internal/mux"
	"github.com/hanse/agentctl/internal/sent"
)

// promptsMux takes prompts for its agents.
type promptsMux struct {
	agentsMux
	sent *[]string
}

func (m promptsMux) AgentPrompt(pane, text string) error {
	*m.sent = append(*m.sent, text)
	return nil
}

// The Actions sheet and Ship it go in the worktree's sent.jsonl, so the
// archive does not count them as yours. What you type does not.
func TestPromptActionIsRecorded(t *testing.T) {
	dir := t.TempDir()
	primary, wt := filepath.Join(dir, "repo"), filepath.Join(dir, "wt")
	for _, args := range [][]string{
		{"init", "-q", primary},
		{"-C", primary, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "--allow-empty", "-m", "init"},
		{"-C", primary, "worktree", "add", "-q", "-b", "feat", wt},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	os.MkdirAll(filepath.Join(wt, "web"), 0o755)
	var prompts []string
	rm := New(Deps{Mux: promptsMux{agentsMux{agents: []mux.Agent{
		{PaneID: "w1:p1", Kind: "claude", Cwd: filepath.Join(wt, "web")}, // in a folder of the worktree
		{PaneID: "w2:p1", Kind: "claude", Cwd: primary},
	}}, &prompts}})
	h := rm.Mux()
	post := func(pane, body string) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/agents/"+pane+"/prompt", strings.NewReader(body)))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body)
		}
	}

	post("w1:p1", `{"text":"ship it","action":true}`)
	post("w1:p1", `{"text":"no, keep the old name"}`)
	post("w1:p1", `{"text":"rebase on main","action":false}`)
	if len(prompts) != 3 {
		t.Fatalf("prompts = %v", prompts)
	}
	got := sent.Hashes(wt)
	if len(got) != 1 || !got[sent.Hash("ship it")] {
		t.Errorf("sent.jsonl has %d prompts, want only the action", len(got))
	}
	if _, err := os.Stat(filepath.Join(wt, "web", sent.File)); err == nil {
		t.Error("written in the agent's folder, not the worktree's")
	}

	// Nothing archives the main checkout.
	post("w2:p1", `{"text":"ship it","action":true}`)
	if _, err := os.Stat(filepath.Join(primary, sent.File)); err == nil {
		t.Error("written in the main checkout")
	}
}
