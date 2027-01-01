package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// GitHub is where logins are made. Tests replace it.
var GitHub = "https://github.com"

const (
	callTimeout = 30 * time.Second
	// answerMax is the most it reads of one answer.
	answerMax = 1 << 20
)

// noRedirects: a login must not go to another address.
func noRedirects(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// Code is what the user types on GitHub to log in.
type Code struct {
	User string `json:"user_code"`
	URL  string `json:"verification_uri"`

	device   string
	interval time.Duration
	until    time.Time
}

// oauthError is an error GitHub names in an answer with HTTP 200.
type oauthError string

func (e oauthError) Error() string { return "GitHub: " + string(e) }

// DevicePollUnit scales the device-flow poll interval. Tests make it shorter.
var DevicePollUnit = time.Second

// StartLogin asks GitHub for a code for the login App.
func StartLogin(ctx context.Context, clientID string) (*Code, error) {
	var res struct {
		Code
		Device   string `json:"device_code"`
		Interval int    `json:"interval"`
		Expires  int    `json:"expires_in"`
	}
	// offline_access: a token that expires, also when the App does not ask
	// for that.
	err := post(ctx, "/login/device/code", url.Values{"client_id": {clientID}, "scope": {"offline_access"}}, &res)
	if err != nil {
		return nil, err
	}
	if res.Device == "" || res.User == "" || !strings.HasPrefix(res.URL, GitHub+"/") {
		return nil, errors.New("GitHub gave no code to log in with")
	}
	c := res.Code
	c.device = res.Device
	c.interval = time.Duration(max(res.Interval, 1)) * DevicePollUnit
	c.until = time.Now().Add(time.Duration(res.Expires) * time.Second)
	return &c, nil
}

// Wait waits until the user typed the code, and gives the login's token.
func (c *Code) Wait(ctx context.Context, clientID string) (Token, error) {
	for {
		select {
		case <-ctx.Done():
			return Token{}, ctx.Err()
		case <-time.After(c.interval):
		}
		if time.Now().After(c.until) {
			return Token{}, errors.New("the code is too old: run hagos connect again")
		}

		t, err := askToken(ctx, url.Values{"client_id": {clientID}, "device_code": {c.device}, "grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}})
		kind, _ := errors.AsType[oauthError](err)
		switch {
		case err == nil:
			return t, nil
		case kind == "authorization_pending":
		case kind == "slow_down":
			c.interval += 5 * time.Second
		case kind == "access_denied":
			return Token{}, errors.New("you said no to the login on GitHub")
		case kind == "expired_token":
			return Token{}, errors.New("the code is too old: run hagos connect again")
		case kind != "":
			return Token{}, err
		default:
			// No answer, or a 502: the code still works.
		}
	}
}

// refreshed gives a new token for one that is too old. The old one and its
// Refresh end.
func refreshed(ctx context.Context, clientID, refresh string) (Token, error) {
	if refresh == "" {
		return Token{}, ErrLoggedOut
	}
	t, err := askToken(ctx, url.Values{"client_id": {clientID}, "refresh_token": {refresh}, "grant_type": {"refresh_token"}})
	if kind, ok := errors.AsType[oauthError](err); ok {
		return Token{}, fmt.Errorf("%w (%s)", ErrLoggedOut, string(kind))
	}
	return t, err
}

func askToken(ctx context.Context, form url.Values) (Token, error) {
	var res struct {
		Access  string `json:"access_token"`
		Refresh string `json:"refresh_token"`
		Expires int    `json:"expires_in"`
	}
	if err := post(ctx, "/login/oauth/access_token", form, &res); err != nil {
		return Token{}, err
	}
	if res.Access == "" {
		return Token{}, errors.New("GitHub gave no login")
	}
	t := Token{Access: res.Access, Refresh: res.Refresh}
	if res.Expires > 0 {
		t.Expires = time.Now().Add(time.Duration(res.Expires) * time.Second).UTC().Truncate(time.Second)
	}
	return t, nil
}

// post sends a form to GitHub. Its errors come with HTTP 200 too.
func post(ctx context.Context, path string, form url.Values, out any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, GitHub+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "hagos")

	resp, err := (&http.Client{CheckRedirect: noRedirects}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, answerMax))
	if err != nil {
		return err
	}

	var failed struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(data, &failed) == nil && failed.Error != "" && resp.StatusCode < 500 {
		return oauthError(oneLine(failed.Error))
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub: HTTP %d", resp.StatusCode)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return errors.New("GitHub: not the answer we know")
	}
	return nil
}
