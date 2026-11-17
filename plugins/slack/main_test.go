package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
		f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer xoxp-test" {
			json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "invalid_auth"})
			return
		}
		var resp map[string]any
		switch method {
		case "auth.test":
			w.Header().Set("X-OAuth-Scopes", strings.Join(scopes, ","))
			resp = map[string]any{"user_id": "UME", "team": "Oda"}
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
			switch r.Form.Get("ts") {
			case "1700000000.000100":
				resp = map[string]any{"messages": thread}
			case "1700000001.000200": // a reply: Slack gives the reply
				resp = map[string]any{"messages": thread[1:2]}
			default:
				resp = map[string]any{"messages": []message{}}
			}
		case "chat.getPermalink":
			resp = map[string]any{"permalink": "https://oda.slack.com/archives/" + r.Form.Get("channel") + "/p" + strings.ReplaceAll(r.Form.Get("message_ts"), ".", "")}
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
	l, err := parseLink("https://oda.slack.com/archives/C123/p1700000001000200?thread_ts=1700000000.000100&cid=C123")
	if err != nil || l != (link{Channel: "C123", TS: "1700000001.000200", ThreadTS: "1700000000.000100"}) {
		t.Errorf("link = %+v, %v", l, err)
	}
	for _, bad := range []string{"https://example.com/archives/C1/p1700000001000200", "https://oda.slack.com/archives/C1", "https://oda.slack.com/archives/C1/x"} {
		if _, err := parseLink(bad); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}

func TestResolve(t *testing.T) {
	t.Setenv("AGENTCTL_PLUGIN_STATE", t.TempDir())
	c := (&fakeSlack{}).serve(t)
	cfg := config{Channels: map[string]string{"team-checkout": "myapp"}}

	// A link to a reply without thread_ts still gets the whole thread.
	href := "https://oda.slack.com/archives/C123/p1700000001000200"
	r, err := resolve(c, cfg, href)
	if err != nil {
		t.Fatal(err)
	}
	if r.Title != "Checkout fails on *Safari* for @Ola" || r.Repo != "myapp" {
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

	if _, err := resolve(c, cfg, "https://oda.slack.com/archives/CEXT/p1700000000000100"); err == nil || !strings.Contains(err.Error(), "external = true") {
		t.Errorf("Slack Connect: err = %v", err)
	}
}

func TestWatch(t *testing.T) {
	t.Setenv("AGENTCTL_PLUGIN_STATE", t.TempDir())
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
	want := []start{{Start: "https://oda.slack.com/archives/C123/p1700000000000100", Key: "C123/1700000000.000100", Repo: "myapp"}}
	if len(got) != 1 || got[0] != want[0] {
		t.Errorf("starts = %+v", got)
	}
	if s := poll1(); len(s) != 0 {
		t.Errorf("started again: %+v", s)
	}
}

func TestDoctor(t *testing.T) {
	t.Setenv("AGENTCTL_PLUGIN_STATE", t.TempDir())
	c := (&fakeSlack{}).serve(t)
	var out bytes.Buffer
	if err := doctorWith(c, json.NewEncoder(&out)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"ok":true,"text":"Slack token works (Me in Oda)"`) {
		t.Errorf("doctor = %s", out.String())
	}
	c.token = "xoxp-wrong"
	out.Reset()
	doctorWith(c, json.NewEncoder(&out))
	if !strings.Contains(out.String(), `"ok":false`) || !strings.Contains(out.String(), "invalid_auth") {
		t.Errorf("doctor with a bad token = %s", out.String())
	}
}

func TestConfig(t *testing.T) {
	t.Setenv("AGENTCTL_PLUGIN_CONFIG", `{"emoji":":robot_face:","poll":2,"channels":{"#general":"web"}}`)
	c, err := loadConfig()
	if err != nil || c.Emoji != "robot_face" || c.Poll != 10 {
		t.Errorf("config = %+v, %v", c, err)
	}
	if r := c.repoFor(channel{ID: "C1", Name: "general"}); r != "web" {
		t.Errorf("repo = %q", r)
	}
	t.Setenv("AGENTCTL_PLUGIN_CONFIG", "")
	if c, _ := loadConfig(); c.Emoji != "eyes" || c.Poll != 30 {
		t.Errorf("defaults = %+v", c)
	}
}
