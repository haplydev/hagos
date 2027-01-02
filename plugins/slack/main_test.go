package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// fakeSlack answers the Web API methods the plugin uses. reactions holds
// what reactions.list returns; tests change it between polls.
type fakeSlack struct {
	mu        sync.Mutex
	reactions []reactedItem
	calls     []string
	forms     []url.Values // the parameters of each call
}

func (f *fakeSlack) serve(t *testing.T) *client {
	t.Helper()
	thread := []message{
		{User: "U1", Text: "Checkout fails on *Safari* for <@U2>\nsee <https://linear.app/x/issue/ENG-1|ENG-1>", TS: "1700000000.000100", ThreadTS: "1700000000.000100"},
		{User: "U2", Text: "Same here &amp; on iOS <!here>", TS: "1700000001.000200", ThreadTS: "1700000000.000100",
			Files: []struct {
				Name  string `json:"name"`
				Title string `json:"title"`
			}{{Name: "shot.png"}}},
		{BotID: "B1", BotProfile: &struct{ Name string }{"Sentry"}, Text: "New issue", TS: "1700000002.000300", ThreadTS: "1700000000.000100"},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		method := strings.TrimPrefix(r.URL.Path, "/")
		f.mu.Lock()
		f.calls = append(f.calls, method)
		f.forms = append(f.forms, r.Form)
		f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer xoxp-test" {
			json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid_auth"})
			return
		}
		var resp map[string]any
		switch method {
		case "auth.test":
			w.Header().Set("X-OAuth-Scopes", strings.Join(scopes, ","))
			resp = map[string]any{"user_id": "UME", "team": "Acme"}
		case "users.info":
			names := map[string]string{"U1": "Kari Nordmann", "U2": "Ola", "UME": "Me"}
			resp = map[string]any{"user": map[string]any{"profile": map[string]any{"real_name": names[r.Form.Get("user")]}}}
		case "conversations.info":
			ch := map[string]any{"id": r.Form.Get("channel"), "name": "team-checkout"}
			if r.Form.Get("channel") == "CEXT" {
				ch = map[string]any{"id": "CEXT", "name": "partner", "is_ext_shared": true}
			}
			resp = map[string]any{"channel": ch}
		case "conversations.replies":
			if r.Form.Get("channel") == "CGONE" {
				json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "channel_not_found"})
				return
			}
			switch r.Form.Get("ts") {
			case "1700000000.000100":
				resp = map[string]any{"messages": thread}
			case "1700000001.000200": // a reply: Slack gives the reply
				resp = map[string]any{"messages": thread[1:2]}
			default:
				resp = map[string]any{"messages": []message{}}
			}
		case "chat.getPermalink":
			resp = map[string]any{"permalink": "https://acme.slack.com/archives/" + r.Form.Get("channel") + "/p" + strings.ReplaceAll(r.Form.Get("message_ts"), ".", "")}
		case "chat.postMessage":
			resp = map[string]any{"ts": "1700000009.000900"}
		case "reactions.add":
			if r.Form.Get("name") == "already" {
				resp = map[string]any{"ok": false, "error": "already_reacted"}
			} else {
				resp = map[string]any{}
			}
		case "reactions.list":
			f.mu.Lock()
			resp = map[string]any{"items": f.reactions}
			f.mu.Unlock()
		default:
			resp = map[string]any{"ok": false, "error": "unknown_method"}
		}
		if _, ok := resp["ok"]; !ok {
			resp["ok"] = true
		}
		json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return &client{token: "xoxp-test", base: srv.URL + "/", http: srv.Client()}
}

func TestParseLink(t *testing.T) {
	l, err := parseLink("https://acme.slack.com/archives/C123/p1700000001000200?thread_ts=1700000000.000100&cid=C123")
	if err != nil || l != (link{Channel: "C123", TS: "1700000001.000200", ThreadTS: "1700000000.000100"}) {
		t.Errorf("link = %+v, %v", l, err)
	}
	for _, bad := range []string{"https://example.com/archives/C1/p1700000001000200", "https://acme.slack.com/archives/C1", "https://acme.slack.com/archives/C1/x"} {
		if _, err := parseLink(bad); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}

func TestResolve(t *testing.T) {
	t.Setenv("HAGOS_PLUGIN_STATE", t.TempDir())
	c := (&fakeSlack{}).serve(t)
	cfg := config{Channels: map[string]string{"team-checkout": "myapp"}}

	// A link to a reply without thread_ts still gets the whole thread.
	href := "https://acme.slack.com/archives/C123/p1700000001000200"
	r, err := resolve(c, cfg, href)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.RouteText, "Checkout fails") || !strings.Contains(r.RouteText, "on iOS") ||
		strings.Contains(r.RouteText, "Kari Nordmann") || strings.Contains(r.RouteText, "team-checkout") || strings.Contains(r.RouteText, "shot.png") {
		t.Errorf("routing input = %q", r.RouteText)
	}
	// The first message links ENG-1: that is the work, with the thread as context.
	if r.Title != "Checkout fails on *Safari* for @Ola" || r.Repo != "myapp" || r.Task != "https://linear.app/x/issue/ENG-1" {
		t.Errorf("resolved = %+v", r)
	}
	for _, want := range []string{
		"# Slack thread in #team-checkout\n\n" + href,
		"marked with ▶",
		"## Kari Nordmann · ",
		"see ENG-1 (https://linear.app/x/issue/ENG-1)",
		"## ▶ Ola · ",
		"Same here & on iOS @here",
		"(Files, not included here: shot.png)",
		"## Sentry (bot) · ",
	} {
		if !strings.Contains(r.Context, want) {
			t.Errorf("context lacks %q:\n%s", want, r.Context)
		}
	}

	if _, err := resolve(c, cfg, "https://acme.slack.com/archives/CEXT/p1700000000000100"); err == nil || !strings.Contains(err.Error(), "external = true") {
		t.Errorf("Slack Connect: err = %v", err)
	}
}

func TestWatch(t *testing.T) {
	t.Setenv("HAGOS_PLUGIN_STATE", t.TempDir())
	f := &fakeSlack{}
	c := f.serve(t)
	cfg := config{Emoji: "eyes", Channels: map[string]string{"C123": "myapp"}}
	item := func(ch, ts, thread, emoji string, users ...string) reactedItem {
		return reactedItem{Type: "message", Channel: ch, Message: message{TS: ts, ThreadTS: thread,
			Reactions: []reaction{{Name: emoji, Users: users}}}}
	}
	poll1 := func() []start {
		t.Helper()
		var out bytes.Buffer
		if err := poll(c, cfg, "UME", &out); err != nil {
			t.Fatal(err)
		}
		var starts []start
		dec := json.NewDecoder(&out)
		for dec.More() {
			var s start
			dec.Decode(&s)
			starts = append(starts, s)
		}
		return starts
	}

	// The first time, old reactions start nothing.
	f.reactions = []reactedItem{item("C123", "1600000000.000100", "", "eyes", "UME")}
	if s := poll1(); len(s) != 0 {
		t.Errorf("first poll started %+v", s)
	}

	// Newest first, as Slack lists them. Only your own :eyes: (any skin
	// tone), once per thread, not in Slack Connect channels.
	f.reactions = []reactedItem{
		item("C123", "1700000001.000200", "1700000000.000100", "eyes::skin-tone-2", "UME"), // a reply in the same thread
		item("C123", "1700000000.000100", "1700000000.000100", "eyes", "U2", "UME"),
		item("C9", "1700000003.000100", "", "eyes", "U2"),                          // someone else's
		item("C9", "1700000004.000100", "", "thumbsup", "UME"),                     // another emoji
		item("CEXT", "1700000005.000100", "", "eyes", "UME"),                       // Slack Connect
		item("C123", "1600000000.000100", "", "eyes", "UME"),                       // seen the first time
		{Type: "file", Channel: "C123", Message: message{TS: "1700000006.000100"}}, // not a message
	}
	got := poll1()
	// No repo: resolve gives it, so an issue in the thread can win over the channel.
	want := []start{{Start: "https://acme.slack.com/archives/C123/p1700000000000100", Key: "C123/1700000000.000100"}}
	if len(got) != 1 || got[0] != want[0] {
		t.Errorf("starts = %+v", got)
	}
	if s := poll1(); len(s) != 0 {
		t.Errorf("started again: %+v", s)
	}
}

func TestDoctor(t *testing.T) {
	t.Setenv("HAGOS_PLUGIN_STATE", t.TempDir())
	c := (&fakeSlack{}).serve(t)
	var out bytes.Buffer
	if err := doctorWith(c, json.NewEncoder(&out), config{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"ok":true,"text":"Slack token works (Me in Acme)"`) {
		t.Errorf("doctor = %s", out.String())
	}
	c.token = "xoxp-wrong"
	out.Reset()
	doctorWith(c, json.NewEncoder(&out), config{})
	if !strings.Contains(out.String(), `"ok":false`) || !strings.Contains(out.String(), "invalid_auth") {
		t.Errorf("doctor with a bad token = %s", out.String())
	}
}

func TestConfig(t *testing.T) {
	t.Setenv("HAGOS_PLUGIN_CONFIG", `{"emoji":":robot_face:","poll":2,"channels":{"#general":"web"}}`)
	c, err := loadConfig()
	if err != nil || c.Emoji != "robot_face" || c.Poll != 10 {
		t.Errorf("config = %+v, %v", c, err)
	}
	if r := c.repoFor(channel{ID: "C1", Name: "general"}); r != "web" {
		t.Errorf("repo = %q", r)
	}
	t.Setenv("HAGOS_PLUGIN_CONFIG", "")
	if c, _ := loadConfig(); c.Emoji != "eyes" || c.Poll != 30 {
		t.Errorf("defaults = %+v", c)
	}
}

func TestEvent(t *testing.T) {
	t.Setenv("HAGOS_PLUGIN_STATE", t.TempDir())
	f := &fakeSlack{}
	c := f.serve(t)
	ev := func(id, typ, plugin, link string) *strings.Reader {
		return strings.NewReader(`{"id":"` + id + `","type":"` + typ + `","task":{"kind":"plugin","plugin":"` + plugin + `","id":"` + link + `"},` +
			`"pr":{"number":53,"url":"https://github.com/o/myapp/pull/53","title":"Fix <Suspense> & checkout"}}`)
	}
	sent := func() (calls []string, forms []url.Values) {
		f.mu.Lock()
		defer f.mu.Unlock()
		calls, forms = f.calls, f.forms
		f.calls, f.forms = nil, nil
		return calls, forms
	}
	root := "https://acme.slack.com/archives/C1/p1700000000000100"
	reply := "https://acme.slack.com/archives/C1/p1700000001000200"

	// Off by default: nothing is posted.
	if err := handleEvent(c, config{}, ev("1", "pr", "slack", root)); err != nil {
		t.Fatal(err)
	}
	if calls, _ := sent(); len(calls) != 0 {
		t.Errorf("posted with reply off: %v", calls)
	}

	cfg := config{Reply: true, MergedEmoji: "white_check_mark"}
	if got := cfg.events(); strings.Join(got, ",") != "pr,merged" {
		t.Errorf("events = %v", got)
	}

	// A thread no work started from (the agent can write the task file):
	// nothing is posted there.
	if err := handleEvent(c, cfg, ev("1b", "pr", "slack", "https://acme.slack.com/archives/C9/p1700000000000100?thread_ts=1700000000.000100")); err != nil {
		t.Fatal(err)
	}
	if calls, _ := sent(); len(calls) != 0 {
		t.Errorf("answered in a thread it did not start from: %v", calls)
	}

	// A link Slack cannot look up (a channel you left, a made-up link) is
	// not an error: it would hold back every event after it.
	if err := handleEvent(c, cfg, ev("1c", "pr", "slack", "https://acme.slack.com/archives/CGONE/p1700000000000100")); err != nil {
		t.Errorf("a link Slack does not know: %v", err)
	}
	sent()

	// resolve reads the thread for work: now it may answer there.
	if _, err := resolve(c, cfg, root); err != nil {
		t.Fatal(err)
	}
	sent()

	// A PR: a reply in the thread. A link to a reply finds the root.
	if err := handleEvent(c, cfg, ev("2", "pr", "slack", reply)); err != nil {
		t.Fatal(err)
	}
	calls, forms := sent()
	if strings.Join(calls, ",") != "conversations.replies,chat.postMessage" {
		t.Fatalf("calls = %v", calls)
	}
	if p := forms[1]; p.Get("channel") != "C1" || p.Get("thread_ts") != "1700000000.000100" ||
		p.Get("text") != "Opened a PR: <https://github.com/o/myapp/pull/53|#53 Fix &lt;Suspense&gt; &amp; checkout>" {
		t.Errorf("postMessage = %v", p)
	}

	// The same event again (Hagos was unsure it went), or a new pr event
	// for the same PR: not posted twice.
	_ = handleEvent(c, cfg, ev("2", "pr", "slack", reply))
	_ = handleEvent(c, cfg, ev("2b", "pr", "slack", root))
	if calls, _ := sent(); len(calls) != 0 {
		t.Errorf("posted twice: %v", calls)
	}

	// Merged: the emoji on the message the work came from.
	if err := handleEvent(c, cfg, ev("3", "merged", "slack", root)); err != nil {
		t.Fatal(err)
	}
	calls, forms = sent()
	if strings.Join(calls, ",") != "reactions.add" || forms[0].Get("timestamp") != "1700000000.000100" || forms[0].Get("name") != "white_check_mark" {
		t.Errorf("calls = %v %v", calls, forms)
	}
	// It is there already: fine.
	if err := handleEvent(c, config{MergedEmoji: "already"}, ev("4", "merged", "slack", root)); err != nil {
		t.Errorf("already reacted: %v", err)
	}
	sent()

	// An issue found in a thread: the thread is in task.link, not task.id.
	if _, err := resolve(c, cfg, "https://acme.slack.com/archives/C2/p1700000000000100"); err != nil {
		t.Fatal(err)
	}
	sent()
	linear := strings.NewReader(`{"id":"7","type":"pr","task":{"kind":"linear","plugin":"slack","id":"ENG-1","link":"https://acme.slack.com/archives/C2/p1700000000000100"},` +
		`"pr":{"number":54,"url":"https://github.com/o/myapp/pull/54","title":"Fix ENG-1"}}`)
	if err := handleEvent(c, cfg, linear); err != nil {
		t.Fatal(err)
	}
	calls, forms = sent()
	if strings.Join(calls, ",") != "chat.postMessage" || forms[0].Get("channel") != "C2" || forms[0].Get("thread_ts") != "1700000000.000100" {
		t.Errorf("issue from a thread: calls = %v %v", calls, forms)
	}

	// Another plugin's work, or no task: nothing.
	_ = handleEvent(c, cfg, ev("5", "pr", "linear", root))
	_ = handleEvent(c, cfg, strings.NewReader(`{"id":"6","type":"pr"}`))
	if calls, _ := sent(); len(calls) != 0 {
		t.Errorf("answered for other work: %v", calls)
	}
}

func TestThreadIssue(t *testing.T) {
	msg := func(ts, text string, attachments ...string) message {
		m := message{TS: ts, Text: text}
		for _, a := range attachments {
			m.Attachments = append(m.Attachments, struct {
				TitleLink   string `json:"title_link"`
				FromURL     string `json:"from_url"`
				OriginalURL string `json:"original_url"`
			}{TitleLink: a})
		}
		return m
	}
	linear := "<https://linear.app/acme/issue/ENG-12/fix-zoom?foo=1|ENG-12 Fix zoom>"
	gh := "<https://github.com/hanse/myapp/issues/30>"
	sentry := "https://acme.sentry.io/issues/6123456/?referrer=slack"
	for _, c := range []struct {
		name   string
		msgs   []message
		marked string
		want   string
	}{
		{"none", []message{msg("1", "it is slow"), msg("2", "see https://example.com/x and <https://github.com/o/r/pull/3>")}, "1", ""},
		{"in the first message", []message{msg("1", "crash "+linear), msg("2", "also "+gh)}, "1", "https://linear.app/acme/issue/ENG-12/fix-zoom"},
		{"the same issue twice", []message{msg("1", linear+" https://linear.app/acme/issue/eng-12")}, "1", "https://linear.app/acme/issue/ENG-12/fix-zoom"},
		{"in a reply only", []message{msg("1", "it is slow"), msg("2", "this is "+gh)}, "1", "https://github.com/hanse/myapp/issues/30"},
		{"the marked reply wins", []message{msg("1", "crash "+linear), msg("2", "no, it is "+gh)}, "2", "https://github.com/hanse/myapp/issues/30"},
		{"a bot's attachment", []message{msg("1", "", sentry)}, "1", "https://acme.sentry.io/issues/6123456/"},
		{"old Sentry links", []message{msg("1", "<https://sentry.io/organizations/acme/issues/42/|MYAPP-1A>")}, "1", "https://sentry.io/organizations/acme/issues/42/"},
		{"two in the first message", []message{msg("1", linear+" "+gh)}, "1", ""},
		{"two in the thread", []message{msg("1", "slow"), msg("2", linear), msg("3", gh)}, "1", ""},
		{"not a real host", []message{msg("1", "https://linear.app.evil.com/x/issue/ENG-1 https://github.com.evil/o/r/issues/1")}, "1", ""},
		{"inside another link", []message{msg("1", "<https://evil.example/?u=https://linear.app/x/issue/ENG-1>")}, "1", ""},
	} {
		if got := threadIssue(c.msgs, c.marked); got != c.want {
			t.Errorf("%s: issue = %q, want %q", c.name, got, c.want)
		}
	}
}
