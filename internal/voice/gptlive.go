package voice

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/haplydev/hagos/internal/config"
)

// GPT-Live (https://developers.openai.com/api/docs/guides/live). The hub
// sends the phone's offer with the API key, so the phone never sees the key,
// and the sound goes straight between the phone and OpenAI. The hub joins
// the same session with a WebSocket, the sideband: there it reads what is
// said, and sends what the voice must tell you. With "client" delegation the
// voice only says that it wants something done; what, is ours to find out
// (Call).

const (
	gptLiveModel = "gpt-live-1.2"
	// gptLiveMax is the most we send in one append. OpenAI takes 500
	// tokens, and a token can be less than three letters in Norwegian.
	gptLiveMax = 1000
	// gptLiveRead is the biggest event we read. The sideband also gets a
	// copy of the sound, which we throw away.
	gptLiveRead = 8 << 20
)

// Tests make these shorter.
var (
	gptLiveJoin  = 15 * time.Second // to join a session, also again after the connection broke
	gptLiveRetry = 500 * time.Millisecond
	gptLiveClose = 5 * time.Second // for the last event after we hang up
)

type gptLive struct {
	cfg  config.VoiceConfig
	key  string
	base string // https://api.openai.com/v1; tests replace it
}

func newGPTLive(cfg config.VoiceConfig) (Provider, error) {
	key, err := readKey(OpenAI)
	if err != nil {
		return nil, err
	}
	cfg.Model = config.FirstNonEmpty(cfg.Model, gptLiveModel)
	return &gptLive{cfg: cfg, key: key, base: openAIURL}, nil
}

func (g *gptLive) Media() string { return WebRTC }

func (g *gptLive) Check(ctx context.Context) error {
	return g.call(ctx, http.MethodGet, "/models/"+url.PathEscape(g.cfg.Model), nil, nil)
}

func (g *gptLive) Start(ctx context.Context, offer Media, setup Setup) (Session, error) {
	if offer.Type != WebRTC || strings.TrimSpace(offer.SDP) == "" {
		return nil, errors.New("GPT-Live needs a WebRTC offer")
	}

	session := map[string]any{
		"model":        g.cfg.Model,
		"instructions": setup.Instructions,
		"delegation":   map[string]any{"type": "client"},
		// Only the hub reads the events and steers the session.
		"client": map[string]any{"data_channel": map[string]any{
			"allowed_client_events": []string{}, "allowed_server_events": []string{},
		}},
	}
	if g.cfg.Voice != "" {
		session["audio"] = map[string]any{"output": map[string]any{"voice": g.cfg.Voice}}
	}
	if setup.Greeting != "" {
		session["input"] = []any{map[string]any{
			"type": "message", "role": "developer",
			"content": []any{map[string]any{"type": "input_text", "text": setup.Greeting}},
		}}
	}

	var made struct {
		Session   struct{ ID string }
		Transport Media
	}
	err := g.call(ctx, http.MethodPost, "/live/sessions", map[string]any{"session": session, "transport": offer}, &made)
	if err != nil {
		return nil, err
	}
	if made.Session.ID == "" || made.Transport.SDP == "" {
		return nil, errors.New("OpenAI started no call: its answer has no session")
	}

	run, stop := context.WithCancel(context.Background())
	s := &gptSession{gptLive: g, id: made.Session.ID, answer: made.Transport, events: make(chan Event, 64),
		run: run, stop: stop, closing: make(chan struct{})}
	go s.read()
	return s, nil
}

// call sends one request to OpenAI. Errors never have the key in them.
func (g *gptLive) call(ctx context.Context, method, path string, body, into any) error {
	return openAICall(ctx, method, g.base+path, g.key, body, into)
}

type gptSession struct {
	*gptLive
	id     string
	answer Media
	events chan Event

	run     context.Context // ends when the session is over for us
	stop    context.CancelFunc
	closing chan struct{} // closed when we hang up
	once    sync.Once

	mu   sync.Mutex
	conn *websocket.Conn // nil while we (re)connect
	sent int
}

func (s *gptSession) Answer() Media        { return s.answer }
func (s *gptSession) ID() string           { return s.id }
func (s *gptSession) Events() <-chan Event { return s.events }

// gptEvent has the fields of all the events we use.
type gptEvent struct {
	Type       string `json:"type"`
	EventID    string `json:"event_id"`
	Delta      string `json:"delta"`
	Delegation struct {
		ID string `json:"id"`
	} `json:"delegation"`
	Usage struct {
		Seconds float64 `json:"seconds"`
	} `json:"usage"`
	Reason string `json:"reason"`
	Error  struct {
		Message string `json:"message"`
	} `json:"error"`
}

// read joins the session and passes its events on, until it is over. When
// the connection breaks it joins again: OpenAI then sends the last 3 seconds
// again, so an event we had is skipped.
func (s *gptSession) read() {
	defer close(s.events)
	defer s.stop()

	seen := newSeen(1000)
	for {
		conn, err := s.join()
		if err != nil {
			why := "the hub could not join the call: " + err.Error()
			if s.hungUp() {
				why = ""
			} else {
				s.hangUpOutside()
			}
			s.events <- Event{Kind: Ended, Text: why}
			return
		}

		over := s.readFrom(conn, seen)
		s.mu.Lock()
		s.conn = nil
		s.mu.Unlock()
		_ = conn.CloseNow()
		if over {
			return
		}
		if s.hungUp() {
			s.events <- Event{Kind: Ended}
			return
		}
	}
}

// join opens the sideband. OpenAI can answer 503 while the phone connects.
func (s *gptSession) join() (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(s.run, gptLiveJoin)
	defer cancel()

	// ws:// for http:// and wss:// for https://.
	addr := "ws" + strings.TrimPrefix(s.base, "http") + "/live/sessions/" + url.PathEscape(s.id) + "/attach"
	for {
		conn, resp, err := websocket.Dial(ctx, addr, &websocket.DialOptions{
			HTTPClient: httpClient,
			HTTPHeader: http.Header{"Authorization": {"Bearer " + s.key}},
		})
		if err == nil {
			conn.SetReadLimit(gptLiveRead)
			s.mu.Lock()
			s.conn = conn
			s.mu.Unlock()
			return conn, nil
		}
		if resp != nil && resp.StatusCode >= 400 && resp.StatusCode < 500 && resp.StatusCode != http.StatusTooManyRequests {
			return nil, fmt.Errorf("OpenAI answered %s", resp.Status)
		}

		select {
		case <-ctx.Done():
			return nil, errors.New("OpenAI did not answer in time")
		case <-s.closing:
			return nil, errors.New("hung up")
		case <-time.After(gptLiveRetry):
		}
	}
}

// readFrom passes on the events of one connection. over is true after the
// last event, and false when the connection broke.
func (s *gptSession) readFrom(conn *websocket.Conn, seen *seenIDs) (over bool) {
	for {
		_, data, err := conn.Read(s.run)
		if err != nil {
			return false
		}
		var ev gptEvent
		if json.Unmarshal(data, &ev) != nil || seen.before(ev.EventID) {
			continue
		}

		switch ev.Type {
		case "session.started":
			s.events <- Event{Kind: Started}
		case "session.input_transcript.delta":
			s.events <- Event{Kind: Heard, Text: ev.Delta}
		case "session.output_transcript.delta":
			s.events <- Event{Kind: Said, Text: ev.Delta}
		case "session.delegation.created":
			s.events <- Event{Kind: Asked, Ask: ev.Delegation.ID}
		case "session.usage.updated":
			s.events <- Event{Kind: Used, Seconds: ev.Usage.Seconds}
		case "error":
			s.events <- Event{Kind: Problem, Text: config.Truncate(ev.Error.Message, 300)}
		case "session.closed":
			s.events <- Event{Kind: Used, Seconds: ev.Usage.Seconds}
			s.events <- Event{Kind: Ended, Text: gptReason(ev.Reason)}
			return true
		}
	}
}

// gptReason is why OpenAI ended the call, for you. "" when you or the hub
// hung up.
func gptReason(reason string) string {
	switch reason {
	case "close_requested", "remote_hangup":
		return ""
	case "expired":
		return "the call was as long as OpenAI allows"
	case "content":
		return "OpenAI's safety filter ended the call"
	case "connection_lost":
		return "the phone lost the connection"
	}
	return config.FirstNonEmpty(reason, "OpenAI ended the call")
}

func (s *gptSession) Say(ctx context.Context, ask, text string) error {
	var id any // null: news, not the answer to something
	if ask != "" {
		id = ask
	}
	return s.send(ctx, map[string]any{
		"type": "session.commentary.append", "delegation_id": id, "content": config.Truncate(text, gptLiveMax),
	})
}

func (s *gptSession) send(ctx context.Context, event map[string]any) error {
	s.mu.Lock()
	conn := s.conn
	s.sent++
	event["event_id"] = fmt.Sprintf("hagos_%d", s.sent)
	s.mu.Unlock()
	if conn == nil {
		return errors.New("the hub is not connected to the call now")
	}

	data, err := json.Marshal(event)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return conn.Write(ctx, websocket.MessageText, data)
}

func (s *gptSession) hungUp() bool {
	select {
	case <-s.closing:
		return true
	default:
		return false
	}
}

// Close asks OpenAI to end the session, which gives the last event. When
// that does not come, we stop reading.
func (s *gptSession) Close() {
	s.once.Do(func() {
		close(s.closing)
		time.AfterFunc(gptLiveClose, s.stop)
		go func() {
			if s.send(s.run, map[string]any{"type": "session.close"}) == nil {
				return
			}
			s.hangUpOutside()
		}()
	})
}

// hangUpOutside ends the session without the sideband, so nobody pays for a
// call the hub cannot see. When it fails, the phone still hangs up: it sees
// that the call is over for the hub.
func (s *gptSession) hangUpOutside() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = s.call(ctx, http.MethodPost, "/live/sessions/"+url.PathEscape(s.id)+"/hangup", nil, nil)
}

// seenIDs remembers the last event IDs.
type seenIDs struct {
	ids  map[string]bool
	last []string
	next int
}

func newSeen(n int) *seenIDs { return &seenIDs{ids: map[string]bool{}, last: make([]string, n)} }

// before tells whether id came before, and remembers it. An event with no
// ID is never one that came before.
func (s *seenIDs) before(id string) bool {
	if id == "" {
		return false
	}
	if s.ids[id] {
		return true
	}
	delete(s.ids, s.last[s.next])
	s.last[s.next], s.ids[id] = id, true
	s.next = (s.next + 1) % len(s.last)
	return false
}
