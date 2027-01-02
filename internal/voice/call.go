package voice

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// The limits of a call. Tests make them shorter.
var (
	silenceMax = 2 * time.Minute  // nobody says anything: hang up
	callMax    = time.Hour        // the longest call
	phoneMax   = 30 * time.Second // the phone stopped asking (Look): it is gone
	checkEvery = time.Second

	// The words come a bit after the voice asks for something: wait until
	// none came for wordsQuiet, and at most wordsMax.
	wordsQuiet = 400 * time.Millisecond
	wordsMax   = 2 * time.Second

	pause = time.Second // of the voice, between two sentences: see gate

	brainMax   = 30 * time.Second // one answer of the Brain
	commandMax = 30 * time.Second
	byeWait    = 6 * time.Second // for the voice to say goodbye
	saveEvery  = 15 * time.Second
)

const (
	// roundsMax is how many times the Brain can run commands for one ask.
	roundsMax = 8
	// keepMessages is how much the Brain remembers of a long call.
	keepMessages = 60
	// resultMax is the most one command gives the Brain, in characters.
	resultMax = 6000
	linesMax  = 200 // that the phone gets
)

var errArgs = errors.New("the arguments are not what this command takes")

func missingArg(name string) error { return fmt.Errorf("%s is missing; ask the person for it", name) }

// Line is a piece of the conversation, for the phone to show.
type Line struct {
	From string `json:"from"` // you, hagos, or did: a command that ran
	Text string `json:"text"`
}

// State is a call as the phone sees it.
type State struct {
	ID      string  `json:"id"`
	Status  string  `json:"status"` // connecting, live, ended
	Working bool    `json:"working,omitempty"`
	Why     string  `json:"why,omitempty"` // it ended, and nobody hung up
	Problem string  `json:"problem,omitempty"`
	Seconds float64 `json:"seconds"`
	Lines   []Line  `json:"lines"`
}

// Call is one call. It ends by itself at the limits above, at the month's
// limit, and when the phone is gone.
type Call struct {
	session  Session
	brain    Brain
	commands []Command
	left     time.Duration // of this month, when it started
	minutes  *minutes

	done chan struct{} // closed when it is over, and its time is saved
	stop func()        // stops the worker, when what it runs now is done
	asks chan string   // what the voice asked for, by Event.Ask

	mu      sync.Mutex
	st      State
	began   time.Time
	counted float64   // the seconds the provider says, 0 when it says none; at the end, how long it was
	saved   float64   // the seconds in the month's file
	looked  time.Time // the phone
	sounded time.Time // somebody said something, or work ended
	heard   time.Time // you said something
	talked  time.Time // the voice said something
	said    []Line    // since the Brain was last asked
	gate    gate
	spoke   bool // you said something that counts as a yes: see gate

	// Only the worker uses these.
	memory []Message
	may    bool // commands that change something may run for this ask
}

// gate is why your words do not count as a yes now. After the Brain read
// what an agent wrote, they count only when the voice has begun to tell you
// about it: words from before then, which can arrive late, are about
// something else. No event says what the voice talks about, so a new
// sentence, after a pause, counts as the answer: the end of "one moment"
// does not, but news about another agent does. When it has no pause, Hagos asks you once more.
type gate int

const (
	open    gate = iota
	reading      // the Brain read it, and has no answer for you yet
	telling      // the voice has the answer, and has not begun to say it
)

func newCall(s Session, b Brain, commands []Command, left time.Duration, m *minutes) *Call {
	now := time.Now()
	c := &Call{session: s, brain: b, left: left, minutes: m,
		done: make(chan struct{}), asks: make(chan string, 16),
		st:    State{ID: s.ID(), Status: "connecting", Lines: []Line{}},
		began: now, looked: now, sounded: now}
	c.commands = append(commands, Command{
		Name: "hang_up", Description: "End the call. Use it when the person says goodbye or asks to hang up.",
		Run: func(context.Context, *Call, map[string]string) (string, error) {
			time.AfterFunc(byeWait, c.Hangup)
			return "The call ends in a few seconds. Say a short goodbye.", nil
		},
	})
	c.memory = []Message{{Role: "system", Text: brainPrompt}}

	working, stop := context.WithCancel(context.Background())
	c.stop = stop
	go c.work(working)
	go func() {
		defer stop()
		c.follow()
	}()
	return c
}

// Done is closed when the call is over.
func (c *Call) Done() <-chan struct{} { return c.done }

// Hangup ends the call. The provider's last event can take some seconds, and
// nothing new may start before it.
func (c *Call) Hangup() {
	c.stop()
	c.session.Close()
}

// end hangs up because of a limit, and tells the phone why.
func (c *Call) end(why string) {
	c.mu.Lock()
	if c.st.Why == "" {
		c.st.Why = why
	}
	c.mu.Unlock()
	c.Hangup()
}

// Look is the call now. The phone asks every second: when it stops, the
// call ends.
func (c *Call) Look() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.looked = time.Now()
	st := c.st
	st.Lines = append([]Line{}, c.st.Lines...)
	st.Seconds = c.seconds()
	return st
}

// Tell gives the voice news to tell you, like an agent that is done.
func (c *Call) Tell(text string) {
	c.mu.Lock()
	over := c.st.Status == "ended"
	c.sounded = time.Now()
	c.mu.Unlock()
	if over {
		return
	}
	if err := c.session.Say(context.Background(), "", text); err != nil {
		c.problem(err.Error())
	}
}

// seconds is how long the call has been. While it is on, the clock here
// counts too: the provider may tell only now and then. c.mu is held.
func (c *Call) seconds() float64 {
	if c.st.Status == "ended" {
		return c.counted
	}
	return max(c.counted, time.Since(c.began).Seconds())
}

func (c *Call) problem(text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.st.Problem = text
}

// follow reads the events until the call is over, and keeps the limits.
func (c *Call) follow() {
	defer close(c.done)
	tick := time.NewTicker(checkEvery)
	defer tick.Stop()

	lastSave := time.Now()
	for {
		select {
		case ev, ok := <-c.session.Events():
			if !ok {
				c.finish()
				return
			}
			c.event(ev)
		case <-tick.C:
			if why := c.limit(); why != "" {
				c.end(why)
			}
			if time.Since(lastSave) > saveEvery {
				lastSave = time.Now()
				c.save()
			}
		}
	}
}

// finish saves the time, and then says that the call is over.
func (c *Call) finish() {
	c.save()

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.counted == 0 {
		c.counted = c.seconds()
	}
	c.st.Status, c.st.Working = "ended", false
	fmt.Printf("phone call: ended after %.0f seconds%s\n", c.counted, because(c.st.Why))
}

func because(why string) string {
	if why == "" {
		return ""
	}
	return ": " + why
}

func (c *Call) event(ev Event) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now()
	switch ev.Kind {
	case Started:
		c.st.Status = "live"
	case Heard:
		c.heard, c.sounded, c.st.Status = now, now, "live"
		c.spoke = c.spoke || c.gate == open
		c.line("you", ev.Text)
	case Said:
		if c.gate == telling && now.Sub(c.talked) >= pause {
			c.gate = open
		}
		c.talked, c.sounded, c.st.Status = now, now, "live"
		c.line("hagos", ev.Text)
	case Used:
		c.counted = max(c.counted, ev.Seconds)
	case Problem:
		c.st.Problem = ev.Text
	case Ended:
		if c.st.Why == "" {
			c.st.Why = ev.Text
		}
	case Asked:
		c.st.Working = true
		select {
		case c.asks <- ev.Ask:
		default: // the worker takes all that wait as one
		}
	}
}

// line adds a piece of what was said. Pieces of one speaker are one line,
// until the other one talks. c.mu is held.
func (c *Call) line(from, text string) {
	c.st.Lines = addPiece(c.st.Lines, from, text)
	if n := len(c.st.Lines); n > linesMax {
		c.st.Lines = c.st.Lines[n-linesMax:]
	}
	c.said = addPiece(c.said, from, text)
}

func addPiece(lines []Line, from, text string) []Line {
	if n := len(lines); n > 0 && lines[n-1].From == from {
		lines[n-1].Text += text
		return lines
	}
	return append(lines, Line{from, text})
}

// limit tells why the call must end now, or "".
func (c *Call) limit() string {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now()
	switch {
	case time.Duration(c.seconds()*float64(time.Second)) >= c.left:
		return "you have used monthly_minutes in [voice] for this month"
	case now.Sub(c.began) >= callMax:
		return "a call can be at most " + duration(callMax)
	case now.Sub(c.looked) >= phoneMax:
		return "the phone was gone"
	case !c.st.Working && now.Sub(c.sounded) >= silenceMax:
		return "nobody said anything for " + duration(silenceMax)
	}
	return ""
}

func duration(d time.Duration) string {
	return config.Plural(int(d.Round(time.Minute).Minutes()), "minute")
}

// save adds the time since the last save to the month. When it cannot, the
// call ends: nothing would hold the limit.
func (c *Call) save() {
	c.mu.Lock()
	total := c.seconds()
	more := total - c.saved
	c.saved = total
	c.mu.Unlock()
	if more <= 0 {
		return
	}

	if err := c.minutes.add(time.Duration(more * float64(time.Second))); err != nil {
		c.end("could not count the minutes: " + err.Error())
	}
}

// work does what the voice asks for, one at a time and in order, so two
// asks never start the same work at once.
func (c *Call) work(ctx context.Context) {
	for {
		var ask string
		select {
		case ask = <-c.asks:
		case <-ctx.Done():
			return
		}
		c.waitForWords(ctx)
		// Asks that came while we worked are about the same words.
		for more := true; more; {
			select {
			case ask = <-c.asks:
			default:
				more = false
			}
		}

		c.problem("") // the last one is over
		answer := c.think(ctx)
		if ctx.Err() != nil {
			return
		}
		c.mu.Lock()
		read := c.gate == reading
		if read {
			c.gate = telling
		}
		c.mu.Unlock()
		err := c.session.Say(ctx, ask, answer)
		if err != nil {
			c.problem(err.Error())
		}

		c.mu.Lock()
		if read && err != nil {
			c.gate, c.spoke = reading, false // the voice never got it
		}
		c.st.Working, c.sounded = len(c.asks) > 0, time.Now()
		c.mu.Unlock()
	}
}

func (c *Call) waitForWords(ctx context.Context) {
	start := time.Now()
	for time.Since(start) < wordsMax {
		c.mu.Lock()
		last := c.heard
		c.mu.Unlock()
		if last.Before(start) {
			last = start
		}
		rest := wordsQuiet - time.Since(last)
		if rest <= 0 {
			return
		}

		select {
		case <-time.After(rest):
		case <-ctx.Done():
			return
		}
	}
}

// think has the Brain do what you asked for, and gives what to tell you.
func (c *Call) think(ctx context.Context) string {
	c.mu.Lock()
	said := c.said
	c.may = c.spoke
	c.said, c.spoke = nil, false
	c.mu.Unlock()

	var b strings.Builder
	b.WriteString("What was said since last time:\n")
	for _, l := range said {
		who := "Voice"
		if l.From == "you" {
			who = "Person"
		}
		fmt.Fprintf(&b, "%s: %s\n", who, strings.Join(strings.Fields(l.Text), " "))
	}
	if len(said) == 0 {
		b.WriteString("(nothing new)\n")
	}
	c.remember(Message{Role: "user", Text: b.String()})

	for range roundsMax {
		next, err := c.next(ctx)
		if ctx.Err() != nil {
			return "" // the call is over, and that stopped the Brain
		}
		if err != nil {
			c.problem(err.Error())
			return "That did not work: " + err.Error()
		}
		c.remember(next)
		if len(next.Calls) == 0 {
			return config.FirstNonEmpty(next.Text, "I have no answer to that. Ask the person to say it again.")
		}
		for _, call := range next.Calls {
			if ctx.Err() != nil {
				return "" // you hung up: what is left does not start
			}
			c.remember(Message{Role: "tool", ID: call.ID, Text: c.run(ctx, call)})
		}
	}
	return "This took too many steps, so I stopped. Some of it can be done. Ask the person to say one thing at a time."
}

func (c *Call) next(ctx context.Context) (Message, error) {
	ctx, cancel := context.WithTimeout(ctx, brainMax)
	defer cancel()
	return c.brain.Next(ctx, c.memory, c.commands)
}

// remember adds m, and forgets the oldest asks of a long call. It cuts only
// at the start of an ask, as what a command gave must follow its call.
func (c *Call) remember(m Message) {
	c.memory = append(c.memory, m)
	if m.Role != "user" || len(c.memory) <= keepMessages {
		return
	}
	for i := len(c.memory) - keepMessages; i < len(c.memory); i++ {
		if c.memory[i].Role == "user" {
			c.memory = append([]Message{c.memory[0]}, c.memory[i:]...)
			return
		}
	}
}

// run runs one command and gives the text for the Brain.
func (c *Call) run(ctx context.Context, call CommandCall) string {
	var cmd Command
	for _, x := range c.commands {
		if x.Name == call.Name {
			cmd = x
		}
	}
	if cmd.Run == nil {
		return "Error: there is no command called " + config.Truncate(call.Name, 40)
	}
	if err := c.allowed(cmd); err != nil {
		return "Error: " + err.Error()
	}
	args, err := cmd.args(call.Args)
	if err != nil {
		return "Error: " + err.Error()
	}

	// A hangup does not stop a command in the middle.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commandMax)
	defer cancel()
	out, err := cmd.Run(ctx, c, args)
	if cmd.Kind == Reads {
		c.may = false
		c.mu.Lock()
		c.gate, c.spoke = reading, false
		c.mu.Unlock()
	}
	if err != nil {
		return "Error: " + config.Truncate(err.Error(), resultMax)
	}

	if cmd.Kind == Changes {
		c.mu.Lock()
		c.st.Lines = append(c.st.Lines, Line{"did", out})
		c.mu.Unlock()
	}
	return config.Truncate(out, resultMax)
}

// allowed keeps what an agent wrote from giving orders: after the Brain read
// such text, or when you said nothing, it changes nothing until you answer
// (gate). The prompt says so too, but a model can be fooled.
func (c *Call) allowed(cmd Command) error {
	if cmd.Kind == Changes && !c.may {
		return errors.New("not done: tell the person what you would do, and do it when they say yes")
	}
	return nil
}
