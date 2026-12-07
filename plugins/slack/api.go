package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// scopes are the user token scopes the plugin needs.
var scopes = []string{
	"reactions:read",                                                   // your reactions
	"channels:history", "groups:history", "im:history", "mpim:history", // the threads
	"channels:read", "groups:read", "im:read", "mpim:read", // channel names
	"users:read", // people's names
}

// writeScopes are the scopes for answering in Slack: only needed when the
// config turns it on, but in the manifest, so one install covers it.
var writeScopes = []string{
	"chat:write",      // reply: a reply in the thread
	"reactions:write", // merged_emoji
}

// needScopes are the scopes this config needs.
func (c config) needScopes() []string {
	need := slices.Clone(scopes)
	if c.Reply {
		need = append(need, "chat:write")
	}
	if c.MergedEmoji != "" {
		need = append(need, "reactions:write")
	}
	return need
}

// client calls Slack's Web API with your user token.
type client struct {
	token string
	base  string // https://slack.com/api/, or a test server
	http  *http.Client

	mu       sync.Mutex
	users    map[string]string // ID → name, also kept on disk
	channels map[string]channel
}

func newClient() (*client, error) {
	token, err := loadToken()
	if err != nil {
		return nil, err
	}
	return &client{token: token, base: "https://slack.com/api/", http: &http.Client{Timeout: 30 * time.Second}}, nil
}

// slackError is Slack's own error code, like invalid_auth.
type slackError struct {
	Method, Code, Needed string
}

func (e *slackError) Error() string {
	if e.Needed != "" {
		return fmt.Sprintf("Slack %s: %s (needs %s; add it to the app and install it again)", e.Method, e.Code, e.Needed)
	}
	return fmt.Sprintf("Slack %s: %s", e.Method, e.Code)
}

// fatal says the token cannot work, so trying again does not help.
func (e *slackError) fatal() bool {
	return slices.Contains([]string{"invalid_auth", "not_authed", "token_revoked", "token_expired", "account_inactive", "missing_scope"}, e.Code)
}

// call runs a Web API method. It waits and tries again when Slack says
// to slow down.
func (c *client) call(method string, params url.Values, out any) error {
	_, err := c.callHeader(method, params, out)
	return err
}

func (c *client) callHeader(method string, params url.Values, out any) (http.Header, error) {
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequest("POST", c.base+method, strings.NewReader(params.Encode()))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == http.StatusTooManyRequests && attempt < 3 {
			wait, _ := strconv.Atoi(resp.Header.Get("Retry-After"))
			time.Sleep(time.Duration(max(wait, 1)) * time.Second)
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("Slack %s: %s", method, resp.Status)
		}
		var status struct {
			OK     bool   `json:"ok"`
			Error  string `json:"error"`
			Needed string `json:"needed"`
		}
		if err := json.Unmarshal(body, &status); err != nil {
			return nil, fmt.Errorf("Slack %s: %w", method, err)
		}
		if !status.OK {
			return nil, &slackError{Method: method, Code: status.Error, Needed: status.Needed}
		}
		if out != nil {
			if err := json.Unmarshal(body, out); err != nil {
				return nil, fmt.Errorf("Slack %s: %w", method, err)
			}
		}
		return resp.Header, nil
	}
}

type message struct {
	User       string                 `json:"user"`
	BotID      string                 `json:"bot_id"`
	Username   string                 `json:"username"`
	BotProfile *struct{ Name string } `json:"bot_profile"`
	Text       string                 `json:"text"`
	TS         string                 `json:"ts"`
	ThreadTS   string                 `json:"thread_ts"`
	Reactions  []reaction             `json:"reactions"`
	Files      []struct {
		Name  string `json:"name"`
		Title string `json:"title"`
	} `json:"files"`
	Permalink string `json:"permalink"`
	// Apps (Sentry, Linear, link unfurls) put their link here.
	Attachments []struct {
		TitleLink   string `json:"title_link"`
		FromURL     string `json:"from_url"`
		OriginalURL string `json:"original_url"`
	} `json:"attachments"`
}

type reaction struct {
	Name  string   `json:"name"`
	Users []string `json:"users"`
}

type channel struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	IsIM        bool   `json:"is_im"`
	IsMPIM      bool   `json:"is_mpim"`
	User        string `json:"user"` // the other person in a DM
	IsExtShared bool   `json:"is_ext_shared"`
}

// me is your user ID, team and the token's scopes.
func (c *client) me() (user, team string, granted []string, err error) {
	var r struct {
		UserID string `json:"user_id"`
		User   string `json:"user"`
		Team   string `json:"team"`
	}
	h, err := c.callHeader("auth.test", nil, &r)
	if err != nil {
		return "", "", nil, err
	}
	for s := range strings.SplitSeq(h.Get("X-OAuth-Scopes"), ",") {
		if s = strings.TrimSpace(s); s != "" {
			granted = append(granted, s)
		}
	}
	return r.UserID, r.Team, granted, nil
}

// thread is every message in the thread with root ts, oldest first.
func (c *client) thread(ch, ts string) ([]message, error) {
	var all []message
	cursor := ""
	for {
		var r struct {
			Messages []message `json:"messages"`
			Meta     struct {
				NextCursor string `json:"next_cursor"`
			} `json:"response_metadata"`
		}
		p := url.Values{"channel": {ch}, "ts": {ts}, "limit": {"200"}}
		if cursor != "" {
			p.Set("cursor", cursor)
		}
		if err := c.call("conversations.replies", p, &r); err != nil {
			return nil, err
		}
		all = append(all, r.Messages...)
		if cursor = r.Meta.NextCursor; cursor == "" || len(all) > 2000 {
			return all, nil
		}
	}
}

func (c *client) channel(id string) (channel, error) {
	c.mu.Lock()
	ch, ok := c.channels[id]
	c.mu.Unlock()
	if ok {
		return ch, nil
	}
	var r struct {
		Channel channel `json:"channel"`
	}
	if err := c.call("conversations.info", url.Values{"channel": {id}}, &r); err != nil {
		return channel{}, err
	}
	c.mu.Lock()
	if c.channels == nil {
		c.channels = map[string]channel{}
	}
	c.channels[id] = r.Channel
	c.mu.Unlock()
	return r.Channel, nil
}

func (c *client) permalink(ch, ts string) (string, error) {
	var r struct {
		Permalink string `json:"permalink"`
	}
	err := c.call("chat.getPermalink", url.Values{"channel": {ch}, "message_ts": {ts}}, &r)
	return r.Permalink, err
}

func usersFile() string { return filepath.Join(stateDir(), "users.json") }

// userName is a person's display name, from the cache or Slack. On error
// it is the ID.
func (c *client) userName(id string) string {
	c.mu.Lock()
	if c.users == nil {
		c.users = map[string]string{}
		if data, err := os.ReadFile(usersFile()); err == nil {
			_ = json.Unmarshal(data, &c.users)
		}
	}
	name, ok := c.users[id]
	c.mu.Unlock()
	if ok {
		return name
	}
	var r struct {
		User struct {
			Name    string `json:"name"`
			Profile struct {
				DisplayName string `json:"display_name"`
				RealName    string `json:"real_name"`
			} `json:"profile"`
		} `json:"user"`
	}
	if err := c.call("users.info", url.Values{"user": {id}}, &r); err != nil {
		return id
	}
	name = firstNonEmpty(r.User.Profile.RealName, r.User.Profile.DisplayName, r.User.Name, id)
	c.mu.Lock()
	c.users[id] = name
	data, _ := json.Marshal(c.users)
	c.mu.Unlock()
	if err := os.MkdirAll(stateDir(), 0o700); err == nil {
		_ = os.WriteFile(usersFile(), data, 0o600)
	}
	return name
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

var errNoToken = errors.New("no Slack token: run agentctl-slack setup")
