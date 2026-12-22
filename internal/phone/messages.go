package phone

import (
	"net/http"
	"time"
)

// The agent page has two tabs. Terminal shows the agent's screen
// (handleScreen). Chat shows what you and the agent said to each other, as
// bubbles: package main reads it from the agent's session log
// (Deps.Messages), without tool calls and the other things only the
// screen shows.

// Message is one message in GET api/agents/{pane}/messages.
type Message struct {
	From      string    `json:"from"` // you, agent
	Text      string    `json:"text"`
	At        time.Time `json:"at,omitzero"`         // zero when the log does not say
	Truncated bool      `json:"truncated,omitempty"` // Text is only the start of it
	Progress  bool      `json:"progress,omitempty"`  // update before the final answer
	// Shots are the photos you sent with it from the phone, by name in the
	// agent's uploads folder. Text is then without the note about them.
	Shots []string `json:"shots,omitempty"`
}

// handleMessages answers {"status", "messages", "more"}: the agent's
// messages, oldest first, and how many older ones were left out.
// "unsupported" is true when Hagos can not read the logs of the agent's
// harness. "reply" is as in GET screen, but only when the last message
// is an answer. A progress update alone does not count as seen.
func (rm *Server) handleMessages(w http.ResponseWriter, r *http.Request) {
	ag, ok := rm.agentFor(r.PathValue("pane"))
	if !ok {
		http.Error(w, "that agent is gone", http.StatusNotFound)
		return
	}

	var msgs []Message
	more, readable := 0, false
	if rm.deps.Messages != nil {
		msgs, more, readable = rm.deps.Messages(ag)
	}
	for i, m := range msgs {
		if m.From != "you" {
			continue
		}
		text, names := SplitPhotoPrompt(m.Text)
		var shots []string
		for _, name := range names {
			if HasUpload(ag.Cwd, name) {
				shots = append(shots, name)
			}
		}
		// A photo that is gone keeps its note, so you still see one was sent.
		if len(shots) > 0 && len(shots) == len(names) {
			msgs[i].Text, msgs[i].Shots = text, shots
		}
	}
	if msgs == nil {
		msgs = []Message{}
	}

	ans := map[string]any{"status": ag.AgentStatus, "messages": msgs, "more": more}
	if !readable {
		ans["unsupported"] = true
	}
	answered := readable && len(msgs) > 0 && msgs[len(msgs)-1].From == "agent" && !msgs[len(msgs)-1].Progress
	if reply := ag.Reply(); ag.AgentStatus == "done" && reply != "" && answered {
		ans["reply"] = reply
	}
	writeJSON(w, ans)
}
