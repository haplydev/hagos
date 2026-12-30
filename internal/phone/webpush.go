package phone

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/haplydev/hagos/internal/config"
)

// Web Push sends notifications to the phone app once it is on the home
// screen: the browser's push service carries them, so they arrive with the
// app closed. Payloads are encrypted for the phone (RFC 8291), and the
// requests are signed with this Mac's VAPID key (RFC 8292).

var webPushMu sync.Mutex

// pushes are the notifications on their way to phones. A
// command that exits after sending one waits for them (WaitForPushes).
var pushes sync.WaitGroup

// Sub is a browser's push subscription, as PushSubscription.toJSON gives it.
type Sub struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
	Paused time.Time `json:"paused,omitzero"` // no pushes to this phone until then
}

// pausedNow is when the pause ends, or zero when it is not paused.
func (s Sub) pausedNow() time.Time {
	if s.Paused.After(time.Now()) {
		return s.Paused
	}
	return time.Time{}
}

func webSubsPath() string  { return filepath.Join(config.StateDir(), "web-push.json") }
func vapidKeyPath() string { return filepath.Join(config.StateDir(), "vapid.pem") }

// LoadSubs reads saved browser Web Push subscriptions.
func LoadSubs() []Sub {
	var subs []Sub
	if data, err := os.ReadFile(webSubsPath()); err == nil {
		_ = json.Unmarshal(data, &subs)
	}
	return subs
}

// SaveSubs writes browser Web Push subscriptions atomically.
func SaveSubs(subs []Sub) error {
	data, err := json.MarshalIndent(subs, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(config.StateDir(), 0o755); err != nil {
		return err
	}
	tmp := webSubsPath() + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, webSubsPath())
}

// AddSub keeps sub, replacing an older one with the same endpoint. A
// pause stays: the phone sends its subscription each time the app opens.
func AddSub(sub Sub) (Sub, error) {
	webPushMu.Lock()
	defer webPushMu.Unlock()
	sub.Paused = time.Time{}
	subs := slices.DeleteFunc(LoadSubs(), func(s Sub) bool {
		if s.Endpoint == sub.Endpoint {
			sub.Paused = s.pausedNow()
		}
		return s.Endpoint == sub.Endpoint
	})
	return sub, SaveSubs(append(subs, sub))
}

// PauseSub stops pushes to one device until until; zero turns them on.
func PauseSub(endpoint string, until time.Time) error {
	webPushMu.Lock()
	defer webPushMu.Unlock()
	subs := LoadSubs()
	i := slices.IndexFunc(subs, func(s Sub) bool { return s.Endpoint == endpoint })
	if i < 0 {
		return errors.New("this device does not get notifications; tap Notify me")
	}
	subs[i].Paused = until
	return SaveSubs(subs)
}

// RemoveSub deletes a push subscription by endpoint.
func RemoveSub(endpoint string) {
	webPushMu.Lock()
	defer webPushMu.Unlock()
	subs := LoadSubs()
	if kept := slices.DeleteFunc(slices.Clone(subs), func(s Sub) bool { return s.Endpoint == endpoint }); len(kept) < len(subs) {
		_ = SaveSubs(kept)
	}
}

// VAPIDKey is this Mac's key for signing pushes, made on first use.
func VAPIDKey() (*ecdsa.PrivateKey, error) {
	webPushMu.Lock()
	defer webPushMu.Unlock()
	if data, err := os.ReadFile(vapidKeyPath()); err == nil {
		if b, _ := pem.Decode(data); b != nil {
			if k, err := x509.ParsePKCS8PrivateKey(b.Bytes); err == nil {
				if ek, ok := k.(*ecdsa.PrivateKey); ok {
					return ek, nil
				}
			}
		}
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(config.StateDir(), 0o755); err != nil {
		return nil, err
	}
	return k, os.WriteFile(vapidKeyPath(), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600)
}

// VAPIDPublic is the key the phone subscribes with: an uncompressed P-256
// point, base64url.
func VAPIDPublic(k *ecdsa.PrivateKey) string {
	pub, _ := k.PublicKey.ECDH()
	return b64(pub.Bytes())
}

// Notify sends title and body to every subscribed phone. It does not
// wait for the answers.
func Notify(title, body string) { NotifyURL(title, body, "") }

// NotifyURL is Notify where a tap opens path in the app
// (relative to it), not the app's start page.
func NotifyURL(title, body, path string) {
	notifyAPNS("other", notice{title, body, path})
	webPush(title, body, path)
}

// NotifyAgent keeps the existing browser alert and gives the native app
// the event and pane, including the machine suffix for remote agents.
func NotifyAgent(event, pane, title, body string) {
	path := ""
	if pane != "" {
		path = "#a/" + strings.ReplaceAll(url.QueryEscape(pane), "+", "%20")
	}
	notifyAPNS(event, notice{title, body, path})
	webPush(title, body, "")
}

func webPush(title, body, path string) {
	webPushMu.Lock()
	subs := slices.DeleteFunc(LoadSubs(), func(s Sub) bool { return !s.pausedNow().IsZero() })
	webPushMu.Unlock()
	if len(subs) == 0 {
		return
	}
	msg := map[string]string{"title": title, "body": body}
	if path != "" {
		msg["url"] = path
	}
	payload, _ := json.Marshal(msg)
	pushes.Go(func() {
		k, err := VAPIDKey()
		if err != nil {
			fmt.Fprintf(os.Stderr, "web push: %v\n", err)
			return
		}
		for _, s := range subs {
			gone, err := sendWebPush(s, payload, k)
			if gone {
				RemoveSub(s.Endpoint) // the phone unsubscribed or removed the app
			} else if err != nil {
				fmt.Fprintf(os.Stderr, "web push: %v\n", err)
			}
		}
	})
}

// webPushClient posts to the push services. It follows no redirect: the
// endpoint is what a browser registered, and a redirect would make this
// machine send a request to any address the endpoint's host names, also one
// only this machine reaches (127.0.0.1, the local network). A push service
// answers 201, so a redirect counts as a failure.
var webPushClient = &http.Client{
	Timeout:       10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// sendWebPush posts one encrypted message. gone is true when the push
// service no longer knows the subscription.
func sendWebPush(s Sub, payload []byte, k *ecdsa.PrivateKey) (gone bool, err error) {
	u, err := url.Parse(s.Endpoint)
	if err != nil || u.Scheme != "https" {
		return true, fmt.Errorf("bad endpoint %q", s.Endpoint)
	}
	body, err := encryptWebPush(s, payload)
	if err != nil {
		return true, err
	}
	jwt, err := vapidJWT(k, u.Scheme+"://"+u.Host, time.Now().Add(12*time.Hour))
	if err != nil {
		return false, err
	}
	req, err := http.NewRequest("POST", s.Endpoint, bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", "86400")
	req.Header.Set("Urgency", "high")
	req.Header.Set("Authorization", "vapid t="+jwt+", k="+VAPIDPublic(k))
	resp, err := webPushClient.Do(req)
	if err != nil {
		return false, err
	}
	resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return true, nil
	case resp.StatusCode >= 300:
		return false, fmt.Errorf("%s answered %s", u.Host, resp.Status)
	}
	return false, nil
}

// encryptWebPush encrypts payload for s as one aes128gcm record (RFC 8291).
func encryptWebPush(s Sub, payload []byte) ([]byte, error) {
	uaKey, err := unb64(s.Keys.P256dh)
	if err != nil {
		return nil, err
	}
	auth, err := unb64(s.Keys.Auth)
	if err != nil {
		return nil, err
	}
	uaPub, err := ecdh.P256().NewPublicKey(uaKey)
	if err != nil {
		return nil, err
	}
	asPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	shared, err := asPriv.ECDH(uaPub)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	asPub := asPriv.PublicKey().Bytes()
	cek, nonce, err := webPushKeys(shared, auth, salt, uaKey, asPub)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	// The header: salt, record size, key ID (the sender's public key).
	out := append([]byte{}, salt...)
	out = binary.BigEndian.AppendUint32(out, 4096)
	out = append(out, byte(len(asPub)))
	out = append(out, asPub...)
	// 0x02 marks the last (and only) record.
	return gcm.Seal(out, nonce, append(slices.Clone(payload), 2), nil), nil
}

// webPushKeys derives the content key and nonce of RFC 8291 section 3.
func webPushKeys(shared, auth, salt, uaPub, asPub []byte) (cek, nonce []byte, err error) {
	prk, err := hkdf.Extract(sha256.New, shared, auth)
	if err != nil {
		return nil, nil, err
	}
	ikm, err := hkdf.Expand(sha256.New, prk, "WebPush: info\x00"+string(uaPub)+string(asPub), 32)
	if err != nil {
		return nil, nil, err
	}
	prk, err = hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, nil, err
	}
	if cek, err = hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16); err != nil {
		return nil, nil, err
	}
	nonce, err = hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	return cek, nonce, err
}

// vapidJWT signs the claim that this Mac sends to aud (RFC 8292).
func vapidJWT(k *ecdsa.PrivateKey, aud string, exp time.Time) (string, error) {
	header := b64([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claims, _ := json.Marshal(map[string]any{"aud": aud, "exp": exp.Unix(), "sub": "https://github.com/haplydev/hagos"})
	signed := header + "." + b64(claims)
	sum := sha256.Sum256([]byte(signed))
	r, s, err := ecdsa.Sign(rand.Reader, k, sum[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signed + "." + b64(sig), nil
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// unb64 reads base64url with or without padding, as browsers differ.
func unb64(s string) ([]byte, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		if b, err = base64.URLEncoding.DecodeString(s); err != nil {
			return nil, errors.New("bad base64 in the push subscription")
		}
	}
	return b, nil
}

// WaitForPushes reports whether all sends finished before the deadline.
func WaitForPushes(limit time.Duration) bool {
	done := make(chan struct{})
	go func() { pushes.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-time.After(limit):
		return false
	}
}
