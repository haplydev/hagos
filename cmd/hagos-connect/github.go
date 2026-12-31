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
	answerMax = 1 << 20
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

	mu     sync.Mutex
	tokens map[string]token // by repo, lower case
}

type token struct {
	value string
	until time.Time
}

func newGitHub(cfg githubapp.Config, api string) (*github, error) {
	app, err := githubapp.New(cfg)
	if err != nil {
		return nil, err
	}
	return &github{app: app.WithURL(api), api: api, http: &http.Client{Timeout: 10 * time.Second}, tokens: map[string]token{}}, nil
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
func (g *github) token(ctx context.Context, repo string) (string, error) {
	key := strings.ToLower(repo)
	g.mu.Lock()
	t := g.tokens[key]
	g.mu.Unlock()
	if time.Now().Before(t.until) {
		return t.value, nil
	}

	value, err := g.app.Token(ctx, repo, permissions)
	if err != nil {
		return "", err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	for k, old := range g.tokens {
		if now.After(old.until) {
			delete(g.tokens, k)
		}
	}
	g.tokens[key] = token{value, now.Add(tokenAge)}
	return value, nil
}

// access is what the user may do in the repo: admin, write, read or none.
func (g *github) access(ctx context.Context, repo, login string) (string, error) {
	t, err := g.token(ctx, repo)
	if err != nil {
		return "", err
	}
	var res struct {
		Permission string `json:"permission"`
	}
	_, err = g.do(ctx, http.MethodGet, "/repos/"+repo+"/collaborators/"+url.PathEscape(login)+"/permission", t, nil, &res)
	if status(err) == http.StatusNotFound {
		return "none", nil
	}
	return res.Permission, err
}

// mayWrite tells whether the user with the number may write to the repo.
func (g *github) mayWrite(ctx context.Context, repo string, user int64) (bool, error) {
	t, err := g.token(ctx, repo)
	if err != nil {
		return false, err
	}
	var u connect.Me
	if _, err := g.do(ctx, http.MethodGet, fmt.Sprintf("/user/%d", user), t, nil, &u); err != nil {
		return false, err
	}
	if u.ID != user || u.Login == "" {
		return false, errors.New("GitHub gave another user")
	}
	access, err := g.access(ctx, repo, u.Login)
	return access == "admin" || access == "write", err
}

func (g *github) graphql(ctx context.Context, repo, what, query string, vars map[string]string) error {
	t, err := g.token(ctx, repo)
	if err != nil {
		return err
	}
	var res struct {
		Errors []struct {
			Type string `json:"type"`
		} `json:"errors"`
	}
	if _, err := g.do(ctx, http.MethodPost, "/graphql", t, map[string]any{"query": query, "variables": vars}, &res); err != nil {
		return err
	}
	if len(res.Errors) > 0 {
		kind := res.Errors[0].Type
		if kind == "" {
			kind = "ERROR"
		}
		return &ghError{kind: kind, what: what}
	}
	return nil
}

func (g *github) react(ctx context.Context, repo, node, content string) error {
	return g.graphql(ctx, repo, "react", `mutation($id: ID!, $content: ReactionContent!) {
  addReaction(input: {subjectId: $id, content: $content}) { clientMutationId }
}`, map[string]string{"id": node, "content": content})
}

// answer comments with one of the fixed answers.
func (g *github) answer(ctx context.Context, repo, thread, code string) error {
	text := ourapp.Answer(code)
	if text == "" {
		return fmt.Errorf("no answer has the code %q", code)
	}
	return g.graphql(ctx, repo, "comment", `mutation($id: ID!, $body: String!) {
  addComment(input: {subjectId: $id, body: $body}) { clientMutationId }
}`, map[string]string{"id": thread, "body": text + "\n\n" + ourapp.ReplyMark})
}
