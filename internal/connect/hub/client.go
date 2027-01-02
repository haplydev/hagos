package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/haplydev/hagos/internal/connect"
)

const (
	// connectTimeout is for one call to Connect. Connect lets a hub wait for
	// an event, and posts a refusal before it answers.
	connectTimeout = 60 * time.Second
	// early is how long before its end a token is made new.
	early = 5 * time.Minute
)

// Client talks to Connect with the login in connect.json. It reads the file
// for each call, so a new login works at once.
type Client struct {
	mu      sync.Mutex
	refused string // a token Connect did not take, also after a new one was asked for
}

// Error is an answer from Connect that is no success.
type Error struct {
	Status int
	Msg    string
	Wait   time.Duration // how long it asks to wait; 0 when it does not say
}

func (e *Error) Error() string { return fmt.Sprintf("Connect: %s (HTTP %d)", e.Msg, e.Status) }

// Permanent tells whether the same call will fail again.
func Permanent(err error) bool {
	if errors.Is(err, ErrNotConnected) || errors.Is(err, ErrLoggedOut) {
		return true
	}
	e, ok := errors.AsType[*Error](err)
	return ok && slices.Contains([]int{http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusGone}, e.Status)
}

// Info asks the Connect at url what a login needs.
func Info(ctx context.Context, url string) (connect.Info, error) {
	var info connect.Info
	if err := CheckURL(url); err != nil {
		return info, err
	}
	if _, err := call(ctx, url, "", http.MethodGet, "/v1/info", nil, &info); err != nil {
		return info, err
	}
	if info.ClientID == "" || !slug.MatchString(info.App) {
		return info, fmt.Errorf("%s does not answer like a Connect", url)
	}
	return info, nil
}

// Whoami asks the Connect at url whose the token is.
func Whoami(ctx context.Context, url, token string) (connect.Me, error) {
	var me connect.Me
	_, err := call(ctx, url, token, http.MethodGet, "/v1/whoami", nil, &me)
	if isStatus(err, http.StatusUnauthorized) {
		return me, ErrLoggedOut
	}
	if err == nil && (me.ID <= 0 || me.Login == "") {
		err = errors.New("Connect did not say who you are")
	}
	return me, err
}

// Me is who Connect says you are.
func (c *Client) Me(ctx context.Context) (connect.Me, error) {
	var me connect.Me
	_, err := c.call(ctx, http.MethodGet, "/v1/whoami", nil, &me)
	return me, err
}

// Repos gives those of the repos (owner/name) that the App reaches.
func (c *Client) Repos(ctx context.Context, repos []string) ([]string, error) {
	var reached []string
	for some := range slices.Chunk(repos, connect.MaxRepos) {
		var out connect.Repos
		if _, err := c.call(ctx, http.MethodPost, "/v1/repos", func(*Login) any { return connect.Repos{Repos: some} }, &out); err != nil {
			return nil, err
		}
		reached = append(reached, out.Repos...)
	}
	return reached, nil
}

// Next waits for an event for this hub, or gives nil when none came in a
// while. It gives the same one until Take.
func (c *Client) Next(ctx context.Context) (*connect.Event, error) {
	var e connect.Event
	status, err := c.call(ctx, http.MethodPost, "/v1/next", func(l *Login) any { return connect.Hub{Hub: l.Hub} }, &e)
	if err != nil || status == http.StatusNoContent {
		return nil, err
	}
	if e.ID == "" {
		return nil, errors.New("Connect gave an event with no ID")
	}
	return &e, nil
}

// ErrTaken: this hub does not have the event any more, and must not do the
// work.
var ErrTaken = errors.New("another hub of yours has it, or it is too old")

// Take says if this hub does the event.
func (c *Client) Take(ctx context.Context, event string, mine bool) error {
	_, err := c.call(ctx, http.MethodPost, "/v1/take", func(l *Login) any { return connect.Take{Hub: l.Hub, Event: event, Mine: mine} }, nil)
	if isStatus(err, http.StatusConflict) {
		return ErrTaken
	}
	return err
}

// React lets the bot put a reaction on what the ticket is for.
func (c *Client) React(ctx context.Context, ticket, content string) error {
	_, err := c.call(ctx, http.MethodPost, "/v1/react", func(*Login) any { return connect.React{Ticket: ticket, Content: content} }, nil)
	return err
}

// Refuse lets the bot post one of its fixed answers, by its code.
func (c *Client) Refuse(ctx context.Context, ticket, code string) error {
	_, err := c.call(ctx, http.MethodPost, "/v1/refuse", func(*Login) any { return connect.Refuse{Ticket: ticket, Code: code} }, nil)
	return err
}

// Answer lets the bot post what an agent answers to a question, at most
// connect.MaxAnswer bytes.
func (c *Client) Answer(ctx context.Context, ticket, text string) error {
	_, err := c.call(ctx, http.MethodPost, "/v1/answer", func(*Login) any { return connect.Answer{Ticket: ticket, Text: text} }, nil)
	if isStatus(err, http.StatusNotFound) {
		return &Error{Status: http.StatusNotFound, Msg: "it is older than this Hagos, and can't post answers yet"}
	}
	return err
}

// Off removes the login from this machine, and asks Connect to forget the
// hub. The login goes first: a bot plugin that still runs would else tell
// Connect that the hub is back. removed is true when the login is gone here,
// also when Connect did not hear of it (err).
func (c *Client) Off(ctx context.Context) (removed bool, err error) {
	unlock, err := lock(ctx)
	if err != nil {
		return false, err
	}
	defer unlock()

	l, loadErr := Load()
	if errors.Is(loadErr, ErrNotConnected) {
		_ = os.Remove(lockFile())
		return false, loadErr
	}
	var tokenErr error
	if loadErr == nil && l.old() {
		l.Token, tokenErr = refreshed(ctx, l.ClientID, l.Refresh)
	}
	if err := os.Remove(File()); err != nil && !errors.Is(err, os.ErrNotExist) {
		if loadErr == nil && tokenErr == nil {
			_ = l.write() // the old token is used up
		}
		return false, err
	}
	_ = os.Remove(lockFile())
	if err := errors.Join(loadErr, tokenErr); err != nil {
		return true, err
	}
	_, err = call(ctx, l.URL, l.Access, http.MethodPost, "/v1/forget", connect.Hub{Hub: l.Hub}, nil)
	return true, err
}

func (l *Login) old() bool { return !l.Expires.IsZero() && time.Until(l.Expires) < early }

// login gives the login with a token that works. refused is a token Connect
// did not take, or "".
func (c *Client) login(ctx context.Context, refused string) (*Login, error) {
	l, err := Load()
	if err != nil || !l.old() && l.Access != refused {
		return l, err
	}

	// Not cut off when the watch stops: GitHub takes the refresh token once,
	// and the new one must be saved.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*callTimeout)
	defer cancel()
	unlock, err := lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()

	// Another process may have made it new, or logged out.
	l, err = Load()
	if errors.Is(err, ErrNotConnected) {
		_ = os.Remove(lockFile()) // lock made it again after Off
	}
	if err != nil || !l.old() && l.Access != refused {
		return l, err
	}
	if l.Token, err = refreshed(ctx, l.ClientID, l.Refresh); err != nil {
		return nil, err
	}
	if err := l.write(); err != nil {
		return nil, fmt.Errorf("could not save the new login for Connect, so run hagos connect again: %w", err)
	}
	return l, nil
}

// call calls Connect with the login. When Connect does not take it, it asks
// GitHub for a new token once.
func (c *Client) call(ctx context.Context, method, path string, body func(*Login) any, out any) (int, error) {
	c.mu.Lock()
	dead := c.refused
	c.mu.Unlock()

	refused := ""
	for {
		l, err := c.login(ctx, refused)
		if err != nil {
			return 0, err
		}
		if l.Access == dead {
			return 0, ErrLoggedOut
		}
		var in any
		if body != nil {
			in = body(l)
		}
		status, err := call(ctx, l.URL, l.Access, method, path, in, out)
		if !isStatus(err, http.StatusUnauthorized) {
			return status, err
		}
		if refused != "" {
			c.mu.Lock()
			c.refused = l.Access
			c.mu.Unlock()
			return 0, ErrLoggedOut
		}
		refused = l.Access
	}
}

func isStatus(err error, status int) bool {
	e, ok := errors.AsType[*Error](err)
	return ok && e.Status == status
}

func call(ctx context.Context, url, token, method, path string, body, out any) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	var send io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		send = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(url, "/")+path, send)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "hagos")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := (&http.Client{CheckRedirect: noRedirects}).Do(req)
	if err != nil {
		return 0, fmt.Errorf("Connect does not answer: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, answerMax))
	if err != nil {
		return 0, fmt.Errorf("Connect does not answer: %w", err)
	}
	switch {
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		e := &Error{Status: resp.StatusCode, Msg: oneLine(string(data))}
		if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
			e.Wait = time.Duration(min(s, 3600)) * time.Second
		}
		return resp.StatusCode, e
	case out == nil || resp.StatusCode == http.StatusNoContent:
		return resp.StatusCode, nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return resp.StatusCode, errors.New("Connect: not the answer we know")
	}
	return resp.StatusCode, nil
}

// oneLine is the first line of what a server wrote, fit for a terminal and a
// log.
func oneLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200]) + "…"
	}
	if s == "" {
		return "no reason given"
	}
	return s
}
