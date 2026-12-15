package phone

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/haplydev/hagos/internal/config"
)

// An APNs signing key belongs only on this hub. Never include it in a
// worktree's configuration or in what the hub sends to other machines.
type APNSConfig struct {
	Env, BundleID, KeyID, TeamID, PEM string
}

var (
	appleID  = regexp.MustCompile(`^[A-Z0-9]{10}$`)
	bundleID = regexp.MustCompile(`^[a-zA-Z0-9-]+(\.[a-zA-Z0-9-]+)+$`)
)

func apnsPath(env string) (string, error) {
	if env != "sandbox" && env != "production" {
		return "", errors.New("--env must be sandbox or production")
	}
	return filepath.Join(config.ConfigHome(), "apns-"+env+".json"), nil
}

func (c APNSConfig) signingKey() (*ecdsa.PrivateKey, error) {
	if !appleID.MatchString(c.KeyID) || !appleID.MatchString(c.TeamID) {
		return nil, errors.New("key ID and team ID each need 10 uppercase letters or digits")
	}
	if len(c.BundleID) > 255 || !bundleID.MatchString(c.BundleID) {
		return nil, errors.New("use the app's bundle ID, such as dev.hagos.ios")
	}
	block, _ := pem.Decode([]byte(c.PEM))
	if block != nil && block.Type == "PRIVATE KEY" {
		k, _ := x509.ParsePKCS8PrivateKey(block.Bytes)
		if key, ok := k.(*ecdsa.PrivateKey); ok && key.Curve == elliptic.P256() {
			return key, nil
		}
	}
	return nil, errors.New("expected an Apple P-256 private key in a .p8 file")
}

func InstallAPNS(c APNSConfig) error {
	path, err := apnsPath(c.Env)
	if err != nil {
		return err
	}
	if _, err := c.signingKey(); err != nil {
		return err
	}
	if err := os.MkdirAll(config.ConfigHome(), 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(path, data, 0o600)
}

func DisableAPNS(env string) error {
	path, err := apnsPath(env)
	if err != nil {
		return err
	}
	if err := os.Remove(path); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func readAPNSConfig(env string) (APNSConfig, error) {
	var c APNSConfig
	path, err := apnsPath(env)
	if err != nil {
		return c, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return c, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return c, fmt.Errorf("%s must be a private file (0600)", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	if json.Unmarshal(data, &c) != nil || c.Env != env {
		return APNSConfig{}, fmt.Errorf("invalid APNs configuration in %s", path)
	}
	return c, nil
}

// APNSTopics returns only the public environment and app IDs. A nil
// report omits diagnostics (for /api/hub).
func APNSTopics(report func(string, error)) map[string]string {
	topics := map[string]string{}
	for _, env := range []string{"sandbox", "production"} {
		c, err := readAPNSConfig(env)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil {
			_, err = c.signingKey()
		}
		if err == nil {
			topics[env] = c.BundleID
		} else if report != nil {
			report(env, err)
		}
	}
	return topics
}
