package phone

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/mux"
)

func TestSplitPhotoPrompt(t *testing.T) {
	for _, c := range []struct {
		prompt, text string
		names        []string
	}{
		{"fix it", "fix it", nil},
		{PhotoPrompt("", []string{".hagos/uploads/a.jpg"}), "", []string{"a.jpg"}},
		{PhotoPrompt("like (this)", []string{".hagos/uploads/a.jpg", ".hagos/uploads/b-2.png"}), "like (this)", []string{"a.jpg", "b-2.png"}},
		// Not what PhotoPrompt writes: kept as it is.
		{"x (Photo from the phone, look at it: .hagos/uploads/a.jpg", "x (Photo from the phone, look at it: .hagos/uploads/a.jpg", nil},
		{"Photo from the phone, look at it: .hagos/uploads/a.jpg)", "Photo from the phone, look at it: .hagos/uploads/a.jpg)", nil},
		{" (Photo from the phone, look at it: .hagos/uploads/a.jpg)", " (Photo from the phone, look at it: .hagos/uploads/a.jpg)", nil},
		{"x (Photo from the phone, look at it: ../../secret.png)", "x (Photo from the phone, look at it: ../../secret.png)", nil},
		{"x (Photo from the phone, look at it: .hagos/uploads/notes.txt)", "x (Photo from the phone, look at it: .hagos/uploads/notes.txt)", nil},
	} {
		text, names := SplitPhotoPrompt(c.prompt)
		if text != c.text || !slices.Equal(names, c.names) {
			t.Errorf("SplitPhotoPrompt(%q) = %q, %q; want %q, %q", c.prompt, text, names, c.text, c.names)
		}
	}
}

// GET messages gives what Deps.Messages read, with your photos as
// pictures, and says when the agent's harness keeps no log Hagos reads.
func TestMessages(t *testing.T) {
	dir := t.TempDir()
	if err := git.WriteIn(dir, filepath.Join(UploadsDir, "a.png"), []byte("\x89PNG\r\n\x1a\n0000"), 0o644); err != nil {
		t.Fatal(err)
	}
	agents := []mux.Agent{
		{PaneID: "w1:p1", Kind: "claude", AgentStatus: "done", Cwd: dir, TerminalID: "term_a", CompletionSeq: 3},
		{PaneID: "w2:p1", Kind: "unknown", AgentStatus: "done", Cwd: dir, TerminalID: "term_b", CompletionSeq: 1},
		{PaneID: "w3:p1", Kind: "claude", AgentStatus: "done", Cwd: dir, TerminalID: "term_c", CompletionSeq: 2},
		{PaneID: "w4:p1", Kind: "claude", AgentStatus: "done", Cwd: dir, TerminalID: "term_d", CompletionSeq: 5},
		{PaneID: "w5:p1", Kind: "codex", AgentStatus: "done", Cwd: dir, TerminalID: "term_e", CompletionSeq: 4},
	}
	finished := false
	cached := []string{"gone.png", "a.png"}
	rm := New(Deps{Mux: screenMux{agents: &agents}, Messages: func(ag mux.Agent) ([]Message, int, bool) {
		switch ag.PaneID {
		case "w2:p1":
			return nil, 0, false
		case "w3:p1":
			return nil, 0, true // no log yet
		case "w5:p1":
			msgs := []Message{{From: "agent", Text: "Checking.", Progress: true}}
			if finished {
				msgs = append(msgs, Message{From: "agent", Text: "Done."})
			}
			return msgs, 0, true
		case "w4:p1":
			return []Message{{From: "agent", Text: "Done."}, {From: "you", Text: "and the docs?"}}, 0, true
		}
		return []Message{
			{From: "you", Text: "task and notes", Shots: cached, Card: &Card{Kind: CardTask, Text: "task"}},
			{From: "you", Text: PhotoPrompt("like this", []string{".hagos/uploads/a.png"})},
			{From: "you", Text: PhotoPrompt("", []string{".hagos/uploads/a.png", ".hagos/uploads/gone.png"})},
			{From: "agent", Text: PhotoPrompt("not yours", []string{".hagos/uploads/a.png"})},
		}, 4, true
	}})
	h := rm.Mux()
	get := func(pane string) (int, map[string]any) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/agents/"+pane+"/messages", nil))
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}

	code, out := get("w1:p1")
	if code != http.StatusOK || out["status"] != "done" || out["more"] != 4.0 || out["reply"] != "term_a:3" || out["unsupported"] != nil {
		t.Fatalf("claude: %d %v", code, out)
	}
	msgs, _ := json.Marshal(out["messages"])
	// A card keeps its text, and only the photos that are there.
	want := `[{"card":{"kind":"task","text":"task"},"from":"you","shots":["a.png"],"text":"task and notes"},` +
		`{"from":"you","shots":["a.png"],"text":"like this"},` +
		// One photo is gone: the note stays, so you see what was sent.
		`{"from":"you","text":"Photos from the phone, look at them: .hagos/uploads/a.png .hagos/uploads/gone.png"},` +
		`{"from":"agent","text":"not yours (Photo from the phone, look at it: .hagos/uploads/a.png)"}]`
	if string(msgs) != want {
		t.Errorf("messages = %s\nwant %s", msgs, want)
	}
	if !slices.Equal(cached, []string{"gone.png", "a.png"}) {
		t.Errorf("the cached photo names changed: %q", cached)
	}

	code, out = get("w2:p1")
	if code != http.StatusOK || out["unsupported"] != true || out["status"] != "done" {
		t.Errorf("unknown: %d %v, want unsupported", code, out)
	}
	if list, ok := out["messages"].([]any); !ok || len(list) != 0 {
		t.Errorf("unknown messages = %v, want []", out["messages"])
	}

	// Chat shows no reply of these, so the app must not mark one as seen:
	// unsupported, no log yet, your message last, or only a progress update.
	for _, pane := range []string{"w2:p1", "w3:p1", "w4:p1", "w5:p1"} {
		if _, out := get(pane); out["reply"] != nil {
			t.Errorf("%s: reply %v, want none: Chat does not show it", pane, out["reply"])
		}
	}

	finished = true
	code, out = get("w5:p1")
	msgs, _ = json.Marshal(out["messages"])
	if code != http.StatusOK || out["reply"] != "term_e:4" || out["unsupported"] != nil ||
		string(msgs) != `[{"from":"agent","progress":true,"text":"Checking."},{"from":"agent","text":"Done."}]` {
		t.Errorf("codex: %d %v", code, out)
	}

	if code, _ := get("w9:p1"); code != http.StatusNotFound {
		t.Errorf("a pane with no agent: %d, want 404", code)
	}

	// A hub without Deps.Messages has no chat for any agent.
	rm = New(Deps{Mux: screenMux{agents: &agents}})
	h = rm.Mux()
	if code, out := get("w1:p1"); code != http.StatusOK || out["unsupported"] != true {
		t.Errorf("no Deps.Messages: %d %v", code, out)
	}
}
