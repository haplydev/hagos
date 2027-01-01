package voice

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/haplydev/hagos/internal/config"
)

// OpenAI is the service whose key GPT-Live and OpenAI's models use.
const OpenAI = "openai"

// ErrNoKey says that calls are not set up.
var ErrNoKey = errors.New("calls are off: there is no OpenAI key on this hub. Add one with: hagos phone voice key")

// KeyFile is where the key of a service is. It is a file of its own, not
// OPENAI_API_KEY: agents get that one, and Codex would then use, and bill,
// the key for calls.
func KeyFile(service string) string {
	return filepath.Join(config.ConfigHome(), "voice-"+service+".key")
}

// SaveKey keeps the key of a service, where only you can read it.
func SaveKey(service, key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return errors.New("the key is empty")
	}
	if strings.ContainsFunc(key, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return errors.New("this does not look like a key: it has spaces, line breaks or special characters")
	}

	if err := os.MkdirAll(config.ConfigHome(), 0o700); err != nil {
		return err
	}
	return config.WriteFileAtomic(KeyFile(service), []byte(key+"\n"), 0o600)
}

// RemoveKey removes the key of a service. None there is fine.
func RemoveKey(service string) error {
	if err := os.Remove(KeyFile(service)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// readKey is the key of a service, or ErrNoKey.
func readKey(service string) (string, error) {
	path := KeyFile(service)
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", ErrNoKey
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("others can read %s; run: chmod 600 %s", config.Tilde(path), config.ShellQuote(path))
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	key := strings.TrimSpace(string(data))
	if key == "" {
		return "", ErrNoKey
	}
	return key, nil
}
