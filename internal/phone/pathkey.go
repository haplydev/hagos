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

var keyRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// keyFile is a secret of 64 hex characters in a file in the state folder
// that only you can read: the path key (phone-key) and the Mac key
// (mac-key, see macRequest).
type keyFile string

const (
	phoneKey keyFile = "phone-key"
	macKey   keyFile = "mac-key"
)

func (k keyFile) path() string { return filepath.Join(config.StateDir(), string(k)) }

// read is the key, or "" when there is none (or the file does not hold
// one).
func (k keyFile) read() (string, error) {
	data, err := os.ReadFile(k.path())
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if key := strings.TrimSpace(string(data)); keyRe.MatchString(key) {
		return key, nil
	}
	return "", nil
}

// make is the key, made the first time.
func (k keyFile) make() (string, error) {
	if key, err := k.read(); err != nil || key != "" {
		return key, err
	}
	path := k.path()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	key := hex.EncodeToString(b)
	// Two at once must not each use a key of their own (for the path key:
	// set up tailscale serve with it), so the new file is linked in place
	// only when there is none.
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+string(k)+"-*.tmp") // mode 0600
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
		if key, err := k.read(); err != nil || key != "" {
			return key, err
		}
		// A file with no key in it: replace it.
		return key, config.WriteFileAtomic(path, []byte(key+"\n"), 0o600)
	}
	return key, err
}

func (k keyFile) remove() error {
	if err := os.Remove(k.path()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// PathKeyFile holds the path key.
func PathKeyFile() string { return phoneKey.path() }

// ReadPathKey is the path key, or "" when there is none (or the file does
// not hold one).
func ReadPathKey() (string, error) { return phoneKey.read() }

// MakePathKey is the path key, made the first time.
func MakePathKey() (string, error) { return phoneKey.make() }

// RemovePathKey removes the path key, so the next hagos phone makes a new
// one.
func RemovePathKey() error { return phoneKey.remove() }

// The Mac key lets a program of yours on this Mac, like the Mac app, use
// the app's API on 127.0.0.1:LocalPort without tailscale serve: it sends
// "Authorization: Bearer <key>". This is as safe as the path key: the key
// is in a file only you can read, so a request with it came from you (or a
// program that can read your files, which could read the path key too).
// Another user of the Mac, or a job in a sandbox that reaches the Mac's
// loopback but not your files, does not have it. The request must still
// come from this machine, to a name of it, and a POST must be JSON
// (macGuard), so a page in a browser cannot use it either: it cannot set
// the header without a CORS preflight we never answer.

// MacKeyFile holds the Mac key.
func MacKeyFile() string { return macKey.path() }

// MakeMacKey is the Mac key, made the first time. The watch service makes
// it when it starts.
func MakeMacKey() (string, error) { return macKey.make() }

// macRequest tells whether r carries the Mac key.
func macRequest(r *http.Request) bool {
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || got == "" {
		return false
	}
	key, err := macKey.read()
	if err != nil || key == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(key)) == 1
}

// underKey gives the path of r after the path key, when r's path starts
// with it.
func underKey(r *http.Request) (prefix string, ok bool) {
	key, err := phoneKey.read()
	if err != nil || key == "" {
		return "", false
	}
	seg, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if subtle.ConstantTimeCompare([]byte(seg), []byte(key)) != 1 {
		return "", false
	}
	return "/" + key, true
}

// keyed serves next the requests under the path key, without the key, and
// mac the requests with the Mac key. The hooks are also served without
// it: they have a token of their own.
func keyed(next, hooks, mac http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if macRequest(r) {
			mac.ServeHTTP(w, r)
			return
		}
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
