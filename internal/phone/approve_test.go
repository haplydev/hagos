package phone

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/fleet"
	"github.com/haplydev/hagos/internal/git"
	"github.com/haplydev/hagos/internal/githubreview"
)

func TestApproveFromPhone(t *testing.T) {
	gitTestEnv(t)
	e := newAppTest(t)
	if _, err := git.RunCtx(e.wt, "remote", "add", "origin", "git@github.com:team/app.git"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("GH_TOKEN", "owner-token")
	t.Setenv("TEST_APPROVE", dir)
	if err := os.MkdirAll(config.ConfigHome(), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	configure := func(text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(config.ConfigHome(), "config.toml"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const bot = "[plugins.bot]\nlogin = '@hagos-bot'\n"
	configure(bot + "repos = ['TEAM/app']\n")

	// Only the two calls as the reviewer may see the bot credential.
	write("gh", `#!/bin/sh
set -eu
cd "$TEST_APPROVE"
case "$GH_TOKEN $*" in
  "owner-token api graphql --hostname github.com "*)
    case "$*" in
      *"reviews(author: "*"-f owner=team -f repo=app -f branch=you/feat -f login=hagos-bot") ;;
      *) exit 1 ;;
    esac
    if test -s posts; then cat after; else cat pull; fi ;;
  "owner-token api user --hostname github.com --jq .login") echo owner ;;
  "owner-token auth token --hostname github.com --user hagos-bot") echo token-123 ;;
  "token-123 api user --hostname github.com --jq .login") cat login ;;
  "token-123 api --hostname github.com --method POST "*)
    echo "$*" >> posts
    if test -e fail; then echo "$GH_TOKEN" >&2; exit 1; fi ;;
  *) exit 1 ;;
esac`)
	write("login", "Hagos-Bot")
	const head = "0123456789012345678901234567890123456789"
	const pull = `{"data":{"repository":{"nameWithOwner":"team/app","pullRequests":{"nodes":[{
		"number":123,"headRefName":"you/feat","headRefOid":"` + head + `","baseRefName":"main",
		"state":"OPEN","viewerDidAuthor":true,"isDraft":false,"isCrossRepository":false,
		"reviewDecision":"REVIEW_REQUIRED","reviews":{"totalCount":0,"nodes":[]}
	}]}}}}`
	write("pull", pull)
	reviewed := strings.Replace(pull, `"totalCount":0,"nodes":[]`, `"totalCount":1,"nodes":[{"state":"APPROVED","commit":{"oid":"`+head+`"}}]`, 1)
	write("after", strings.Replace(reviewed, "REVIEW_REQUIRED", "APPROVED", 1))

	hub := http.NewServeMux()
	e.rm.hubRoutes(hub)
	pane := "p1"
	call := func(method, body string, want int) string {
		t.Helper()
		rec := httptest.NewRecorder()
		hub.ServeHTTP(rec, httptest.NewRequest(method, "/api/agents/"+pane+"/approve", strings.NewReader(body)))
		data := strings.TrimSpace(rec.Body.String())
		if rec.Code != want || strings.Contains(data, "token-123") {
			t.Fatalf("%s: %d %q, want %d and no credentials", method, rec.Code, data, want)
		}
		return data
	}
	offer := call("GET", "", 200)
	var got approval
	if err := json.Unmarshal([]byte(offer), &got); err != nil || got != (approval{"team/app", 123, head, "main", "hagos-bot"}) {
		t.Fatalf("offer: %s, %v", offer, err)
	}

	for _, method := range []string{"GET", "POST"} {
		if code, _ := e.do(method, "p1/approve", offer); code != http.StatusNotFound {
			t.Errorf("the node API and Mac key get %s approve: %d", method, code)
		}
	}
	for _, bad := range []string{"", "{}", offer + "{}", strings.Replace(offer, head, "main", 1), strings.Replace(offer, "123", "-1", 1)} {
		call("POST", bad, 400)
	}
	for _, bad := range []string{"", bot + "on=false", bot + "repos=['other']", "[plugins.bot]\nlogin='--flag'"} {
		configure(bad)
		if got := call("GET", "", 200); got != "null" {
			t.Errorf("unexpected offer with %q: %s", bad, got)
		}
		call("POST", offer, 409)
	}
	configure(bot + "repos=['myapp']")
	for from, change := range map[string]string{"hagos-bot": "other", "app": "app2", "123": "124", "main": "new-base"} {
		call("POST", strings.Replace(offer, from, change, 1), 409)
	}

	for _, changed := range []string{
		strings.Replace(pull, "OPEN", "CLOSED", 1),
		strings.Replace(pull, "REVIEW_REQUIRED", "CHANGES_REQUESTED", 1),
		strings.Replace(pull, "REVIEW_REQUIRED", "APPROVED", 1),
		strings.Replace(pull, "true", "false", 1),
		strings.Replace(pull, `"isDraft":false`, `"isDraft":true`, 1),
		strings.Replace(pull, `"isCrossRepository":false`, `"isCrossRepository":true`, 1),
		reviewed,
	} {
		write("pull", changed)
		if got := call("GET", "", 200); got != "null" {
			t.Errorf("offered approval: %s for %s", got, changed)
		}
		call("POST", offer, 409)
	}
	moved := strings.Replace(pull, head, strings.Repeat("a", 40), 1)
	write("pull", moved)
	call("POST", offer, 409)
	write("pull", strings.Replace(pull, `"totalCount":0`, `"totalCount":101`, 1))
	call("POST", offer, 502)
	write("pull", pull)
	write("login", "wrong")
	call("POST", offer, 502)
	write("login", "hagos-bot")

	lock, err := githubreview.Lock(filepath.Join(config.StateDir(), "plugins"))
	if err != nil {
		t.Fatal(err)
	}
	call("POST", offer, 409)
	lock.Close()
	if posts, err := os.ReadFile(filepath.Join(dir, "posts")); !os.IsNotExist(err) {
		t.Fatalf("unexpected posts: %s, %v", posts, err)
	}

	if msg := call("POST", offer, 200); !strings.Contains(msg, "Approved #123 as hagos-bot") {
		t.Errorf("success: %s", msg)
	}
	call("POST", offer, 409)
	posts, err := os.ReadFile(filepath.Join(dir, "posts"))
	if err != nil || string(posts) != "api --hostname github.com --method POST repos/team/app/pulls/123/reviews -f event=APPROVE -f commit_id="+head+"\n" {
		t.Fatalf("posts: %s, %v", posts, err)
	}

	// A remote agent's work is looked up again on the hub. No POST or
	// credential goes to the node, even when the PR moves during the write.
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v1/phone/api/state" || strings.Contains(fmt.Sprint(r.Header), "token-123") {
			t.Errorf("request to node: %v", r)
		}
		fmt.Fprint(w, `{"agents":[{"pane":"p2","repo":"team/myapp","branch":"you/feat"}]}`)
	}))
	defer node.Close()
	fleet.SaveAPIAddr("vm", strings.TrimPrefix(node.URL, "http://"))
	e.rm.deps.Remotes = func() []fleet.Machine { return []fleet.Machine{{Name: "vm", Target: "vm"}} }
	e.rm.repos, e.rm.reposAt = []string{"team/myapp"}, time.Now()
	e.rm.repoAt = map[string]string{"team/myapp": filepath.Dir(filepath.Dir(e.wt))}
	pane = "p2@vm"
	write("posts", "")
	write("after", moved)
	if msg := call("POST", offer, 200); !strings.Contains(msg, "PR changed") {
		t.Errorf("a push during approval: %s", msg)
	}

	write("posts", "")
	write("fail", "")
	write("after", reviewed)
	if msg := call("POST", offer, 200); !strings.Contains(msg, "still requires review") {
		t.Errorf("GitHub took the approval despite the failed response: %s", msg)
	}

	write("posts", "")
	write("after", moved)
	if msg := call("POST", offer, 502); !strings.Contains(msg, "Check the review on GitHub") {
		t.Errorf("ambiguous failure: %s", msg)
	}
}
