package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/connect"
	"github.com/haplydev/hagos/internal/connect/hub"
	"github.com/haplydev/hagos/internal/ourapp"
)

const connectConfig = `{"connect": true}`

func TestMain(m *testing.M) {
	quickAnswer = 10 * time.Millisecond
	os.Exit(m.Run())
}

// fakeConnect plays Hagos Connect in front of fake.
type fakeConnect struct {
	*fake
	srv     *httptest.Server
	waiting []connect.Event
	calls   []string       // "take e1 true", "EYES t1", "refuse t1 fork"
	status  map[string]int // what a path answers, when not with success
	onTake  func()

	onAnswer func(text string)
}

func newFakeConnect(t *testing.T) *fakeConnect {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	c := &fakeConnect{fake: newFake(t), status: map[string]int{}}
	c.youToken = true
	c.srv = httptest.NewServer(http.HandlerFunc(c.answer))
	t.Cleanup(c.srv.Close)
	c.connect(t)
	c.now = c.now.Add(time.Minute)
	return c
}

// connect writes the login hagos connect would.
func (c *fakeConnect) connect(t *testing.T) {
	t.Helper()
	l := &hub.Login{URL: c.srv.URL, App: "hagos-bot", ClientID: "app", Hub: "hub-hub-hub-hub-1", User: connect.Me{ID: 11, Login: "hanse"},
		Since: c.now, Access: "ghu_1"}
	if err := l.Save(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (c *fakeConnect) answer(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Hub, Event, Ticket, Content, Code, Text string
		Mine                                    bool
		Repos                                   []string
	}
	_ = json.NewDecoder(r.Body).Decode(&in)
	if status := c.status[r.URL.Path]; status != 0 {
		http.Error(w, "no", status)
		return
	}
	switch r.URL.Path {
	case "/v1/next":
		if len(c.waiting) > 0 {
			_ = json.NewEncoder(w).Encode(c.waiting[0])
			return
		}
	case "/v1/take":
		c.calls = append(c.calls, fmt.Sprintf("take %s %v", in.Event, in.Mine))
		c.waiting = slices.DeleteFunc(c.waiting, func(e connect.Event) bool { return e.ID == in.Event })
		if c.onTake != nil {
			c.onTake()
		}
	case "/v1/react":
		c.calls = append(c.calls, in.Content+" "+in.Ticket)
	case "/v1/refuse":
		c.calls = append(c.calls, "refuse "+in.Ticket+" "+in.Code)
	case "/v1/answer":
		c.calls = append(c.calls, "answer "+in.Ticket+" "+in.Text)
		if c.onAnswer != nil {
			c.onAnswer(in.Text)
		}
	case "/v1/whoami":
		_ = json.NewEncoder(w).Encode(connect.Me{ID: 11, Login: "hanse"})
		return
	case "/v1/repos":
		out := connect.Repos{Repos: []string{}}
		for _, r := range in.Repos {
			if slices.Contains(c.visible, r) {
				out.Repos = append(out.Repos, r)
			}
		}
		_ = json.NewEncoder(w).Encode(out)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// offer lets an event wait, about a node on hanse/app#n. Its ticket is t<id>.
func (c *fakeConnect) offer(id, kind string, n int, node string) {
	c.waiting = append(c.waiting, connect.Event{ID: id, Kind: kind, Repo: "hanse/app", Number: n, Node: node, At: c.now, Ticket: "t" + id})
}

// listen runs one round, and gives what it printed and logged.
func (c *fakeConnect) listen(cfgJSON string) ([]start, []notification, string, error) {
	c.t.Helper()
	c.t.Setenv("HAGOS_PLUGIN_CONFIG", cfgJSON)
	cfg, err := loadConfig()
	if err != nil {
		c.t.Fatal(err)
	}
	st, err := loadState()
	if err != nil {
		c.t.Fatal(err)
	}
	login, err := hub.Load()
	if err != nil {
		c.t.Fatal(err)
	}
	var out, log bytes.Buffer
	r := connectRound(c.world(), cfg, st, login)
	r.out, r.log = json.NewEncoder(&out), &log
	var answered time.Time
	_, runErr := r.runConnect(c.t.Context(), true, &answered)
	starts, notes := printed(c.t, &out)
	return starts, notes, log.String(), runErr
}

func (c *fakeConnect) wantCalls(want ...string) {
	c.t.Helper()
	if !slices.Equal(c.calls, want) {
		c.t.Errorf("calls = %q\nwant %q", c.calls, want)
	}
	if len(c.posts) != 0 {
		c.t.Errorf("posted on GitHub with your own login: %q", c.posts)
	}
}

func TestConnectMentionStartsWork(t *testing.T) {
	c := newFakeConnect(t)
	c.issue(12)
	c.says(12, 77, "hanse", "@hagos-bot fix this")
	c.offer("1", connect.Comment, 12, "C_77")

	starts, _, log, err := c.listen(connectConfig)
	if err != nil || len(starts) != 1 || starts[0].Repo != "app" || !starts[0].Ship {
		t.Fatalf("starts = %+v, %v\n%s", starts, err, log)
	}
	c.wantCalls("take 1 true", "EYES t1")
	if r := resolveStart(t, starts[0]); r.Task != "hanse/app#12" || !strings.Contains(r.Context, "fix this") {
		t.Errorf("resolved = %+v", r)
	}

	// The PR is there: the answer goes through Connect too.
	c.calls = nil
	c.event(t, connectConfig, `{"type": "pr", "task": {"link": "`+starts[0].Start+`"}}`)
	c.wantCalls("ROCKET t1")

	// The same comment in a new event, as after an edit, starts nothing.
	c.calls = nil
	c.offer("2", connect.Comment, 12, "C_77")
	if starts, _, _, _ := c.listen(connectConfig); len(starts) != 0 {
		t.Errorf("started again: %+v", starts)
	}
	c.wantCalls("take 2 true")
}

func (c *fakeConnect) event(t *testing.T, cfgJSON, line string) {
	t.Helper()
	t.Setenv("HAGOS_PLUGIN_CONFIG", cfgJSON)
	var log bytes.Buffer
	if err := run(t.Context(), c.world(), []string{"event"}, strings.NewReader(line), &log, &log); err != nil {
		t.Fatalf("event: %v\n%s", err, &log)
	}
}

func TestConnectTrustsGitHubNotTheEvent(t *testing.T) {
	for name, tc := range map[string]struct {
		setup func(c *fakeConnect)
		log   string
		gone  bool // nothing asks there
	}{
		"another person's comment": {func(c *fakeConnect) { c.says(12, 77, "eve", "@hagos-bot fix") }, "only your own words", false},
		"no mention there":         {func(c *fakeConnect) { c.says(12, 77, "hanse", "fix this") }, "nobody asks", true},
		"another comment asks":     {func(c *fakeConnect) { c.says(12, 78, "hanse", "@hagos-bot fix") }, "nobody asks", true},
		"from before the login": {func(c *fakeConnect) {
			c.says(12, 77, "hanse", "@hagos-bot fix")
			c.issues["hanse/app#12"].Comments.Nodes[0].CreatedAt = t0.Add(-time.Hour)
		}, "before hagos connect", false},
		"words someone else edited": {func(c *fakeConnect) {
			c.says(12, 77, "hanse", "@hagos-bot fix")
			c.issues["hanse/app#12"].Comments.Nodes[0].Editor = &actor{"eve"}
		}, "only your own words", false},
		"allow does nothing": {func(c *fakeConnect) { c.says(12, 77, "anna", "@hagos-bot fix") }, "only your own words", false},
	} {
		t.Run(name, func(t *testing.T) {
			c := newFakeConnect(t)
			c.issue(12)
			c.pushers = []string{"anna"}
			tc.setup(c)
			c.offer("1", connect.Comment, 12, "C_77")

			cfg := `{"connect": true, "allow": ["anna"], "allow_write": true}`
			starts, notes, log, err := c.listen(cfg)
			if err != nil || len(starts)+len(notes) != 0 || !strings.Contains(log, tc.log) {
				t.Errorf("starts = %+v, notes = %+v, %v\n%s", starts, notes, err, log)
			}

			c.now = c.now.Add(settle)
			starts, notes, _, err = c.listen(cfg)
			if err != nil || len(starts) != 0 || (len(notes) == 1) != tc.gone {
				t.Errorf("later: starts = %+v, notes = %+v, %v", starts, notes, err)
			}
			c.wantCalls("take 1 true")
		})
	}
}

// GitHub can tell Connect of something a moment before a read shows it.
func TestConnectBeforeGitHubShowsIt(t *testing.T) {
	for name, tc := range map[string]struct {
		kind, node   string
		before, then func(c *fakeConnect)
	}{
		"a comment": {connect.Comment, "C_77", func(c *fakeConnect) { c.issue(12) },
			func(c *fakeConnect) { c.says(12, 77, "hanse", "@hagos-bot fix this") }},
		"a new issue": {connect.Issue, "I_12", func(c *fakeConnect) { c.down["hanse/app#12"] = "NOT_FOUND" },
			func(c *fakeConnect) {
				delete(c.down, "hanse/app#12")
				is := c.issue(12)
				is.Body, is.Author, is.CreatedAt = "@hagos-bot fix this", &actor{"hanse"}, c.now
			}},
	} {
		t.Run(name, func(t *testing.T) {
			c := newFakeConnect(t)
			tc.before(c)
			c.offer("1", tc.kind, 12, tc.node)
			if starts, notes, _, err := c.listen(connectConfig); err != nil || len(starts)+len(notes) != 0 {
				t.Fatalf("starts = %+v, notes = %+v, %v", starts, notes, err)
			}

			tc.then(c)
			c.now = c.now.Add(25 * time.Second)
			if starts, _, log, err := c.listen(connectConfig); err != nil || len(starts) != 1 {
				t.Errorf("starts = %+v, %v\n%s", starts, err, log)
			}
			c.wantCalls("take 1 true", "EYES t1")
		})
	}
}

// A hub that was away for days: many wrote after you did.
func TestConnectCommentWithManyNewer(t *testing.T) {
	for name, tc := range map[string]struct {
		kind, node string
		setup      func(c *fakeConnect)
		want       bool
	}{
		"a comment": {connect.Comment, "C_77", func(c *fakeConnect) { c.says(20, 77, "hanse", "@hagos-bot fix this") }, true},
		"a review": {connect.Review, "R_77", func(c *fakeConnect) {
			pr := c.issues["hanse/app#20"]
			pr.Reviews.Nodes = []comment{{Node: "R_77", ID: "77", URL: pr.URL + "#r", Body: "@hagos-bot fix this", CreatedAt: c.now, Author: &actor{"hanse"}}}
		}, true},
		"a comment on a line":      {connect.ReviewComment, "RC_77", func(c *fakeConnect) { c.saysOnLine(20, 77, "hanse", "@hagos-bot fix this", false) }, true},
		"on another PR":            {connect.Comment, "C_77", func(c *fakeConnect) { c.pull(21, "hanse"); c.says(21, 77, "hanse", "@hagos-bot fix this") }, false},
		"another person's comment": {connect.Comment, "C_77", func(c *fakeConnect) { c.says(20, 77, "eve", "@hagos-bot fix this") }, false},
	} {
		t.Run(name, func(t *testing.T) {
			c := newFakeConnect(t)
			c.pull(20, "hanse")
			tc.setup(c)
			c.older = []string{tc.node}
			c.offer("1", tc.kind, 20, tc.node)

			starts, _, log, err := c.listen(connectConfig)
			if err != nil || (len(starts) == 1) != tc.want {
				t.Errorf("starts = %+v, %v\n%s", starts, err, log)
			}
			if !tc.want {
				c.wantCalls("take 1 true")
			}
		})
	}
}

// hagos feedback leaves out resolved threads, so 👀 would be a lie. The thread
// is on the second page.
func TestConnectOlderCommentInAThread(t *testing.T) {
	for name, tc := range map[string]struct {
		resolved bool
		fed      int
		calls    []string
	}{
		"open":     {false, 1, []string{"take 1 true", "EYES t1"}},
		"resolved": {true, 0, []string{"take 1 true", "CONFUSED t1", "refuse t1 " + ourapp.Code(ourapp.ResolvedText)}},
	} {
		t.Run(name, func(t *testing.T) {
			c := newFakeConnect(t)
			c.pull(20, "hanse")
			c.list = prWorktree
			c.saysOnLine(20, 6, "hanse", "looks fine", !tc.resolved)
			c.saysOnLine(20, 77, "hanse", "@hagos-bot rename this", tc.resolved)
			c.older = []string{"RC_77"}
			c.offer("1", connect.ReviewComment, 20, "RC_77")

			_, _, log, err := c.listen(connectConfig)
			if err != nil || len(c.fed) != tc.fed {
				t.Errorf("fed = %q, %v\n%s", c.fed, err, log)
			}
			c.wantCalls(tc.calls...)
		})
	}
}

func TestConnectTextOurAppChanged(t *testing.T) {
	c := newFakeConnect(t)
	c.issue(12)
	c.says(12, 77, "hanse", "@hagos-bot fix this")
	c.edits = map[string][]ourapp.Who{"C_77": {theApp}}
	c.offer("1", connect.Comment, 12, "C_77")

	starts, notes, _, err := c.listen(connectConfig)
	if err != nil || len(starts) != 0 || len(notes) != 1 {
		t.Errorf("starts = %+v, notes = %+v, %v", starts, notes, err)
	}
	c.wantCalls("take 1 true", "CONFUSED t1")
}

func TestConnectLabel(t *testing.T) {
	you, eve := &ourapp.Who{Login: "hanse", Type: "User"}, &ourapp.Who{Login: "eve", Type: "User"}
	at := t0.Add(2 * time.Minute)
	for name, tc := range map[string]struct {
		labels []string
		events []labeled
		later  time.Duration
		want   int
	}{
		"yours":                      {labels: []string{"bug", "Hagos"}, events: []labeled{{"LE_1", at, you, label{"Hagos"}}}, want: 1},
		"taken off since":            {labels: []string{"bug"}, events: []labeled{{"LE_1", at, you, label{"hagos"}}}},
		"someone else's":             {labels: []string{"hagos"}, events: []labeled{{"LE_1", at, eve, label{"hagos"}}}},
		"an App with your name":      {labels: []string{"hagos"}, events: []labeled{{"LE_1", at, &ourapp.Who{Login: "hanse", Type: "Bot"}, label{"hagos"}}}},
		"another label of yours":     {labels: []string{"hagos"}, events: []labeled{{"LE_0", at, eve, label{"hagos"}}, {"LE_1", at, you, label{"bug"}}}},
		"from before hagos connect":  {labels: []string{"hagos"}, events: []labeled{{"LE_1", t0.Add(-time.Hour), you, label{"hagos"}}}},
		"more than a week old":       {labels: []string{"hagos"}, events: []labeled{{"LE_1", at, you, label{"hagos"}}}, later: 8 * 24 * time.Hour},
		"by someone who is gone now": {labels: []string{"hagos"}, events: []labeled{{"LE_1", at, nil, label{"hagos"}}}},
	} {
		t.Run(name, func(t *testing.T) {
			c := newFakeConnect(t)
			is := c.issue(12)
			for _, l := range tc.labels {
				is.Labels.Nodes = append(is.Labels.Nodes, label{l})
			}
			is.Labeled.Nodes = tc.events
			c.now = c.now.Add(2*time.Minute + tc.later)
			c.offer("1", connect.Label, 12, "I_12")

			starts, _, log, err := c.listen(connectConfig)
			if err != nil || len(starts) != tc.want {
				t.Fatalf("starts = %+v, %v\n%s", starts, err, log)
			}
			if tc.want == 0 {
				c.wantCalls("take 1 true")
				return
			}
			c.wantCalls("take 1 true", "EYES t1")
			if r := resolveStart(t, starts[0]); r.Task != "hanse/app#12" || r.Context != "" {
				t.Errorf("resolved = %+v", r)
			}
		})
	}
}

func TestConnectRepoThatIsNotHere(t *testing.T) {
	for name, tc := range map[string]struct{ repo, config string }{
		"no checkout":  {"hanse/elsewhere", connectConfig},
		"not in repos": {"hanse/app", `{"connect": true, "repos": ["other"]}`},
	} {
		t.Run(name, func(t *testing.T) {
			c := newFakeConnect(t)
			c.offer("1", connect.Comment, 12, "C_77")
			c.waiting[0].Repo = tc.repo

			starts, notes, _, err := c.listen(tc.config)
			if err != nil || len(starts)+len(notes) != 0 || c.reads != 0 {
				t.Errorf("starts = %+v, notes = %+v, %d reads, %v", starts, notes, c.reads, err)
			}
			c.wantCalls("take 1 false")
			if st, _ := loadState(); len(st.Offers) != 0 {
				t.Errorf("offers left: %+v", st.Offers)
			}
		})
	}
}

func TestConnectRefusals(t *testing.T) {
	c := newFakeConnect(t)
	c.issue(12).State = "CLOSED"
	c.says(12, 77, "hanse", "@hagos-bot fix this")
	c.offer("1", connect.Comment, 12, "C_77")
	if starts, notes, _, err := c.listen(connectConfig); err != nil || len(starts)+len(notes) != 0 {
		t.Errorf("starts = %+v, notes = %+v, %v", starts, notes, err)
	}
	c.wantCalls("take 1 true", "CONFUSED t1", "refuse t1 closed-issue")

	// Connect won't comment: you get a notification.
	c.status["/v1/refuse"] = http.StatusGone
	c.says(12, 78, "hanse", "@hagos-bot please")
	c.offer("2", connect.Comment, 12, "C_78")
	if _, notes, _, err := c.listen(connectConfig); err != nil || len(notes) != 1 || notes[0].Body != ourapp.ClosedIssue {
		t.Errorf("notes = %+v, %v", notes, err)
	}
}

func TestConnectFailuresTryAgain(t *testing.T) {
	c := newFakeConnect(t)
	c.issue(12)
	c.says(12, 77, "hanse", "@hagos-bot fix this")
	c.offer("1", connect.Comment, 12, "C_77")

	// Connect does not hear that this hub takes it: no start.
	c.status["/v1/take"] = http.StatusBadGateway
	if starts, _, _, err := c.listen(connectConfig); err == nil || len(starts) != 0 {
		t.Fatalf("take down: %+v, %v", starts, err)
	}
	delete(c.status, "/v1/take")

	// Connect heard it, and then GitHub is down. Connect does not give the
	// event again, so the plugin must know it.
	c.down["hanse/app#12"] = "SOMETHING_WENT_WRONG"
	if starts, _, _, err := c.listen(connectConfig); err == nil || len(starts) != 0 {
		t.Fatalf("GitHub down: %+v, %v", starts, err)
	}
	if len(c.waiting) != 0 {
		t.Fatal("not taken")
	}
	delete(c.down, "hanse/app#12")

	// It starts once GitHub is back, also when Connect is down then.
	c.status["/v1/next"] = http.StatusBadGateway
	starts, _, _, err := c.listen(connectConfig)
	if err == nil || len(starts) != 1 {
		t.Fatalf("back: %+v, %v", starts, err)
	}
	c.wantCalls("take 1 true", "EYES t1")
}

func TestConnectEventAnotherHubHas(t *testing.T) {
	c := newFakeConnect(t)
	c.issue(12)
	c.says(12, 77, "hanse", "@hagos-bot fix this")
	c.offer("1", connect.Comment, 12, "C_77")
	c.status["/v1/take"] = http.StatusConflict

	starts, _, log, err := c.listen(connectConfig)
	if err != nil || len(starts) != 0 || !strings.Contains(log, "left alone") {
		t.Errorf("starts = %+v, %v\n%s", starts, err, log)
	}
	if st, _ := loadState(); len(st.Offers)+len(st.Pending) != 0 {
		t.Errorf("state = %+v", st)
	}
}

func TestConnectYouCannotReadTheIssue(t *testing.T) {
	c := newFakeConnect(t)
	c.issue(12)
	c.down["hanse/app#12"] = "NOT_FOUND"
	c.offer("1", connect.Comment, 12, "C_77")
	if _, notes, _, err := c.listen(connectConfig); err != nil || len(notes) != 0 {
		t.Errorf("at once: notes = %+v, %v", notes, err)
	}

	c.now = c.now.Add(settle)
	starts, notes, _, err := c.listen(connectConfig)
	if err != nil || len(starts) != 0 || len(notes) != 1 || notes[0].Title != "hanse/app#12: nothing started" {
		t.Errorf("starts = %+v, notes = %+v, %v", starts, notes, err)
	}
	c.wantCalls("take 1 true", "CONFUSED t1")
}

func TestConnectEventItDoesNotKnow(t *testing.T) {
	for name, change := range map[string]func(e *connect.Event){
		"kind":   func(e *connect.Event) { e.Kind = "discussion" },
		"repo":   func(e *connect.Event) { e.Repo = "../etc/passwd" },
		"number": func(e *connect.Event) { e.Number = -1 },
		"ticket": func(e *connect.Event) { e.Ticket = "" },
	} {
		t.Run(name, func(t *testing.T) {
			c := newFakeConnect(t)
			c.offer("1", connect.Comment, 12, "C_77")
			change(&c.waiting[0])
			_, notes, _, err := c.listen(connectConfig)
			if err != nil || len(notes) != 1 || c.reads != 0 {
				t.Errorf("notes = %+v, %d reads, %v", notes, c.reads, err)
			}
			c.wantCalls("take 1 true")
		})
	}
}

func TestConnectOtherGhUser(t *testing.T) {
	c := newFakeConnect(t)
	c.issue(12)
	c.says(12, 77, "hanse", "@hagos-bot fix this")
	c.offer("1", connect.Comment, 12, "C_77")
	c.youID = 99

	starts, _, _, err := c.listen(connectConfig)
	if err == nil || !strings.Contains(err.Error(), "gh auth switch") || len(starts) != 0 {
		t.Errorf("starts = %+v, %v", starts, err)
	}
	c.wantCalls() // it is not taken, so it waits
}

func TestConnectTellsOnceWhyNothingStarts(t *testing.T) {
	c := newFakeConnect(t)
	c.issue(12)
	c.offer("1", connect.Comment, 12, "C_77")
	tell := func(want string) {
		t.Helper()
		_, _, _, err := c.listen(connectConfig)
		st, loadErr := loadState()
		if loadErr != nil {
			t.Fatal(loadErr)
		}

		var out bytes.Buffer
		if err := tellStopped(st, json.NewEncoder(&out), err); err != nil {
			t.Fatal(err)
		}
		_, notes := printed(t, &out)
		if want == "" && len(notes) != 0 || want != "" && (len(notes) != 1 || !strings.Contains(notes[0].Body, want)) {
			t.Errorf("notes = %+v, want %q (%v)", notes, want, err)
		}
	}

	c.status["/v1/next"] = http.StatusUnauthorized
	tell("run hagos connect")
	tell("")

	// Another reason is told too, and one that is not yours to fix is not.
	c.status["/v1/next"] = http.StatusConflict // too many hubs
	tell("no")
	c.status["/v1/next"] = http.StatusBadGateway
	tell("")
	delete(c.status, "/v1/next")
	c.youID = 99
	tell("gh auth switch")
	tell("")

	// All is well, and then it happens again.
	c.youID = 0
	tell("")
	c.status["/v1/next"] = http.StatusUnauthorized
	tell("run hagos connect")
}

// After hagos connect off, the answers to old work have nowhere to go. They
// must not hold back the events after them, or be posted as you.
func TestEventAfterConnectOff(t *testing.T) {
	c := newFakeConnect(t)
	c.issue(12)
	c.says(12, 77, "hanse", "@hagos-bot fix this")
	c.offer("1", connect.Comment, 12, "C_77")
	starts, _, _, err := c.listen(connectConfig)
	if err != nil || len(starts) != 1 {
		t.Fatalf("starts = %+v, %v", starts, err)
	}
	c.calls = nil
	if err := os.Remove(hub.File()); err != nil {
		t.Fatal(err)
	}
	c.event(t, botConfig, `{"type": "failed", "start": "`+starts[0].Start+`"}`)
	c.wantCalls()
}

func TestAnswerToOldLoginWithConnect(t *testing.T) {
	c := newFakeConnect(t)
	req := request{ID: "c77", Issue: "hanse/app#12", Repo: "app", Comment: true, Asks: []ask{{ID: "c77", Issue: "hanse/app#12", Node: "C_77", IssueNode: "I_12"}}}
	if err := req.save(); err != nil {
		t.Fatal(err)
	}
	c.event(t, connectConfig, `{"type": "failed", "start": "`+requestURLPrefix+`c77"}`)
	c.wantCalls()
}

func TestConnectDoctor(t *testing.T) {
	text := func(lines []doctorLine) string {
		var b strings.Builder
		for _, l := range lines {
			fmt.Fprintf(&b, "%v %s\n", l.OK, l.Text)
		}
		return b.String()
	}
	for name, tc := range map[string]struct {
		setup func(c *fakeConnect)
		cfg   config
		want  string
	}{
		"fine":            {want: "true @hagos-bot can be mentioned in hanse/app\n"},
		"allow":           {cfg: config{Allow: []string{"anna"}}, want: "false allow and allow_write do nothing"},
		"no login":        {setup: func(*fakeConnect) { _ = os.Remove(hub.File()) }, want: "false connect = true, but this machine is not connected"},
		"another user":    {setup: func(c *fakeConnect) { c.youID = 99 }, want: "false gh is logged in as hanse, and Hagos Connect as hanse"},
		"logged out":      {setup: func(c *fakeConnect) { c.status["/v1/whoami"] = http.StatusUnauthorized }, want: "false the login for Hagos Connect does not work"},
		"Connect down":    {setup: func(c *fakeConnect) { c.status["/v1/whoami"] = http.StatusBadGateway }, want: "false Connect: no (HTTP 502)"},
		"a bot of yours":  {cfg: config{Login: "my-bot"}, want: "true @my-bot is only for approvals"},
		"too many hubs":   {setup: func(*fakeConnect) { _ = (&state{Stopped: "you have 10 hubs"}).save() }, want: "false the last time it listened, nothing could start: you have 10 hubs"},
		"not installed":   {setup: func(c *fakeConnect) { c.visible = nil }, want: "false @hagos-bot reaches none of your repos"},
		"a repo it lacks": {cfg: config{Repos: []string{"app", "other", "nope"}}, want: "false @hagos-bot does not reach hanse/other"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newFakeConnect(t)
			if tc.setup != nil {
				tc.setup(c)
			}
			tc.cfg.Connect = true
			if got := text(doctor(t.Context(), c.world(), tc.cfg)); !strings.Contains(got, tc.want) {
				t.Errorf("doctor:\n%swant %q", got, tc.want)
			}
		})
	}
}

func TestConnectCheckStartsNothing(t *testing.T) {
	c := newFakeConnect(t)
	c.issue(12)
	c.says(12, 77, "hanse", "@hagos-bot fix this")
	c.offer("1", connect.Comment, 12, "C_77")
	t.Setenv("HAGOS_PLUGIN_CONFIG", connectConfig)
	var out bytes.Buffer
	if err := run(t.Context(), c.world(), []string{"check"}, nil, &out, &out); err != nil || !strings.Contains(out.String(), "nothing waits") {
		t.Errorf("check: %v\n%s", err, &out)
	}
	c.wantCalls()
}

func TestConnectWatch(t *testing.T) {
	c := newFakeConnect(t)
	c.issue(12)
	c.says(12, 77, "hanse", "@hagos-bot fix this")
	c.offer("1", connect.Comment, 12, "C_77")
	t.Setenv("HAGOS_PLUGIN_CONFIG", connectConfig)

	// It stops soon after the start line, also while it waits for Connect.
	ctx, stop := context.WithTimeout(t.Context(), time.Minute)
	defer stop()
	out, in := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, c.world(), []string{"watch"}, nil, in, io.Discard)
		_ = in.Close()
	}()
	var s start
	if err := json.NewDecoder(out).Decode(&s); err != nil || s.Repo != "app" {
		t.Fatalf("start = %+v, %v", s, err)
	}
	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("it did not stop")
	}
}
