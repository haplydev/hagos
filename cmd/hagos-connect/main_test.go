package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/connect"
	"github.com/haplydev/hagos/internal/githubapp"
	"github.com/haplydev/hagos/internal/ourapp"
)

const secret = "a-webhook-secret-of-40-characters-or-so"

func TestMain(m *testing.M) {
	fastStore = true
	os.Exit(m.Run())
}

var testKey = sync.OnceValue(func() []byte {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
})

// fake plays GitHub, with Connect in front of it.
type fake struct {
	t   *testing.T
	url string // Connect's
	s   *server
	log bytes.Buffer

	mu         sync.Mutex
	now        time.Time
	users      map[string]connect.Me // by user token
	madeBy     string                // the App that made the user tokens
	access     map[string]string     // "owner/name login" → permission
	installed  []string
	posts      []string // "EYES node", "comment node: text"
	postErr    string   // the GraphQL error type each post gives
	lost       bool     // posts get through, but the answer does not
	comments   []map[string]any
	named      int           // questions about a repo by its name
	lists      int           // lists of installations it gave
	minted     int           // tokens it made
	pages      int           // of repos it gave
	cutOff     string        // the path whose answer is cut off
	hold       chan struct{} // a page of repos waits for it
	gone       bool          // the App is not installed any more
	quota      int           // calls that count for the repo's installation
	renamed    string        // the name team/app has now
	slow       time.Duration // how long a post takes
	down       bool          // 502 for all
	calls      int           // of GET /user
	deliveries []githubapp.Delivery
	again      []string // webhooks asked for again
}

var (
	alice = connect.Me{ID: 11, Login: "alice"}
	bob   = connect.Me{ID: 22, Login: "bob"}
)

const (
	hub1 = "hub-1-hub-1-hub-1"
	hub2 = "hub-2-hub-2-hub-2"
)

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{t: t, now: time.Date(2027, 1, 4, 10, 0, 0, 0, time.UTC), madeBy: "login-app",
		users:     map[string]connect.Me{"ghu_alice": alice, "ghu_bob": bob},
		access:    map[string]string{"team/app alice": "write", "team/app bob": "read", "team/app eve": "read"},
		installed: []string{"team/app", "team/secret"}}
	gh := httptest.NewServer(http.HandlerFunc(f.github))
	t.Cleanup(gh.Close)

	dir := t.TempDir()
	write := func(name string, data string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("key.pem", string(testKey()))
	write("secret", secret+"\n")
	write("connect.toml", `key_file = "key.pem"
webhook_secret_file = "secret"
login_client_id = "login-app"
accounts = ["Team"]
app = { id = 17, slug = "hagos-bot" }`)
	cfg, err := loadConfig(filepath.Join(dir, "connect.toml"))
	if err != nil {
		t.Fatal(err)
	}
	client, err := newGitHub(cfg.App, gh.URL)
	if err != nil {
		t.Fatal(err)
	}
	st, err := openStore(cfg.DB)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.close() })
	f.s = newServer(cfg, st, client, slog.New(slog.NewTextHandler(&f.log, nil)))
	f.s.now, client.now = f.clock, f.clock
	f.s.pollWait = 20 * time.Millisecond
	srv := httptest.NewServer(f.s.handler())
	t.Cleanup(srv.Close)
	f.url = srv.URL
	return f
}

func (f *fake) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

// setSlow sets how long posts take. One that timed out may still be here.
func (f *fake) setSlow(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.slow = d
}

func (f *fake) pass(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

func (f *fake) github(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	path := r.URL.Path
	repo := ""
	if p := strings.Split(path, "/"); len(p) > 3 && p[1] == "repos" {
		repo = p[2] + "/" + p[3]
	}
	switch {
	case path != "/user" && !strings.HasPrefix(path, "/app/"):
		f.quota++
	}
	switch {
	case path == "/user":
		f.calls++
		me, ok := f.users[token]
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("X-OAuth-Client-Id", f.madeBy)
		writeJSON(w, me)
	case strings.HasPrefix(path, "/user/"):
		for _, u := range []connect.Me{alice, bob, {ID: 33, Login: "eve"}} {
			if path == fmt.Sprintf("/user/%d", u.ID) {
				writeJSON(w, u)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	case path == f.cutOff:
		if path == "/installation/repositories" {
			f.pages++
		}
		_, _ = io.WriteString(w, `{"repositories":[{"full_na`)
	case path == "/app/installations":
		f.lists++
		fmt.Fprint(w, `[{"id":1,"app_id":17,"app_slug":"hagos-bot","account":{"login":"Team"},"permissions":{"issues":"write","pull_requests":"write","metadata":"read"}},
			{"id":5,"app_id":17,"account":{"login":"asleep"},"suspended_at":"2026-01-01T00:00:00Z","permissions":{"issues":"write","pull_requests":"write"}},
			{"id":6,"app_id":17,"account":{"login":"reads"},"permissions":{"issues":"read","pull_requests":"read"}}]`)
	case path == "/installation/repositories":
		f.pages++
		if hold := f.hold; hold != nil {
			f.mu.Unlock()
			<-hold
			f.mu.Lock()
		}
		var all []map[string]string
		for _, name := range f.installed {
			all = append(all, map[string]string{"full_name": name})
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		from := min((page-1)*100, len(all))
		writeJSON(w, map[string]any{"repositories": all[from:min(from+100, len(all))]})
	case strings.HasSuffix(path, "/installation"):
		f.named++
		if !slices.Contains(f.installed, repo) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprintf(w, `{"id":%d,"app_id":17,"app_slug":"hagos-bot","account":{"login":"team"},"permissions":{"issues":"write","pull_requests":"write","metadata":"read"}}`, slices.Index(f.installed, repo)+1)
	case strings.HasSuffix(path, "/access_tokens"):
		var in struct {
			Repositories []string
			IDs          []int64 `json:"repository_ids"`
			Permissions  map[string]string
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.minted++
		if f.gone {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if len(in.Repositories)+len(in.IDs) == 0 {
			if !maps.Equal(in.Permissions, map[string]string{"metadata": "read"}) {
				f.t.Errorf("a token for all repos with %v", in.Permissions)
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"token":"ghs_all","expires_at":"2099-01-01T00:00:00Z","permissions":{"metadata":"read"}}`)
			return
		}
		if slices.Equal(in.IDs, []int64{99}) {
			in.Repositories = []string{cmp.Or(f.renamed, "app")}
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_%[1]s","expires_at":"2099-01-01T00:00:00Z","permissions":{"issues":"write","pull_requests":"write","metadata":"read"},"repositories":[{"id":99,"full_name":"team/%[1]s"}]}`, in.Repositories[0])
	case strings.HasSuffix(path, "/permission"):
		login := strings.Split(path, "/")[5]
		if f.renamed != "" && repo == "team/app" {
			w.WriteHeader(http.StatusMovedPermanently)
			return
		}
		if token != "ghs_all" && token != "ghs_"+strings.TrimPrefix(repo, "team/") {
			f.t.Errorf("%s asked with %q", path, token)
		}
		access, ok := f.access[repo+" "+login]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeJSON(w, map[string]string{"permission": access})
	case path == "/graphql":
		var in struct {
			Query     string
			Variables map[string]string
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if !strings.HasPrefix(token, "ghs_") || token == "ghs_all" {
			f.t.Errorf("wrote to GitHub with %q", token)
		}
		if f.slow > 0 {
			slow := f.slow
			f.mu.Unlock()
			select {
			case <-time.After(slow):
			case <-r.Context().Done():
			}
			f.mu.Lock()
			if r.Context().Err() != nil {
				return
			}
		}
		if f.postErr != "" {
			fmt.Fprintf(w, `{"data":null,"errors":[{"type":%q,"message":"secret words"}]}`, f.postErr)
			return
		}
		if strings.Contains(in.Query, "viewerDidAuthor") {
			writeJSON(w, map[string]any{"data": map[string]any{"node": map[string]any{"comments": map[string]any{"nodes": f.comments}}}})
			return
		}
		post := in.Variables["content"] + " " + in.Variables["id"]
		if strings.Contains(in.Query, "addComment") {
			post = "comment " + in.Variables["id"] + ": " + in.Variables["body"]
			f.comments = append(f.comments, map[string]any{"body": in.Variables["body"], "createdAt": f.now, "viewerDidAuthor": true})
		}
		f.posts = append(f.posts, post)
		if f.lost {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, `{"data":{}}`)
	case path == "/app/hook/deliveries":
		writeJSON(w, f.deliveries)
	case strings.HasSuffix(path, "/attempts"):
		f.again = append(f.again, strings.Split(path, "/")[4])
		w.WriteHeader(http.StatusAccepted)
	default:
		f.t.Errorf("unknown call %s %s", r.Method, path)
	}
}

// hook sends a webhook, signed as GitHub does.
func (f *fake) hook(event, delivery string, p map[string]any) int {
	f.t.Helper()
	body, err := json.Marshal(p)
	if err != nil {
		f.t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return f.hookSigned(event, delivery, body, "sha256="+hex.EncodeToString(mac.Sum(nil)))
}

func (f *fake) hookSigned(event, delivery string, body []byte, sig string) int {
	f.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, f.url+"/webhook", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-Hub-Signature-256", sig)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

// comment is the webhook for a comment on team/app#7.
func comment(node string, who connect.Me, text string) map[string]any {
	user := map[string]any{"id": who.ID, "login": who.Login, "type": "User"}
	return map[string]any{
		"action":       "created",
		"installation": map[string]any{"id": 1},
		"repository":   map[string]any{"id": 99, "full_name": "team/app", "owner": map[string]any{"login": "team"}},
		"sender":       user,
		"issue":        map[string]any{"number": 7, "node_id": "I_7", "user": user, "body": "It crashes"},
		"comment":      map[string]any{"node_id": node, "user": user, "body": text},
	}
}

func (f *fake) says(node string, who connect.Me, text string) {
	f.t.Helper()
	if got := f.hook("issue_comment", node, comment(node, who, text)); got != http.StatusAccepted {
		f.t.Fatalf("webhook: %d", got)
	}
}

// call asks Connect's API. out may be nil.
func (f *fake) call(token, path string, in, out any) int {
	f.t.Helper()
	status, body := f.callText(token, path, in)
	if out != nil && status == http.StatusOK {
		if err := json.Unmarshal([]byte(body), out); err != nil {
			f.t.Fatal(err)
		}
	}
	return status
}

func (f *fake) callText(token, path string, in any) (int, string) {
	f.t.Helper()
	method, data := http.MethodPost, []byte(nil)
	if in == nil {
		method = http.MethodGet
	} else {
		data, _ = json.Marshal(in)
	}
	req, _ := http.NewRequest(method, f.url+path, bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// next is the hub's next event, or nil.
func (f *fake) next(token, hub string) *connect.Event {
	f.t.Helper()
	var e connect.Event
	switch status := f.call(token, "/v1/next", connect.Hub{Hub: hub}, &e); status {
	case http.StatusOK:
		return &e
	case http.StatusNoContent:
		return nil
	default:
		f.t.Fatalf("next: %d", status)
		return nil
	}
}

func (f *fake) take(token, hub string, e *connect.Event, mine bool) {
	f.t.Helper()
	if status := f.call(token, "/v1/take", connect.Take{Hub: hub, Event: e.ID, Mine: mine}, nil); status != http.StatusNoContent {
		f.t.Fatalf("take: %d", status)
	}
}

func (f *fake) sweep() {
	f.t.Helper()
	if err := f.s.sweep(context.Background()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fake) wantPosts(want ...string) {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.posts, want) {
		f.t.Errorf("posts = %q\nwant %q", f.posts, want)
	}
	f.posts = nil
}

func said(code string) string {
	return "comment I_7: " + ourapp.Answer(code) + "\n\n" + ourapp.ReplyMark
}

func TestMentionGoesToItsPersonsHub(t *testing.T) {
	f := newFake(t)
	f.next("ghu_alice", hub1)
	f.next("ghu_bob", hub2)
	f.says("C_1", alice, "@hagos-bot fix this secret thing")

	if e := f.next("ghu_bob", hub2); e != nil {
		t.Fatalf("Bob got %+v", e)
	}
	e := f.next("ghu_alice", hub1)
	if e == nil || e.Kind != connect.Comment || e.Repo != "team/app" || e.Number != 7 || e.Node != "C_1" || e.Ticket == "" {
		t.Fatalf("Alice got %+v", e)
	}

	// Until the hub answers, it gets the event again.
	if again := f.next("ghu_alice", hub1); again == nil || again.ID != e.ID {
		t.Fatalf("again: %+v", again)
	}
	f.take("ghu_alice", hub1, e, true)
	if again := f.next("ghu_alice", hub1); again != nil {
		t.Errorf("after it took it: %+v", again)
	}

	// GitHub sends it again, or Alice edits the comment.
	f.says("C_1", alice, "@hagos-bot fix this secret thing")
	if again := f.next("ghu_alice", hub1); again != nil {
		t.Errorf("sent twice: %+v", again)
	}

	if status := f.call("ghu_alice", "/v1/react", connect.React{Ticket: e.Ticket, Content: "EYES"}, nil); status != http.StatusNoContent {
		t.Errorf("react: %d", status)
	}
	for range 2 {
		if status := f.call("ghu_alice", "/v1/refuse", connect.Refuse{Ticket: e.Ticket, Code: "fork"}, nil); status != http.StatusNoContent {
			t.Errorf("refuse: %d", status)
		}
	}
	f.sweep()
	f.wantPosts("EYES C_1", said("fork"))
	if log := f.log.String(); strings.Contains(log, "secret thing") || strings.Contains(log, "ghu_") || strings.Contains(log, "ghs_") {
		t.Errorf("the log has text or tokens:\n%s", log)
	}
}

// An event wakes the hub that waits already.
func TestNextWaits(t *testing.T) {
	f := newFake(t)
	f.s.pollWait = 20 * time.Second
	got := make(chan *connect.Event, 1)
	go func() {
		var e connect.Event
		f.call("ghu_alice", "/v1/next", connect.Hub{Hub: hub1}, &e)
		got <- &e
	}()
	for {
		f.s.mu.Lock()
		waits := f.s.polls[alice.ID] > 0
		f.s.mu.Unlock()
		if waits {
			break
		}
		time.Sleep(time.Millisecond)
	}
	f.says("C_1", alice, "@hagos-bot hi")
	select {
	case e := <-got:
		if e.Node != "C_1" {
			t.Errorf("got %+v", e)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the hub did not hear of the event")
	}
}

func TestTwoHubs(t *testing.T) {
	f := newFake(t)
	f.next("ghu_alice", hub1)
	f.next("ghu_alice", hub2)
	f.says("C_1", alice, "@hagos-bot fix this")

	// The second hub waits for the first one's answer.
	e := f.next("ghu_alice", hub1)
	if e == nil {
		t.Fatal("no event")
	}
	if other := f.next("ghu_alice", hub2); other != nil {
		t.Fatalf("both hubs got it: %+v", other)
	}
	if status := f.call("ghu_alice", "/v1/take", connect.Take{Hub: hub2, Event: e.ID, Mine: true}, nil); status != http.StatusConflict {
		t.Errorf("a hub took what it was not offered: %d", status)
	}
	f.take("ghu_alice", hub1, e, false)
	f.take("ghu_alice", hub1, e, false) // it did not hear the answer
	if again := f.next("ghu_alice", hub1); again != nil {
		t.Fatalf("came back to the one without the repo: %+v", again)
	}
	f.sweep()
	f.wantPosts()

	if e = f.next("ghu_alice", hub2); e == nil {
		t.Fatal("the second hub got nothing")
	}
	f.take("ghu_alice", hub2, e, false)
	f.sweep()
	f.sweep()
	f.wantPosts("CONFUSED C_1", said("not-here"))
}

func TestForget(t *testing.T) {
	f := newFake(t)
	f.next("ghu_alice", hub1)
	f.next("ghu_alice", hub2)
	f.says("C_1", alice, "@hagos-bot fix this")
	f.next("ghu_alice", hub1)

	// Bob can't forget Alice's hub.
	f.call("ghu_bob", "/v1/forget", connect.Hub{Hub: hub1}, nil)
	if e := f.next("ghu_alice", hub2); e != nil {
		t.Fatalf("Bob made it move: %+v", e)
	}
	if status := f.call("ghu_alice", "/v1/forget", connect.Hub{Hub: hub1}, nil); status != http.StatusNoContent {
		t.Fatalf("forget: %d", status)
	}
	if e := f.next("ghu_alice", hub2); e == nil {
		t.Error("the next hub did not get it")
	}
}

func TestForgottenWhileItWaits(t *testing.T) {
	f := newFake(t)
	f.next("ghu_alice", hub1)
	f.next("ghu_alice", hub2)
	f.says("C_1", alice, "@hagos-bot fix this")
	f.call("ghu_alice", "/v1/forget", connect.Hub{Hub: hub1}, nil)

	// A request of the first hub that is still open looks again.
	if e, err := f.s.store.next(t.Context(), alice.ID, hub1, f.clock()); e != nil || err != nil {
		t.Errorf("a hub that is gone got %+v, %v", e, err)
	}
	if e := f.next("ghu_alice", hub2); e == nil {
		t.Error("the other hub did not get it")
	}
}

func TestNobodyThere(t *testing.T) {
	f := newFake(t)
	eve := connect.Me{ID: 33, Login: "eve"}
	f.says("C_1", eve, "@hagos-bot hi")     // may only read
	f.says("C_2", alice, "@hagos-bot fix")  // may write, has no hub
	f.says("C_3", alice, "@hagos-bot fix!") // had the link already
	f.sweep()
	f.wantPosts(said("set-up"))

	f.next("ghu_alice", hub1)
	if e := f.next("ghu_alice", hub1); e != nil {
		t.Errorf("an answered event came: %+v", e)
	}

	// A hub that sleeps for a weekend gets it, one that sleeps for longer
	// does not.
	f.says("C_4", alice, "@hagos-bot fix")
	f.pass(3 * 24 * time.Hour)
	f.sweep()
	if e := f.next("ghu_alice", hub1); e == nil || e.Node != "C_4" {
		t.Errorf("after the weekend: %+v", e)
	}
	f.pass(4*24*time.Hour + time.Minute)
	f.sweep()
	f.wantPosts("CONFUSED C_4", said("no-hub"))
	if e := f.next("ghu_alice", hub1); e != nil {
		t.Errorf("after the answer: %+v", e)
	}

	// Forgotten after a month: it is as if there never was a hub.
	f.pass(31 * 24 * time.Hour)
	f.sweep()
	if n := rows(t, f, "hubs") + rows(t, f, "events"); n != 0 {
		t.Errorf("%d old rows are left", n)
	}
}

func rows(t *testing.T, f *fake, table string) (n int) {
	t.Helper()
	if err := f.s.store.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestGitHubIsDown(t *testing.T) {
	f := newFake(t)
	f.says("C_1", alice, "@hagos-bot fix")
	f.down = true
	f.sweep()
	f.down = false
	f.sweep() // too soon for another try
	f.wantPosts()
	f.pass(2 * time.Minute)
	f.sweep()
	f.wantPosts(said("set-up"))

	// A text that is gone is not tried again.
	f.next("ghu_alice", hub1)
	f.says("C_2", alice, "@hagos-bot fix")
	f.take("ghu_alice", hub1, f.next("ghu_alice", hub1), false)
	f.postErr = "NOT_FOUND"
	f.sweep()
	f.postErr = ""
	f.pass(time.Hour)
	f.sweep()
	f.wantPosts()
	if strings.Contains(f.log.String(), "secret words") {
		t.Error("GitHub's own words are in the log")
	}
}

func TestWhatIsNoEvent(t *testing.T) {
	with := func(change func(p map[string]any)) map[string]any {
		p := comment("C_1", alice, "@hagos-bot fix this")
		change(p)
		return p
	}
	user := func(id int64, kind string) map[string]any {
		return map[string]any{"id": id, "login": "x", "type": kind}
	}
	labeled := func(name string) map[string]any {
		return with(func(p map[string]any) { p["action"], p["label"] = "labeled", map[string]any{"name": name} })
	}
	pr := func(field string) map[string]any {
		return with(func(p map[string]any) {
			p["pull_request"] = map[string]any{"number": 8, "node_id": "PR_8"}
			delete(p, "issue")
			if field == "review" {
				p["action"], p["review"] = "submitted", p["comment"]
				delete(p, "comment")
			}
		})
	}

	for name, tc := range map[string]struct {
		event string
		p     map[string]any
		want  string // "kind number node"
	}{
		"a mention":           {"issue_comment", with(func(map[string]any) {}), "comment 7 C_1"},
		"an edited comment":   {"issue_comment", with(func(p map[string]any) { p["action"] = "edited" }), "comment 7 C_1"},
		"a deleted comment":   {"issue_comment", with(func(p map[string]any) { p["action"] = "deleted" }), ""},
		"someone else's edit": {"issue_comment", with(func(p map[string]any) { p["action"], p["sender"] = "edited", user(22, "User") }), ""},
		"a bot":               {"issue_comment", with(func(p map[string]any) { p["sender"] = user(11, "Bot") }), ""},
		"another account":     {"issue_comment", with(func(p map[string]any) { p["repository"].(map[string]any)["owner"] = map[string]any{"login": "other"} }), ""},
		"no installation":     {"issue_comment", with(func(p map[string]any) { delete(p, "installation") }), ""},
		"no mention":          {"issue_comment", comment("C_1", alice, "Fix this"), ""},
		"in code":             {"issue_comment", comment("C_1", alice, "`@hagos-bot fix this`"), ""},
		"another bot":         {"issue_comment", comment("C_1", alice, "@hagos-bot-2 fix this"), ""},
		"an agent's reply":    {"issue_comment", comment("C_1", alice, "@hagos-bot is right\n\n"+ourapp.ReplyMark), ""},
		"no comment":          {"issue_comment", with(func(p map[string]any) { delete(p, "comment") }), ""},
		"a review":            {"pull_request_review", pr("review"), "review 8 C_1"},
		"a line of a PR":      {"pull_request_review_comment", pr("comment"), "review_comment 8 C_1"},
		"the label":           {"issues", labeled("Hagos"), "label 7 I_7"},
		"another label":       {"issues", labeled("bug"), ""},
		"the label on a PR":   {"pull_request", labeled("hagos"), ""},
		"a new issue": {"issues", with(func(p map[string]any) {
			p["action"] = "opened"
			p["issue"].(map[string]any)["body"] = "It crashes. @hagos-bot fix it"
		}), "issue 7 I_7"},
		"a new issue, no mention": {"issues", with(func(p map[string]any) { p["action"] = "opened" }), ""},
		"a push":                  {"push", with(func(map[string]any) {}), ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			if status := f.hook(tc.event, "d1", tc.p); status != http.StatusAccepted {
				t.Fatalf("webhook: %d", status)
			}
			got := ""
			if e := f.next("ghu_alice", hub1); e != nil {
				got = fmt.Sprintf("%s %d %s", e.Kind, e.Number, e.Node)
			}
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLabelTwice(t *testing.T) {
	f := newFake(t)
	f.next("ghu_alice", hub1)
	p := comment("C_1", alice, "")
	p["action"], p["label"] = "labeled", map[string]any{"name": "hagos"}
	for i, want := range []struct {
		delivery string
		event    bool
	}{{"d1", true}, {"d1", false}, {"d2", true}} {
		f.hook("issues", want.delivery, p)
		e := f.next("ghu_alice", hub1)
		if (e != nil) != want.event {
			t.Errorf("%d: %+v", i, e)
		}
		if e != nil {
			f.take("ghu_alice", hub1, e, true)
		}
	}
}

func TestWebhookSignature(t *testing.T) {
	f := newFake(t)
	body, _ := json.Marshal(comment("C_1", alice, "@hagos-bot fix"))
	for _, sig := range []string{"", "sha256=", "sha256=00", "sha256=" + strings.Repeat("0", 64), "sha1=" + strings.Repeat("0", 40)} {
		if status := f.hookSigned("issue_comment", "d", body, sig); status != http.StatusUnauthorized {
			t.Errorf("%q: %d", sig, status)
		}
	}
	if e := f.next("ghu_alice", hub1); e != nil {
		t.Errorf("a false webhook made %+v", e)
	}
}

func TestUninstalled(t *testing.T) {
	f := newFake(t)
	f.next("ghu_alice", hub1)
	f.says("C_1", alice, "@hagos-bot fix")
	f.hook("installation", "d", map[string]any{"action": "deleted", "installation": map[string]any{"id": 1}})
	if e := f.next("ghu_alice", hub1); e != nil {
		t.Errorf("still there: %+v", e)
	}
}

func TestLogin(t *testing.T) {
	f := newFake(t)
	var me connect.Me
	if status := f.call("ghu_alice", "/v1/whoami", nil, &me); status != http.StatusOK || me != alice {
		t.Errorf("whoami: %d %+v", status, me)
	}
	f.call("ghu_alice", "/v1/whoami", nil, nil)
	if f.calls != 1 {
		t.Errorf("asked GitHub %d times about one login", f.calls)
	}
	for _, token := range []string{"", "ghp_alice", "ghu_nobody", "ghu_nobody"} {
		if status := f.call(token, "/v1/whoami", nil, nil); status != http.StatusUnauthorized {
			t.Errorf("%q: %d", token, status)
		}
	}
	if f.calls != 2 {
		t.Errorf("asked GitHub %d times, want 2", f.calls)
	}

	// Junk does not keep a hub out that it knows.
	for i := range 20 {
		f.call(fmt.Sprintf("ghu_junk%d", i), "/v1/whoami", nil, nil)
	}
	if status := f.call("ghu_bob", "/v1/whoami", nil, nil); status != http.StatusTooManyRequests {
		t.Errorf("a new login in the flood: %d", status)
	}
	f.pass(loginAge)
	for i := range 20 {
		f.call(fmt.Sprintf("ghu_more%d", i), "/v1/whoami", nil, nil)
	}
	if status := f.call("ghu_alice", "/v1/whoami", nil, nil); status != http.StatusOK {
		t.Errorf("a known hub in the flood: %d", status)
	}
}

// A site with an App of its own gets tokens of the people who use it. They
// must not work here.
func TestTokenOfAnotherApp(t *testing.T) {
	f := newFake(t)
	f.madeBy = "some-site"
	if status := f.call("ghu_alice", "/v1/whoami", nil, nil); status != http.StatusUnauthorized {
		t.Errorf("another App's token: %d", status)
	}
	f = newFake(t)
	f.madeBy = "" // GitHub does not say
	if status := f.call("ghu_alice", "/v1/whoami", nil, nil); status != http.StatusBadGateway {
		t.Errorf("no App named: %d", status)
	}
}

func TestTickets(t *testing.T) {
	f := newFake(t)
	f.next("ghu_alice", hub1)
	f.says("C_1", alice, "@hagos-bot fix")
	e := f.next("ghu_alice", hub1)
	eyes := func(token, ticket string) int {
		return f.call(token, "/v1/react", connect.React{Ticket: ticket, Content: "EYES"}, nil)
	}

	body, sig, _ := strings.Cut(e.Ticket, ".")
	other := ticket{Event: e.ID, User: alice.ID, Repo: "team/secret", place: place{2, 98}, Node: "C_9", Thread: "I_9", Until: f.now.Add(time.Hour).Unix()}
	otherBody, _, _ := strings.Cut(other.sign([]byte("wrong key")), ".")
	for name, bad := range map[string]string{
		"empty": "", "no signature": body, "empty signature": body + ".", "another body": otherBody + "." + sig, "another key": other.sign([]byte("wrong key")),
	} {
		if status := eyes("ghu_alice", bad); status != http.StatusForbidden {
			t.Errorf("%s: %d", name, status)
		}
	}
	if status := eyes("ghu_bob", e.Ticket); status != http.StatusForbidden {
		t.Errorf("Alice's ticket works for Bob: %d", status)
	}
	for _, content := range []string{"", "THUMBS_UP"} {
		if status := f.call("ghu_alice", "/v1/react", connect.React{Ticket: e.Ticket, Content: content}, nil); status != http.StatusBadRequest {
			t.Errorf("reaction %q: %d", content, status)
		}
	}
	for _, code := range []string{"", "Run this", "set-up", "no-hub"} {
		if status := f.call("ghu_alice", "/v1/refuse", connect.Refuse{Ticket: e.Ticket, Code: code}, nil); status != http.StatusBadRequest {
			t.Errorf("code %q: %d", code, status)
		}
	}
	f.wantPosts()

	f.pass(connect.TicketAge - time.Minute)
	if status := eyes("ghu_alice", e.Ticket); status != http.StatusNoContent {
		t.Errorf("after 29 days: %d", status)
	}
	f.pass(time.Minute)
	if status := eyes("ghu_alice", e.Ticket); status != http.StatusForbidden {
		t.Errorf("after 30 days: %d", status)
	}
}

func TestRefuse(t *testing.T) {
	f := newFake(t)
	f.next("ghu_alice", hub1)
	f.says("C_1", alice, "@hagos-bot fix")
	e := f.next("ghu_alice", hub1)
	refuse := func(code string) int {
		return f.call("ghu_alice", "/v1/refuse", connect.Refuse{Ticket: e.Ticket, Code: code}, nil)
	}

	for kind, want := range map[string]int{"NOT_FOUND": http.StatusGone, "SOMETHING": http.StatusBadGateway} {
		f.postErr = kind
		if status := refuse("fork"); status != want {
			t.Errorf("%s: %d, want %d", kind, status, want)
		}
	}
	// One that failed may be tried again, and a hub can't fill a thread.
	f.postErr = ""
	for _, code := range []string{"fork", "closed-pr", "too-late", "others-pr", "no-reviews"} {
		if status := refuse(code); status != http.StatusNoContent {
			t.Errorf("%s: %d", code, status)
		}
	}
	f.wantPosts(said("fork"), said("closed-pr"), said("too-late"))
}

// An agent's answer is free text, so the comment says for whom it is, and it
// has the limits of the other comments.
func TestAnswer(t *testing.T) {
	f := newFake(t)
	f.next("ghu_alice", hub1)
	f.says("C_1", alice, "@hagos-bot should we do this?")
	e := f.next("ghu_alice", hub1)
	answer := func(token, ticket, text string) int {
		return f.call(token, "/v1/answer", connect.Answer{Ticket: ticket, Text: text}, nil)
	}
	posted := func(text string) string {
		return "comment I_7: " + ourapp.Reply("alice", text) + "\n\n" + ourapp.ReplyMark
	}

	for name, text := range map[string]string{"empty": " \n", "too long": strings.Repeat("x", connect.MaxAnswer+1)} {
		if status := answer("ghu_alice", e.Ticket, text); status != http.StatusBadRequest {
			t.Errorf("%s: %d", name, status)
		}
	}
	if status := answer("ghu_bob", e.Ticket, "Yes."); status != http.StatusForbidden {
		t.Errorf("Alice's ticket works for Bob: %d", status)
	}
	f.wantPosts()

	// One that failed may be tried again, and then it is there once.
	f.lost = true
	if status := answer("ghu_alice", e.Ticket, "Yes."); status != http.StatusBadGateway {
		t.Errorf("lost: %d", status)
	}
	f.lost = false
	for _, text := range []string{"Yes.", "Yes.", "And more."} {
		if status := answer("ghu_alice", e.Ticket, text); status != http.StatusNoContent {
			t.Errorf("%s: %d", text, status)
		}
	}
	f.wantPosts(posted("Yes."))

	// The longest one fits, also when JSON writes it longer.
	f.says("C_2", alice, "@hagos-bot and this?")
	f.take("ghu_alice", hub1, e, true)
	e = f.next("ghu_alice", hub1)
	long := strings.Repeat("<", connect.MaxAnswer)
	if status := answer("ghu_alice", e.Ticket, long); status != http.StatusNoContent {
		t.Errorf("the longest: %d", status)
	}
	f.wantPosts(posted(long))

	if strings.Contains(f.log.String(), "Yes.") {
		t.Errorf("the log has the answer:\n%s", &f.log)
	}
}

func TestAnswerForSomeoneWhoCannotWrite(t *testing.T) {
	f := newFake(t)
	f.next("ghu_bob", hub1)
	f.says("C_1", bob, "@hagos-bot why?")
	e := f.next("ghu_bob", hub1)
	if status := f.call("ghu_bob", "/v1/answer", connect.Answer{Ticket: e.Ticket, Text: "Yes."}, nil); status != http.StatusGone {
		t.Errorf("answer: %d", status)
	}
	f.wantPosts()
}

func TestRepos(t *testing.T) {
	f := newFake(t)
	var got connect.Repos
	// team/secret has the App, but Alice can't read it.
	ask := connect.Repos{Repos: []string{"team/app", "team/secret", "team/none", "other/app", "team/../x", ""}}
	if status := f.call("ghu_alice", "/v1/repos", ask, &got); status != http.StatusOK || !slices.Equal(got.Repos, []string{"team/app"}) {
		t.Errorf("%d %+v", status, got)
	}
	if status := f.call("ghu_alice", "/v1/repos", connect.Repos{Repos: make([]string, connect.MaxRepos+1)}, nil); status != http.StatusBadRequest {
		t.Errorf("too many: %d", status)
	}
	f.down = true
	if status := f.call("ghu_alice", "/v1/repos", ask, nil); status != http.StatusBadGateway {
		t.Errorf("GitHub is down: %d", status)
	}
}

func TestLimits(t *testing.T) {
	f := newFake(t)
	for i := range maxHubs {
		f.next("ghu_alice", fmt.Sprintf("hub-hub-hub-hub-%d", i))
	}
	if status, body := f.callText("ghu_alice", "/v1/next", connect.Hub{Hub: hub1}); status != http.StatusConflict || !strings.Contains(body, "hagos connect off") {
		t.Errorf("one hub too many: %d %s", status, body)
	}
	f.next("ghu_alice", "hub-hub-hub-hub-0") // one it knows
	for _, bad := range []string{"", "short", strings.Repeat("x", 65), "hub hub hub hub hub"} {
		if status := f.call("ghu_alice", "/v1/next", connect.Hub{Hub: bad}, nil); status != http.StatusBadRequest {
			t.Errorf("hub %q: %d", bad, status)
		}
	}

	// One person can't use up the hour of the others.
	for i := range maxPerPerson + 5 {
		f.says(fmt.Sprintf("C_%d", i), alice, "@hagos-bot fix")
	}
	if n := rows(t, f, "events"); n != maxPerPerson {
		t.Errorf("%d events by one person in an hour, want %d", n, maxPerPerson)
	}
	f.says("C_b", bob, "@hagos-bot fix")
	if e := f.next("ghu_bob", hub1); e == nil {
		t.Error("Alice's events keep Bob's out")
	}

	// Many people can.
	f.pass(time.Hour)
	had := rows(t, f, "events")
	for i := range maxPerHour + 5 {
		f.says(fmt.Sprintf("C_many_%d", i), connect.Me{ID: int64(1000 + i), Login: "someone"}, "@hagos-bot fix")
	}
	if n := rows(t, f, "events") - had; n != maxPerHour {
		t.Errorf("%d events in an hour, want %d", n, maxPerHour)
	}

	// What waits for one person has an end too.
	for hour := range maxWaiting/maxPerPerson + 1 {
		f.pass(time.Hour)
		for i := range maxPerPerson {
			f.says(fmt.Sprintf("C_%d_%d", hour, i), alice, "@hagos-bot fix")
		}
	}
	var n int
	if err := f.s.store.db.QueryRow("SELECT count(*) FROM events WHERE user = ?", alice.ID).Scan(&n); err != nil || n != maxWaiting {
		t.Errorf("%d events wait for one person, want %d (%v)", n, maxWaiting, err)
	}
}

func TestRedeliver(t *testing.T) {
	f := newFake(t)
	at := f.now.Add(-time.Hour)
	d := func(id int64, guid string, status int) githubapp.Delivery {
		return githubapp.Delivery{ID: id, GUID: guid, At: at, Status: status}
	}
	f.deliveries = []githubapp.Delivery{
		d(9, "came through later", 202), d(8, "failed", 502), d(7, "failed", 0), d(6, "came through later", 500), d(5, "fine", 202),
		d(4, "failed", 500), {ID: 3, GUID: "too old", At: at.Add(-4 * 24 * time.Hour), Status: 500},
	}
	if err := f.s.redeliver(t.Context(), f.now.Add(-deliveriesKept)); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.again, []string{"8"}) {
		t.Errorf("asked for %v again, want 8", f.again)
	}

	// It waits longer each time, also when the old tries are not in the list
	// any more, and not for ever.
	f.again, f.deliveries = nil, nil
	last := time.Duration(0)
	for passed := time.Duration(0); passed < deliveriesKept-2*time.Hour; passed += redeliverEvery {
		f.pass(redeliverEvery)
		had := len(f.again)
		if err := f.s.redeliver(t.Context(), f.now.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
		if len(f.again) > had {
			last = passed
		}
	}
	if n := len(f.again); n != maxDeliveries-4 || last < 24*time.Hour {
		t.Errorf("asked %d times more, the last after %s", n, last)
	}

	// One that came through is not asked for.
	f.again, f.s.failed = nil, map[string]*retry{}
	at = f.now.Add(-10 * time.Minute)
	f.deliveries = []githubapp.Delivery{d(20, "again", 500)}
	for i, want := range []int{1, 1} {
		if err := f.s.redeliver(t.Context(), f.now.Add(-time.Hour)); err != nil || len(f.again) != want {
			t.Errorf("look %d: %v, %v", i, f.again, err)
		}
		at = f.now
		f.deliveries = append([]githubapp.Delivery{d(21, "again", 202)}, f.deliveries...)
		f.pass(30 * time.Minute)
	}
	if len(f.s.failed) != 0 {
		t.Errorf("still remembers %v", f.s.failed)
	}
}

// Anyone can log in and make a hub. That must not let them make the bot
// comment where they can't write.
func TestStrangerWithAHub(t *testing.T) {
	f := newFake(t)
	f.users["ghu_eve"] = connect.Me{ID: 33, Login: "eve"}
	f.next("ghu_eve", hub1)
	f.says("C_1", connect.Me{ID: 33, Login: "eve"}, "@hagos-bot hi")
	e := f.next("ghu_eve", hub1)
	if e == nil {
		t.Fatal("no event")
	}
	if status := f.call("ghu_eve", "/v1/refuse", connect.Refuse{Ticket: e.Ticket, Code: "fork"}, nil); status != http.StatusGone {
		t.Errorf("refuse: %d", status)
	}

	f.take("ghu_eve", hub1, e, false)
	f.says("C_2", connect.Me{ID: 33, Login: "eve"}, "@hagos-bot hi")
	f.pass(waitMax + time.Minute)
	f.next("ghu_eve", hub1)
	f.sweep()
	f.wantPosts()
	if n := rows(t, f, "events WHERE done = 0"); n != 0 {
		t.Errorf("%d events still wait", n)
	}
}

// Nor may they use up the calls that the App has for the repo.
func TestStrangersCalls(t *testing.T) {
	f := newFake(t)
	eve := connect.Me{ID: 33, Login: "eve"}
	f.users["ghu_eve"] = eve
	f.next("ghu_eve", hub1)
	f.says("C_1", eve, "@hagos-bot hi")
	e := f.next("ghu_eve", hub1)
	for range 60 {
		for range 60 {
			f.call("ghu_eve", "/v1/refuse", connect.Refuse{Ticket: e.Ticket, Code: "fork"}, nil)
		}
		f.pass(time.Minute)
	}
	if f.quota > 2*60/5+2 {
		t.Errorf("%d calls in an hour of refuse", f.quota)
	}

	f.pass(time.Hour)
	f.quota = 0
	for range 59 {
		for range 60 {
			f.call("ghu_eve", "/v1/react", connect.React{Ticket: e.Ticket, Content: "EYES"}, nil)
		}
		f.pass(time.Minute)
	}
	if f.quota > 300 {
		t.Errorf("%d calls in an hour of react", f.quota)
	}

	// A repo without the App any more costs no new token each time.
	f.pass(2 * time.Hour)
	f.minted, f.gone = 0, true
	for range 20 {
		f.call("ghu_eve", "/v1/refuse", connect.Refuse{Ticket: e.Ticket, Code: "fork"}, nil)
	}
	if f.minted != 1 {
		t.Errorf("asked for %d tokens", f.minted)
	}
}

// An answer that took too long can be asked for again.
func TestSlowRefuse(t *testing.T) {
	f := newFake(t)
	f.next("ghu_alice", hub1)
	f.says("C_1", alice, "@hagos-bot fix")
	e := f.next("ghu_alice", hub1)
	refuse := func() int {
		return f.call("ghu_alice", "/v1/refuse", connect.Refuse{Ticket: e.Ticket, Code: "fork"}, nil)
	}
	f.setSlow(10 * time.Second)
	f.s.answerTime = 200 * time.Millisecond
	if status := refuse(); status != http.StatusBadGateway {
		t.Errorf("slow: %d", status)
	}
	f.setSlow(0)
	f.s.answerTime = answerTime
	if status := refuse(); status != http.StatusNoContent {
		t.Errorf("again: %d", status)
	}
	f.wantPosts(said("fork"))
}

// GitHub took the comment, but we did not hear of it.
func TestLostAnswer(t *testing.T) {
	f := newFake(t)
	f.lost = true
	f.says("C_1", alice, "@hagos-bot fix") // she has no hub
	f.sweep()
	f.pass(2 * time.Minute)
	f.lost = false
	f.sweep()
	f.wantPosts(said("set-up"))

	f.next("ghu_alice", hub1)
	f.says("C_2", alice, "@hagos-bot fix")
	e := f.next("ghu_alice", hub1)
	for _, lost := range []bool{true, false} {
		f.lost = lost
		want := http.StatusNoContent
		if lost {
			want = http.StatusBadGateway
		}
		if status := f.call("ghu_alice", "/v1/refuse", connect.Refuse{Ticket: e.Ticket, Code: "fork"}, nil); status != want {
			t.Errorf("refuse: %d, want %d", status, want)
		}
	}
	f.wantPosts(said("fork"))

	// The same answer to a later question is a new one.
	f.pass(time.Minute)
	f.says("C_3", alice, "@hagos-bot and now?")
	f.take("ghu_alice", hub1, e, true)
	e = f.next("ghu_alice", hub1)
	f.call("ghu_alice", "/v1/refuse", connect.Refuse{Ticket: e.Ticket, Code: "fork"}, nil)
	f.wantPosts(said("fork"))
}

// The link did not get there, so the person gets it the next time.
func TestSetUpThatFailed(t *testing.T) {
	f := newFake(t)
	f.says("C_1", alice, "@hagos-bot fix")
	f.postErr = "NOT_FOUND"
	f.sweep()
	f.postErr = ""
	f.says("C_2", alice, "@hagos-bot fix")
	f.sweep()
	f.wantPosts(said("set-up"))
}

// A hub must hear that the event is not its own any more.
func TestTakeTooLate(t *testing.T) {
	f := newFake(t)
	f.next("ghu_alice", hub1)
	f.says("C_1", alice, "@hagos-bot fix")
	e := f.next("ghu_alice", hub1)
	f.pass(waitMax + time.Minute)
	f.sweep()
	for _, id := range []string{e.ID, "made-up"} {
		if status := f.call("ghu_alice", "/v1/take", connect.Take{Hub: hub1, Event: id, Mine: true}, nil); status != http.StatusConflict {
			t.Errorf("%s: %d", id, status)
		}
	}

	f.says("C_2", alice, "@hagos-bot fix")
	e = f.next("ghu_alice", hub1)
	f.take("ghu_alice", hub1, e, true)
	f.take("ghu_alice", hub1, e, true) // it did not hear the first answer
}

// One user can't use up what the others need.
func TestOneUsersCalls(t *testing.T) {
	f := newFake(t)
	var status int
	for range 11 {
		var ask connect.Repos
		for i := range connect.MaxRepos {
			ask.Repos = append(ask.Repos, fmt.Sprintf("team/made-up-%d", i))
		}
		status = f.call("ghu_alice", "/v1/repos", ask, nil)
	}
	// Names it does not know cost one look at the lists, not one each.
	if status != http.StatusTooManyRequests || f.named != 0 || f.lists != 1 || f.minted != 1 {
		t.Errorf("repos: %d after %d questions, %d lists and %d tokens", status, f.named, f.lists, f.minted)
	}
	if status := f.call("ghu_bob", "/v1/repos", connect.Repos{Repos: []string{"team/app"}}, nil); status != http.StatusOK {
		t.Errorf("Bob: %d", status)
	}

	for range 61 {
		status = f.call("ghu_alice", "/v1/take", connect.Take{Hub: hub1, Event: "made-up"}, nil)
	}
	if status != http.StatusTooManyRequests {
		t.Errorf("take: %d", status)
	}

	// Alice's changes do not wake Bob's hubs.
	bell := f.s.bell(bob.ID)
	f.s.wake(alice.ID)
	select {
	case <-bell:
		t.Error("Bob's hub woke up")
	default:
	}
}

// Many users together must not take the calls that the App has for all.
func TestReposList(t *testing.T) {
	f := newFake(t)
	for i := range 250 {
		f.installed = append(f.installed, fmt.Sprintf("team/r%d", i))
	}
	f.access["team/r249 alice"] = "read"
	ask := func(token string, repos ...string) []string {
		t.Helper()
		var got connect.Repos
		if status := f.call(token, "/v1/repos", connect.Repos{Repos: repos}, &got); status != http.StatusOK {
			t.Fatalf("%v: %d", repos, status)
		}
		return got.Repos
	}
	if got := ask("ghu_alice", "team/r249", "team/new", "team/app"); !slices.Equal(got, []string{"team/r249", "team/app"}) {
		t.Errorf("got %v", got)
	}

	// Another repo: GitHub tells, so it does not wait for the list to get old.
	f.installed = append(f.installed, "team/new")
	f.access["team/new alice"] = "write"
	if got := ask("ghu_alice", "team/new"); len(got) != 0 {
		t.Errorf("read the list again at once: %v", got)
	}
	f.hook("installation_repositories", "d1", map[string]any{"action": "added", "installation": map[string]any{"id": 1}})
	if got := ask("ghu_alice", "team/new"); len(got) != 1 {
		t.Error("did not hear of the new repo")
	}

	// Made-up names for an hour: the list is read again, but few new tokens.
	f.minted = 0
	for range 60 {
		f.pass(time.Minute)
		ask("ghu_bob", "team/made-up")
	}
	if f.minted > 3 {
		t.Errorf("%d tokens in an hour", f.minted)
	}
}

// A list that could not be read is no "the App is not there", and is not read
// again for each question.
func TestReposUnknown(t *testing.T) {
	for _, path := range []string{"/app/installations", "/installation/repositories"} {
		t.Run(path, func(t *testing.T) {
			f := newFake(t)
			ask := func() int {
				return f.call("ghu_alice", "/v1/repos", connect.Repos{Repos: []string{"team/app", "team/secret"}}, nil)
			}
			f.cutOff = path
			for range 5 {
				if status := ask(); status != http.StatusBadGateway {
					t.Errorf("cut off: %d", status)
				}
			}
			if f.pages > 1 || f.minted > 1 {
				t.Errorf("%d pages and %d tokens", f.pages, f.minted)
			}
			f.cutOff = ""
			f.pass(missAge)
			if status := ask(); status != http.StatusOK {
				t.Errorf("a minute later: %d", status)
			}
			if f.minted != 1 {
				t.Errorf("made %d tokens", f.minted)
			}
		})
	}

	// Uninstalled, and we did not hear of it: that is a no.
	f := newFake(t)
	f.gone = true
	var got connect.Repos
	if status := f.call("ghu_alice", "/v1/repos", connect.Repos{Repos: []string{"team/app"}}, &got); status != http.StatusOK || len(got.Repos) != 0 {
		t.Errorf("uninstalled: %d %v", status, got.Repos)
	}
}

// Those who hang up do not make it start again.
func TestReposHangUp(t *testing.T) {
	f := newFake(t)
	hold := make(chan struct{})
	f.hold = hold
	for range 5 {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		if _, err := f.s.gh.reads(ctx, "team/app", "alice"); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("got %v", err)
		}
		cancel()
	}
	close(hold)
	if ok, err := f.s.gh.reads(t.Context(), "team/app", "alice"); !ok || err != nil {
		t.Errorf("after the read: %v, %v", ok, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pages != 1 || f.lists != 1 || f.minted != 1 {
		t.Errorf("%d pages, %d lists, %d tokens; want 1 of each", f.pages, f.lists, f.minted)
	}
}

// A change that comes while the list is read is not lost.
func TestReposChangeInRead(t *testing.T) {
	f := newFake(t)
	began, hold := make(chan struct{}, 2), make(chan struct{})
	names := map[string]bool{"team/old": true}
	var l list[bool]
	read := func(context.Context) (map[string]bool, error) {
		now := names
		began <- struct{}{}
		<-hold
		return now, nil
	}
	got := make(chan bool, 1)
	go func() {
		_, has, _ := l.get(t.Context(), "team/new", f.clock, read)
		got <- has
	}()
	<-began
	names = map[string]bool{"team/new": true}
	l.expire()
	close(hold)
	if !<-got {
		t.Error("used the list from before the change")
	}
}

// Someone who changes their installation all the time must not hold up the
// others.
func TestReposChangeAllTheTime(t *testing.T) {
	f := newFake(t)
	var l list[bool]
	reads := 0
	read := func(context.Context) (map[string]bool, error) {
		reads++
		l.expire()
		return map[string]bool{"team/app": true}, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, has, err := l.get(ctx, "team/app", f.clock, read); !has || err != nil || reads != 2 {
		t.Errorf("%v, %v after %d reads", has, err, reads)
	}

	// Which repos an installation has says nothing about the accounts.
	ask := func() {
		t.Helper()
		if status := f.call("ghu_alice", "/v1/repos", connect.Repos{Repos: []string{"team/app"}}, nil); status != http.StatusOK {
			t.Fatal(status)
		}
	}
	ask()
	for i, tc := range []struct {
		event        string
		lists, pages int
	}{{"installation_repositories", 1, 2}, {"installation", 2, 3}} {
		f.hook(tc.event, fmt.Sprint("d", i), map[string]any{"action": "added", "installation": map[string]any{"id": 1}})
		ask()
		if f.lists != tc.lists || f.pages != tc.pages {
			t.Errorf("%s: %d lists and %d pages, want %d and %d", tc.event, f.lists, f.pages, tc.lists, tc.pages)
		}
	}
}

func TestInstallations(t *testing.T) {
	f := newFake(t)
	got, err := f.s.gh.app.Installations(t.Context(), permissions)
	if want := map[string]int64{"team": 1}; err != nil || !maps.Equal(got, want) {
		t.Errorf("got %v, %v, want %v", got, err, want)
	}
}

// The answer comes also when the repo got a new name.
func TestRenamedRepo(t *testing.T) {
	f := newFake(t)
	f.says("C_1", alice, "@hagos-bot fix")
	f.renamed = "app2"
	f.access["team/app2 alice"] = "write"
	f.sweep()
	f.wantPosts(said("set-up"))

	// Also when the token is from before.
	f.next("ghu_alice", hub1)
	f.says("C_2", alice, "@hagos-bot fix")
	f.take("ghu_alice", hub1, f.next("ghu_alice", hub1), false)
	f.pass(writeAge) // it asks again who may write
	f.s.gh.tokens[place{1, 99}] = token{value: "ghs_app", repo: "team/app", until: f.now.Add(time.Hour)}
	f.sweep()
	f.wantPosts()
	f.pass(2 * time.Minute)
	f.sweep()
	f.wantPosts("CONFUSED C_2", said("not-here"))
}

// A slow GitHub makes one answer wait, not the whole round.
func TestSlowGitHub(t *testing.T) {
	f := newFake(t)
	f.says("C_1", alice, "@hagos-bot fix")
	f.setSlow(10 * time.Second)
	f.s.postTime = 300 * time.Millisecond
	f.sweep()
	f.wantPosts()
	if n := rows(t, f, "events WHERE done = 0 AND tries = 1"); n != 1 {
		t.Errorf("%d events wait for another try, want 1", n)
	}
	f.setSlow(0)
	f.s.postTime = 30 * time.Second
	f.sweep() // too soon
	f.wantPosts()
	f.pass(2 * time.Minute)
	f.sweep()
	f.wantPosts(said("set-up"))
}

// Refusals that wait for a slow GitHub do not hold up the round.
func TestManyAskWhoMayWrite(t *testing.T) {
	f := newFake(t)
	f.s.postTime = 100 * time.Millisecond
	f.says("C_1", alice, "@hagos-bot fix") // no hub, so the round asks
	f.next("ghu_bob", hub2)
	f.says("C_2", bob, "@hagos-bot fix")
	f.take("ghu_bob", hub2, f.next("ghu_bob", hub2), false) // has a hub, so say asks
	var turns []chan struct{}
	for _, who := range []connect.Me{alice, bob} {
		turn := f.s.gh.writer(writer{place{1, 99}, who.ID}).turn
		turn <- struct{}{}
		turns = append(turns, turn)
	}

	done := make(chan error, 1)
	go func() { done <- f.s.sweep(t.Context()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the round waits for the others")
	}
	if n := rows(t, f, "events WHERE done = 0 AND tries = 1"); n != 2 {
		t.Errorf("%d events wait for another try, want 2", n)
	}

	for _, turn := range turns {
		<-turn
	}
	f.s.postTime = 30 * time.Second
	f.pass(2 * time.Minute)
	f.sweep()
	f.wantPosts(said("set-up")) // Bob may not write
}

// A token of an installation that is gone is no use for the new one.
func TestInstalledAgain(t *testing.T) {
	f := newFake(t)
	for i, p := range []place{{1, 99}, {1, 99}, {2, 99}} {
		if may, err := f.s.gh.mayWrite(t.Context(), p, alice.ID); !may || err != nil {
			t.Fatal(may, err)
		}
		if want := max(1, i); f.minted != want {
			t.Errorf("%d tokens after %v, want %d", f.minted, p, want)
		}
	}
}

// Someone who may not write any more when the link is sent has not had it.
func TestSetUpForLater(t *testing.T) {
	f := newFake(t)
	e := &event{ID: "e1", place: place{1, 99}, Repo: "team/app", User: bob.ID, Thread: "I_7", Node: "C_1", Say: "set-up", At: f.now}
	if err := f.s.say(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	f.wantPosts()
	f.access["team/app bob"] = "write"
	f.pass(writeAge)
	if err := f.s.say(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	f.wantPosts(said("set-up"))
}

func TestProxyWarning(t *testing.T) {
	f := newFake(t)
	for _, from := range []string{"172.17.0.1", "172.17.0.1", "203.0.113.9", "127.0.0.1"} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = from + ":1234"
		req.Header.Set("X-Forwarded-For", "198.51.100.7")
		f.s.source(req)
	}
	if n := strings.Count(f.log.String(), "trusted_proxies"); n != 1 {
		t.Errorf("%d warnings, want 1:\n%s", n, f.log.String())
	}
}

// Slow uploads from one address leave room for GitHub's webhooks.
func TestSlowWebhooks(t *testing.T) {
	f := newFake(t)
	f.s.readsFrom["203.0.113.9"], f.s.reads = maxReadsFrom, maxReadsFrom
	send := func(from string) int {
		req := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader("{}"))
		req.RemoteAddr = from + ":1234"
		w := httptest.NewRecorder()
		f.s.handler().ServeHTTP(w, req)
		return w.Code
	}
	if status := send("203.0.113.9"); status != http.StatusServiceUnavailable {
		t.Errorf("one more from the slow address: %d", status)
	}
	if status := send("192.0.2.1"); status != http.StatusUnauthorized { // read, and not signed
		t.Errorf("another address: %d", status)
	}
	if f.s.reads != maxReadsFrom || len(f.s.readsFrom) != 1 {
		t.Errorf("%d reads, %v", f.s.reads, f.s.readsFrom)
	}
}

func TestForgetLogins(t *testing.T) {
	f := newFake(t)
	known := func(i int) [32]byte { return [32]byte{byte(i), byte(i >> 8), 1} }
	for i := range maxLogins {
		l := login{until: f.now.Add(time.Minute)}
		if i < 100 {
			l.me = alice
		}
		f.s.logins[known(i)] = l
	}
	f.s.forgetLogins()
	if len(f.s.logins) != 100 {
		t.Errorf("%d logins left, want the 100 that are known", len(f.s.logins))
	}

	for i := range maxLogins {
		f.s.logins[known(i)] = login{me: alice, until: f.now.Add(time.Minute)}
	}
	f.s.forgetLogins()
	if len(f.s.logins) != maxLogins-1 {
		t.Errorf("%d logins left of a full list", len(f.s.logins))
	}
}

func TestReadyz(t *testing.T) {
	f := newFake(t)
	if status := f.call("", "/readyz", nil, nil); status != http.StatusServiceUnavailable {
		t.Errorf("before the first round: %d", status)
	}
	ctx, stop := context.WithCancel(t.Context())
	ran := make(chan struct{})
	go func() { defer close(ran); f.s.run(ctx) }()
	deadline := time.Now().Add(10 * time.Second)
	for f.call("", "/readyz", nil, nil) != http.StatusOK {
		if time.Now().After(deadline) {
			t.Fatal("never ready")
		}
		time.Sleep(5 * time.Millisecond)
	}
	stop()
	<-ran
	f.pass(readyAge + time.Minute)
	if status := f.call("", "/readyz", nil, nil); status != http.StatusServiceUnavailable {
		t.Errorf("long after the last round: %d", status)
	}
}

func TestSource(t *testing.T) {
	f := newFake(t)
	for _, tc := range []struct{ peer, forwarded, want string }{
		{"203.0.113.9:1", "", "203.0.113.9"},
		{"203.0.113.9:1", "198.51.100.1", "203.0.113.9"}, // not a proxy of ours
		{"127.0.0.1:1", "198.51.100.1", "198.51.100.1"},
		{"127.0.0.1:1", "10.0.0.1, 198.51.100.1", "198.51.100.1"},
		{"127.0.0.1:1", "junk", "127.0.0.1"},
		{"[2001:db8:1:2:3:4:5:6]:1", "", "2001:db8:1:2::/64"},
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = tc.peer
		if tc.forwarded != "" {
			r.Header.Set("X-Forwarded-For", tc.forwarded)
		}
		if got := f.s.source(r); got != tc.want {
			t.Errorf("%s via %q: %s, want %s", tc.peer, tc.forwarded, got, tc.want)
		}
	}
}

func TestConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "connect.toml")
	good := `key_file = "key.pem"
webhook_secret_file = "secret"
login_client_id = "login-app"
accounts = ["*"]
app = { id = 17, slug = "hagos-bot" }
`
	for name, tc := range map[string]struct {
		cfg, secret string
		mode        os.FileMode
		want        string
	}{
		"good":              {good, secret, 0o600, ""},
		"a wrong name":      {good + `account = ["x"]`, secret, 0o600, "no such setting: account"},
		"no accounts":       {strings.Replace(good, `["*"]`, `[]`, 1), secret, 0o600, "accounts is not set"},
		"no App":            {strings.Replace(good, "17", "0", 1), secret, 0o600, "[app] needs"},
		"no login App":      {strings.Replace(good, `"login-app"`, `""`, 1), secret, 0o600, "login_client_id"},
		"a short secret":    {good, "hunter2", 0o600, "32 characters"},
		"a secret for all":  {good, secret, 0o644, "mode 0600"},
		"no key file named": {strings.Replace(good, `"key.pem"`, `""`, 1), secret, 0o600, "key_file is not set"},
	} {
		_ = os.Remove(filepath.Join(dir, "secret"))
		for file, data := range map[string]string{"connect.toml": tc.cfg, "secret": tc.secret} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte(data), tc.mode); err != nil {
				t.Fatal(err)
			}
		}
		cfg, err := loadConfig(path)
		if tc.want == "" {
			if err != nil || cfg.App.KeyFile != filepath.Join(dir, "key.pem") || !cfg.serves("anyone") {
				t.Errorf("%s: %+v, %v", name, cfg, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}
