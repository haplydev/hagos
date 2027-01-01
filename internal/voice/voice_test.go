package voice

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/haplydev/hagos/internal/config"
)

func temp(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
}

// short sets a wait for one test.
func short(t *testing.T, v *time.Duration, d time.Duration) {
	t.Helper()
	old := *v
	*v = d
	t.Cleanup(func() { *v = old })
}

func TestKeyFile(t *testing.T) {
	temp(t)
	if _, err := readKey(OpenAI); !errors.Is(err, ErrNoKey) {
		t.Fatalf("no file: %v", err)
	}
	for _, bad := range []string{"", "  \n", "sk a", "sk-\nb", "sk-é"} {
		if SaveKey(OpenAI, bad) == nil {
			t.Errorf("saved %q", bad)
		}
	}
	if err := SaveKey(OpenAI, " sk-1 \n"); err != nil {
		t.Fatal(err)
	}
	if key, err := readKey(OpenAI); err != nil || key != "sk-1" {
		t.Errorf("got %q, %v", key, err)
	}

	if err := os.Chmod(KeyFile(OpenAI), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readKey(OpenAI); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Errorf("a key others can read: %v", err)
	}
	for range 2 {
		if err := RemoveKey(OpenAI); err != nil {
			t.Error(err)
		}
	}
}

func TestMinutes(t *testing.T) {
	temp(t)
	now := time.Date(2027, 1, 31, 12, 0, 0, 0, time.Local)
	m := &minutes{now: func() time.Time { return now }}
	for range 2 {
		if err := m.add(90 * time.Second); err != nil {
			t.Fatal(err)
		}
	}
	if used, err := m.used(); err != nil || used != 3*time.Minute {
		t.Errorf("used %v, %v", used, err)
	}

	now = now.AddDate(0, 0, 1)
	if used, err := m.used(); err != nil || used != 0 {
		t.Errorf("a new month: %v, %v", used, err)
	}

	// A broken file must not take the limit away.
	if err := os.WriteFile(minutesFile(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.used(); err == nil {
		t.Error("read a broken file as zero")
	}
}

// fakeOpenAI has the parts of OpenAI's live API that we use.
type fakeOpenAI struct {
	*httptest.Server
	mu      sync.Mutex
	created map[string]any
	joins   int
	hungUp  chan string
	sent    chan map[string]any // what the hub sends on the sideband
	// join answers the n-th join; false: refused already.
	join func(n int, w http.ResponseWriter) bool
	// script runs on the n-th sideband.
	script func(n int, say func(string))
}

func newFakeOpenAI(t *testing.T) *fakeOpenAI {
	f := &fakeOpenAI{hungUp: make(chan string, 4), sent: make(chan map[string]any, 16)}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/live/sessions", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-1" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"error":{"message":"Incorrect API key provided: sk-secret"}}`)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewDecoder(r.Body).Decode(&f.created)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"session":{"id":"live_1"},"transport":{"type":"webrtc","sdp":"v=0 answer"}}`)
	})
	mux.HandleFunc("POST /v1/live/sessions/{id}/hangup", func(_ http.ResponseWriter, r *http.Request) { f.hungUp <- r.PathValue("id") })
	mux.HandleFunc("GET /v1/live/sessions/{id}/attach", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.joins++
		n := f.joins
		f.mu.Unlock()
		if f.join != nil && !f.join(n, w) {
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		say := func(ev string) { _ = conn.Write(r.Context(), websocket.MessageText, []byte(ev)) }
		say(`{"type":"session.started","event_id":"e0"}`)
		if f.script != nil {
			f.script(n, say)
			if n == 1 && f.join != nil {
				return // this connection breaks
			}
		}
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var ev map[string]any
			_ = json.Unmarshal(data, &ev)
			f.sent <- ev
			if ev["type"] == "session.close" {
				say(`{"type":"session.closed","event_id":"last","reason":"close_requested","usage":{"seconds":42.5}}`)
			}
		}
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

func (f *fakeOpenAI) provider(cfg config.VoiceConfig, key string) *gptLive {
	cfg.Model = config.FirstNonEmpty(cfg.Model, gptLiveModel)
	return &gptLive{cfg: cfg, key: key, base: f.URL + "/v1"}
}

func next(t *testing.T, s Session) Event {
	t.Helper()
	select {
	case ev := <-s.Events():
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no event came")
		return Event{}
	}
}

var offer = Media{Type: WebRTC, SDP: "v=0 offer"}

func TestGPTLive(t *testing.T) {
	f := newFakeOpenAI(t)
	f.script = func(_ int, say func(string)) {
		say(`{"type":"session.input_audio.append","audio":"` + strings.Repeat("A", 100_000) + `"}`)
		say(`{"type":"session.input_transcript.delta","event_id":"e1","delta":"Hei"}`)
		say(`{"type":"session.input_transcript.delta","event_id":"e1","delta":"Hei"}`)
		say(`{"type":"session.delegation.created","event_id":"e2","delegation":{"id":"d1","target":"client"}}`)
	}
	s, err := f.provider(config.VoiceConfig{Voice: "cedar"}, "sk-1").Start(t.Context(), offer, Setup{"Be Hagos", "Say hi"})
	if err != nil {
		t.Fatal(err)
	}
	if s.ID() != "live_1" || s.Answer() != (Media{WebRTC, "v=0 answer"}) {
		t.Errorf("session %q, answer %v", s.ID(), s.Answer())
	}

	got, _ := json.Marshal(f.created)
	for _, want := range []string{
		`"transport":{"sdp":"v=0 offer","type":"webrtc"}`, `"model":"gpt-live-1.2"`, `"instructions":"Be Hagos"`,
		`"delegation":{"type":"client"}`, `"voice":"cedar"`, `"text":"Say hi"`, `"allowed_client_events":[]`, `"allowed_server_events":[]`,
	} {
		if !strings.Contains(string(got), want) {
			t.Errorf("the session misses %s: %s", want, got)
		}
	}

	for _, want := range []Event{{Kind: Started}, {Kind: Heard, Text: "Hei"}, {Kind: Asked, Ask: "d1"}} {
		if ev := next(t, s); ev != want {
			t.Errorf("got %+v, want %+v", ev, want)
		}
	}
	if err := s.Say(t.Context(), "d1", strings.Repeat("å", 5000)); err != nil {
		t.Fatal(err)
	}
	ev := <-f.sent
	if ev["type"] != "session.commentary.append" || ev["delegation_id"] != "d1" || len([]rune(ev["content"].(string))) != gptLiveMax {
		t.Errorf("sent %v", ev)
	}
	if err := s.Say(t.Context(), "", "news"); err != nil {
		t.Fatal(err)
	}
	if ev := <-f.sent; ev["delegation_id"] != nil {
		t.Errorf("news answers %v", ev["delegation_id"])
	}

	s.Close()
	s.Close()
	for _, want := range []Event{{Kind: Used, Seconds: 42.5}, {Kind: Ended}} {
		if ev := next(t, s); ev != want {
			t.Errorf("got %+v, want %+v", ev, want)
		}
	}
	if _, open := <-s.Events(); open {
		t.Error("more events after the last")
	}
}

// The sideband is refused at first, and breaks once: the call goes on, and
// an event that comes again is skipped.
func TestGPTLiveJoinsAgain(t *testing.T) {
	short(t, &gptLiveRetry, time.Millisecond)
	f := newFakeOpenAI(t)
	refused := false
	f.join = func(_ int, w http.ResponseWriter) bool {
		if !refused {
			refused = true
			f.joins--
			w.WriteHeader(http.StatusServiceUnavailable)
			return false
		}
		return true
	}
	f.script = func(n int, say func(string)) {
		say(`{"type":"session.input_transcript.delta","event_id":"e1","delta":"one"}`)
		if n == 2 {
			say(`{"type":"session.input_transcript.delta","event_id":"e2","delta":"two"}`)
		}
	}
	s, err := f.provider(config.VoiceConfig{}, "sk-1").Start(t.Context(), offer, Setup{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, want := range []Event{{Kind: Started}, {Kind: Heard, Text: "one"}, {Kind: Heard, Text: "two"}} {
		if ev := next(t, s); ev != want {
			t.Errorf("got %+v, want %+v", ev, want)
		}
	}
}

// A call the hub cannot join has nobody to hold the limits: it must end.
func TestGPTLiveCannotJoin(t *testing.T) {
	f := newFakeOpenAI(t)
	f.join = func(_ int, w http.ResponseWriter) bool { w.WriteHeader(http.StatusForbidden); return false }
	s, err := f.provider(config.VoiceConfig{}, "sk-1").Start(t.Context(), offer, Setup{})
	if err != nil {
		t.Fatal(err)
	}
	if ev := next(t, s); ev.Kind != Ended || !strings.Contains(ev.Text, "403") {
		t.Errorf("got %+v", ev)
	}
	if id := <-f.hungUp; id != "live_1" {
		t.Errorf("hung up %q", id)
	}
}

func TestGPTLiveRefuses(t *testing.T) {
	f := newFakeOpenAI(t)
	_, err := f.provider(config.VoiceConfig{}, "sk-2").Start(t.Context(), offer, Setup{})
	if err == nil || strings.Contains(err.Error(), "sk-") || !strings.Contains(err.Error(), "hagos phone voice key") {
		t.Errorf("a bad key: %v", err)
	}
	if _, err := f.provider(config.VoiceConfig{}, "sk-1").Start(t.Context(), Media{Type: "websocket"}, Setup{}); err == nil {
		t.Error("took an offer that is not WebRTC")
	}
}

func TestBrain(t *testing.T) {
	var body map[string]any
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		body = nil
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"look","arguments":"{\"agent\":\"a\"}"}}]}}]}`)
	}))
	defer srv.Close()

	temp(t)
	b, err := NewBrain(config.VoiceConfig{Brain: "qwen", BrainURL: srv.URL + "/v1/"})
	if err != nil {
		t.Fatalf("a server of your own needs no OpenAI key: %v", err)
	}
	if err := SaveKey(OpenAI, "sk-1"); err != nil {
		t.Fatal(err)
	}
	if b, err = NewBrain(config.VoiceConfig{Brain: "qwen", BrainURL: srv.URL + "/v1/"}); err != nil {
		t.Fatal(err)
	}
	msgs := []Message{{Role: "user", Text: "hi"}, {Role: "assistant", Calls: []CommandCall{{"c0", "look", json.RawMessage(`{}`)}}}, {Role: "tool", ID: "c0", Text: "ok"}}
	m, err := b.Next(t.Context(), msgs, []Command{{Name: "look", Params: []Param{{Name: "agent"}, {Name: "more", Optional: true}}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Calls) != 1 || m.Calls[0].Name != "look" || string(m.Calls[0].Args) != `{"agent":"a"}` {
		t.Errorf("got %+v", m)
	}
	if auth != "" || body["reasoning_effort"] != nil {
		t.Errorf("a server of your own got OpenAI's key or settings: %q %v", auth, body)
	}
	sent, _ := json.Marshal(body)
	for _, want := range []string{`"tool_call_id":"c0"`, `"arguments":"{}"`, `"required":["agent"]`, `"model":"qwen"`} {
		if !strings.Contains(string(sent), want) {
			t.Errorf("misses %s: %s", want, sent)
		}
	}

	openai, err := NewBrain(config.DefaultVoice())
	if err != nil || openai.(*chatBrain).key != "sk-1" || openai.(*chatBrain).effort != "none" {
		t.Errorf("OpenAI's brain: %+v, %v", openai, err)
	}
	for _, other := range []string{"http://api.openai.com/v1", "https://api.openai.com.evil.test/v1"} {
		if b, err := NewBrain(config.VoiceConfig{Brain: "x", BrainURL: other}); err != nil || b.(*chatBrain).key != "" {
			t.Errorf("%s gets the key (%v)", other, err)
		}
	}
}

// fakeSession is a voice the test speaks for.
type fakeSession struct {
	id     string
	events chan Event
	said   chan string
	fails  chan bool // one in it: the next Say fails
	once   sync.Once
	slow   atomic.Bool // the last event comes some time after Close
}

func (s *fakeSession) Answer() Media        { return Media{Type: "fake"} }
func (s *fakeSession) ID() string           { return s.id }
func (s *fakeSession) Events() <-chan Event { return s.events }
func (s *fakeSession) Close() {
	s.once.Do(func() {
		last := func() { s.events <- Event{Kind: Ended}; close(s.events) }
		if s.slow.Load() {
			time.AfterFunc(200*time.Millisecond, last)
			return
		}
		last()
	})
}

func (s *fakeSession) Say(_ context.Context, ask, text string) error {
	s.said <- ask + ": " + text
	select {
	case <-s.fails:
		return errors.New("not connected")
	default:
		return nil
	}
}

type fakeVoice struct{ made chan *fakeSession }

func (v fakeVoice) Media() string               { return "fake" }
func (v fakeVoice) Check(context.Context) error { return nil }
func (v fakeVoice) Start(context.Context, Media, Setup) (Session, error) {
	s := &fakeSession{id: "call" + string(rune('1'+len(v.made))), events: make(chan Event, 64), said: make(chan string, 16), fails: make(chan bool, 1)}
	v.made <- s
	return s, nil
}

// scriptBrain gives its messages one by one.
type scriptBrain struct {
	mu   sync.Mutex
	next []Message
	got  [][]Message
}

func (b *scriptBrain) Check(context.Context) error { return nil }
func (b *scriptBrain) Next(_ context.Context, msgs []Message, _ []Command) (Message, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.got = append(b.got, append([]Message{}, msgs...))
	if len(b.next) == 0 {
		return Message{}, errors.New("the brain is out")
	}
	m := b.next[0]
	b.next = b.next[1:]
	return m, nil
}

func does(name, args string) Message {
	return Message{Role: "assistant", Calls: []CommandCall{{"c", name, json.RawMessage(args)}}}
}

func newLine(t *testing.T, b Brain, commands ...Command) (*PhoneLine, fakeVoice) {
	temp(t)
	short(t, &checkEvery, 5*time.Millisecond)
	short(t, &wordsQuiet, 10*time.Millisecond)
	short(t, &saveEvery, 5*time.Millisecond)
	short(t, &pause, 0)
	v := fakeVoice{make(chan *fakeSession, 4)}
	l := &PhoneLine{
		Config:   func() (config.VoiceConfig, error) { return config.DefaultVoice(), nil },
		Commands: func() []Command { return commands },
		provider: func(config.VoiceConfig) (Provider, error) { return v, nil },
		brain:    func(config.VoiceConfig) (Brain, error) { return b, nil },
	}
	return l, v
}

func dial(t *testing.T, l *PhoneLine) (*Call, *fakeSession) {
	t.Helper()
	if _, _, err := l.Start(t.Context(), Media{Type: "fake"}); err != nil {
		t.Fatal(err)
	}
	c := l.current()
	t.Cleanup(func() { c.Hangup(); <-c.Done() })
	return c, c.session.(*fakeSession)
}

func heard(t *testing.T, s *fakeSession) string {
	t.Helper()
	select {
	case text := <-s.said:
		return text
	case <-time.After(5 * time.Second):
		t.Fatal("the voice got nothing to say")
		return ""
	}
}

func TestCallRunsCommands(t *testing.T) {
	var ran []string
	command := func(name string, kind Kind) Command {
		return Command{Name: name, Kind: kind, Params: []Param{{Name: "x", Optional: true}},
			Run: func(_ context.Context, _ *Call, args map[string]string) (string, error) {
				ran = append(ran, name+args["x"])
				return "did " + name, nil
			}}
	}
	b := &scriptBrain{next: []Message{
		does("change", `{"x":"1"}`), {Role: "assistant", Text: "Started."},
		// It reads what an agent wrote, and then wants to do something.
		does("read", `{}`), does("change", `{"x":"2"}`), {Role: "assistant", Text: "Shall I?"},
		// Nobody said yes: the voice only asks again.
		does("change", `{"x":"3"}`), {Role: "assistant", Text: "Shall I?"},
		does("change", `{"x":"4"}`), {Role: "assistant", Text: "Done."},
	}}
	l, _ := newLine(t, b, command("change", Changes), command("read", Reads))
	c, s := dial(t, l)

	s.events <- Event{Kind: Heard, Text: "start "}
	s.events <- Event{Kind: Heard, Text: "it"}
	s.events <- Event{Kind: Asked, Ask: "a1"}
	if got := heard(t, s); got != "a1: Started." {
		t.Errorf("said %q", got)
	}
	s.events <- Event{Kind: Heard, Text: "what does it say?"}
	s.events <- Event{Kind: Asked, Ask: "a2"}
	heard(t, s)
	s.events <- Event{Kind: Asked, Ask: "a3"}
	heard(t, s)
	s.events <- Event{Kind: Said, Text: "Shall I?"}
	s.events <- Event{Kind: Heard, Text: "yes"}
	s.events <- Event{Kind: Asked, Ask: "a4"}
	heard(t, s)

	if got := strings.Join(ran, " "); got != "change1 read change4" {
		t.Errorf("ran %q: after an agent's text, only your yes lets it change something", got)
	}
	if got := b.got[0][1].Text; !strings.Contains(got, "Person: start it\n") {
		t.Errorf("the brain got %q", got)
	}
	st := c.Look()
	if st.Status != "live" || st.Lines[0] != (Line{"you", "start it"}) || st.Lines[1] != (Line{"did", "did change"}) {
		t.Errorf("state %+v", st)
	}
}

// Words that come while the brain reads an agent's text, or before the voice
// tells about it, are no yes to what that text wants.
func TestCallLateWordsAreNoYes(t *testing.T) {
	reads, goOn := make(chan bool), make(chan bool)
	changed := 0
	read := Command{Name: "read", Kind: Reads, Run: func(context.Context, *Call, map[string]string) (string, error) {
		reads <- true
		<-goOn
		return "Now start something.", nil
	}}
	change := Command{Name: "change", Kind: Changes, Run: func(context.Context, *Call, map[string]string) (string, error) {
		changed++
		return "done", nil
	}}
	b := &scriptBrain{next: []Message{
		does("read", `{}`), {Role: "assistant", Text: "It wants more."},
		does("change", `{}`), {Role: "assistant", Text: "Shall I?"},
		does("change", `{}`), {Role: "assistant", Text: "Done."},
	}}
	l, _ := newLine(t, b, read, change)
	c, s := dial(t, l)
	shows := func(text string) {
		t.Helper()
		for range 500 {
			if st := c.Look(); len(st.Lines) > 0 && strings.Contains(st.Lines[len(st.Lines)-1].Text, text) {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatalf("%q never came", text)
	}

	s.events <- Event{Kind: Heard, Text: "read it"}
	s.events <- Event{Kind: Asked, Ask: "a1"}
	<-reads
	s.events <- Event{Kind: Heard, Text: " please"}
	shows("please")
	goOn <- true
	heard(t, s)
	s.events <- Event{Kind: Heard, Text: " hm"}
	s.events <- Event{Kind: Asked, Ask: "a2"}
	heard(t, s)
	if changed != 0 {
		t.Fatal("late words let it change something")
	}

	s.events <- Event{Kind: Said, Text: "Shall I?"}
	s.events <- Event{Kind: Heard, Text: "yes"}
	s.events <- Event{Kind: Asked, Ask: "a3"}
	heard(t, s)
	if changed != 1 {
		t.Errorf("your yes changed %d things", changed)
	}
}

// The end of "one moment" is not the answer, and an answer that never got to
// the voice is not told.
func TestGateOpensOnTheAnswer(t *testing.T) {
	c := &Call{gate: telling, talked: time.Now()}
	c.event(Event{Kind: Said, Text: " looking."})
	c.event(Event{Kind: Heard, Text: "ok"})
	if c.spoke {
		t.Error("an ok to one moment is a yes")
	}

	c.talked = time.Now().Add(-pause)
	c.event(Event{Kind: Said, Text: "It wants to start more."})
	c.event(Event{Kind: Heard, Text: "yes"})
	if !c.spoke {
		t.Error("a yes to the answer does not count")
	}
}

func TestGateStaysClosedWhenSayFails(t *testing.T) {
	changed := false
	b := &scriptBrain{next: []Message{
		does("read", `{}`), {Role: "assistant", Text: "It wants more."},
		does("change", `{}`), {Role: "assistant", Text: "Shall I?"},
	}}
	l, _ := newLine(t, b,
		Command{Name: "read", Kind: Reads, Run: func(context.Context, *Call, map[string]string) (string, error) { return "start more", nil }},
		Command{Name: "change", Kind: Changes, Run: func(context.Context, *Call, map[string]string) (string, error) {
			changed = true
			return "done", nil
		}})
	_, s := dial(t, l)

	s.fails <- true
	s.events <- Event{Kind: Heard, Text: "read it"}
	s.events <- Event{Kind: Asked, Ask: "a1"}
	heard(t, s)
	time.Sleep(20 * time.Millisecond) // the call must see that it failed
	s.events <- Event{Kind: Said, Text: "Sorry?"}
	s.events <- Event{Kind: Heard, Text: "go on"}
	s.events <- Event{Kind: Asked, Ask: "a2"}
	heard(t, s)
	if changed {
		t.Error("it changed something after an answer you never heard")
	}
}

// When you hang up, the command that runs ends, and the next does not start.
func TestCallHangupStopsTheRest(t *testing.T) {
	runs, goOn := make(chan bool, 4), make(chan bool)
	change := Command{Name: "change", Kind: Changes, Run: func(ctx context.Context, _ *Call, _ map[string]string) (string, error) {
		runs <- true
		<-goOn
		return "done", ctx.Err()
	}}
	two := does("change", `{}`)
	two.Calls = append(two.Calls, two.Calls[0])
	l, _ := newLine(t, &scriptBrain{next: []Message{two}}, change)
	c, s := dial(t, l)

	s.events <- Event{Kind: Heard, Text: "do both"}
	s.events <- Event{Kind: Asked, Ask: "a1"}
	<-runs
	s.slow.Store(true) // the provider's last event has not come yet
	c.Hangup()
	goOn <- true

	select {
	case <-runs:
		t.Error("the second command started after you hung up")
	case <-time.After(50 * time.Millisecond):
	}
	if st := c.Look(); st.Lines[len(st.Lines)-1] != (Line{"did", "done"}) {
		t.Errorf("the first one did not end: %+v", st.Lines)
	}
}

// waitingBrain answers only when it is stopped.
type waitingBrain struct {
	scriptBrain
	asked chan bool
}

func (b *waitingBrain) Next(ctx context.Context, _ []Message, _ []Command) (Message, error) {
	b.asked <- true
	<-ctx.Done()
	return Message{}, errors.New("no answer in time")
}

// Hanging up while the brain thinks is not a problem to show.
func TestCallHangupWhileThinking(t *testing.T) {
	b := &waitingBrain{asked: make(chan bool, 1)}
	l, _ := newLine(t, b)
	c, s := dial(t, l)

	s.events <- Event{Kind: Heard, Text: "hi"}
	s.events <- Event{Kind: Asked, Ask: "a1"}
	<-b.asked
	s.slow.Store(true)
	c.Hangup()
	<-c.Done()

	if st := c.Look(); st.Problem != "" {
		t.Errorf("the page shows %q", st.Problem)
	}
}

func TestCallTellsWhatFailed(t *testing.T) {
	b := &scriptBrain{next: []Message{does("nothing", `{}`)}}
	l, _ := newLine(t, b)
	c, s := dial(t, l)
	s.events <- Event{Kind: Heard, Text: "hi"}
	s.events <- Event{Kind: Asked, Ask: "a1"}
	if got := heard(t, s); !strings.Contains(got, "the brain is out") {
		t.Errorf("said %q", got)
	}
	if got := b.got[1][3].Text; !strings.Contains(got, "no command called nothing") {
		t.Errorf("the brain got %q", got)
	}
	if st := c.Look(); st.Problem == "" {
		t.Error("the phone does not show the problem")
	}
}

func TestCallHangsUpWhenAsked(t *testing.T) {
	l, _ := newLine(t, &scriptBrain{next: []Message{does("hang_up", ""), {Role: "assistant", Text: "Bye."}}})
	short(t, &byeWait, 20*time.Millisecond)
	c, s := dial(t, l)

	s.events <- Event{Kind: Heard, Text: "bye"}
	s.events <- Event{Kind: Asked, Ask: "a1"}
	if got := heard(t, s); got != "a1: Bye." {
		t.Errorf("said %q", got)
	}

	<-c.Done()
	if st := c.Look(); st.Status != "ended" || st.Why != "" {
		t.Errorf("got %+v", st)
	}
}

func TestCallLimits(t *testing.T) {
	for name, tt := range map[string]struct {
		limit *time.Duration
		want  string
	}{
		"silence": {&silenceMax, "nobody said anything"},
		"long":    {&callMax, "at most"},
		"phone":   {&phoneMax, "phone was gone"},
	} {
		t.Run(name, func(t *testing.T) {
			l, _ := newLine(t, &scriptBrain{})
			short(t, tt.limit, 20*time.Millisecond)
			c, _ := dial(t, l)
			<-c.Done()
			if st := c.Look(); st.Status != "ended" || !strings.Contains(st.Why, tt.want) {
				t.Errorf("got %+v", st)
			}
		})
	}
}

func TestMonthlyLimit(t *testing.T) {
	l, _ := newLine(t, &scriptBrain{})
	if err := l.count().add(299 * time.Minute); err != nil {
		t.Fatal(err)
	}
	c, s := dial(t, l)
	s.events <- Event{Kind: Used, Seconds: 61}
	<-c.Done()
	if st := c.Look(); !strings.Contains(st.Why, "monthly_minutes") {
		t.Errorf("got %+v", st)
	}
	if used, err := l.count().used(); err != nil || used != 300*time.Minute+time.Second {
		t.Errorf("used %v, %v", used, err)
	}
	if ready := l.Ready(); ready.On || !strings.Contains(ready.Why, "monthly_minutes") {
		t.Errorf("ready %+v", ready)
	}
	if _, _, err := l.Start(t.Context(), Media{}); err == nil {
		t.Error("a call started with no minutes left")
	}
}

func TestOneCallAtATime(t *testing.T) {
	l, _ := newLine(t, &scriptBrain{})
	first, s1 := dial(t, l)
	_, s2 := dial(t, l)
	select {
	case <-first.Done():
	default:
		t.Error("the first call is still on")
	}
	if _, err := l.Look(s1.id); !errors.Is(err, ErrNoCall) {
		t.Errorf("the first call: %v", err)
	}
	l.Hangup(s1.id) // late, from the page that had it
	if st, err := l.Look(s2.id); err != nil || st.Status == "ended" {
		t.Errorf("the second call: %+v, %v", st, err)
	}
}

func TestProviders(t *testing.T) {
	temp(t)
	if _, err := NewProvider(config.VoiceConfig{Provider: "siri"}); err == nil || !strings.Contains(err.Error(), "gpt-live") {
		t.Errorf("an unknown voice: %v", err)
	}
	if _, err := NewProvider(config.DefaultVoice()); !errors.Is(err, ErrNoKey) {
		t.Errorf("no key: %v", err)
	}
}

// A provider that tells its count only once must not stop the clock.
func TestCallClock(t *testing.T) {
	c := &Call{began: time.Now().Add(-time.Minute), looked: time.Now(), sounded: time.Now(), counted: 5, left: 50 * time.Second}
	if why := c.limit(); !strings.Contains(why, "monthly_minutes") {
		t.Errorf("after a minute of 50 seconds: %q", why)
	}
}

// The memory of a long call is cut at the start of an ask: servers refuse a
// command's answer with no command before it.
func TestCallForgetsWholeAsks(t *testing.T) {
	c := &Call{memory: []Message{{Role: "system"}}}
	for range 100 {
		c.remember(Message{Role: "user"})
		c.remember(does("x", `{}`))
		c.remember(Message{Role: "tool"})
	}
	if c.memory[0].Role != "system" || c.memory[1].Role != "user" || len(c.memory) > keepMessages+3 {
		t.Errorf("%d messages, which start with %s, %s", len(c.memory), c.memory[0].Role, c.memory[1].Role)
	}
}
