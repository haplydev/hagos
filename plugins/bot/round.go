package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/haplydev/hagos/internal/connect"
	"github.com/haplydev/hagos/internal/connect/hub"
	"github.com/haplydev/hagos/internal/mention"
	"github.com/haplydev/hagos/internal/ourapp"
)

const (
	// margin is how far back each look goes past the newest notification
	// of the last one: a notification can come a little late.
	margin = 10 * time.Minute
	// settle is how old a notification must be before the bot has read it
	// for good: a comment may show up a moment after its notification.
	settle = 2 * time.Minute
	// giveUp is how long an ask may wait (the agent is busy, max_per_hour).
	giveUp = 24 * time.Hour
	// starting is how long a start may take to show up in hagos list or
	// hagos queue.
	starting = 10 * time.Minute
	// checkWindow is how far back check looks.
	checkWindow = 24 * time.Hour
)

// closedText is the answer to asks on an issue or PR that is closed.
func closedText(a ask) string {
	if a.PR != nil {
		return ourapp.ClosedPR
	}
	return ourapp.ClosedIssue
}

var errOutput = errors.New("Hagos stopped reading")

// start is one line for Hagos' watch service.
type start struct {
	Start  string            `json:"start"`
	Key    string            `json:"key"`
	Repo   string            `json:"repo"`
	Ship   bool              `json:"ship,omitempty"`
	Branch string            `json:"branch,omitempty"` // a PR's own branch
	Base   string            `json:"base,omitempty"`
	Labels map[string]string `json:"labels"`
}

// notice is a notification line for Hagos' watch service.
type notice struct {
	Notify notification `json:"notify"`
}

type notification struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// round looks at GitHub once, and answers what people asked.
type round struct {
	w      *world
	bot    *client // reads GitHub: the bot, or with Connect you
	say    voice
	cfg    config // with Connect, Login is the App people mention
	st     *state
	out    *json.Encoder
	log    io.Writer
	dryRun bool // only say what it would do, and why it skips the rest

	began time.Time     // an ask found before this has waited
	since time.Time     // asks from before this start nothing
	pause time.Duration // how long GitHub asks to wait
	you   string        // gh's login, once asked

	connect *hub.Login // nil: it reads the notifications of cfg.Login
}

func (r *round) logf(format string, args ...any) { fmt.Fprintf(r.log, format+"\n", args...) }

// skipf says why it does nothing, only when asked (check).
func (r *round) skipf(format string, args ...any) {
	if r.dryRun {
		r.logf(format, args...)
	}
}

// watch runs a round every cfg.Poll seconds until ctx ends.
func watch(ctx context.Context, w *world, cfg config, out, log io.Writer) error {
	if cfg.Connect {
		return watchConnect(ctx, w, cfg, out, log)
	}
	fmt.Fprintf(log, "watching what people ask @%s on GitHub, every %ds\n", cfg.Login, cfg.Poll)
	bot := w.bot(cfg.Login)
	enc := json.NewEncoder(out)
	ctx, stop := context.WithCancel(ctx)
	defer func() {
		stop() // also when it ends with an error: an answer can take minutes
		w.asker.all.Wait()
	}()
	_ = os.RemoveAll(askingDir()) // what a crash left
	for {
		st, err := loadState()
		if err != nil {
			return err
		}
		r := &round{w: w, bot: bot, say: voice{bot, w.hub}, cfg: cfg, st: st, out: enc, log: log}
		err = r.run(ctx)
		next := time.After(max(time.Duration(cfg.Poll)*time.Second, r.pause))

		for waits := true; waits; {
			if errors.Is(err, errOutput) {
				return err
			}
			if err != nil && ctx.Err() == nil {
				fmt.Fprintln(log, err) // try again next time
			}

			select {
			case <-ctx.Done():
				return nil
			case <-w.asker.bell:
				// Only the answer: GitHub says when to look again.
				err = r.answer(ctx)
			case <-next:
				waits = false
			}
		}
	}
}

func (r *round) run(ctx context.Context) error {
	now := r.w.now()
	r.began = now
	if r.st.Since.IsZero() {
		r.st.Since, r.st.Cursor = now, now
		r.logf("first run: only what people ask from now on starts work")
		pruneRequests(now)
	}
	r.since = r.st.Since

	// What waits gets its turn also when GitHub does not answer.
	lookErr := r.look(ctx)
	if err := r.save(); err != nil {
		return err
	}
	return errors.Join(lookErr, r.answer(ctx))
}

// check says what the last day would start, and changes nothing.
func check(ctx context.Context, w *world, cfg config, out io.Writer) error {
	if cfg.Connect {
		return checkConnect(ctx, w, cfg, out)
	}
	st, err := loadState()
	if err != nil {
		return err
	}
	now := w.now()
	from := now.Add(-checkWindow)
	if st.Since.IsZero() {
		fmt.Fprintln(out, "The watch has not run yet. It starts only what people ask after its first round, so not what is below.")
	}
	st.Cursor, st.ETag, st.Threads = from, "", map[string]time.Time{}

	r := &round{w: w, bot: w.bot(cfg.Login), say: w.voice(cfg.Login), cfg: cfg, st: st, log: out, dryRun: true, began: now, since: from}
	if err := r.look(ctx); err != nil {
		return err
	}
	if len(st.Pending) == 0 {
		r.logf("nothing to start from the last 24 hours")
	}
	return r.answer(ctx)
}

func (r *round) save() error {
	if r.dryRun {
		return nil
	}
	return r.st.save()
}

// look reads the notifications that changed, and puts what people ask in
// Pending.
func (r *round) look(ctx context.Context) error {
	n, err := r.bot.notifications(ctx, r.st.Cursor, r.st.ETag)
	r.pause = n.Wait
	if err != nil {
		return fmt.Errorf("notifications: %w", err)
	}
	if n.Same {
		return nil
	}

	newest := r.st.Cursor
	again := false // look at the same ones next round
	var failed error
	for _, t := range slices.Backward(n.Threads) { // oldest first
		if t.UpdatedAt.Add(-margin).After(newest) {
			newest = t.UpdatedAt.Add(-margin)
		}
		young := r.w.now().Sub(t.UpdatedAt) < settle
		again = again || young
		if r.st.Threads[t.ID].Equal(t.UpdatedAt) && !young {
			continue
		}

		if err := r.read(ctx, t); err != nil {
			if !permanent(err) {
				failed = errors.Join(failed, fmt.Errorf("%s: %w", threadName(t), err))
				if ctx.Err() != nil {
					break
				}
				continue
			}
			r.logf("%s: left alone: %v", threadName(t), err)
		}
		r.st.Threads[t.ID] = t.UpdatedAt
	}

	r.st.ETag = n.ETag
	if failed == nil && !newest.Equal(r.st.Cursor) {
		r.st.Cursor, again = newest, true // the ETag is for the old question
	}
	if failed != nil || again {
		r.st.ETag = ""
	}
	return failed
}

func threadName(t thread) string {
	if m := subjectNumber.FindStringSubmatch(t.Subject.URL); m != nil {
		return t.Repo.FullName + "#" + m[1]
	}
	return t.Repo.FullName
}

// read finds the new asks in one issue or PR.
func (r *round) read(ctx context.Context, t thread) error {
	m := subjectNumber.FindStringSubmatch(t.Subject.URL)
	if m == nil || t.Subject.Type != "Issue" && t.Subject.Type != "PullRequest" {
		return nil // a release, a discussion
	}
	number, err := strconv.Atoi(m[1])
	if err != nil {
		return nil
	}
	is, ownerName, err := r.bot.issue(ctx, t.Repo.FullName, number)
	if err != nil {
		return err
	}

	found := asksIn(is, ownerName, r.cfg.Login)
	if len(found) == 0 {
		r.skipf("%s: nobody asks the bot anything there", threadName(t))
	}
	for _, a := range found {
		if err := r.hear(ctx, a, ownerName); err != nil {
			return err
		}
	}
	return nil
}

// hear puts an ask in Pending when it is new, and from someone who may ask.
func (r *round) hear(ctx context.Context, a ask, ownerName string) error {
	switch {
	case a.At.Before(r.since):
		r.skipf("%s: %s, but before the time it looks from (%s)", a.Issue, a.what(), r.since.Local().Format("2006-01-02 15:04"))
		return nil
	case r.st.seen(a.ID):
		if !slices.ContainsFunc(r.st.Pending, func(p ask) bool { return p.ID == a.ID }) {
			r.skipf("%s: %s; answered already", a.Issue, a.what())
		}
		return nil
	}

	ok, err := r.allowed(ctx, ownerName, a.Author)
	if ok && a.Editor != "" {
		// Who can push can edit your comments: then the words are theirs.
		ok, err = r.allowed(ctx, ownerName, a.Editor)
	}
	if err != nil {
		return err
	}
	switch {
	case !ok && r.connect != nil:
		r.logf("%s: %s, but with Connect only your own words start work", a.Issue, a.what())
	case !ok:
		r.logf("%s: %s, but may not start work (allow, allow_write)", a.Issue, a.what())
	default:
		a.Found = r.w.now()
		a.Question = a.Question && *r.cfg.Questions
		r.st.Pending = append(r.st.Pending, a)
	}
	r.st.markSeen(a.ID)
	return nil
}

// what says who asked, and how, for the log.
func (a ask) what() string {
	switch {
	case strings.HasPrefix(a.ID, labelAsk):
		return "@" + a.Author + " put the label " + connect.LabelName + " on it"
	case a.Text == "":
		return "@" + a.Author + " assigned it to the bot"
	case a.Editor != "":
		return "@" + a.Author + " mentioned the bot, in words @" + a.Editor + " edited"
	case a.Split:
		return "@" + a.Author + " asked for a split"
	case a.Question:
		return "@" + a.Author + " asked a question"
	}
	return "@" + a.Author + " mentioned the bot"
}

// asksIn finds what people ask the bot in an issue or a PR: a mention in
// the issue's own text, in a comment or in a PR's review, and the newest
// assignment to the bot while it is still assigned. Not in a PR's text: ship
// writes that. Not what the bot or an agent wrote.
func asksIn(is *issue, ownerName, login string) []ask {
	base := askOn(is, ownerName)
	isBot := func(a *actor) bool { return a != nil && strings.EqualFold(a.Login, login) }

	var asks []ask
	add := func(id, node, url, body string, author, editor *actor, at time.Time, resolved bool) {
		rest, ok := mention.In(body, login)
		if !ok || author == nil || isBot(author) || strings.Contains(body, ourapp.ReplyMark) {
			return
		}
		a := base
		a.ID, a.Node, a.URL, a.Text, a.Author, a.At, a.Resolved = id, node, url, body, author.Login, at, resolved
		a.Split, a.Review = mention.IsWord(rest, "split"), a.PR != nil && mention.IsWord(rest, "review")
		a.Question = a.PR == nil && !a.Split && isQuestion(mention.Text(body, login))
		if editor != nil && !strings.EqualFold(editor.Login, author.Login) {
			a.Editor = editor.Login
		}
		asks = append(asks, a)
	}
	if is.Type == "Issue" {
		add("i"+is.ID, is.Node, is.URL, is.Body, is.Author, is.Editor, is.CreatedAt, false)
	}
	said := func(kind string, comments []comment, resolved bool) {
		for _, c := range comments {
			add(kind+c.ID, c.Node, c.URL, c.Body, c.Author, c.Editor, c.CreatedAt, resolved)
		}
	}
	said("c", is.Comments.Nodes, false)
	said("r", is.Reviews.Nodes, false)
	for _, t := range is.ReviewThreads.Nodes {
		said("t", t.Comments.Nodes, t.Resolved)
	}

	if slices.ContainsFunc(is.Assignees.Nodes, func(a actor) bool { return isBot(&a) }) {
		for _, e := range slices.Backward(is.Timeline.Nodes) {
			if isBot(e.Assignee) && e.Actor != nil {
				a := base
				a.ID, a.Node, a.URL, a.Author, a.At = "a"+hexID(e.Node), is.Node, is.URL, e.Actor.Login, e.CreatedAt
				asks = append(asks, a)
				break
			}
		}
	}
	slices.SortStableFunc(asks, func(a, b ask) int { return a.At.Compare(b.At) })
	return asks
}

// askOn is an ask on the issue or PR, with what all asks there have.
func askOn(is *issue, ownerName string) ask {
	a := ask{Issue: fmt.Sprintf("%s#%d", ownerName, is.Number), Title: is.Title, IssueNode: is.Node, Closed: is.State != "OPEN"}
	if is.Type == "PullRequest" {
		a.PR = &pull{Branch: is.Branch, Draft: is.Draft, Fork: is.Fork, Bot: is.AuthorKind != nil && is.AuthorKind.Type == "Bot"}
		if is.Author != nil {
			a.PR.Author = is.Author.Login
		}
	}
	return a
}

// allowed tells whether login may start work in the repo: you, the people
// in allow, and with allow_write who can push. With Connect only you: what
// others ask goes to their own hubs.
func (r *round) allowed(ctx context.Context, ownerName, login string) (bool, error) {
	if err := r.findYou(ctx); err != nil {
		return false, err
	}
	if strings.EqualFold(login, r.you) {
		return true, nil
	}
	if r.connect != nil {
		return false, nil
	}
	if slices.ContainsFunc(r.cfg.Allow, func(a string) bool { return strings.EqualFold(a, login) }) {
		return true, nil
	}
	if !r.cfg.AllowWrite {
		return false, nil
	}
	return r.w.mayPush(ctx, ownerName, login)
}

// findYou sets r.you, once a round.
func (r *round) findYou(ctx context.Context) error {
	if r.you != "" {
		return nil
	}
	if r.connect != nil {
		return r.findYouConnect(ctx)
	}
	you, err := r.w.viewer(ctx)
	if err != nil {
		return fmt.Errorf("who you are: %w", err)
	}
	if strings.EqualFold(you, r.cfg.Login) {
		return fmt.Errorf("gh is logged in as the bot, not as you: gh auth switch --hostname github.com --user <your login>")
	}
	r.you = you
	return nil
}

// answer starts, hands over or refuses what waits.
func (r *round) answer(ctx context.Context) error {
	if len(r.st.Pending) == 0 {
		return nil
	}
	repos, err := r.w.repos(ctx)
	if err != nil {
		return err
	}
	works, worksErr := r.w.works(ctx)
	if worksErr != nil {
		works, worksErr = nil, fmt.Errorf("which issues and PRs have work: %w", worksErr)
	}

	for _, asks := range groups(r.st.Pending) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := r.answerOne(ctx, asks, repos, works); err != nil {
			return err
		}
	}
	return errors.Join(r.save(), worksErr)
}

// groups puts the asks on one issue together: assigned and mentioned at
// once is one start. A split is work of its own, and each question gets its
// own answer.
func groups(pending []ask) [][]ask {
	var out [][]ask
	for _, a := range pending {
		i := slices.IndexFunc(out, func(g []ask) bool {
			return strings.EqualFold(g[0].Issue, a.Issue) && g[0].Split == a.Split && !g[0].Question && !a.Question
		})
		if i < 0 {
			out = append(out, nil)
			i = len(out) - 1
		}
		out[i] = append(out[i], a)
	}
	return out
}

// answerOne answers the asks on one issue or PR. works is nil when that is
// not known: then it is better to wait than to start a second agent.
func (r *round) answerOne(ctx context.Context, asks []ask, repos map[string]repo, works map[string]work) error {
	now := r.w.now()
	first, last := asks[0], asks[len(asks)-1]
	key := strings.ToLower(first.Issue)
	gh, _, _ := strings.Cut(key, "#")
	x, known := repos[gh]

	switch {
	case !known || !r.cfg.watches(x, gh):
		return r.refuse(ctx, asks, !known || x.allows("draft"), ourapp.NotHere)
	case first.Question:
		return r.question(ctx, first, x, works[key].State != noWork)
	case last.Closed:
		return r.refuse(ctx, asks, x.allows("draft"), closedText(last))
	case first.PR == nil && first.Split && !x.allows("pr"):
		return r.refuse(ctx, asks, x.allows("draft"), ourapp.SplitNeedsPR)
	case now.Sub(first.Found) > giveUp:
		return r.refuse(ctx, asks, x.allows("draft"), ourapp.TooLate)
	case first.PR == nil && first.Split:
		return r.start(ctx, asks, x)
	}

	if works == nil {
		return r.wait(asks, "Hagos does not say if there is work on it already")
	}
	has := works[key]
	if last.PR != nil {
		var err error
		if asks, err = r.takePR(ctx, asks, x); err != nil || len(asks) == 0 {
			return err
		}
		// The branch first: on a tie it has this machine's row, and the PR's
		// number may only be known on another one.
		has = better(works[branchKey(gh, last.PR.Branch)], has)
	}

	away := has.State == stopped && has.Machine != ""
	switch {
	case has.State == offlineEmpty:
		// Nobody there to tell, and an assignment has no text that fails to arrive.
		return r.wait(asks, "no agent ran in "+has.Worktree+", and its machine does not answer")
	case has.Worktree != "" && last.PR != nil && has.State != stopped:
		return r.handOverPR(ctx, asks, x, has.Worktree)
	case has.Worktree != "" && last.PR == nil && !away:
		return r.handOver(ctx, asks, has.Worktree)
	case has.State == queued:
		return r.wait(asks, "the work on it is in the queue")
	case slices.ContainsFunc(r.st.Starts, func(s started) bool { return s.Issue == key && !s.Question && now.Sub(s.At) < starting && !s.failed() }):
		return r.wait(asks, "the work on it is starting")
	case away && now.Sub(first.Found) < starting:
		// Someone else's start has a worktree before it has an agent.
		return r.wait(asks, "no agent runs in "+has.Worktree+"; one may be starting")
	case away:
		// Not a new agent here: that worktree may have work that is not pushed.
		r.logf("%s: no agent runs in %s", first.Issue, has.Worktree)
		return r.refuse(ctx, asks, x.allows("draft"), ourapp.OtherMachine)
	}
	if need, why := "pr", ourapp.PushNeedsPR; last.PR != nil && *r.cfg.Ship {
		// As hagos ship has it: under draft, agents push only to draft PRs.
		if last.PR.Draft {
			need, why = "draft", ourapp.PushNeedsDraft
		}
		if !x.allows(need) {
			return r.refuse(ctx, asks, x.allows("draft"), why)
		}
	}
	return r.start(ctx, asks, x)
}

// takePR refuses the asks on a PR that no agent can do, and gives the rest.
// It has the rules of hagos ship and hagos feedback: agents push only to your
// PRs and bots', and read only what people who can push wrote.
func (r *round) takePR(ctx context.Context, asks []ask, x repo) ([]ask, error) {
	if err := r.findYou(ctx); err != nil {
		return nil, r.wait(asks, err.Error())
	}
	pr := asks[len(asks)-1].PR
	switch {
	case pr.Fork:
		return nil, r.refuse(ctx, asks, x.allows("draft"), ourapp.Fork)
	case !pr.Bot && !strings.EqualFold(pr.Author, r.you):
		return nil, r.refuse(ctx, asks, x.allows("draft"), ourapp.OthersPR)
	}

	ownerName, _, _ := strings.Cut(asks[0].Issue, "#")
	var rest []ask
	for _, a := range asks {
		why := ""
		may, err := r.w.mayPush(ctx, ownerName, a.Author)
		switch {
		case err != nil:
			if err := r.wait([]ask{a}, "may @"+a.Author+" push: "+err.Error()); err != nil {
				return nil, err
			}
			continue
		case !may:
			why = ourapp.OnlyPushers
		case a.Split:
			why = ourapp.SplitOnPR
		case a.Review:
			why = ourapp.NoReviews
		default:
			rest = append(rest, a)
			continue
		}
		if err := r.refuse(ctx, []ask{a}, x.allows("draft"), why); err != nil {
			return nil, err
		}
	}
	return rest, nil
}

// wait leaves the asks for the next round, and logs why when that is new.
func (r *round) wait(asks []ask, why string) error {
	for i, p := range r.st.Pending {
		if !slices.ContainsFunc(asks, func(a ask) bool { return a.ID == p.ID }) || p.Why == why && !r.dryRun {
			continue
		}
		r.logf("%s: %s; waits: %s", p.Issue, p.what(), why)
		r.st.Pending[i].Why = why
	}
	return nil
}

// refuse answers that it can't: a 😕, and a comment with why when the
// repo's autonomy lets the bot comment. Else, or when GitHub does not take
// it, you get a notification. A text that goes to GitHub is one of ourapp's
// answers.
func (r *round) refuse(ctx context.Context, asks []ask, mayComment bool, text string) error {
	first := asks[0]
	r.logf("%s: %s, but refused: %s", first.Issue, first.what(), text)
	if r.dryRun {
		return nil
	}
	r.st.drop(asks)
	if err := r.st.save(); err != nil {
		return err
	}

	r.react(ctx, asks, confused)
	if mayComment {
		err := r.say.comment(ctx, first, text)
		if err == nil {
			return nil
		}
		r.logf("%s: could not comment: %v", first.Issue, err)
	}
	return r.notify(first.Issue+": nothing started", text)
}

// react answers each ask with a reaction. One that fails is only logged:
// it says nothing the work itself does not show.
func (r *round) react(ctx context.Context, asks []ask, content string) {
	for _, a := range asks {
		if err := r.say.react(ctx, a, content); err != nil {
			r.logf("%s: could not react: %v", a.Issue, err)
		}
	}
}

func (r *round) notify(title, body string) error {
	if r.dryRun {
		return nil
	}
	if err := r.out.Encode(notice{notification{Title: title, Body: body}}); err != nil {
		return fmt.Errorf("%w: %v", errOutput, err)
	}
	return nil
}

// full tells whether max_per_hour is reached. Then the asks wait.
func (r *round) full(asks []ask) (bool, error) {
	now := r.w.now()
	r.st.Starts = slices.DeleteFunc(r.st.Starts, func(s started) bool { return now.Sub(s.At) >= time.Hour })
	if len(r.st.Starts) < r.cfg.MaxPerHour {
		return false, nil
	}

	why := fmt.Sprintf("the bot started %d agents in the last hour (max_per_hour)", len(r.st.Starts))
	if !r.st.Full {
		r.st.Full = true
		if err := r.notify("@"+r.cfg.Login+" waits", strings.ToUpper(why[:1])+why[1:]+". The rest starts later, or never when it waits for a day."); err != nil {
			return true, err
		}
	}
	return true, r.wait(asks, why)
}

// start starts an agent on the issue, unless max_per_hour is reached, or
// the issue closed while the asks waited.
func (r *round) start(ctx context.Context, asks []ask, x repo) error {
	first := asks[0]
	now := r.w.now()
	if full, err := r.full(asks); full || err != nil {
		return err
	}

	// What waited was read a while ago: a PR may have closed the issue since.
	if slices.ContainsFunc(asks, func(a ask) bool { return a.Found.Before(r.began) }) {
		ownerName, number := first.where()
		is, _, err := r.bot.issue(ctx, ownerName, number)
		if err != nil {
			return r.wait(asks, "is it still open: "+err.Error())
		}
		if is.State != "OPEN" {
			return r.refuse(ctx, asks, x.allows("draft"), closedText(first))
		}
	}

	// The agent reads all of the issue or PR, not only what they asked.
	if ok, err := r.cleanThread(ctx, asks); !ok {
		return err
	}

	req := request{ID: first.ID, Issue: first.Issue, Repo: x.Name, Split: first.Split, Comment: x.allows("draft"), Asks: asks}
	s := start{Start: requestURLPrefix + req.ID, Key: strings.ToLower(first.Issue) + " " + req.ID, Repo: x.Name,
		Ship: *r.cfg.Ship && !first.Split, Labels: map[string]string{labelKey: first.Issue}}
	what := "an agent"
	if pr := asks[len(asks)-1].PR; pr != nil {
		req.PR, req.Ship = true, *r.cfg.Ship
		s.Branch, s.Base = pr.Branch, "origin/"+pr.Branch
		what = "an agent on its branch"
	} else if first.Split {
		s.Labels = map[string]string{labelKey + "-split": first.Issue}
		what = "an agent that splits it"
	}
	if r.dryRun {
		r.logf("%s: %s; would start %s in %s", first.Issue, first.what(), what, x.Name)
		return nil
	}

	// The request first: Hagos asks resolve for it right away. The state
	// last: after a crash in between, the line comes again with the same
	// key, and Hagos starts it once.
	r.logf("%s: %s; starting %s in %s", first.Issue, first.what(), what, x.Name)
	if err := req.save(); err != nil {
		return err
	}
	if err := r.out.Encode(s); err != nil {
		return fmt.Errorf("%w: %v", errOutput, err)
	}
	r.st.drop(asks)
	r.st.Full = false
	r.st.Starts = append(r.st.Starts, started{Issue: strings.ToLower(first.Issue), Request: req.ID, At: now})
	if err := r.st.save(); err != nil {
		return err
	}
	pruneRequests(now)
	r.react(ctx, asks, eyes)
	return nil
}

// handOver gives the asks to the agent that works on the issue already.
func (r *round) handOver(ctx context.Context, asks []ask, worktree string) error {
	said := slices.DeleteFunc(slices.Clone(asks), func(a ask) bool { return a.Text == "" })
	if len(said) == 0 {
		return r.tell(ctx, asks, worktree)
	}
	// Not on stdin: a machine behind the tunnel does not get that.
	return r.tell(ctx, asks, worktree, "prompt", worktree, followUp(said))
}

// handOverPR lets the PR's agent get the asks as any PR comment, with hagos
// feedback: then auto_pr_feedback does not send them too, and the agent's
// answers go to the right place.
func (r *round) handOverPR(ctx context.Context, asks []ask, x repo, worktree string) error {
	var open, resolved []ask
	for _, a := range asks {
		if a.Resolved {
			resolved = append(resolved, a)
		} else {
			open = append(open, a)
		}
	}

	if len(resolved) > 0 {
		// hagos feedback leaves these out.
		if err := r.refuse(ctx, resolved, x.allows("draft"), ourapp.ResolvedText); err != nil {
			return err
		}
	}
	if len(open) == 0 {
		return nil
	}
	return r.tell(ctx, open, worktree, "feedback", worktree)
}

// tell runs the hagos command that gives the asks to the agent in worktree
// (none when there is nothing to say).
func (r *round) tell(ctx context.Context, asks []ask, worktree string, command ...string) error {
	first := asks[0]
	if ok, err := r.cleanAsks(ctx, asks); !ok {
		return err
	}

	if r.dryRun {
		r.logf("%s: %s; would tell the agent in %s", first.Issue, first.what(), worktree)
		return nil
	}

	// Off the list before the agent gets it: a crash in between loses the
	// ask (it gets no 👀), where the other order would send it twice.
	before := slices.Clone(r.st.Pending)
	r.st.drop(asks)
	if err := r.st.save(); err != nil {
		r.st.Pending = before
		return err
	}
	if len(command) > 0 {
		// Not cut off when the watch stops: then nobody knows if it was sent.
		if _, err := r.w.run(context.WithoutCancel(ctx), "", hagos(), command...); err != nil {
			r.st.Pending = before
			return errors.Join(r.wait(asks, err.Error()), r.st.save())
		}
	}
	r.logf("%s: %s; %s works on it already, and knows now", first.Issue, first.what(), worktree)
	r.react(ctx, asks, eyes)
	return nil
}
