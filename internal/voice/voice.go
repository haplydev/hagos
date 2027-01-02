// Package voice is a call with Hagos: you talk, and it looks at your agents
// and starts work. It has three parts that do not know each other, so each
// can be swapped alone:
//
//   - A Provider is the voice: it hears you and talks (gptlive.go).
//   - A Brain is the model that picks the commands (brain.go).
//   - Commands are what it can do. The phone app's server makes them
//     (internal/phone/call.go).
//
// Call (call.go) ties them together, with the limits. The phone talks only
// to the hub, in the words of this file, never in a provider's own.
//
// To add a voice: write a Provider, and put it in Providers. When its sound
// goes another way than WebRTC, phone/call.html also needs that way, under
// the same name as Media.Type.
package voice

import (
	"context"
	"fmt"
	"strings"

	"github.com/haplydev/hagos/internal/config"
)

// Media is one side of how the sound goes between the phone and the voice.
type Media struct {
	Type string `json:"type"` // WebRTC
	SDP  string `json:"sdp,omitempty"`
}

// WebRTC is the Media.Type where the sound goes straight between the phone
// and the provider: the phone sends an SDP offer, and gets an SDP answer.
const WebRTC = "webrtc"

// Provider is a voice you can talk with.
type Provider interface {
	// Media is the Media.Type it needs.
	Media() string
	// Check asks the provider whether the key and the model work. It costs
	// nothing.
	Check(ctx context.Context) error
	// Start starts a session for the phone that sent offer.
	Start(ctx context.Context, offer Media, setup Setup) (Session, error)
}

// Setup is what the voice is told before it starts.
type Setup struct {
	Instructions string
	Greeting     string // what to do first, before you have said anything
}

// Session is one conversation with a Provider.
type Session interface {
	// Answer is for the phone, and ID is for the log.
	Answer() Media
	ID() string
	// Events is closed after the Ended event, which always comes.
	Events() <-chan Event
	// Say gives the voice something to tell you, in its own words. ask is
	// the Event.Ask it answers, or "" for news.
	Say(ctx context.Context, ask, text string) error
	// Close hangs up. The Ended event still comes after it.
	Close()
}

// The kinds of Event.
const (
	Started = "started"
	Heard   = "heard" // a piece of what you said (Text)
	Said    = "said"  // a piece of what the voice said (Text)
	Asked   = "asked" // the voice wants something done (Ask)
	Used    = "used"  // how long the provider counts so far (Seconds)
	Problem = "problem"
	Ended   = "ended" // it is over (Text: why; "" when one side hung up)
)

// Event is something that happened in a Session.
type Event struct {
	Kind    string
	Text    string
	Ask     string
	Seconds float64
}

// Providers are the voices there are, by their name in [voice] provider.
var Providers = map[string]func(config.VoiceConfig) (Provider, error){
	"gpt-live": newGPTLive,
}

// NewProvider is the voice cfg names.
func NewProvider(cfg config.VoiceConfig) (Provider, error) {
	newVoice, ok := Providers[cfg.Provider]
	if !ok {
		return nil, fmt.Errorf("[voice] provider %q is none of: %s", cfg.Provider, strings.Join(config.SortedKeys(Providers), ", "))
	}
	return newVoice(cfg)
}
