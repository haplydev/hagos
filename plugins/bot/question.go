package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/haplydev/hagos/internal/connect"
	"github.com/haplydev/hagos/internal/ourapp"
)

// A question on an issue gets an answer there, not a worktree and a PR. The
// ask plugin answers it: an agent that can only read, in a copy of the repo's
// default branch. It takes minutes, so it runs next to the rounds, and the
// question stays in Pending until the answer is on GitHub.

const (
	// askWait is how long the ask plugin may take. It gives up after 10
	// minutes on its own.
	askWait = 15 * time.Minute
	// maxAsking is how many questions it answers at a time.
	maxAsking = 2
	// questionMax is the longest text, in characters, that can be a question.
	// A longer one most likely has a task in it.
	questionMax = 1000
	// askTextMax is how much of the text the ask plugin takes as the
	// question, in bytes. All of it is in the issue's JSON.
	askTextMax = 3900
	// linksMax is how many links to the code an answer gets.
	linksMax = 20
)

// How much of the issue the agent reads, in bytes.
const (
	issueTextMax   = 20_000
	commentTextMax = 4_000
	commentsMax    = 60_000
)

var (
	sentenceEnd = regexp.MustCompile(`[.!?]+["')*_]*(?:\s+|$)|\n+`)
	// asksWhat starts a question that asks for no work, whatever comes after:
	// "what would you do here?"
	asksWhat = regexp.MustCompile(`(?i)^(?:why|how|what|where|which|who|whose|when)\b`)
	// orders finds "please fix" and "can you fix", with the verb.
	orders = regexp.MustCompile(`(?i)\b(?:please|(?:can|could|will|would) you)(?:\s+(?:please|also|maybe|just|kindly))*\s+([a-z]+)`)
	// tells are the verbs that ask for an answer: "can you explain this?"
	tells = []string{"explain", "tell", "say", "describe", "summarize", "summarise", "answer", "show", "confirm", "check", "see", "think"}
)

// isQuestion tells whether someone wants an answer, not work: the first or
// the last sentence of a short text ends with "?", and no sentence asks for
// work ("can you fix it?", "please fix it"). It is wider than what hagos takes
// for a question at a terminal, as an answer on GitHub says how to start work,
// and a PR that nobody asked for is worse.
func isQuestion(text string) bool {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) > questionMax {
		return false
	}

	var asks []bool // for each sentence
	for from := 0; from < len(text); {
		to := len(text)
		if at := sentenceEnd.FindStringIndex(text[from:]); at != nil {
			to = from + at[1]
		}
		s := strings.TrimSpace(text[from:to])
		from = to

		if !strings.ContainsFunc(s, unicode.IsLetter) {
			// A mention after the sentence leaves its "?" alone.
			if strings.Contains(s, "?") && len(asks) > 0 {
				asks[len(asks)-1] = true
			}
			continue
		}
		if wantsWork(s) {
			return false
		}
		asks = append(asks, strings.Contains(s[strings.LastIndexFunc(s, unicode.IsLetter):], "?"))
	}
	return len(asks) > 0 && (asks[0] || asks[len(asks)-1])
}

func wantsWork(sentence string) bool {
	if asksWhat.MatchString(sentence) {
		return false
	}
	return slices.ContainsFunc(orders.FindAllStringSubmatch(sentence, -1), func(m []string) bool {
		return !slices.Contains(tells, strings.ToLower(m[1]))
	})
}

// said is what the ask plugin answered, or why it did not.
type said struct {
	text string
	err  error
}

// asker runs the ask plugin next to the rounds. What it knows is gone when
// the watch stops; then the next one asks again.
type asker struct {
	mu      sync.Mutex
	running map[string]bool // by the ask's ID
	done    map[string]said
	all     sync.WaitGroup
	bell    chan struct{} // an answer is there
}

func newAsker() *asker {
	return &asker{running: map[string]bool{}, done: map[string]said{}, bell: make(chan struct{}, 1)}
}

// start runs work for the ask in the background.
func (q *asker) start(id string, work func() (string, error)) {
	q.mu.Lock()
	q.running[id] = true
	q.mu.Unlock()

	q.all.Go(func() {
		text, err := work()
		q.mu.Lock()
		delete(q.running, id)
		q.done[id] = said{text, err}
		q.mu.Unlock()

		select {
		case q.bell <- struct{}{}:
		default:
		}
	})
}

// state tells whether the ask is being answered now, and how many are.
func (q *asker) state(id string) (running bool, all int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.running[id], len(q.running)
}

// take gives the answer to the ask, once.
func (q *asker) take(id string) (said, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	got, ok := q.done[id]
	delete(q.done, id)
	return got, ok
}

// ready tells whether there are answers that nobody took.
func (q *asker) ready() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.done) > 0
}

// askingDir has the issues that the agents who answer now read.
func askingDir() string { return filepath.Join(stateDir(), "asking") }

func askingFile(id string) string { return filepath.Join(askingDir(), id+".json") }

// question takes a question one step on: it asks, waits, or posts the answer.
// busy is that there is work on the issue already.
func (r *round) question(ctx context.Context, a ask, x repo, busy bool) error {
	if got, ok := r.w.asker.take(a.ID); ok {
		if got.err != nil {
			return r.noAnswer(ctx, a, x, got.err)
		}
		a.Answer = got.text
		r.st.put(a)
		if err := r.st.save(); err != nil {
			return err
		}
	}
	if a.Answer != "" {
		return r.postAnswer(ctx, a)
	}

	running, all := r.w.asker.state(a.ID)
	asks := []ask{a}
	_, noFile := os.Stat(askingFile(a.ID))
	switch {
	case running:
		return nil
	case r.dryRun && noFile == nil:
		r.logf("%s: %s; the watch is answering it now", a.Issue, a.what())
		return nil
	case !x.allows("draft"):
		return r.refuse(ctx, asks, false, "The `autonomy` of this repo does not let the bot comment, so it can't answer questions there. It needs `draft`.")
	case r.w.now().Sub(a.Found) > giveUp:
		return r.refuse(ctx, asks, true, ourapp.TooLate)
	case all >= maxAsking:
		return r.wait(asks, fmt.Sprintf("the bot answers %d other questions now", all))
	}
	if full, err := r.full(asks); full || err != nil {
		return err
	}
	if ok, err := r.cleanThread(ctx, asks); !ok {
		return err
	}
	return r.ask(ctx, a, x, busy)
}

// ask lets the ask plugin answer the question.
func (r *round) ask(ctx context.Context, a ask, x repo, busy bool) error {
	ownerName, number := a.where()
	is, _, err := r.bot.issue(ctx, ownerName, number)
	if err != nil {
		return r.wait([]ask{a}, "reading the issue: "+err.Error())
	}
	if r.dryRun {
		r.logf("%s: %s; would answer it from %s", a.Issue, a.what(), x.Name)
		return nil
	}

	file := askingFile(a.ID)
	if err := writeJSON(file, issueToRead(is, busy)); err != nil {
		return err
	}
	r.st.Full = false
	r.st.Starts = append(r.st.Starts, started{Issue: strings.ToLower(a.Issue), Request: a.ID, At: r.w.now(), Question: true})
	if err := r.st.save(); err != nil {
		_ = os.Remove(file)
		return err
	}

	r.logf("%s: %s; answering it from %s", a.Issue, a.what(), x.Name)
	r.w.asker.start(a.ID, func() (string, error) {
		defer os.Remove(file)
		out, err := r.w.ask(ctx, "plugin", "ask", "ask", "--repo", x.Name, "--issue", file, "-o", "json", "--", cutText(a.Text, askTextMax))
		if err != nil {
			return "", err
		}
		return answerText(out)
	})
	r.react(ctx, []ask{a}, eyes)
	return nil
}

// where is the issue's repo on GitHub, and its number.
func (a ask) where() (ownerName string, number int) {
	ownerName, n, _ := strings.Cut(a.Issue, "#")
	_, _ = fmt.Sscan(n, &number)
	return ownerName, number
}

// issueText is the issue as the agent that answers reads it.
type issueText struct {
	URL      string        `json:"url"`
	Title    string        `json:"title"`
	State    string        `json:"state"`
	From     string        `json:"from"`
	Text     string        `json:"text"`
	WorkedOn bool          `json:"worked_on"` // there is work on it that is not merged
	Comments []commentText `json:"comments"`
}

type commentText struct {
	From string    `json:"from"`
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

// issueToRead is the issue with its newest comments, as many as there is room
// for.
func issueToRead(is *issue, busy bool) issueText {
	from := func(a *actor) string {
		if a == nil {
			return "" // a deleted account
		}
		return a.Login
	}
	out := issueText{URL: is.URL, Title: is.Title, State: is.State, From: from(is.Author), Text: cutText(is.Body, issueTextMax), WorkedOn: busy, Comments: []commentText{}}

	size := 0
	for _, c := range slices.Backward(is.Comments.Nodes) {
		text := cutText(c.Body, commentTextMax)
		if size += len(text); size > commentsMax {
			break
		}
		out.Comments = append(out.Comments, commentText{From: from(c.Author), At: c.CreatedAt, Text: text})
	}
	slices.Reverse(out.Comments)
	return out
}

// cutText is s, or its start and "…" when it is longer than limit bytes.
func cutText(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	const more = "…"
	to := max(limit-len(more), 0)
	for to > 0 && !utf8.RuneStart(s[to]) {
		to--
	}
	return s[:to] + more
}

// answerText is the comment for what the ask plugin printed: the answer, and
// links to the places in the code it names.
func answerText(out string) (string, error) {
	var res struct {
		Answer string `json:"answer"`
		Links  []struct {
			Ref string `json:"ref"`
			URL string `json:"url"`
		} `json:"links"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		return "", fmt.Errorf("the ask plugin's answer: %w", err)
	}
	// GitHub may not keep control characters, and then the hub would not know
	// its own answer again.
	text := strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, res.Answer))
	if text == "" {
		return "", errors.New("the ask plugin gave no answer")
	}

	var links strings.Builder
	n := 0
	for _, l := range res.Links {
		if l.URL == "" || n == linksMax {
			continue
		}
		fmt.Fprintf(&links, "\n- [%s](%s)", l.Ref, l.URL)
		n++
	}
	if n == 0 {
		return cutText(text, connect.MaxAnswer), nil
	}
	tail := "\n\nIn the code:\n" + links.String()
	if len(tail) > connect.MaxAnswer/2 {
		tail = ""
	}
	return cutText(text, connect.MaxAnswer-len(tail)) + tail, nil
}

// postAnswer posts the answer on the issue, and tries again for a day when
// GitHub or Connect does not take it.
func (r *round) postAnswer(ctx context.Context, a ask) error {
	asks := []ask{a}
	if r.dryRun {
		r.logf("%s: %s; would post the answer", a.Issue, a.what())
		return nil
	}

	// The state first: after a crash in between it looks if the comment is
	// there. Connect does that itself.
	again := a.Posting
	if !again {
		a.Posting = true
		r.st.put(a)
		if err := r.st.save(); err != nil {
			return err
		}
	}
	err := r.post(ctx, a, again)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil && !permanent(err) && r.w.now().Sub(a.Found) <= giveUp {
		return r.wait(asks, "posting the answer: "+err.Error())
	}

	r.st.drop(asks)
	if serr := r.st.save(); serr != nil {
		return serr
	}
	if err == nil {
		r.logf("%s: %s; answered", a.Issue, a.what())
		return nil
	}
	r.logf("%s: could not post the answer: %v", a.Issue, err)
	r.react(ctx, asks, confused)
	return r.notify(a.Issue+": could not post the answer", err.Error()+"\n\n"+a.Answer)
}

func (r *round) post(ctx context.Context, a ask, again bool) error {
	if a.Ticket != "" {
		// Before the App has it: else the next mention there finds a text of
		// the App that nobody here knows.
		if err := ourapp.SaidFile(stateDir()).Add(a.Answer); err != nil {
			return err
		}
	} else if again {
		there, err := r.answered(ctx, a)
		if there || err != nil {
			return err
		}
	}
	return r.say.answer(ctx, a, a.Answer)
}

// answered tells whether the bot's own login posted the answer already.
func (r *round) answered(ctx context.Context, a ask) (bool, error) {
	ownerName, number := a.where()
	is, _, err := r.bot.issue(ctx, ownerName, number)
	if err != nil {
		return false, err
	}
	text := ourapp.Reply(a.Author, a.Answer)
	return slices.ContainsFunc(is.Comments.Nodes, func(c comment) bool {
		return c.Author != nil && strings.EqualFold(c.Author.Login, r.cfg.Login) && !c.CreatedAt.Before(a.At) &&
			strings.HasPrefix(strings.ReplaceAll(c.Body, "\r\n", "\n"), text)
	}), nil
}

// noAnswer says that the ask plugin gave no answer: why goes to you, as it can
// have paths of your machine.
func (r *round) noAnswer(ctx context.Context, a ask, x repo, why error) error {
	if err := r.notify(a.Issue+": no answer to the question", why.Error()); err != nil {
		return err
	}
	return r.refuse(ctx, []ask{a}, x.allows("draft"), ourapp.CouldNotStart)
}
