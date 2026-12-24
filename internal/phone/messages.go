package phone

import (
	"net/http"
	"time"
)

// The agent page has two tabs. Terminal shows the agent's screen
// (handleScreen). Chat shows what you and the agent said to each other, as
// bubbles: package main reads it from the agent's session log
// (Deps.Messages), without tool calls and the other things only the
// screen shows. Prompts Hagos wrote get a Card.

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
	// Card is set when Hagos wrote the prompt. Text is then all of it, with
	// a task's prompt file in place of the line that names the file, and
	// what was asked for (Card.Text) first.
	Card *Card `json:"card,omitempty"`
}

// The kinds of Card.
const (
	CardTask       = "task"        // what the agent started with
	CardFeedback   = "feedback"    // PR comments (Items), merge conflicts (Base), or both
	CardChecks     = "checks"      // failed checks on the PR
	CardReview     = "review"      // a reviewer's findings
	CardSelfReview = "self_review" // hagos ship asks for the self review
	CardPRText     = "pr_text"     // hagos ship asks for the PR text
	CardPicks      = "picks"       // notes from the element picker
	CardComments   = "comments"    // your comments on lines of the diff
)

// Card is what a prompt Hagos wrote is about, read from the file the prompt
// names. The app shows it in place of the instructions. An app that does
// not know the kind shows the message's text.
type Card struct {
	Kind  string     `json:"kind"`
	Text  string     `json:"text,omitempty"` // a task: what you asked for; a review: the verdict
	URL   string     `json:"url,omitempty"`  // the pull request
	Base  string     `json:"base,omitempty"` // the branch the PR has merge conflicts with
	Items []CardItem `json:"items,omitempty"`
	More  int        `json:"more,omitempty"` // items left out
}

// CardItem is a PR comment, a finding, a failed check or a note.
type CardItem struct {
	Title     string `json:"title"`
	Severity  string `json:"severity,omitempty"` // high, medium, low
	Where     string `json:"where,omitempty"`
	Text      string `json:"text,omitempty"` // Markdown
	Truncated bool   `json:"truncated,omitempty"`
	URL       string `json:"url,omitempty"`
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
		if m.Card != nil {
			// The slice is the cache's: make a new one.
			msgs[i].Shots = nil
			for _, name := range m.Shots {
				if HasUpload(ag.Cwd, name) {
					msgs[i].Shots = append(msgs[i].Shots, name)
				}
			}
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
