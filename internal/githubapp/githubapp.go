// Package githubapp authenticates a hub's plugins as a GitHub App.
// Callers choose the repository and permissions for each operation.
package githubapp

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// Config is the hub's [github_app] with the key path added by Hagos.
type Config struct {
	ID      int64  `toml:"id" json:"id"`
	Slug    string `toml:"slug" json:"slug"`
	KeyFile string `toml:"-" json:"key_file"`
}

var slugRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

func (c Config) Validate() error {
	if c.ID <= 0 || !slugRE.MatchString(c.Slug) {
		return errors.New("[github_app] needs a positive integer id and the slug from github.com/apps/<slug>")
	}
	return nil
}

// FromEnv binds a plugin's explicit choice of App to the hub's settings.
func FromEnv(slug string) (Config, error) {
	var c Config
	if json.Unmarshal([]byte(os.Getenv("HAGOS_GITHUB_APP")), &c) != nil || c.Validate() != nil || !filepath.IsAbs(c.KeyFile) {
		return Config{}, errors.New("set [github_app] with id and slug in the hub's config.toml and run the plugin with an up-to-date Hagos")
	}
	if c.Slug != slug {
		return Config{}, fmt.Errorf("app/%s does not match [github_app] slug %q", slug, c.Slug)
	}
	return c, nil
}

type Client struct {
	app Config
	key *rsa.PrivateKey
	url string
}

func New(c Config) (*Client, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	// Check the same file we read, even if the key rotates during a poll.
	// A symlink or pipe must not redirect or stall the watch service.
	f, err := os.OpenFile(c.KeyFile, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("GitHub App private key: %w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("GitHub App private key %s must be a regular file accessible only to its owner (mode 0600)", c.KeyFile)
	}

	data, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	var key *rsa.PrivateKey
	if block != nil {
		switch block.Type {
		case "RSA PRIVATE KEY":
			key, _ = x509.ParsePKCS1PrivateKey(block.Bytes)
		case "PRIVATE KEY":
			k, _ := x509.ParsePKCS8PrivateKey(block.Bytes)
			key, _ = k.(*rsa.PrivateKey)
		}
	}
	if key == nil {
		return nil, fmt.Errorf("%s: expected a GitHub App RSA private key in PEM format", c.KeyFile)
	}
	return &Client{app: c, key: key, url: "https://api.github.com"}, nil
}

func (c *Client) jwt() (string, error) {
	now := time.Now()
	claims := fmt.Sprintf(`{"iss":%d,"iat":%d,"exp":%d}`, c.app.ID, now.Add(-time.Minute).Unix(), now.Add(8*time.Minute).Unix())
	encode := base64.RawURLEncoding.EncodeToString
	payload := encode([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + encode([]byte(claims))
	hash := sha256.Sum256([]byte(payload))
	sig, err := rsa.SignPKCS1v15(rand.Reader, c.key, crypto.SHA256, hash[:])
	if err != nil {
		return "", err
	}
	return payload + "." + encode(sig), nil
}

var appHTTP = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// WithURL gives a client that talks to another GitHub API, as in tests.
func (c *Client) WithURL(api string) *Client {
	other := *c
	other.url = api
	return &other
}

// StatusError is an answer from GitHub that is not 2xx.
type StatusError struct {
	Status int
	msg    string
}

func (e *StatusError) Error() string { return e.msg }

func (c *Client) request(ctx context.Context, method, path string, data []byte, out any) error {
	_, err := c.requestHeader(ctx, method, path, data, out)
	return err
}

// requestHeader also gives the answer's headers. With out nil it does not
// read the body.
func (c *Client) requestHeader(ctx context.Context, method, path string, data []byte, out any) (http.Header, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	jwt, err := c.jwt()
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.url+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("Accept", "application/vnd.github+json")
	if data != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := appHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	// Neither response bodies nor decoding errors are safe to log here.
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &StatusError{resp.StatusCode, fmt.Sprintf("GitHub App %s: %s %s returned HTTP %d", c.app.Slug, method, path, resp.StatusCode)}
	}
	if out == nil {
		return resp.Header, nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil || json.Unmarshal(body, out) != nil {
		return nil, fmt.Errorf("GitHub App %s: invalid response from %s", c.app.Slug, path)
	}
	return resp.Header, nil
}

// Delivery is one try to send a webhook.
type Delivery struct {
	ID     int64     `json:"id"`
	GUID   string    `json:"guid"` // the same for each try
	At     time.Time `json:"delivered_at"`
	Status int       `json:"status_code"`
}

func (d Delivery) OK() bool { return d.Status >= 200 && d.Status < 300 }

var nextCursor = regexp.MustCompile(`[?&]cursor=([^&>]+)[^>]*>;\s*rel="next"`)

// Deliveries are the webhooks GitHub sent after since, newest first. GitHub
// keeps them for 3 days.
func (c *Client) Deliveries(ctx context.Context, since time.Time) ([]Delivery, error) {
	var all []Delivery
	cursor := ""
	for range 200 {
		var page []Delivery
		header, err := c.requestHeader(ctx, "GET", "/app/hook/deliveries?per_page=100"+cursor, nil, &page)
		if err != nil {
			return nil, err
		}
		for _, d := range page {
			if d.At.Before(since) {
				return all, nil
			}
			all = append(all, d)
		}
		next := nextCursor.FindStringSubmatch(header.Get("Link"))
		if next == nil {
			return all, nil
		}
		cursor = "&cursor=" + next[1]
	}
	return all, nil
}

// Redeliver asks GitHub to send a webhook again.
func (c *Client) Redeliver(ctx context.Context, id int64) error {
	return c.request(ctx, "POST", fmt.Sprintf("/app/hook/deliveries/%d/attempts", id), nil, nil)
}

// Check verifies the App and private key even before any repos use it.
func (c *Client) Check(ctx context.Context) error {
	var app struct {
		ID   int64
		Slug string
	}
	if err := c.request(ctx, "GET", "/app", nil, &app); err != nil {
		return err
	}
	if app.ID != c.app.ID || app.Slug != c.app.Slug {
		return errors.New("authenticated GitHub App does not match [github_app] id and slug")
	}
	return nil
}

var repoRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]*/[a-zA-Z0-9._-]+$`)

// Installation checks the grant for this repo, including selected-repo
// installations. It does not mint a token.
func (c *Client) Installation(ctx context.Context, repo string, permissions map[string]string) (int64, error) {
	owner, name, _ := strings.Cut(repo, "/")
	if !repoRE.MatchString(repo) || name == "." || strings.Contains(name, "..") || len(permissions) == 0 {
		return 0, errors.New("GitHub App needs an owner/repo and explicit permissions")
	}
	var inst appInstallation
	if err := c.request(ctx, "GET", "/repos/"+repo+"/installation", nil, &inst); err != nil {
		return 0, fmt.Errorf("check that %s is installed on %s: %w", c.app.Slug, repo, err)
	}
	if inst.ID <= 0 || inst.AppID != c.app.ID || inst.AppSlug != c.app.Slug || !strings.EqualFold(inst.Account.Login, owner) {
		return 0, fmt.Errorf("GitHub installation for %s does not match %s and its owner", repo, c.app.Slug)
	}
	if inst.SuspendedAt != nil {
		return 0, fmt.Errorf("%s is suspended on %s", c.app.Slug, owner)
	}
	if need := inst.lacks(permissions); need != "" {
		return 0, fmt.Errorf("%s needs %s on %s", c.app.Slug, need, repo)
	}
	return inst.ID, nil
}

// Token asks for a fresh token confined to one repository and the caller's
// permissions. Never pass a token for one installation to another.
func (c *Client) Token(ctx context.Context, repo string, permissions map[string]string) (string, error) {
	id, err := c.Installation(ctx, repo, permissions)
	if err != nil {
		return "", err
	}
	_, name, _ := strings.Cut(repo, "/")
	token, _, err := c.token(ctx, id, map[string]any{"repositories": []string{name}}, repo, permissions,
		func(got []repository) bool { return len(got) == 1 && strings.EqualFold(got[0].FullName, repo) })
	return token, err
}

// RepoToken is Token for a repo by its ID, which stays when it is renamed.
// It also gives the name (owner/name) the repo has now.
func (c *Client) RepoToken(ctx context.Context, installation, repo int64, permissions map[string]string) (token, name string, err error) {
	if installation <= 0 || repo <= 0 || len(permissions) == 0 {
		return "", "", errors.New("GitHub App needs an installation, a repo and explicit permissions")
	}
	token, got, err := c.token(ctx, installation, map[string]any{"repository_ids": []int64{repo}}, fmt.Sprintf("repo %d", repo), permissions,
		func(got []repository) bool {
			return len(got) == 1 && got[0].ID == repo && repoRE.MatchString(got[0].FullName)
		})
	if err != nil {
		return "", "", err
	}
	return token, got[0].FullName, nil
}

// MetadataToken is a token for all repos of an installation, which can only
// tell which they are and who may do what there.
func (c *Client) MetadataToken(ctx context.Context, installation int64) (string, error) {
	if installation <= 0 {
		return "", errors.New("GitHub App needs an installation")
	}
	token, _, err := c.token(ctx, installation, map[string]any{}, fmt.Sprintf("installation %d", installation), map[string]string{"metadata": "read"},
		func([]repository) bool { return true })
	return token, err
}

// Installations are the App's installations that have the permissions, by
// the account's login in lower case.
func (c *Client) Installations(ctx context.Context, permissions map[string]string) (map[string]int64, error) {
	const perPage = 100
	all := map[string]int64{}
	for page := 1; ; page++ {
		var some []appInstallation
		if err := c.request(ctx, "GET", fmt.Sprintf("/app/installations?per_page=%d&page=%d", perPage, page), nil, &some); err != nil {
			return nil, err
		}
		for _, inst := range some {
			if inst.ID > 0 && inst.AppID == c.app.ID && inst.SuspendedAt == nil && inst.lacks(permissions) == "" {
				all[strings.ToLower(inst.Account.Login)] = inst.ID
			}
		}
		if len(some) < perPage {
			return all, nil
		}
	}
}

type appInstallation struct {
	ID          int64
	AppID       int64  `json:"app_id"`
	AppSlug     string `json:"app_slug"`
	Account     struct{ Login string }
	SuspendedAt *time.Time `json:"suspended_at"`
	Permissions map[string]string
}

// lacks gives a permission that the installation does not have, or "".
func (i *appInstallation) lacks(permissions map[string]string) string {
	for key, need := range permissions {
		have := i.Permissions[key]
		if have == "write" && (need == "write" || need == "read") || have == "read" && need == "read" {
			continue
		}
		return key + ": " + need
	}
	return ""
}

type repository struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
}

// token asks for a token for the repos in ask, and checks that it is for
// those (right) and has the permissions, and no more.
func (c *Client) token(ctx context.Context, installation int64, ask map[string]any, repo string, permissions map[string]string, right func([]repository) bool) (string, []repository, error) {
	ask["permissions"] = permissions
	body, err := json.Marshal(ask)
	if err != nil {
		return "", nil, err
	}
	var result struct {
		Token        string
		ExpiresAt    time.Time `json:"expires_at"`
		Permissions  map[string]string
		Repositories []repository
	}
	path := fmt.Sprintf("/app/installations/%d/access_tokens", installation)
	if err := c.request(ctx, "POST", path, body, &result); err != nil {
		return "", nil, err
	}
	if result.Token == "" || strings.ContainsAny(result.Token, " \t\r\n\x00") ||
		!result.ExpiresAt.After(time.Now()) || !right(result.Repositories) {
		return "", nil, fmt.Errorf("GitHub did not return a valid token restricted to %s", repo)
	}
	for key, need := range permissions {
		if result.Permissions[key] != need {
			return "", nil, fmt.Errorf("GitHub did not grant %s: %s for %s", key, need, repo)
		}
	}
	for key, level := range result.Permissions {
		if key == "metadata" && level == "read" {
			continue
		}
		if permissions[key] != level {
			return "", nil, fmt.Errorf("GitHub returned unexpected token permissions for %s", repo)
		}
	}
	return result.Token, result.Repositories, nil
}
