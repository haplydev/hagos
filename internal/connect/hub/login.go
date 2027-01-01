// Package hub is the hub's side of Hagos Connect: the login in connect.json,
// and the calls to hagos-connect. hagos connect makes the login, and the bot
// plugin uses it.
package hub

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/haplydev/hagos/internal/config"
	"github.com/haplydev/hagos/internal/connect"
)

// DefaultURL is the Connect we run.
const DefaultURL = "https://connect.hagos.dev"

// Login is what connect.json has. It stays on this machine: it is not in the
// config that goes to fleet machines.
type Login struct {
	URL      string     `json:"url"`
	App      string     `json:"app"`       // what people mention: hagos-bot
	ClientID string     `json:"client_id"` // of the login App
	Hub      string     `json:"hub"`       // this hub's random ID
	User     connect.Me `json:"user"`
	// Since is when this hub connected. What people asked before that
	// starts nothing.
	Since time.Time `json:"since"`

	Token
}

// Token is a user token of the login App. GitHub takes Refresh once.
type Token struct {
	Access  string    `json:"access_token"`
	Refresh string    `json:"refresh_token,omitempty"`
	Expires time.Time `json:"expires,omitzero"` // zero: it does not
}

var (
	// ErrNotConnected: there is no connect.json.
	ErrNotConnected = errors.New("this machine is not connected: run hagos connect")
	// ErrLoggedOut: GitHub or Connect does not take the login any more.
	ErrLoggedOut = errors.New("the login for Hagos Connect does not work any more: run hagos connect")
)

// File is where the login is.
func File() string { return filepath.Join(config.ConfigHome(), "connect.json") }

func lockFile() string { return filepath.Join(config.ConfigHome(), "connect.lock") }

// Load reads the login, or gives ErrNotConnected.
func Load() (*Login, error) {
	data, err := os.ReadFile(File())
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotConnected
	}
	if err != nil {
		return nil, err
	}
	var l Login
	if err := json.Unmarshal(data, &l); err != nil {
		return nil, fmt.Errorf("%s: %w (remove it, and run hagos connect)", config.Tilde(File()), err)
	}
	if err := l.check(); err != nil {
		return nil, fmt.Errorf("%s: %w (remove it, and run hagos connect)", config.Tilde(File()), err)
	}
	return &l, nil
}

var slug = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

func (l *Login) check() error {
	switch {
	case !slug.MatchString(l.App):
		return errors.New("no App in it")
	case l.Hub == "" || l.ClientID == "" || l.Access == "" || l.User.ID <= 0 || l.User.Login == "" || l.Since.IsZero():
		return errors.New("a part is missing")
	}
	return CheckURL(l.URL)
}

// CheckURL tells whether the login may go to the address: only with HTTPS, or
// to this machine.
func CheckURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
		return fmt.Errorf("%q is no address of a Connect, like %s", s, DefaultURL)
	}
	ip := net.ParseIP(u.Hostname())
	here := u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
	if u.Scheme != "https" && !(u.Scheme == "http" && here) {
		return fmt.Errorf("%s: the login goes there, so it must be https", s)
	}
	return nil
}

// NewID is a random ID for a hub.
func NewID() string { return rand.Text() }

// Save writes the login, so that only you can read it.
func (l *Login) Save(ctx context.Context) error {
	if err := l.check(); err != nil {
		return err
	}
	unlock, err := lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	return l.write()
}

// write is Save for who has the lock.
func (l *Login) write() error {
	data, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(File(), append(data, '\n'), 0o600)
}

// lock lets one process change connect.json at a time: GitHub takes a refresh
// token once, and the watch service and hagos connect both use it.
func lock(ctx context.Context) (unlock func(), err error) {
	if err := os.MkdirAll(config.ConfigHome(), 0o755); err != nil {
		return nil, err
	}
	for {
		f, err := os.OpenFile(lockFile(), os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, err
		}
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil && isStill(f, lockFile()) {
			return func() { _ = f.Close() }, nil // closing lets go
		}
		_ = f.Close()
		if err == nil {
			continue // hagos connect off removed it
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, err
		}

		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("another hagos uses the login for Connect: %w", ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func isStill(f *os.File, path string) bool {
	mine, err := f.Stat()
	if err != nil {
		return false
	}
	there, err := os.Stat(path)
	return err == nil && os.SameFile(mine, there)
}
