// Package connect is what a hub and hagos-connect say to each other, as JSON
// over HTTPS. The hub logs in with a GitHub user token from the login App
// (Info), as a Bearer token.
//
//	GET  /v1/info    → Info, for anyone
//	GET  /v1/whoami  → Me
//	POST /v1/repos   Repos → Repos: those of them the App reaches
//	POST /v1/next    Hub → Event, or 204 when none came in a while
//	POST /v1/take    Take → 204
//	POST /v1/react   React → 204
//	POST /v1/refuse  Refuse → 204
//	POST /v1/answer  Answer → 204, or 404 from a Connect that is older
//	POST /v1/forget  Hub → 204
//
// An error is a line of text, with a status that is not 2xx. 409 on take
// says that the hub does not have the event any more, and must not do the
// work. 410 on react, refuse and answer says that another try is no use.
package connect

import "time"

// Info is what a hub needs before the login.
type Info struct {
	ClientID string `json:"client_id"` // of the login App, for the device flow
	App      string `json:"app"`       // the slug of the bot: hagos-bot
}

// Me is who the hub is logged in as.
type Me struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
}

// MaxRepos is the most repos in one question.
const MaxRepos = 50

// Repos is names of repos, as owner/name.
type Repos struct {
	Repos []string `json:"repos"`
}

// Hub names one hub of the user, with a random ID it made itself.
type Hub struct {
	Hub string `json:"hub"`
}

// The kinds of an Event.
const (
	Issue         = "issue"          // a mention in the issue's own text
	Comment       = "comment"        // a mention in a comment, also on a PR
	Review        = "review"         // a mention in a PR's review
	ReviewComment = "review_comment" // a mention in a comment on a PR's code
	Label         = "label"          // someone put the label LabelName on an issue
)

// LabelName is the label on an issue that is a request too: an App can't be
// assigned.
const LabelName = "hagos"

// Event is a mention or a label by the hub's user. It has no text: the hub
// reads that on GitHub itself, and trusts nothing else in here.
type Event struct {
	ID     string    `json:"id"`
	Kind   string    `json:"kind"`
	Repo   string    `json:"repo"` // owner/name
	Number int       `json:"number"`
	Node   string    `json:"node"` // the GraphQL ID of the comment, or of the issue
	At     time.Time `json:"at"`   // when Connect heard of it
	// Ticket lets the hub answer the event for TicketAge.
	Ticket string `json:"ticket"`
}

// TicketAge is how long a hub may answer an event.
const TicketAge = 30 * 24 * time.Hour

// Take says if the hub takes the event: it does when it has the repo. An
// event it takes does not come again. One it does not take goes to the
// user's next hub.
type Take struct {
	Hub   string `json:"hub"`
	Event string `json:"event"`
	Mine  bool   `json:"mine"`
}

// React puts a reaction on what the ticket is for: EYES, ROCKET or CONFUSED,
// as GraphQL names them.
type React struct {
	Ticket  string `json:"ticket"`
	Content string `json:"content"`
}

// Refuse posts a fixed answer: a code from ourapp.Code.
type Refuse struct {
	Ticket string `json:"ticket"`
	Code   string `json:"code"`
}

// MaxAnswer is how long the text of an Answer may be, in bytes.
const MaxAnswer = 20_000

// Answer posts what an agent of the hub answers to a question, once for an
// event. The comment says for whom (ourapp.Reply).
type Answer struct {
	Ticket string `json:"ticket"`
	Text   string `json:"text"`
}
