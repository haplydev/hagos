package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/connect"
	"github.com/haplydev/hagos/internal/connect/hub"
	"github.com/haplydev/hagos/internal/ourapp"
)

// With connect = true, what people ask comes from Hagos Connect, which gets
// it from the GitHub App hagos-bot. The plugin reads GitHub with your own gh
// login, and trusts nothing in an event but where to look. Connect answers
// for it, as the App. See docs/connect-plan.md.

const (
	// labelAsk begins the ID of an ask that is the label on an issue.
	labelAsk = "l"
	// labelAge is how old a label may be: Connect keeps an event for 7 days.
	labelAge = 7 * 24 * time.Hour
	// offerAge is how long it tries to read what an event is about.
	offerAge = 7 * 24 * time.Hour
)

// quickAnswer: a Connect that has nothing, and says so faster than this, is
// not asked again at once. Tests make it shorter.
var quickAnswer = 5 * time.Second

// offer is an event from Connect until the bot has read what it is about.
type offer struct {
	connect.Event
	Taken bool `json:"taken,omitempty"` // Connect knows that this hub does it
	// Read is when it first looked for it on GitHub.
	Read time.Time `json:"read,omitzero"`
}

// voice is how the bot answers: through Connect what came from there, else
// with its own login.
type voice struct {
	bot *client
	hub *hub.Client
}

func (w *world) voice(login string) voice { return voice{w.bot(login), w.hub} }

func (v voice) react(ctx context.Context, a ask, content string) error {
	if a.Ticket != "" {
		return v.hub.React(ctx, a.Ticket, content)
	}
	return v.bot.react(ctx, a.Node, content)
}

// comment answers with one of ourapp's answers, where the ask is.
func (v voice) comment(ctx context.Context, a ask, text string) error {
	if a.Ticket == "" {
		return v.bot.comment(ctx, a.IssueNode, text)
	}
	code := ourapp.Code(text)
	if code == "" {
		return errors.New("Connect posts only its fixed answers")
	}
	return v.hub.Refuse(ctx, a.Ticket, code)
}

// answer posts an agent's answer to a question, where the ask is.
func (v voice) answer(ctx context.Context, a ask, text string) error {
	if a.Ticket != "" {
		return v.hub.Answer(ctx, a.Ticket, text)
	}
	return v.bot.comment(ctx, a.IssueNode, ourapp.Reply(a.Author, text))
}

// connectRound is a round with Connect.
func connectRound(w *world, cfg config, st *state, login *hub.Login) *round {
	r := &round{w: w, bot: w.you(), say: w.voice(cfg.Login), cfg: cfg, st: st, connect: login, since: login.Since}
	r.cfg.Login = login.App
	return r
}

// watchConnect waits for events until ctx ends, and looks every cfg.Poll
// seconds at what could not start yet.
func watchConnect(ctx context.Context, w *world, cfg config, out, log io.Writer) error {
	fmt.Fprintln(log, "watching what you ask the bot on GitHub, through Hagos Connect")
	enc := json.NewEncoder(out)
	pruneRequests(w.now())
	ctx, stop := context.WithCancel(ctx)
	defer func() {
		stop() // also when it ends with an error: an answer can take minutes
		w.asker.all.Wait()
	}()
	_ = os.RemoveAll(askingDir()) // what a crash left
	poll := time.Duration(cfg.Poll) * time.Second
	var answered time.Time // when it last looked at what waits
	for {
		st, err := loadState()
		if err != nil {
			return err
		}
		pause := time.Duration(0)
		login, err := hub.Load()
		if err == nil {
			r := connectRound(w, cfg, st, login)
			r.out, r.log = enc, log
			pause, err = r.runConnect(ctx, w.now().Sub(answered) >= poll, &answered)
		}
		if ctx.Err() == nil {
			if errors.Is(err, errOutput) {
				return err
			}
			if err := tellStopped(st, enc, err); err != nil {
				return err
			}
		}
		if err != nil && ctx.Err() == nil {
			fmt.Fprintln(log, err) // try again next time
			pause = max(pause, poll)
		}

		select {
		case <-ctx.Done():
			return nil
		case <-time.After(pause):
		}
	}
}

// tellStopped notifies you once for each reason why nothing can start before
// you do something. err is how the round went: one that went well clears it.
func tellStopped(st *state, out *json.Encoder, err error) error {
	why := whyStopped(err)
	if why == st.Stopped || why == "" && err != nil {
		return nil
	}
	st.Stopped = why
	if err := st.save(); err != nil {
		return err
	}
	if why == "" {
		return nil
	}
	if err := out.Encode(notice{notification{Title: "Mentions on GitHub start nothing", Body: why}}); err != nil {
		return fmt.Errorf("%w: %v", errOutput, err)
	}
	return nil
}

// whyStopped is what you must do something about in err, or "". Not that there
// is no login: hagos connect off removes it just before the watch stops, and
// doctor says it too.
func whyStopped(err error) string {
	if errors.Is(err, hub.ErrLoggedOut) {
		return hub.ErrLoggedOut.Error()
	}
	if e, ok := errors.AsType[otherUser](err); ok {
		return e.Error()
	}
	if e, ok := errors.AsType[*hub.Error](err); ok && e.Status == http.StatusConflict {
		return e.Msg // you have too many hubs
	}
	return ""
}

// runConnect waits for an event, reads it, and answers what people asked.
// Without a new one, or an answer to post, it only does that when due. pause is how long to wait
// before the next round.
func (r *round) runConnect(ctx context.Context, due bool, answered *time.Time) (pause time.Duration, err error) {
	asked := time.Now()
	e, listenErr := r.w.hub.Next(ctx)
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	r.began = r.w.now()

	if e, ok := errors.AsType[*hub.Error](listenErr); ok {
		pause = e.Wait
	}
	if listenErr == nil && e == nil && time.Since(asked) < quickAnswer {
		pause = quickAnswer
	}
	if e != nil {
		r.offered(*e)
		if err := r.st.save(); err != nil {
			return pause, err
		}
	}

	// What waits gets its turn also when Connect or GitHub does not answer.
	waiting := len(r.st.Pending)
	var offersErr error
	if len(r.st.Offers) > 0 {
		offersErr = r.takeOffers(ctx)
		if err := r.st.save(); err != nil {
			return pause, err
		}
	}
	var answerErr error
	if due || len(r.st.Pending) != waiting || r.w.asker.ready() {
		*answered = r.w.now()
		answerErr = r.answer(ctx)
	}
	return pause, errors.Join(listenErr, offersErr, answerErr)
}

// offered keeps the event. Connect gives the same one again until it hears
// if this hub takes it.
func (r *round) offered(e connect.Event) {
	if i := slices.IndexFunc(r.st.Offers, func(o offer) bool { return o.ID == e.ID }); i >= 0 {
		r.st.Offers[i].Event = e
		return
	}
	r.st.Offers = append(r.st.Offers, offer{Event: e})
}

// takeOffers reads what the events are about, and puts it in Pending. An
// event stays when GitHub or Connect does not answer.
func (r *round) takeOffers(ctx context.Context) error {
	if err := r.findYou(ctx); err != nil {
		return err
	}
	repos, err := r.w.repos(ctx)
	if err != nil {
		return err
	}

	var left []offer
	var failed error
	for _, o := range r.st.Offers {
		done, err := r.takeOffer(ctx, &o, repos)
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("%s: %w", o.name(), err))
		}
		if !done {
			left = append(left, o)
		}
	}
	r.st.Offers = left
	return failed
}

var (
	repoName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._-]+$`)
	eventKinds = []string{connect.Issue, connect.Comment, connect.Review, connect.ReviewComment, connect.Label}
)

// known tells whether this Hagos can read and answer the event.
func (o *offer) known() bool {
	return repoName.MatchString(o.Repo) && o.Number > 0 && o.Node != "" && o.Ticket != "" && slices.Contains(eventKinds, o.Kind)
}

// name is the issue or PR, for the log.
func (o *offer) name() string {
	if !repoName.MatchString(o.Repo) {
		return "an event from Connect"
	}
	return fmt.Sprintf("%s#%d", o.Repo, o.Number)
}

// takeOffer tells Connect if this hub has the repo, and then reads the event.
// done is false when it must try again.
func (r *round) takeOffer(ctx context.Context, o *offer, repos map[string]repo) (done bool, err error) {
	if !o.Taken {
		x, here := repos[strings.ToLower(o.Repo)]
		// One it does not understand is not for another hub either.
		mine := !o.known() || here && r.cfg.watches(x, o.Repo)
		err := r.w.hub.Take(ctx, o.ID, mine)
		switch {
		case errors.Is(err, hub.ErrTaken):
			r.logf("%s: left alone: %v", o.name(), err)
			return true, nil
		case err != nil:
			return false, err
		case !mine:
			r.logf("%s: not a repo the bot works in on this machine; Connect asks your next hub", o.name())
			return true, nil
		}
		o.Taken = true
	}

	if !o.known() {
		r.logf("Connect sent an event this Hagos does not know (%q); update Hagos", o.Kind)
		return true, r.notify("Hagos is too old for a request on GitHub", "Update Hagos (brew upgrade hagos), and ask again in a new comment.")
	}

	if o.Read.IsZero() {
		o.Read = r.w.now()
	}
	err = r.readOffer(ctx, o)
	gone := errors.Is(err, errNothingAsked)
	switch {
	case err == nil:
		return true, nil
	case (gone || permanent(err)) && r.w.now().Sub(o.Read) < settle:
		// GitHub may show it a moment after it told Connect.
		r.logf("%s: %v; looks again for %s", o.name(), err, settle)
		return false, nil
	case gone:
		r.logf("%s: left alone: %v (%s): deleted or changed since, or too old", o.name(), err, o.Kind)
		return true, r.notify(o.name()+": nothing started", "You asked the bot something there, but it is not there now. If you did not take it away, ask again in a new comment.")
	case !permanent(err) && r.w.now().Sub(o.At) < offerAge:
		return false, err
	default:
		// Nobody else does it now, so you must hear of it.
		r.logf("%s: left alone: %v", o.name(), err)
		r.react(ctx, []ask{{Issue: o.name(), Node: o.Node, Ticket: o.Ticket}}, confused)
		return true, r.notify(o.name()+": nothing started", "Could not read what you asked there: "+err.Error())
	}
}

// errNothingAsked: what the event is about is not on GitHub, or asks nothing.
var errNothingAsked = errors.New("nobody asks the bot anything there")

// readOffer finds what the event is about on GitHub.
func (r *round) readOffer(ctx context.Context, o *offer) error {
	is, ownerName, err := r.bot.issue(ctx, o.Repo, o.Number)
	if err != nil {
		return err
	}

	var found *ask
	switch o.Kind {
	case connect.Label:
		found = labelIn(is, ownerName, r.you, r.w.now())
	case connect.Issue:
		found = askWith(o.Node, is, ownerName, r.cfg.Login)
	default:
		if found = askWith(o.Node, is, ownerName, r.cfg.Login); found == nil {
			if err := r.bot.addComment(ctx, is, o.Node); err != nil {
				return err
			}
			found = askWith(o.Node, is, ownerName, r.cfg.Login)
		}
	}
	if found == nil {
		return errNothingAsked
	}
	if found.At.Before(r.since) {
		r.logf("%s: %s, but before hagos connect (%s)", found.Issue, found.what(), r.since.Local().Format("2006-01-02 15:04"))
		return nil
	}
	found.Ticket = o.Ticket
	return r.hear(ctx, *found, ownerName)
}

// askWith gives the ask in the text with that node. Not an assignment: that is
// not for the App, as a user can have its name.
func askWith(node string, is *issue, ownerName, login string) *ask {
	for _, a := range asksIn(is, ownerName, login) {
		if a.Node == node && a.Text != "" {
			return &a
		}
	}
	return nil
}

// labelIn gives your newest label for the bot on the issue, while it is
// still there. Who put it on and when is from GitHub, not from Connect.
func labelIn(is *issue, ownerName, you string, now time.Time) *ask {
	isOurs := func(l label) bool { return strings.EqualFold(l.Name, connect.LabelName) }
	if is.Type != "Issue" || !slices.ContainsFunc(is.Labels.Nodes, isOurs) {
		return nil
	}
	for _, e := range slices.Backward(is.Labeled.Nodes) {
		if !isOurs(e.Label) || e.Actor == nil || e.Actor.Type != "User" || !strings.EqualFold(e.Actor.Login, you) {
			continue
		}
		if now.Sub(e.CreatedAt) > labelAge {
			return nil
		}
		a := askOn(is, ownerName)
		a.ID, a.Node, a.URL, a.Author, a.At = labelAsk+hexID(e.Node), is.Node, is.URL, e.Actor.Login, e.CreatedAt
		return &a
	}
	return nil
}

// findYouConnect sets r.you. gh and Connect must have the same user: what
// gh's user asks goes to that user's hubs.
func (r *round) findYouConnect(ctx context.Context) error {
	id, login, err := r.w.viewerID(ctx)
	if err != nil {
		return fmt.Errorf("who you are: %w", err)
	}
	if id != r.connect.User.ID {
		return otherUser{gh: login, connected: r.connect.User.Login}
	}
	r.you = login
	return nil
}

// otherUser: gh and Connect do not have the same user.
type otherUser struct{ gh, connected string }

func (e otherUser) Error() string {
	return fmt.Sprintf("gh is logged in as %s, and Hagos Connect as %s: gh auth switch --hostname github.com --user %s", e.gh, e.connected, e.connected)
}

// checkConnect says what waits. Connect gives an event once, so there is
// nothing to look back on.
func checkConnect(ctx context.Context, w *world, cfg config, out io.Writer) error {
	login, err := hub.Load()
	if err != nil {
		return err
	}
	st, err := loadState()
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "@%s comes through Hagos Connect, which gives each request once, so check can't look back. What started is in the log of the watch service.\n", login.App)
	for _, o := range st.Offers {
		fmt.Fprintf(out, "%s: not read yet\n", o.name())
	}

	r := connectRound(w, cfg, st, login)
	r.log, r.dryRun, r.began = out, true, w.now()
	if len(st.Pending)+len(st.Offers) == 0 {
		r.logf("nothing waits")
	}
	return r.answer(ctx)
}
