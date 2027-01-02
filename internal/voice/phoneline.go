package voice

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// PhoneLine is how the phone calls the hub. It has one call at a time.
type PhoneLine struct {
	// Config is [voice] now, so a change works from the next call.
	Config func() (config.VoiceConfig, error)
	// Commands makes what a call can do. Each call gets its own.
	Commands func() []Command

	starting sync.Mutex // one start at a time
	mu       sync.Mutex
	call     *Call // the last one; nil: none yet

	// Tests replace these.
	provider func(config.VoiceConfig) (Provider, error)
	brain    func(config.VoiceConfig) (Brain, error)
	minutes  minutes
}

// ErrNoCall is for a call the hub does not know: it ended long ago, or the
// watch service started again.
var ErrNoCall = errors.New("this call is over")

// Ready is what the phone must know before it calls.
type Ready struct {
	On    bool   `json:"on"`
	Why   string `json:"why,omitempty"`   // why not
	Media string `json:"media,omitempty"` // the Media.Type to send
	Left  int    `json:"left"`            // minutes, this month
}

// Ready tells whether you can call now. It asks no one outside this machine.
func (l *PhoneLine) Ready() Ready {
	p, _, _, left, err := l.parts()
	if err != nil {
		return Ready{Why: err.Error()}
	}
	return Ready{On: true, Media: p.Media(), Left: int(left.Minutes())}
}

// On tells whether calls are set up, also when this month's minutes are
// used. It asks no one outside this machine.
func (l *PhoneLine) On() bool {
	_, _, _, err := l.setUp()
	return err == nil
}

// setUp gives the voice and the brain the config names now.
func (l *PhoneLine) setUp() (p Provider, b Brain, cfg config.VoiceConfig, err error) {
	if cfg, err = l.Config(); err != nil {
		return
	}
	newVoice, newMind := l.provider, l.brain
	if newVoice == nil {
		newVoice, newMind = NewProvider, NewBrain
	}
	if p, err = newVoice(cfg); err != nil {
		return
	}
	b, err = newMind(cfg)
	return
}

// parts are what setUp gives, and how long you can still talk this month.
func (l *PhoneLine) parts() (p Provider, b Brain, cfg config.VoiceConfig, left time.Duration, err error) {
	if p, b, cfg, err = l.setUp(); err != nil {
		return
	}

	used, err := l.count().used()
	if err != nil {
		return
	}
	left = time.Duration(cfg.MonthlyMinutes)*time.Minute - used
	if left <= 0 {
		err = fmt.Errorf("you have talked %s this month, which is the limit (monthly_minutes in [voice])", config.Plural(int(used.Minutes()), "minute"))
	}
	return
}

func (l *PhoneLine) count() *minutes {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.minutes.now == nil {
		l.minutes.now = time.Now
	}
	return &l.minutes
}

// Start starts a call for the phone that sent offer. A call that is still on
// ends first: there is only you, so you called again (a page that was
// reloaded, another phone).
func (l *PhoneLine) Start(ctx context.Context, offer Media) (id string, answer Media, err error) {
	l.starting.Lock()
	defer l.starting.Unlock()

	if old := l.current(); old != nil {
		old.Hangup()
		select {
		case <-old.Done():
		case <-ctx.Done():
			return "", Media{}, errors.New("the last call did not end; try again")
		}
	}

	p, b, cfg, left, err := l.parts()
	if err != nil {
		return "", Media{}, err
	}
	commands := l.Commands()
	s, err := p.Start(ctx, offer, voiceSetup(cfg.Language, commands))
	if err != nil {
		return "", Media{}, err
	}

	c := newCall(s, b, commands, left, l.count())
	l.mu.Lock()
	l.call = c
	l.mu.Unlock()
	return s.ID(), s.Answer(), nil
}

func (l *PhoneLine) current() *Call {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.call
}

// Look is call id as the phone sees it.
func (l *PhoneLine) Look(id string) (State, error) {
	c := l.current()
	if c == nil || c.session.ID() != id {
		return State{}, ErrNoCall
	}
	return c.Look(), nil
}

// Hangup ends call id. One that is over already is fine.
func (l *PhoneLine) Hangup(id string) {
	if c := l.current(); c != nil && c.session.ID() == id {
		c.Hangup()
	}
}
