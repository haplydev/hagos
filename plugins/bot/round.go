package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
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

const closedText = "This issue is closed. Open it again, then ask me in a new comment."

var errOutput = errors.New("Hagos stopped reading")

// start is one line for Hagos' watch service.
type start struct {
	Start  string            `json:"start"`
	Key    string            `json:"key"`
	Repo   string            `json:"repo"`
	Ship   bool              `json:"ship,omitempty"`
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
	bot    *client
	cfg    config
	st     *state
	out    *json.Encoder
	log    io.Writer
	dryRun bool // only say what it would do, and why it skips the rest

	began time.Time     // an ask found before this has waited
	since time.Time     // asks from before this start nothing
	pause time.Duration // how long GitHub asks to wait
	you   string        // gh's login, once asked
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
	fmt.Fprintf(log, "watching what people ask @%s on GitHub, every %ds\n", cfg.Login, cfg.Poll)
	bot := w.bot(cfg.Login)
	enc := json.NewEncoder(out)
	for {
		st, err := loadState()
		if err != nil {
			return err
		}
		r := &round{w: w, bot: bot, cfg: cfg, st: st, out: enc, log: log}
		if err := r.run(ctx); err != nil && ctx.Err() == nil {
			if errors.Is(err, errOutput) {
				return err
			}
			fmt.Fprintln(log, err) // try again next time
		}

		select {
		case <-ctx.Done():
			return nil
		case <-time.After(max(time.Duration(cfg.Poll)*time.Second, r.pause)):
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

	r := &round{w: w, bot: w.bot(cfg.Login), cfg: cfg, st: st, log: out, dryRun: true, began: now, since: from}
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
		switch {
		case a.At.Before(r.since):
			r.skipf("%s: %s, but before the time it looks from (%s)", a.Issue, a.what(), r.since.Local().Format("2006-01-02 15:04"))
			continue
		case r.st.seen(a.ID):
			if !slices.ContainsFunc(r.st.Pending, func(p ask) bool { return p.ID == a.ID }) {
				r.skipf("%s: %s; answered already", a.Issue, a.what())
			}
			continue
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
		case !ok:
			r.logf("%s: %s, but may not start work (allow, allow_write)", a.Issue, a.what())
		case is.Type == "PullRequest":
			r.logf("%s: %s, but the bot takes only issues, not PRs", a.Issue, a.what())
			if err := r.notify(a.Issue+": nothing started", "@"+r.cfg.Login+" takes only issues, not PRs yet. hagos feedback gives the comments on a PR to its agent."); err != nil {
				return err
			}
		default:
			a.Found = r.w.now()
			r.st.Pending = append(r.st.Pending, a)
		}
		r.st.markSeen(a.ID)
	}
	return nil
}

// what says who asked, and how, for the log.
func (a ask) what() string {
	switch {
	case a.Text == "":
		return "@" + a.Author + " assigned it to the bot"
	case a.Editor != "":
		return "@" + a.Author + " mentioned the bot, in words @" + a.Editor + " edited"
	case a.Split:
		return "@" + a.Author + " asked for a split"
	}
	return "@" + a.Author + " mentioned the bot"
}

// asksIn finds what people ask the bot in an issue or a PR: a mention in
// the issue's own text or in a comment, and the newest assignment to the
// bot while it is still assigned. Not in a PR's text: ship writes that. Not
// what the bot or an agent wrote.
func asksIn(is *issue, ownerName, login string) []ask {
	base := ask{Issue: fmt.Sprintf("%s#%d", ownerName, is.Number), Title: is.Title, IssueNode: is.Node, Closed: is.State != "OPEN"}
	isBot := func(a *actor) bool { return a != nil && strings.EqualFold(a.Login, login) }

	var asks []ask
	add := func(id, node, url, body string, author, editor *actor, at time.Time) {
		rest, ok := mentions(body, login)
		if !ok || author == nil || isBot(author) || strings.Contains(body, replyMark) {
			return
		}
		a := base
		a.ID, a.Node, a.URL, a.Text, a.Author, a.At, a.Split = id, node, url, body, author.Login, at, isSplit(rest)
		if editor != nil && !strings.EqualFold(editor.Login, author.Login) {
			a.Editor = editor.Login
		}
		asks = append(asks, a)
	}
	if is.Type == "Issue" {
		add("i"+is.ID, is.Node, is.URL, is.Body, is.Author, is.Editor, is.CreatedAt)
	}
	for _, c := range is.Comments.Nodes {
		add("c"+c.ID, c.Node, c.URL, c.Body, c.Author, c.Editor, c.CreatedAt)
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

// allowed tells whether login may start work in the repo: you, the people
// in allow, and with allow_write who can push.
func (r *round) allowed(ctx context.Context, ownerName, login string) (bool, error) {
	if r.you == "" {
		you, err := r.w.viewer(ctx)
		if err != nil {
			return false, fmt.Errorf("who you are: %w", err)
		}
		if strings.EqualFold(you, r.cfg.Login) {
			return false, fmt.Errorf("gh is logged in as the bot, not as you: gh auth switch --hostname github.com --user <your login>")
		}
		r.you = you
	}
	if strings.EqualFold(login, r.you) || slices.ContainsFunc(r.cfg.Allow, func(a string) bool { return strings.EqualFold(a, login) }) {
		return true, nil
	}
	if !r.cfg.AllowWrite {
		return false, nil
	}
	return r.w.mayPush(ctx, ownerName, login)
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
	works, err := r.w.works(ctx)
	if err != nil {
		return fmt.Errorf("which issues have work: %w", err) // better wait than start a second agent
	}

	for _, asks := range groups(r.st.Pending) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := r.answerOne(ctx, asks, repos, works); err != nil {
			return err
		}
	}
	return r.save()
}

// groups puts the asks on one issue together: assigned and mentioned at
// once is one start. A split is work of its own.
func groups(pending []ask) [][]ask {
	var out [][]ask
	for _, a := range pending {
		i := slices.IndexFunc(out, func(g []ask) bool { return strings.EqualFold(g[0].Issue, a.Issue) && g[0].Split == a.Split })
		if i < 0 {
			out = append(out, nil)
			i = len(out) - 1
		}
		out[i] = append(out[i], a)
	}
	return out
}

func (r *round) answerOne(ctx context.Context, asks []ask, repos map[string]repo, works map[string]work) error {
	now := r.w.now()
	first, last := asks[0], asks[len(asks)-1]
	key := strings.ToLower(first.Issue)
	gh, _, _ := strings.Cut(key, "#")
	x, known := repos[gh]

	switch {
	case !known || !r.cfg.watches(x, gh):
		return r.refuse(ctx, asks, !known || x.allows("draft"), "I can't work in this repo: it is not set up on the machine that runs me.")
	case last.Closed:
		return r.refuse(ctx, asks, x.allows("draft"), closedText)
	case first.Split && !x.allows("pr"):
		return r.refuse(ctx, asks, x.allows("draft"), "A split opens issues here, and the `autonomy` of this repo does not allow that. It needs `pr`.")
	case now.Sub(first.Found) > giveUp:
		return r.refuse(ctx, asks, x.allows("draft"), "I could not get to this in a day. Ask me again in a new comment.")
	case first.Split:
		return r.start(ctx, asks, x)
	}

	has := works[key]
	switch {
	case has.Worktree != "":
		return r.handOver(ctx, asks, has.Worktree)
	case has.Queued:
		return r.wait(asks, "the work on it is in the queue")
	case slices.ContainsFunc(r.st.Starts, func(s started) bool { return s.Issue == key && now.Sub(s.At) < starting && !s.failed() }):
		return r.wait(asks, "the work on it is starting")
	}
	return r.start(ctx, asks, x)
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
// it, you get a notification. text is always our own words.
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
		err := r.bot.comment(ctx, first.IssueNode, text)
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
		if err := r.bot.react(ctx, a.Node, content); err != nil {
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

// start starts an agent on the issue, unless max_per_hour is reached, or
// the issue closed while the asks waited.
func (r *round) start(ctx context.Context, asks []ask, x repo) error {
	first := asks[0]
	now := r.w.now()
	r.st.Starts = slices.DeleteFunc(r.st.Starts, func(s started) bool { return now.Sub(s.At) >= time.Hour })
	if len(r.st.Starts) >= r.cfg.MaxPerHour {
		why := fmt.Sprintf("the bot started %d agents in the last hour (max_per_hour)", len(r.st.Starts))
		if !r.st.Full {
			r.st.Full = true
			if err := r.notify("@"+r.cfg.Login+" waits", strings.ToUpper(why[:1])+why[1:]+". The rest starts later, or never when it waits for a day."); err != nil {
				return err
			}
		}
		return r.wait(asks, why)
	}

	// What waited was read a while ago: a PR may have closed the issue since.
	if slices.ContainsFunc(asks, func(a ask) bool { return a.Found.Before(r.began) }) {
		ownerName, n, _ := strings.Cut(first.Issue, "#")
		number, _ := strconv.Atoi(n)
		is, _, err := r.bot.issue(ctx, ownerName, number)
		if err != nil {
			return r.wait(asks, "is the issue still open: "+err.Error())
		}
		if is.State != "OPEN" {
			return r.refuse(ctx, asks, x.allows("draft"), closedText)
		}
	}

	req := request{ID: first.ID, Issue: first.Issue, Repo: x.Name, Split: first.Split, Comment: x.allows("draft"), Asks: asks}
	s := start{Start: requestURLPrefix + req.ID, Key: strings.ToLower(first.Issue) + " " + req.ID, Repo: x.Name,
		Ship: *r.cfg.Ship && !first.Split, Labels: map[string]string{labelKey: first.Issue}}
	what := "an agent"
	if first.Split {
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
	first := asks[0]
	said := slices.DeleteFunc(slices.Clone(asks), func(a ask) bool { return a.Text == "" })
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
	if len(said) > 0 {
		// Not on stdin: a machine behind the tunnel does not get that. Not
		// cut off when the watch stops: then nobody knows if it was sent.
		if _, err := r.w.run(context.WithoutCancel(ctx), "", hagos(), "prompt", worktree, followUp(said)); err != nil {
			r.st.Pending = before
			return errors.Join(r.wait(asks, err.Error()), r.st.save())
		}
	}
	r.logf("%s: %s; %s works on it already, and knows now", first.Issue, first.what(), worktree)
	r.react(ctx, asks, eyes)
	return nil
}
