package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/haplydev/hagos/internal/githubapp"
)

// config is the service's config file. A path in it is from the file's own
// folder.
type config struct {
	Listen string `toml:"listen"`
	DB     string `toml:"db"`

	App     githubapp.Config `toml:"app"`
	KeyFile string           `toml:"key_file"` // of the App
	// SecretFile has the App's webhook secret. The key that signs the
	// tickets comes from it too, so a new secret ends the old tickets.
	SecretFile string `toml:"webhook_secret_file"`
	// LoginClientID is the App without permissions that hubs log in with.
	LoginClientID string `toml:"login_client_id"`

	// Accounts are the users and orgs whose repos it works for. "*" is all.
	Accounts []string `toml:"accounts"`
	// TrustedProxies may say who a request is from (X-Forwarded-For),
	// besides this machine.
	TrustedProxies []netip.Prefix `toml:"trusted_proxies"`

	secret []byte
}

func loadConfig(path string) (*config, error) {
	c := &config{Listen: "127.0.0.1:8080", DB: "connect.db"}
	md, err := toml.DecodeFile(path, c)
	if err != nil {
		return nil, err
	}
	if left := md.Undecoded(); len(left) > 0 {
		return nil, fmt.Errorf("%s: no such setting: %s", path, left[0])
	}

	dir, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	for name, p := range map[string]*string{"key_file": &c.KeyFile, "webhook_secret_file": &c.SecretFile, "db": &c.DB} {
		if *p == "" {
			return nil, fmt.Errorf("%s: %s is not set", path, name)
		}
		if !filepath.IsAbs(*p) {
			*p = filepath.Join(dir, *p)
		}
	}
	c.App.KeyFile = c.KeyFile
	switch {
	case c.App.Validate() != nil:
		return nil, fmt.Errorf("%s: [app] needs the id and slug of the GitHub App", path)
	case c.LoginClientID == "":
		return nil, fmt.Errorf("%s: login_client_id is not set", path)
	case len(c.Accounts) == 0:
		return nil, fmt.Errorf(`%s: accounts is not set: name the users and orgs it works for, or ["*"] for all`, path)
	}
	if c.secret, err = readSecret(c.SecretFile); err != nil {
		return nil, fmt.Errorf("webhook_secret_file: %w", err)
	}
	return c, nil
}

// readSecret reads a file with one secret, which only its owner may read.
func readSecret(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s must be a file that only its owner can read (mode 0600)", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, 4<<10))
	if err != nil {
		return nil, err
	}
	secret := strings.TrimSpace(string(data))
	if len(secret) < 32 {
		return nil, errors.New("the secret needs 32 characters or more")
	}
	return []byte(secret), nil
}

// ticketKey is the key that signs tickets.
func (c *config) ticketKey() []byte {
	sum := sha256.Sum256(append([]byte("hagos-connect ticket\x00"), c.secret...))
	return sum[:]
}

// serves tells whether it works for the repos of this user or org.
func (c *config) serves(account string) bool {
	for _, a := range c.Accounts {
		if a == "*" || strings.EqualFold(a, account) {
			return true
		}
	}
	return false
}
