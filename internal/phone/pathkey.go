package phone

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/haplydev/hagos/internal/config"
)

// The path key. tailscale serve sends the phone app's requests to
// http://127.0.0.1:LocalPort/<key>/..., and the watch service serves the
// app only under that path. tailscale serve tells the app who calls
// (Tailscale-User-Login), but any program on this machine can send that
// header to 127.0.0.1 too: another user of the Mac, or a job in a sandbox
// that reaches the Mac's loopback. The key is in a file only you can read
// and in tailscale serve's config, so a request with it came through
// tailscale serve (or from you). Another user of the Mac sees the key only
// where Tailscale lets them read its serve config. The phone never sees
// the key: tailscale serve adds it.

var pathKeyRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// PathKeyFile holds the path key.
func PathKeyFile() string { return filepath.Join(config.StateDir(), "phone-key") }

// ReadPathKey is the path key, or "" when there is none (or the file does
// not hold one).
func ReadPathKey() (string, error) {
	data, err := os.ReadFile(PathKeyFile())
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if key := strings.TrimSpace(string(data)); pathKeyRe.MatchString(key) {
		return key, nil
	}
	return "", nil
}

// MakePathKey is the path key, made the first time.
func MakePathKey() (string, error) {
	if key, err := ReadPathKey(); err != nil || key != "" {
		return key, err
	}
	path := PathKeyFile()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	key := hex.EncodeToString(b)
	// Two at once must not each set up tailscale serve with a key of their
	// own, so the new file is linked in place only when there is none.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".phone-key-*.tmp") // mode 0600
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_, werr := tmp.WriteString(key + "\n")
	if err := errors.Join(werr, tmp.Close()); err != nil {
		return "", err
	}
	err = os.Link(tmp.Name(), path)
	if errors.Is(err, fs.ErrExist) {
		if key, err := ReadPathKey(); err != nil || key != "" {
			return key, err
		}
		// A file with no key in it: replace it.
		return key, config.WriteFileAtomic(path, []byte(key+"\n"), 0o600)
	}
	return key, err
}

// RemovePathKey removes the path key, so the next hagos phone makes a new
// one.
func RemovePathKey() error {
	if err := os.Remove(PathKeyFile()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// underKey gives the path of r after the path key, when r's path starts
// with it.
func underKey(r *http.Request) (prefix string, ok bool) {
	key, err := ReadPathKey()
	if err != nil || key == "" {
		return "", false
	}
	seg, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if subtle.ConstantTimeCompare([]byte(seg), []byte(key)) != 1 {
		return "", false
	}
	return "/" + key, true
}

// keyed serves next the requests under the path key, without the key. The
// hooks are also served without it: they have a token of their own.
func keyed(next, hooks http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if prefix, ok := underKey(r); ok {
			http.StripPrefix(prefix, next).ServeHTTP(w, r)
			return
		}
		if hooks != nil && strings.HasPrefix(r.URL.Path, "/hooks/") {
			hooks.ServeHTTP(w, r)
			return
		}
		http.Error(w, "forbidden: the phone app answers only through tailscale serve; hagos phone sets that up", http.StatusForbidden)
	})
}
