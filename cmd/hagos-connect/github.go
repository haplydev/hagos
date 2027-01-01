package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/connect"
	"github.com/haplydev/hagos/internal/githubapp"
	"github.com/haplydev/hagos/internal/ourapp"
)

const (
	userAgent = "hagos-connect"
	// answerMax is the most it reads of one answer.
	answerMax = 8 << 20
	// tokenAge is how long it uses an installation token. They work for an
	// hour.
	tokenAge = 45 * time.Minute
)

// permissions are what the App needs for an answer.
var permissions = map[string]string{"issues": "write", "pull_requests": "write"}

// github does all that Connect does on GitHub.
type github struct {
	app  *githubapp.Client
	api  string
	http *http.Client

	now    func() time.Time
	mu     sync.Mutex
	tokens map[place]token // a new installation needs a new one
	writes map[writer]*mayDo

	installed installed
}

// place is a repo by its ID, and the App's installation there.
type place struct {
	Installation int64 `json:"i"`
	RepoID       int64 `json:"d"`
}

type token struct {
	value string
	repo  string // the repo's name now
	until time.Time
}

func newGitHub(cfg githubapp.Config, api string) (*github, error) {
	app, err := githubapp.New(cfg)
	if err != nil {
		return nil, err
	}
	// No redirects: the tokens must not go to another address.
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &github{app: app.WithURL(api), api: api, http: client, now: time.Now, tokens: map[place]token{}, writes: map[writer]*mayDo{}, installed: installed{repos: map[int64]*repoList{}}}, nil
}

// ghError is an answer from GitHub that is not what was asked for. It never
// has the answer's text, which can have what people wrote.
type ghError struct {
	status int
	kind   string // GraphQL's error type
	what   string
}

func (e *ghError) Error() string {
	if e.kind != "" {
		return "GitHub: " + e.what + ": " + e.kind
	}
	return fmt.Sprintf("GitHub: %s: HTTP %d", e.what, e.status)
}

// permanent tells whether the same call will fail again: the App may not do
// it, or the text is gone.
func permanent(err error) bool {
	if e, ok := errors.AsType[*ghError](err); ok && e.kind != "" {
		switch e.kind {
		case "NOT_FOUND", "FORBIDDEN", "UNPROCESSABLE":
			return true
		}
		return false
	}
	switch status(err) {
	case http.StatusNotFound, http.StatusGone, http.StatusUnprocessableEntity, http.StatusMovedPermanently:
		return true
	}
	return false
}

// status is the HTTP status of an error from GitHub, or 0.
func status(err error) int {
	if e, ok := errors.AsType[*ghError](err); ok {
		return e.status
	}
	if e, ok := errors.AsType[*githubapp.StatusError](err); ok {
		return e.Status
	}
	return 0
}

func (g *github) do(ctx context.Context, method, path, token string, body, out any) (http.Header, error) {
	var send io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		send = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, g.api+path, send)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := g.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	what := method + " " + path
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &ghError{status: resp.StatusCode, what: what}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, answerMax)).Decode(out); err != nil {
		return nil, fmt.Errorf("GitHub: %s: no JSON in the answer", what)
	}
	return resp.Header, nil
}

// errToken: GitHub does not know the token, or another App made it.
var errToken = errors.New("GitHub does not know this login, or it is for another App")

// user says who a user token belongs to. The login App must have made it:
// else anyone whose App you use could log in here as you.
func (g *github) user(ctx context.Context, userToken, clientID string) (connect.Me, error) {
	var me connect.Me
	header, err := g.do(ctx, http.MethodGet, "/user", userToken, nil, &me)
	if status(err) == http.StatusUnauthorized {
		return connect.Me{}, errToken
	}
	if err != nil {
		return connect.Me{}, err
	}
	switch by := header.Get("X-OAuth-Client-Id"); {
	case by == "" || me.ID <= 0 || me.Login == "":
		return connect.Me{}, errors.New("GitHub did not say whose login it is, or which App made it")
	case by != clientID:
		return connect.Me{}, errToken
	}
	return me, nil
}

// token is a token for one repo.
func (g *github) token(ctx context.Context, p place) (token, error) {
	g.mu.Lock()
	t := g.tokens[p]
	g.mu.Unlock()
	if g.now().Before(t.until) {
		return t, nil
	}

	value, name, err := g.app.RepoToken(ctx, p.Installation, p.RepoID, permissions)
	if err != nil {
		return token{}, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	for k, old := range g.tokens {
		if now.After(old.until) {
			delete(g.tokens, k)
		}
	}
	t = token{value, name, now.Add(tokenAge)}
	g.tokens[p] = t
	return t, nil
}

// access is what the user may do in the repo: admin, write, read or none.
func (g *github) access(ctx context.Context, token, repo, login string) (string, error) {
	var res struct {
		Permission string `json:"permission"`
	}
	_, err := g.do(ctx, http.MethodGet, "/repos/"+repo+"/collaborators/"+url.PathEscape(login)+"/permission", token, nil, &res)
	return res.Permission, err
}

// writeAge is how long it remembers who may write to a repo.
const writeAge = 5 * time.Minute

type writer struct {
	place
	user int64
}

// mayDo is what GitHub said about a writer.
type mayDo struct {
	turn  chan struct{} // has room for one: who asks, or reads what is below
	may   bool
	err   error
	until time.Time
}

// mayWrite tells whether the user with the number may write to the repo. The
// bot comments only for them: anyone can ask it on a public repo. It
// remembers the answer, also a no: else a stranger could use up the calls
// that the App has for the repo.
func (g *github) mayWrite(ctx context.Context, p place, user int64) (bool, error) {
	m := g.writer(writer{p, user})
	select {
	case m.turn <- struct{}{}:
		defer func() { <-m.turn }()
	case <-ctx.Done(): // many may wait when GitHub is slow
		return false, ctx.Err()
	}
	if g.now().Before(m.until) {
		return m.may, m.err
	}
	may, err := g.askMayWrite(ctx, p, user)
	if err == nil || permanent(err) {
		m.may, m.err, m.until = may, err, g.now().Add(writeAge)
	}
	return may, err
}

func (g *github) writer(key writer) *mayDo {
	g.mu.Lock()
	defer g.mu.Unlock()
	if m := g.writes[key]; m != nil {
		return m
	}
	for k, old := range g.writes {
		select {
		case old.turn <- struct{}{}:
			if !g.now().Before(old.until) {
				delete(g.writes, k)
			}
			<-old.turn
		default: // someone asks about it now
		}
	}
	m := &mayDo{turn: make(chan struct{}, 1)}
	g.writes[key] = m
	return m
}

func (g *github) askMayWrite(ctx context.Context, p place, user int64) (bool, error) {
	t, err := g.token(ctx, p)
	if err != nil {
		return false, err
	}
	var u connect.Me
	if _, err := g.do(ctx, http.MethodGet, fmt.Sprintf("/user/%d", user), t.value, nil, &u); err != nil {
		return false, err
	}
	if u.ID != user || u.Login == "" {
		return false, errors.New("GitHub gave another user")
	}
	access, err := g.access(ctx, t.value, t.repo, u.Login)
	if status(err) == http.StatusMovedPermanently {
		g.mu.Lock()
		delete(g.tokens, p) // the next one comes with the new name
		g.mu.Unlock()
		return false, errors.New("GitHub: the repo has a new name")
	}
	return access == "admin" || access == "write", err
}

// graphql runs a query, and reads its data into out unless that is nil.
func (g *github) graphql(ctx context.Context, p place, what, query string, vars map[string]string, out any) error {
	t, err := g.token(ctx, p)
	if err != nil {
		return err
	}
	var res struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Type string `json:"type"`
		} `json:"errors"`
	}
	if _, err := g.do(ctx, http.MethodPost, "/graphql", t.value, map[string]any{"query": query, "variables": vars}, &res); err != nil {
		return err
	}
	if len(res.Errors) > 0 {
		kind := res.Errors[0].Type
		if kind == "" {
			kind = "ERROR"
		}
		return &ghError{kind: kind, what: what}
	}
	if out != nil && json.Unmarshal(res.Data, out) != nil {
		return errors.New("GitHub: " + what + ": not the answer we know")
	}
	return nil
}

func (g *github) react(ctx context.Context, p place, node, content string) error {
	return g.graphql(ctx, p, "react", `mutation($id: ID!, $content: ReactionContent!) {
  addReaction(input: {subjectId: $id, content: $content}) { clientMutationId }
}`, map[string]string{"id": node, "content": content}, nil)
}

// answer comments with one of the fixed answers on what was asked at since.
func (g *github) answer(ctx context.Context, p place, thread, code string, since time.Time) error {
	text := ourapp.Answer(code)
	if text == "" {
		return fmt.Errorf("no answer has the code %q", code)
	}
	return g.comment(ctx, p, thread, text, since)
}

// comment writes text on what was asked at since. Not when it is there
// already: GitHub may have taken it, and we did not hear of it.
func (g *github) comment(ctx context.Context, p place, thread, text string, since time.Time) error {
	if there, err := g.answered(ctx, p, thread, text, since); there || err != nil {
		return err
	}
	return g.graphql(ctx, p, "comment", `mutation($id: ID!, $body: String!) {
  addComment(input: {subjectId: $id, body: $body}) { clientMutationId }
}`, map[string]string{"id": thread, "body": text + "\n\n" + ourapp.ReplyMark}, nil)
}

const commentsQuery = `query($id: ID!) { node(id: $id) {
  ... on Issue { comments(last: 50) { nodes { body createdAt viewerDidAuthor } } }
  ... on PullRequest { comments(last: 50) { nodes { body createdAt viewerDidAuthor } } }
} }`

// answered tells whether the bot wrote text there since then.
func (g *github) answered(ctx context.Context, p place, thread, text string, since time.Time) (bool, error) {
	var res struct {
		Node struct {
			Comments struct {
				Nodes []struct {
					Body string    `json:"body"`
					At   time.Time `json:"createdAt"`
					Mine bool      `json:"viewerDidAuthor"`
				} `json:"nodes"`
			} `json:"comments"`
		} `json:"node"`
	}
	if err := g.graphql(ctx, p, "comments", commentsQuery, map[string]string{"id": thread}, &res); err != nil {
		return false, err
	}
	for _, c := range res.Node.Comments.Nodes {
		if c.Mine && !c.At.Before(since) && strings.HasPrefix(c.Body, text) {
			return true, nil
		}
	}
	return false, nil
}
